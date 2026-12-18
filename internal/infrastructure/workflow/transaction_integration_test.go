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

// @spec components/infrastructure/backend/process/durable-workflows "Worker stops while a database write runs"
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
	require.NoError(t, client.Start(ctx, "write", "stopped-in-write", "in"))
	waitFor(t, written, "the rows to be written")
	workflow.ShortenDrain(old, time.Second)
	require.NoError(t, old.Close())

	stopping.Store(false)
	startWorker(t, dsn, register)
	var got string
	require.NoError(t, client.Await(ctx, "stopped-in-write", waitLimit, &got))

	assert.Equal(t, 2, count(), "the two rows of one run")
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
	require.NoError(t, client.Start(ctx, "fail", "failed-write", ""))

	var got string
	err := client.Await(ctx, "failed-write", waitLimit, &got)

	require.ErrorIs(t, err, apperr.ErrInternal)
	assert.Equal(t, 0, count())
}
