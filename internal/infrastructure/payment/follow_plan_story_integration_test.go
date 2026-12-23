package payment_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	stripe "github.com/stripe/stripe-go/v87"

	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/messaging"
	"github.com/liverty-music/backend/internal/infrastructure/payment"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/config"
)

// TestFollowPlanStory_Integration runs the backend half of the story
// stories/choose-a-follow-plan against the Stripe sandbox and the test
// PostgreSQL: the real StripeFollowPlanSubscriptions, FollowPlanUseCase and
// FollowRepository, with Stripe's test cards and a test clock per paying fan
// for the period end and the failed renewal. The webhook is not involved: the
// test calls Sync where Stripe's notice would.
//
// The Stripe objects the tiers need (a Product, the HALL and ARENA Prices, a
// billing portal configuration) are created once per sandbox and found again
// by their lookup keys and metadata. The story's screens (the follow-limit
// sheet, the guest's Sign Up invitation) are the frontend's tests.
//
// Opt-in like the other integration tests; see stripeTestKey.
func TestFollowPlanStory_Integration(t *testing.T) {
	key := stripeTestKey(t)
	ctx := context.Background()
	logger := mustLogger(t)
	sc := stripe.NewClient(key)

	requireStripePermissions(t, sc)
	prices, portalID := provisionFollowPlan(t, sc)
	subscriptions, err := payment.NewStripeFollowPlanSubscriptions(ctx, key, prices, portalID, logger)
	require.NoError(t, err)

	// @spec stories/choose-a-follow-plan "LIVE HOUSE fan taps a 31st artist"
	t.Run("LIVE HOUSE fan taps a 31st artist", func(t *testing.T) {
		t.Parallel()
		f := newStoryFan(t, subscriptions, logger)
		f.seedFollows(30, "nearby")

		err := f.follows.Follow(ctx, f.userID, f.newArtist())

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition, "the follow is refused at the limit, which opens the follow-limit sheet")
		assert.Len(t, f.followedIDs(), 30)
		assert.Zero(t, f.followCreatedAnnouncements(), "no concert search starts")
	})

	// @spec stories/choose-a-follow-plan "Fan pays for HALL"
	t.Run("Fan pays for HALL", func(t *testing.T) {
		t.Parallel()
		f := newStoryFan(t, subscriptions, logger)
		f.seedFollows(30, "nearby")
		tapped := f.newArtist()
		require.ErrorIs(t, f.follows.Follow(ctx, f.userID, tapped), apperr.ErrFailedPrecondition)

		f.pay(sc, entity.FollowPlanTierHall)
		require.NoError(t, f.follows.Follow(ctx, f.userID, tapped))

		plan, err := f.plans.Get(ctx, f.userID)
		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierHall, plan.Tier)
		assert.Equal(t, 50, plan.Tier.FollowLimit(), "the Plan screen shows / 50組")
		assert.Len(t, f.followedIDs(), 31)
		assert.Contains(t, f.followedIDs(), tapped)
		assert.Equal(t, 1, f.followCreatedAnnouncements(), "the tapped artist's first concert search starts")
	})

	// @spec stories/choose-a-follow-plan "HALL fan returns to LIVE HOUSE"
	t.Run("HALL fan returns to LIVE HOUSE", func(t *testing.T) {
		t.Parallel()
		f := newStoryFan(t, subscriptions, logger)
		paid := f.pay(sc, entity.FollowPlanTierHall)
		followed := f.seedFollows(45, "nearby")
		// The last 30 followed: without the picks the keep rule would keep the
		// first 30 (same hype, earliest create time), so the result shows the
		// picks were applied.
		picked := followed[15:]
		require.NoError(t, f.plans.SetKeptArtists(ctx, f.userID, picked))

		plan, err := f.plans.SetTier(ctx, f.userID, entity.FollowPlanTierLiveHouse, nil)
		require.NoError(t, err)
		require.Equal(t, entity.FollowPlanTierHall, plan.Tier, "HALL lasts until the period ends")
		require.NotNil(t, plan.NextTier)
		require.Equal(t, entity.FollowPlanTierLiveHouse, *plan.NextTier)
		require.NotNil(t, plan.PeriodEndTime)
		require.Len(t, f.followedIDs(), 45, "nothing is unfollowed before the period ends")

		f.advanceClock(sc, paid.clockID, plan.PeriodEndTime.Add(time.Hour))
		f.syncUntil(paid.subscriptionID, func(c *assert.CollectT, plan *entity.FollowPlan) {
			assert.Equal(c, entity.FollowPlanTierLiveHouse, plan.Tier)
		})

		assert.ElementsMatch(t, picked, f.followedIDs(), "exactly the picked artists remain")
		assert.Equal(t, entity.FollowPlanTierHall.MonthlyPrice(), paidTotal(t, sc, paid.subscriptionID), "the fan was not charged again")
	})

	// @spec components/entity/follow-plan/change-subscription "Hall to Arena"
	// @spec components/usecase/follow-plan/set-tier "Upgrade"
	t.Run("HALL fan moves to ARENA halfway through the period", func(t *testing.T) {
		t.Parallel()
		f := newStoryFan(t, subscriptions, logger)
		paid := f.pay(sc, entity.FollowPlanTierHall)
		hall, err := f.plans.Get(ctx, f.userID)
		require.NoError(t, err)
		require.NotNil(t, hall.PeriodEndTime)
		f.advanceClock(sc, paid.clockID, time.Now().Add(15*24*time.Hour))

		plan, err := f.plans.SetTier(ctx, f.userID, entity.FollowPlanTierArena, nil)

		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierArena, plan.Tier, "ARENA at once, as SetTier answers")
		assert.Nil(t, plan.NextTier)
		assert.Equal(t, 100, plan.Tier.FollowLimit(), "the Plan screen shows / 100組")
		require.NotNil(t, plan.PeriodEndTime)
		assert.Equal(t, *hall.PeriodEndTime, *plan.PeriodEndTime, "the period does not restart")
		hallPrice := entity.FollowPlanTierHall.MonthlyPrice()
		difference := paidTotal(t, sc, paid.subscriptionID) - hallPrice
		// About half of the 400 JPY monthly difference: 15 of a 30 or 31 day
		// period are left.
		assert.InDelta(t, 200, difference, 30, "the difference for the rest of the period is charged at once")

		// The next period renews at the ARENA price. Stripe leaves a renewal
		// invoice in draft for about an hour before it charges it, so the clock
		// goes past that (as in "Card expired") and the test waits for the
		// payment.
		f.advanceClock(sc, paid.clockID, plan.PeriodEndTime.Add(3*time.Hour))
		f.syncUntil(paid.subscriptionID, func(c *assert.CollectT, plan *entity.FollowPlan) {
			assert.Equal(c, entity.FollowPlanTierArena, plan.Tier)
			assert.Equal(c, entity.FollowPlanStatusActive, plan.Status)
		})
		renewed := hallPrice + difference + entity.FollowPlanTierArena.MonthlyPrice()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			total, err := readPaidTotal(sc, paid.subscriptionID)
			if assert.NoError(c, err) {
				assert.Equal(c, renewed, total, "the renewal charges the ARENA price")
			}
		}, 2*time.Minute, 3*time.Second)
	})

	// @spec stories/choose-a-follow-plan "Card expired"
	t.Run("Card expired", func(t *testing.T) {
		t.Parallel()
		f := newStoryFan(t, subscriptions, logger)
		paid := f.pay(sc, entity.FollowPlanTierArena)
		// 80 follows of every hype level, followed one minute apart in an
		// order that mixes the levels: the 30 kept are the 10 away, the 15
		// nearby, and the 5 earliest home follows.
		hypes := map[string]int{"away": 10, "nearby": 15, "home": 25, "watch": 30}
		var expected []string
		var homeKept int
		for i, hype := range interleave(hypes) {
			id := f.seedFollow(hype, i)
			switch {
			case hype == "away" || hype == "nearby":
				expected = append(expected, id)
			case hype == "home" && homeKept < 5:
				expected = append(expected, id)
				homeKept++
			}
		}
		require.Len(t, f.followedIDs(), 80)

		// The card on the subscription can no longer be charged.
		failing, err := sc.V1PaymentMethods.Attach(ctx, "pm_card_chargeCustomerFail", &stripe.PaymentMethodAttachParams{
			Customer: stripe.String(paid.customerID),
		})
		require.NoError(t, err, "attach the declining test card (needs PaymentMethods: Write)")
		_, err = sc.V1Subscriptions.Update(ctx, paid.subscriptionID, &stripe.SubscriptionUpdateParams{
			DefaultPaymentMethod: stripe.String(failing.ID),
		})
		require.NoError(t, err)

		plan, err := f.plans.Get(ctx, f.userID)
		require.NoError(t, err)
		require.NotNil(t, plan.PeriodEndTime)
		now := plan.PeriodEndTime.Add(3 * time.Hour)
		f.advanceClock(sc, paid.clockID, now)
		f.syncUntil(paid.subscriptionID, func(c *assert.CollectT, plan *entity.FollowPlan) {
			assert.Equal(c, entity.FollowPlanTierArena, plan.Tier, "the tier holds while the renewal is retried")
			assert.Equal(c, entity.FollowPlanStatusPaymentFailed, plan.Status)
		})
		assert.Len(t, f.followedIDs(), 80)
		link, err := f.plans.OpenBillingPage(ctx, f.userID)
		require.NoError(t, err, "the fan can open the billing page to update the card")
		assert.True(t, strings.HasPrefix(link, "https://"), link)

		// Stripe retries the renewal and ends the subscription when the
		// retries fail (the sandbox's "cancel the subscription" setting).
		for range 3 {
			if subscriptionEnded(t, sc, paid.subscriptionID) {
				break
			}
			now = now.Add(30 * 24 * time.Hour)
			f.advanceClock(sc, paid.clockID, now)
		}
		require.True(t, subscriptionEnded(t, sc, paid.subscriptionID),
			"Stripe ends the subscription after its retries; if it stays past_due, set the sandbox's "+
				"Billing > Subscriptions > failed payments setting to cancel the subscription, as in production")

		f.syncUntil(paid.subscriptionID, func(c *assert.CollectT, plan *entity.FollowPlan) {
			assert.Equal(c, entity.FollowPlanTierLiveHouse, plan.Tier)
		})
		assert.ElementsMatch(t, expected, f.followedIDs(), "the 30 artists with the highest hype levels remain")
	})

	// @spec stories/choose-a-follow-plan "Follow and unfollow repeatedly"
	t.Run("Follow and unfollow repeatedly", func(t *testing.T) {
		t.Parallel()
		f := newStoryFan(t, subscriptions, logger)
		// An ARENA fan; the daily cap reads no Stripe state, so the stored
		// plan stands in for a paid one.
		arena := entity.NewFollowPlan(f.userID)
		arena.Tier = entity.FollowPlanTierArena
		arena.ProviderCustomerID = new("cus_e2e_" + f.userID)
		arena.ProviderSubscriptionID = new("sub_e2e_" + f.userID)
		require.NoError(t, f.planRepo.Upsert(ctx, arena))

		artists := make([]string, 50)
		for i := range artists {
			artists[i] = f.newArtist()
			require.NoError(t, f.follows.Follow(ctx, f.userID, artists[i]))
		}
		for _, id := range artists {
			require.NoError(t, f.follows.Unfollow(ctx, f.userID, id))
		}

		err := f.follows.Follow(ctx, f.userID, f.newArtist())

		assert.ErrorIs(t, err, apperr.ErrResourceExhausted, "50 is the most for today")
		assert.Empty(t, f.followedIDs())
		assert.Equal(t, 50, f.followCreatedAnnouncements(), "no search starts for the refused follow")
	})
}

// storyFan is a signed-in fan in a database of the test's own, with the
// repositories and the FollowPlan usecase over it.
type storyFan struct {
	t        *testing.T
	db       *rdb.Database
	follows  *rdb.FollowRepository
	planRepo *rdb.FollowPlanRepository
	plans    usecase.FollowPlanUseCase
	// workflows waits for the workflows the fan's calls start.
	workflows *workflow.Client
	userID    string
	seeded    int
	// clock is the time of the fan's Stripe test clock once it has been
	// advanced; nil means the real time.
	clock *time.Time
}

func newStoryFan(t *testing.T, subscriptions entity.FollowPlanSubscriptions, logger *logging.Logger) *storyFan {
	t.Helper()
	ctx := context.Background()
	clone := testutil.NewDatabase(t)
	db, err := rdb.New(ctx, config.DatabaseConfig{
		Host:              "localhost",
		Port:              clone.Port,
		Name:              clone.Name,
		User:              "test-user",
		SSLMode:           "disable",
		Schema:            "app",
		MaxOpenConns:      4,
		MaxIdleConns:      2,
		ConnMaxLifetime:   1800,
		MaxConnIdleTime:   600,
		HealthCheckPeriod: 60,
	}, true, logger)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	outbox := messaging.NewOutbox(watermill.NopLogger{}, pb.NewAnnouncementEncoder())
	follows := rdb.NewFollowRepository(db, outbox)
	planRepo := rdb.NewFollowPlanRepository(db)
	f := &storyFan{
		t:        t,
		db:       db,
		follows:  follows,
		planRepo: planRepo,
		userID:   entity.NewID(),
	}
	f.startWorkflows(clone, usecase.FollowPlanDeps{
		Plans: planRepo, Subscriptions: subscriptions, Follows: follows, Users: rdb.NewUserRepository(db, outbox),
		Transactor: rdb.NewTransactor(db), ReturnURL: "https://example.com/plan", SellsPaid: true, Now: f.now, Logger: logger,
	})
	_, err = db.Pool.Exec(ctx,
		`INSERT INTO users (id, name, email, provider_user_id, preferred_language) VALUES ($1, 'E2E fan', 'fan@example.com', $2, 'ja')`,
		f.userID, "e2e-"+f.userID)
	require.NoError(t, err)
	return f
}

// startWorkflows starts the worker that runs the fan's tier changes and Syncs,
// and the API's use case that starts them.
func (f *storyFan) startWorkflows(clone testutil.TestDatabase, deps usecase.FollowPlanDeps) {
	f.t.Helper()
	ctx := context.Background()
	newPool := func() *pgxpool.Pool {
		pool, err := pgxpool.New(ctx, clone.URL("app")+"&pool_max_conns=3")
		require.NoError(f.t, err)
		f.t.Cleanup(pool.Close)
		return pool
	}
	rt, err := workflow.NewRuntime(ctx, newPool(), deps.Logger)
	require.NoError(f.t, err)
	worker := usecase.NewFollowPlanUseCase(deps)
	workflow.Register(rt, usecase.WorkflowChangeFollowPlan, worker.RunChange)
	workflow.Register(rt, usecase.WorkflowSyncFollowPlan, worker.RunSync)
	require.NoError(f.t, rt.Launch())
	f.t.Cleanup(func() { _ = rt.Close() })
	f.workflows, err = workflow.NewClient(ctx, newPool(), deps.Logger)
	require.NoError(f.t, err)
	f.t.Cleanup(func() { _ = f.workflows.Close() })
	deps.Workflows = f.workflows
	f.plans = usecase.NewFollowPlanUseCase(deps)
}

// sync runs a Sync to its end, as a notice of Stripe starts one.
func (f *storyFan) sync(ctx context.Context, subscriptionID string) error {
	eventID := entity.NewID()
	if err := f.plans.StartSync(ctx, eventID, subscriptionID); err != nil {
		return err
	}
	return f.workflows.Await(ctx, usecase.WorkflowSyncFollowPlan+":"+eventID, time.Minute, nil)
}

// newArtist stores an artist and returns its id.
func (f *storyFan) newArtist() string {
	f.t.Helper()
	id := entity.NewID()
	_, err := f.db.Pool.Exec(context.Background(),
		`INSERT INTO artists (id, name, mbid, listening_mbid) VALUES ($1, $2, $3, $3)`, id, "E2E artist "+id, entity.NewID())
	require.NoError(f.t, err)
	return id
}

// seedFollow stores a follow the fan made before the test, at the hype level,
// minute minutes after the first one; it records no new follow of today and
// announces nothing.
func (f *storyFan) seedFollow(hype string, minute int) string {
	f.t.Helper()
	id := f.newArtist()
	_, err := f.db.Pool.Exec(context.Background(),
		`INSERT INTO followed_artists (user_id, artist_id, hype, hype_set_by, create_time) VALUES ($1, $2, $3, 'fan', $4)`,
		f.userID, id, hype, time.Now().Add(-30*24*time.Hour).Add(time.Duration(minute)*time.Minute))
	require.NoError(f.t, err)
	f.seeded++
	return id
}

// seedFollows stores n earlier follows at one hype level, in follow order.
func (f *storyFan) seedFollows(n int, hype string) []string {
	f.t.Helper()
	ids := make([]string, n)
	for i := range ids {
		ids[i] = f.seedFollow(hype, f.seeded)
	}
	return ids
}

func (f *storyFan) followedIDs() []string {
	f.t.Helper()
	followed, err := f.follows.ListByUser(context.Background(), f.userID)
	require.NoError(f.t, err)
	ids := make([]string, 0, len(followed))
	for _, a := range followed {
		ids = append(ids, a.Artist.ID)
	}
	return ids
}

// followCreatedAnnouncements counts the FOLLOW.created announcements, each of
// which starts the artist's concert search when it has never been searched.
func (f *storyFan) followCreatedAnnouncements() int {
	f.t.Helper()
	var n int
	require.NoError(f.t, f.db.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM watermill_events_outbox WHERE payload->>'destination_topic' = $1`,
		entity.SubjectFollowCreated).Scan(&n))
	return n
}

// paidSubscription is a fan's paid follow plan in the sandbox.
type paidSubscription struct {
	clockID        string
	customerID     string
	subscriptionID string
}

// pay makes the fan pay for tier as the app does: Subscribe, then the payment
// confirmed with a valid test card, then Stripe's notice (Sync). The fan's
// Customer is created beforehand on a test clock of its own, which the test
// advances to the period end; the clock, and the Customer and Subscription on
// it, are deleted when the test ends.
func (f *storyFan) pay(sc *stripe.Client, tier entity.FollowPlanTier) paidSubscription {
	f.t.Helper()
	ctx := context.Background()
	clock, err := sc.V1TestHelpersTestClocks.Create(ctx, &stripe.TestHelpersTestClockCreateParams{
		FrozenTime: new(time.Now().Unix()),
		Name:       stripe.String("E2E follow plan " + f.t.Name()),
	})
	require.NoError(f.t, err, "create a test clock (needs Test clocks: Write)")
	f.t.Cleanup(func() {
		if _, err := sc.V1TestHelpersTestClocks.Delete(context.Background(), clock.ID, nil); err != nil {
			f.t.Logf("delete the test clock %s: %v", clock.ID, err)
		}
	})
	customerParams := &stripe.CustomerCreateParams{TestClock: stripe.String(clock.ID), Name: stripe.String("E2E follow plan fan")}
	customerParams.AddMetadata("user_id", f.userID)
	customer, err := sc.V1Customers.Create(ctx, customerParams)
	require.NoError(f.t, err, "create the Customer (needs Customers: Write)")
	stored := entity.NewFollowPlan(f.userID)
	stored.ProviderCustomerID = &customer.ID
	require.NoError(f.t, f.planRepo.Upsert(ctx, stored))

	secret, err := f.plans.Subscribe(ctx, f.userID, tier)
	require.NoError(f.t, err)
	paymentIntentID, _, ok := strings.Cut(secret, "_secret_")
	require.True(f.t, ok, "the confirmation secret is a PaymentIntent's")
	pi, err := sc.V1PaymentIntents.Confirm(ctx, paymentIntentID, &stripe.PaymentIntentConfirmParams{
		PaymentMethod: stripe.String("pm_card_visa"),
		ReturnURL:     stripe.String("https://example.com/plan"),
	})
	require.NoError(f.t, err)
	require.Equal(f.t, stripe.PaymentIntentStatusSucceeded, pi.Status)

	var subscriptionID string
	for sub, err := range sc.V1Subscriptions.List(ctx, &stripe.SubscriptionListParams{Customer: stripe.String(customer.ID)}).All(ctx) {
		require.NoError(f.t, err)
		subscriptionID = sub.ID
	}
	require.NotEmpty(f.t, subscriptionID)
	f.syncUntil(subscriptionID, func(c *assert.CollectT, plan *entity.FollowPlan) {
		assert.Equal(c, tier, plan.Tier)
		assert.Equal(c, entity.FollowPlanStatusActive, plan.Status)
	})
	return paidSubscription{clockID: clock.ID, customerID: customer.ID, subscriptionID: subscriptionID}
}

// syncUntil runs Sync, as Stripe's notices would, until the fan's FollowPlan
// passes check.
func (f *storyFan) syncUntil(subscriptionID string, check func(c *assert.CollectT, plan *entity.FollowPlan)) {
	f.t.Helper()
	ctx := context.Background()
	require.EventuallyWithT(f.t, func(c *assert.CollectT) {
		if !assert.NoError(c, f.sync(ctx, subscriptionID)) {
			return
		}
		plan, err := f.plans.Get(ctx, f.userID)
		if !assert.NoError(c, err) {
			return
		}
		check(c, plan)
	}, 2*time.Minute, 3*time.Second)
}

// advanceClock moves the test clock to to and waits until Stripe has run
// everything due by then.
// now is the fan's time: the Stripe test clock's once it has been advanced.
func (f *storyFan) now() time.Time {
	if f.clock != nil {
		return *f.clock
	}
	return time.Now()
}

func (f *storyFan) advanceClock(sc *stripe.Client, clockID string, to time.Time) {
	f.t.Helper()
	ctx := context.Background()
	_, err := sc.V1TestHelpersTestClocks.Advance(ctx, clockID, &stripe.TestHelpersTestClockAdvanceParams{
		FrozenTime: new(to.Unix()),
	})
	require.NoError(f.t, err)
	// A plain loop, not EventuallyWithT: a clock that failed must stop the
	// test here, and FailNow inside EventuallyWithT's condition ends only the
	// condition's goroutine.
	deadline := time.Now().Add(5 * time.Minute)
	for {
		// A read that fails is tried again on the next poll.
		clock, err := sc.V1TestHelpersTestClocks.Retrieve(ctx, clockID, nil)
		status := stripe.TestHelpersTestClockStatusAdvancing
		if err == nil {
			status = clock.Status
		}
		switch {
		case status == stripe.TestHelpersTestClockStatusReady:
			f.clock = &to
			return
		case status == stripe.TestHelpersTestClockStatusInternalFailure:
			f.t.Fatalf("the test clock %s failed to advance", clockID)
		case time.Now().After(deadline):
			f.t.Fatalf("the test clock %s is not ready after 5 minutes (last status %s, last read error %v)", clockID, status, err)
		}
		time.Sleep(3 * time.Second)
	}
}

func subscriptionEnded(t *testing.T, sc *stripe.Client, id string) bool {
	t.Helper()
	sub, err := sc.V1Subscriptions.Retrieve(context.Background(), id, nil)
	require.NoError(t, err)
	t.Logf("subscription %s is %s", id, sub.Status)
	return sub.Status == stripe.SubscriptionStatusCanceled || sub.Status == stripe.SubscriptionStatusUnpaid
}

// paidTotal sums what the subscription's invoices collected.
func paidTotal(t *testing.T, sc *stripe.Client, subscriptionID string) int64 {
	t.Helper()
	total, err := readPaidTotal(sc, subscriptionID)
	require.NoError(t, err, "list the invoices (needs Invoices: Read)")
	return total
}

// readPaidTotal is paidTotal for a wait: a failed read is returned, not fatal,
// so the next poll tries again.
func readPaidTotal(sc *stripe.Client, subscriptionID string) (int64, error) {
	ctx := context.Background()
	var total int64
	for inv, err := range sc.V1Invoices.List(ctx, &stripe.InvoiceListParams{Subscription: stripe.String(subscriptionID)}).All(ctx) {
		if err != nil {
			return 0, err
		}
		total += inv.AmountPaid
	}
	return total, nil
}

// interleave lists each hype level count times, taking one of each remaining
// level in turn, so the follow order mixes the levels.
func interleave(counts map[string]int) []string {
	levels := []string{"watch", "home", "nearby", "away"}
	left := make(map[string]int, len(counts))
	total := 0
	for k, v := range counts {
		left[k] = v
		total += v
	}
	out := make([]string, 0, total)
	for len(out) < total {
		for _, l := range levels {
			if left[l] > 0 {
				out = append(out, l)
				left[l]--
			}
		}
	}
	return out
}

// requireStripePermissions reads one object of every kind the story writes and
// fails with the list of kinds the key may not read, so one run names every
// permission a restricted key is missing.
func requireStripePermissions(t *testing.T, sc *stripe.Client) {
	t.Helper()
	ctx := context.Background()
	one := stripe.ListParams{Limit: stripe.Int64(1)}
	checks := []struct {
		permission string
		list       func() error
	}{
		{"Products", func() error {
			return firstErr(sc.V1Products.List(ctx, &stripe.ProductListParams{ListParams: one}).All(ctx))
		}},
		{"Prices", func() error {
			return firstErr(sc.V1Prices.List(ctx, &stripe.PriceListParams{ListParams: one}).All(ctx))
		}},
		{"Customers", func() error {
			return firstErr(sc.V1Customers.List(ctx, &stripe.CustomerListParams{ListParams: one}).All(ctx))
		}},
		{"PaymentMethods", func() error {
			_, err := sc.V1PaymentMethods.Retrieve(ctx, "pm_card_visa", nil)
			return err
		}},
		{"Subscriptions", func() error {
			return firstErr(sc.V1Subscriptions.List(ctx, &stripe.SubscriptionListParams{ListParams: one}).All(ctx))
		}},
		{"Subscription Schedules", func() error {
			return firstErr(sc.V1SubscriptionSchedules.List(ctx, &stripe.SubscriptionScheduleListParams{ListParams: one}).All(ctx))
		}},
		{"Invoices", func() error {
			return firstErr(sc.V1Invoices.List(ctx, &stripe.InvoiceListParams{ListParams: one}).All(ctx))
		}},
		{"Customer portal", func() error {
			return firstErr(sc.V1BillingPortalConfigurations.List(ctx, &stripe.BillingPortalConfigurationListParams{ListParams: one}).All(ctx))
		}},
		{"Test clocks", func() error {
			return firstErr(sc.V1TestHelpersTestClocks.List(ctx, &stripe.TestHelpersTestClockListParams{ListParams: one}).All(ctx))
		}},
	}
	var missing []string
	for _, c := range checks {
		err := c.list()
		var stripeErr *stripe.Error
		switch {
		case err == nil:
		case errors.As(err, &stripeErr) && (stripeErr.HTTPStatusCode == 401 || stripeErr.HTTPStatusCode == 403):
			missing = append(missing, c.permission)
		default:
			require.NoError(t, err, "read %s", c.permission)
		}
	}
	require.Empty(t, missing, "the Stripe key may not read these resources; give it Write on each, "+
		"see docs/stripe-sandbox-e2e.md")
}

func firstErr[T any](seq func(yield func(T, error) bool)) error {
	for _, err := range seq {
		return err
	}
	return nil
}

// The sandbox's follow plan objects, found again by these keys.
const (
	e2eHallLookupKey   = "e2e_follow_plan_hall"
	e2eArenaLookupKey  = "e2e_follow_plan_arena"
	e2eMetadataKey     = "e2e"
	e2eMetadataValue   = "follow-plan"
	e2eProductName     = "E2E follow plan"
	e2ePortalNameValue = "E2E follow plan billing page"
)

// provisionFollowPlan returns the sandbox's HALL and ARENA Prices and billing
// portal configuration, creating what is missing: Prices as cloud-provisioning
// makes them (monthly JPY, tax inclusive, follow_plan_tier metadata) and a
// configuration with the same features (update the card, see the invoices).
func provisionFollowPlan(t *testing.T, sc *stripe.Client) (payment.FollowPlanPriceIDs, string) {
	t.Helper()
	ctx := context.Background()
	found := map[string]*stripe.Price{}
	for p, err := range sc.V1Prices.List(ctx, &stripe.PriceListParams{
		LookupKeys: []*string{stripe.String(e2eHallLookupKey), stripe.String(e2eArenaLookupKey)},
	}).All(ctx) {
		require.NoError(t, err)
		found[p.LookupKey] = p
	}
	productID := ""
	for _, p := range found {
		if p.Product != nil {
			productID = p.Product.ID
		}
	}
	price := func(lookupKey string, tier entity.FollowPlanTier) string {
		if p, ok := found[lookupKey]; ok {
			return p.ID
		}
		if productID == "" {
			params := &stripe.ProductCreateParams{Name: stripe.String(e2eProductName)}
			params.AddMetadata(e2eMetadataKey, e2eMetadataValue)
			product, err := sc.V1Products.Create(ctx, params)
			require.NoError(t, err, "create the E2E Product (needs Products: Write)")
			productID = product.ID
		}
		params := &stripe.PriceCreateParams{
			Product:     stripe.String(productID),
			Currency:    stripe.String(string(stripe.CurrencyJPY)),
			UnitAmount:  new(tier.MonthlyPrice()),
			TaxBehavior: stripe.String(string(stripe.PriceTaxBehaviorInclusive)),
			Recurring:   &stripe.PriceCreateRecurringParams{Interval: stripe.String(string(stripe.PriceRecurringIntervalMonth))},
			LookupKey:   stripe.String(lookupKey),
			Nickname:    stripe.String(fmt.Sprintf("E2E follow plan %s", tier)),
		}
		params.AddMetadata("follow_plan_tier", string(tier))
		created, err := sc.V1Prices.Create(ctx, params)
		require.NoError(t, err, "create the E2E %s Price (needs Prices: Write)", tier)
		return created.ID
	}
	prices := payment.FollowPlanPriceIDs{
		Hall:  price(e2eHallLookupKey, entity.FollowPlanTierHall),
		Arena: price(e2eArenaLookupKey, entity.FollowPlanTierArena),
	}

	for c, err := range sc.V1BillingPortalConfigurations.List(ctx, &stripe.BillingPortalConfigurationListParams{
		Active: new(true),
	}).All(ctx) {
		require.NoError(t, err)
		if c.Metadata[e2eMetadataKey] == e2eMetadataValue {
			return prices, c.ID
		}
	}
	params := &stripe.BillingPortalConfigurationCreateParams{
		Name: stripe.String(e2ePortalNameValue),
		Features: &stripe.BillingPortalConfigurationCreateFeaturesParams{
			PaymentMethodUpdate: &stripe.BillingPortalConfigurationCreateFeaturesPaymentMethodUpdateParams{Enabled: new(true)},
			InvoiceHistory:      &stripe.BillingPortalConfigurationCreateFeaturesInvoiceHistoryParams{Enabled: new(true)},
			CustomerUpdate:      &stripe.BillingPortalConfigurationCreateFeaturesCustomerUpdateParams{Enabled: new(false)},
			SubscriptionCancel:  &stripe.BillingPortalConfigurationCreateFeaturesSubscriptionCancelParams{Enabled: new(false)},
		},
	}
	params.AddMetadata(e2eMetadataKey, e2eMetadataValue)
	created, err := sc.V1BillingPortalConfigurations.Create(ctx, params)
	require.NoError(t, err, "create the E2E billing portal configuration (needs Customer portal: Write)")
	return prices, created.ID
}
