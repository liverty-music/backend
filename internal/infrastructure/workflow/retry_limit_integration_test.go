package workflow_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/usecase"
)

// The limit [usecase.WithMaxInterval] sets on the wait between two tries is
// kept by the engine: a step that fails many times in a row is still tried
// again within the limit, so it succeeds soon after the service answers again.
// The limit here is far below the 1 minute the issue of a Won resale entry
// sets (TestOrderUseCase_IssueResaleEntry_RetryInterval), so the test does not
// wait minutes. Without the limit the waits double from 10 ms and the twelfth
// try comes after 20 seconds.
//
// @spec components/usecase/order/issue "Provider reachable again before admission opens"
// @spec components/usecase/order/issue "Provider unreachable right after the charge"
func TestRuntime_StepRetryLimit(t *testing.T) {
	t.Parallel()
	const (
		failures = 11
		limit    = 100 * time.Millisecond
	)
	dsn := setupSystemDB(t)
	ctx := context.Background()

	var mu sync.Mutex
	var tries []time.Time
	issue := func(ctx context.Context, f usecase.Flow, _ string) (string, error) {
		return usecase.Step(ctx, f, "capture", func(context.Context) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			tries = append(tries, time.Now())
			if len(tries) <= failures {
				return "", apperr.New(codes.Unavailable, "the payment provider cannot be reached")
			}
			return "charged", nil
		}, usecase.WithRetryInterval(10*time.Millisecond), usecase.WithMaxInterval(limit))
	}
	startWorker(t, dsn, func(rt *workflow.Runtime) { workflow.Register(rt, "issue", issue) })
	client := newClient(t, dsn)

	require.NoError(t, client.Start(ctx, "issue", "retry-limit", "", usecase.WithTimeout(time.Hour)))
	var got string
	require.NoError(t, client.Await(ctx, "retry-limit", waitLimit, &got))

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, "charged", got)
	require.Len(t, tries, failures+1)
	// DBOS adds no more than a fraction to a wait; the margin allows for a
	// loaded machine and stays far below the unlimited waits.
	assert.Less(t, tries[failures].Sub(tries[failures-1]), limit+2*time.Second, "the last wait is the limit")
	assert.Less(t, tries[failures].Sub(tries[0]), failures*limit+5*time.Second, "no wait grows past the limit")
}
