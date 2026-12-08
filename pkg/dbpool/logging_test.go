package dbpool

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failingExecutor struct {
	err error
}

func (f *failingExecutor) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, f.err
}

func (f *failingExecutor) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return &failingRow{err: f.err}
}

func (f *failingExecutor) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, f.err
}

func (f *failingExecutor) Begin(_ context.Context) (pgx.Tx, error) {
	return nil, f.err
}

type failingRow struct {
	err error
}

func (r *failingRow) Scan(_ ...any) error {
	return r.err
}

type okExecutor struct{}

func (okExecutor) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) { return nil, nil }
func (okExecutor) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row        { return &failingRow{err: nil} }
func (okExecutor) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (okExecutor) Begin(_ context.Context) (pgx.Tx, error) { return nil, nil }

// captureSlog redirects the default slog logger into a buffer for the
// duration of the test and returns the captured output.
func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buf
}

func TestWithLoggingNilReturnsNil(t *testing.T) {
	assert.Nil(t, WithLogging(nil, "workforce"))
}

func TestWithLoggingLogsQueryFailures(t *testing.T) {
	buf := captureSlog(t)
	dbErr := errors.New("connection refused: pgbouncer")
	wrapped := WithLogging(&failingExecutor{err: dbErr}, "workforce")

	_, err := wrapped.Query(context.Background(), "SELECT 1", 1)
	require.Error(t, err)
	output := buf.String()
	assert.Contains(t, output, "domain database operation failed")
	assert.Contains(t, output, "domain=workforce")
	assert.Contains(t, output, "operation=Query")
	assert.Contains(t, output, "connection refused")
}

func TestWithLoggingLogsExecAndBeginFailures(t *testing.T) {
	buf := captureSlog(t)
	dbErr := errors.New("pool exhausted")
	wrapped := WithLogging(&failingExecutor{err: dbErr}, "ops")

	_, err := wrapped.Exec(context.Background(), "DELETE FROM ops.audit_logs")
	require.Error(t, err)
	_, err = wrapped.Begin(context.Background())
	require.Error(t, err)

	output := buf.String()
	assert.Contains(t, output, "operation=Exec")
	assert.Contains(t, output, "operation=Begin")
	assert.Contains(t, output, "domain=ops")
}

func TestWithLoggingLogsQueryRowScanFailures(t *testing.T) {
	buf := captureSlog(t)
	dbErr := errors.New("server closed the connection unexpectedly")
	wrapped := WithLogging(&failingExecutor{err: dbErr}, "core_invest")

	row := wrapped.QueryRow(context.Background(), "SELECT stream_id FROM core_invest.camera_streams")
	err := row.Scan(new(string))
	require.Error(t, err)
	output := buf.String()
	assert.Contains(t, output, "operation=QueryRow")
	assert.Contains(t, output, "server closed the connection unexpectedly")
}

func TestWithLoggingSilentOnSuccessAndErrNoRows(t *testing.T) {
	buf := captureSlog(t)
	wrapped := WithLogging(okExecutor{}, "facilities")

	_, err := wrapped.Query(context.Background(), "SELECT 1")
	require.NoError(t, err)
	scanErr := wrapped.QueryRow(context.Background(), "SELECT 1").Scan(new(string))
	assert.NoError(t, scanErr)

	noRows := WithLogging(&failingExecutor{err: pgx.ErrNoRows}, "facilities")
	scanErr = noRows.QueryRow(context.Background(), "SELECT 1").Scan(new(string))
	assert.ErrorIs(t, scanErr, pgx.ErrNoRows)

	assert.Empty(t, buf.String(), "successes and pgx.ErrNoRows must not emit error logs")
}

func TestSummarizeSQLTruncatesAndNormalizes(t *testing.T) {
	long := "SELECT   " + strings.Repeat("column,", 40) + " id FROM table"
	summary := summarizeSQL(long)
	assert.True(t, strings.HasSuffix(summary, "..."))
	assert.LessOrEqual(t, len(summary), 99+3)
	assert.NotContains(t, summary, "\n")

	assert.Equal(t, "SELECT id FROM t", summarizeSQL("SELECT  id\n  FROM t"))
}