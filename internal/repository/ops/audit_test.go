package ops

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAuditLog_HashChainIntegrityAndTamperDetection(t *testing.T) {
	ctx := context.Background()
	repo := NewMockRepository()

	// Empty chain is valid with 0 verified records.
	emptyRes, err := repo.VerifyAuditChain(ctx)
	require.NoError(t, err)
	assert.True(t, emptyRes.Valid)
	assert.Equal(t, int64(0), emptyRes.VerifiedRecords)

	// Append 3 sequential records.
	r1, err := repo.AppendAuditLog(ctx, &AuditLog{
		ActorID:      "emp-human-elena",
		ActorRole:    "veterinary",
		Action:       "workforce.medical_hold.updated",
		ResourceType: "care_schedule",
		ResourceID:   "emp-feline-garfield",
		MetadataJSON: `{"emergency_medical_hold":true}`,
	})
	require.NoError(t, err)
	assert.Equal(t, int64(1), r1.ID)
	assert.Equal(t, AuditGenesisHash, r1.PreviousHash)
	assert.Len(t, r1.RecordHash, 64)

	r2, err := repo.AppendAuditLog(ctx, &AuditLog{
		ActorID:      "emp-human-alice",
		ActorRole:    "hr",
		Action:       "workforce.employee.offboarded",
		ResourceType: "employee",
		ResourceID:   "emp-test-01",
		MetadataJSON: `{"target_status":"separated"}`,
	})
	require.NoError(t, err)
	assert.Equal(t, int64(2), r2.ID)
	assert.Equal(t, r1.RecordHash, r2.PreviousHash)

	r3, err := repo.AppendAuditLog(ctx, &AuditLog{
		ActorID:      "cust-active-chloe",
		ActorRole:    "customer",
		Action:       "customer.api_key.revoked",
		ResourceType: "api_key",
		ResourceID:   "key-999",
		MetadataJSON: `{"status":"revoked"}`,
	})
	require.NoError(t, err)
	assert.Equal(t, int64(3), r3.ID)
	assert.Equal(t, r2.RecordHash, r3.PreviousHash)

	// Verify intact chain.
	okRes, err := repo.VerifyAuditChain(ctx)
	require.NoError(t, err)
	assert.True(t, okRes.Valid)
	assert.Equal(t, int64(3), okRes.VerifiedRecords)
	assert.Equal(t, r3.RecordHash, okRes.LatestHash)
	assert.Equal(t, int64(0), okRes.BrokenAtID)

	// ListAuditLogs filters correctly.
	filtered, err := repo.ListAuditLogs(ctx, "emp-human-elena", "", 10, 0)
	require.NoError(t, err)
	require.Len(t, filtered, 1)
	assert.Equal(t, r1.ID, filtered[0].ID)

	// Simulate single-field tampering on middle record #2.
	require.True(t, TamperAuditLogForTest(repo, 2, `{"target_status":"active"}`))

	brokenRes, err := repo.VerifyAuditChain(ctx)
	require.NoError(t, err)
	assert.False(t, brokenRes.Valid)
	assert.Equal(t, int64(1), brokenRes.VerifiedRecords)
	assert.Equal(t, int64(2), brokenRes.BrokenAtID)
	assert.NotEqual(t, brokenRes.ExpectedHash, brokenRes.ActualHash)
	assert.Contains(t, brokenRes.Reason, "tampering detected")
}

type fakeVerifyRow struct{}

func (fakeVerifyRow) Scan(dest ...any) error {
	*(dest[0].(*int64)) = 7
	return nil // all nullable bad_* columns remain nil => valid chain
}

type fakeVerifyDB struct {
	calls   atomic.Int32
	release chan struct{}
}

func (f *fakeVerifyDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	f.calls.Add(1)
	<-f.release
	return fakeVerifyRow{}
}

func (f *fakeVerifyDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query")
}

func TestVerifyAuditChain_CoalescesConcurrentCalls(t *testing.T) {
	db := &fakeVerifyDB{release: make(chan struct{})}
	repo := NewRepository(db)

	var wg sync.WaitGroup
	results := make([]*AuditChainVerification, 8)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res, err := repo.VerifyAuditChain(context.Background())
			assert.NoError(t, err)
			results[i] = res
		}(i)
	}
	time.Sleep(100 * time.Millisecond)
	close(db.release)
	wg.Wait()

	assert.Equal(t, int32(1), db.calls.Load(), "concurrent verifications must share one DB pass")
	for _, res := range results {
		require.NotNil(t, res)
		assert.True(t, res.Valid)
		assert.Equal(t, int64(7), res.VerifiedRecords)
	}
}

func TestVerifyAuditChain_LeaderCancellationDoesNotHoldTheCall(t *testing.T) {
	db := &fakeVerifyDB{release: make(chan struct{})}
	repo := NewRepository(db)

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := repo.VerifyAuditChain(leaderCtx)
		done <- err
	}()

	// Wait until the leader has started the shared verification pass.
	require.Eventually(t, func() bool { return db.calls.Load() == 1 }, 2*time.Second, time.Millisecond)

	start := time.Now()
	cancelLeader()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not return after its context was cancelled")
	}
	assert.Less(t, time.Since(start), 2*time.Second, "cancelled leader must not block on the detached query")

	// A subsequent caller still coalesces onto the same in-flight pass and
	// gets its result once the database responds.
	go close(db.release)
	res, err := repo.VerifyAuditChain(context.Background())
	require.NoError(t, err)
	assert.True(t, res.Valid)
	assert.Equal(t, int64(7), res.VerifiedRecords)
	assert.Equal(t, int32(1), db.calls.Load())
}

// strPtr returns a pointer to s, for building synthetic verifier rows.
func strPtr(s string) *string { return &s }

// syntheticVerifyRow feeds scanAuditChainVerification a fixed set of the
// verifyAuditChainWindowSQL output columns, so the result mapping for every
// branch (valid, empty, broken link, tampered record) can be unit-tested
// without a live database.
type syntheticVerifyRow struct {
	total      int64
	badID      *int64
	badRN      *int64
	linkBroken *bool
	expectPrev *string
	actualPrev *string
	expectHash *string
	actualHash *string
	priorHash  *string
	latestHash *string
}

func (r syntheticVerifyRow) Scan(dest ...any) error {
	*dest[0].(*int64) = r.total
	*dest[1].(**int64) = r.badID
	*dest[2].(**int64) = r.badRN
	*dest[3].(**bool) = r.linkBroken
	*dest[4].(**string) = r.expectPrev
	*dest[5].(**string) = r.actualPrev
	*dest[6].(**string) = r.expectHash
	*dest[7].(**string) = r.actualHash
	*dest[8].(**string) = r.priorHash
	*dest[9].(**string) = r.latestHash
	return nil
}

func TestScanAuditChainVerification_EmptyAndValid(t *testing.T) {
	empty, err := scanAuditChainVerification(syntheticVerifyRow{total: 0})
	require.NoError(t, err)
	assert.True(t, empty.Valid)
	assert.Equal(t, int64(0), empty.VerifiedRecords)
	assert.Empty(t, empty.Reason)

	valid, err := scanAuditChainVerification(syntheticVerifyRow{total: 7, latestHash: strPtr("latest-hash")})
	require.NoError(t, err)
	assert.True(t, valid.Valid)
	assert.Equal(t, int64(7), valid.VerifiedRecords)
	assert.Equal(t, "latest-hash", valid.LatestHash)
	assert.Empty(t, valid.Reason)
}

func TestScanAuditChainVerification_BrokenPreviousHashLink(t *testing.T) {
	badID, badRN, linkBroken := int64(2), int64(2), true
	res, err := scanAuditChainVerification(syntheticVerifyRow{
		total: 3, badID: &badID, badRN: &badRN, linkBroken: &linkBroken,
		expectPrev: strPtr("hash-of-record-1"), actualPrev: strPtr(strings.Repeat("d", 64)),
		priorHash: strPtr("hash-of-record-1"), latestHash: strPtr("hash-of-record-3"),
	})
	require.NoError(t, err)
	assert.False(t, res.Valid)
	assert.Equal(t, int64(1), res.VerifiedRecords)
	assert.Equal(t, int64(2), res.BrokenAtID)
	assert.Equal(t, "hash-of-record-1", res.ExpectedHash)
	assert.Equal(t, strings.Repeat("d", 64), res.ActualHash)
	assert.Contains(t, res.Reason, "broken previous_hash link")
}

func TestScanAuditChainVerification_AlteredRecordHash(t *testing.T) {
	badID, badRN, linkBroken := int64(2), int64(2), false
	res, err := scanAuditChainVerification(syntheticVerifyRow{
		total: 3, badID: &badID, badRN: &badRN, linkBroken: &linkBroken,
		expectHash: strPtr("recomputed-hash"), actualHash: strPtr(strings.Repeat("e", 64)),
		priorHash: strPtr("hash-of-record-1"), latestHash: strPtr("hash-of-record-3"),
	})
	require.NoError(t, err)
	assert.False(t, res.Valid)
	assert.Equal(t, int64(1), res.VerifiedRecords)
	assert.Equal(t, int64(2), res.BrokenAtID)
	assert.Equal(t, "recomputed-hash", res.ExpectedHash)
	assert.Equal(t, strings.Repeat("e", 64), res.ActualHash)
	assert.Contains(t, res.Reason, "tampering detected")
}
