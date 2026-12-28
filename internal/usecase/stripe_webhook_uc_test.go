package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// webhookFixture holds the mocks of a StripeWebhookService under test.
type webhookFixture struct {
	processed *ucmocks.MockProcessedWebhookEventRepository
	orders    *entitymocks.MockOrderRepository
	disputes  *ucmocks.MockDisputeStarter
	cards     *entitymocks.MockCardAuthorizationRepository
	lottery   *ucmocks.MockLotteryEntryUseCase
	resale    *ucmocks.MockResaleEntryUseCase
	plans     *ucmocks.MockFollowPlanStarter
	svc       usecase.StripeWebhookService
}

func newWebhookFixture(t *testing.T) *webhookFixture {
	t.Helper()
	f := &webhookFixture{
		processed: ucmocks.NewMockProcessedWebhookEventRepository(t),
		orders:    entitymocks.NewMockOrderRepository(t),
		disputes:  ucmocks.NewMockDisputeStarter(t),
		cards:     entitymocks.NewMockCardAuthorizationRepository(t),
		lottery:   ucmocks.NewMockLotteryEntryUseCase(t),
		resale:    ucmocks.NewMockResaleEntryUseCase(t),
		plans:     ucmocks.NewMockFollowPlanStarter(t),
	}
	f.svc = usecase.NewStripeWebhookService(f.processed, f.orders, f.disputes, f.cards, f.lottery, f.resale, f.plans, newTestLogger(t))
	return f
}

// firstDelivery makes the notice providerEventID unprocessed and expects it
// to be recorded as processed once.
func (f *webhookFixture) firstDelivery(providerEventID string) {
	f.processed.EXPECT().IsProcessed(mock.Anything, providerEventID).Return(false, nil).Once()
	f.processed.EXPECT().MarkProcessed(mock.Anything, providerEventID).Return(nil).Once()
}

// paidOrderOf makes providerPaymentID resolve to the Paid Order orderID.
func (f *webhookFixture) paidOrderOf(providerPaymentID string, orderID entity.OrderID) {
	f.orders.EXPECT().GetByProviderPaymentID(mock.Anything, providerPaymentID).Return(&entity.Order{
		ID: orderID, Status: entity.OrderStatusPaid,
		Payment: entity.Payment{Provider: entity.PaymentProviderStripe, ProviderPaymentID: providerPaymentID},
	}, nil)
}

// disputeEvent returns a verified dispute notice of the payment.
func disputeEvent(id string, typ usecase.StripeEventType, providerPaymentID, status string) usecase.StripeWebhookEvent {
	return usecase.StripeWebhookEvent{
		ProviderEventID:       id,
		Type:                  typ,
		ProviderChargeID:      "ch_1",
		ProviderPaymentID:     providerPaymentID,
		ProviderDisputeID:     "du_1",
		ProviderDisputeStatus: status,
		EvidenceDueTime:       new(time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)),
	}
}

func TestStripeWebhook_DuplicateEvent_AppliedOnce(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newWebhookFixture(t)
	// First delivery: processed and marked once. Second delivery: already
	// processed, so nothing runs again.
	f.firstDelivery("evt_dup_001")
	f.processed.EXPECT().IsProcessed(mock.Anything, "evt_dup_001").Return(true, nil).Once()
	f.paidOrderOf("pi_dup", "order-dup")
	f.disputes.EXPECT().StartRespond(mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()
	event := disputeEvent("evt_dup_001", usecase.StripeEventChargeDisputeCreated, "pi_dup", "needs_response")

	require.NoError(t, f.svc.HandleEvent(ctx, event))
	require.NoError(t, f.svc.HandleEvent(ctx, event))
}

func TestStripeWebhook_DisputeIsAnswered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	due := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

	t.Run("a dispute on a platform order starts its answer", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/webhook/payment-events "Dispute on a platform order"
		f := newWebhookFixture(t)
		f.firstDelivery("evt_1")
		f.paidOrderOf("pi_1", "order-1")
		f.disputes.EXPECT().StartRespond(mock.Anything,
			usecase.RespondDisputeRequest{OrderID: "order-1", ProviderDisputeID: "du_1"}, &due).Return(nil).Once()

		require.NoError(t, f.svc.HandleEvent(ctx, disputeEvent("evt_1", usecase.StripeEventChargeDisputeCreated, "pi_1", "needs_response")))
	})

	t.Run("a dispute on a refunded order is answered too", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/webhook/payment-events "Refund already applied"
		f := newWebhookFixture(t)
		f.firstDelivery("evt_1")
		f.orders.EXPECT().GetByProviderPaymentID(mock.Anything, "pi_1").
			Return(&entity.Order{ID: "order-1", Status: entity.OrderStatusRefunded}, nil).Once()
		f.disputes.EXPECT().StartRespond(mock.Anything,
			usecase.RespondDisputeRequest{OrderID: "order-1", ProviderDisputeID: "du_1"}, &due).Return(nil).Once()

		require.NoError(t, f.svc.HandleEvent(ctx, disputeEvent("evt_1", usecase.StripeEventChargeDisputeCreated, "pi_1", "needs_response")))
	})

	t.Run("money taken back starts the answer of an escalation", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/webhook/payment-events "Inquiry escalated"
		f := newWebhookFixture(t)
		f.firstDelivery("evt_1")
		f.paidOrderOf("pi_1", "order-1")
		f.disputes.EXPECT().StartRespond(mock.Anything,
			usecase.RespondDisputeRequest{OrderID: "order-1", ProviderDisputeID: "du_1", Escalation: true}, &due).Return(nil).Once()

		require.NoError(t, f.svc.HandleEvent(ctx, disputeEvent("evt_1", usecase.StripeEventChargeDisputeFundsWithdrawn, "pi_1", "needs_response")))
	})

	t.Run("a notice delivered again after its handling failed is acknowledged", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/webhook/payment-events "Notice delivered again after its handling failed"
		f := newWebhookFixture(t)
		// The first delivery started the answer and failed to be recorded.
		f.processed.EXPECT().IsProcessed(mock.Anything, "evt_1").Return(false, nil).Twice()
		f.processed.EXPECT().MarkProcessed(mock.Anything, "evt_1").Return(apperr.New(codes.Unavailable, "database down")).Once()
		f.processed.EXPECT().MarkProcessed(mock.Anything, "evt_1").Return(nil).Once()
		f.paidOrderOf("pi_1", "order-1")
		// Starting an answer that already started starts nothing and succeeds.
		f.disputes.EXPECT().StartRespond(mock.Anything, mock.Anything, mock.Anything).Return(nil).Twice()
		event := disputeEvent("evt_1", usecase.StripeEventChargeDisputeCreated, "pi_1", "needs_response")

		require.Error(t, f.svc.HandleEvent(ctx, event))
		require.NoError(t, f.svc.HandleEvent(ctx, event))
	})

	t.Run("a dispute on an unknown payment is acknowledged", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/webhook/payment-events "Dispute on an unknown payment"
		f := newWebhookFixture(t)
		f.firstDelivery("evt_1")
		f.orders.EXPECT().GetByProviderPaymentID(mock.Anything, "pi_none").Return(nil, apperr.ErrNotFound).Once()
		f.plans.EXPECT().StopRenewal(mock.Anything, usecase.StopRenewalRequest{ProviderPaymentID: "pi_none", CauseID: "du_1"}).Return(nil).Once()

		require.NoError(t, f.svc.HandleEvent(ctx, disputeEvent("evt_1", usecase.StripeEventChargeDisputeCreated, "pi_none", "needs_response")))
	})

	// @spec components/adapter/fan/api/webhook/payment-events "Dispute on a plan payment"
	for _, eventType := range []usecase.StripeEventType{usecase.StripeEventChargeDisputeCreated, usecase.StripeEventChargeDisputeFundsWithdrawn} {
		t.Run(string(eventType)+" on a plan payment stops the renewal", func(t *testing.T) {
			t.Parallel()
			// No DisputeUseCase runs: the strict mock fails on any call.
			f := newWebhookFixture(t)
			f.firstDelivery("evt_1")
			f.orders.EXPECT().GetByProviderPaymentID(mock.Anything, "pi_plan").Return(nil, apperr.ErrNotFound).Once()
			f.plans.EXPECT().StopRenewal(mock.Anything, usecase.StopRenewalRequest{ProviderPaymentID: "pi_plan", CauseID: "du_1"}).Return(nil).Once()

			require.NoError(t, f.svc.HandleEvent(ctx, disputeEvent("evt_1", eventType, "pi_plan", "needs_response")))
		})
	}

	// @spec components/adapter/fan/api/webhook/payment-events "StopRenewal fails"
	t.Run("StopRenewal fails", func(t *testing.T) {
		t.Parallel()
		f := newWebhookFixture(t)
		// Not marked processed, so a redelivery handles it again: the strict
		// mock fails on a MarkProcessed call.
		f.processed.EXPECT().IsProcessed(mock.Anything, "evt_1").Return(false, nil).Once()
		f.orders.EXPECT().GetByProviderPaymentID(mock.Anything, "pi_plan").Return(nil, apperr.ErrNotFound).Once()
		f.plans.EXPECT().StopRenewal(mock.Anything, mock.Anything).Return(apperr.New(codes.Unavailable, "provider down")).Once()

		err := f.svc.HandleEvent(ctx, disputeEvent("evt_1", usecase.StripeEventChargeDisputeCreated, "pi_plan", "needs_response"))

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})

	t.Run("a dispute without a payment is acknowledged", func(t *testing.T) {
		t.Parallel()
		f := newWebhookFixture(t)
		f.firstDelivery("evt_1")

		require.NoError(t, f.svc.HandleEvent(ctx, disputeEvent("evt_1", usecase.StripeEventChargeDisputeCreated, "", "needs_response")))
	})

	t.Run("an answer that cannot start fails with Internal", func(t *testing.T) {
		t.Parallel()
		f := newWebhookFixture(t)
		f.processed.EXPECT().IsProcessed(mock.Anything, "evt_1").Return(false, nil).Once()
		f.paidOrderOf("pi_1", "order-1")
		f.disputes.EXPECT().StartRespond(mock.Anything, mock.Anything, mock.Anything).
			Return(apperr.New(codes.Unavailable, "workflows down")).Once()

		err := f.svc.HandleEvent(ctx, disputeEvent("evt_1", usecase.StripeEventChargeDisputeCreated, "pi_1", "needs_response"))

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})
}

func TestStripeWebhook_FraudWarning(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/adapter/fan/api/webhook/payment-events "Fraud warning on a plan payment"
	t.Run("Fraud warning on a plan payment", func(t *testing.T) {
		t.Parallel()
		f := newWebhookFixture(t)
		f.firstDelivery("evt_1")
		f.plans.EXPECT().StopRenewal(mock.Anything, usecase.StopRenewalRequest{ProviderPaymentID: "pi_plan", CauseID: "issfr_1", FraudWarning: true}).Return(nil).Once()

		require.NoError(t, f.svc.HandleEvent(ctx, usecase.StripeWebhookEvent{
			ProviderEventID: "evt_1", Type: usecase.StripeEventRadarEarlyFraudWarningCreated,
			ProviderPaymentID: "pi_plan", ProviderFraudWarningID: "issfr_1",
		}))
	})

	t.Run("a warning without a payment is acknowledged", func(t *testing.T) {
		t.Parallel()
		f := newWebhookFixture(t)
		f.firstDelivery("evt_1")

		require.NoError(t, f.svc.HandleEvent(ctx, usecase.StripeWebhookEvent{
			ProviderEventID: "evt_1", Type: usecase.StripeEventRadarEarlyFraudWarningCreated, ProviderFraudWarningID: "issfr_1",
		}))
	})
}

func TestStripeWebhook_ClosedDisputeIsSettled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, tt := range []struct {
		name    string
		status  string
		outcome usecase.DisputeOutcome
	}{
		// @spec components/adapter/fan/api/webhook/payment-events "Dispute won"
		{"a won dispute", "won", usecase.DisputeOutcomeWon},
		// @spec components/adapter/fan/api/webhook/payment-events "Inquiry closed"
		{"a closed inquiry", "warning_closed", usecase.DisputeOutcomeWon},
		// @spec components/adapter/fan/api/webhook/payment-events "Accepted dispute closed"
		{"a lost dispute, an accepted one included", "lost", usecase.DisputeOutcomeLost},
		{"a dispute a prevention service refunded", "prevented", usecase.DisputeOutcomeLost},
	} {
		t.Run(tt.name+" starts its settlement", func(t *testing.T) {
			t.Parallel()
			f := newWebhookFixture(t)
			f.firstDelivery("evt_1")
			f.paidOrderOf("pi_1", "order-1")
			// An already started settlement of the outcome starts nothing and
			// succeeds.
			f.disputes.EXPECT().StartSettle(mock.Anything,
				usecase.SettleDisputeRequest{OrderID: "order-1", ProviderDisputeID: "du_1", Outcome: tt.outcome}).Return(nil).Once()

			require.NoError(t, f.svc.HandleEvent(ctx, disputeEvent("evt_1", usecase.StripeEventChargeDisputeClosed, "pi_1", tt.status)))
		})
	}

	t.Run("a lost dispute later won starts a settlement of its own", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/webhook/payment-events "Lost dispute later won"
		f := newWebhookFixture(t)
		f.firstDelivery("evt_lost")
		f.firstDelivery("evt_won")
		f.paidOrderOf("pi_1", "order-1")
		f.disputes.EXPECT().StartSettle(mock.Anything,
			usecase.SettleDisputeRequest{OrderID: "order-1", ProviderDisputeID: "du_1", Outcome: usecase.DisputeOutcomeLost}).Return(nil).Once()
		f.disputes.EXPECT().StartSettle(mock.Anything,
			usecase.SettleDisputeRequest{OrderID: "order-1", ProviderDisputeID: "du_1", Outcome: usecase.DisputeOutcomeWon}).Return(nil).Once()

		require.NoError(t, f.svc.HandleEvent(ctx, disputeEvent("evt_lost", usecase.StripeEventChargeDisputeClosed, "pi_1", "lost")))
		require.NoError(t, f.svc.HandleEvent(ctx, disputeEvent("evt_won", usecase.StripeEventChargeDisputeClosed, "pi_1", "won")))
	})

	t.Run("a status the platform does not know fails with Internal", func(t *testing.T) {
		t.Parallel()
		f := newWebhookFixture(t)
		f.processed.EXPECT().IsProcessed(mock.Anything, "evt_1").Return(false, nil).Once()

		err := f.svc.HandleEvent(ctx, disputeEvent("evt_1", usecase.StripeEventChargeDisputeClosed, "pi_1", "something_new"))

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})
}

// ─────────────────────────────────────────────────────────────────────────────
// charge.refunded — informational; no RefundOrder call
// ─────────────────────────────────────────────────────────────────────────────

func TestStripeWebhook_ChargeRefunded_Informational(t *testing.T) {
	t.Parallel()
	// @spec components/adapter/fan/api/webhook/payment-events "Refund confirmation"

	ctx := context.Background()

	f := newWebhookFixture(t)
	f.firstDelivery("evt_charge_refunded_001")

	err := f.svc.HandleEvent(ctx, usecase.StripeWebhookEvent{
		ProviderEventID:  "evt_charge_refunded_001",
		Type:             usecase.StripeEventChargeRefunded,
		ProviderChargeID: "ch_refunded",
	})
	require.NoError(t, err)
}

// ─────────────────────────────────────────────────────────────────────────────
// Unknown event type — accepted with no error (Stripe must not retry)
// ─────────────────────────────────────────────────────────────────────────────

func TestStripeWebhook_UnknownEventType_AcceptedWithNoError(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	f := newWebhookFixture(t)
	f.firstDelivery("evt_unknown_001")

	err := f.svc.HandleEvent(ctx, usecase.StripeWebhookEvent{
		ProviderEventID: "evt_unknown_001",
		Type:            usecase.StripeEventType("customer.created"),
	})
	require.NoError(t, err, "unknown event types must be accepted without error")
}

// ─────────────────────────────────────────────────────────────────────────────
// IsProcessed DB error — propagated (prevents marking processed)
// ─────────────────────────────────────────────────────────────────────────────

func TestStripeWebhook_IsProcessedDBError_Propagated(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	f := newWebhookFixture(t)
	f.processed.EXPECT().IsProcessed(mock.Anything, "evt_db_err").
		Return(false, apperr.New(apperr.ErrInternal.Code, "db failure")).Once()

	err := f.svc.HandleEvent(ctx, usecase.StripeWebhookEvent{
		ProviderEventID:   "evt_db_err",
		Type:              usecase.StripeEventChargeDisputeCreated,
		ProviderPaymentID: "pi_db_err",
	})
	require.Error(t, err, "DB error from IsProcessed must be propagated so Stripe retries")
	f.processed.AssertNotCalled(t, "MarkProcessed", mock.Anything, mock.Anything)
}

// ─────────────────────────────────────────────────────────────────────────────
// Fix #4: MarkProcessed failure propagates → 500 so Stripe retries
// ─────────────────────────────────────────────────────────────────────────────

func TestStripeWebhook_MarkProcessedFailure_Propagated(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	const (
		providerPaymentID = "pi_mark_fail"
		orderID           = entity.OrderID("order-mark-fail")
	)

	f := newWebhookFixture(t)
	f.paidOrderOf(providerPaymentID, orderID)
	f.disputes.EXPECT().StartRespond(mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()
	f.processed.EXPECT().IsProcessed(mock.Anything, "evt_mark_fail").Return(false, nil).Once()
	// Simulate a transient DB failure when recording the processed event.
	f.processed.EXPECT().MarkProcessed(mock.Anything, "evt_mark_fail").
		Return(apperr.New(apperr.ErrInternal.Code, "mark processed failed")).Once()

	err := f.svc.HandleEvent(ctx, usecase.StripeWebhookEvent{
		ProviderEventID:   "evt_mark_fail",
		Type:              usecase.StripeEventChargeDisputeCreated,
		ProviderChargeID:  "ch_mark_fail",
		ProviderPaymentID: providerPaymentID,
		ProviderDisputeID: "du_mark_fail",
	})
	// Fix #4: error must propagate so handler returns 500 → Stripe retries.
	require.Error(t, err, "MarkProcessed failure must propagate so Stripe retries")
}

func TestStripeWebhook_PaymentIntentSucceeded(t *testing.T) {
	t.Parallel()
	event := usecase.StripeWebhookEvent{
		ProviderEventID:   "evt_pi_1",
		Type:              usecase.StripeEventPaymentIntentSucceeded,
		ProviderPaymentID: "pi_1",
	}

	t.Run("completed charge", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/webhook/payment-events "Completed charge"
		// No Order is read or refunded: OrderUseCase.Issue made the Order
		// Paid, and Order.Issue announced it. The order and refund mocks
		// expect no call.
		f := newWebhookFixture(t)
		// The notice is recorded as processed, once.
		f.firstDelivery("evt_pi_1")

		require.NoError(t, f.svc.HandleEvent(context.Background(), event))
	})

	t.Run("redelivered", func(t *testing.T) {
		t.Parallel()
		f := newWebhookFixture(t)
		f.processed.EXPECT().IsProcessed(mock.Anything, "evt_pi_1").Return(true, nil).Once()

		require.NoError(t, f.svc.HandleEvent(context.Background(), event))

		f.processed.AssertNotCalled(t, "MarkProcessed", mock.Anything, mock.Anything)
	})
}

// ─────────────────────────────────────────────────────────────────────────────
// A card authorization became Authorized: made into the entry it pays for
// ─────────────────────────────────────────────────────────────────────────────

func TestStripeWebhook_CardAuthorizationAuthorized(t *testing.T) {
	t.Parallel()

	const (
		piID = "pi_authorized"
		caID = "019a0000-0000-7000-8000-000000000001"
	)
	event := func(eventID string) usecase.StripeWebhookEvent {
		return usecase.StripeWebhookEvent{ProviderEventID: eventID, Type: usecase.StripeEventPaymentIntentAmountCapturableUpdated, ProviderPaymentID: piID}
	}
	card := func(purpose entity.CardAuthorizationPurpose) *entity.CardAuthorization {
		return &entity.CardAuthorization{ID: caID, ProviderID: piID, Status: entity.CardAuthorizationStatusAuthorized,
			Purchase: entity.CardAuthorizationPurchase{Purpose: purpose}}
	}

	t.Run("lottery entry, browser closed", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/webhook/payment-events "Fan closed the browser"
		f := newWebhookFixture(t)
		f.firstDelivery("evt_1")
		f.cards.EXPECT().GetByProviderCardAuthorizationID(mock.Anything, piID).Return(card(entity.CardAuthorizationPurposeLotteryEntry), nil)
		f.lottery.EXPECT().StartConfirm(mock.Anything, caID).Return(nil).Once()

		require.NoError(t, f.svc.HandleEvent(context.Background(), event("evt_1")))
	})

	t.Run("resale entry, browser closed", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/webhook/payment-events "Resale application, browser closed"
		f := newWebhookFixture(t)
		f.firstDelivery("evt_2")
		f.cards.EXPECT().GetByProviderCardAuthorizationID(mock.Anything, piID).Return(card(entity.CardAuthorizationPurposeResaleEntry), nil)
		f.resale.EXPECT().StartConfirm(mock.Anything, caID).Return(nil).Once()

		require.NoError(t, f.svc.HandleEvent(context.Background(), event("evt_2")))
	})

	t.Run("checkout or unknown purpose acknowledged", func(t *testing.T) {
		t.Parallel()
		for _, purpose := range []entity.CardAuthorizationPurpose{entity.CardAuthorizationPurposeCheckout, entity.CardAuthorizationPurposeUnspecified} {
			f := newWebhookFixture(t)
			f.firstDelivery("evt_3")
			f.cards.EXPECT().GetByProviderCardAuthorizationID(mock.Anything, piID).Return(card(purpose), nil)

			require.NoError(t, f.svc.HandleEvent(context.Background(), event("evt_3")), purpose.String())
		}
	})

	t.Run("card authorization the platform did not open", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/webhook/payment-events "Card authorization the platform did not open"
		f := newWebhookFixture(t)
		f.firstDelivery("evt_4")
		f.cards.EXPECT().GetByProviderCardAuthorizationID(mock.Anything, piID).Return(nil, apperr.New(codes.NotFound, "unknown"))

		require.NoError(t, f.svc.HandleEvent(context.Background(), event("evt_4")))
	})

	t.Run("notice without a PaymentIntent id skipped", func(t *testing.T) {
		t.Parallel()
		f := newWebhookFixture(t)
		f.firstDelivery("evt_5")

		require.NoError(t, f.svc.HandleEvent(context.Background(), usecase.StripeWebhookEvent{
			ProviderEventID: "evt_5", Type: usecase.StripeEventPaymentIntentAmountCapturableUpdated,
		}))
	})

	t.Run("decided already", func(t *testing.T) {
		t.Parallel()
		// The card authorization was charged or released before the notice.
		for _, status := range []entity.CardAuthorizationStatus{entity.CardAuthorizationStatusCaptured, entity.CardAuthorizationStatusReleased} {
			f := newWebhookFixture(t)
			f.firstDelivery("evt_6")
			ca := card(entity.CardAuthorizationPurposeLotteryEntry)
			ca.Status = status
			f.cards.EXPECT().GetByProviderCardAuthorizationID(mock.Anything, piID).Return(ca, nil)

			require.NoError(t, f.svc.HandleEvent(context.Background(), event("evt_6")))
		}
	})

	t.Run("decision cannot be started", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/webhook/payment-events "Payment provider unreachable"
		f := newWebhookFixture(t)
		// The notice is not recorded as processed: no MarkProcessed.
		f.processed.EXPECT().IsProcessed(mock.Anything, "evt_7").Return(false, nil).Once()
		f.cards.EXPECT().GetByProviderCardAuthorizationID(mock.Anything, piID).Return(card(entity.CardAuthorizationPurposeLotteryEntry), nil)
		f.lottery.EXPECT().StartConfirm(mock.Anything, caID).Return(apperr.New(codes.Unavailable, "database unreachable")).Once()

		err := f.svc.HandleEvent(context.Background(), event("evt_7"))

		assert.ErrorIs(t, err, apperr.ErrInternal, "the provider delivers the notice again")
	})
}

func TestStripeWebhook_FollowPlanSubscription(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("first month paid", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/webhook/payment-events "First month paid"
		// That the FollowPlan is then at Hall is FollowPlanUseCase.RunSync's
		// ("First payment completed").
		f := newWebhookFixture(t)
		f.firstDelivery("evt_sub_paid")
		f.plans.EXPECT().StartSync(mock.Anything, mock.Anything, "sub_hall").Return(nil).Once()

		err := f.svc.HandleEvent(ctx, usecase.StripeWebhookEvent{
			ProviderEventID: "evt_sub_paid", Type: usecase.StripeEventCustomerSubscriptionUpdated,
			ProviderSubscriptionID: "sub_hall",
		})

		require.NoError(t, err)
	})

	t.Run("each subscription notice syncs", func(t *testing.T) {
		t.Parallel()
		for _, eventType := range []usecase.StripeEventType{
			usecase.StripeEventCustomerSubscriptionCreated, usecase.StripeEventCustomerSubscriptionDeleted,
		} {
			f := newWebhookFixture(t)
			f.firstDelivery("evt_" + string(eventType))
			f.plans.EXPECT().StartSync(mock.Anything, mock.Anything, "sub_hall").Return(nil).Once()

			require.NoError(t, f.svc.HandleEvent(ctx, usecase.StripeWebhookEvent{
				ProviderEventID: "evt_" + string(eventType), Type: eventType, ProviderSubscriptionID: "sub_hall",
			}))
		}
	})

	t.Run("sync cannot be started", func(t *testing.T) {
		t.Parallel()
		f := newWebhookFixture(t)
		f.processed.EXPECT().IsProcessed(mock.Anything, "evt_sub_fail").Return(false, nil).Once()
		f.plans.EXPECT().StartSync(mock.Anything, "evt_sub_fail", "sub_hall").Return(apperr.New(codes.Unavailable, "database down")).Once()

		err := f.svc.HandleEvent(ctx, usecase.StripeWebhookEvent{
			ProviderEventID: "evt_sub_fail", Type: usecase.StripeEventCustomerSubscriptionUpdated,
			ProviderSubscriptionID: "sub_hall",
		})

		// Not marked processed: the strict mock fails on a MarkProcessed call.
		assert.ErrorIs(t, err, apperr.ErrInternal)
	})
}
