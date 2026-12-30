package payment_test

import (
	"context"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/payment"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	stripe "github.com/stripe/stripe-go/v87"
)

// TestStripeDisputes_Integration exercises the real Stripe test API for the
// dispute port: Stripe opens a dispute on a charge made with one of its dispute
// test cards, which is then read, answered with evidence, or conceded.
//
// Opt-in like the other integration tests; see stripeTestKey.
func TestStripeDisputes_Integration(t *testing.T) {
	key := stripeTestKey(t)
	ctx := context.Background()
	logger := mustLogger(t)
	authorizations := payment.NewStripeCardAuthorizationProvider(key, payment.CheckoutCardAuthorizationPolicy, logger)
	disputes := payment.NewStripeDisputes(key, logger)

	// disputed charges a fresh checkout with a dispute test card and returns
	// the dispute Stripe opens on it a few seconds later.
	disputed := func(t *testing.T, paymentMethod string) string {
		t.Helper()
		opened, err := authorizations.Create(ctx, entity.CardAuthorizationPurchase{
			Purpose:       entity.CardAuthorizationPurposeCheckout,
			CheckoutID:    entity.CheckoutID(entity.NewID()),
			UserID:        entity.UserID(entity.NewID()),
			TicketStockID: entity.TicketStockID(entity.NewID()),
			EventID:       entity.NewID(),
			TicketCount:   1,
		}, 5000)
		require.NoError(t, err)
		confirmWith(t, key, opened.ProviderID, paymentMethod)
		require.NoError(t, authorizations.Capture(ctx, opened.ProviderID))

		var id string
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			list := stripe.NewClient(key).V1Disputes.List(ctx, &stripe.DisputeListParams{
				PaymentIntent: stripe.String(opened.ProviderID),
			})
			for d, err := range list.All(ctx) {
				if !assert.NoError(c, err) {
					return
				}
				id = d.ID
			}
			assert.NotEmpty(c, id)
		}, time.Minute, 2*time.Second, "Stripe opens the dispute")
		return id
	}

	evidence := &entity.DisputeEvidence{
		Order:          &entity.Order{ID: entity.OrderID(entity.NewID()), Amount: 5000, TicketCount: 1, PayTime: new(time.Now())},
		EventName:      "Integration test concert",
		EventLocalDate: time.Now().AddDate(0, 1, 0),
		VenueName:      "Integration test hall",
		Account:        &entity.DisputeEvidenceAccount{FullName: new("Test Fan"), Email: "fan@example.com"},
		Tickets:        []entity.DisputeEvidenceTicket{{ID: entity.TicketID(entity.NewID()), IssueTime: time.Now()}},
		RefundTerms:    "No refund unless the event is cancelled.",
	}

	t.Run("a chargeback is read and answered with evidence", func(t *testing.T) {
		id := disputed(t, "pm_card_createDisputeProductNotReceived")

		got, err := disputes.Retrieve(ctx, id)
		require.NoError(t, err)
		assert.False(t, got.Inquiry)
		assert.Equal(t, entity.DisputeReasonNotReceived, got.Reason)
		assert.Equal(t, int64(5000), got.Amount)
		assert.Equal(t, entity.ProviderDisputeStateAwaitingResponse, got.State)
		assert.NotNil(t, got.EvidenceDueTime)

		require.NoError(t, disputes.SubmitEvidence(ctx, id, false, evidence))
		after, err := disputes.Retrieve(ctx, id)
		require.NoError(t, err)
		assert.NotEqual(t, entity.ProviderDisputeStateAwaitingResponse, after.State)
		if after.State == entity.ProviderDisputeStateUnderReview {
			require.NoError(t, disputes.SubmitEvidence(ctx, id, false, evidence), "evidence already taken")
		}
	})

	t.Run("a chargeback is conceded once", func(t *testing.T) {
		id := disputed(t, "pm_card_createDispute")

		require.NoError(t, disputes.Concede(ctx, id))
		require.NoError(t, disputes.Concede(ctx, id), "a conceded dispute stays conceded")
		got, err := disputes.Retrieve(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, entity.ProviderDisputeStateLost, got.State)
		assert.ErrorIs(t, disputes.SubmitEvidence(ctx, id, false, evidence), apperr.ErrFailedPrecondition)
	})

	t.Run("an inquiry is answered and cannot be conceded", func(t *testing.T) {
		id := disputed(t, "pm_card_createDisputeInquiry")

		got, err := disputes.Retrieve(ctx, id)
		require.NoError(t, err)
		assert.True(t, got.Inquiry)
		assert.ErrorIs(t, disputes.Concede(ctx, id), apperr.ErrFailedPrecondition)
		require.NoError(t, disputes.SubmitEvidence(ctx, id, true, evidence))
	})

	t.Run("an unknown dispute", func(t *testing.T) {
		_, err := disputes.Retrieve(ctx, "du_does_not_exist")
		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}
