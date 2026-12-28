package payment

import (
	"context"
	"log/slog"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/entity"
)

var _ entity.FollowPlanSubscriptions = (*NoopFollowPlanSubscriptions)(nil)

// NoopFollowPlanSubscriptions is FollowPlan's provider side in an environment
// without STRIPE_SECRET_KEY: every call fails with Unavailable.
type NoopFollowPlanSubscriptions struct {
	logger *logging.Logger
}

// NewNoopFollowPlanSubscriptions creates FollowPlan's no-op provider side.
func NewNoopFollowPlanSubscriptions(logger *logging.Logger) *NoopFollowPlanSubscriptions {
	return &NoopFollowPlanSubscriptions{logger: logger}
}

func (n *NoopFollowPlanSubscriptions) unavailable(ctx context.Context, op string, attrs ...slog.Attr) error {
	n.logger.Warn(ctx, "follow plan "+op+" skipped: STRIPE_SECRET_KEY is not configured", attrs...)
	return apperr.New(codes.Unavailable, "payment provider is not configured")
}

// StartSubscription returns Unavailable because no Stripe key is configured.
func (n *NoopFollowPlanSubscriptions) StartSubscription(ctx context.Context, userID string, tier entity.FollowPlanTier, _ *string) (*entity.StartedFollowPlanSubscription, error) {
	return nil, n.unavailable(ctx, "start", slog.String("user_id", userID), slog.String("tier", string(tier)))
}

// SetCustomerEmail returns Unavailable because no Stripe key is configured.
func (n *NoopFollowPlanSubscriptions) SetCustomerEmail(ctx context.Context, providerCustomerID, _ string) error {
	return n.unavailable(ctx, "customer email", slog.String("customer_id", providerCustomerID))
}

// PreviewSubscriptionChange returns Unavailable because no Stripe key is configured.
func (n *NoopFollowPlanSubscriptions) PreviewSubscriptionChange(ctx context.Context, providerSubscriptionID string, to entity.FollowPlanTier, _ time.Time) (*entity.FollowPlanQuote, error) {
	return nil, n.unavailable(ctx, "preview", slog.String("subscription_id", providerSubscriptionID), slog.String("tier", string(to)))
}

// ChangeSubscription returns Unavailable because no Stripe key is configured.
func (n *NoopFollowPlanSubscriptions) ChangeSubscription(ctx context.Context, _, providerSubscriptionID string, _, to entity.FollowPlanTier, _ *time.Time) error {
	return n.unavailable(ctx, "change", slog.String("subscription_id", providerSubscriptionID), slog.String("tier", string(to)))
}

// EndSubscriptions returns Unavailable because no Stripe key is configured.
func (n *NoopFollowPlanSubscriptions) EndSubscriptions(ctx context.Context, providerCustomerID string) error {
	return n.unavailable(ctx, "end", slog.String("customer_id", providerCustomerID))
}

// GetSubscriptionIDByPayment returns Unavailable because no Stripe key is configured.
func (n *NoopFollowPlanSubscriptions) GetSubscriptionIDByPayment(ctx context.Context, providerPaymentID string) (string, error) {
	return "", n.unavailable(ctx, "read by payment", slog.String("provider_payment_id", providerPaymentID))
}

// GetSubscription returns Unavailable because no Stripe key is configured.
func (n *NoopFollowPlanSubscriptions) GetSubscription(ctx context.Context, providerSubscriptionID string) (*entity.FollowPlanSubscription, error) {
	return nil, n.unavailable(ctx, "read", slog.String("subscription_id", providerSubscriptionID))
}

// CreateBillingPageLink returns Unavailable because no Stripe key is configured.
func (n *NoopFollowPlanSubscriptions) CreateBillingPageLink(ctx context.Context, providerCustomerID, _ string) (string, error) {
	return "", n.unavailable(ctx, "billing page", slog.String("customer_id", providerCustomerID))
}
