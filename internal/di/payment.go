package di

import (
	"context"
	"fmt"

	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	infrapayment "github.com/liverty-music/backend/internal/infrastructure/payment"
	"github.com/liverty-music/backend/internal/infrastructure/repository"
	"github.com/liverty-music/backend/pkg/config"
)

// paymentProviders are the payment provider parts of the Order, Settlement,
// PayoutAccount and Dispute repositories.
type paymentProviders struct {
	orders         repository.OrderPayments
	settlements    repository.SettlementPayouts
	payoutAccounts repository.PayoutAccountProvider
	disputes       rdb.DisputeProvider
}

// newPaymentProviders returns the Stripe adapters when a secret key is
// configured, otherwise no-ops that fail with Unavailable, so local
// development starts without a Stripe account (outside local the key is
// required, see config.ServerConfig.Validate).
func newPaymentProviders(stripeSecretKey string, logger *logging.Logger) paymentProviders {
	if stripeSecretKey == "" {
		return paymentProviders{
			orders:         infrapayment.NewNoopOrderPayments(logger),
			settlements:    infrapayment.NewNoopSettlementPayouts(logger),
			payoutAccounts: infrapayment.NewNoopPayoutAccounts(logger),
			disputes:       infrapayment.NewNoopDisputes(logger),
		}
	}
	return paymentProviders{
		orders:         infrapayment.NewStripeOrderPayments(stripeSecretKey, logger),
		settlements:    infrapayment.NewStripeSettlementPayouts(stripeSecretKey, logger),
		payoutAccounts: infrapayment.NewStripePayoutAccounts(stripeSecretKey, logger),
		disputes:       infrapayment.NewStripeDisputes(stripeSecretKey, logger),
	}
}

// newFollowPlanSubscriptions returns FollowPlan's Stripe side when a secret key
// is configured, otherwise the no-op that fails with Unavailable. The Stripe
// side reads both plan Prices first; a Price that cannot be read or differs
// from the tier table fails startup, so a fan is never charged other than the
// price the app shows.
func newFollowPlanSubscriptions(ctx context.Context, stripeSecretKey string, cfg config.StripeFollowPlanConfig, logger *logging.Logger) (entity.FollowPlanSubscriptions, error) {
	if stripeSecretKey == "" {
		return infrapayment.NewNoopFollowPlanSubscriptions(logger), nil
	}
	plans, err := infrapayment.NewStripeFollowPlanSubscriptions(ctx, stripeSecretKey,
		infrapayment.FollowPlanPriceIDs{Hall: cfg.HallPriceID, Arena: cfg.ArenaPriceID},
		cfg.BillingPortalConfigurationID, logger)
	if err != nil {
		return nil, fmt.Errorf("follow plan subscriptions: %w", err)
	}
	return plans, nil
}
