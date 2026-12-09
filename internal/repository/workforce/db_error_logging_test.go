package workforce

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"syscall"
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

// TestDBFailureEmitsStructuredErrorLog verifies Phase 12 (7.51): when the
// pgxpool executor fails (e.g. PgBouncer unreachable), the repository call
// surfaces the error and the dbpool logging wrapper emits a structured
// slog.Error diagnostic instead of failing silently.
func TestDBFailureEmitsStructuredErrorLog(t *testing.T) {
	buf := captureDefaultSlog(t)
	dbErr := fmt.Errorf("dial tcp 10.43.0.15:5432: connect: %w", syscall.ECONNREFUSED)
	repo := NewRepository(dbpool.WithLogging(&loggingStubExecutor{err: dbErr}, "workforce"))

	employees, err := repo.ListEmployees(context.Background(), "", "")
	require.Error(t, err)
	assert.Nil(t, employees)
	assert.ErrorIs(t, err, dbErr)

	output := buf.String()
	assert.Contains(t, output, "domain database operation failed")
	assert.Contains(t, output, "domain=workforce")
	assert.Contains(t, output, "operation=Query")
	assert.Contains(t, output, "error_class=connection_refused")
}