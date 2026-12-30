package payment_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/payment"
	"github.com/liverty-music/backend/internal/testutil/unreachable"
)

// apiStub is a minimal Stripe API: it answers each "METHOD /path" with its
// route and records the form of every request.
type apiStub struct {
	mu       sync.Mutex
	routes   map[string]func(form url.Values) (int, any)
	requests []apiRequest
}

type apiRequest struct {
	route          string
	form           url.Values
	idempotencyKey string
}

func newAPIStub() *apiStub {
	return &apiStub{routes: map[string]func(url.Values) (int, any){}}
}

func (s *apiStub) on(route string, status int, body any) {
	s.routes[route] = func(url.Values) (int, any) { return status, body }
}

func (s *apiStub) serve(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		raw, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(raw))
		route := r.Method + " " + r.URL.Path
		s.requests = append(s.requests, apiRequest{route: route, form: form, idempotencyKey: r.Header.Get("Idempotency-Key")})
		w.Header().Set("Content-Type", "application/json")
		handle, ok := s.routes[route]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(stripeErrorBody("invalid_request_error", "resource_missing"))
			return
		}
		status, body := handle(form)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// sent returns the requests of the route.
func (s *apiStub) sent(route string) []apiRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []apiRequest
	for _, r := range s.requests {
		if r.route == route {
			out = append(out, r)
		}
	}
	return out
}

func stripeList(items ...any) map[string]any {
	if items == nil {
		items = []any{}
	}
	return map[string]any{"object": "list", "data": items, "has_more": false}
}

func disputeBody(status, reason string, due int64) map[string]any {
	return map[string]any{
		"id": "du_1", "object": "dispute", "status": status, "reason": reason, "amount": 6000, "created": 1_790_000_000,
		"evidence_details": map[string]any{"due_by": due},
	}
}

func TestStripeDisputes_Retrieve(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, tt := range []struct {
		status, reason string
		inquiry        bool
		state          entity.ProviderDisputeState
		want           entity.DisputeReason
	}{
		{"needs_response", "fraudulent", false, entity.ProviderDisputeStateAwaitingResponse, entity.DisputeReasonFraud},
		{"warning_needs_response", "debit_not_authorized", true, entity.ProviderDisputeStateAwaitingResponse, entity.DisputeReasonFraud},
		{"under_review", "product_not_received", false, entity.ProviderDisputeStateUnderReview, entity.DisputeReasonNotReceived},
		{"warning_closed", "unrecognized", true, entity.ProviderDisputeStateWon, entity.DisputeReasonUnrecognized},
		{"won", "subscription_canceled", false, entity.ProviderDisputeStateWon, entity.DisputeReasonCreditNotProcessed},
		{"lost", "duplicate", false, entity.ProviderDisputeStateLost, entity.DisputeReasonDuplicate},
		{"prevented", "product_unacceptable", false, entity.ProviderDisputeStateLost, entity.DisputeReasonNotAsDescribed},
		{"needs_response", "noncompliant", false, entity.ProviderDisputeStateAwaitingResponse, entity.DisputeReasonCompliance},
		{"needs_response", "general", false, entity.ProviderDisputeStateAwaitingResponse, entity.DisputeReasonOther},
	} {
		t.Run(tt.status+" "+tt.reason, func(t *testing.T) {
			t.Parallel()
			stub := newAPIStub()
			stub.on("GET /v1/disputes/du_1", http.StatusOK, disputeBody(tt.status, tt.reason, 1_791_000_000))
			disputes := payment.NewStripeDisputesForTest("sk_test_stub", stub.serve(t), mustLogger(t))

			got, err := disputes.Retrieve(ctx, "du_1")

			require.NoError(t, err)
			assert.Equal(t, tt.inquiry, got.Inquiry)
			assert.Equal(t, tt.state, got.State)
			assert.Equal(t, tt.want, got.Reason)
			assert.Equal(t, int64(6000), got.Amount)
			assert.Equal(t, int64(1_791_000_000), got.EvidenceDueTime.Unix())
		})
	}

	t.Run("no evidence accepted and no such dispute", func(t *testing.T) {
		t.Parallel()
		stub := newAPIStub()
		stub.on("GET /v1/disputes/du_1", http.StatusOK, disputeBody("needs_response", "general", 0))
		disputes := payment.NewStripeDisputesForTest("sk_test_stub", stub.serve(t), mustLogger(t))

		got, err := disputes.Retrieve(ctx, "du_1")
		require.NoError(t, err)
		assert.Nil(t, got.EvidenceDueTime)
		_, err = disputes.Retrieve(ctx, "du_none")
		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestStripeDisputes_Concede(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, tt := range []struct {
		status string
		closes int
		want   error
	}{
		{"needs_response", 1, nil},
		{"lost", 0, nil},
		{"won", 0, apperr.ErrFailedPrecondition},
		{"warning_needs_response", 0, apperr.ErrFailedPrecondition},
	} {
		t.Run(tt.status, func(t *testing.T) {
			t.Parallel()
			stub := newAPIStub()
			stub.on("GET /v1/disputes/du_1", http.StatusOK, disputeBody(tt.status, "fraudulent", 1_791_000_000))
			stub.on("POST /v1/disputes/du_1/close", http.StatusOK, disputeBody("lost", "fraudulent", 0))
			disputes := payment.NewStripeDisputesForTest("sk_test_stub", stub.serve(t), mustLogger(t))

			err := disputes.Concede(ctx, "du_1")

			if tt.want == nil {
				require.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, tt.want)
			}
			assert.Len(t, stub.sent("POST /v1/disputes/du_1/close"), tt.closes)
		})
	}
}

func TestStripeDisputes_SubmitEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	evidence := &entity.DisputeEvidence{
		Order:     &entity.Order{ID: "order-1", Amount: 10000, TicketCount: 1, PayTime: new(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))},
		EventName: "Liverty Live", EventLocalDate: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), VenueName: "Zepp",
		Account:     &entity.DisputeEvidenceAccount{FullName: new("山田 花子"), Email: "fan@example.com"},
		Tickets:     []entity.DisputeEvidenceTicket{{ID: "ticket-1", AdmitTime: new(time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)), ScannerName: "entrance scanner 1"}},
		RefundTerms: "No returns except cancellation.",
		Refunds:     []entity.DisputeEvidenceRefund{{Resale: true, Amount: 4500, Time: time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)}},
	}

	for _, tt := range []struct {
		name    string
		status  string
		inquiry bool
		submits int
		want    error
	}{
		{"awaiting a response", "needs_response", false, 1, nil},
		{"evidence already taken", "under_review", false, 0, nil},
		{"closed", "lost", false, 0, apperr.ErrFailedPrecondition},
		{"inquiry escalated", "needs_response", true, 0, apperr.ErrFailedPrecondition},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			stub := newAPIStub()
			stub.on("GET /v1/disputes/du_1", http.StatusOK, disputeBody(tt.status, "product_not_received", 1_791_000_000))
			stub.on("POST /v1/disputes/du_1", http.StatusOK, disputeBody("under_review", "product_not_received", 0))
			disputes := payment.NewStripeDisputesForTest("sk_test_stub", stub.serve(t), mustLogger(t))

			err := disputes.SubmitEvidence(ctx, "du_1", tt.inquiry, evidence)

			if tt.want == nil {
				require.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, tt.want)
			}
			sent := stub.sent("POST /v1/disputes/du_1")
			require.Len(t, sent, tt.submits)
			if tt.submits == 0 {
				return
			}
			form := sent[0].form
			assert.Equal(t, "true", form.Get("submit"))
			assert.Empty(t, form.Get("evidence[refund_policy]"), "no file is sent")
			assert.Equal(t, "fan@example.com", form.Get("evidence[customer_email_address]"))
			// @spec components/entity/dispute/submit-evidence "User with both names"
			assert.Equal(t, "山田 花子", form.Get("evidence[customer_name]"))
			assert.Equal(t, "2026-11-20", form.Get("evidence[service_date]"))
			assert.Contains(t, form.Get("evidence[product_description]"), "Zepp")
			assert.Contains(t, form.Get("evidence[access_activity_log]"), "ticket-1 was admitted")
			assert.Contains(t, form.Get("evidence[refund_policy_disclosure]"), "No returns")
			assert.Contains(t, form.Get("evidence[refund_refusal_explanation]"), "JPY 4500")
			var characters int
			for key, values := range form {
				if strings.HasPrefix(key, "evidence[") {
					characters += len([]rune(values[0]))
				}
			}
			assert.Less(t, characters, 150000)
		})
	}

	t.Run("a user without a full name is named by email address only", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute/submit-evidence "User without a full name"
		stub := newAPIStub()
		stub.on("GET /v1/disputes/du_1", http.StatusOK, disputeBody("needs_response", "product_not_received", 1_791_000_000))
		stub.on("POST /v1/disputes/du_1", http.StatusOK, disputeBody("under_review", "product_not_received", 0))
		disputes := payment.NewStripeDisputesForTest("sk_test_stub", stub.serve(t), mustLogger(t))
		nameless := *evidence
		nameless.Account = &entity.DisputeEvidenceAccount{Email: "fan@example.com"}

		require.NoError(t, disputes.SubmitEvidence(ctx, "du_1", false, &nameless))

		sent := stub.sent("POST /v1/disputes/du_1")
		require.Len(t, sent, 1)
		assert.Equal(t, "fan@example.com", sent[0].form.Get("evidence[customer_email_address]"))
		assert.False(t, sent[0].form.Has("evidence[customer_name]"))
	})

	t.Run("a refused submission is a failed precondition", func(t *testing.T) {
		t.Parallel()
		stub := newAPIStub()
		stub.on("GET /v1/disputes/du_1", http.StatusOK, disputeBody("needs_response", "general", 1_791_000_000))
		stub.on("POST /v1/disputes/du_1", http.StatusBadRequest, stripeErrorBody("invalid_request_error", ""))
		disputes := payment.NewStripeDisputesForTest("sk_test_stub", stub.serve(t), mustLogger(t))

		assert.ErrorIs(t, disputes.SubmitEvidence(ctx, "du_1", false, evidence), apperr.ErrFailedPrecondition)
	})
}

// paymentIntentAPI answers the PaymentIntent pi_1 with its captured charge
// ch_1 and the card details, and the charge's refunds.
func paymentIntentAPI(card map[string]any, refunds ...any) *apiStub {
	stub := newAPIStub()
	stub.on("GET /v1/payment_intents/pi_1", http.StatusOK, map[string]any{
		"id": "pi_1", "object": "payment_intent", "status": "succeeded",
		"latest_charge": map[string]any{"id": "ch_1", "object": "charge", "payment_method_details": map[string]any{"type": "card", "card": card}},
	})
	stub.on("GET /v1/refunds", http.StatusOK, stripeList(refunds...))
	return stub
}

func TestStripeOrderPayments_IsPaymentAuthenticated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, tt := range []struct {
		name string
		card map[string]any
		want bool
	}{
		// @spec components/entity/order/is-cardholder-authenticated "Authenticated payment"
		{"authenticated", map[string]any{"three_d_secure": map[string]any{"result": "authenticated"}}, true},
		// @spec components/entity/order/is-cardholder-authenticated "Wallet payment"
		{"apple pay", map[string]any{"wallet": map[string]any{"type": "apple_pay"}}, true},
		// A Google Pay payment counts only once the charge field telling a
		// device-tokenized card apart is confirmed (design Decision 6).
		{"google pay", map[string]any{"wallet": map[string]any{"type": "google_pay"}}, false},
		// @spec components/entity/order/is-cardholder-authenticated "Attempt only acknowledged"
		{"attempt acknowledged", map[string]any{"three_d_secure": map[string]any{"result": "attempt_acknowledged"}}, false},
		// @spec components/entity/order/is-cardholder-authenticated "No authentication"
		{"no authentication", map[string]any{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			orders := payment.NewStripeOrderPaymentsForTest("sk_test_stub", paymentIntentAPI(tt.card).serve(t), mustLogger(t))

			got, err := orders.IsPaymentAuthenticated(ctx, "pi_1")

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("a payment never captured", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/is-cardholder-authenticated "Order never paid"
		stub := newAPIStub()
		stub.on("GET /v1/payment_intents/pi_1", http.StatusOK, map[string]any{"id": "pi_1", "object": "payment_intent", "status": "requires_capture"})
		orders := payment.NewStripeOrderPaymentsForTest("sk_test_stub", stub.serve(t), mustLogger(t))

		_, err := orders.IsPaymentAuthenticated(ctx, "pi_1")

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
}

func TestStripeOrderPayments_FindRefund(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	refund := func(id string, amount int64, metadata map[string]any) map[string]any {
		return map[string]any{"id": id, "object": "refund", "amount": amount, "status": "succeeded", "created": 1_790_000_000, "metadata": metadata}
	}
	own := refund("re_own", 10000, map[string]any{"purpose": "order_refund"})
	inquiry := func(id, dispute string) map[string]any {
		return refund(id, 5000, map[string]any{"purpose": "dispute_refund", "dispute_id": dispute})
	}
	resale := refund("re_resale", 4500, map[string]any{"purpose": "resale_listing_refund", "resale_listing_id": "listing-1"})
	find := func(t *testing.T, purpose entity.RefundPurpose, refunds ...any) *entity.ProviderRefund {
		t.Helper()
		orders := payment.NewStripeOrderPaymentsForTest("sk_test_stub", paymentIntentAPI(nil, refunds...).serve(t), mustLogger(t))
		got, err := orders.FindRefund(ctx, "pi_1", purpose)
		require.NoError(t, err)
		return got
	}

	t.Run("a cancellation refund made", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/get-provider-refund "Cancellation refund made, not recorded"
		got := find(t, entity.RefundPurpose{}, own)
		require.NotNil(t, got)
		assert.Equal(t, "re_own", got.ProviderRefundID)
		assert.Equal(t, int64(10000), got.Amount)
	})

	t.Run("only an inquiry refund", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/get-provider-refund "Only an inquiry refund"
		assert.Nil(t, find(t, entity.RefundPurpose{}, inquiry("re_1", "dispute-1")))
		assert.Equal(t, "re_1", find(t, entity.RefundPurpose{DisputeID: "dispute-1"}, inquiry("re_1", "dispute-1")).ProviderRefundID)
	})

	t.Run("two accepted inquiries", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/get-provider-refund "Two accepted inquiries"
		refunds := []any{inquiry("re_1", "dispute-1"), inquiry("re_2", "dispute-2")}
		assert.Equal(t, "re_1", find(t, entity.RefundPurpose{DisputeID: "dispute-1"}, refunds...).ProviderRefundID)
		assert.Equal(t, "re_2", find(t, entity.RefundPurpose{DisputeID: "dispute-2"}, refunds...).ProviderRefundID)
	})

	t.Run("only a resale refund", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/get-provider-refund "Only a resale refund"
		assert.Nil(t, find(t, entity.RefundPurpose{}, resale))
	})

	t.Run("a refund made outside the platform", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/get-provider-refund "Refund made outside the platform"
		dashboard := refund("re_dashboard", 5000, map[string]any{})
		got := find(t, entity.RefundPurpose{OutsidePlatform: true}, own, inquiry("re_1", "dispute-1"), resale, dashboard)
		require.NotNil(t, got)
		assert.Equal(t, "re_dashboard", got.ProviderRefundID)
		assert.Equal(t, int64(5000), got.Amount)
		assert.Nil(t, find(t, entity.RefundPurpose{}, dashboard))
		assert.Nil(t, find(t, entity.RefundPurpose{OutsidePlatform: true}, own, resale))
		both := find(t, entity.RefundPurpose{OutsidePlatform: true}, refund("re_second", 4000, nil), refund("re_first", 6000, nil))
		require.NotNil(t, both)
		assert.Equal(t, int64(10000), both.Amount, "refunds made in parts count together")
		assert.Equal(t, "re_second", both.ProviderRefundID)
	})

	// @spec components/entity/order/get-provider-refund "Provider unreachable for the refund lookup"
	t.Run("the payment provider cannot be reached", func(t *testing.T) {
		t.Parallel()
		orders := payment.NewStripeOrderPaymentsForTest("sk_test_stub", unreachable.URL(t), mustLogger(t))
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		_, err := orders.FindRefund(ctx, "pi_1", entity.RefundPurpose{})

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("a failed refund does not count", func(t *testing.T) {
		t.Parallel()
		failed := refund("re_failed", 10000, map[string]any{"purpose": "order_refund"})
		failed["status"] = "failed"
		assert.Nil(t, find(t, entity.RefundPurpose{}, failed))
	})
}

func TestStripeOrderPayments_CreateRefund_Purpose(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("an inquiry refund and the cancellation refund are two refunds", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/create-refund "Inquiry refund, then the cancellation refund"
		stub := newAPIStub()
		stub.on("GET /v1/refunds", http.StatusOK, stripeList())
		stub.on("POST /v1/refunds", http.StatusOK, map[string]any{"id": "re_1", "object": "refund"})
		orders := payment.NewStripeOrderPaymentsForTest("sk_test_stub", stub.serve(t), mustLogger(t))

		_, err := orders.CreateRefund(ctx, entity.RefundParams{OrderID: "order-1", DisputeID: "dispute-1", ProviderChargeID: "ch_1", Amount: 5000})
		require.NoError(t, err)
		_, err = orders.CreateRefund(ctx, entity.RefundParams{OrderID: "order-1", ProviderChargeID: "ch_1", Amount: 5000})
		require.NoError(t, err)

		sent := stub.sent("POST /v1/refunds")
		require.Len(t, sent, 2)
		assert.Equal(t, "dispute-refund:dispute-1", sent[0].idempotencyKey)
		assert.Equal(t, "dispute_refund", sent[0].form.Get("metadata[purpose]"))
		assert.Equal(t, "dispute-1", sent[0].form.Get("metadata[dispute_id]"))
		assert.Equal(t, "order-refund:order-1", sent[1].idempotencyKey)
		assert.Equal(t, "order_refund", sent[1].form.Get("metadata[purpose]"))
	})

	t.Run("a refund of a disputed charge is refused", func(t *testing.T) {
		t.Parallel()
		stub := newAPIStub()
		stub.on("GET /v1/refunds", http.StatusOK, stripeList())
		stub.on("POST /v1/refunds", http.StatusBadRequest, stripeErrorBody("invalid_request_error", "charge_disputed"))
		orders := payment.NewStripeOrderPaymentsForTest("sk_test_stub", stub.serve(t), mustLogger(t))

		_, err := orders.CreateRefund(ctx, entity.RefundParams{OrderID: "order-1", ProviderChargeID: "ch_1", Amount: 5000})

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
}

// reversalStub holds one transfer tr_1 of amount yen with its reversals, as
// Stripe does: it refuses to reverse more than is left.
func reversalStub(amount int64) *apiStub {
	stub := newAPIStub()
	var reversals []any
	var reversed int64
	stub.routes["GET /v1/transfers/tr_1/reversals"] = func(url.Values) (int, any) {
		return http.StatusOK, stripeList(reversals...)
	}
	stub.routes["POST /v1/transfers/tr_1/reversals"] = func(form url.Values) (int, any) {
		var n int64
		_ = json.Unmarshal([]byte(form.Get("amount")), &n)
		if n > amount-reversed {
			return http.StatusBadRequest, stripeErrorBody("invalid_request_error", "")
		}
		reversed += n
		r := map[string]any{
			"id": "trr_" + string(rune('a'+len(reversals))), "object": "transfer_reversal", "amount": n,
			"metadata": map[string]any{"claw_back": form.Get("metadata[claw_back]")},
		}
		reversals = append(reversals, r)
		return http.StatusOK, r
	}
	return stub
}

func TestStripeSettlementPayouts_ReversePayout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const create = "POST /v1/transfers/tr_1/reversals"
	params := func(amount int64, dispute entity.DisputeID) entity.ReversePayoutParams {
		return entity.ReversePayoutParams{SettlementID: "settle-1", ProviderPayoutID: "tr_1", Amount: amount, DisputeID: dispute}
	}
	payouts := func(t *testing.T, stub *apiStub) *payment.StripeSettlementPayouts {
		t.Helper()
		return payment.NewStripeSettlementPayoutsForTest("sk_test_stub", stub.serve(t), mustLogger(t))
	}

	t.Run("reversed once, also long after the payout was fully reversed", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/settlement/reverse-payout "Payout reversed"
		// @spec components/entity/settlement/reverse-payout "Repeated reversal"
		// @spec components/entity/settlement/reverse-payout "Repeated days later"
		stub := reversalStub(14400)
		p := payouts(t, stub)

		first, err := p.ReversePayout(ctx, params(14400, ""))
		require.NoError(t, err)
		// The stub keeps no idempotency key, as Stripe after 24 hours.
		again, err := p.ReversePayout(ctx, params(14400, ""))

		require.NoError(t, err)
		assert.Equal(t, first, again)
		sent := stub.sent(create)
		require.Len(t, sent, 1)
		assert.Equal(t, "settlement-reversal:settle-1:tr_1", sent[0].form.Get("metadata[claw_back]"))
		assert.Equal(t, "settlement-reversal:settle-1:tr_1", sent[0].idempotencyKey)
	})

	t.Run("two partial disputes are two reversals", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/settlement/reverse-payout "Two partial disputes"
		stub := reversalStub(9500)
		p := payouts(t, stub)

		first, err := p.ReversePayout(ctx, params(4750, "dispute-1"))
		require.NoError(t, err)
		second, err := p.ReversePayout(ctx, params(2375, "dispute-2"))
		require.NoError(t, err)

		assert.NotEqual(t, first, second)
		assert.Equal(t, "dispute-reversal:dispute-2:tr_1", stub.sent(create)[1].form.Get("metadata[claw_back]"))
		_, err = p.ReversePayout(ctx, params(2376, "dispute-3"))
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition, "2375 yen is left")
	})

	t.Run("a non-positive amount", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/settlement/reverse-payout "Non-positive amount"
		stub := reversalStub(9500)
		_, err := payouts(t, stub).ReversePayout(ctx, params(0, ""))
		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assert.Empty(t, stub.sent(create))
	})
}

func TestStripeSettlementPayouts_CreatePayout_Repeated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	params := entity.PayoutParams{
		SettlementID: "settlement-1", PayeeProviderAccountID: "acct_1", ProviderChargeID: "ch_1", Amount: 9000, Currency: "JPY",
	}
	transfer := func(id, charge string) map[string]any {
		return map[string]any{"id": id, "object": "transfer", "amount": 9000, "destination": "acct_1", "source_transaction": charge}
	}
	const create = "POST /v1/transfers"
	payouts := func(t *testing.T, stub *apiStub) *payment.StripeSettlementPayouts {
		return payment.NewStripeSettlementPayoutsForTest("sk_test_stub", stub.serve(t), mustLogger(t))
	}

	t.Run("the charge was already paid to the payee", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/settlement/create-payout "Repeated payout"
		stub := newAPIStub()
		stub.on("GET /v1/transfers", http.StatusOK, stripeList(transfer("tr_other", "ch_2"), transfer("tr_1", "ch_1")))

		id, err := payouts(t, stub).CreatePayout(ctx, params)

		require.NoError(t, err)
		assert.Equal(t, "tr_1", id)
		assert.Empty(t, stub.sent(create))
	})

	t.Run("the payee was paid only for other charges", func(t *testing.T) {
		t.Parallel()
		stub := newAPIStub()
		stub.on("GET /v1/transfers", http.StatusOK, stripeList(transfer("tr_other", "ch_2")))
		stub.on(create, http.StatusOK, transfer("tr_1", "ch_1"))

		id, err := payouts(t, stub).CreatePayout(ctx, params)

		require.NoError(t, err)
		assert.Equal(t, "tr_1", id)
		assert.Len(t, stub.sent(create), 1)
	})
}

// @spec components/infrastructure/backend/process/durable-workflows "Payment provider limits the rate"
func TestStripeReadErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for status, want := range map[int]error{
		http.StatusTooManyRequests:     apperr.ErrUnavailable,
		http.StatusServiceUnavailable:  apperr.ErrUnavailable,
		http.StatusInternalServerError: apperr.ErrUnavailable,
		http.StatusBadGateway:          apperr.ErrUnavailable,
		http.StatusGatewayTimeout:      apperr.ErrDeadlineExceeded,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			stub := newAPIStub()
			body := stripeErrorBody("api_error", "")
			stub.on("GET /v1/transfers", status, body)
			stub.on("GET /v1/refunds", status, body)
			stub.on("GET /v1/transfers/tr_1/reversals", status, body)
			stub.on("GET /v1/disputes/dp_1", status, body)
			stub.on("GET /v1/accounts/acct_1", status, body)
			url := stub.serve(t)
			payouts := payment.NewStripeSettlementPayoutsForTest("sk_test_stub", url, mustLogger(t))
			orders := payment.NewStripeOrderPaymentsForTest("sk_test_stub", url, mustLogger(t))
			disputes := payment.NewStripeDisputesForTest("sk_test_stub", url, mustLogger(t))
			accounts := payment.NewStripePayoutAccountsForTest("sk_test_stub", url, mustLogger(t))

			_, err := payouts.CreatePayout(ctx, entity.PayoutParams{SettlementID: "s", PayeeProviderAccountID: "acct_1", ProviderChargeID: "ch_1", Amount: 1, Currency: "JPY"})
			assert.ErrorIs(t, err, want, "list the transfers")
			_, err = payouts.ReversePayout(ctx, entity.ReversePayoutParams{SettlementID: "s", ProviderPayoutID: "tr_1", Amount: 1})
			assert.ErrorIs(t, err, want, "list the reversals")
			_, err = orders.CreateRefund(ctx, entity.RefundParams{OrderID: "o", ProviderChargeID: "ch_1", Amount: 1})
			assert.ErrorIs(t, err, want, "list the refunds")
			_, err = disputes.Retrieve(ctx, "dp_1")
			assert.ErrorIs(t, err, want, "retrieve the dispute")
			_, err = accounts.GetStatus(ctx, "acct_1")
			assert.ErrorIs(t, err, want, "read the account")
		})
	}
}

// @spec components/infrastructure/backend/process/durable-workflows "Money write with an unknown outcome"
func TestStripeMoneyErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for status, want := range map[int]error{
		http.StatusTooManyRequests:    apperr.ErrUnavailable,
		http.StatusServiceUnavailable: apperr.ErrUnavailable,
		// The first request with the same idempotency key is still in flight.
		http.StatusConflict:            apperr.ErrUnavailable,
		http.StatusInternalServerError: apperr.ErrInternal,
		http.StatusBadGateway:          apperr.ErrInternal,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			stub := newAPIStub()
			body := stripeErrorBody("api_error", "")
			empty := map[string]any{"object": "list", "data": []any{}, "has_more": false}
			stub.on("GET /v1/transfers", http.StatusOK, empty)
			stub.on("GET /v1/refunds", http.StatusOK, empty)
			stub.on("POST /v1/transfers", status, body)
			stub.on("GET /v1/transfers/tr_1/reversals", http.StatusOK, empty)
			stub.on("POST /v1/transfers/tr_1/reversals", status, body)
			stub.on("POST /v1/refunds", status, body)
			url := stub.serve(t)
			payouts := payment.NewStripeSettlementPayoutsForTest("sk_test_stub", url, mustLogger(t))
			orders := payment.NewStripeOrderPaymentsForTest("sk_test_stub", url, mustLogger(t))

			_, err := payouts.CreatePayout(ctx, entity.PayoutParams{SettlementID: "s", PayeeProviderAccountID: "acct_1", ProviderChargeID: "ch_1", Amount: 1, Currency: "JPY"})
			assert.ErrorIs(t, err, want, "create payout")
			_, err = payouts.ReversePayout(ctx, entity.ReversePayoutParams{SettlementID: "s", ProviderPayoutID: "tr_1", Amount: 1})
			assert.ErrorIs(t, err, want, "reverse payout")
			_, err = orders.CreateRefund(ctx, entity.RefundParams{OrderID: "o", ProviderChargeID: "ch_1", Amount: 1})
			assert.ErrorIs(t, err, want, "create refund")
		})
	}
}

func TestStripeCardAuthorization_AsksThreeDSecure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, purpose := range []entity.CardAuthorizationPurchase{
		{Purpose: entity.CardAuthorizationPurposeCheckout, CheckoutID: "checkout-1"},
		{Purpose: entity.CardAuthorizationPurposeLotteryEntry},
		{Purpose: entity.CardAuthorizationPurposeResaleEntry},
	} {
		t.Run(purpose.Purpose.String(), func(t *testing.T) {
			t.Parallel()
			// @spec components/entity/card-authorization/create "Authentication asked for every card"
			stub := newAPIStub()
			stub.on("POST /v1/payment_intents", http.StatusOK, map[string]any{"id": "pi_1", "object": "payment_intent", "status": "requires_payment_method", "currency": "jpy"})
			cards := payment.NewStripeCardAuthorizationProviderForTest("sk_test_stub", stub.serve(t), payment.CheckoutCardAuthorizationPolicy, mustLogger(t))

			_, err := cards.Create(ctx, purpose, 6000)

			require.NoError(t, err)
			sent := stub.sent("POST /v1/payment_intents")
			require.Len(t, sent, 1)
			assert.Equal(t, "any", sent[0].form.Get("payment_method_options[card][request_three_d_secure]"))
		})
	}
}
