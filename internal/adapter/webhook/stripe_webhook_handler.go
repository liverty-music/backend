package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	stripe "github.com/stripe/stripe-go/v87"
	stripewh "github.com/stripe/stripe-go/v87/webhook"

	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-logging/logging"
)

// stripeWebhookUseCase is the subset of [usecase.StripeWebhookService] that
// the handler depends on.
type stripeWebhookUseCase interface {
	HandleEvent(ctx context.Context, event usecase.StripeWebhookEvent) error
}

// StripeWebhookHandler serves `POST /stripe-webhook`. It verifies the
// Stripe-Signature header against the configured webhook signing secret (using
// the Stripe SDK's webhook.ConstructEvent) and then dispatches the parsed event
// to [usecase.StripeWebhookService], which decides what each event means.
//
// # Public endpoint
//
// The handler is mounted on the WebhookServer (port 9090). The load balancer
// routes the path `/stripe-webhook`, and no other path of that server, to it.
// cloud-provisioning holds the route, registers the endpoint with Stripe and
// provides the signing secret as STRIPE_WEBHOOK_SIGNING_SECRET.
//
// # Security note
//
// The Stripe-Signature header is verified with a 300-second tolerance window
// (Stripe's default). Requests with an invalid signature or expired timestamps
// are rejected 401. The signing secret is never logged.
type StripeWebhookHandler struct {
	signingSecret string
	webhookSvc    stripeWebhookUseCase
	logger        *logging.Logger
}

// NewStripeWebhookHandler constructs a handler for Stripe webhook events.
// signingSecret is the webhook endpoint's signing secret from the Stripe
// dashboard (whsec_...); it is verified against the Stripe-Signature header.
// When signingSecret is empty (local dev / pre-provisioning) the handler
// rejects all requests with 503 so the caller is warned rather than silently
// accepted with an empty key.
func NewStripeWebhookHandler(
	signingSecret string,
	webhookSvc stripeWebhookUseCase,
	logger *logging.Logger,
) *StripeWebhookHandler {
	return &StripeWebhookHandler{
		signingSecret: signingSecret,
		webhookSvc:    webhookSvc,
		logger:        logger,
	}
}

// ServeHTTP implements http.Handler.
func (h *StripeWebhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Guard: reject early if the signing secret is not yet configured.
	// This prevents the endpoint from accepting unverified events.
	if h.signingSecret == "" {
		h.logger.Warn(ctx, "stripe webhook: signing secret not configured; rejecting request")
		http.Error(w, "stripe webhook endpoint not yet configured", http.StatusServiceUnavailable)
		return
	}

	// Read the raw body — required for Stripe signature verification.
	// Stripe signs the raw bytes; parsing before verification invalidates it.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		h.logger.Warn(ctx, "stripe webhook: failed to read request body",
			slog.String("error", err.Error()))
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	// Verify the Stripe-Signature header using the v1 scheme.
	// Use ConstructEventWithOptions with IgnoreAPIVersionMismatch=true: Stripe
	// stamps each event with the account/endpoint's configured API version, which
	// generally differs from the pinned stripe-go SDK version. Without this option
	// ConstructEvent rejects such events and the mismatch would be misreported below
	// as a signature failure (401), so Stripe would retry valid deliveries forever.
	event, err := stripewh.ConstructEventWithOptions(
		body, r.Header.Get("Stripe-Signature"), h.signingSecret,
		stripewh.ConstructEventOptions{IgnoreAPIVersionMismatch: true},
	)
	if err != nil {
		// Signature invalid or timestamp too old — reject with 401.
		h.logger.Warn(ctx, "stripe webhook: signature verification failed",
			slog.String("error", err.Error()))
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}

	// Extract charge ref and payment_intent ref from the event payload for
	// charge.* events. The pi_ is used by the use case to resolve the Order;
	// previously only the charge ref was extracted, leaving ProviderPaymentID
	// empty and making the dispute path permanently dead.
	providerChargeID, providerPaymentID := h.extractChargeContext(ctx, event)

	parsed := usecase.StripeWebhookEvent{
		ProviderEventID:   event.ID,
		Type:              usecase.StripeEventType(event.Type),
		ProviderChargeID:  providerChargeID,
		ProviderPaymentID: providerPaymentID,
	}
	h.extractDispute(ctx, event, &parsed)
	h.extractFraudWarning(ctx, event, &parsed)
	h.extractSubscription(ctx, event, &parsed)

	dispatchErr := h.webhookSvc.HandleEvent(ctx, parsed)
	if err := dispatchErr; err != nil {
		h.logger.Error(ctx, "stripe webhook: dispatch error", err,
			slog.String("event_id", event.ID),
			slog.String("event_type", string(event.Type)),
		)
		// Return 500 so Stripe retries. The service is idempotent; retries are safe.
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte("{}")); err != nil && !errors.Is(err, http.ErrHandlerTimeout) {
		h.logger.Error(ctx, "stripe webhook: failed to write response", err)
	}
}

// chargeObjectData is the minimal JSON shape of the `data.object` for
// charge.* events. Only the fields the handler needs are declared; unknown
// fields are ignored by json.Unmarshal.
//
// For charge.refunded the data.object IS a Charge. For charge.dispute.*
// events Stripe's data.object is a Dispute whose `charge` field is the charge id
// string; the Dispute also has a `payment_intent` field. We handle both
// shapes by reading both fields and letting the caller use whichever is set.
type chargeObjectData struct {
	// ID is the object's own id: "ch_..." for a Charge, "dp_..." for a Dispute.
	ID string `json:"id"`
	// Charge is set on a Dispute object and holds the "ch_..." charge id.
	// Empty on a Charge object (the Charge's own id is in ID).
	Charge string `json:"charge"`
	// PaymentIntent is the "pi_..." id, present on both Charge and Dispute.
	// Stripe may encode it as a string or as an expanded object; we handle the
	// string form only (the webhook endpoint should not request expansions).
	PaymentIntent any `json:"payment_intent"`
}

// extractChargeContext parses the charge ref and payment_intent ref from
// charge.* events and an early fraud warning, which names both as a Dispute
// does. For charge.refunded the data.object is a Charge so the
// charge ref is object.id. For charge.dispute.* events the data.object is a
// Dispute so the charge ref is object.charge. In both cases payment_intent is
// a top-level field on the object.
//
// Returns empty strings for other events or on parse failure.
func (h *StripeWebhookHandler) extractChargeContext(ctx context.Context, event stripe.Event) (providerChargeID, providerPaymentID string) {
	// For payment_intent.* events the data.object is the PaymentIntent itself.
	switch usecase.StripeEventType(event.Type) {
	case usecase.StripeEventPaymentIntentSucceeded, usecase.StripeEventPaymentIntentAmountCapturableUpdated:
		var pi struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(event.Data.Raw, &pi); err != nil || pi.ID == "" {
			h.logger.Warn(ctx, "stripe webhook: could not extract the PaymentIntent id",
				slog.String("event_id", event.ID))
			return "", ""
		}
		return "", pi.ID
	}

	switch usecase.StripeEventType(event.Type) {
	case usecase.StripeEventChargeRefunded,
		usecase.StripeEventChargeDisputeCreated,
		usecase.StripeEventChargeDisputeFundsWithdrawn,
		usecase.StripeEventChargeDisputeClosed,
		usecase.StripeEventRadarEarlyFraudWarningCreated:
	default:
		return "", ""
	}

	var obj chargeObjectData
	if err := json.Unmarshal(event.Data.Raw, &obj); err != nil {
		h.logger.Warn(ctx, "stripe webhook: failed to unmarshal charge/dispute data",
			slog.String("event_id", event.ID),
			slog.String("error", err.Error()),
		)
		return "", ""
	}

	// Resolve the charge ref: for a Charge object use its own id; for a Dispute
	// or an early fraud warning use the `charge` field.
	if usecase.StripeEventType(event.Type) == usecase.StripeEventChargeRefunded {
		providerChargeID = obj.ID
	} else {
		providerChargeID = obj.Charge
	}

	// payment_intent may be encoded as a plain string or as an expanded object
	// (if the endpoint registered expansions). We only decode the string form.
	switch v := obj.PaymentIntent.(type) {
	case string:
		providerPaymentID = v
	case map[string]any:
		// Expanded object — extract the id field.
		if id, ok := v["id"].(string); ok {
			providerPaymentID = id
		}
	}

	if providerChargeID == "" || providerPaymentID == "" {
		h.logger.Warn(ctx, "stripe webhook: could not extract charge or payment_intent ref from event",
			slog.String("event_id", event.ID),
			slog.String("event_type", string(event.Type)),
			slog.String("provider_charge_id", providerChargeID),
			slog.String("provider_payment_id", fmt.Sprintf("%v", obj.PaymentIntent)),
		)
	}

	return providerChargeID, providerPaymentID
}

// extractDispute fills the dispute ID, status and evidence due time of a
// charge.dispute.* event.
func (h *StripeWebhookHandler) extractDispute(ctx context.Context, event stripe.Event, parsed *usecase.StripeWebhookEvent) {
	switch parsed.Type {
	case usecase.StripeEventChargeDisputeCreated,
		usecase.StripeEventChargeDisputeFundsWithdrawn,
		usecase.StripeEventChargeDisputeClosed:
	default:
		return
	}
	var dispute struct {
		ID              string `json:"id"`
		Status          string `json:"status"`
		EvidenceDetails struct {
			// DueBy is Stripe's Unix time; 0 or null when no evidence is
			// accepted.
			DueBy int64 `json:"due_by"`
		} `json:"evidence_details"`
	}
	if err := json.Unmarshal(event.Data.Raw, &dispute); err != nil {
		h.logger.Warn(ctx, "stripe webhook: failed to unmarshal dispute data",
			slog.String("event_id", event.ID),
			slog.String("error", err.Error()),
		)
		return
	}
	parsed.ProviderDisputeID = dispute.ID
	parsed.ProviderDisputeStatus = dispute.Status
	if due := dispute.EvidenceDetails.DueBy; due > 0 {
		parsed.EvidenceDueTime = new(time.Unix(due, 0).UTC())
	}
}

// extractFraudWarning fills the id of a radar.early_fraud_warning.created
// event, whose data.object is the warning.
func (h *StripeWebhookHandler) extractFraudWarning(ctx context.Context, event stripe.Event, parsed *usecase.StripeWebhookEvent) {
	if parsed.Type != usecase.StripeEventRadarEarlyFraudWarningCreated {
		return
	}
	var warning struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(event.Data.Raw, &warning); err != nil || warning.ID == "" {
		h.logger.Warn(ctx, "stripe webhook: could not extract the early fraud warning id",
			slog.String("event_id", event.ID))
		return
	}
	parsed.ProviderFraudWarningID = warning.ID
}

// extractSubscription fills the Subscription id of a customer.subscription.*
// event, whose data.object is the Subscription.
func (h *StripeWebhookHandler) extractSubscription(ctx context.Context, event stripe.Event, parsed *usecase.StripeWebhookEvent) {
	switch parsed.Type {
	case usecase.StripeEventCustomerSubscriptionCreated,
		usecase.StripeEventCustomerSubscriptionUpdated,
		usecase.StripeEventCustomerSubscriptionDeleted:
	default:
		return
	}
	var sub struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(event.Data.Raw, &sub); err != nil || sub.ID == "" {
		h.logger.Warn(ctx, "stripe webhook: could not extract the Subscription id",
			slog.String("event_id", event.ID))
		return
	}
	parsed.ProviderSubscriptionID = sub.ID
}
