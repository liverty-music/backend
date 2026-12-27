package workflow_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The issuing step loses a deadlock once: it fails with the error the
// database layer makes of SQLSTATE 40P01 (rdb's pgErrorCodes, checked by
// TestToAppErr_TransactionRollbackIsUnavailable), and succeeds when it runs
// again. The production retry interval is kept, so the test also shows the
// second try comes a second after the first.
//
// @spec components/infrastructure/backend/process/database-conflicts "Workflow step loses a deadlock"
func TestRuntime_StepLosesADeadlock(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()

	var tries atomic.Int32
	var firstTry, secondTry atomic.Int64
	issue := func(ctx context.Context, f usecase.Flow, _ string) (string, error) {
		return usecase.Step(ctx, f, "issue", func(context.Context) (string, error) {
			if tries.Add(1) == 1 {
				firstTry.Store(time.Now().UnixNano())
				deadlock := &pgconn.PgError{Code: "40P01", Message: "deadlock detected"}
				return "", apperr.Wrap(deadlock, codes.Unavailable, "failed to issue the order's tickets")
			}
			secondTry.Store(time.Now().UnixNano())
			return "issued", nil
		})
	}
	startWorker(t, dsn, func(rt *workflow.Runtime) { workflow.Register(rt, "issue", issue) })
	client := newClient(t, dsn)

	require.NoError(t, client.Start(ctx, "issue", "deadlock-once", "", usecase.WithTimeout(time.Hour)))
	var got string
	require.NoError(t, client.Await(ctx, "deadlock-once", waitLimit, &got))

	assert.Equal(t, "issued", got, "the tickets are issued")
	assert.Equal(t, int32(2), tries.Load(), "the step runs twice")
	assert.GreaterOrEqual(t, time.Duration(secondTry.Load()-firstTry.Load()), 900*time.Millisecond, "the second try comes about a second later")
	assert.False(t, needsAdmin(workflowStatus(t, dsn, "deadlock-once")), "nothing is reported")
}
