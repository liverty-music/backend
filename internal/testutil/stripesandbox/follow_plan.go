// Package stripesandbox prepares the objects the Stripe Sandbox E2E tests need
// in the sandbox account.
package stripesandbox

import (
	"context"
	"fmt"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/payment"
	"github.com/stretchr/testify/require"
	stripe "github.com/stripe/stripe-go/v87"
)

// The sandbox's follow plan objects, found again by these keys.
const (
	e2eHallLookupKey   = "e2e_follow_plan_hall"
	e2eArenaLookupKey  = "e2e_follow_plan_arena"
	e2eMetadataKey     = "e2e"
	e2eMetadataValue   = "follow-plan"
	e2eProductName     = "E2E follow plan"
	e2ePortalNameValue = "E2E follow plan billing page"
)

// ProvisionFollowPlan returns the sandbox's HALL and ARENA Prices and billing
// portal configuration, creating what is missing: Prices as cloud-provisioning
// makes them (monthly JPY, tax inclusive, follow_plan_tier metadata) and a
// configuration with the same features (update the card, see the invoices).
func ProvisionFollowPlan(t *testing.T, sc *stripe.Client) (payment.FollowPlanPriceIDs, string) {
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
	return prices, provisionBillingPortal(t, sc)
}

// provisionBillingPortal returns the id of the sandbox's follow plan billing
// portal configuration, creating it when it is missing.
func provisionBillingPortal(t *testing.T, sc *stripe.Client) string {
	t.Helper()
	ctx := context.Background()
	for c, err := range sc.V1BillingPortalConfigurations.List(ctx, &stripe.BillingPortalConfigurationListParams{
		Active: new(true),
	}).All(ctx) {
		require.NoError(t, err)
		if c.Metadata[e2eMetadataKey] == e2eMetadataValue {
			return c.ID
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
	return created.ID
}
