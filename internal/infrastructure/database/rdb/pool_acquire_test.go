package rdb_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/testutil/dbproxy"
	"github.com/liverty-music/backend/internal/testutil/unreachable"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// limitedPool returns a pool of maxConns connections on a database of the
// test's own, whose calls wait at most 3 seconds for one, as an API server's.
func limitedPool(t *testing.T, maxConns int32, opts ...rdb.PoolOption) (*rdb.TracedPool, *pgxpool.Pool) {
	t.Helper()
	return tracedPool(t, testutil.NewDatabase(t).URL("app"), maxConns, opts...)
}

func tracedPool(t *testing.T, url string, maxConns int32, opts ...rdb.PoolOption) (*rdb.TracedPool, *pgxpool.Pool) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(url)
	require.NoError(t, err)
	cfg.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return rdb.NewTracedPool(pool, "test-db", "localhost", opts...), pool
}

// setupContext is for the calls that set a test up: they wait for a connection
// past a pool's wait limit, which a slow machine can reach while it is still
// making one, before the test has begun.
func setupContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := usecase.MustFinish(context.Background(), time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// holdAll takes every connection of tp, as that many calls do, and returns the
// function that gives them back. It is a test's setup, so it takes them without
// tp's wait limit (see [setupContext]).
func holdAll(t *testing.T, tp *rdb.TracedPool) (release func()) {
	t.Helper()
	ctx := setupContext(t)
	var conns []*rdb.Conn
	for range tp.Raw().Config().MaxConns {
		conn, err := tp.Acquire(ctx)
		require.NoError(t, err)
		conns = append(conns, conn)
	}
	release = func() {
		for _, c := range conns {
			c.Release()
		}
		conns = nil
	}
	t.Cleanup(release)
	return release
}

// apiCalls are the ways a call takes a connection of the pool.
var apiCalls = map[string]func(context.Context, *rdb.TracedPool) error{
	"Query": func(ctx context.Context, tp *rdb.TracedPool) error {
		rows, err := tp.Query(ctx, `SELECT 1`)
		if err != nil {
			return err
		}
		rows.Close()
		return rows.Err()
	},
	"QueryRow": func(ctx context.Context, tp *rdb.TracedPool) error {
		var one int
		return tp.QueryRow(ctx, `SELECT 1`).Scan(&one)
	},
	"Exec": func(ctx context.Context, tp *rdb.TracedPool) error {
		_, err := tp.Exec(ctx, `SELECT 1`)
		return err
	},
	"Begin": func(ctx context.Context, tp *rdb.TracedPool) error {
		tx, err := tp.Begin(ctx)
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	},
	"BeginTx": func(ctx context.Context, tp *rdb.TracedPool) error {
		tx, err := tp.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			return err
		}
		return tx.Rollback(ctx)
	},
}

func TestTracedPool_ConnectionWaitLimit(t *testing.T) {
	t.Parallel()
	const limit = 3 * time.Second

	// @spec components/infrastructure/backend/process/request-time-limits "No connection becomes free"
	t.Run("fail a call with Unavailable after 3 seconds while every connection stays in use", func(t *testing.T) {
		t.Parallel()
		tp, _ := limitedPool(t, 2, rdb.WithConnectionWaitLimit(limit))
		holdAll(t, tp)

		for name, call := range apiCalls {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				start := time.Now()

				err := call(ctx, tp)

				assert.ErrorIs(t, err, apperr.ErrUnavailable)
				assert.ErrorIs(t, err, usecase.ErrNoFreeConnection)
				assert.InDelta(t, limit.Seconds(), time.Since(start).Seconds(), 1.5)
				assert.NoError(t, ctx.Err(), "the call's own time is not over")
			})
		}
	})

	// @spec components/infrastructure/backend/process/request-time-limits "A connection becomes free in time"
	t.Run("answer a call whose connection becomes free after 1 second", func(t *testing.T) {
		t.Parallel()
		tp, _ := limitedPool(t, 1, rdb.WithConnectionWaitLimit(limit))
		release := holdAll(t, tp)
		released := make(chan struct{})
		timer := time.AfterFunc(time.Second, func() { release(); close(released) })
		defer timer.Stop()

		var one int
		err := tp.QueryRow(context.Background(), `SELECT 1`).Scan(&one)

		require.NoError(t, err)
		assert.Equal(t, 1, one)
		<-released
	})

	// @spec components/infrastructure/backend/process/request-time-limits "Slow query"
	t.Run("answer a call whose query takes 5 seconds", func(t *testing.T) {
		t.Parallel()
		tp, _ := limitedPool(t, 1, rdb.WithConnectionWaitLimit(limit))

		var slept bool
		err := tp.QueryRow(context.Background(), `SELECT pg_sleep(5) IS NOT NULL`).Scan(&slept)

		require.NoError(t, err)
		assert.True(t, slept)
	})

	// @spec components/infrastructure/backend/process/request-time-limits "A job finds every connection in use"
	t.Run("wait longer than 3 seconds without a limit, as the worker and the jobs do", func(t *testing.T) {
		t.Parallel()
		tp, _ := limitedPool(t, 1)
		release := holdAll(t, tp)
		released := make(chan struct{})
		timer := time.AfterFunc(limit+500*time.Millisecond, func() { release(); close(released) })
		defer timer.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		for name, call := range apiCalls {
			require.NoError(t, call(ctx, tp), name)
		}
		<-released
	})

	// @spec components/infrastructure/backend/process/request-time-limits "The caller's time ends while waiting for a connection"
	t.Run("leave a call its own error when its time ends before the limit", func(t *testing.T) {
		t.Parallel()
		tp, _ := limitedPool(t, 1, rdb.WithConnectionWaitLimit(limit))
		holdAll(t, tp)
		// A caller that gives a call 1 second.
		oneSecond := func() context.Context {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			t.Cleanup(cancel)
			return ctx
		}

		_, err := tp.Exec(oneSecond(), `SELECT 1`)
		_, repoErr := rdb.NewArtistRepository(&rdb.Database{Pool: tp}, nil).Get(oneSecond(), "019a0000-0000-7000-8000-0000000000b1")

		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.NotErrorIs(t, err, usecase.ErrNoFreeConnection)
		// The code a repository gives the call.
		assert.ErrorIs(t, repoErr, apperr.ErrDeadlineExceeded)
		assert.NotErrorIs(t, repoErr, apperr.ErrUnavailable)
	})

	t.Run("say that no connection could be made when none is held and none is made in time", func(t *testing.T) {
		t.Parallel()
		clone := testutil.NewDatabase(t)
		proxy := dbproxy.Start(t, clone.Port)
		through := clone
		through.Port = proxy.Port()
		tp, _ := tracedPool(t, through.URL("app"), 2, rdb.WithConnectionWaitLimit(time.Second))
		t.Cleanup(proxy.Stop) // before the pool closes, which waits for the connections
		proxy.Silence()

		_, err := tp.Exec(context.Background(), `SELECT 1`)
		_, repoErr := rdb.NewArtistRepository(&rdb.Database{Pool: tp}, nil).Get(context.Background(), "019a0000-0000-7000-8000-0000000000b1")

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.NotErrorIs(t, err, usecase.ErrNoFreeConnection)
		// The wait ended, not the call's time: a repository keeps the code.
		assert.ErrorIs(t, repoErr, apperr.ErrUnavailable)
		assert.NotErrorIs(t, repoErr, apperr.ErrDeadlineExceeded)
	})

	t.Run("say that no connection was free when one is still being made at the limit", func(t *testing.T) {
		t.Parallel()
		clone := testutil.NewDatabase(t)
		proxy := dbproxy.Start(t, clone.Port)
		through := clone
		through.Port = proxy.Port()
		tp, _ := tracedPool(t, through.URL("app"), 2, rdb.WithConnectionWaitLimit(time.Second))
		t.Cleanup(proxy.Stop) // before the pool closes, which waits for the connections
		held, err := tp.Acquire(setupContext(t))
		require.NoError(t, err)
		defer held.Release()
		proxy.Silence() // the second connection is never ready

		_, err = tp.Exec(context.Background(), `SELECT 1`)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.ErrorIs(t, err, usecase.ErrNoFreeConnection)
	})

	// @spec components/infrastructure/backend/process/request-time-limits "Work that has to finish"
	t.Run("let work that has to finish wait past the limit", func(t *testing.T) {
		t.Parallel()
		tp, _ := limitedPool(t, 1, rdb.WithConnectionWaitLimit(100*time.Millisecond))
		release := holdAll(t, tp)
		released := make(chan struct{})
		timer := time.AfterFunc(500*time.Millisecond, func() { release(); close(released) })
		defer timer.Stop()
		ctx, cancel := usecase.MustFinish(context.Background(), 10*time.Second)
		defer cancel()

		_, err := tp.Exec(ctx, `SELECT 1`)

		require.NoError(t, err)
		<-released
	})

	t.Run("fail with Unavailable, not for want of a free one, when no connection can be made", func(t *testing.T) {
		t.Parallel()
		tp, _ := tracedPool(t, "postgres://test-user@"+unreachable.Host(t)+"/postgres?sslmode=disable", 1,
			rdb.WithConnectionWaitLimit(limit))

		err := tp.QueryRow(context.Background(), `SELECT 1`).Scan(new(int))

		require.Error(t, err)
		assert.NotErrorIs(t, err, usecase.ErrNoFreeConnection)
		assert.True(t, rdb.IsConnectionFailure(err), "%v", err)
	})
}

// A connection goes back to the pool however its work ends.
func TestTracedPool_ReleasesItsConnections(t *testing.T) {
	t.Parallel()
	// A limit no machine reaches: the test is about giving connections back, not
	// about the wait.
	tp, pool := limitedPool(t, 2, rdb.WithConnectionWaitLimit(time.Minute))
	ctx := context.Background()
	const three = `SELECT generate_series(1, 3)`

	tests := []struct {
		name string
		use  func(t *testing.T)
	}{
		{name: "rows read to the end without Close", use: func(t *testing.T) {
			rows, err := tp.Query(ctx, three)
			require.NoError(t, err)
			n := 0
			for rows.Next() {
				n++
			}
			require.NoError(t, rows.Err())
			assert.Equal(t, 3, n)
		}},
		{name: "rows closed before the end, twice", use: func(t *testing.T) {
			rows, err := tp.Query(ctx, three)
			require.NoError(t, err)
			require.True(t, rows.Next())
			rows.Close()
			rows.Close()
		}},
		{name: "rows collected", use: func(t *testing.T) {
			rows, err := tp.Query(ctx, three)
			require.NoError(t, err)
			got, err := pgx.CollectRows(rows, pgx.RowTo[int])
			require.NoError(t, err)
			assert.Equal(t, []int{1, 2, 3}, got)
		}},
		{name: "rows whose value cannot be scanned", use: func(t *testing.T) {
			rows, err := tp.Query(ctx, three)
			require.NoError(t, err)
			require.True(t, rows.Next())
			assert.Error(t, rows.Scan(new(time.Time)))
		}},
		{name: "a query that fails", use: func(t *testing.T) {
			_, err := tp.Query(ctx, `SELECT nothing`)
			assert.Error(t, err)
		}},
		{name: "a row that is not there", use: func(t *testing.T) {
			err := tp.QueryRow(ctx, `SELECT 1 WHERE false`).Scan(new(int))
			assert.ErrorIs(t, err, pgx.ErrNoRows)
		}},
		{name: "a failed statement", use: func(t *testing.T) {
			_, err := tp.Exec(ctx, `SELECT nothing`)
			assert.Error(t, err)
		}},
		{name: "a committed transaction rolled back afterwards", use: func(t *testing.T) {
			tx, err := tp.Begin(ctx)
			require.NoError(t, err)
			require.NoError(t, tx.Commit(ctx))
			assert.ErrorIs(t, tx.Rollback(ctx), pgx.ErrTxClosed)
		}},
		{name: "a rolled back transaction with a savepoint", use: func(t *testing.T) {
			tx, err := tp.Begin(ctx)
			require.NoError(t, err)
			nested, err := tx.Begin(ctx)
			require.NoError(t, err)
			require.NoError(t, nested.Commit(ctx))
			assert.EqualValues(t, 1, pool.Stat().AcquiredConns(), "the savepoint gives nothing back")
			require.NoError(t, tx.Rollback(ctx))
		}},
	}
	// One after the other: each leaves the pool with no connection in use.
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.use(t)
			assert.Zero(t, pool.Stat().AcquiredConns())
		})
	}
}

func TestTracedPool_Ping(t *testing.T) {
	t.Parallel()

	t.Run("say that no connection was free when ctx ends while every one is in use", func(t *testing.T) {
		t.Parallel()
		tp, _ := limitedPool(t, 2)
		holdAll(t, tp)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		assert.ErrorIs(t, tp.Ping(ctx), usecase.ErrNoFreeConnection)
	})

	t.Run("wait past the limit of other calls", func(t *testing.T) {
		t.Parallel()
		tp, _ := limitedPool(t, 1, rdb.WithConnectionWaitLimit(100*time.Millisecond))
		release := holdAll(t, tp)
		released := make(chan struct{})
		timer := time.AfterFunc(500*time.Millisecond, func() { release(); close(released) })
		defer timer.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		assert.NoError(t, tp.Ping(ctx))
		<-released
	})

	t.Run("fail otherwise when the database refuses connections", func(t *testing.T) {
		t.Parallel()
		tp, _ := tracedPool(t, "postgres://test-user@"+unreachable.Host(t)+"/postgres?sslmode=disable", 1)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		err := tp.Ping(ctx)

		require.Error(t, err)
		assert.NotErrorIs(t, err, usecase.ErrNoFreeConnection)
	})

	t.Run("not count a connection the pool is still closing as in use", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		clone := testutil.NewDatabase(t)
		proxy := dbproxy.Start(t, clone.Port)
		through := clone
		through.Port = proxy.Port()
		tp, pool := tracedPool(t, through.URL("app"), 1)
		t.Cleanup(proxy.Stop) // before the pool closes, which waits for the connection
		require.NoError(t, tp.Ping(ctx))
		proxy.Silence()
		call, cancelCall := context.WithTimeout(ctx, time.Second)
		defer cancelCall()
		_, err := tp.Exec(call, `SELECT 1`)
		require.Error(t, err)
		require.EqualValues(t, 1, pool.Stat().AcquiredConns(), "the pool is still closing the connection")
		wait, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()

		err = tp.Ping(wait)

		require.Error(t, err)
		assert.NotErrorIs(t, err, usecase.ErrNoFreeConnection)
	})
}
