package workflow_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// heldRuns is a workflow whose runs wait until the test lets one end, and
// which counts the runs under way per key, its input.
type heldRuns struct {
	mu      sync.Mutex
	running map[string]int
	started map[string]int
	release chan struct{}
}

func newHeldRuns() *heldRuns {
	return &heldRuns{running: map[string]int{}, started: map[string]int{}, release: make(chan struct{})}
}

func (h *heldRuns) run(ctx context.Context, _ usecase.Flow, key string) (struct{}, error) {
	h.mu.Lock()
	h.running[key]++
	h.started[key]++
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.running[key]--
		h.mu.Unlock()
	}()
	select {
	case <-h.release:
		return struct{}{}, nil
	case <-ctx.Done():
		return struct{}{}, ctx.Err()
	}
}

func (h *heldRuns) count(of map[string]int, key string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return of[key]
}

// @spec components/usecase/dispute/settle "Two partial disputes closed at once"
// @spec components/usecase/follow-plan/set-tier "Two changes at the same time"
func TestInOrderQueue_OneAtATimePerKey(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()
	held := newHeldRuns()
	startWorker(t, dsn, func(rt *workflow.Runtime) { workflow.Register(rt, "held", held.run) })
	client := newClient(t, dsn)
	for _, id := range []string{"a-1", "a-2", "b-1"} {
		require.NoError(t, client.Start(ctx, "held", id, id[:1], usecase.InOrderOf(id[:1]), usecase.WithTimeout(time.Hour)))
	}

	require.Eventually(t, func() bool { return held.count(held.running, "a") == 1 && held.count(held.running, "b") == 1 },
		waitLimit, 50*time.Millisecond, "runs of two keys overlap")
	assert.Never(t, func() bool { return held.count(held.running, "a") > 1 }, 3*time.Second, 50*time.Millisecond,
		"two runs of one key never do")

	close(held.release)
	require.NoError(t, client.Await(ctx, "a-2", waitLimit, nil), "the second runs after the first")
	assert.Equal(t, 2, held.count(held.started, "a"))
}

func TestInOrderQueue_NeedsAKey(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()
	startWorker(t, dsn, func(rt *workflow.Runtime) {
		workflow.Register(rt, "parent", func(ctx context.Context, f usecase.Flow, _ string) (string, error) {
			return "", f.Start(ctx, "child", "child-1", "", usecase.WithQueue(usecase.InOrderQueue), usecase.WithTimeout(time.Hour))
		})
	})
	client := newClient(t, dsn)
	keyOnAnother := func(o *usecase.StartOptions) { o.PartitionKey = "sub_1" }

	for name, opt := range map[string]usecase.StartOption{
		"in order of nothing":  usecase.InOrderOf(""),
		"key on another queue": keyOnAnother,
	} {
		err := client.Start(ctx, "child", "child-1", "", opt, usecase.WithTimeout(time.Hour))
		assert.ErrorIs(t, err, apperr.ErrInvalidArgument, name)
	}

	require.NoError(t, client.Start(ctx, "parent", "parent-1", "", usecase.WithTimeout(time.Hour)))
	assert.ErrorIs(t, client.Await(ctx, "parent-1", waitLimit, nil), apperr.ErrInvalidArgument, "a start inside a workflow too")
	assert.False(t, workflowExists(t, dsn, "child-1"))
}

// An admin runs a stopped run again while another run of its key is under way.
func TestInOrderQueue_ResumeAndForkKeepTheOrder(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()
	held := newHeldRuns()
	startWorker(t, dsn, func(rt *workflow.Runtime) { workflow.Register(rt, "held", held.run) })
	client := newClient(t, dsn)

	require.NoError(t, client.Start(ctx, "held", "running", "a", usecase.InOrderOf("a"), usecase.WithTimeout(time.Hour)))
	testutil.Eventually(t, func() bool { return workflowStatus(t, dsn, "running") == "PENDING" }, waitLimit, 50*time.Millisecond)
	// Stopped by a cancel and not by a short timeout: a run started again keeps
	// its timeout, and on a busy machine it could pass before the run begins.
	require.NoError(t, client.Start(ctx, "held", "stopped", "a", usecase.InOrderOf("a"), usecase.WithTimeout(time.Hour)))
	require.NoError(t, workflow.Cancel(client, "stopped"))
	require.Equal(t, "CANCELLED", workflowStatus(t, dsn, "stopped"))

	forked, err := client.Fork(ctx, "stopped", 0)
	require.NoError(t, err)
	require.NoError(t, client.Resume(ctx, "stopped"))
	testutil.Never(t, func() bool {
		return workflowStatus(t, dsn, "stopped") != "ENQUEUED" || workflowStatus(t, dsn, forked) != "ENQUEUED"
	}, 3*time.Second, 100*time.Millisecond, "both wait for the run under way")

	close(held.release)
	require.NoError(t, client.Await(ctx, "stopped", waitLimit, nil))
	require.NoError(t, client.Await(ctx, forked, waitLimit, nil))
}

// syncStory runs the Sync workflow on the engine with the payment provider and
// the store in memory.
type syncStory struct {
	client *workflow.Client
	uc     usecase.FollowPlanUseCase
	mu     sync.Mutex
	stored *entity.FollowPlan
}

func newSyncStory(t *testing.T, get func(context.Context, string) (*entity.FollowPlanSubscription, error)) *syncStory {
	t.Helper()
	s := &syncStory{stored: &entity.FollowPlan{UserID: "user-1", Tier: entity.FollowPlanTierHall, ProviderSubscriptionID: new("sub_1")}}
	plans := entitymocks.NewMockFollowPlanRepository(t)
	plans.EXPECT().GetByUserID(mock.Anything, "user-1").RunAndReturn(func(context.Context, string) (*entity.FollowPlan, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		cp := *s.stored
		return &cp, nil
	})
	plans.EXPECT().Upsert(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, p *entity.FollowPlan) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.stored = p
		return nil
	})
	users := entitymocks.NewMockUserRepository(t)
	users.EXPECT().Get(mock.Anything, "user-1").Return(&entity.User{ID: "user-1"}, nil)
	transactor := ucmocks.NewMockTransactor(t)
	transactor.EXPECT().LockUser(mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(ctx context.Context, _ entity.UserID, fn func(context.Context) error) error { return fn(ctx) })
	subscriptions := entitymocks.NewMockFollowPlanSubscriptions(t)
	subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").RunAndReturn(get)

	dsn := setupSystemDB(t)
	s.client = newClient(t, dsn)
	logger, _ := newLogger(t)
	s.uc = usecase.NewFollowPlanUseCase(usecase.FollowPlanDeps{
		Plans: plans, Subscriptions: subscriptions, Users: users, Transactor: transactor, Workflows: s.client, Now: time.Now, Logger: logger,
	})
	startWorker(t, dsn, func(rt *workflow.Runtime) { workflow.Register(rt, usecase.WorkflowSyncFollowPlan, s.uc.RunSync) })
	return s
}

func (s *syncStory) nextTier() *entity.FollowPlanTier {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stored.NextTier
}

func hallSubscription(next *entity.FollowPlanTier) *entity.FollowPlanSubscription {
	return &entity.FollowPlanSubscription{
		ProviderSubscriptionID: "sub_1", ProviderCustomerID: "cus_1", UserID: "user-1",
		State: entity.FollowPlanSubscriptionActive, Tier: entity.FollowPlanTierHall, NextTier: next,
	}
}

func TestFollowPlanSync_NoticesAtOnce(t *testing.T) {
	t.Parallel()
	// @spec components/usecase/follow-plan/sync "Scheduled end and its withdrawal handled at once"
	ctx := context.Background()
	var reads atomic.Int32
	s := newSyncStory(t, func(context.Context, string) (*entity.FollowPlanSubscription, error) {
		if reads.Add(1) > 1 {
			return hallSubscription(nil), nil // the end was withdrawn
		}
		// The first Sync read the scheduled end and is slow to store it.
		time.Sleep(3 * time.Second)
		return hallSubscription(new(entity.FollowPlanTierLiveHouse)), nil
	})

	require.NoError(t, s.uc.StartSync(ctx, "evt_end", "sub_1"))
	require.NoError(t, s.uc.StartSync(ctx, "evt_withdrawn", "sub_1"))
	require.NoError(t, s.client.Await(ctx, "sync-follow-plan:evt_end", waitLimit, nil))
	require.NoError(t, s.client.Await(ctx, "sync-follow-plan:evt_withdrawn", waitLimit, nil))

	assert.Nil(t, s.nextTier(), "the scheduled end does not overwrite its withdrawal")
}

func TestFollowPlanSync_ProviderDown(t *testing.T) {
	t.Parallel()
	// @spec components/adapter/fan/api/webhook/payment-events "Sync fails"
	ctx := context.Background()
	var reads atomic.Int32
	s := newSyncStory(t, func(context.Context, string) (*entity.FollowPlanSubscription, error) {
		if reads.Add(1) == 1 {
			return nil, apperr.New(codes.Unavailable, "stripe does not answer")
		}
		return hallSubscription(new(entity.FollowPlanTierLiveHouse)), nil
	})

	require.NoError(t, s.uc.StartSync(ctx, "evt_1", "sub_1"), "the notice is acknowledged")
	require.NoError(t, s.client.Await(ctx, "sync-follow-plan:evt_1", waitLimit, nil))

	assert.NotNil(t, s.nextTier(), "the state is stored once the provider answers")
}

// A workflow whose step waits for its next try does not hold up the others,
// however many there are: the payment provider may be down for one of them for
// hours.
func TestWaitedQueue_RetriesHoldNobodyUp(t *testing.T) {
	t.Parallel()
	dsn := setupSystemDB(t)
	ctx := context.Background()
	startWorker(t, dsn, func(rt *workflow.Runtime) {
		require.NoError(t, rt.RegisterWaitedQueue(usecase.CheckoutQueue, usecase.CheckoutQueueStarts))
		workflow.Register(rt, "confirm", func(ctx context.Context, f usecase.Flow, down bool) (struct{}, error) {
			return usecase.Step(ctx, f, "read", func(context.Context) (struct{}, error) {
				if down {
					return struct{}{}, apperr.New(codes.Unavailable, "stripe does not answer")
				}
				return struct{}{}, nil
			}, usecase.WithRetryInterval(time.Hour))
		})
	})
	client := newClient(t, dsn)
	start := func(id string, down bool) {
		require.NoError(t, client.Start(ctx, "confirm", id, down, usecase.WithQueue(usecase.CheckoutQueue), usecase.WithTimeout(time.Hour)))
	}
	for i := range 2 * usecase.CheckoutQueueStarts {
		start(fmt.Sprintf("stuck-%d", i), true)
	}
	start("next", false)

	require.NoError(t, client.Await(ctx, "next", waitLimit, nil))
	assert.Equal(t, "PENDING", workflowStatus(t, dsn, "stuck-0"))
}
