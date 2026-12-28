package usecase

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

// StripeEventType is the Stripe webhook event type string.
// We define only the subset the settlement layer handles.
type StripeEventType string

const (
	// StripeEventChargeRefunded fires when a Stripe Refund is applied against
	// a Charge. Used to confirm refund-initiated state changes.
	StripeEventChargeRefunded StripeEventType = "charge.refunded"
	// StripeEventChargeDisputeCreated fires when a card issuer opens a dispute
	// (an inquiry or a chargeback). It is answered by DisputeUseCase.Respond.
	StripeEventChargeDisputeCreated StripeEventType = "charge.dispute.created"
	// StripeEventChargeDisputeFundsWithdrawn fires when the disputed money is
	// taken back: for every chargeback, an escalated inquiry included.
	StripeEventChargeDisputeFundsWithdrawn StripeEventType = "charge.dispute.funds_withdrawn"
	// StripeEventChargeDisputeClosed fires when a dispute closes. It is settled
	// by DisputeUseCase.Settle.
	StripeEventChargeDisputeClosed StripeEventType = "charge.dispute.closed"
	// StripeEventRadarEarlyFraudWarningCreated fires when the card issuer warns
	// that a payment is fraudulent, usually before a dispute. It stops the
	// renewal of the follow plan the payment was made for.
	StripeEventRadarEarlyFraudWarningCreated StripeEventType = "radar.early_fraud_warning.created"
	// StripeEventTransferReversed fires when a Transfer is reversed via a
	// transfer_reversal. Used for audit confirmation.
	StripeEventTransferReversed StripeEventType = "transfer.reversed"
	// StripeEventPayoutPaid fires when the platform's own payout to its bank
	// account completes. Informational for the settlement layer.
	StripeEventPayoutPaid StripeEventType = "payout.paid"
	// StripeEventPayoutFailed fires when the platform's own payout fails.
	StripeEventPayoutFailed StripeEventType = "payout.failed"
	// StripeEventPaymentIntentSucceeded fires when a card authorization is captured:
	// a checkout's or a lottery win's capture, both made by OrderUseCase.Issue.
	// It is acknowledged without effect.
	StripeEventPaymentIntentSucceeded StripeEventType = "payment_intent.succeeded"
	// StripeEventPaymentIntentAmountCapturableUpdated fires when a card
	// authorization becomes Authorized: the fan completed card authentication.
	// HandleEvent finds the card authorization and routes it to the Confirm of
	// the entry it pays for, with no calling fan.
	StripeEventPaymentIntentAmountCapturableUpdated StripeEventType = "payment_intent.amount_capturable_updated"
	// StripeEventCustomerSubscriptionCreated fires when a Subscription is
	// created. HandleEvent starts FollowPlanUseCase.RunSync for it, as for the two
	// below.
	StripeEventCustomerSubscriptionCreated StripeEventType = "customer.subscription.created"
	// StripeEventCustomerSubscriptionUpdated fires when a Subscription changes:
	// paid, renewal failed, a change scheduled or withdrawn.
	StripeEventCustomerSubscriptionUpdated StripeEventType = "customer.subscription.updated"
	// StripeEventCustomerSubscriptionDeleted fires when a Subscription ends.
	StripeEventCustomerSubscriptionDeleted StripeEventType = "customer.subscription.deleted"
)

// FollowPlanStarter starts what a notice of the payment provider asks of a
// fan's FollowPlan. FollowPlanUseCase satisfies it.
type FollowPlanStarter interface {
	// StartSync is [FollowPlanUseCase.StartSync].
	StartSync(ctx context.Context, providerEventID, providerSubscriptionID string) error
	// StopRenewal is [FollowPlanUseCase.StopRenewal].
	StopRenewal(ctx context.Context, in StopRenewalRequest) error
}

// DisputeStarter starts the workflows that answer and settle a dispute.
// DisputeUseCase satisfies it. Interfaces are defined where consumed
// (AGENTS.md rule).
type DisputeStarter interface {
	// StartRespond is [DisputeUseCase.StartRespond].
	StartRespond(ctx context.Context, req RespondDisputeRequest, evidenceDueTime *time.Time) error
	// StartSettle is [DisputeUseCase.StartSettle].
	StartSettle(ctx context.Context, req SettleDisputeRequest) error
}

// StripeWebhookEvent carries the parsed, signature-verified payload from a
// Stripe webhook call. The caller (HTTP handler) is responsible for signature
// verification and JSON decoding; the use case receives the already-parsed
// envelope.
type StripeWebhookEvent struct {
	// ProviderEventID is the unique Stripe event id (e.g. "evt_..."). Used as
	// the deduplication key to ensure each event is applied at most once.
	ProviderEventID string
	// Type is the Stripe event type string.
	Type StripeEventType
	// ProviderChargeID is the affected Charge id ("ch_..."), populated for charge.*
	// events. May be empty for other event types.
	ProviderChargeID string
	// ProviderPaymentID is the payment provider's ID for the payment ("pi_...") of the
	// charge, if the handler could extract it from the event payload. The use
	// case layer resolves this to an Order via OrderRepository. For
	// charge.dispute.* events and an early fraud warning it is the object's
	// payment_intent field.
	// May be empty when unavailable or for non-charge events.
	ProviderPaymentID string
	// ProviderDisputeID is the dispute of a charge.dispute.* event ("du_...");
	// empty otherwise.
	ProviderDisputeID string
	// ProviderFraudWarningID is the warning of a radar.early_fraud_warning.*
	// event ("issfr_..."); empty otherwise.
	ProviderFraudWarningID string
	// ProviderDisputeStatus is the provider's status of that dispute, as the
	// notice carries it.
	ProviderDisputeStatus string
	// EvidenceDueTime is the evidence due time the dispute notice carries; nil
	// when it carries none.
	EvidenceDueTime *time.Time
	// ProviderSubscriptionID is the Subscription ("sub_...") of a
	// customer.subscription.* event; empty otherwise.
	ProviderSubscriptionID string
}

// StripeWebhookService processes incoming Stripe webhook events idempotently.
// It is the settlement-side entry point for inbound refund/dispute/transfer/
// payout events. Idempotency is enforced by the ProcessedWebhookEventRepository:
// each provider event id is applied at most once regardless of how many times
// Stripe delivers it.
type StripeWebhookService interface {
	// HandleEvent processes one Stripe webhook event. The caller must have
	// already verified the Stripe-Signature header (via
	// stripe/webhook.ConstructEvent) before calling this method. HandleEvent
	// applies the event at most once (a provider event id already recorded as
	// processed is skipped, and the id is recorded after the event is applied,
	// so a failed one is applied again on redelivery) and dispatches based on
	// event type. Unknown event types are accepted (200 OK) and logged at INFO
	// level; they are NOT errors.
	//
	// A card authorization that became Authorized
	// (payment_intent.amount_capturable_updated) is decided by the entry it
	// pays for, by its purpose: LotteryEntryUseCase.StartConfirm for a lottery
	// entry, ResaleEntryUseCase.StartConfirm for a resale entry. The notice is
	// acknowledged once the decision started, whatever its outcome. One the
	// platform did not open (NotFound), one that is not Authorized any more,
	// and one that pays for a Checkout or has no known purpose are
	// acknowledged without effect.
	//
	// A Subscription that was created, changed or ended
	// (customer.subscription.*) starts FollowPlanUseCase.RunSync, which has no
	// effect for one that is not a follow plan subscription; the notice is
	// acknowledged once the workflow is started.
	//
	// A dispute opened or escalated against a payment of no Order, and an early
	// fraud warning (radar.early_fraud_warning.created), run
	// FollowPlanUseCase.StopRenewal, which has no effect for a payment of no
	// follow plan.
	//
	// # Possible errors
	//
	//  - Internal: database or payment-provider failure during dispatch.
	HandleEvent(ctx context.Context, event StripeWebhookEvent) error
}

// stripeWebhookService implements [StripeWebhookService].
type stripeWebhookService struct {
	processedRepo ProcessedWebhookEventRepository
	// orderRepo resolves a dispute's provider payment ID to its Order.
	orderRepo          entity.OrderRepository
	disputes           DisputeStarter
	cardAuthorizations entity.CardAuthorizationRepository
	lotteryEntries     LotteryEntryUseCase
	resaleEntries      ResaleEntryUseCase
	followPlans        FollowPlanStarter
	logger             *logging.Logger
}

// Compile-time interface compliance check.
var _ StripeWebhookService = (*stripeWebhookService)(nil)

// NewStripeWebhookService constructs a StripeWebhookService with the given
// dependencies. All parameters are required and must not be nil.
func NewStripeWebhookService(
	processedRepo ProcessedWebhookEventRepository,
	orderRepo entity.OrderRepository,
	disputes DisputeStarter,
	cardAuthorizations entity.CardAuthorizationRepository,
	lotteryEntries LotteryEntryUseCase,
	resaleEntries ResaleEntryUseCase,
	followPlans FollowPlanStarter,
	logger *logging.Logger,
) StripeWebhookService {
	return &stripeWebhookService{
		processedRepo:      processedRepo,
		orderRepo:          orderRepo,
		disputes:           disputes,
		cardAuthorizations: cardAuthorizations,
		lotteryEntries:     lotteryEntries,
		resaleEntries:      resaleEntries,
		followPlans:        followPlans,
		logger:             logger,
	}
}

// HandleEvent implements [StripeWebhookService].
func (s *stripeWebhookService) HandleEvent(ctx context.Context, event StripeWebhookEvent) error {
	// TODO: for very high throughput, move dispatch to an async queue and call
	// HandleEvent from a worker. The current synchronous model is safe but
	// couples Stripe's 30-second response timeout to our processing latency.
	// The idempotency check stays as-is; the queue handles back-pressure.
	return s.applyOnce(ctx, event.ProviderEventID, event.Type, func(ctx context.Context) error {
		return s.dispatch(ctx, event)
	})
}

// applyOnce runs apply for the provider event at most once: it skips a
// provider event id already recorded as processed, and records it after apply
// succeeds. A failed apply is not recorded, so a redelivery runs it again.
func (s *stripeWebhookService) applyOnce(ctx context.Context, providerEventID string, eventType StripeEventType, apply func(ctx context.Context) error) error {
	// -- idempotency fast-path: skip duplicate deliveries immediately. --
	already, err := s.processedRepo.IsProcessed(ctx, providerEventID)
	if err != nil {
		return err
	}
	if already {
		s.logger.Info(ctx, "stripe webhook: duplicate event; already applied (idempotent skip)",
			slog.String("event_id", providerEventID),
			slog.String("event_type", string(eventType)),
		)
		return nil
	}

	// Apply first. On failure the event is NOT marked processed so Stripe
	// retries. A MarkProcessed failure propagates (an error → 500) so the
	// idempotency row is durably written before we return 200. Combined with
	// an idempotent apply, a double delivery on retry is safe.
	if err := apply(ctx); err != nil {
		return err
	}

	// -- durably record the event as processed. --
	// If MarkProcessed fails we return an error → HTTP 500 → Stripe retries.
	// The retry hits the idempotency fast-path (if the row was written by a
	// concurrent winner) or applies again (idempotent) and re-attempts the
	// write.
	if err := s.processedRepo.MarkProcessed(ctx, providerEventID); err != nil {
		s.logger.Error(ctx, "stripe webhook: failed to mark event as processed; returning 500 so Stripe retries", err,
			slog.String("event_id", providerEventID),
			slog.String("event_type", string(eventType)),
		)
		return apperr.Wrap(err, codes.Internal, "stripe webhook: failed to record processed event")
	}

	return nil
}

// dispatch routes the event to its type-specific handler.
func (s *stripeWebhookService) dispatch(ctx context.Context, event StripeWebhookEvent) error {
	switch event.Type {
	case StripeEventChargeDisputeCreated:
		return s.startRespond(ctx, event, false)
	case StripeEventChargeDisputeFundsWithdrawn:
		return s.startRespond(ctx, event, true)
	case StripeEventChargeDisputeClosed:
		return s.startSettle(ctx, event)
	case StripeEventRadarEarlyFraudWarningCreated:
		return s.stopRenewalAfterWarning(ctx, event)
	case StripeEventPaymentIntentAmountCapturableUpdated:
		return s.confirmEntry(ctx, event)
	case StripeEventCustomerSubscriptionCreated, StripeEventCustomerSubscriptionUpdated, StripeEventCustomerSubscriptionDeleted:
		return s.syncFollowPlan(ctx, event)
	case StripeEventPaymentIntentSucceeded:
		// The capture is the response to the platform's own call, made inside
		// OrderUseCase.Issue, and Order.Issue announced the Order when Issue
		// made it Paid; the notice changes nothing.
		s.logger.Info(ctx, "stripe webhook: payment_intent.succeeded received (informational; issued by its issue workflow)",
			slog.String("event_id", event.ProviderEventID),
			slog.String("provider_payment_id", event.ProviderPaymentID),
		)
		return nil
	case StripeEventChargeRefunded:
		// A refund that we initiated via RefundOrder is already applied by the
		// use case. This event confirms it at the Stripe level; informational.
		s.logger.Info(ctx, "stripe webhook: charge.refunded event received (informational; refund already applied)",
			slog.String("event_id", event.ProviderEventID),
			slog.String("provider_charge_id", event.ProviderChargeID),
		)
		return nil
	case StripeEventTransferReversed, StripeEventPayoutPaid, StripeEventPayoutFailed:
		// Informational events: log and mark processed; no additional action.
		s.logger.Info(ctx, "stripe webhook: informational event received",
			slog.String("event_id", event.ProviderEventID),
			slog.String("event_type", string(event.Type)),
		)
		return nil
	default:
		// Unknown event type: accept (do not return error → Stripe must not retry).
		s.logger.Info(ctx, "stripe webhook: unknown event type; accepted and skipped",
			slog.String("event_id", event.ProviderEventID),
			slog.String("event_type", string(event.Type)),
		)
		return nil
	}
}

// syncFollowPlan starts FollowPlanUseCase.RunSync for the Subscription of a
// customer.subscription.* notice. A start that fails is Internal, so the
// notice is not recorded and Stripe delivers it again.
func (s *stripeWebhookService) syncFollowPlan(ctx context.Context, event StripeWebhookEvent) error {
	attrs := []slog.Attr{
		slog.String("event_id", event.ProviderEventID),
		slog.String("event_type", string(event.Type)),
		slog.String("provider_subscription_id", event.ProviderSubscriptionID),
	}
	if event.ProviderSubscriptionID == "" {
		return apperr.New(codes.Internal, "stripe webhook: subscription notice without a subscription id", attrs...)
	}
	if err := s.followPlans.StartSync(ctx, event.ProviderEventID, event.ProviderSubscriptionID); err != nil {
		return apperr.Wrap(err, codes.Internal, "stripe webhook: failed to start the sync of the follow plan", attrs...)
	}
	return nil
}

// stopRenewalAfterWarning stops the renewal of the follow plan whose payment
// the card issuer warns about. A warning on any other payment has no effect.
func (s *stripeWebhookService) stopRenewalAfterWarning(ctx context.Context, event StripeWebhookEvent) error {
	if event.ProviderPaymentID == "" || event.ProviderFraudWarningID == "" {
		s.logger.Warn(ctx, "stripe webhook: early fraud warning without a payment or warning ID; manual review required",
			slog.String("event_id", event.ProviderEventID))
		return nil
	}
	return s.stopRenewal(ctx, event, StopRenewalRequest{
		ProviderPaymentID: event.ProviderPaymentID, CauseID: event.ProviderFraudWarningID, FraudWarning: true,
	})
}

func (s *stripeWebhookService) stopRenewal(ctx context.Context, event StripeWebhookEvent, req StopRenewalRequest) error {
	if err := s.followPlans.StopRenewal(ctx, req); err != nil {
		return apperr.Wrap(err, codes.Internal, "stripe webhook: failed to stop the renewal of a follow plan",
			slog.String("event_id", event.ProviderEventID), slog.String("provider_payment_id", req.ProviderPaymentID))
	}
	return nil
}

// startRespond starts the answer to a dispute opened against an Order's
// payment, or, for the notice that the money was taken back, to its escalation.
// A payment of no Order may be a follow plan's, whose renewal is stopped.
func (s *stripeWebhookService) startRespond(ctx context.Context, event StripeWebhookEvent, escalation bool) error {
	orderID, ok, err := s.disputedOrder(ctx, event)
	if err != nil {
		return err
	}
	if !ok {
		if event.ProviderPaymentID == "" || event.ProviderDisputeID == "" {
			return nil
		}
		return s.stopRenewal(ctx, event, StopRenewalRequest{
			ProviderPaymentID: event.ProviderPaymentID, CauseID: event.ProviderDisputeID,
		})
	}
	if err := s.disputes.StartRespond(ctx, RespondDisputeRequest{
		OrderID:           orderID,
		ProviderDisputeID: event.ProviderDisputeID,
		Escalation:        escalation,
	}, event.EvidenceDueTime); err != nil {
		return apperr.Wrap(err, codes.Internal, "stripe webhook: failed to start the answer to a dispute")
	}
	return nil
}

// startSettle starts the settlement of a closed dispute: Won when it was won or
// an inquiry closed without a chargeback, Lost when it was lost or a
// prevention service refunded the cardholder.
func (s *stripeWebhookService) startSettle(ctx context.Context, event StripeWebhookEvent) error {
	var outcome DisputeOutcome
	switch event.ProviderDisputeStatus {
	case "won", "warning_closed":
		outcome = DisputeOutcomeWon
	case "lost", "prevented":
		outcome = DisputeOutcomeLost
	default:
		// A status this code does not know cannot be settled: fail so the
		// notice is delivered again and the failures alert an admin.
		return apperr.New(codes.Internal, "stripe webhook: a dispute closed with an unknown status",
			slog.String("event_id", event.ProviderEventID), slog.String("status", event.ProviderDisputeStatus))
	}
	orderID, ok, err := s.disputedOrder(ctx, event)
	if err != nil {
		return err
	}
	if !ok {
		// A follow plan's payment has no Settlement to correct: the opened
		// dispute already stopped the renewal and alerted an admin.
		s.logger.Info(ctx, "stripe webhook: a dispute of no order was closed",
			slog.String("provider_dispute_id", event.ProviderDisputeID), slog.String("provider_payment_id", event.ProviderPaymentID),
			slog.String("status", event.ProviderDisputeStatus))
		return nil
	}
	if err := s.disputes.StartSettle(ctx, SettleDisputeRequest{
		OrderID:           orderID,
		ProviderDisputeID: event.ProviderDisputeID,
		Outcome:           outcome,
	}); err != nil {
		return apperr.Wrap(err, codes.Internal, "stripe webhook: failed to start the settlement of a dispute")
	}
	return nil
}

// disputedOrder finds the Order of a dispute notice by its provider payment ID.
// It reports false, with no error, when the notice names no payment or one of
// no Order, which the caller handles.
func (s *stripeWebhookService) disputedOrder(ctx context.Context, event StripeWebhookEvent) (entity.OrderID, bool, error) {
	attrs := []slog.Attr{
		slog.String("event_id", event.ProviderEventID),
		slog.String("provider_dispute_id", event.ProviderDisputeID),
		slog.String("provider_payment_id", event.ProviderPaymentID),
	}
	if event.ProviderPaymentID == "" || event.ProviderDisputeID == "" {
		s.logger.Warn(ctx, "stripe webhook: dispute notice without a payment or dispute ID; manual review required", attrs...)
		return "", false, nil
	}
	order, err := s.orderRepo.GetByProviderPaymentID(ctx, event.ProviderPaymentID)
	if errors.Is(err, apperr.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, apperr.Wrap(err, codes.Internal, "stripe webhook: failed to resolve the order of a dispute")
	}
	return order.ID, true, nil
}

// confirmEntry finds the card authorization the payment provider reports
// Authorized by the payment provider's ID and starts the decision that makes it
// into the entry it pays for, by its purpose, without waiting for the outcome. See [StripeWebhookService.HandleEvent]
// for what is acknowledged without effect. Any other failure is returned as
// Internal so the provider delivers the notice again.
func (s *stripeWebhookService) confirmEntry(ctx context.Context, event StripeWebhookEvent) error {
	if event.ProviderPaymentID == "" {
		s.logger.Warn(ctx, "stripe webhook: amount_capturable_updated without a PaymentIntent id; skipped",
			slog.String("event_id", event.ProviderEventID))
		return nil
	}
	ca, err := s.cardAuthorizations.GetByProviderCardAuthorizationID(ctx, event.ProviderPaymentID)
	switch {
	case errors.Is(err, apperr.ErrNotFound):
		s.logger.Info(ctx, "stripe webhook: card authorization the platform did not open; acknowledged",
			slog.String("event_id", event.ProviderEventID),
			slog.String("provider_payment_id", event.ProviderPaymentID))
		return nil
	case err != nil:
		return apperr.Wrap(err, codes.Internal, "stripe webhook: failed to find the card authorization",
			slog.String("event_id", event.ProviderEventID),
			slog.String("provider_payment_id", event.ProviderPaymentID))
	}
	if ca.Status != entity.CardAuthorizationStatusAuthorized {
		// Decided already, or lapsed: a late or repeated notice.
		return nil
	}
	switch {
	case ca.Purchase.IsLotteryEntry():
		err = s.lotteryEntries.StartConfirm(ctx, ca.ID)
	case ca.Purchase.IsResaleEntry():
		err = s.resaleEntries.StartConfirm(ctx, ca.ID)
	}
	if err != nil {
		return apperr.Wrap(err, codes.Internal, "stripe webhook: failed to start the confirmation of the entry",
			slog.String("event_id", event.ProviderEventID),
			slog.String("provider_payment_id", event.ProviderPaymentID))
	}
	return nil
}
