package pgmo

import (
	"context"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"
)

// ============================================================
// Statements: retried reads, writes run once
// ============================================================

// A read is idempotent, so a transient failure (IsRetryable) is answered by
// running it again: query, queryRow and queryRowScan do, through withRetry.
// A write is not: a connection that breaks after the server ran the write but
// before its answer arrived fails with exactly such an error, and a retry runs
// the write twice. So a write never goes through a read helper — a write that
// reads a value back (RETURNING) uses execScan — and
// TestNoWriteGoesThroughARetryingRead holds every read helper's SQL to it.
//
// The retried unit is the whole read, rows scanned and Err checked, because
// pgx hands back Rows before the statement has run to the end: a deadlock, a
// terminated backend or a dropped connection during execution reaches the
// caller through Rows.Err. A retry starts the result over; what the failed
// attempt scanned is discarded.
//
// A statement its context cancelled fails with the server's 57014 (see
// cancel.go), never retried; each helper joins ctx's error to it
// (cancelCause), so errors.Is(err, context.Canceled) holds as well as
// IsQueryCanceled.

// retries reports whether a read on q may be retried: not on a pgx.Tx. A
// 40001 or 40P01 there has already aborted the transaction, a broken
// connection has ended it, and a fresh connection is outside it, so
// re-running the one statement that failed is wrong — only the transaction
// from its start may be retried, and that is its owner's call.
func retries(q Querier) bool {
	_, inTx := q.(pgx.Tx)
	return !inTx
}

// retryRead is withRetry when q retries, fn once otherwise.
func retryRead[T any](ctx context.Context, q Querier, fn func() (T, error)) (T, error) {
	if !retries(q) {
		return fn()
	}
	return withRetry(ctx, fn)
}

// query runs a rows-returning read on q and scans every row with scan
// (pgx.RowToStructByName, a closure around row.Scan, …), retrying the whole
// read on a transient failure. An empty result is a nil slice. The error is
// the query's, a scan's or the rows', unwrapped: the caller names the
// operation.
//
// scan runs while the rows hold their connection, and again on a retry, so
// it must not query and must have no effect beyond the value it returns.
func query[T any](ctx context.Context, q Querier, scan pgx.RowToFunc[T], sql string, args ...any) ([]T, error) {
	v, err := retryRead(ctx, q, func() ([]T, error) {
		rows, err := q.Query(ctx, sql, args...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, scan)
	})
	if len(v) == 0 {
		v = nil // pgx collects no rows as an empty, non-nil slice
	}
	return v, cancelCause(ctx, err)
}

// queryRow runs a single-row read on q and hands the row to scan, retrying
// the query and scan as one unit on a transient failure: pgx's QueryRow
// reports nothing until Scan, so the scan has to be inside the retry to be
// covered by it. No row is pgx.ErrNoRows, from scan, and never retried.
// scan is run again on a retry, so it must not query and must leave nothing
// behind but its destinations.
func queryRow(ctx context.Context, q Querier, scan func(pgx.Row) error, sql string, args ...any) error {
	_, err := retryRead(ctx, q, func() (struct{}, error) {
		return struct{}{}, scan(q.QueryRow(ctx, sql, args...))
	})
	return cancelCause(ctx, err)
}

// queryRowScan is queryRow scanning straight into dest.
func queryRowScan(ctx context.Context, q Querier, sql string, args []any, dest ...any) error {
	return queryRow(ctx, q, func(row pgx.Row) error { return row.Scan(dest...) }, sql, args...)
}

// execScan runs stmt — a write that reads a value back, an INSERT … RETURNING
// or a SELECT of a function with effects — and scans its one row into dest,
// exactly once. It is queryRowScan without the retry, and that is the whole
// point: a connection that breaks after the server ran the write but before
// the row arrived fails with an error IsRetryable accepts, and a retry would
// run the write a second time.
func execScan(ctx context.Context, q Querier, stmt string, args []any, dest ...any) error {
	return cancelCause(ctx, q.QueryRow(ctx, stmt, args...).Scan(dest...))
}

// sendText runs stmt — one statement, as written — in a transaction of its
// own on q (a savepoint when q is a pgx.Tx) and returns its one row's one
// value as text; the transaction is then rolled back, or committed when
// commit. It is EXPLAIN's (explain.go), which takes no bound parameters.
//
// stmt goes over the simple protocol, so pgx neither prepares nor caches it.
// pgx's simple protocol through Query interpolates $N arguments and refuses
// a $N it has no argument for; params says stmt holds one that must reach
// the server unbound, so it is sent on the session itself (PgConn.Exec),
// which a Querier with no pgx session behind it — pgmotest's fake — cannot
// do (ErrUnsupported). Either way the session must have
// standard_conforming_strings on, as the caller's one-statement check lexed
// the text assuming it.
//
// It is not retried here: the caller retries it as a read, or not.
func sendText(ctx context.Context, q Querier, stmt string, params, commit bool) (_ string, err error) {
	tx, err := q.Begin(ctx)
	if err != nil {
		return "", cancelCause(ctx, err)
	}
	done := false
	defer func() {
		if !done {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), txRollbackTimeout)
			_ = tx.Rollback(rctx)
			cancel()
		}
	}()

	var text string
	conn := tx.Conn()
	if conn != nil && conn.PgConn().ParameterStatus("standard_conforming_strings") != "on" {
		return "", refusalf(ErrUnsupported, "the session has standard_conforming_strings off")
	}
	switch {
	case params && conn == nil:
		return "", refusalf(ErrUnsupported, "a $N parameter can be sent unbound only on a pgx session, which this Querier has none of")
	case params:
		results, err := conn.PgConn().Exec(ctx, stmt).ReadAll()
		if err != nil {
			return "", cancelCause(ctx, err)
		}
		if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
			return "", fmt.Errorf("want one value, got %d results: %w", len(results), pgx.ErrNoRows)
		}
		text = string(results[0].Rows[0][0])
	default:
		if err := tx.QueryRow(ctx, stmt, pgx.QueryExecModeSimpleProtocol).Scan(&text); err != nil {
			return "", cancelCause(ctx, err)
		}
	}
	if commit {
		done = true
		if err := tx.Commit(ctx); err != nil {
			return "", cancelCause(ctx, err)
		}
	}
	return text, nil
}

// copySession begins a transaction on q (a savepoint when q is a pgx.Tx) for
// one COPY and returns it with its pgx session, which COPY's sub-protocol
// needs: a Querier has no CopyTo, and its CopyFrom is pgx's binary one. A
// Querier with no pgx session behind it — pgmotest's fake — has none to
// give (ErrUnsupported). The caller ends the transaction, through endCopy.
func copySession(ctx context.Context, q Querier) (pgx.Tx, *pgx.Conn, error) {
	tx, err := q.Begin(ctx)
	if err != nil {
		return nil, nil, cancelCause(ctx, err)
	}
	conn := tx.Conn()
	switch {
	case conn == nil:
		rollback(ctx, tx)
		return nil, nil, refusalf(ErrUnsupported, "COPY needs a pgx session, which this Querier has none of")
	case conn.PgConn().ParameterStatus("standard_conforming_strings") != "on":
		rollback(ctx, tx)
		return nil, nil, refusalf(ErrUnsupported, "the session has standard_conforming_strings off")
	}
	return tx, conn, nil
}

// endCopy commits tx when the COPY succeeded and rolls it back otherwise,
// returning n, or the COPY's error — or the commit's, which the server
// answers with ROLLBACK when the COPY's transaction was aborted.
func endCopy(ctx context.Context, tx pgx.Tx, n int64, err error) (int64, error) {
	if err != nil {
		rollback(ctx, tx)
		return 0, cancelCause(ctx, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, cancelCause(ctx, err)
	}
	return n, nil
}

// rollback ends tx, even after ctx has ended: the transaction has to end
// for its session to be reused.
func rollback(ctx context.Context, tx pgx.Tx) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), txRollbackTimeout)
	_ = tx.Rollback(rctx)
	cancel()
}

// copyIn runs stmt, a COPY … FROM STDIN, on q in a transaction of its own (a
// savepoint inside InTransaction), streaming r to the server as its data,
// and returns the rows the server stored. A failure — r's, the server's —
// rolls the transaction back, so nothing is stored: COPY is one statement,
// all or nothing. r is read on another goroutine (pgconn's).
//
// It is a write, sent once and never retried.
func copyIn(ctx context.Context, q Querier, stmt string, r io.Reader) (int64, error) {
	tx, conn, err := copySession(ctx, q)
	if err != nil {
		return 0, err
	}
	tag, err := conn.PgConn().CopyFrom(ctx, r, stmt)
	return endCopy(ctx, tx, tag.RowsAffected(), err)
}

// copyOut runs stmt, a COPY … TO STDOUT, on q in a transaction of its own (a
// savepoint inside InTransaction), writing the server's data to w as it
// arrives, and returns the rows the server sent. The transaction commits: a
// COPY (query) may run a query with effects, which psql's \copy keeps too.
//
// It is a read that is never retried: w has had part of the data by the time
// a failure is known, and a retry would write it again.
func copyOut(ctx context.Context, q Querier, stmt string, w io.Writer) (int64, error) {
	tx, conn, err := copySession(ctx, q)
	if err != nil {
		return 0, err
	}
	tag, err := conn.PgConn().CopyTo(ctx, w, stmt)
	return endCopy(ctx, tx, tag.RowsAffected(), err)
}
