package workflow_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/usecase"
)

// writtenRows returns a system database with an empty table written, the pool
// a repository would write it through, and a count of its rows.
func writtenRows(t *testing.T) (dsn string, pool *rdb.TracedPool, count func() int) {
	t.Helper()
	dsn = setupSystemDB(t)
	raw := newPool(t, dsn)
	_, err := raw.Exec(context.Background(), "CREATE TABLE written (value text)")
	require.NoError(t, err)
	return dsn, rdb.NewTracedPool(raw, "test", "localhost"), func() int {
		var n int
		require.NoError(t, raw.QueryRow(context.Background(), "SELECT count(*) FROM written").Scan(&n))
		return n
	}
}

// insertTwice writes a row on the pool and another in a transaction of its
// own, as repository methods do.
func insertTwice(ctx context.Context, pool *rdb.TracedPool) error {
	if _, err := pool.Exec(ctx, "INSERT INTO written VALUES ('pool')"); err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "INSERT INTO written VALUES ('own transaction')"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// @spec components/infrastructure/backend/process/durable-workflows "Worker killed after a database write"
func TestRuntime_WorkerStopsInATransactionStep(t *testing.T) {
	dsn, pool, count := writtenRows(t)
	ctx := context.Background()

	var stopping atomic.Bool
	stopping.Store(true)
	written := make(chan struct{}, 1)
	write := func(ctx context.Context, f usecase.Flow, in string) (string, error) {
		return usecase.Transaction(ctx, f, "write", func(ctx context.Context) (string, error) {
			if err := insertTwice(ctx, pool); err != nil {
				return "", err
			}
			if stopping.Load() {
				// The worker stops before the step is recorded.
				written <- struct{}{}
				<-ctx.Done()
				return "", ctx.Err()
			}
			return in, nil
		})
	}
	register := func(rt *workflow.Runtime) { workflow.Register(rt, "write", write) }

	old := startWorker(t, dsn, register)
	client := newClient(t, dsn)
	require.NoError(t, client.Start(ctx, "write", "stopped-in-write", "in", usecase.WithTimeout(time.Hour)))
	waitFor(t, written, "the rows to be written")
	workflow.ShortenDrain(old, time.Second)
	require.NoError(t, old.Close())

	stopping.Store(false)
	startWorker(t, dsn, register)
	var got string
	require.NoError(t, client.Await(ctx, "stopped-in-write", waitLimit, &got))

	assert.Equal(t, 2, count(), "the two rows of one run")
	assert.Equal(t, "in", got, "the result of the first run")
}

func TestRuntime_FailedTransactionStepLeavesNothingWritten(t *testing.T) {
	dsn, pool, count := writtenRows(t)
	ctx := context.Background()

	fail := func(ctx context.Context, f usecase.Flow, _ string) (string, error) {
		return usecase.Transaction(ctx, f, "write", func(ctx context.Context) (string, error) {
			if err := insertTwice(ctx, pool); err != nil {
				return "", err
			}
			return "", apperr.New(codes.Internal, "failed after writing")
		})
	}
	startWorker(t, dsn, func(rt *workflow.Runtime) { workflow.Register(rt, "fail", fail) })
	client := newClient(t, dsn)
	require.NoError(t, client.Start(ctx, "fail", "failed-write", "", usecase.WithTimeout(time.Hour)))

	var got string
	err := client.Await(ctx, "failed-write", waitLimit, &got)

	require.ErrorIs(t, err, apperr.ErrInternal)
	assert.Equal(t, 0, count())
}

// A transaction step waiting to be tried again holds no transaction, which
// would keep a connection and its locks for up to an hour.
//
// Not parallel: it changes the retry intervals of the process.
func TestRuntime_TransactionStepWaitsOutsideATransaction(t *testing.T) {
	defer workflow.ShortenStepRetries(3*time.Second, 3*time.Second)()
	dsn, pool, count := writtenRows(t)
	ctx := context.Background()

	var tries atomic.Int32
	failed := make(chan struct{}, 1)
	write := func(ctx context.Context, f usecase.Flow, in string) (string, error) {
		return usecase.Transaction(ctx, f, "write", func(ctx context.Context) (string, error) {
			if err := insertTwice(ctx, pool); err != nil {
				return "", err
			}
			if tries.Add(1) == 1 {
				failed <- struct{}{}
				return "", apperr.New(codes.Unavailable, "busy")
			}
			return in, nil
		})
	}
	startWorker(t, dsn, func(rt *workflow.Runtime) { workflow.Register(rt, "wait", write) })
	client := newClient(t, dsn)
	require.NoError(t, client.Start(ctx, "wait", "waits", "in", usecase.WithTimeout(time.Hour)))
	waitFor(t, failed, "the first try to fail")
	time.Sleep(time.Second)

	// The step's transaction runs fn under a savepoint, so its last statement
	// names it. DBOS's own short transactions do not.
	var open int
	require.NoError(t, newPool(t, dsn).QueryRow(ctx,
		"SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND state LIKE 'idle in transaction%' AND query LIKE '%SAVEPOINT dbos_step%'").Scan(&open))
	assert.Zero(t, open, "no transaction is open while the step waits")

	var got string
	require.NoError(t, client.Await(ctx, "waits", waitLimit, &got))
	assert.Equal(t, "in", got)
	assert.Equal(t, 2, count(), "the rows of the try that succeeded")
}

func TestClient_StartWithoutADeadlineIsRefused(t *testing.T) {
	dsn := setupSystemDB(t)
	client := newClient(t, dsn)

	err := client.Start(context.Background(), "no-deadline", "started-without-one", "in")

	require.ErrorIs(t, err, apperr.ErrInvalidArgument)
	assert.ErrorContains(t, err, "no deadline")
}

// A scheduled run that cannot finish ends by its timeout, in error, so an
// admin hears of it: DBOS cannot store a deadline on a scheduled run.
//
// Not parallel: it changes the retry intervals of the process.
func TestRuntime_ScheduledRunEndsByItsTimeout(t *testing.T) {
	defer workflow.ShortenStepRetries(500*time.Millisecond, 500*time.Millisecond)()
	dsn := setupSystemDB(t)
	ctx := context.Background()

	scheduled := func(ctx context.Context, f usecase.Flow, _ time.Time) (int, error) {
		return usecase.Step(ctx, f, "never passes", func(context.Context) (int, error) {
			return 0, apperr.New(codes.Unavailable, "database down")
		})
	}
	startWorker(t, dsn, func(rt *workflow.Runtime) {
		workflow.RegisterSchedule(rt, "stuck", "0 0 0 1 1 *", 2*time.Second, scheduled)
	})
	client := newClient(t, dsn)
	id, err := workflow.TriggerSchedule(client, "stuck")
	require.NoError(t, err)

	var got int
	err = client.Await(ctx, id, waitLimit, &got)

	require.Error(t, err)
	assert.NotErrorIs(t, err, context.DeadlineExceeded, "the await did not time out: the run ended")
}

// A step recorded by a function step replays under the same name as a
// transaction step, so a workflow that moves a database-only step to
// Transaction needs no Patched: a run recorded before keeps its result.
func TestRuntime_RunRecordedAsAStepReplaysAsATransactionStep(t *testing.T) {
	dsn, pool, count := writtenRows(t)
	ctx := context.Background()

	secondStarted := make(chan struct{}, 1)
	var transactions atomic.Int32
	before := func(ctx context.Context, f usecase.Flow, in string) (string, error) {
		first, err := usecase.Step(ctx, f, "first", func(ctx context.Context) (string, error) {
			return in + "-first", insertOne(ctx, pool)
		})
		if err != nil {
			return "", err
		}
		return usecase.Step(ctx, f, "second", func(ctx context.Context) (string, error) {
			secondStarted <- struct{}{}
			<-ctx.Done()
			return first, ctx.Err()
		})
	}
	after := func(ctx context.Context, f usecase.Flow, in string) (string, error) {
		first, err := usecase.Transaction(ctx, f, "first", func(ctx context.Context) (string, error) {
			transactions.Add(1)
			return in + "-first", insertOne(ctx, pool)
		})
		if err != nil {
			return "", err
		}
		return usecase.Step(ctx, f, "second", func(context.Context) (string, error) { return first + "-second", nil })
	}

	old := startWorker(t, dsn, func(rt *workflow.Runtime) { workflow.Register(rt, "moved", before) })
	client := newClient(t, dsn)
	require.NoError(t, client.Start(ctx, "moved", "recorded-as-a-step", "in", usecase.WithTimeout(time.Hour)))
	waitFor(t, secondStarted, "the second step to start")
	workflow.ShortenDrain(old, time.Second)
	require.NoError(t, old.Close())

	startWorker(t, dsn, func(rt *workflow.Runtime) { workflow.Register(rt, "moved", after) })
	var got string
	require.NoError(t, client.Await(ctx, "recorded-as-a-step", waitLimit, &got))

	assert.Equal(t, "in-first-second", got)
	assert.Zero(t, transactions.Load(), "the recorded step does not run again")
	assert.Equal(t, 1, count())
}

func insertOne(ctx context.Context, pool *rdb.TracedPool) error {
	_, err := pool.Exec(ctx, "INSERT INTO written VALUES ('one')")
	return err
}
