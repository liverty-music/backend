package payment_test

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/testutil/stripesandbox"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	stripe "github.com/stripe/stripe-go/v87"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/payment"
)

// TestFollowPlanRestrictedKey_Integration runs every request the follow plan
// adapters send with STRIPE_FOLLOW_PLAN_KEY, a restricted key of the same
// sandbox that has exactly the permissions of production's key. A new request
// that needs another permission fails here and not in production. It also
// checks that Stripe refuses that key a ticket's charge, payout and refund,
// so nothing the backend does can charge for a ticket while only follow plans
// are sold.
//
// STRIPE_SECRET_KEY, the sandbox's wider key, prepares the Prices, confirms
// the payments as the fan's browser does with the publishable key, and cleans
// up. The test skips while STRIPE_FOLLOW_PLAN_KEY is not set.
func TestFollowPlanRestrictedKey_Integration(t *testing.T) {
	sc := stripe.NewClient(stripeTestKey(t))
	key := os.Getenv("STRIPE_FOLLOW_PLAN_KEY")
	if key == "" {
		t.Skip("set STRIPE_FOLLOW_PLAN_KEY to a restricted key with production's permissions to run")
	}
	require.True(t, strings.HasPrefix(key, "rk_test_"), "STRIPE_FOLLOW_PLAN_KEY must be a restricted test-mode key (rk_test_)")

	ctx := context.Background()
	logger := mustLogger(t)
	prices, portalID := stripesandbox.ProvisionFollowPlan(t, sc)
	plans, err := payment.NewStripeFollowPlanSubscriptions(ctx, key, prices, portalID, logger)
	require.NoError(t, err, "start: read the Prices")

	confirm := func(secret string) string {
		t.Helper()
		id, _, ok := strings.Cut(secret, "_secret_")
		require.True(t, ok, "the confirmation secret is a PaymentIntent's")
		pi, err := sc.V1PaymentIntents.Confirm(ctx, id, &stripe.PaymentIntentConfirmParams{
			PaymentMethod: stripe.String("pm_card_visa"),
			ReturnURL:     stripe.String("https://example.com/plan"),
		})
		require.NoError(t, err)
		require.Equal(t, stripe.PaymentIntentStatusSucceeded, pi.Status)
		return id
	}
	waitActive := func(id string) {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			sub, err := plans.GetSubscription(ctx, id)
			if assert.NoError(c, err) {
				assert.Equal(c, entity.FollowPlanSubscriptionActive, sub.State)
			}
		}, time.Minute, 2*time.Second)
	}

	userID := entity.NewID()
	pending, err := plans.StartSubscription(ctx, userID, entity.FollowPlanTierArena, nil)
	require.NoError(t, err, "create the Customer and the Subscription")
	customerID := pending.ProviderCustomerID
	t.Cleanup(func() {
		if _, err := sc.V1Customers.Delete(context.Background(), customerID, nil); err != nil {
			t.Logf("delete the Customer %s: %v", customerID, err)
		}
	})
	started, err := plans.StartSubscription(ctx, userID, entity.FollowPlanTierHall, &customerID)
	require.NoError(t, err, "end the pending Subscription of another tier and start one")
	reused, err := plans.StartSubscription(ctx, userID, entity.FollowPlanTierHall, &customerID)
	require.NoError(t, err, "find the pending Subscription again")
	require.Equal(t, started.ProviderSubscriptionID, reused.ProviderSubscriptionID)
	id := started.ProviderSubscriptionID
	paymentIntentID := confirm(started.PaymentConfirmationSecret)
	waitActive(id)
	disputed, err := plans.GetSubscriptionIDByPayment(ctx, paymentIntentID)
	require.NoError(t, err, "find the Subscription of a payment")
	assert.Equal(t, id, disputed)

	quoteTime := time.Now().Truncate(time.Second)
	_, err = plans.PreviewSubscriptionChange(ctx, id, entity.FollowPlanTierArena, quoteTime)
	require.NoError(t, err, "preview the upgrade")

	changes := []struct {
		name     string
		from, to entity.FollowPlanTier
	}{
		{"upgrade", entity.FollowPlanTierHall, entity.FollowPlanTierArena},
		{"schedule the smaller paid tier", entity.FollowPlanTierArena, entity.FollowPlanTierHall},
		{"withdraw the scheduled tier", entity.FollowPlanTierArena, entity.FollowPlanTierArena},
		{"schedule the end", entity.FollowPlanTierArena, entity.FollowPlanTierLiveHouse},
		{"withdraw the scheduled end", entity.FollowPlanTierArena, entity.FollowPlanTierArena},
	}
	for _, c := range changes {
		require.NoError(t, plans.ChangeSubscription(ctx, entity.NewID(), id, c.from, c.to, nil), c.name)
		_, err := plans.GetSubscription(ctx, id)
		require.NoError(t, err, "read after: %s", c.name)
	}

	require.NoError(t, plans.SetCustomerEmail(ctx, customerID, "follow-plan-it@example.com"), "set the email address")
	customer, err := sc.V1Customers.Retrieve(ctx, customerID, nil)
	require.NoError(t, err)
	assert.Equal(t, "follow-plan-it@example.com", customer.Email)

	link, err := plans.CreateBillingPageLink(ctx, customerID, "https://example.com/plan")
	require.NoError(t, err, "open the billing page")
	assert.True(t, strings.HasPrefix(link, "https://"), link)

	require.NoError(t, plans.EndSubscriptions(ctx, customerID), "end every Subscription")
	assert.True(t, subscriptionEnded(t, sc, id))
	customer, err = sc.V1Customers.Retrieve(ctx, customerID, nil)
	require.NoError(t, err)
	assert.Empty(t, customer.Email, "Stripe unset the address")

	restricted := stripe.NewClient(key)
	refused := map[string]func() error{
		"charge for a ticket": func() error {
			_, err := restricted.V1PaymentIntents.Create(ctx, &stripe.PaymentIntentCreateParams{
				Amount: new(int64(1000)), Currency: stripe.String(string(stripe.CurrencyJPY)),
			})
			return err
		},
		"pay an Organizer": func() error {
			_, err := restricted.V1Transfers.Create(ctx, &stripe.TransferCreateParams{
				Amount: new(int64(1000)), Currency: stripe.String(string(stripe.CurrencyJPY)), Destination: stripe.String("acct_none"),
			})
			return err
		},
		"refund a payment": func() error {
			_, err := restricted.V1Refunds.Create(ctx, &stripe.RefundCreateParams{PaymentIntent: stripe.String(paymentIntentID)})
			return err
		},
	}
	for name, call := range refused {
		var stripeErr *stripe.Error
		if assert.ErrorAs(t, call(), &stripeErr, name) {
			assert.Equal(t, http.StatusForbidden, stripeErr.HTTPStatusCode, "%s is refused for lack of permission", name)
		}
	}
}
