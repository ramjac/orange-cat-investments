package ops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const AuditGenesisHash = "GENESIS"

// AuditLog represents an immutable cryptographic hash-chained audit entry in ops.audit_logs.
type AuditLog struct {
	ID           int64     `json:"id"`
	ActorID      string    `json:"actor_id"`
	ActorRole    string    `json:"actor_role"`
	Action       string    `json:"action"`
	ResourceType string    `json:"resource_type"`
	ResourceID   string    `json:"resource_id"`
	MetadataJSON string    `json:"metadata_json"`
	CreatedAt    time.Time `json:"created_at"`
	CanonicalTS  string    `json:"-"`
	PreviousHash string    `json:"previous_hash"`
	RecordHash   string    `json:"record_hash"`
}

// AuditChainVerification reports the result of walking and validating the full ops.audit_logs hash chain.
type AuditChainVerification struct {
	Valid           bool   `json:"valid"`
	VerifiedRecords int64  `json:"verified_records"`
	BrokenAtID      int64  `json:"broken_at_id,omitempty"`
	ExpectedHash    string `json:"expected_hash,omitempty"`
	ActualHash      string `json:"actual_hash,omitempty"`
	LatestHash      string `json:"latest_hash,omitempty"`
	Reason          string `json:"reason,omitempty"`
}

// FormatCanonicalAuditTimestamp produces the exact UTC microsecond format used by
// ops.compute_audit_log_hash() in PostgreSQL: YYYY-MM-DD"T"HH24:MI:SS.US"Z".
func FormatCanonicalAuditTimestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000Z")
}

// ComputeAuditHash computes SHA-256 hex digest matching the PostgreSQL BEFORE INSERT trigger.
func ComputeAuditHash(previousHash, actorID, actorRole, action, resourceType, resourceID, metadataText, canonicalTS string) string {
	payload := strings.Join([]string{
		previousHash,
		actorID,
		actorRole,
		action,
		resourceType,
		resourceID,
		metadataText,
		canonicalTS,
	}, "|")
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

func normalizeAuditMetadata(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}"
	}
	var js any
	if err := json.Unmarshal([]byte(trimmed), &js); err != nil {
		b, _ := json.Marshal(map[string]string{"raw": trimmed})
		return string(b)
	}
	return trimmed
}

const appendAuditLogSQL = `
	INSERT INTO ops.audit_logs (
		actor_id, actor_role, action, resource_type, resource_id, metadata_json
	) VALUES (
		$1, $2, $3, $4, $5, $6::jsonb
	)
	RETURNING id, actor_id, actor_role, action, resource_type, resource_id,
	          metadata_json::text,
	          to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
	          created_at, previous_hash, record_hash`

// verifyAuditChainWindowSQL recomputes ops.compute_audit_log_hash() server-side
// with a window function and returns a single row, so no audit rows cross the
// connection pool.
const verifyAuditChainWindowSQL = `
	WITH chain AS (
		SELECT id, previous_hash, record_hash,
		       LAG(record_hash) OVER (ORDER BY id) AS prev_rec,
		       ROW_NUMBER() OVER (ORDER BY id) AS rn,
		       encode(sha256(convert_to(
		           previous_hash || '|' || actor_id || '|' || COALESCE(actor_role, '') || '|' ||
		           action || '|' || COALESCE(resource_type, '') || '|' || COALESCE(resource_id, '') || '|' ||
		           metadata_json::text || '|' ||
		           to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
		           'UTF8')), 'hex') AS expected_hash
		FROM ops.audit_logs
	), bad AS (
		SELECT * FROM chain
		WHERE previous_hash <> COALESCE(prev_rec, 'GENESIS') OR record_hash <> expected_hash
		ORDER BY id LIMIT 1
	)
	SELECT (SELECT count(*) FROM chain),
	       bad.id, bad.rn,
	       (bad.previous_hash <> COALESCE(bad.prev_rec, 'GENESIS')),
	       COALESCE(bad.prev_rec, 'GENESIS'), bad.previous_hash,
	       bad.expected_hash, bad.record_hash,
	       bad.prev_rec,
	       (SELECT record_hash FROM chain ORDER BY id DESC LIMIT 1)
	FROM (SELECT 1) one LEFT JOIN bad ON TRUE`

const listAuditLogsSQL = `
	SELECT id, actor_id, actor_role, action, resource_type, resource_id,
	       metadata_json::text,
	       to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
	       created_at, previous_hash, record_hash
	FROM ops.audit_logs
	WHERE ($1 = '' OR actor_id = $1)
	  AND ($2 = '' OR action = $2)
	ORDER BY id DESC
	LIMIT $3 OFFSET $4`

func scanAuditLog(row interface{ Scan(dest ...any) error }) (*AuditLog, error) {
	var rec AuditLog
	if err := row.Scan(
		&rec.ID,
		&rec.ActorID,
		&rec.ActorRole,
		&rec.Action,
		&rec.ResourceType,
		&rec.ResourceID,
		&rec.MetadataJSON,
		&rec.CanonicalTS,
		&rec.CreatedAt,
		&rec.PreviousHash,
		&rec.RecordHash,
	); err != nil {
		return nil, err
	}
	return &rec, nil
}

func verifyAuditRecords(records []*AuditLog) *AuditChainVerification {
	expectedPrev := AuditGenesisHash
	var verified int64
	var latestHash string
	for _, rec := range records {
		if rec.PreviousHash != expectedPrev {
			return &AuditChainVerification{
				Valid:           false,
				VerifiedRecords: verified,
				BrokenAtID:      rec.ID,
				ExpectedHash:    expectedPrev,
				ActualHash:      rec.PreviousHash,
				LatestHash:      latestHash,
				Reason:          fmt.Sprintf("broken previous_hash link at audit record id=%d", rec.ID),
			}
		}
		ts := rec.CanonicalTS
		if ts == "" {
			ts = FormatCanonicalAuditTimestamp(rec.CreatedAt)
		}
		expectedRecordHash := ComputeAuditHash(
			rec.PreviousHash,
			rec.ActorID,
			rec.ActorRole,
			rec.Action,
			rec.ResourceType,
			rec.ResourceID,
			rec.MetadataJSON,
			ts,
		)
		if rec.RecordHash != expectedRecordHash {
			return &AuditChainVerification{
				Valid:           false,
				VerifiedRecords: verified,
				BrokenAtID:      rec.ID,
				ExpectedHash:    expectedRecordHash,
				ActualHash:      rec.RecordHash,
				LatestHash:      latestHash,
				Reason:          fmt.Sprintf("record_hash mismatch (tampering detected) at audit record id=%d", rec.ID),
			}
		}
		expectedPrev = rec.RecordHash
		latestHash = rec.RecordHash
		verified++
	}
	return &AuditChainVerification{
		Valid:           true,
		VerifiedRecords: verified,
		LatestHash:      latestHash,
	}
}

func (r *pgxRepository) AppendAuditLog(ctx context.Context, entry *AuditLog) (*AuditLog, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	if entry == nil || strings.TrimSpace(entry.ActorID) == "" || strings.TrimSpace(entry.Action) == "" {
		return nil, fmt.Errorf("actor_id and action are required for audit logs")
	}
	meta := normalizeAuditMetadata(entry.MetadataJSON)
	row := r.db.QueryRow(ctx, appendAuditLogSQL,
		entry.ActorID,
		entry.ActorRole,
		entry.Action,
		entry.ResourceType,
		entry.ResourceID,
		meta,
	)
	return scanAuditLog(row)
}

// VerifyAuditChain validates the full hash chain. Concurrent callers coalesce
// onto a single in-flight verification (Phase 18 / 7.69) so N simultaneous
// requests trigger one database pass instead of N full-table scans.
func (r *pgxRepository) VerifyAuditChain(ctx context.Context) (*AuditChainVerification, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	r.verifyMu.Lock()
	if call := r.verifyInFlight; call != nil {
		r.verifyMu.Unlock()
		select {
		case <-call.done:
			return call.res, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &verifyCall{done: make(chan struct{})}
	r.verifyInFlight = call
	r.verifyMu.Unlock()

	// Run the shared verification in a detached goroutine so the first caller
	// can bail out of its own wait on context cancellation, just like any
	// other coalesced waiter, while one caller timing out does not fail the
	// in-flight pass for the rest.
	go func() {
		runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		call.res, call.err = r.verifyAuditChainSQL(runCtx)

		r.verifyMu.Lock()
		r.verifyInFlight = nil
		r.verifyMu.Unlock()
		close(call.done)
	}()

	select {
	case <-call.done:
		return call.res, call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type verifyCall struct {
	done chan struct{}
	res  *AuditChainVerification
	err  error
}

func (r *pgxRepository) verifyAuditChainSQL(ctx context.Context) (*AuditChainVerification, error) {
	return scanAuditChainVerification(r.db.QueryRow(ctx, verifyAuditChainWindowSQL))
}

// scanAuditChainVerification maps the single row returned by
// verifyAuditChainWindowSQL (total record count, the first offending record's
// fields, and the chain's latest hash) into an AuditChainVerification. It is
// split out of verifyAuditChainSQL so the result mapping can be unit-tested
// with synthetic rows and exercised against a live database.
func scanAuditChainVerification(row interface{ Scan(dest ...any) error }) (*AuditChainVerification, error) {
	var (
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
	)
	if err := row.Scan(
		&total, &badID, &badRN, &linkBroken, &expectPrev, &actualPrev, &expectHash, &actualHash, &priorHash, &latestHash,
	); err != nil {
		return nil, err
	}
	deref := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	if badID == nil {
		return &AuditChainVerification{Valid: true, VerifiedRecords: total, LatestHash: deref(latestHash)}, nil
	}
	res := &AuditChainVerification{
		Valid:           false,
		VerifiedRecords: *badRN - 1,
		BrokenAtID:      *badID,
		LatestHash:      deref(priorHash),
	}
	if linkBroken != nil && *linkBroken {
		res.ExpectedHash = deref(expectPrev)
		res.ActualHash = deref(actualPrev)
		res.Reason = fmt.Sprintf("broken previous_hash link at audit record id=%d", *badID)
	} else {
		res.ExpectedHash = deref(expectHash)
		res.ActualHash = deref(actualHash)
		res.Reason = fmt.Sprintf("record_hash mismatch (tampering detected) at audit record id=%d", *badID)
	}
	return res, nil
}

func (r *pgxRepository) ListAuditLogs(ctx context.Context, actorID, action string, limit, offset int32) ([]*AuditLog, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := r.db.Query(ctx, listAuditLogsSQL, actorID, action, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	records := []*AuditLog{}
	for rows.Next() {
		rec, err := scanAuditLog(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	return records, rows.Err()
}
