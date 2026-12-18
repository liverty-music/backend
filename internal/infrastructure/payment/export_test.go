package payment

import (
	"context"

	"github.com/pannpers/go-logging/logging"
)

// NewStripeCardAuthorizationProviderForTest points the card authorization
// repository at a stub Stripe API.
func NewStripeCardAuthorizationProviderForTest(secretKey, apiURL string, policy CardAuthorizationPolicy, logger *logging.Logger) *StripeCardAuthorizationProvider {
	return newStripeCardAuthorizationProvider(secretKey, apiURL, policy, logger)
}

// NewStripeOrderPaymentsForTest points the Order's payment operations at a
// stub Stripe API.
func NewStripeOrderPaymentsForTest(secretKey, apiURL string, logger *logging.Logger) *StripeOrderPayments {
	return &StripeOrderPayments{newStripeConnectAt(secretKey, apiURL, logger)}
}

// NewStripeSettlementPayoutsForTest points the Settlement's payouts at a stub
// Stripe API.
func NewStripeSettlementPayoutsForTest(secretKey, apiURL string, logger *logging.Logger) *StripeSettlementPayouts {
	return &StripeSettlementPayouts{newStripeConnectAt(secretKey, apiURL, logger)}
}

// NewStripePayoutAccountsForTest points the PayoutAccount's operations at a
// stub Stripe API.
func NewStripePayoutAccountsForTest(secretKey, apiURL string, logger *logging.Logger) *StripePayoutAccounts {
	return &StripePayoutAccounts{newStripeConnectAt(secretKey, apiURL, logger)}
}

// NewStripeDisputesForTest points the Dispute's provider operations at a stub
// Stripe API.
func NewStripeDisputesForTest(secretKey, apiURL string, logger *logging.Logger) *StripeDisputes {
	return &StripeDisputes{newStripeConnectAt(secretKey, apiURL, logger)}
}

// NewStripeFollowPlanSubscriptionsForTest points FollowPlan's provider side at
// a stub Stripe API.
func NewStripeFollowPlanSubscriptionsForTest(ctx context.Context, secretKey, apiURL string, prices FollowPlanPriceIDs, billingPortalConfigurationID string, logger *logging.Logger) (*StripeFollowPlanSubscriptions, error) {
	return newStripeFollowPlanSubscriptions(ctx, secretKey, apiURL, prices, billingPortalConfigurationID, logger)
}

// NewStripeFollowPlanEnderForTest points the follow plan ender at a stub
// Stripe API.
func NewStripeFollowPlanEnderForTest(secretKey, apiURL string, logger *logging.Logger) *StripeFollowPlanEnder {
	return newStripeFollowPlanEnder(secretKey, apiURL, logger)
}
