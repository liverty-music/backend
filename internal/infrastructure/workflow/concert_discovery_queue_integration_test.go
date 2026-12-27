package workflow_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/usecase"
)

// Runs of create-from-discovered and of the removal of empty Series share the
// concert-discovery queue, so a worker runs one of them at a time. The
// workflows here only record their start and wait, since what is under test is
// the queue, registered with the name and concurrency the workflow worker uses.
// Of the batch scenario this covers the waiting only: that the later batch
// then adds its Artist to the Event it finds is the ordinary handling of
// another Artist's slot, tested with CreateFromDiscovered.
//
// @spec components/usecase/concert/create-from-discovered "Two Artists of one concert found together"
// @spec components/usecase/series/remove-empty-discovered-series "Batch being processed"
func TestConcertDiscoveryQueue_OneAtATime(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)

	var (
		mu      sync.Mutex
		started []string
	)
	startedRuns := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), started...)
	}
	// Each run waits until the test lets one run end.
	release := make(chan struct{})
	run := func(ctx context.Context, _ usecase.Flow, name string) (struct{}, error) {
		mu.Lock()
		started = append(started, name)
		mu.Unlock()
		select {
		case <-release:
		case <-ctx.Done():
		}
		return struct{}{}, nil
	}
	startWorker(t, dsn, func(rt *workflow.Runtime) {
		require.NoError(t, rt.RegisterQueue(usecase.ConcertDiscoveryQueue, usecase.ConcertDiscoveryQueueConcurrency))
		workflow.Register(rt, usecase.WorkflowCreateFromDiscovered, run)
		workflow.Register(rt, usecase.WorkflowRemoveEmptyDiscoveredSeries, run)
	})
	t.Cleanup(func() { close(release) })
	client := newClient(t, dsn)

	runs := []struct{ workflowName, name string }{
		{usecase.WorkflowCreateFromDiscovered, "batch of artist A"},
		{usecase.WorkflowCreateFromDiscovered, "batch of artist B"},
		{usecase.WorkflowRemoveEmptyDiscoveredSeries, "removal of empty series"},
	}
	for i, r := range runs {
		require.NoError(t, client.Start(context.Background(), r.workflowName,
			fmt.Sprintf("%s:%d", r.workflowName, i), r.name,
			usecase.WithQueue(usecase.ConcertDiscoveryQueue), usecase.WithTimeout(time.Hour)))
	}

	for n := 1; n <= len(runs); n++ {
		require.Eventually(t, func() bool { return len(startedRuns()) >= n }, waitLimit, 100*time.Millisecond,
			"run %d starts once the one before it has ended", n)
		// Longer than the queue's polling interval, so a second slot would
		// have been taken by now.
		assert.Never(t, func() bool { return len(startedRuns()) > n }, 3*time.Second, 100*time.Millisecond,
			"no other run starts while run %d is processed", n)
		release <- struct{}{}
	}
	assert.ElementsMatch(t, []string{"batch of artist A", "batch of artist B", "removal of empty series"}, startedRuns())
}
