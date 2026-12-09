package dbpool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"syscall"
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
	dbErr := fmt.Errorf("dial tcp pgbouncer: %w", syscall.ECONNREFUSED)
	wrapped := WithLogging(&failingExecutor{err: dbErr}, "workforce")

	_, err := wrapped.Query(context.Background(), "SELECT 1", 1)
	require.Error(t, err)
	output := buf.String()
	assert.Contains(t, output, "domain database operation failed")
	assert.Contains(t, output, "domain=workforce")
	assert.Contains(t, output, "operation=Query")
	assert.Contains(t, output, "error_class=connection_refused")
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
	assert.Contains(t, output, "error_class=database_error")
}

func TestWithLoggingLogsQueryRowScanFailures(t *testing.T) {
	buf := captureSlog(t)
	dbErr := fmt.Errorf("server closed connection: %w", io.ErrUnexpectedEOF)
	wrapped := WithLogging(&failingExecutor{err: dbErr}, "core_invest")

	row := wrapped.QueryRow(context.Background(), "SELECT stream_id FROM core_invest.camera_streams")
	err := row.Scan(new(string))
	require.Error(t, err)
	output := buf.String()
	assert.Contains(t, output, "operation=QueryRow")
	assert.Contains(t, output, "error_class=unexpected_eof")
}

func TestWithLoggingRedactsRawErrorPayloads(t *testing.T) {
	buf := captureSlog(t)

	// PostgreSQL errors can echo invalid input values in Message/Detail.
	pgErr := &pgconn.PgError{
		Code:    "22P02",
		Message: `invalid input syntax for type uuid: "secret-ssn-123-45-6789"`,
		Detail:  `Key (token)=(super-secret-bearer-token) already exists.`,
	}
	wrappedPG := WithLogging(&failingExecutor{err: pgErr}, "workforce")
	_, err := wrappedPG.Exec(context.Background(), "UPDATE workforce.employees SET email = $1")
	require.Error(t, err)

	// pgx encoding errors include the offending bound argument value.
	encErr := errors.New(`cannot encode "top-secret-password" into text`)
	wrappedEnc := WithLogging(&failingExecutor{err: encErr}, "core_invest")
	scanErr := wrappedEnc.QueryRow(context.Background(), "SELECT id FROM core_invest.accounts").Scan(new(string))
	require.Error(t, scanErr)

	output := buf.String()
	assert.Contains(t, output, "error_class=pg_data")
	assert.Contains(t, output, "sqlstate=22P02")
	assert.Contains(t, output, "error_class=database_error")
	assert.NotContains(t, output, "secret-ssn-123-45-6789")
	assert.NotContains(t, output, "super-secret-bearer-token")
	assert.NotContains(t, output, "top-secret-password")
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

type stubRows struct {
	pgx.Rows
	err    error
	closed bool
}

func (s *stubRows) Next() bool         { return false }
func (s *stubRows) Err() error         { return s.err }
func (s *stubRows) Close()             { s.closed = true }
func (s *stubRows) Scan(...any) error  { return s.err }

type rowsExecutor struct {
	rows pgx.Rows
}

func (r *rowsExecutor) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return r.rows, nil
}
func (r *rowsExecutor) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return &failingRow{}
}
func (r *rowsExecutor) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (r *rowsExecutor) Begin(_ context.Context) (pgx.Tx, error) { return nil, nil }

func TestWithLoggingLogsDeferredQueryRowsErrorOnce(t *testing.T) {
	buf := captureSlog(t)
	rowErr := fmt.Errorf("stream dropped: %w", syscall.ECONNRESET)
	stub := &stubRows{err: rowErr}
	wrapped := WithLogging(&rowsExecutor{rows: stub}, "workforce")

	rows, err := wrapped.Query(context.Background(), "SELECT id FROM workforce.employees")
	require.NoError(t, err)
	require.NotNil(t, rows)

	assert.False(t, rows.Next())
	assert.ErrorIs(t, rows.Err(), rowErr)
	rows.Close()
	assert.True(t, stub.closed)

	output := buf.String()
	assert.Equal(t, 1, strings.Count(output, "domain database operation failed"), "deferred row error must be logged exactly once")
	assert.Contains(t, output, "domain=workforce")
	assert.Contains(t, output, "operation=Query")
	assert.Contains(t, output, "error_class=connection_reset")
}

func TestSummarizeSQLTruncatesAndNormalizes(t *testing.T) {
	long := "SELECT   " + strings.Repeat("column,", 40) + " id FROM table"
	summary := summarizeSQL(long)
	assert.True(t, strings.HasSuffix(summary, "..."))
	assert.LessOrEqual(t, len(summary), 99+3)
	assert.NotContains(t, summary, "\n")

	assert.Equal(t, "SELECT id FROM t", summarizeSQL("SELECT  id\n  FROM t"))
}