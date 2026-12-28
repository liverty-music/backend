package payment_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
)

// TestStripeFollowPlanSubscriptions_ChangeSubscription_Transitions covers
// every state a paid follow plan subscription can be in, times every tier the
// fan can choose, and pins the Stripe requests each one makes. Only a move to
// a bigger tier may charge: every other row must send no new Price and no
// proration. What Stripe then does with these requests, amounts included, is
// TestFollowPlanTransitions_Integration.
func TestStripeFollowPlanSubscriptions_ChangeSubscription_Transitions(t *testing.T) {
	t.Parallel()
	const (
		getSub       = "GET /v1/subscriptions/sub_1"
		updateSub    = "POST /v1/subscriptions/sub_1"
		createSched  = "POST /v1/subscription_schedules"
		updateSched  = "POST /v1/subscription_schedules/sched_1"
		releaseSched = "POST /v1/subscription_schedules/sched_1/release"
	)
	const (
		liveHouse = entity.FollowPlanTierLiveHouse
		hall      = entity.FollowPlanTierHall
		arena     = entity.FollowPlanTierArena
	)
	ending := map[string]any{"cancel_at_period_end": true}

	type state struct {
		name string
		tier entity.FollowPlanTier
		body map[string]any
	}
	atHall := state{"HALL", hall, subscriptionBody("active", hallPrice, nil)}
	hallEnding := state{"HALL ending", hall, subscriptionBody("active", hallPrice, ending)}
	atArena := state{"ARENA", arena, subscriptionBody("active", arenaPrice, nil)}
	arenaToHall := state{"ARENA moving to HALL", arena, subscriptionBody("active", arenaPrice, map[string]any{"schedule": scheduleBody(arenaPrice, hallPrice)})}
	arenaEnding := state{"ARENA ending", arena, subscriptionBody("active", arenaPrice, ending)}
	// The scheduled move has happened; the Schedule stays attached until its
	// last phase ends.
	movedToHall := state{"HALL after a move from ARENA", hall, subscriptionBody("active", hallPrice, map[string]any{"schedule": scheduleBody(hallPrice, "")})}

	type want struct {
		writes []string
		// cancel is the cancel_at_period_end of the last Subscription update,
		// "" when it must not be sent.
		cancel string
		// charges means the one Subscription update moves to the ARENA Price
		// and invoices the difference at once.
		charges bool
		// next is the Price the Schedule moves to, "" when no Schedule is
		// written.
		next string
	}
	tests := []struct {
		from state
		to   entity.FollowPlanTier
		want want
	}{
		{atHall, liveHouse, want{writes: []string{updateSub}, cancel: "true"}},
		{atHall, hall, want{}},
		{atHall, arena, want{writes: []string{updateSub}, cancel: "false", charges: true}},

		{hallEnding, liveHouse, want{writes: []string{updateSub}, cancel: "true"}},
		{hallEnding, hall, want{writes: []string{updateSub}, cancel: "false"}},
		{hallEnding, arena, want{writes: []string{updateSub}, cancel: "false", charges: true}},

		{atArena, liveHouse, want{writes: []string{updateSub}, cancel: "true"}},
		{atArena, hall, want{writes: []string{createSched, updateSched}, next: hallPrice}},
		{atArena, arena, want{}},

		{arenaToHall, liveHouse, want{writes: []string{releaseSched, updateSub}, cancel: "true"}},
		{arenaToHall, hall, want{writes: []string{updateSched}, next: hallPrice}},
		{arenaToHall, arena, want{writes: []string{releaseSched}}},

		{arenaEnding, liveHouse, want{writes: []string{updateSub}, cancel: "true"}},
		{arenaEnding, hall, want{writes: []string{updateSub, createSched, updateSched}, cancel: "false", next: hallPrice}},
		{arenaEnding, arena, want{writes: []string{updateSub}, cancel: "false"}},

		{movedToHall, liveHouse, want{writes: []string{releaseSched, updateSub}, cancel: "true"}},
		{movedToHall, hall, want{writes: []string{releaseSched}}},
		{movedToHall, arena, want{writes: []string{releaseSched, updateSub}, cancel: "false", charges: true}},
	}
	for _, tt := range tests {
		t.Run(tt.from.name+" to "+string(tt.to), func(t *testing.T) {
			t.Parallel()
			price := hallPrice
			if tt.from.tier == arena {
				price = arenaPrice
			}
			stub := newFollowPlanStub(map[string]*stubResponse{
				getSub:       ok(tt.from.body),
				updateSub:    ok(subscriptionBody("active", price, nil)),
				createSched:  ok(scheduleBody(price, "")),
				updateSched:  ok(scheduleBody(price, hallPrice)),
				releaseSched: ok(scheduleBody(price, "")),
			})
			plans := newFollowPlans(t, stub)

			err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", tt.from.tier, tt.to, nil)

			require.NoError(t, err)
			require.Equal(t, tt.want.writes, stub.writes())
			updates := 0
			for _, w := range tt.want.writes {
				if w == updateSub {
					updates++
				}
			}
			if updates > 0 {
				form := stub.form(t, updateSub, updates-1)
				assert.Equal(t, tt.want.cancel, form.Get("cancel_at_period_end"))
				if tt.want.charges {
					assert.Equal(t, arenaPrice, form.Get("items[0][price]"))
					assert.Equal(t, "always_invoice", form.Get("proration_behavior"))
					assert.Equal(t, "pending_if_incomplete", form.Get("payment_behavior"))
				} else {
					assert.Empty(t, form.Get("items[0][price]"), "nothing but an upgrade changes the Price now")
					assert.Empty(t, form.Get("proration_behavior"), "nothing but an upgrade charges now")
				}
			}
			if tt.want.next != "" {
				form := stub.form(t, updateSched, 0)
				assert.Equal(t, price, form.Get("phases[0][items][0][price]"), "the current tier holds until the period ends")
				assert.Equal(t, tt.want.next, form.Get("phases[1][items][0][price]"))
				assert.Equal(t, "release", form.Get("end_behavior"))
			}
		})
	}
}
