package throttle_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/liverty-music/backend/pkg/throttle"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestThrottler_AbandonedTaskTakesNoSlot checks that tasks whose callers gave
// up while queued neither run nor delay the next task by a tick, while tasks
// that run stay an interval apart.
func TestThrottler_AbandonedTaskTakesNoSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		interval := time.Second
		throttler := throttle.New(interval, 10)
		defer throttler.Close()

		// The first task holds the worker until it is released, so the
		// abandoned ones queue behind it.
		release := make(chan struct{})
		firstRan := make(chan time.Time, 1)
		go func() {
			_ = throttler.Do(context.Background(), func() error {
				firstRan <- time.Now()
				<-release
				return nil
			})
		}()
		first := <-firstRan

		// Five callers queue and give up before the worker reaches them.
		ctx, cancel := context.WithCancel(context.Background())
		ran := make(chan struct{}, 5)
		abandoned := make(chan error, 5)
		for range 5 {
			go func() {
				abandoned <- throttler.Do(ctx, func() error {
					ran <- struct{}{}
					return nil
				})
			}()
		}
		synctest.Wait()
		cancel()
		for range 5 {
			require.ErrorIs(t, <-abandoned, context.Canceled)
		}

		// A live caller queues behind them.
		lastRan := make(chan time.Time, 1)
		go func() {
			_ = throttler.Do(context.Background(), func() error {
				lastRan <- time.Now()
				return nil
			})
		}()
		synctest.Wait()
		close(release)
		last := <-lastRan

		assert.Empty(t, ran, "an abandoned task does not run")
		assert.Equal(t, interval, last.Sub(first), "one interval after the first task, not six")
	})
}
