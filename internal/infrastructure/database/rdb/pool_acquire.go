package rdb

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// PoolOption configures the pool of a process.
type PoolOption func(*poolOptions)

// poolOptions is what the [PoolOption] values of one pool ask for.
type poolOptions struct {
	// waitLimit is how long a call waits for a connection; zero is as long as
	// its context lets it.
	waitLimit time.Duration
	// parameters are the PostgreSQL settings of every connection, by name.
	parameters map[string]string
}

func poolOptionsOf(opts []PoolOption) poolOptions {
	o := poolOptions{parameters: map[string]string{}}
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// WithConnectionWaitLimit makes a call wait at most limit for a connection and
// then fail with Unavailable, so that the calls a server cannot answer do not
// hold back those it can. It covers only the wait: what runs on the connection
// keeps the time of its call. API servers set it; the workflow worker and the
// jobs, which nobody waits for, do not.
func WithConnectionWaitLimit(limit time.Duration) PoolOption {
	return func(o *poolOptions) { o.waitLimit = limit }
}

// WithLockWaitLimit makes a statement wait at most limit for each lock another
// transaction holds, and then fail with Unavailable. API servers set it: a
// person waits for their answer. The workflow worker and the jobs do not,
// because DBOS does not try again to record a workflow's result after it, and
// the workflow would stay pending. Only [New] applies it: a pool made outside
// New has its connections already configured.
func WithLockWaitLimit(limit time.Duration) PoolOption {
	return func(o *poolOptions) { o.parameters["lock_timeout"] = pgMilliseconds(limit) }
}

// pgMilliseconds writes d as PostgreSQL reads a time setting.
func pgMilliseconds(d time.Duration) string {
	return fmt.Sprintf("%dms", d.Milliseconds())
}

// Acquire takes a connection from the pool, the one way every call of tp takes
// one: within the wait limit, when tp has one and somebody waits for the
// call's answer (see [usecase.MustFinish]).
//
// # Possible errors
//
//   - Unavailable: no connection became free within the limit. The error wraps
//     [usecase.ErrNoFreeConnection] when other calls held a connection, and
//     the failed wait when none did: then no connection could be made.
//   - the error of ctx, or of the failed connection attempt, unchanged.
func (tp *TracedPool) Acquire(ctx context.Context) (*Conn, error) {
	if tp.waitLimit == 0 || usecase.HasToFinish(ctx) {
		return tp.take(ctx)
	}
	wait, cancel := context.WithTimeout(ctx, tp.waitLimit)
	defer cancel()
	conn, err := tp.take(wait)
	switch {
	case err == nil, ctx.Err() != nil, wait.Err() == nil:
		return conn, err
	case tp.held.Load() > 0:
		// Calls are being served: this one waited for its turn, or for a
		// connection that is being made again.
		return nil, apperr.Wrap(usecase.ErrNoFreeConnection, codes.Unavailable,
			fmt.Sprintf("waited %s for a database connection", tp.waitLimit))
	default:
		return nil, apperr.Wrap(err, codes.Unavailable,
			fmt.Sprintf("no database connection could be made within %s", tp.waitLimit))
	}
}

// allInUse reports whether every connection the pool may hold is taken by a
// caller.
//
// The pool's own count of acquired connections does not tell: it keeps a
// connection that is being closed, which for one whose server no longer
// answers takes 15 seconds and no caller has it.
func (tp *TracedPool) allInUse() bool {
	return tp.held.Load() >= tp.inner.Config().MaxConns
}

// take acquires a connection from the pool and counts it as held by a caller.
func (tp *TracedPool) take(ctx context.Context) (*Conn, error) {
	conn, err := tp.inner.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	tp.held.Add(1)
	return &Conn{Conn: conn, held: &tp.held}, nil
}

// Conn is a connection a caller of a [TracedPool] holds until Release or
// Hijack.
type Conn struct {
	*pgxpool.Conn
	held *atomic.Int32 // nil once the caller gave the connection back
}

// Release gives the connection back to the pool. Further calls do nothing.
func (c *Conn) Release() {
	c.giveBack()
	c.Conn.Release()
}

// Hijack takes the connection out of the pool, for a caller that closes it
// itself. It must not follow Release.
func (c *Conn) Hijack() *pgx.Conn {
	c.giveBack()
	return c.Conn.Hijack()
}

func (c *Conn) giveBack() {
	if c.held != nil {
		c.held.Add(-1)
		c.held = nil
	}
}

// BeginTx starts a transaction with txOptions on a connection taken with
// [TracedPool.Acquire]. Its queries carry no span; [TracedPool.Begin] returns
// a transaction whose queries do.
func (tp *TracedPool) BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error) {
	conn, err := tp.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := conn.BeginTx(ctx, txOptions)
	if err != nil {
		conn.Release()
		return nil, err
	}
	return &pooledTx{Tx: tx, conn: conn}, nil
}

// The types below give a connection back to the pool when its work is done, as
// the ones [pgxpool.Pool] returns do.

// pooledTx releases its connection when the transaction ends.
type pooledTx struct {
	pgx.Tx
	conn *Conn
}

// Commit commits the transaction and releases the connection.
func (t *pooledTx) Commit(ctx context.Context) error {
	defer t.release()
	return t.Tx.Commit(ctx)
}

// Rollback rolls the transaction back and releases the connection. After
// Commit it does nothing but return [pgx.ErrTxClosed].
func (t *pooledTx) Rollback(ctx context.Context) error {
	defer t.release()
	return t.Tx.Rollback(ctx)
}

func (t *pooledTx) release() {
	if t.conn != nil {
		t.conn.Release()
		t.conn = nil
	}
}

// pooledRows releases its connection when the rows are closed, which they are
// after the last row and after a failed read.
type pooledRows struct {
	pgx.Rows
	conn *Conn
}

// Close closes the rows and releases the connection.
func (r *pooledRows) Close() {
	r.Rows.Close()
	if r.conn != nil {
		r.conn.Release()
		r.conn = nil
	}
}

// Next reads the next row.
func (r *pooledRows) Next() bool {
	next := r.Rows.Next()
	if !next {
		r.Close()
	}
	return next
}

// Scan reads the values of the current row into dest.
func (r *pooledRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	if err != nil {
		r.Close()
	}
	return err
}

// Values returns the values of the current row.
func (r *pooledRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	if err != nil {
		r.Close()
	}
	return values, err
}

// pooledRow releases its connection when the row is scanned.
type pooledRow struct {
	row  pgx.Row
	conn *Conn
}

// Scan reads the row into dest and releases the connection.
func (r *pooledRow) Scan(dest ...any) error {
	defer func() {
		if r.conn != nil {
			r.conn.Release()
			r.conn = nil
		}
	}()
	return r.row.Scan(dest...)
}

// failedRow is the row of a query that did not run.
type failedRow struct{ err error }

// Scan returns why the query did not run.
func (r failedRow) Scan(...any) error { return r.err }

// query runs sql on a connection of its own.
func (tp *TracedPool) query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	conn, err := tp.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, sql, args...)
	if err != nil {
		conn.Release()
		return nil, err
	}
	return &pooledRows{Rows: rows, conn: conn}, nil
}

// queryRow runs sql, which returns at most one row, on a connection of its own.
func (tp *TracedPool) queryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	conn, err := tp.Acquire(ctx)
	if err != nil {
		return failedRow{err: err}
	}
	return &pooledRow{row: conn.QueryRow(ctx, sql, args...), conn: conn}
}

// exec runs sql on a connection of its own.
func (tp *TracedPool) exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	conn, err := tp.Acquire(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer conn.Release()
	return conn.Exec(ctx, sql, args...)
}
