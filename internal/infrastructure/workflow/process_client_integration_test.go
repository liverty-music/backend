package workflow_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// asRole returns a pool whose sessions are signed in as role, as a process
// whose database user holds that role.
func asRole(t *testing.T, dsn, role string) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET SESSION AUTHORIZATION "+pgx.Identifier{role}.Sanitize())
		return err
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// processClient returns the workflow client of the process with role.
func processClient(t *testing.T, dsn, role string) *workflow.ProcessClient {
	t.Helper()
	return workflow.NewProcessClient(&rdb.Database{Pool: rdb.NewTracedPool(asRole(t, dsn, role), "test-db", "localhost")})
}

type refundResult struct {
	Order string
}

// refusal is what a test workflow fails with.
const refusal = "the Order cannot be refunded"

// refunds registers a workflow named refund-order that fails for the order
// "refused" and runs a step that stays unavailable for the order "unavailable".
func refunds(runs *atomic.Int32) func(*workflow.Runtime) {
	return func(rt *workflow.Runtime) {
		workflow.Register(rt, usecase.WorkflowRefundOrder, func(ctx context.Context, f usecase.Flow, order string) (refundResult, error) {
			runs.Add(1)
			switch order {
			case "refused":
				return refundResult{}, apperr.New(codes.FailedPrecondition, refusal)
			case "unavailable":
				_, err := f.Step(ctx, "charge", func(context.Context) ([]byte, error) {
					return nil, apperr.New(codes.Unavailable, "no answer")
				}, usecase.WithMaxTries(2), usecase.WithRetryInterval(time.Millisecond))
				return refundResult{}, err
			}
			return refundResult{Order: order}, nil
		})
	}
}

func count(t *testing.T, dsn, query string, args ...any) int {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(ctx)) }()
	var n int
	require.NoError(t, conn.QueryRow(ctx, query, args...).Scan(&n))
	return n
}

// @spec components/infrastructure/backend/process/database-privileges "Workflow of its duties"
func TestProcessClient_StartsAndAwaitsItsWorkflows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testutil.NewDatabase(t).URL("app")
	var runs atomic.Int32
	rt := startWorker(t, dsn, refunds(&runs))
	admin := processClient(t, dsn, "admin_console_api")

	t.Run("success, once for a repeated start", func(t *testing.T) {
		require.NoError(t, admin.Start(ctx, usecase.WorkflowRefundOrder, "refund:1", "1", usecase.WithTimeout(time.Hour)))
		var got refundResult
		require.NoError(t, admin.Await(ctx, "refund:1", waitLimit, &got))
		before := runs.Load()
		require.NoError(t, admin.Start(ctx, usecase.WorkflowRefundOrder, "refund:1", "1", usecase.WithTimeout(time.Hour)))
		require.NoError(t, admin.Await(ctx, "refund:1", waitLimit, &got))

		assert.Equal(t, refundResult{Order: "1"}, got)
		assert.Equal(t, before, runs.Load())
	})

	t.Run("a refusal with its code", func(t *testing.T) {
		require.NoError(t, admin.Start(ctx, usecase.WorkflowRefundOrder, "refund:refused", "refused", usecase.WithTimeout(time.Hour)))

		err := admin.Await(ctx, "refund:refused", waitLimit, nil)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.ErrorIs(t, err, usecase.ErrWorkflowFailed)
		assert.ErrorContains(t, err, refusal)
	})

	t.Run("the code of a step that ran out of tries", func(t *testing.T) {
		require.NoError(t, admin.Start(ctx, usecase.WorkflowRefundOrder, "refund:unavailable", "unavailable", usecase.WithTimeout(time.Hour)))

		err := admin.Await(ctx, "refund:unavailable", waitLimit, nil)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.ErrorIs(t, err, usecase.ErrWorkflowFailed)
	})

	t.Run("a run the worker started", func(t *testing.T) {
		require.NoError(t, rt.Start(ctx, usecase.WorkflowRefundOrder, "refund:worker", "2", usecase.WithTimeout(time.Hour)))
		require.NoError(t, rt.Start(ctx, usecase.WorkflowRefundOrder, "refund:worker-refused", "refused", usecase.WithTimeout(time.Hour)))

		var got refundResult
		require.NoError(t, admin.Await(ctx, "refund:worker", waitLimit, &got))
		err := admin.Await(ctx, "refund:worker-refused", waitLimit, nil)

		assert.Equal(t, refundResult{Order: "2"}, got)
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.ErrorIs(t, err, usecase.ErrWorkflowFailed)
	})

	t.Run("the id of another workflow", func(t *testing.T) {
		require.NoError(t, admin.Start(ctx, usecase.WorkflowDeleteUser, "shared-id", "u", usecase.WithDelay(time.Hour), usecase.WithTimeout(time.Hour)))

		err := admin.Start(ctx, usecase.WorkflowRefundOrder, "shared-id", "1", usecase.WithTimeout(time.Hour))

		assert.ErrorIs(t, err, apperr.ErrAborted)
	})

	t.Run("a wait that ends before the workflow", func(t *testing.T) {
		require.NoError(t, admin.Start(ctx, usecase.WorkflowRefundOrder, "refund:later", "3", usecase.WithDelay(time.Hour), usecase.WithTimeout(time.Hour)))

		err := admin.Await(ctx, "refund:later", time.Second, nil)

		assert.ErrorIs(t, err, apperr.ErrDeadlineExceeded)
		assert.NotErrorIs(t, err, usecase.ErrWorkflowFailed)
	})
}

// The queue, its key, the priority and the trace of a start reach the engine.
func TestProcessClient_StartRecordsItsOptions(t *testing.T) {
	ctx := context.Background()
	dsn := testutil.NewDatabase(t).URL("app")
	previous := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(previous) })
	traced := trace.ContextWithSpanContext(ctx, trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceFlags: trace.FlagsSampled,
	}))

	require.NoError(t, processClient(t, dsn, "fan_api").Start(traced, usecase.WorkflowChangeFollowPlan, "change:1", "in",
		usecase.InOrderOf("sub_1"), usecase.WithPriority(3), usecase.WithDeadline(time.Now().Add(time.Hour))))

	assert.Equal(t, 1, count(t, dsn, `
		SELECT count(*) FROM dbos.workflow_status
		WHERE workflow_uuid = 'change:1' AND name = 'change-follow-plan' AND config_name = 'change-follow-plan'
		  AND status = 'ENQUEUED' AND queue_name = 'in-order' AND queue_partition_key = 'sub_1' AND priority = 3
		  AND application_version = '1' AND application_name = 'liverty-music-backend'
		  AND workflow_timeout_ms BETWEEN 3500000 AND 3600000
		  AND attributes ->> 'traceparent' LIKE '00-01000000000000000000000000000000-%'`))
}

// @spec components/infrastructure/backend/process/database-privileges "Workflow of another process"
// @spec components/infrastructure/backend/process/database-privileges "Result of another process's workflow"
// @spec components/infrastructure/backend/process/database-privileges "Process writes the records of the workflow engine"
func TestProcessClient_IsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testutil.NewDatabase(t).URL("app")
	var runs atomic.Int32
	startWorker(t, dsn, refunds(&runs))
	admin := processClient(t, dsn, "admin_console_api")
	require.NoError(t, admin.Start(ctx, usecase.WorkflowRefundOrder, "refund:1", "1", usecase.WithTimeout(time.Hour)))
	require.NoError(t, admin.Await(ctx, "refund:1", waitLimit, nil))

	for _, role := range []string{"fan_api", "organizer_console_api"} {
		client := processClient(t, dsn, role)

		err := client.Start(ctx, usecase.WorkflowRefundOrder, "refund:"+role, "1", usecase.WithTimeout(time.Hour))
		assertRefused(t, err, role)
	}
	// The refund does not exist for a process that may not start one. The fan
	// API reads the results of its own workflows; the organizer console API
	// reads none, so the database refuses it whatever id it asks for.
	for _, id := range []string{"refund:1", "refund:unknown"} {
		err := processClient(t, dsn, "fan_api").Await(ctx, id, time.Second, nil)
		assert.ErrorIs(t, err, apperr.ErrNotFound, id)

		err = processClient(t, dsn, "organizer_console_api").Await(ctx, id, time.Second, nil)
		assertRefused(t, err, id)
	}
	assert.Zero(t, count(t, dsn, `SELECT count(*) FROM dbos.workflow_status WHERE workflow_uuid LIKE 'refund:%_api'`))

	for name, query := range map[string]string{
		"reads a record":   `SELECT 1 FROM dbos.workflow_status`,
		"deletes a record": `DELETE FROM dbos.workflow_status`,
		"starts by name":   `SELECT app.enqueue_process_workflow('refund-order', 'x', '1', 'default', 1000, 0, 0, NULL, NULL)`,
		"uses the engine":  `SELECT dbos.enqueue_workflow('refund-order', 'default')`,
	} {
		for _, role := range []string{"fan_api", "sales_reminders", "reception_api"} {
			_, err := asRole(t, dsn, role).Exec(ctx, query)
			assertRefused(t, err, role+" "+name)
		}
	}
}

// assertRefused fails the test unless the database refused for a missing
// privilege.
func assertRefused(t *testing.T, err error, what string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if assert.ErrorAs(t, err, &pgErr, what) {
		assert.Equal(t, "42501", pgErr.Code, what)
	}
}

// A run started through a function records its failures in the portable
// format; a resumed run reads a recorded step's failure with the same code.
func TestProcessClient_ResumedRunReadsTheCodeOfARecordedStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testutil.NewDatabase(t).URL("app")

	var stopping atomic.Bool
	stopping.Store(true)
	blocked := make(chan struct{}, 1)
	register := func(rt *workflow.Runtime) {
		workflow.Register(rt, usecase.WorkflowRefundOrder, func(ctx context.Context, f usecase.Flow, _ string) (string, error) {
			_, stepErr := f.Step(ctx, "refuse", func(context.Context) ([]byte, error) {
				return nil, apperr.New(codes.PermissionDenied, refusal)
			})
			_, txErr := f.Transaction(ctx, "refuse-in-transaction", func(context.Context) ([]byte, error) {
				return nil, apperr.New(codes.NotFound, refusal)
			})
			if _, err := f.Step(ctx, "wait", func(ctx context.Context) ([]byte, error) {
				if stopping.Load() {
					blocked <- struct{}{}
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return nil, nil
			}); err != nil {
				return "", err
			}
			if stepErr == nil || txErr == nil {
				return "", apperr.New(codes.Internal, "a recorded failure was lost")
			}
			return codeOf(stepErr).String() + "," + codeOf(txErr).String(), nil
		})
	}
	old := startWorker(t, dsn, register)
	admin := processClient(t, dsn, "admin_console_api")
	require.NoError(t, admin.Start(ctx, usecase.WorkflowRefundOrder, "resumed", "in", usecase.WithTimeout(time.Hour)))
	waitFor(t, blocked, "the last step to start")
	workflow.ShortenDrain(old, time.Second)
	require.NoError(t, old.Close())

	stopping.Store(false)
	startWorker(t, dsn, register)
	var got string
	require.NoError(t, admin.Await(ctx, "resumed", waitLimit, &got))

	assert.Equal(t, "permission_denied,not_found", got)
}

// codeOf is the apperr code err carries.
func codeOf(err error) codes.Code {
	if appErr, ok := errors.AsType[*apperr.AppErr](err); ok {
		return appErr.Code
	}
	return codes.Unknown
}
