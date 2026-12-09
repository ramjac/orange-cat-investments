package ops

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/orange-cat-investments/oci/pkg/dbpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type loggingStubExecutor struct{ err error }

func (s *loggingStubExecutor) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, s.err
}

func (s *loggingStubExecutor) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return &loggingStubRow{err: s.err}
}

func (s *loggingStubExecutor) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, s.err
}

func (s *loggingStubExecutor) Begin(_ context.Context) (pgx.Tx, error) {
	return nil, s.err
}

type loggingStubRow struct{ err error }

func (r *loggingStubRow) Scan(_ ...any) error {
	return r.err
}

func captureDefaultSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buf
}

// TestDBFailureEmitsStructuredErrorLog verifies Phase 12 (7.51): pgxpool
// failures in the ops repository (e.g. PgBouncer scaled to 0) emit a
// structured slog.Error diagnostic through the dbpool logging wrapper.
func TestDBFailureEmitsStructuredErrorLog(t *testing.T) {
	buf := captureDefaultSlog(t)
	dbErr := fmt.Errorf("server closed the connection unexpectedly: %w", io.ErrUnexpectedEOF)
	repo := NewRepository(dbpool.WithLogging(&loggingStubExecutor{err: dbErr}, "ops"))

	ticket, err := repo.AcknowledgeITTicket(context.Background(), "ticket-001", "emp-human-frank")
	require.Error(t, err)
	assert.Nil(t, ticket)

	output := buf.String()
	assert.Contains(t, output, "domain database operation failed")
	assert.Contains(t, output, "domain=ops")
	assert.Contains(t, output, "error_class=unexpected_eof")
}