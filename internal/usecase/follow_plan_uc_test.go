package usecase_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

const planReturnURL = "https://liverty-music.app/settings/plan"

// planNow is the usecase's clock in these tests.
var planNow = time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC)

type followPlanTestDeps struct {
	plans         *mocks.MockFollowPlanRepository
	subscriptions *mocks.MockFollowPlanSubscriptions
	follows       *mocks.MockFollowRepository
	users         *mocks.MockUserRepository
	transactor    *ucmocks.MockTransactor
	workflows     *ucmocks.MockWorkflows
	uc            usecase.FollowPlanUseCase
}

func newFollowPlanTestDeps(t *testing.T) *followPlanTestDeps {
	t.Helper()
	return newFollowPlanTestDepsSelling(t, true)
}

// newFollowPlanTestDepsSelling builds the usecase with paid tiers on sale or not.
func newFollowPlanTestDepsSelling(t *testing.T, sellsPaid bool) *followPlanTestDeps {
	t.Helper()
	d := &followPlanTestDeps{
		plans:         mocks.NewMockFollowPlanRepository(t),
		subscriptions: mocks.NewMockFollowPlanSubscriptions(t),
		follows:       mocks.NewMockFollowRepository(t),
		users:         mocks.NewMockUserRepository(t),
		transactor:    ucmocks.NewMockTransactor(t),
		workflows:     ucmocks.NewMockWorkflows(t),
	}
	d.uc = d.useCase(sellsPaid, newTestLogger(t))
	return d
}

func (d *followPlanTestDeps) useCase(sellsPaid bool, logger *logging.Logger) usecase.FollowPlanUseCase {
	return usecase.NewFollowPlanUseCase(usecase.FollowPlanDeps{
		Plans: d.plans, Subscriptions: d.subscriptions, Follows: d.follows, Users: d.users, Transactor: d.transactor, Workflows: d.workflows,
		ReturnURL: planReturnURL, SellsPaid: sellsPaid, Now: func() time.Time { return planNow }, Logger: logger,
	})
}

// captureLogs makes the usecase write its log lines to the returned buffer.
func (d *followPlanTestDeps) captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	logger, logs := newCaptureLogger(t)
	d.uc = d.useCase(true, logger)
	return logs
}

// sync runs the Sync workflow of the subscription.
func (d *followPlanTestDeps) sync(ctx context.Context, subscriptionID string) error {
	_, err := d.uc.RunSync(ctx, &inlineFlow{}, usecase.SyncFollowPlanRequest{ProviderSubscriptionID: subscriptionID})
	return err
}

// workflowsRun makes the wait for a workflow run it, as the worker does: the
// change SetTier starts, and the Sync the change starts. Both must be in order
// of the subscription.
func (d *followPlanTestDeps) workflowsRun(t *testing.T) {
	t.Helper()
	runs := map[string]any{}
	start := func(_ context.Context, _, id string, in any, opts ...usecase.StartOption) error {
		o := usecase.NewStartOptions(opts...)
		assert.Equal(t, usecase.InOrderQueue, o.Queue)
		assert.Equal(t, "sub_1", o.PartitionKey)
		assert.Equal(t, 24*time.Hour, o.Timeout)
		runs[id] = in
		return nil
	}
	d.workflows.EXPECT().Start(mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).RunAndReturn(start)
	d.workflows.EXPECT().Await(mock.Anything, mock.Anything, callerWait, mock.Anything).
		RunAndReturn(func(ctx context.Context, id string, _ time.Duration, out any) error {
			flow := &inlineFlow{}
			var err error
			switch in := runs[id].(type) {
			case usecase.ChangeFollowPlanRequest:
				*out.(*usecase.ChangeFollowPlanResult), err = d.uc.RunChange(ctx, flow, in)
			case usecase.SyncFollowPlanRequest:
				_, err = d.uc.RunSync(ctx, flow, in)
			default:
				t.Errorf("no workflow %s was started", id)
			}
			for _, s := range flow.starts {
				o := s.options
				_ = start(ctx, s.workflow, s.id, s.input, func(to *usecase.StartOptions) { *to = o })
			}
			if err != nil {
				return fmt.Errorf("%w: %w", usecase.ErrWorkflowFailed, err)
			}
			return nil
		})
}

// startsRun makes the wait for the workflow Subscribe starts run it, as the
// worker does. It must be in the order of the fan, and its result, which is
// stored, must not hold the payment secret.
func (d *followPlanTestDeps) startsRun(t *testing.T) {
	t.Helper()
	runs := map[string]usecase.StartFollowPlanRequest{}
	d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowStartFollowPlan, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, _, id string, in any, opts ...usecase.StartOption) error {
			o := usecase.NewStartOptions(opts...)
			assert.Equal(t, usecase.InOrderQueue, o.Queue)
			assert.Equal(t, "user-1", o.PartitionKey)
			assert.Equal(t, 24*time.Hour, o.Timeout)
			runs[id] = in.(usecase.StartFollowPlanRequest)
			return nil
		})
	d.workflows.EXPECT().Await(mock.Anything, mock.Anything, callerWait, mock.Anything).
		RunAndReturn(func(ctx context.Context, id string, _ time.Duration, out any) error {
			result, err := d.uc.RunStart(ctx, &inlineFlow{}, runs[id])
			if err != nil {
				return fmt.Errorf("%w: %w", usecase.ErrWorkflowFailed, err)
			}
			recorded, err := json.Marshal(result)
			require.NoError(t, err)
			assert.NotContains(t, string(recorded), "secret")
			*out.(*usecase.StartFollowPlanResult) = result
			return nil
		})
}

// waitsForPayment makes the payment provider hold the subscription Subscribe
// started, waiting for its first payment.
func (d *followPlanTestDeps) waitsForPayment(subscriptionID, secret string) {
	d.subscriptions.EXPECT().GetSubscription(mock.Anything, subscriptionID).Return(&entity.FollowPlanSubscription{
		ProviderSubscriptionID: subscriptionID, UserID: "user-1",
		State: entity.FollowPlanSubscriptionPending, PaymentConfirmationSecret: secret,
	}, nil)
}

// lockRuns lets the Transactor run its function on the same context, as the
// store does inside its transaction.
func (d *followPlanTestDeps) lockRuns(userID string) {
	d.transactor.EXPECT().LockUser(mock.Anything, entity.UserID(userID), mock.Anything).
		RunAndReturn(func(ctx context.Context, _ entity.UserID, fn func(context.Context) error) error { return fn(ctx) })
}

// verifiedFan makes user-1 a fan whose email is verified.
func (d *followPlanTestDeps) verifiedFan() {
	d.users.EXPECT().Get(mock.Anything, "user-1").
		Return(&entity.User{ID: "user-1", Email: "fan@example.com", EmailVerified: true}, nil)
}

// fanEmailSet expects the fan's address to be set on the customer, n times.
func (d *followPlanTestDeps) fanEmailSet(customerID string, n int) {
	d.subscriptions.EXPECT().SetCustomerEmail(mock.Anything, customerID, "fan@example.com").Return(nil).Times(n)
}

func paidPlan(userID string, tier entity.FollowPlanTier, subscriptionID string) *entity.FollowPlan {
	end := time.Date(2027, 1, 7, 0, 0, 0, 0, time.UTC)
	return &entity.FollowPlan{
		UserID: userID, Tier: tier, Status: entity.FollowPlanStatusActive, PeriodEndTime: &end,
		KeptArtistIDs: []string{}, ProviderCustomerID: new("cus_1"), ProviderSubscriptionID: new(subscriptionID),
	}
}

func activeSubscription(userID, subscriptionID string, tier entity.FollowPlanTier) *entity.FollowPlanSubscription {
	end := time.Date(2027, 1, 7, 0, 0, 0, 0, time.UTC)
	return &entity.FollowPlanSubscription{
		ProviderSubscriptionID: subscriptionID, ProviderCustomerID: "cus_1", UserID: userID,
		State: entity.FollowPlanSubscriptionActive, Tier: tier, PeriodEndTime: &end,
	}
}

// planFollows returns n Follows of the user named prefix-00..., at hype.
func planFollows(prefix string, n int, hype entity.Hype) []*entity.FollowedArtist {
	out := make([]*entity.FollowedArtist, n)
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := range n {
		out[i] = &entity.FollowedArtist{
			UserID: "user-1", Artist: &entity.Artist{ID: fmt.Sprintf("%s-%02d", prefix, i)},
			Hype: hype, CreateTime: start.Add(time.Duration(i) * time.Minute),
		}
	}
	return out
}

func artistIDs(fs []*entity.FollowedArtist) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Artist.ID
	}
	return out
}

func TestFollowPlanUseCase_Get(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("paying fan", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/get "Paying fan"
		d := newFollowPlanTestDeps(t)
		d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierHall, "sub_1"), nil)

		got, err := d.uc.Get(ctx, "user-1")

		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierHall, got.Tier)
	})

	t.Run("fan who never paid", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/get "Fan who never paid"
		d := newFollowPlanTestDeps(t)
		d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(nil, apperr.ErrNotFound)

		got, err := d.uc.Get(ctx, "user-1")

		// The strict mock fails on any Upsert: nothing is stored.
		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierLiveHouse, got.Tier)
		assert.Equal(t, entity.FollowPlanStatusActive, got.Status)
	})

	t.Run("store unavailable", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/get "Store unavailable"
		d := newFollowPlanTestDeps(t)
		d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(nil, apperr.New(codes.Unavailable, "down"))

		_, err := d.uc.Get(ctx, "user-1")

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}

func TestFollowPlanUseCase_Subscribe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	started := &entity.StartedFollowPlanSubscription{
		ProviderCustomerID: "cus_new", ProviderSubscriptionID: "sub_new", PaymentConfirmationSecret: "secret",
	}

	t.Run("first payment", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/subscribe "First payment"
		// @spec components/usecase/follow-plan/subscribe "Email address of the fan"
		// With paid tiers on sale; when they are is
		// TestServerConfig_SellsPaidFollowPlans in pkg/config.
		// @spec components/usecase/follow-plan/subscribe "Production in live mode"
		// @spec components/usecase/follow-plan/subscribe "Another environment in test mode"
		// @spec components/usecase/follow-plan/subscribe "Email verified"
		d := newFollowPlanTestDeps(t)
		d.verifiedFan()
		d.startsRun(t)
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(nil, apperr.ErrNotFound)
		d.subscriptions.EXPECT().StartSubscription(mock.Anything, "user-1", entity.FollowPlanTierHall, (*string)(nil)).Return(started, nil)
		d.lockRuns("user-1")
		stored := d.plans.EXPECT().Upsert(mock.Anything, mock.MatchedBy(func(p *entity.FollowPlan) bool {
			return p.Tier == entity.FollowPlanTierLiveHouse && p.ProviderCustomerID != nil && *p.ProviderCustomerID == "cus_new"
		})).Return(nil).Once()
		d.subscriptions.EXPECT().SetCustomerEmail(mock.Anything, "cus_new", "fan@example.com").Return(nil).Once().NotBefore(stored)
		d.waitsForPayment("sub_new", "secret")

		secret, err := d.uc.Subscribe(ctx, "user-1", entity.FollowPlanTierHall)

		require.NoError(t, err)
		assert.Equal(t, "secret", secret)
	})

	t.Run("paid tiers not on sale", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/subscribe "Production in test mode"
		// No expectation is set: a read, a write or a call to the payment
		// provider would fail the test.
		d := newFollowPlanTestDepsSelling(t, false)

		_, err := d.uc.Subscribe(ctx, "user-1", entity.FollowPlanTierHall)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	t.Run("paying again after ending a plan", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/subscribe "Paying again after ending a plan"
		d := newFollowPlanTestDeps(t)
		d.verifiedFan()
		d.startsRun(t)
		plan := entity.NewFollowPlan("user-1")
		plan.ProviderCustomerID = new("cus_1")
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(plan, nil)
		d.subscriptions.EXPECT().StartSubscription(mock.Anything, "user-1", entity.FollowPlanTierArena, new("cus_1")).Return(started, nil)
		d.fanEmailSet("cus_new", 1)
		d.waitsForPayment("sub_new", "secret")

		secret, err := d.uc.Subscribe(ctx, "user-1", entity.FollowPlanTierArena)

		// No Upsert: the customer is already stored.
		require.NoError(t, err)
		assert.Equal(t, "secret", secret)
	})

	t.Run("already paying", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/subscribe "Already paying"
		d := newFollowPlanTestDeps(t)
		d.verifiedFan()
		d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierHall, "sub_1"), nil)

		_, err := d.uc.Subscribe(ctx, "user-1", entity.FollowPlanTierArena)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	t.Run("provider unreachable", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/subscribe "Provider unreachable"
		d := newFollowPlanTestDeps(t)
		d.verifiedFan()
		d.startsRun(t)
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(nil, apperr.ErrNotFound)
		d.subscriptions.EXPECT().StartSubscription(mock.Anything, "user-1", entity.FollowPlanTierHall, (*string)(nil)).
			Return(nil, apperr.New(codes.Unavailable, "stripe down"))

		_, err := d.uc.Subscribe(ctx, "user-1", entity.FollowPlanTierHall)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("customer id not stored", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/subscribe "Customer id not stored"
		// SetCustomerEmail is not expected: a call would fail the test.
		d := newFollowPlanTestDeps(t)
		d.verifiedFan()
		d.startsRun(t)
		d.lockRuns("user-1")
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(nil, apperr.ErrNotFound)
		d.subscriptions.EXPECT().StartSubscription(mock.Anything, "user-1", entity.FollowPlanTierHall, (*string)(nil)).Return(started, nil)
		d.plans.EXPECT().Upsert(mock.Anything, mock.Anything).Return(apperr.New(codes.Unavailable, "down"))

		_, err := d.uc.Subscribe(ctx, "user-1", entity.FollowPlanTierHall)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("email address not set", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/subscribe "Email address not set"
		d := newFollowPlanTestDeps(t)
		d.verifiedFan()
		d.startsRun(t)
		plan := entity.NewFollowPlan("user-1")
		plan.ProviderCustomerID = new("cus_new")
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(plan, nil)
		d.waitsForPayment("sub_new", "secret")
		d.subscriptions.EXPECT().StartSubscription(mock.Anything, "user-1", entity.FollowPlanTierHall, new("cus_new")).Return(started, nil)
		d.subscriptions.EXPECT().SetCustomerEmail(mock.Anything, "cus_new", "fan@example.com").
			Return(apperr.New(codes.Unavailable, "stripe down")).Once()
		d.subscriptions.EXPECT().SetCustomerEmail(mock.Anything, "cus_new", "fan@example.com").Return(nil).Once()

		_, err := d.uc.Subscribe(ctx, "user-1", entity.FollowPlanTierHall)

		require.ErrorIs(t, err, apperr.ErrUnavailable)

		secret, err := d.uc.Subscribe(ctx, "user-1", entity.FollowPlanTierHall)

		require.NoError(t, err)
		assert.Equal(t, "secret", secret, "the repeated Subscribe goes on with the same subscription")
	})

	t.Run("subscribe twice at once", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/subscribe "Subscribe twice at once"
		// Both runs are in the order of the fan (startsRun), so the second one
		// reads the customer the first stored. That the engine runs them one
		// after the other is TestStartFollowPlan_OneFanRepeatsACall.
		d := newFollowPlanTestDeps(t)
		d.verifiedFan()
		d.startsRun(t)
		d.lockRuns("user-1")
		var stored *entity.FollowPlan
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").RunAndReturn(func(context.Context, string) (*entity.FollowPlan, error) {
			if stored == nil {
				return nil, apperr.ErrNotFound
			}
			return stored, nil
		})
		d.subscriptions.EXPECT().StartSubscription(mock.Anything, "user-1", entity.FollowPlanTierHall, (*string)(nil)).Return(started, nil).Once()
		d.subscriptions.EXPECT().StartSubscription(mock.Anything, "user-1", entity.FollowPlanTierHall, new("cus_new")).Return(started, nil).Once()
		d.fanEmailSet("cus_new", 2)
		d.waitsForPayment("sub_new", "secret")
		d.plans.EXPECT().Upsert(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, p *entity.FollowPlan) error {
			stored = p
			return nil
		}).Once()

		_, err1 := d.uc.Subscribe(ctx, "user-1", entity.FollowPlanTierHall)
		_, err2 := d.uc.Subscribe(ctx, "user-1", entity.FollowPlanTierHall)

		require.NoError(t, err1)
		require.NoError(t, err2)
	})

	t.Run("plan became active meanwhile", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/subscribe "Plan became active meanwhile"
		// StartSubscription is not expected: a call would fail the test.
		d := newFollowPlanTestDeps(t)
		d.verifiedFan()
		d.startsRun(t)
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(nil, apperr.ErrNotFound).Once()
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierHall, "sub_1"), nil).Once()

		_, err := d.uc.Subscribe(ctx, "user-1", entity.FollowPlanTierHall)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	t.Run("plan stored while the payment provider answers", func(t *testing.T) {
		t.Parallel()
		// No Upsert is expected: a change made meanwhile is not overwritten.
		d := newFollowPlanTestDeps(t)
		d.verifiedFan()
		d.startsRun(t)
		d.lockRuns("user-1")
		meanwhile := paidPlan("user-1", entity.FollowPlanTierHall, "sub_1")
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(nil, apperr.ErrNotFound).Twice()
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(meanwhile, nil).Once()
		d.subscriptions.EXPECT().StartSubscription(mock.Anything, "user-1", entity.FollowPlanTierHall, (*string)(nil)).Return(started, nil)
		d.fanEmailSet("cus_new", 1)
		d.waitsForPayment("sub_new", "secret")

		_, err := d.uc.Subscribe(ctx, "user-1", entity.FollowPlanTierHall)

		require.NoError(t, err)
	})

	t.Run("resumed after the subscription was started", func(t *testing.T) {
		t.Parallel()
		// A run that stops before the customer id is stored goes on with the
		// customer it has: no second one is created.
		d := newFollowPlanTestDeps(t)
		d.lockRuns("user-1")
		d.users.EXPECT().Get(mock.Anything, "user-1").Return(&entity.User{ID: "user-1", Email: "fan@example.com"}, nil)
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(nil, apperr.ErrNotFound)
		d.subscriptions.EXPECT().StartSubscription(mock.Anything, "user-1", entity.FollowPlanTierHall, (*string)(nil)).Return(started, nil).Once()
		d.plans.EXPECT().Upsert(mock.Anything, mock.Anything).Return(apperr.New(codes.Internal, "the worker stops")).Once()
		d.plans.EXPECT().Upsert(mock.Anything, mock.Anything).Return(nil).Once()
		d.fanEmailSet("cus_new", 1)
		flow := newReplayFlow()
		in := usecase.StartFollowPlanRequest{UserID: "user-1", Tier: entity.FollowPlanTierHall}

		_, err := d.uc.RunStart(ctx, flow, in)
		require.Error(t, err)
		result, err := d.uc.RunStart(ctx, flow, in)

		require.NoError(t, err)
		assert.Equal(t, usecase.StartFollowPlanResult{ProviderSubscriptionID: "sub_new"}, result)
	})

	t.Run("waiting behind the deletion of the account", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/user/delete "Subscribe waiting behind the deletion"
		// Nothing is sent to the payment provider: the strict mocks would fail
		// the test.
		d := newFollowPlanTestDeps(t)
		d.users.EXPECT().Get(mock.Anything, "user-1").Return(nil, apperr.ErrNotFound)

		result, err := d.uc.RunStart(ctx, &inlineFlow{}, usecase.StartFollowPlanRequest{UserID: "user-1", Tier: entity.FollowPlanTierHall})

		require.NoError(t, err)
		require.NotNil(t, result.Refusal)
		assert.Equal(t, codes.NotFound, result.Refusal.Code)
	})

	t.Run("paid before the secret is read", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/subscribe "Paid in the meantime"
		d := newFollowPlanTestDeps(t)
		d.verifiedFan()
		d.startsRun(t)
		plan := entity.NewFollowPlan("user-1")
		plan.ProviderCustomerID = new("cus_new")
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(plan, nil)
		d.subscriptions.EXPECT().StartSubscription(mock.Anything, "user-1", entity.FollowPlanTierHall, new("cus_new")).Return(started, nil)
		d.fanEmailSet("cus_new", 1)
		d.waitsForPayment("sub_new", "")

		_, err := d.uc.Subscribe(ctx, "user-1", entity.FollowPlanTierHall)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	t.Run("email not verified", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/subscribe "Email not verified"
		// No plan is read, no lock taken and nothing sent to the payment
		// provider: the strict mocks would fail the test.
		d := newFollowPlanTestDeps(t)
		d.users.EXPECT().Get(mock.Anything, "user-1").Return(&entity.User{ID: "user-1", Email: "fan@example.com"}, nil)

		_, err := d.uc.Subscribe(ctx, "user-1", entity.FollowPlanTierHall)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	t.Run("free tier", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)

		_, err := d.uc.Subscribe(ctx, "user-1", entity.FollowPlanTierLiveHouse)

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})
}

func TestFollowPlanUseCase_SetTier(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("upgrade", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/set-tier "Upgrade"
		// @spec components/usecase/follow-plan/set-tier "Upgrade paid by the saved card"
		d := newFollowPlanTestDeps(t)
		d.workflowsRun(t)
		hall := paidPlan("user-1", entity.FollowPlanTierHall, "sub_1")
		arena := paidPlan("user-1", entity.FollowPlanTierArena, "sub_1")
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(hall, nil).Times(2)
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").Return(activeSubscription("user-1", "sub_1", entity.FollowPlanTierHall), nil).Once()
		d.subscriptions.EXPECT().ChangeSubscription(mock.Anything, mock.Anything, "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierArena, (*time.Time)(nil)).Return(nil)
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").Return(activeSubscription("user-1", "sub_1", entity.FollowPlanTierArena), nil)
		d.users.EXPECT().Get(ctx, "user-1").Return(&entity.User{ID: "user-1"}, nil)
		d.lockRuns("user-1")
		d.plans.EXPECT().Upsert(mock.Anything, mock.MatchedBy(func(p *entity.FollowPlan) bool {
			return p.Tier == entity.FollowPlanTierArena
		})).Return(nil)
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(arena, nil).Once()

		got, secret, err := d.uc.SetTier(ctx, "user-1", entity.FollowPlanTierArena, nil)

		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierArena, got.Tier)
		assert.Empty(t, secret)
	})

	t.Run("downgrade", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/set-tier "Downgrade"
		d := newFollowPlanTestDeps(t)
		d.workflowsRun(t)
		arena := paidPlan("user-1", entity.FollowPlanTierArena, "sub_1")
		scheduled := paidPlan("user-1", entity.FollowPlanTierArena, "sub_1")
		scheduled.NextTier = new(entity.FollowPlanTierLiveHouse)
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(arena, nil).Times(2)
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").Return(activeSubscription("user-1", "sub_1", entity.FollowPlanTierArena), nil).Once()
		d.subscriptions.EXPECT().ChangeSubscription(mock.Anything, mock.Anything, "sub_1", entity.FollowPlanTierArena, entity.FollowPlanTierLiveHouse, (*time.Time)(nil)).Return(nil)
		sub := activeSubscription("user-1", "sub_1", entity.FollowPlanTierArena)
		sub.NextTier = new(entity.FollowPlanTierLiveHouse)
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").Return(sub, nil)
		d.users.EXPECT().Get(ctx, "user-1").Return(&entity.User{ID: "user-1"}, nil)
		d.lockRuns("user-1")
		d.plans.EXPECT().Upsert(mock.Anything, mock.MatchedBy(func(p *entity.FollowPlan) bool {
			return p.Tier == entity.FollowPlanTierArena && p.NextTier != nil && *p.NextTier == entity.FollowPlanTierLiveHouse
		})).Return(nil)
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(scheduled, nil).Once()

		got, secret, err := d.uc.SetTier(ctx, "user-1", entity.FollowPlanTierLiveHouse, nil)

		// No follow is removed: the strict follow mock fails on any call.
		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierArena, got.Tier)
		require.NotNil(t, got.NextTier)
		assert.Equal(t, entity.FollowPlanTierLiveHouse, *got.NextTier)
		assert.Empty(t, secret)
	})

	t.Run("livehouse fan", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/set-tier "LiveHouse fan"
		d := newFollowPlanTestDeps(t)
		// No workflow is started.
		d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(nil, apperr.ErrNotFound)

		_, _, err := d.uc.SetTier(ctx, "user-1", entity.FollowPlanTierHall, nil)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	// @spec components/usecase/follow-plan/set-tier "Card declined on upgrade"
	// @spec components/usecase/follow-plan/set-tier "The bank asks for authentication"
	t.Run("the saved card does not pay the upgrade", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)
		d.workflowsRun(t)
		d.lockRuns("user-1")
		stored := paidPlan("user-1", entity.FollowPlanTierHall, "sub_1")
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").RunAndReturn(func(context.Context, string) (*entity.FollowPlan, error) {
			plan := *stored
			return &plan, nil
		})
		d.plans.EXPECT().Upsert(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, p *entity.FollowPlan) error {
			stored = p
			return nil
		})
		d.users.EXPECT().Get(mock.Anything, "user-1").Return(&entity.User{ID: "user-1"}, nil)
		held := activeSubscription("user-1", "sub_1", entity.FollowPlanTierHall)
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").RunAndReturn(func(context.Context, string) (*entity.FollowPlanSubscription, error) {
			return held, nil
		})
		d.subscriptions.EXPECT().ChangeSubscription(mock.Anything, mock.Anything, "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierArena, (*time.Time)(nil)).
			RunAndReturn(func(context.Context, string, string, entity.FollowPlanTier, entity.FollowPlanTier, *time.Time) error {
				held.PaymentConfirmationSecret = "pi_1_secret_x"
				return nil
			}).Once()

		got, secret, err := d.uc.SetTier(ctx, "user-1", entity.FollowPlanTierArena, nil)

		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierHall, got.Tier)
		assert.Equal(t, "pi_1_secret_x", secret)

		// The fan pays, and the payment provider's notice runs Sync.
		held = activeSubscription("user-1", "sub_1", entity.FollowPlanTierArena)
		require.NoError(t, d.sync(ctx, "sub_1"))
		assert.Equal(t, entity.FollowPlanTierArena, stored.Tier)
	})

	t.Run("the subscription cannot be read after the upgrade", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)
		d.workflowsRun(t)
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierHall, "sub_1"), nil)
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").Return(activeSubscription("user-1", "sub_1", entity.FollowPlanTierHall), nil).Once()
		d.subscriptions.EXPECT().ChangeSubscription(mock.Anything, mock.Anything, "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierArena, (*time.Time)(nil)).Return(nil)
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").Return(nil, apperr.New(codes.Unavailable, "provider down"))

		_, _, err := d.uc.SetTier(ctx, "user-1", entity.FollowPlanTierArena, nil)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	// @spec components/usecase/follow-plan/set-tier "Paid, but not stored yet"
	// @spec components/usecase/follow-plan/set-tier "Sync fails after the change"
	t.Run("sync failure after the change still succeeds", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)
		d.workflowsRun(t)
		hall := paidPlan("user-1", entity.FollowPlanTierHall, "sub_1")
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(hall, nil)
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").Return(activeSubscription("user-1", "sub_1", entity.FollowPlanTierHall), nil).Once()
		d.subscriptions.EXPECT().ChangeSubscription(mock.Anything, mock.Anything, "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierArena, (*time.Time)(nil)).Return(nil)
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").Return(nil, apperr.New(codes.Internal, "broken")).Once()
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").Return(activeSubscription("user-1", "sub_1", entity.FollowPlanTierArena), nil).Once()

		got, secret, err := d.uc.SetTier(ctx, "user-1", entity.FollowPlanTierArena, nil)

		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierHall, got.Tier)
		assert.Empty(t, secret, "nothing is left to pay")
	})

	t.Run("change queued behind an upgrade starts from its result", func(t *testing.T) {
		t.Parallel()
		// The stored plan still says Hall, but an upgrade that ran
		// before has moved the subscription to Arena: going back to Hall is a
		// move down from Arena, not a withdrawal on Hall.
		d := newFollowPlanTestDeps(t)
		d.workflowsRun(t)
		hall := paidPlan("user-1", entity.FollowPlanTierHall, "sub_1")
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(hall, nil)
		arena := activeSubscription("user-1", "sub_1", entity.FollowPlanTierArena)
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").Return(arena, nil).Once()
		d.subscriptions.EXPECT().ChangeSubscription(mock.Anything, mock.Anything, "sub_1", entity.FollowPlanTierArena, entity.FollowPlanTierHall, (*time.Time)(nil)).Return(nil)
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").Return(nil, apperr.New(codes.Internal, "broken")).Once()

		_, _, err := d.uc.SetTier(ctx, "user-1", entity.FollowPlanTierHall, nil)

		require.NoError(t, err)
	})

	t.Run("subscription ended at the provider", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)
		d.workflowsRun(t)
		d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierHall, "sub_1"), nil)
		ended := activeSubscription("user-1", "sub_1", entity.FollowPlanTierHall)
		ended.State = entity.FollowPlanSubscriptionEnded
		d.subscriptions.EXPECT().GetSubscription(ctx, "sub_1").Return(ended, nil)

		_, _, err := d.uc.SetTier(ctx, "user-1", entity.FollowPlanTierArena, nil)

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("server stops after the charge", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/set-tier "Server stops after the charge"
		d := newFollowPlanTestDeps(t)
		held := entity.FollowPlanTierHall
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").
			RunAndReturn(func(context.Context, string) (*entity.FollowPlanSubscription, error) {
				return activeSubscription("user-1", "sub_1", held), nil
			})
		var charged []string
		d.subscriptions.EXPECT().ChangeSubscription(mock.Anything, mock.Anything, "sub_1", mock.Anything, entity.FollowPlanTierArena, mock.Anything).
			RunAndReturn(func(_ context.Context, changeID, _ string, from, to entity.FollowPlanTier, _ *time.Time) error {
				if from.IsSmallerThan(to) {
					charged = append(charged, changeID)
				}
				held = to
				return nil
			})
		in := usecase.ChangeFollowPlanRequest{ChangeID: "change-1", UserID: "user-1", ProviderSubscriptionID: "sub_1", Tier: entity.FollowPlanTierArena, QuoteTime: &planNow}

		// The step charged, and the process stopped before it was recorded.
		_, err := d.uc.RunChange(ctx, &inlineFlow{}, in)
		require.NoError(t, err)
		flow := &inlineFlow{resumed: true}
		got, err := d.uc.RunChange(ctx, flow, in)

		require.NoError(t, err)
		assert.Nil(t, got.Refusal)
		assert.Equal(t, []string{"change-1"}, charged, "the fan is charged once")
		assert.Equal(t, []string{"sync-follow-plan:change-1"}, flow.started, "and the FollowPlan is synced")
	})

	t.Run("change still running after 8 seconds", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierHall, "sub_1"), nil)
		d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowChangeFollowPlan, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()
		d.workflows.EXPECT().Await(mock.Anything, mock.Anything, callerWait, mock.Anything).
			Return(apperr.New(codes.DeadlineExceeded, "the workflow has not ended")).Once()

		_, _, err := d.uc.SetTier(ctx, "user-1", entity.FollowPlanTierArena, nil)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}

func TestFollowPlanUseCase_PreviewTier(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/usecase/follow-plan/preview-tier "Hall fan prices Arena"
	t.Run("Hall fan prices Arena", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)
		d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierHall, "sub_1"), nil)
		d.subscriptions.EXPECT().GetSubscription(ctx, "sub_1").Return(activeSubscription("user-1", "sub_1", entity.FollowPlanTierHall), nil)
		quote := &entity.FollowPlanQuote{ChargeAmount: 200, NextChargeAmount: 700, QuoteTime: planNow}
		d.subscriptions.EXPECT().PreviewSubscriptionChange(ctx, "sub_1", entity.FollowPlanTierArena, planNow).Return(quote, nil)

		got, err := d.uc.PreviewTier(ctx, "user-1", entity.FollowPlanTierArena)

		require.NoError(t, err)
		assert.Equal(t, quote, got)
	})

	// @spec components/usecase/follow-plan/preview-tier "Smaller tier"
	t.Run("a tier that is not bigger", func(t *testing.T) {
		t.Parallel()
		for _, tier := range []entity.FollowPlanTier{entity.FollowPlanTierHall, entity.FollowPlanTierArena} {
			d := newFollowPlanTestDeps(t)
			d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierArena, "sub_1"), nil)
			d.subscriptions.EXPECT().GetSubscription(ctx, "sub_1").Return(activeSubscription("user-1", "sub_1", entity.FollowPlanTierArena), nil)

			_, err := d.uc.PreviewTier(ctx, "user-1", tier)

			assert.ErrorIs(t, err, apperr.ErrFailedPrecondition, tier)
		}
	})

	// @spec components/usecase/follow-plan/preview-tier "LiveHouse fan"
	t.Run("LiveHouse fan", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)
		d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(entity.NewFollowPlan("user-1"), nil)

		_, err := d.uc.PreviewTier(ctx, "user-1", entity.FollowPlanTierArena)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
}

// The quote time comes back from the fan's app and decides the amount charged.
func TestFollowPlanUseCase_SetTier_QuoteTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	refused := map[string]time.Time{
		// @spec components/usecase/follow-plan/set-tier "Quote time in the future"
		"in the future":              planNow.Add(time.Second),
		"near the end of the period": planNow.Add(29 * 24 * time.Hour),
		// @spec components/usecase/follow-plan/set-tier "Old quote"
		"two hours old":         planNow.Add(-2 * time.Hour),
		"just over an hour old": planNow.Add(-time.Hour - time.Second),
	}
	for name, quoteTime := range refused {
		t.Run("refused: "+name, func(t *testing.T) {
			t.Parallel()
			d := newFollowPlanTestDeps(t)
			d.workflowsRun(t)
			d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierHall, "sub_1"), nil)
			d.subscriptions.EXPECT().GetSubscription(ctx, "sub_1").Return(activeSubscription("user-1", "sub_1", entity.FollowPlanTierHall), nil)
			// No ChangeSubscription expectation: the mock fails on a call.

			_, _, err := d.uc.SetTier(ctx, "user-1", entity.FollowPlanTierArena, &quoteTime)

			assert.ErrorIs(t, err, apperr.ErrAborted)
		})
	}

	for name, quoteTime := range map[string]time.Time{
		"now":         planNow,
		"an hour old": planNow.Add(-time.Hour),
	} {
		t.Run("an upgrade is charged as of a quote "+name, func(t *testing.T) {
			t.Parallel()
			d := newFollowPlanTestDeps(t)
			d.workflowsRun(t)
			d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierHall, "sub_1"), nil)
			d.subscriptions.EXPECT().GetSubscription(ctx, "sub_1").Return(activeSubscription("user-1", "sub_1", entity.FollowPlanTierHall), nil)
			declined := apperr.New(codes.FailedPrecondition, "card declined")
			d.subscriptions.EXPECT().ChangeSubscription(mock.Anything, mock.Anything, "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierArena, &quoteTime).Return(declined)

			_, _, err := d.uc.SetTier(ctx, "user-1", entity.FollowPlanTierArena, &quoteTime)

			assert.ErrorIs(t, err, apperr.ErrFailedPrecondition, "the change was asked for with the quote time")
		})
	}

	t.Run("ignored for a downgrade, however old", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)
		d.workflowsRun(t)
		d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierArena, "sub_1"), nil)
		d.subscriptions.EXPECT().GetSubscription(ctx, "sub_1").Return(activeSubscription("user-1", "sub_1", entity.FollowPlanTierArena), nil)
		failed := apperr.New(codes.Internal, "stop here")
		d.subscriptions.EXPECT().ChangeSubscription(mock.Anything, mock.Anything, "sub_1", entity.FollowPlanTierArena, entity.FollowPlanTierHall, (*time.Time)(nil)).Return(failed)
		old := planNow.Add(-24 * time.Hour)

		_, _, err := d.uc.SetTier(ctx, "user-1", entity.FollowPlanTierHall, &old)

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})
}

func TestFollowPlanUseCase_StopRenewal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dispute := usecase.StopRenewalRequest{ProviderPaymentID: "pi_1", CauseID: "du_1"}

	// @spec components/usecase/follow-plan/stop-renewal "Disputed payment of a plan"
	t.Run("Disputed payment of a plan", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)
		d.lockRuns("user-1")
		d.subscriptions.EXPECT().GetSubscriptionIDByPayment(mock.Anything, "pi_1").Return("sub_1", nil)
		var change usecase.ChangeFollowPlanRequest
		d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowChangeFollowPlan, "change-follow-plan:du_1", mock.Anything, mock.Anything, mock.Anything).
			RunAndReturn(func(_ context.Context, _, _ string, in any, opts ...usecase.StartOption) error {
				o := usecase.NewStartOptions(opts...)
				assert.Equal(t, usecase.InOrderQueue, o.Queue)
				assert.Equal(t, "sub_1", o.PartitionKey)
				change = in.(usecase.ChangeFollowPlanRequest)
				return nil
			}).Once()

		require.NoError(t, d.uc.StopRenewal(ctx, dispute))

		// What the worker then runs: the plan is scheduled to end, and no
		// follow is removed (the strict follow mock fails on any call).
		held := activeSubscription("user-1", "sub_1", entity.FollowPlanTierArena)
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").RunAndReturn(func(context.Context, string) (*entity.FollowPlanSubscription, error) {
			return held, nil
		})
		d.subscriptions.EXPECT().ChangeSubscription(mock.Anything, "du_1", "sub_1", entity.FollowPlanTierArena, entity.FollowPlanTierLiveHouse, (*time.Time)(nil)).
			RunAndReturn(func(context.Context, string, string, entity.FollowPlanTier, entity.FollowPlanTier, *time.Time) error {
				held.NextTier = new(entity.FollowPlanTierLiveHouse)
				return nil
			}).Once()
		flow := &inlineFlow{}
		got, err := d.uc.RunChange(ctx, flow, change)
		require.NoError(t, err)
		assert.Nil(t, got.Refusal)
		assert.Equal(t, []string{"sync-follow-plan:du_1"}, flow.started)
		d.users.EXPECT().Get(mock.Anything, "user-1").Return(&entity.User{ID: "user-1"}, nil)
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierArena, "sub_1"), nil)
		d.plans.EXPECT().Upsert(mock.Anything, mock.MatchedBy(func(p *entity.FollowPlan) bool {
			return p.Tier == entity.FollowPlanTierArena && p.NextTier != nil && *p.NextTier == entity.FollowPlanTierLiveHouse
		})).Return(nil).Once()
		require.NoError(t, d.sync(ctx, "sub_1"))
	})

	// @spec components/usecase/follow-plan/stop-renewal "Fan chose to continue"
	t.Run("Fan chose to continue", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)
		d.subscriptions.EXPECT().GetSubscriptionIDByPayment(mock.Anything, "pi_1").Return("sub_1", nil).Twice()
		// Starting a workflow id that exists starts nothing
		// (TestRuntime_SameWorkflowStartedTwice), so the same id is what keeps
		// the fan's later choice.
		var ids []string
		d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowChangeFollowPlan, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			RunAndReturn(func(_ context.Context, _, id string, _ any, _ ...usecase.StartOption) error {
				ids = append(ids, id)
				return nil
			}).Twice()

		require.NoError(t, d.uc.StopRenewal(ctx, dispute))
		require.NoError(t, d.uc.StopRenewal(ctx, dispute))

		assert.Equal(t, []string{"change-follow-plan:du_1", "change-follow-plan:du_1"}, ids)
	})

	// The admin alert matches this line and these keys.
	alertLine := func(t *testing.T, logs *bytes.Buffer) map[string]any {
		t.Helper()
		var line map[string]any
		require.NoError(t, json.Unmarshal(logs.Bytes(), &line), "one log line")
		return line
	}

	// @spec components/usecase/follow-plan/stop-renewal "Fraud warning on a plan payment"
	t.Run("Fraud warning on a plan payment", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)
		logs := d.captureLogs(t)
		d.subscriptions.EXPECT().GetSubscriptionIDByPayment(mock.Anything, "pi_1").Return("sub_1", nil)
		d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowChangeFollowPlan, "change-follow-plan:issfr_1", mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()

		require.NoError(t, d.uc.StopRenewal(ctx, usecase.StopRenewalRequest{ProviderPaymentID: "pi_1", CauseID: "issfr_1", FraudWarning: true}))

		assert.Subset(t, alertLine(t, logs), map[string]any{
			"level": "WARN", "msg": "plan payment disputed", "fraud_warning": true,
			"cause_id": "issfr_1", "provider_payment_id": "pi_1", "provider_subscription_id": "sub_1",
		})
	})

	// @spec components/usecase/follow-plan/stop-renewal "Dispute after the plan ended"
	t.Run("Dispute after the plan ended", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)
		logs := d.captureLogs(t)
		d.subscriptions.EXPECT().GetSubscriptionIDByPayment(mock.Anything, "pi_1").Return("sub_1", nil)
		var change usecase.ChangeFollowPlanRequest
		d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowChangeFollowPlan, "change-follow-plan:du_1", mock.Anything, mock.Anything, mock.Anything).
			RunAndReturn(func(_ context.Context, _, _ string, in any, _ ...usecase.StartOption) error {
				change = in.(usecase.ChangeFollowPlanRequest)
				return nil
			}).Once()

		require.NoError(t, d.uc.StopRenewal(ctx, dispute))

		assert.Subset(t, alertLine(t, logs), map[string]any{
			"msg": "plan payment disputed", "cause_id": "du_1", "provider_payment_id": "pi_1", "provider_subscription_id": "sub_1",
		})

		// What the worker then runs ends without an error and changes nothing:
		// the strict mocks fail on a change at the provider or in the database.
		ended := activeSubscription("user-1", "sub_1", entity.FollowPlanTierHall)
		ended.State = entity.FollowPlanSubscriptionEnded
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").Return(ended, nil)
		flow := &inlineFlow{}
		_, err := d.uc.RunChange(ctx, flow, change)
		require.NoError(t, err)
		assert.Empty(t, flow.started)
	})

	// @spec components/usecase/follow-plan/stop-renewal "Payment of no plan"
	t.Run("Payment of no plan", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)
		d.subscriptions.EXPECT().GetSubscriptionIDByPayment(mock.Anything, "pi_1").Return("", apperr.New(codes.NotFound, "no plan"))

		// No workflow is started: the strict mock fails on any call.
		require.NoError(t, d.uc.StopRenewal(ctx, dispute))
	})

	// @spec components/usecase/follow-plan/stop-renewal "Provider unreachable"
	t.Run("Provider unreachable", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)
		d.subscriptions.EXPECT().GetSubscriptionIDByPayment(mock.Anything, "pi_1").Return("", apperr.New(codes.Unavailable, "provider down"))

		assert.ErrorIs(t, d.uc.StopRenewal(ctx, dispute), apperr.ErrUnavailable)
	})
}

func TestFollowPlanUseCase_SetKeptArtists(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("fan picks 30 of 45", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/set-kept-artists "Fan picks 30 of 45"
		d := newFollowPlanTestDeps(t)
		d.lockRuns("user-1")
		followed := planFollows("a", 45, entity.HypeHome)
		d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierHall, "sub_1"), nil)
		d.follows.EXPECT().ListByUser(ctx, "user-1").Return(followed, nil)
		picks := artistIDs(followed[:30])
		d.plans.EXPECT().SetKeptArtists(ctx, "user-1", picks).Return(nil)

		require.NoError(t, d.uc.SetKeptArtists(ctx, "user-1", picks))
	})

	t.Run("pick no longer followed", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/set-kept-artists "Pick no longer followed"
		d := newFollowPlanTestDeps(t)
		d.lockRuns("user-1")
		followed := planFollows("a", 45, entity.HypeHome)
		picks := artistIDs(followed[:30])
		d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierHall, "sub_1"), nil)
		d.follows.EXPECT().ListByUser(ctx, "user-1").Return(followed[1:], nil)
		d.plans.EXPECT().SetKeptArtists(ctx, "user-1", picks[1:]).Return(nil)

		require.NoError(t, d.uc.SetKeptArtists(ctx, "user-1", picks))
	})

	t.Run("livehouse fan", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/set-kept-artists "LiveHouse fan"
		d := newFollowPlanTestDeps(t)
		d.lockRuns("user-1")
		plan := entity.NewFollowPlan("user-1")
		plan.ProviderCustomerID = new("cus_1")
		d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(plan, nil)

		err := d.uc.SetKeptArtists(ctx, "user-1", []string{"a-00"})

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
}

func TestFollowPlanUseCase_OpenBillingPage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("paying fan", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/open-billing-page "Paying fan"
		d := newFollowPlanTestDeps(t)
		d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierHall, "sub_1"), nil)
		d.subscriptions.EXPECT().CreateBillingPageLink(ctx, "cus_1", planReturnURL).Return("https://billing.stripe.com/p/session/x", nil)

		got, err := d.uc.OpenBillingPage(ctx, "user-1")

		require.NoError(t, err)
		assert.Equal(t, "https://billing.stripe.com/p/session/x", got)
	})

	t.Run("fan who never paid", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/open-billing-page "Fan who never paid"
		d := newFollowPlanTestDeps(t)
		d.plans.EXPECT().GetByUserID(ctx, "user-1").Return(nil, apperr.ErrNotFound)

		_, err := d.uc.OpenBillingPage(ctx, "user-1")

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
}

func TestFollowPlanUseCase_Sync(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// expectSync sets up a Sync of sub_1 for user-1 that reads sub once and
	// finds stored (nil: no FollowPlan).
	expectSync := func(d *followPlanTestDeps, sub *entity.FollowPlanSubscription, stored *entity.FollowPlan) {
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, sub.ProviderSubscriptionID).Return(sub, nil).Once()
		d.users.EXPECT().Get(ctx, "user-1").Return(&entity.User{ID: "user-1"}, nil)
		d.lockRuns("user-1")
		if stored == nil {
			d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(nil, apperr.ErrNotFound)
		} else {
			d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(stored, nil)
		}
	}

	t.Run("first payment completed", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/sync "First payment completed"
		// @spec components/usecase/follow-plan/sync "Notices out of order"
		d := newFollowPlanTestDeps(t)
		stored := entity.NewFollowPlan("user-1")
		stored.ProviderCustomerID = new("cus_1")
		sub := activeSubscription("user-1", "sub_1", entity.FollowPlanTierHall)
		expectSync(d, sub, stored)
		d.plans.EXPECT().Upsert(mock.Anything, mock.MatchedBy(func(p *entity.FollowPlan) bool {
			return p.Tier == entity.FollowPlanTierHall && p.Status == entity.FollowPlanStatusActive &&
				p.PeriodEndTime.Equal(*sub.PeriodEndTime) && *p.ProviderSubscriptionID == "sub_1"
		})).Return(nil)

		require.NoError(t, d.sync(ctx, "sub_1"))
	})

	t.Run("renewal failing", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/sync "Renewal failing"
		d := newFollowPlanTestDeps(t)
		sub := activeSubscription("user-1", "sub_1", entity.FollowPlanTierArena)
		sub.State = entity.FollowPlanSubscriptionPaymentFailed
		expectSync(d, sub, paidPlan("user-1", entity.FollowPlanTierArena, "sub_1"))
		d.plans.EXPECT().Upsert(mock.Anything, mock.MatchedBy(func(p *entity.FollowPlan) bool {
			return p.Tier == entity.FollowPlanTierArena && p.Status == entity.FollowPlanStatusPaymentFailed
		})).Return(nil)

		require.NoError(t, d.sync(ctx, "sub_1"))
	})

	t.Run("downgrade scheduled", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/sync "Downgrade scheduled"
		d := newFollowPlanTestDeps(t)
		sub := activeSubscription("user-1", "sub_1", entity.FollowPlanTierArena)
		sub.NextTier = new(entity.FollowPlanTierHall)
		expectSync(d, sub, paidPlan("user-1", entity.FollowPlanTierArena, "sub_1"))
		d.plans.EXPECT().Upsert(mock.Anything, mock.MatchedBy(func(p *entity.FollowPlan) bool {
			return p.Tier == entity.FollowPlanTierArena && p.NextTier != nil && *p.NextTier == entity.FollowPlanTierHall
		})).Return(nil)

		require.NoError(t, d.sync(ctx, "sub_1"))
	})

	t.Run("notice for a pending subscription", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/sync "Notice for a pending subscription"
		d := newFollowPlanTestDeps(t)
		sub := activeSubscription("user-1", "sub_1", entity.FollowPlanTierHall)
		sub.State = entity.FollowPlanSubscriptionPending
		d.subscriptions.EXPECT().GetSubscription(ctx, "sub_1").Return(sub, nil)
		d.users.EXPECT().Get(ctx, "user-1").Return(&entity.User{ID: "user-1"}, nil)

		require.NoError(t, d.sync(ctx, "sub_1"))
	})

	t.Run("fan deleted before paying", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/sync "Fan deleted before paying"
		d := newFollowPlanTestDeps(t)
		sub := activeSubscription("user-1", "sub_1", entity.FollowPlanTierHall)
		sub.State = entity.FollowPlanSubscriptionPending
		d.subscriptions.EXPECT().GetSubscription(ctx, "sub_1").Return(sub, nil)
		d.users.EXPECT().Get(ctx, "user-1").Return(nil, apperr.ErrNotFound)
		d.subscriptions.EXPECT().EndSubscriptions(ctx, "cus_1").Return(nil)

		require.NoError(t, d.sync(ctx, "sub_1"))
	})

	t.Run("fan deleted", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/sync "Fan deleted"
		d := newFollowPlanTestDeps(t)
		d.subscriptions.EXPECT().GetSubscription(ctx, "sub_1").Return(activeSubscription("user-1", "sub_1", entity.FollowPlanTierHall), nil)
		d.users.EXPECT().Get(ctx, "user-1").Return(nil, apperr.ErrNotFound)
		d.subscriptions.EXPECT().EndSubscriptions(ctx, "cus_1").Return(nil)

		require.NoError(t, d.sync(ctx, "sub_1"))
	})

	t.Run("old subscription ends after a new one is paid", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/sync "Old subscription ends after a new one is paid"
		d := newFollowPlanTestDeps(t)
		old := &entity.FollowPlanSubscription{ProviderSubscriptionID: "sub_old", ProviderCustomerID: "cus_1", UserID: "user-1", State: entity.FollowPlanSubscriptionEnded}
		expectSync(d, old, paidPlan("user-1", entity.FollowPlanTierArena, "sub_new"))

		// No Upsert and no unfollow: the strict mocks fail on either.
		require.NoError(t, d.sync(ctx, "sub_old"))
	})

	t.Run("second paid subscription", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/sync "Second paid subscription"
		d := newFollowPlanTestDeps(t)
		expectSync(d, activeSubscription("user-1", "sub_2", entity.FollowPlanTierArena), paidPlan("user-1", entity.FollowPlanTierHall, "sub_1"))

		// Unchanged; the second one is logged at error level for manual review.
		require.NoError(t, d.sync(ctx, "sub_2"))
	})

	t.Run("not a follow plan's subscription", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)
		d.subscriptions.EXPECT().GetSubscription(ctx, "sub_other").Return(nil, apperr.New(codes.NotFound, "not a follow plan subscription"))

		require.NoError(t, d.sync(ctx, "sub_other"))
	})

	t.Run("run again after a newer Sync stored its state", func(t *testing.T) {
		t.Parallel()
		// The first run read HALL and could not store it. A newer Sync stored
		// ARENA before an admin ran the first again.
		d := newFollowPlanTestDeps(t)
		d.lockRuns("user-1")
		d.users.EXPECT().Get(mock.Anything, "user-1").Return(&entity.User{ID: "user-1"}, nil)
		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").Return(activeSubscription("user-1", "sub_1", entity.FollowPlanTierHall), nil).Once()
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierHall, "sub_1"), nil).Once()
		d.plans.EXPECT().Upsert(mock.Anything, mock.Anything).Return(apperr.New(codes.Internal, "broken")).Once()
		flow, in := newReplayFlow(), usecase.SyncFollowPlanRequest{ProviderSubscriptionID: "sub_1"}
		_, err := d.uc.RunSync(ctx, flow, in)
		require.ErrorIs(t, err, apperr.ErrInternal)

		d.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").Return(activeSubscription("user-1", "sub_1", entity.FollowPlanTierArena), nil).Once()
		d.plans.EXPECT().GetByUserID(mock.Anything, "user-1").Return(paidPlan("user-1", entity.FollowPlanTierArena, "sub_1"), nil).Once()
		var stored *entity.FollowPlan
		d.plans.EXPECT().Upsert(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, p *entity.FollowPlan) error {
			stored = p
			return nil
		}).Once()
		_, err = d.uc.RunSync(ctx, flow, in)

		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierArena, stored.Tier, "the state read again, not the one of the first run")
	})

	t.Run("started once per notice, in order of the subscription", func(t *testing.T) {
		t.Parallel()
		d := newFollowPlanTestDeps(t)
		d.workflows.EXPECT().Start(ctx, usecase.WorkflowSyncFollowPlan, "sync-follow-plan:evt_1", usecase.SyncFollowPlanRequest{ProviderSubscriptionID: "sub_1"}, mock.Anything, mock.Anything).
			RunAndReturn(func(_ context.Context, _, _ string, _ any, opts ...usecase.StartOption) error {
				o := usecase.NewStartOptions(opts...)
				assert.Equal(t, usecase.InOrderQueue, o.Queue)
				assert.Equal(t, "sub_1", o.PartitionKey)
				return nil
			}).Once()

		require.NoError(t, d.uc.StartSync(ctx, "evt_1", "sub_1"))
	})

	t.Run("plan ends with picks", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/sync "Plan ends with picks"
		d := newFollowPlanTestDeps(t)
		followed := planFollows("a", 45, entity.HypeAway)
		stored := paidPlan("user-1", entity.FollowPlanTierHall, "sub_1")
		stored.KeptArtistIDs = artistIDs(followed[15:])
		ended := &entity.FollowPlanSubscription{ProviderSubscriptionID: "sub_1", ProviderCustomerID: "cus_1", UserID: "user-1", State: entity.FollowPlanSubscriptionEnded}
		expectSync(d, ended, stored)
		d.follows.EXPECT().ListByUser(mock.Anything, "user-1").Return(followed, nil)
		for _, id := range artistIDs(followed[:15]) {
			d.follows.EXPECT().Unfollow(mock.Anything, "user-1", id).Return(nil).Once()
		}
		d.plans.EXPECT().SetKeptArtists(mock.Anything, "user-1", []string(nil)).Return(nil)
		d.plans.EXPECT().Upsert(mock.Anything, mock.MatchedBy(func(p *entity.FollowPlan) bool {
			return p.Tier == entity.FollowPlanTierLiveHouse && p.Status == entity.FollowPlanStatusActive &&
				p.NextTier == nil && p.PeriodEndTime == nil && p.ProviderSubscriptionID == nil &&
				*p.ProviderCustomerID == "cus_1"
		})).Return(nil)

		require.NoError(t, d.sync(ctx, "sub_1"))
	})

	t.Run("payment failed for good", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/sync "Payment failed for good"
		d := newFollowPlanTestDeps(t)
		away := planFollows("away", 30, entity.HypeAway)
		watch := planFollows("watch", 50, entity.HypeWatch)
		ended := &entity.FollowPlanSubscription{ProviderSubscriptionID: "sub_1", ProviderCustomerID: "cus_1", UserID: "user-1", State: entity.FollowPlanSubscriptionEnded}
		expectSync(d, ended, paidPlan("user-1", entity.FollowPlanTierArena, "sub_1"))
		d.follows.EXPECT().ListByUser(mock.Anything, "user-1").Return(append(append([]*entity.FollowedArtist{}, watch...), away...), nil)
		for _, id := range artistIDs(watch) {
			d.follows.EXPECT().Unfollow(mock.Anything, "user-1", id).Return(nil).Once()
		}
		d.plans.EXPECT().SetKeptArtists(mock.Anything, "user-1", []string(nil)).Return(nil)
		d.plans.EXPECT().Upsert(mock.Anything, mock.Anything).Return(nil)

		require.NoError(t, d.sync(ctx, "sub_1"))
	})

	t.Run("within the new limit", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/sync "Within the new limit"
		d := newFollowPlanTestDeps(t)
		expectSync(d, activeSubscription("user-1", "sub_1", entity.FollowPlanTierHall), paidPlan("user-1", entity.FollowPlanTierArena, "sub_1"))
		d.follows.EXPECT().ListByUser(mock.Anything, "user-1").Return(planFollows("a", 40, entity.HypeHome), nil)
		d.plans.EXPECT().SetKeptArtists(mock.Anything, "user-1", []string(nil)).Return(nil)
		d.plans.EXPECT().Upsert(mock.Anything, mock.Anything).Return(nil)

		// No Unfollow: the strict mock fails on one.
		require.NoError(t, d.sync(ctx, "sub_1"))
	})

	t.Run("failure while removing", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow-plan/sync "Failure while removing"
		d := newFollowPlanTestDeps(t)
		ended := &entity.FollowPlanSubscription{ProviderSubscriptionID: "sub_1", ProviderCustomerID: "cus_1", UserID: "user-1", State: entity.FollowPlanSubscriptionEnded}
		expectSync(d, ended, paidPlan("user-1", entity.FollowPlanTierHall, "sub_1"))
		d.follows.EXPECT().ListByUser(mock.Anything, "user-1").Return(planFollows("a", 31, entity.HypeHome), nil)
		d.follows.EXPECT().Unfollow(mock.Anything, "user-1", mock.Anything).Return(nil).Once()
		d.plans.EXPECT().SetKeptArtists(mock.Anything, "user-1", []string(nil)).Return(nil)
		d.plans.EXPECT().Upsert(mock.Anything, mock.Anything).Return(apperr.New(codes.Internal, "disk full"))

		// The Transactor rolls the whole transaction back on this error (the store's
		// own test checks that).
		assert.ErrorIs(t, d.sync(ctx, "sub_1"), apperr.ErrInternal)
	})
}
