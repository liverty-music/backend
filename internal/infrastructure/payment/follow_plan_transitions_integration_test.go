package payment_test

import (
	"context"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/testutil/stripesandbox"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	stripe "github.com/stripe/stripe-go/v87"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/payment"
)

// planStart brings a new fan into the state a transition starts from.
type planStart struct {
	name string
	// tier and next are the FollowPlan in that state; next "" means no change
	// is scheduled.
	tier, next entity.FollowPlanTier
	reach      func(f *storyFan, sc *stripe.Client) paidSubscription
}

// TestFollowPlanTransitions_Integration runs every state a paying fan can be
// in, times every tier the fan can choose, against the Stripe sandbox, and
// checks the money: what is charged the moment the fan chooses, halfway
// through a period, and what the next period charges. It also checks the plan
// and the follows at both points.
//
// The states are reached the way a fan reaches them, through Subscribe and
// SetTier. Each case has a test clock of its own.
//
// Opt-in like the other integration tests; see stripeTestKey.
func TestFollowPlanTransitions_Integration(t *testing.T) {
	key := stripeTestKey(t)
	ctx := context.Background()
	logger := mustLogger(t)
	sc := stripe.NewClient(key)

	requireStripePermissions(t, sc)
	prices, portalID := stripesandbox.ProvisionFollowPlan(t, sc)
	subscriptions, err := payment.NewStripeFollowPlanSubscriptions(ctx, key, prices, portalID, logger)
	require.NoError(t, err)

	const (
		none      = entity.FollowPlanTier("")
		liveHouse = entity.FollowPlanTierLiveHouse
		hall      = entity.FollowPlanTierHall
		arena     = entity.FollowPlanTierArena
	)
	choose := func(f *storyFan, tier entity.FollowPlanTier) {
		_, err := f.plans.SetTier(ctx, f.userID, tier, nil)
		require.NoError(f.t, err)
	}
	paying := func(tier, then entity.FollowPlanTier) func(*storyFan, *stripe.Client) paidSubscription {
		return func(f *storyFan, sc *stripe.Client) paidSubscription {
			paid := f.pay(sc, tier)
			if then != none {
				choose(f, then)
			}
			return paid
		}
	}
	atHall := planStart{"HALL", hall, none, paying(hall, none)}
	hallEnding := planStart{"HALL ending", hall, liveHouse, paying(hall, liveHouse)}
	atArena := planStart{"ARENA", arena, none, paying(arena, none)}
	arenaToHall := planStart{"ARENA moving to HALL", arena, hall, paying(arena, hall)}
	arenaEnding := planStart{"ARENA ending", arena, liveHouse, paying(arena, liveHouse)}
	movedToHall := planStart{"HALL after a move from ARENA", hall, none, func(f *storyFan, sc *stripe.Client) paidSubscription {
		paid := paying(arena, hall)(f, sc)
		plan := f.plan()
		require.NotNil(f.t, plan.PeriodEndTime)
		f.advanceClock(sc, paid.clockID, plan.PeriodEndTime.Add(3*time.Hour))
		f.syncUntil(paid.subscriptionID, func(c *assert.CollectT, plan *entity.FollowPlan) {
			assert.Equal(c, hall, plan.Tier)
		})
		f.waitPaidTotal(sc, paid.subscriptionID, arena.MonthlyPrice()+hall.MonthlyPrice())
		return paid
	}}

	tests := []struct {
		from planStart
		to   entity.FollowPlanTier
		// tier and next are the FollowPlan right after the choice.
		tier, next entity.FollowPlanTier
		// renews is the tier of the next period.
		renews entity.FollowPlanTier
	}{
		{atHall, liveHouse, hall, liveHouse, liveHouse},
		{atHall, hall, hall, none, hall},
		{atHall, arena, arena, none, arena},

		{hallEnding, liveHouse, hall, liveHouse, liveHouse},
		{hallEnding, hall, hall, none, hall},
		{hallEnding, arena, arena, none, arena},

		{atArena, liveHouse, arena, liveHouse, liveHouse},
		{atArena, hall, arena, hall, hall},
		{atArena, arena, arena, none, arena},

		{arenaToHall, liveHouse, arena, liveHouse, liveHouse},
		{arenaToHall, hall, arena, hall, hall},
		{arenaToHall, arena, arena, none, arena},

		{arenaEnding, liveHouse, arena, liveHouse, liveHouse},
		{arenaEnding, hall, arena, hall, hall},
		{arenaEnding, arena, arena, none, arena},

		{movedToHall, liveHouse, hall, liveHouse, liveHouse},
		{movedToHall, hall, hall, none, hall},
		// @spec components/entity/follow-plan/preview-subscription-change "After a scheduled move"
		{movedToHall, arena, arena, none, arena},
	}

	// Bounds how many test clocks run at once, so the suite stays under the
	// sandbox's request rate limit.
	running := make(chan struct{}, 4)

	for _, tt := range tests {
		t.Run(tt.from.name+" to "+string(tt.to), func(t *testing.T) {
			t.Parallel()
			running <- struct{}{}
			defer func() { <-running }()

			f := newStoryFan(t, subscriptions, logger)
			paid := tt.from.reach(f, sc)
			start := f.plan()
			requirePlan(t, start, tt.from.tier, tt.from.next)
			require.NotNil(t, start.PeriodEndTime)
			periodEnd := *start.PeriodEndTime
			// More follows than the next smaller tier allows.
			seeded := map[entity.FollowPlanTier]int{hall: 45, arena: 80}[tt.from.tier]
			f.seedFollows(seeded, "nearby")
			// Halfway through the period, so a prorated charge differs from a
			// full month's.
			f.advanceClock(sc, paid.clockID, periodEnd.Add(-15*24*time.Hour))
			before := paidTotal(t, sc, paid.subscriptionID)
			upgrade := tt.tier.FollowLimit() > tt.from.tier.FollowLimit()
			// An upgrade is quoted first, as the app does, and charged as of
			// the quote.
			var quote *entity.FollowPlanQuote
			var quoteTime *time.Time
			if upgrade {
				var err error
				quote, err = f.plans.PreviewTier(ctx, f.userID, tt.to)
				require.NoError(t, err)
				assert.Equal(t, tt.to.MonthlyPrice(), quote.NextChargeAmount)
				assert.WithinDuration(t, periodEnd, quote.NextChargeTime, 0)
				assert.Equal(t, before, paidTotal(t, sc, paid.subscriptionID), "a quote charges nothing")
				requirePlan(t, f.plan(), tt.from.tier, tt.from.next)
				quoteTime = &quote.QuoteTime
			}

			got, err := f.plans.SetTier(ctx, f.userID, tt.to, quoteTime)

			require.NoError(t, err)
			requirePlan(t, got, tt.tier, tt.next)
			assert.Len(t, f.followedIDs(), seeded, "nothing is unfollowed when the fan chooses")
			charged := paidTotal(t, sc, paid.subscriptionID) - before
			if upgrade {
				assert.Equal(t, quote.ChargeAmount, charged, "the fan is charged exactly what was quoted")
				// About half of the monthly difference: 15 of a 28 to 31 day
				// period are left.
				half := float64(tt.tier.MonthlyPrice()-tt.from.tier.MonthlyPrice()) / 2
				assert.InDelta(t, half, charged, 30, "the difference for the rest of the period is charged at once")
			} else {
				assert.Zero(t, charged, "nothing but an upgrade charges when the fan chooses")
			}

			// The next period. Stripe leaves a renewal invoice in draft for
			// about an hour before it charges it.
			f.advanceClock(sc, paid.clockID, periodEnd.Add(3*time.Hour))
			f.syncUntil(paid.subscriptionID, func(c *assert.CollectT, plan *entity.FollowPlan) {
				assert.Equal(c, tt.renews, plan.Tier)
				assert.Nil(c, plan.NextTier)
				assert.Equal(c, entity.FollowPlanStatusActive, plan.Status)
			})
			// LIVE HOUSE costs 0: nothing more is collected.
			f.waitPaidTotal(sc, paid.subscriptionID, before+charged+tt.renews.MonthlyPrice())
			assert.Len(t, f.followedIDs(), min(seeded, tt.renews.FollowLimit()))
		})
	}

	// A day before the renewal the difference is below Stripe's minimum
	// charge: nothing is charged now and the renewal takes it, as quoted.
	t.Run("HALL to arena a day before the renewal", func(t *testing.T) {
		t.Parallel()
		running <- struct{}{}
		defer func() { <-running }()

		f := newStoryFan(t, subscriptions, logger)
		paid := atHall.reach(f, sc)
		plan := f.plan()
		require.NotNil(t, plan.PeriodEndTime)
		periodEnd := *plan.PeriodEndTime
		f.advanceClock(sc, paid.clockID, periodEnd.Add(-24*time.Hour))
		before := paidTotal(t, sc, paid.subscriptionID)

		quote, err := f.plans.PreviewTier(ctx, f.userID, arena)
		require.NoError(t, err)
		assert.Zero(t, quote.ChargeAmount)
		assert.InDelta(t, arena.MonthlyPrice()+13, quote.NextChargeAmount, 3)
		assert.WithinDuration(t, periodEnd, quote.NextChargeTime, 0)

		got, err := f.plans.SetTier(ctx, f.userID, arena, &quote.QuoteTime)

		require.NoError(t, err)
		requirePlan(t, got, arena, none)
		assert.Equal(t, before, paidTotal(t, sc, paid.subscriptionID), "nothing is charged at once")
		f.advanceClock(sc, paid.clockID, periodEnd.Add(3*time.Hour))
		f.waitPaidTotal(sc, paid.subscriptionID, before+quote.NextChargeAmount)
	})

	// A quote from before a renewal cannot be used after it.
	t.Run("HALL to arena with a quote of the last period", func(t *testing.T) {
		t.Parallel()
		running <- struct{}{}
		defer func() { <-running }()

		f := newStoryFan(t, subscriptions, logger)
		paid := atHall.reach(f, sc)
		plan := f.plan()
		require.NotNil(t, plan.PeriodEndTime)
		periodEnd := *plan.PeriodEndTime
		f.advanceClock(sc, paid.clockID, periodEnd.Add(-10*time.Minute))
		quote, err := f.plans.PreviewTier(ctx, f.userID, arena)
		require.NoError(t, err)
		f.advanceClock(sc, paid.clockID, periodEnd.Add(30*time.Minute))
		f.syncUntil(paid.subscriptionID, func(c *assert.CollectT, plan *entity.FollowPlan) {
			if assert.NotNil(c, plan.PeriodEndTime) {
				assert.True(c, plan.PeriodEndTime.After(periodEnd))
			}
		})

		_, err = f.plans.SetTier(ctx, f.userID, arena, &quote.QuoteTime)

		assert.ErrorIs(t, err, apperr.ErrAborted)
		requirePlan(t, f.plan(), hall, none)
	})

	// A card that refuses the upgrade charge changes nothing: not the tier,
	// not a scheduled end, and nothing is collected.
	for _, from := range []planStart{atHall, hallEnding, movedToHall} {
		t.Run(from.name+" to arena with a declining card", func(t *testing.T) {
			t.Parallel()
			running <- struct{}{}
			defer func() { <-running }()

			f := newStoryFan(t, subscriptions, logger)
			paid := from.reach(f, sc)
			f.useDecliningCard(sc, paid)
			before := paidTotal(t, sc, paid.subscriptionID)

			_, err := f.plans.SetTier(ctx, f.userID, arena, nil)

			assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
			require.NoError(t, f.sync(ctx, paid.subscriptionID))
			requirePlan(t, f.plan(), from.tier, from.next)
			assert.Equal(t, before, paidTotal(t, sc, paid.subscriptionID))
		})
	}
}

// requirePlan checks the tier and the scheduled tier ("" for none).
func requirePlan(t *testing.T, plan *entity.FollowPlan, tier, next entity.FollowPlanTier) {
	t.Helper()
	require.Equal(t, tier, plan.Tier)
	if next == "" {
		require.Nil(t, plan.NextTier)
		return
	}
	require.NotNil(t, plan.NextTier)
	require.Equal(t, next, *plan.NextTier)
}

func (f *storyFan) plan() *entity.FollowPlan {
	f.t.Helper()
	plan, err := f.plans.Get(context.Background(), f.userID)
	require.NoError(f.t, err)
	return plan
}

// waitPaidTotal waits until the subscription's invoices have collected want.
func (f *storyFan) waitPaidTotal(sc *stripe.Client, subscriptionID string, want int64) {
	f.t.Helper()
	require.EventuallyWithT(f.t, func(c *assert.CollectT) {
		total, err := readPaidTotal(sc, subscriptionID)
		if assert.NoError(c, err) {
			assert.Equal(c, want, total, "the amount collected in all")
		}
	}, 2*time.Minute, 3*time.Second)
}

// useDecliningCard makes the card on the subscription one that can no longer
// be charged.
func (f *storyFan) useDecliningCard(sc *stripe.Client, paid paidSubscription) {
	f.t.Helper()
	ctx := context.Background()
	failing, err := sc.V1PaymentMethods.Attach(ctx, "pm_card_chargeCustomerFail", &stripe.PaymentMethodAttachParams{
		Customer: stripe.String(paid.customerID),
	})
	require.NoError(f.t, err, "attach the declining test card (needs PaymentMethods: Write)")
	_, err = sc.V1Subscriptions.Update(ctx, paid.subscriptionID, &stripe.SubscriptionUpdateParams{
		DefaultPaymentMethod: stripe.String(failing.ID),
	})
	require.NoError(f.t, err)
}
