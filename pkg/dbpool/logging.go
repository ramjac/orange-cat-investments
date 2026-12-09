package dbpool

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Executor is the minimal SQL surface consumed by the Domain API repositories.
// Both *pgxpool.Pool and the ops DBExecutor test doubles satisfy it, and
// WithLogging wraps any implementation with structured failure diagnostics.
type Executor interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Begin(ctx context.Context) (pgx.Tx, error)
}

// WithLogging wraps exec with structured slog.Error diagnostics for every
// failed database operation (Phase 12 / 7.51). Before this wrapper existed,
// Domain APIs logged zero error lines when PgBouncer was unreachable: pgxpool
// failures propagated silently to gRPC callers. The wrapper guarantees a
// correlated, vendor-neutral log line per failed Query/QueryRow/Exec/Begin so
// pool, PgBouncer, and credential failures are visible in cluster logs.
//
// Only the executor boundary is logged; statements inside a returned pgx.Tx
// surface their errors to callers unchanged. The SQL fragment is truncated to
// the first statement prefix for correlation only — bound argument values are
// never logged (CWE-532).
func WithLogging(exec Executor, domain string) Executor {
	if exec == nil {
		return nil
	}
	return &loggingExecutor{exec: exec, domain: domain}
}

type loggingExecutor struct {
	exec   Executor
	domain string
}

func (l *loggingExecutor) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := l.exec.Query(ctx, sql, args...)
	if err != nil {
		l.logFailure("Query", sql, err)
		return rows, err
	}
	if rows == nil {
		return nil, nil
	}
	return &loggingRows{Rows: rows, log: l.rowLogger("Query", sql)}, nil
}

func (l *loggingExecutor) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	// pgx.Row defers the error until Scan; wrap it so failures are logged
	// even when callers ignore the Scan error contract.
	row := l.exec.QueryRow(ctx, sql, args...)
	return &loggingRow{Row: row, log: l.rowLogger("QueryRow", sql)}
}

func (l *loggingExecutor) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := l.exec.Exec(ctx, sql, args...)
	l.logFailure("Exec", sql, err)
	return tag, err
}

func (l *loggingExecutor) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := l.exec.Begin(ctx)
	l.logFailure("Begin", "BEGIN", err)
	return tx, err
}

func (l *loggingExecutor) logFailure(operation, sql string, err error) {
	if err == nil || errors.Is(err, pgx.ErrNoRows) {
		return
	}
	class, sqlState := classifyDBError(err)
	attrs := []any{
		"domain", l.domain,
		"operation", operation,
		"sql", summarizeSQL(sql),
		"error_class", class,
	}
	if sqlState != "" {
		attrs = append(attrs, "sqlstate", sqlState)
	}
	slog.Error("domain database operation failed", attrs...)
}

func (l *loggingExecutor) rowLogger(operation, sql string) func(error) {
	return func(err error) {
		// ErrNoRows is an expected control-flow result for single-row
		// lookups, not an infrastructure failure; logFailure skips it.
		l.logFailure(operation, sql, err)
	}
}

// classifyDBError maps a database error to an allowlisted error class and
// optional 5-character SQLSTATE code without ever emitting raw error strings
// (which can include bound parameter values or echoed user input, CWE-532).
func classifyDBError(err error) (string, string) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return classifySQLState(pgErr.Code), pgErr.Code
	}
	var connectErr *pgconn.ConnectError
	if errors.As(err, &connectErr) {
		return "connect_error", ""
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "context_deadline_exceeded", ""
	case errors.Is(err, context.Canceled):
		return "context_canceled", ""
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused", ""
	case errors.Is(err, syscall.ECONNRESET):
		return "connection_reset", ""
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected_eof", ""
	case errors.Is(err, pgx.ErrTxClosed):
		return "tx_closed", ""
	case errors.Is(err, pgx.ErrTxCommitRollback):
		return "tx_commit_rollback", ""
	case errors.Is(err, pgx.ErrTooManyRows):
		return "too_many_rows", ""
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() {
			return "network_timeout", ""
		}
		return "network_error", ""
	}
	return "database_error", ""
}

func classifySQLState(code string) string {
	if len(code) < 2 {
		return "pg_error"
	}
	switch code[:2] {
	case "08":
		return "pg_connection"
	case "22":
		return "pg_data"
	case "23":
		return "pg_integrity"
	case "28":
		return "pg_auth"
	case "40":
		return "pg_tx_rollback"
	case "53":
		return "pg_insufficient_resources"
	case "57":
		return "pg_operator_intervention"
	default:
		return "pg_error"
	}
}

type loggingRow struct {
	pgx.Row
	log func(error)
}

func (r *loggingRow) Scan(dest ...any) error {
	err := r.Row.Scan(dest...)
	r.log(err)
	return err
}

// loggingRows wraps pgx.Rows so deferred iteration errors surfaced via Next(),
// Scan(), Err(), or Close() are logged once through the allowlisted logger.
type loggingRows struct {
	pgx.Rows
	log    func(error)
	logged atomic.Bool
}

func (r *loggingRows) logOnce(err error) {
	if err == nil || errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if r.logged.CompareAndSwap(false, true) {
		r.log(err)
	}
}

func (r *loggingRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.logOnce(r.Rows.Err())
	return false
}

func (r *loggingRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	r.logOnce(err)
	return err
}

func (r *loggingRows) Err() error {
	err := r.Rows.Err()
	r.logOnce(err)
	return err
}

func (r *loggingRows) Close() {
	r.logOnce(r.Rows.Err())
	r.Rows.Close()
	r.logOnce(r.Rows.Err())
}

func summarizeSQL(sql string) string {
	trimmed := strings.Join(strings.Fields(sql), " ")
	if len(trimmed) > 96 {
		return trimmed[:96] + "..."
	}
	return trimmed
}