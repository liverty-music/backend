package workflow_test

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// waitLimit bounds every wait on a workflow, so a broken runtime fails the
// test instead of hanging it.
const waitLimit = 60 * time.Second

// setupSystemDB gives the test a database of its own, a copy of the migrated
// template, with the DBOS system tables recreated empty, and returns its DSN.
// Nothing else uses the copy, so no other test, process or worktree recovers
// its pending workflows.
func setupSystemDB(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	dsn := testutil.NewDatabase(t).URL("app")

	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `DROP SCHEMA IF EXISTS dbos CASCADE`)
	require.NoError(t, err)
	require.NoError(t, conn.Close(ctx))

	// DBOS creates its tables with the SQL TestDBOSMigrationsMatchModule keeps
	// equal to the Atlas migration, so the copy's own dbos schema is replaced
	// by the one DBOS builds.
	require.NoError(t, dbos.Migrate(ctx, dsn, dbos.WithMigrateSchema(workflow.Schema)))
	return dsn
}

// newPool returns the database pool of one process. DBOS closes the pool when
// the runtime or client using it shuts down, as in production, so every
// simulated process gets its own.
func newPool(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// newLogger returns a JSON logger writing into the returned buffer.
func newLogger(t *testing.T) (*logging.Logger, *syncBuffer) {
	t.Helper()
	buf := &syncBuffer{}
	logger, err := logging.New(logging.WithWriter(buf), logging.WithFormat(logging.FormatJSON))
	require.NoError(t, err)
	return logger, buf
}

// syncBuffer is a bytes.Buffer safe for the runtime's goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// startWorker builds a runtime, lets register add the workflows, launches it
// and closes it at the end of the test unless the test closed it first.
func startWorker(t *testing.T, dsn string, register func(*workflow.Runtime)) *workflow.Runtime {
	t.Helper()
	rt, _ := startWorkerWithLogs(t, dsn, register)
	return rt
}

// startWorkerWithLogs is startWorker that also returns what the worker logs.
func startWorkerWithLogs(t *testing.T, dsn string, register func(*workflow.Runtime)) (*workflow.Runtime, *syncBuffer) {
	t.Helper()
	return startWorkerUntil(context.Background(), t, dsn, register)
}

// startWorkerUntil is startWorkerWithLogs for a worker whose process ends with
// ctx, as cmd/worker's ends with its signal context.
func startWorkerUntil(ctx context.Context, t *testing.T, dsn string, register func(*workflow.Runtime)) (*workflow.Runtime, *syncBuffer) {
	t.Helper()
	pool := newPool(t, dsn)
	logger, logs := newLogger(t)
	rt, err := workflow.NewRuntime(ctx, pool, logger)
	require.NoError(t, err)
	register(rt)
	require.NoError(t, rt.Launch())
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { _ = rt.Close() }) })
	return rt, logs
}

// shortRetries makes the failed steps of a worker retry after base, at most
// maxInterval apart.
func shortRetries(base, maxInterval time.Duration) func(*workflow.Runtime) {
	return func(rt *workflow.Runtime) { workflow.ShortenStepRetries(rt, base, maxInterval) }
}

// newClient returns a client as an API server builds it.
func newClient(t *testing.T, dsn string) *workflow.Client {
	t.Helper()
	pool := newPool(t, dsn)
	logger, _ := newLogger(t)
	c, err := workflow.NewClient(context.Background(), pool, logger)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// workflowStatus reads the stored status of the workflow id.
func workflowStatus(t *testing.T, dsn string, id string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(ctx)) }()
	var status string
	require.NoError(t, conn.QueryRow(context.Background(), `SELECT status FROM dbos.workflow_status WHERE workflow_uuid = $1`, id).Scan(&status))
	return status
}

// waitFor fails the test unless ch receives within waitLimit.
func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(waitLimit):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// @spec components/infrastructure/backend/process/durable-workflows "Worker stops between two steps"
func TestRuntime_WorkerStopsBetweenTwoSteps(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()

	var firstRuns, secondRuns atomic.Int32
	var stopping atomic.Bool
	stopping.Store(true)
	secondStarted := make(chan struct{}, 1)
	twoSteps := func(ctx context.Context, f usecase.Flow, in string) (string, error) {
		first, err := usecase.Step(ctx, f, "first", func(context.Context) (string, error) {
			firstRuns.Add(1)
			return in + "-first", nil
		})
		if err != nil {
			return "", err
		}
		return usecase.Step(ctx, f, "second", func(ctx context.Context) (string, error) {
			secondRuns.Add(1)
			if stopping.Load() {
				// The worker stops while this step runs: it never completes.
				secondStarted <- struct{}{}
				<-ctx.Done()
				return "", ctx.Err()
			}
			return first + "-second", nil
		})
	}
	register := func(rt *workflow.Runtime) { workflow.Register(rt, "two-steps", twoSteps) }

	old := startWorker(t, dsn, register)
	client := newClient(t, dsn)
	require.NoError(t, client.Start(ctx, "two-steps", "stop-between-steps", "in", usecase.WithTimeout(time.Hour)))
	waitFor(t, secondStarted, "the second step to start")
	// The step never ends, so the stop gives up waiting for it.
	workflow.ShortenDrain(old, time.Second)
	require.NoError(t, old.Close())
	assert.Equal(t, "PENDING", workflowStatus(t, dsn, "stop-between-steps"), "a stop is not a cancellation")

	stopping.Store(false)
	startWorker(t, dsn, register)
	var got string
	require.NoError(t, client.Await(ctx, "stop-between-steps", waitLimit, &got))

	assert.Equal(t, "in-first-second", got)
	assert.Equal(t, int32(1), firstRuns.Load(), "the completed first step does not run again")
	assert.Equal(t, int32(2), secondRuns.Load(), "only the interrupted second step runs again")
	assert.Equal(t, "SUCCESS", workflowStatus(t, dsn, "stop-between-steps"))
}

// DBOS records no step once its context is cancelled, not even one that
// succeeded, so a step the stop did not wait for repeats its effect.
//
// @spec components/infrastructure/backend/process/durable-workflows "Worker stops while a step runs"
func TestRuntime_WorkerStopsWhileAStepRuns(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()

	var sends, records atomic.Int32
	sending := make(chan struct{}, 1)
	release := make(chan struct{})
	sendThenRecord := func(ctx context.Context, f usecase.Flow, in string) (string, error) {
		sent, err := usecase.Step(ctx, f, "send", func(context.Context) (string, error) {
			sends.Add(1)
			sending <- struct{}{}
			<-release
			return in + "-sent", nil
		})
		if err != nil {
			return "", err
		}
		return usecase.Step(ctx, f, "record", func(context.Context) (string, error) {
			records.Add(1)
			return sent + "-recorded", nil
		})
	}
	register := func(rt *workflow.Runtime) { workflow.Register(rt, "send-then-record", sendThenRecord) }

	old := startWorker(t, dsn, register)
	client := newClient(t, dsn)
	require.NoError(t, client.Start(ctx, "send-then-record", "stop-while-sending", "in", usecase.WithTimeout(time.Hour)))
	waitFor(t, sending, "the step to start")
	// The step ends while the worker is stopping.
	time.AfterFunc(500*time.Millisecond, func() { close(release) })
	require.NoError(t, old.Close())
	assert.Equal(t, int32(0), records.Load(), "a stopping worker starts no further step")

	startWorker(t, dsn, register)
	var got string
	require.NoError(t, client.Await(ctx, "stop-while-sending", waitLimit, &got))

	assert.Equal(t, "in-sent-recorded", got)
	assert.Equal(t, int32(1), sends.Load(), "the step that ran during the stop does not run again")
	assert.Equal(t, int32(1), records.Load())
}

// A step that does not end when the stop cancels it, such as a call that ignores
// its context, is run again by the next worker: nothing is lost.
//
// @spec components/infrastructure/backend/process/structured-logging "Workflow step interrupted by a stop"
func TestRuntime_WorkerStopsWhileAStepIgnoresItsEnd(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()

	var runs atomic.Int32
	calling := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	register := func(rt *workflow.Runtime) {
		workflow.Register(rt, "deaf", func(ctx context.Context, f usecase.Flow, in string) (string, error) {
			return usecase.Step(ctx, f, "call", func(context.Context) (string, error) {
				if runs.Add(1) == 1 {
					calling <- struct{}{}
					<-release
				}
				return in + "-called", nil
			})
		})
	}

	old, logs := startWorkerWithLogs(t, dsn, register)
	workflow.ShortenDrain(old, 100*time.Millisecond)
	workflow.ShortenShutdown(old, time.Second)
	client := newClient(t, dsn)
	require.NoError(t, client.Start(ctx, "deaf", "stop-while-deaf", "in", usecase.WithTimeout(time.Hour)))
	waitFor(t, calling, "the step to start")

	require.NoError(t, old.Close(), "the worker logs an error of its shutdown at ERROR")

	assert.Contains(t, logs.String(), "a workflow step went on after the stop cancelled it")
	assert.NotContains(t, logs.String(), `"level":"ERROR"`)
	assert.Equal(t, "PENDING", workflowStatus(t, dsn, "stop-while-deaf"))

	startWorker(t, dsn, register)
	var got string
	require.NoError(t, client.Await(ctx, "stop-while-deaf", waitLimit, &got))
	assert.Equal(t, "in-called", got)
	assert.Equal(t, int32(2), runs.Load())
}

// @spec components/infrastructure/backend/process/structured-logging "Stop that hangs"
func TestRuntime_StopThatHangsOutsideAStepFails(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()

	hanging := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	rt := startWorker(t, dsn, func(rt *workflow.Runtime) {
		workflow.Register(rt, "hangs", func(context.Context, usecase.Flow, string) (string, error) {
			hanging <- struct{}{}
			<-release
			return "", nil
		})
	})
	workflow.ShortenShutdown(rt, time.Second)
	require.NoError(t, newClient(t, dsn).Start(ctx, "hangs", "hangs-outside-a-step", "in", usecase.WithTimeout(time.Hour)))
	waitFor(t, hanging, "the workflow to start")

	assert.ErrorIs(t, rt.Close(), apperr.ErrInternal)
}

// A step waiting to be retried is not running, so the stop does not wait out
// its interval.
func TestRuntime_WorkerStopsWhileAStepWaitsToBeRetried(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()

	failed := make(chan struct{}, 1)
	failing := func(ctx context.Context, f usecase.Flow, in string) (string, error) {
		return usecase.Step(ctx, f, "call", func(context.Context) (string, error) {
			failed <- struct{}{}
			return "", apperr.New(codes.Unavailable, "not reachable")
		})
	}
	register := func(rt *workflow.Runtime) {
		workflow.ShortenStepRetries(rt, time.Hour, time.Hour)
		workflow.Register(rt, "failing", failing)
	}

	rt := startWorker(t, dsn, register)
	client := newClient(t, dsn)
	require.NoError(t, client.Start(ctx, "failing", "stop-while-retrying", "in", usecase.WithTimeout(time.Hour)))
	waitFor(t, failed, "the first attempt")
	// Let the step reach its retry wait.
	time.Sleep(500 * time.Millisecond)

	start := time.Now()
	require.NoError(t, rt.Close())

	assert.Less(t, time.Since(start), 5*time.Second)
	assert.Equal(t, "PENDING", workflowStatus(t, dsn, "stop-while-retrying"))
}

// A redeploy sends SIGTERM, which cancels the context cmd/worker builds the
// runtime with, before the runtime is closed. DBOS durably cancels a workflow
// whose parent context is cancelled, so that context must never reach it.
//
// @spec components/infrastructure/backend/process/durable-workflows "Worker redeployed"
func TestRuntime_WorkerSignalledWhileAWorkflowWaits(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()

	var firstRuns atomic.Int32
	waiting := make(chan struct{}, 2)
	waits := func(ctx context.Context, f usecase.Flow, in string) (string, error) {
		first, err := usecase.Step(ctx, f, "first", func(context.Context) (string, error) {
			firstRuns.Add(1)
			return in + "-first", nil
		})
		if err != nil {
			return "", err
		}
		waiting <- struct{}{}
		if _, _, err := f.Recv(ctx, "go", waitLimit); err != nil {
			return "", err
		}
		return usecase.Step(ctx, f, "second", func(context.Context) (string, error) {
			return first + "-second", nil
		})
	}
	register := func(rt *workflow.Runtime) { workflow.Register(rt, "waits", waits) }

	signalCtx, signal := context.WithCancel(ctx)
	defer signal()
	old, _ := startWorkerUntil(signalCtx, t, dsn, register)
	client := newClient(t, dsn)
	require.NoError(t, client.Start(ctx, "waits", "signalled-while-waiting", "in", usecase.WithTimeout(time.Hour)))
	waitFor(t, waiting, "the workflow to wait")

	signal()
	require.NoError(t, old.Close())
	require.Equal(t, "PENDING", workflowStatus(t, dsn, "signalled-while-waiting"), "a redeploy is not a cancellation")

	startWorker(t, dsn, register)
	require.NoError(t, workflow.SendSignal(client, "signalled-while-waiting", "go", "go"))
	var got string
	require.NoError(t, client.Await(ctx, "signalled-while-waiting", waitLimit, &got))

	assert.Equal(t, "in-first-second", got)
	assert.Equal(t, int32(1), firstRuns.Load(), "the completed first step does not run again")
}

// A signal still ends the wait for a database that is not reachable, which
// takes up to 5 minutes.
// @spec components/infrastructure/backend/process/structured-logging "Waiting for the database"
func TestNewRuntime_SignalledWhileTheDatabaseIsUnreachable(t *testing.T) {
	t.Parallel()
	// Nothing listens on port 1.
	pool := newPool(t, "postgres://app@127.0.0.1:1/app?sslmode=disable&connect_timeout=1")
	logger, logs := newLogger(t)
	signalCtx, signal := context.WithCancel(context.Background())
	defer signal()
	time.AfterFunc(time.Second, signal)

	start := time.Now()
	_, err := workflow.NewRuntime(signalCtx, pool, logger)

	require.Error(t, err)
	assert.Contains(t, logs.String(), `"level":"WARN","msg":"failed to create system database"`)
	assert.NotContains(t, logs.String(), `"level":"ERROR"`, "the process logs the returned error")
	assert.Less(t, time.Since(start), waitLimit)
}

// @spec components/infrastructure/backend/process/durable-workflows "Same workflow started twice"
// @spec components/infrastructure/backend/process/event-delivery "Same request twice"
func TestRuntime_SameWorkflowStartedTwice(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()

	var runs atomic.Int32
	once := func(ctx context.Context, f usecase.Flow, in string) (string, error) {
		return usecase.Step(ctx, f, "only", func(context.Context) (string, error) {
			runs.Add(1)
			return "result-" + in, nil
		})
	}
	startWorker(t, dsn, func(rt *workflow.Runtime) { workflow.Register(rt, "once", once) })
	servers := []*workflow.Client{newClient(t, dsn), newClient(t, dsn)}

	results := make([]string, len(servers))
	errs := make([]error, len(servers))
	var wg sync.WaitGroup
	for i, server := range servers {
		wg.Go(func() {
			if errs[i] = server.Start(ctx, "once", "started-twice", "in", usecase.WithTimeout(time.Hour)); errs[i] != nil {
				return
			}
			errs[i] = server.Await(ctx, "started-twice", waitLimit, &results[i])
		})
	}
	wg.Wait()

	for i := range servers {
		require.NoError(t, errs[i])
		assert.Equal(t, "result-in", results[i])
	}
	assert.Equal(t, int32(1), runs.Load(), "the workflow runs once")
}

// needsAdmin reports whether a stored status is one the admin report counts.
func needsAdmin(status string) bool {
	return status == "ERROR" || status == "MAX_RECOVERY_ATTEMPTS_EXCEEDED" || status == "CANCELLED"
}

// The ten minutes are scaled down: the step fails with Unavailable on its
// first tries, spread over doubling intervals, and then succeeds.
//
// @spec components/infrastructure/backend/process/durable-workflows "Payment provider unavailable for 10 minutes"
// @spec components/infrastructure/backend/process/structured-logging "Workflow step tried again"
func TestRuntime_ProviderUnavailableThenBack(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()

	const failures = 6
	var tries atomic.Int32
	charge := func(ctx context.Context, f usecase.Flow, _ string) (string, error) {
		paid, err := usecase.Step(ctx, f, "charge", func(context.Context) (string, error) {
			if tries.Add(1) <= failures {
				return "", apperr.New(codes.Unavailable, "payment provider unavailable")
			}
			return "paid", nil
		})
		if err != nil {
			return "", err
		}
		return usecase.Step(ctx, f, "after", func(context.Context) (string, error) { return paid + "-then-issued", nil })
	}
	_, logs := startWorkerWithLogs(t, dsn, func(rt *workflow.Runtime) {
		workflow.ShortenStepRetries(rt, 10*time.Millisecond, 200*time.Millisecond)
		workflow.Register(rt, "charge", charge)
	})
	client := newClient(t, dsn)

	require.NoError(t, client.Start(ctx, "charge", "provider-back", "", usecase.WithTimeout(time.Hour)))
	var got string
	require.NoError(t, client.Await(ctx, "provider-back", waitLimit, &got))

	assert.Equal(t, "paid-then-issued", got, "the workflow continues after the step")
	assert.Equal(t, int32(failures+1), tries.Load())
	assert.False(t, needsAdmin(workflowStatus(t, dsn, "provider-back")), "nothing is reported")
	assert.Equal(t, failures, strings.Count(logs.String(), `"msg":"step failed, retrying"`), "each retry is logged")
	assert.NotContains(t, logs.String(), `"level":"ERROR"`)
}

// The 24-hour deadline is scaled down to two seconds.
//
// @spec components/infrastructure/backend/process/durable-workflows "Deadline passed"
func TestRuntime_DeadlinePassed(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()

	stuck := func(ctx context.Context, f usecase.Flow, _ string) (string, error) {
		return usecase.Step(ctx, f, "never-available", func(context.Context) (string, error) {
			return "", apperr.New(codes.Unavailable, "still unavailable")
		})
	}
	startWorker(t, dsn, func(rt *workflow.Runtime) {
		workflow.ShortenStepRetries(rt, 10*time.Millisecond, 100*time.Millisecond)
		workflow.Register(rt, "stuck", stuck)
	})
	client := newClient(t, dsn)

	require.NoError(t, client.Start(ctx, "stuck", "deadline-passed", "", usecase.WithDeadline(time.Now().Add(2*time.Second))))
	var got string
	err := client.Await(ctx, "deadline-passed", waitLimit, &got)

	require.Error(t, err, "the workflow stops")
	assert.Empty(t, got, "it has no result")
	assert.True(t, needsAdmin(workflowStatus(t, dsn, "deadline-passed")), "it is reported for an admin, status %s", workflowStatus(t, dsn, "deadline-passed"))
}

// @spec components/infrastructure/backend/process/durable-workflows "API server restarts"
func TestRuntime_APIServerRestarts(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()

	release := make(chan struct{})
	started := make(chan struct{}, 1)
	slow := func(ctx context.Context, f usecase.Flow, _ string) (string, error) {
		return usecase.Step(ctx, f, "slow", func(context.Context) (string, error) {
			started <- struct{}{}
			<-release
			return "finished", nil
		})
	}
	startWorker(t, dsn, func(rt *workflow.Runtime) { workflow.Register(rt, usecase.WorkflowRefundOrder, slow) })

	// The API server that starts the workflow goes away while it runs.
	pool := asRole(t, dsn, "admin_console_api")
	server := workflow.NewProcessClient(&rdb.Database{Pool: rdb.NewTracedPool(pool, "test-db", "localhost")})
	require.NoError(t, server.Start(ctx, usecase.WorkflowRefundOrder, "outlives-its-starter", "", usecase.WithTimeout(time.Hour)))
	waitFor(t, started, "the workflow to run")
	pool.Close()
	close(release)

	var got string
	require.NoError(t, processClient(t, dsn, "admin_console_api").Await(ctx, "outlives-its-starter", waitLimit, &got))
	assert.Equal(t, "finished", got, "the workflow keeps running in the worker")
}

// @spec components/infrastructure/backend/process/durable-workflows "Replayed after a deadline"
func TestRuntime_ReplayedAfterTheDeadlineOfAStartedWorkflow(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()

	var stopping atomic.Bool
	stopping.Store(true)
	waiting := make(chan struct{}, 1)
	var deadline atomic.Value
	parent := func(ctx context.Context, f usecase.Flow, in string) (string, error) {
		end, err := usecase.Step(ctx, f, "deadline", func(context.Context) (time.Time, error) {
			return time.Now().Add(2 * time.Second), nil
		})
		if err != nil {
			return "", err
		}
		deadline.Store(end)
		if err := f.Start(ctx, "child", "child-of-"+in, in, usecase.WithDeadline(end)); err != nil {
			return "", err
		}
		return usecase.Step(ctx, f, "after", func(ctx context.Context) (string, error) {
			if stopping.Load() {
				waiting <- struct{}{}
				<-ctx.Done()
				return "", ctx.Err()
			}
			return in + "-done", nil
		})
	}
	child := func(context.Context, usecase.Flow, string) (string, error) { return "", nil }
	register := func(rt *workflow.Runtime) {
		workflow.Register(rt, "parent", parent)
		workflow.Register(rt, "child", child)
	}

	old := startWorker(t, dsn, register)
	client := newClient(t, dsn)
	require.NoError(t, client.Start(ctx, "parent", "replayed-late", "in", usecase.WithTimeout(time.Hour)))
	waitFor(t, waiting, "the step after the start")
	workflow.ShortenDrain(old, time.Second)
	require.NoError(t, old.Close())
	time.Sleep(time.Until(deadline.Load().(time.Time)) + 100*time.Millisecond)

	stopping.Store(false)
	startWorker(t, dsn, register)
	var got string
	require.NoError(t, client.Await(ctx, "replayed-late", waitLimit, &got))

	assert.Equal(t, "in-done", got)
}

// A run started before the status read left its step holds that step, and has
// to keep reading it.
//
// Not parallel: it changes how every run of the process reads its status.
func TestRuntime_RunStartedWithARecordedStatusReadIsTakenUp(t *testing.T) {
	restore := workflow.ReadOwnStatusAsBefore()
	t.Cleanup(restore)
	dsn := setupSystemDB(t)
	ctx := context.Background()

	var stopping atomic.Bool
	stopping.Store(true)
	started := make(chan struct{}, 1)
	oneStep := func(ctx context.Context, f usecase.Flow, in string) (string, error) {
		return usecase.Step(ctx, f, "only", func(ctx context.Context) (string, error) {
			if stopping.Load() {
				started <- struct{}{}
				<-ctx.Done()
				return "", ctx.Err()
			}
			return in, nil
		})
	}
	register := func(rt *workflow.Runtime) { workflow.Register(rt, "recorded-status", oneStep) }

	old := startWorker(t, dsn, register)
	client := newClient(t, dsn)
	require.NoError(t, client.Start(ctx, "recorded-status", "started-before", "in", usecase.WithTimeout(time.Hour)))
	waitFor(t, started, "the step to start")
	workflow.ShortenDrain(old, time.Second)
	require.NoError(t, old.Close())

	restore()
	stopping.Store(false)
	startWorker(t, dsn, register)
	var got string
	require.NoError(t, client.Await(ctx, "started-before", waitLimit, &got))

	assert.Equal(t, "in", got)
}
