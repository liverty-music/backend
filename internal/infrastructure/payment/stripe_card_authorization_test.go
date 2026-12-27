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

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/payment"
	"github.com/liverty-music/backend/internal/testutil/unreachable"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubResponse is one canned Stripe answer.
type stubResponse struct {
	status int
	body   map[string]any
}

// stripeStub is a minimal Stripe PaymentIntents API. Each operation answers
// with its canned response; an operation without one answers 404. It records
// the idempotency keys and the create forms (the last one in createForm).
//
// With serverErrorFirst, the first capture or cancel answers 500 and, as
// Stripe does, every later request with that request's idempotency key gets
// the same 500 again.
type stripeStub struct {
	mu                                sync.Mutex
	create, retrieve, capture, cancel *stubResponse
	keys                              []string
	createForm                        url.Values
	createForms                       []url.Values
	captures, cancels                 int
	serverErrorFirst                  bool
	failedKey                         string
}

// serverError is Stripe's 500, which its client is told not to retry.
var serverError = &stubResponse{status: http.StatusInternalServerError, body: stripeErrorBody("api_error", "")}

// replayedFailure answers 500 for the first capture or cancel of a
// serverErrorFirst stub and for every later request with its key.
func (s *stripeStub) replayedFailure(key string) bool {
	if !s.serverErrorFirst {
		return false
	}
	if s.failedKey == "" {
		s.failedKey = key
		return true
	}
	return key == s.failedKey
}

func (s *stripeStub) handler(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := r.Header.Get("Idempotency-Key")
	if key != "" {
		s.keys = append(s.keys, key)
	}
	var resp *stubResponse
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/capture"):
		resp = s.capture
		if s.replayedFailure(key) {
			resp = serverError
		} else {
			s.captures++
		}
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cancel"):
		resp = s.cancel
		if s.replayedFailure(key) {
			resp = serverError
		} else {
			s.cancels++
		}
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/payment_intents"):
		raw, _ := io.ReadAll(r.Body)
		s.createForm, _ = url.ParseQuery(string(raw))
		s.createForms = append(s.createForms, s.createForm)
		resp = s.create
	case r.Method == http.MethodGet:
		resp = s.retrieve
	}
	if resp == nil {
		resp = &stubResponse{status: http.StatusNotFound, body: stripeErrorBody("invalid_request_error", "resource_missing")}
	}
	w.Header().Set("Content-Type", "application/json")
	if resp == serverError {
		w.Header().Set("Stripe-Should-Retry", "false")
	}
	w.WriteHeader(resp.status)
	_ = json.NewEncoder(w).Encode(resp.body)
}

// paymentIntentBody is a PaymentIntent in the given status, amount, currency
// and card brand.
func paymentIntentBody(status string, amount int64, currency, brand string) map[string]any {
	return map[string]any{
		"id": "pi_stub", "object": "payment_intent", "status": status,
		"amount": amount, "amount_received": amount, "currency": currency,
		"client_secret": "pi_stub_secret_stub",
		"latest_charge": map[string]any{
			"id": "ch_stub", "object": "charge",
			"payment_method_details": map[string]any{"type": "card", "card": map[string]any{"brand": brand, "last4": "4242"}},
		},
	}
}

func stripeErrorBody(errType, code string) map[string]any {
	return map[string]any{"error": map[string]any{"type": errType, "code": code, "message": "stub"}}
}

func ok(body map[string]any) *stubResponse {
	return &stubResponse{status: http.StatusOK, body: body}
}

// unexpectedState is Stripe refusing a capture or cancel for the
// PaymentIntent's current state.
var unexpectedState = &stubResponse{
	status: http.StatusBadRequest,
	body:   stripeErrorBody("invalid_request_error", "payment_intent_unexpected_state"),
}

func newStubRepo(t *testing.T, stub *stripeStub, policy payment.CardAuthorizationPolicy) *payment.StripeCardAuthorizationProvider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(stub.handler))
	t.Cleanup(srv.Close)
	return payment.NewStripeCardAuthorizationProviderForTest("sk_test_stub", srv.URL, policy, mustLogger(t))
}

// unreachable returns a repository whose Stripe API refuses connections, and
// a context that bounds the client's network retries.
func unreachableCardAuthorizations(t *testing.T) (*payment.StripeCardAuthorizationProvider, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	t.Cleanup(cancel)
	return payment.NewStripeCardAuthorizationProviderForTest("sk_test_stub", unreachable.URL(t),
		payment.CheckoutCardAuthorizationPolicy, mustLogger(t)), ctx
}

func TestStripeCardAuthorizationProvider_Create(t *testing.T) {
	t.Parallel()
	checkout := entity.CardAuthorizationPurchase{
		Purpose: entity.CardAuthorizationPurposeCheckout, CheckoutID: "checkout-1",
		UserID: "user-1", TicketStockID: "stock-1", EventID: "event-1", TicketCount: 2,
	}

	t.Run("card authorization opened for a checkout", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/create "Card authorization opened"
		stub := &stripeStub{create: ok(paymentIntentBody("requires_payment_method", 6000, "jpy", ""))}
		repo := newStubRepo(t, stub, payment.CheckoutCardAuthorizationPolicy)

		got, err := repo.Create(context.Background(), checkout, 6000)

		require.NoError(t, err)
		assert.Equal(t, "pi_stub", got.ProviderID)
		assert.Equal(t, "pi_stub_secret_stub", got.Secret)
		assert.Equal(t, int64(6000), got.Amount)
		assert.Equal(t, entity.CardAuthorizationStatusPending, got.Status)
		assert.Equal(t, "6000", stub.createForm.Get("amount"))
		assert.Equal(t, "jpy", stub.createForm.Get("currency"))
		assert.Equal(t, "manual", stub.createForm.Get("capture_method"), "nothing is charged until capture")
		assert.Equal(t, "checkout", stub.createForm.Get("metadata[purpose]"))
		assert.Equal(t, "checkout-1", stub.createForm.Get("metadata[checkout_id]"))
		assert.Equal(t, "user-1", stub.createForm.Get("metadata[user_id]"))
		assert.Equal(t, "stock-1", stub.createForm.Get("metadata[ticket_stock_id]"))
		assert.Empty(t, stub.createForm.Get("metadata[ticket_sale_id]"))
		assert.Equal(t, "2", stub.createForm.Get("metadata[ticket_count]"))
		assert.Equal(t, "event-1", stub.createForm.Get("metadata[event_id]"))
		assert.Zero(t, stub.captures)
	})

	t.Run("retried after a lost response", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/create "Retried after a lost response"
		// The idempotency key is the Checkout's id, so Stripe replays the first
		// PaymentIntent for a retried Create.
		stub := &stripeStub{create: ok(paymentIntentBody("requires_payment_method", 6000, "jpy", ""))}
		repo := newStubRepo(t, stub, payment.CheckoutCardAuthorizationPolicy)

		_, err := repo.Create(context.Background(), checkout, 6000)
		require.NoError(t, err)
		_, err = repo.Create(context.Background(), checkout, 6000)
		require.NoError(t, err)

		assert.Equal(t, []string{"ticket-sale-authorize:checkout-1", "ticket-sale-authorize:checkout-1"}, stub.keys)
	})

	t.Run("lottery entry authorized again", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/create "Lottery entry authorized again"
		// A lottery entry's Create sets no idempotency key of its own (the
		// Stripe client adds a random one per call for its network retries):
		// each call opens a new PaymentIntent carrying its own count.
		stub := &stripeStub{create: ok(paymentIntentBody("requires_payment_method", 16000, "jpy", ""))}
		repo := newStubRepo(t, stub, payment.LotteryCardAuthorizationPolicy)
		code := entity.ReferralCode("member-a")
		entry := func(count int) entity.CardAuthorizationPurchase {
			return entity.CardAuthorizationPurchase{
				Purpose: entity.CardAuthorizationPurposeLotteryEntry, UserID: "user-1", TicketSaleID: "sale-1", TicketStockID: "stock-1",
				EventID: "event-1", TicketCount: count, ReferralCode: &code,
			}
		}

		_, err := repo.Create(context.Background(), entry(2), 16000)
		require.NoError(t, err)
		_, err = repo.Create(context.Background(), entry(3), 24000)
		require.NoError(t, err)

		require.Len(t, stub.keys, 2)
		assert.NotEqual(t, stub.keys[0], stub.keys[1], "each call is a new attempt")
		for _, key := range stub.keys {
			assert.NotContains(t, key, "authorize", "no purchase-derived key is sent")
		}
		require.Len(t, stub.createForms, 2)
		for i, count := range []string{"2", "3"} {
			form := stub.createForms[i]
			assert.Equal(t, count, form.Get("metadata[ticket_count]"))
			assert.Equal(t, "user-1", form.Get("metadata[user_id]"))
			assert.Equal(t, "sale-1", form.Get("metadata[ticket_sale_id]"))
			assert.Equal(t, "stock-1", form.Get("metadata[ticket_stock_id]"))
			assert.Equal(t, "event-1", form.Get("metadata[event_id]"))
			assert.Equal(t, "member-a", form.Get("metadata[referral_code]"))
			assert.Equal(t, "lottery_entry", form.Get("metadata[purpose]"))
			assert.Empty(t, form.Get("metadata[checkout_id]"))
		}
	})

	t.Run("non-positive amount", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/create "Non-positive amount"
		for _, amount := range []int64{0, -1} {
			stub := &stripeStub{create: ok(paymentIntentBody("requires_payment_method", 1, "jpy", ""))}
			repo := newStubRepo(t, stub, payment.CheckoutCardAuthorizationPolicy)

			_, err := repo.Create(context.Background(), checkout, amount)

			assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
			assert.Nil(t, stub.createForm, "no card authorization is opened")
		}
	})

	t.Run("payment provider unavailable", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/create "Payment provider unavailable"
		repo, ctx := unreachableCardAuthorizations(t)

		_, err := repo.Create(ctx, checkout, 6000)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}

func TestStripeCardAuthorizationProvider_Get(t *testing.T) {
	t.Parallel()

	t.Run("waiting for card authentication", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/get "Waiting for card authentication"
		repo := newStubRepo(t, &stripeStub{retrieve: ok(paymentIntentBody("requires_action", 16000, "jpy", ""))}, payment.LotteryCardAuthorizationPolicy)

		got, err := repo.Get(context.Background(), "pi_stub")

		require.NoError(t, err)
		assert.Equal(t, entity.CardAuthorizationStatusPending, got.Status)
		assert.Equal(t, int64(16000), got.Amount)
		assert.Equal(t, "pi_stub_secret_stub", got.Secret, "the fan can try again")
	})

	t.Run("authorized card authorization", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/get "Authorized card authorization"
		body := paymentIntentBody("requires_capture", 16000, "jpy", "visa")
		body["metadata"] = map[string]any{
			"purpose": "lottery_entry", "user_id": "user-1", "ticket_sale_id": "sale-1", "ticket_stock_id": "stock-1", "ticket_count": "2", "event_id": "event-1", "referral_code": "member-a",
		}
		stub := &stripeStub{retrieve: ok(body)}
		repo := newStubRepo(t, stub, payment.LotteryCardAuthorizationPolicy)

		got, err := repo.Get(context.Background(), "pi_stub")

		require.NoError(t, err)
		assert.Equal(t, entity.CardAuthorizationStatusAuthorized, got.Status)
		assert.Equal(t, int64(16000), got.Amount)
		assert.Equal(t, entity.CardBrand("visa"), got.CardBrand)
		code := entity.ReferralCode("member-a")
		assert.Equal(t, entity.CardAuthorizationPurchase{
			Purpose: entity.CardAuthorizationPurposeLotteryEntry, UserID: "user-1", TicketSaleID: "sale-1", TicketStockID: "stock-1",
			EventID: "event-1", TicketCount: 2, ReferralCode: &code,
		}, got.Purchase, "the purchase it was opened with")
		assert.Zero(t, stub.captures, "nothing is charged")
		// @spec components/entity/card-authorization/get "Not captured"
		assert.Nil(t, got.CapturedPayment)
	})

	t.Run("captured payment", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/get "Captured payment"
		repo := newStubRepo(t, &stripeStub{retrieve: ok(paymentIntentBody("succeeded", 16000, "jpy", "visa"))}, payment.LotteryCardAuthorizationPolicy)

		got, err := repo.Get(context.Background(), "pi_stub")

		require.NoError(t, err)
		assert.Equal(t, entity.CardAuthorizationStatusCaptured, got.Status)
		require.NotNil(t, got.CapturedPayment)
		assert.Equal(t, &entity.CapturedPayment{
			Provider: entity.PaymentProviderStripe, ProviderPaymentID: "pi_stub",
			AmountJPY: 16000, Currency: "JPY", CardBrand: "visa", CardLast4: "4242",
		}, got.CapturedPayment)
	})

	t.Run("released card authorization has no captured payment", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/get "Not captured"
		repo := newStubRepo(t, &stripeStub{retrieve: ok(paymentIntentBody("canceled", 16000, "jpy", "visa"))}, payment.LotteryCardAuthorizationPolicy)

		got, err := repo.Get(context.Background(), "pi_stub")

		require.NoError(t, err)
		assert.Equal(t, entity.CardAuthorizationStatusReleased, got.Status)
		assert.Nil(t, got.CapturedPayment)
	})

	t.Run("checkout's purchase", func(t *testing.T) {
		t.Parallel()
		body := paymentIntentBody("requires_capture", 6000, "jpy", "visa")
		body["metadata"] = map[string]any{
			"purpose": "checkout", "checkout_id": "checkout-1", "user_id": "user-1", "ticket_stock_id": "stock-1", "ticket_count": "2", "event_id": "event-1",
		}
		repo := newStubRepo(t, &stripeStub{retrieve: ok(body)}, payment.CheckoutCardAuthorizationPolicy)

		got, err := repo.Get(context.Background(), "pi_stub")

		require.NoError(t, err)
		assert.Equal(t, entity.CardAuthorizationPurchase{
			Purpose: entity.CardAuthorizationPurposeCheckout, CheckoutID: "checkout-1", UserID: "user-1",
			TicketStockID: "stock-1", EventID: "event-1", TicketCount: 2,
		}, got.Purchase)
	})

	t.Run("payment intent without a purchase", func(t *testing.T) {
		t.Parallel()
		repo := newStubRepo(t, &stripeStub{retrieve: ok(paymentIntentBody("requires_capture", 6000, "jpy", "visa"))}, payment.LotteryCardAuthorizationPolicy)

		got, err := repo.Get(context.Background(), "pi_stub")

		require.NoError(t, err)
		assert.Equal(t, entity.CardAuthorizationPurposeUnspecified, got.Purchase.Purpose)
	})

	t.Run("foreign currency", func(t *testing.T) {
		t.Parallel()
		repo := newStubRepo(t, &stripeStub{retrieve: ok(paymentIntentBody("requires_capture", 16000, "usd", "visa"))}, payment.LotteryCardAuthorizationPolicy)

		_, err := repo.Get(context.Background(), "pi_stub")

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("unknown id", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/get "Unknown id"
		_, err := newStubRepo(t, &stripeStub{}, payment.LotteryCardAuthorizationPolicy).Get(context.Background(), "pi_stub")

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("payment provider unavailable", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/get "Payment provider unavailable"
		repo, ctx := unreachableCardAuthorizations(t)

		_, err := repo.Get(ctx, "pi_stub")

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}

func TestStripeCardAuthorizationProvider_Capture(t *testing.T) {
	t.Parallel()

	t.Run("card authorization captured", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/capture "Card authorization captured"
		stub := &stripeStub{capture: ok(paymentIntentBody("succeeded", 16000, "jpy", "visa"))}
		repo := newStubRepo(t, stub, payment.LotteryCardAuthorizationPolicy)

		require.NoError(t, repo.Capture(context.Background(), "pi_stub"))

		assert.Equal(t, 1, stub.captures)
	})

	t.Run("repeated capture", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/capture "Repeated capture"
		// @spec components/entity/card-authorization/capture "Repeated days later"
		// Past Stripe's idempotency window a second capture is refused for the
		// state; the card authorization reads back as captured, so it succeeds.
		stub := &stripeStub{capture: unexpectedState, retrieve: ok(paymentIntentBody("succeeded", 6000, "jpy", "visa"))}
		repo := newStubRepo(t, stub, payment.CheckoutCardAuthorizationPolicy)

		require.NoError(t, repo.Capture(context.Background(), "pi_stub"))

		assert.Equal(t, 1, stub.captures, "no second charge attempt")
	})

	t.Run("no longer capturable", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/capture "No longer capturable"
		released := &stripeStub{capture: unexpectedState, retrieve: ok(paymentIntentBody("canceled", 16000, "jpy", "visa"))}
		closedCard := &stripeStub{
			capture:  &stubResponse{status: http.StatusPaymentRequired, body: stripeErrorBody("card_error", "card_declined")},
			retrieve: ok(paymentIntentBody("requires_capture", 16000, "jpy", "visa")),
		}
		for _, stub := range []*stripeStub{released, closedCard} {
			err := newStubRepo(t, stub, payment.LotteryCardAuthorizationPolicy).Capture(context.Background(), "pi_stub")

			assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		}
	})

	t.Run("capture already in progress", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/capture "Capture already in progress"
		stub := &stripeStub{
			capture:  &stubResponse{status: http.StatusConflict, body: stripeErrorBody("idempotency_error", "idempotency_key_in_use")},
			retrieve: ok(paymentIntentBody("requires_capture", 6000, "jpy", "visa")),
		}

		err := newStubRepo(t, stub, payment.CheckoutCardAuthorizationPolicy).Capture(context.Background(), "pi_stub")

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("unknown id", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/capture "Unknown id"
		err := newStubRepo(t, &stripeStub{}, payment.LotteryCardAuthorizationPolicy).Capture(context.Background(), "pi_stub")

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("payment provider unavailable", func(t *testing.T) {
		t.Parallel()
		repo, ctx := unreachableCardAuthorizations(t)

		assert.ErrorIs(t, repo.Capture(ctx, "pi_stub"), apperr.ErrUnavailable)
	})

	t.Run("payment provider error, then recovered", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/capture "Payment provider error, then recovered"
		stub := &stripeStub{
			serverErrorFirst: true,
			capture:          ok(paymentIntentBody("succeeded", 16000, "jpy", "visa")),
			retrieve:         ok(paymentIntentBody("requires_capture", 16000, "jpy", "visa")),
		}
		repo := newStubRepo(t, stub, payment.LotteryCardAuthorizationPolicy)

		require.ErrorIs(t, repo.Capture(context.Background(), "pi_stub"), apperr.ErrUnavailable)
		require.NoError(t, repo.Capture(context.Background(), "pi_stub"))

		assert.Equal(t, 1, stub.captures, "charged once")
		require.Len(t, stub.keys, 2)
		assert.NotEqual(t, stub.keys[0], stub.keys[1], "the later call does not reuse the failed call's key")
	})
}

func TestStripeCardAuthorizationProvider_Release(t *testing.T) {
	t.Parallel()

	t.Run("card authorization released", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/release "Card authorization released"
		stub := &stripeStub{cancel: ok(paymentIntentBody("canceled", 16000, "jpy", "visa"))}
		repo := newStubRepo(t, stub, payment.LotteryCardAuthorizationPolicy)

		require.NoError(t, repo.Release(context.Background(), "pi_stub"))

		assert.Equal(t, 1, stub.cancels)
		assert.Zero(t, stub.captures, "nothing is charged")
	})

	t.Run("repeated release", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/release "Repeated release"
		stub := &stripeStub{cancel: unexpectedState, retrieve: ok(paymentIntentBody("canceled", 6000, "jpy", "visa"))}

		assert.NoError(t, newStubRepo(t, stub, payment.CheckoutCardAuthorizationPolicy).Release(context.Background(), "pi_stub"))
	})

	t.Run("captured card authorization", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/release "Captured card authorization"
		stub := &stripeStub{cancel: unexpectedState, retrieve: ok(paymentIntentBody("succeeded", 6000, "jpy", "visa"))}

		err := newStubRepo(t, stub, payment.CheckoutCardAuthorizationPolicy).Release(context.Background(), "pi_stub")

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	t.Run("unknown id", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/release "Unknown id"
		err := newStubRepo(t, &stripeStub{}, payment.LotteryCardAuthorizationPolicy).Release(context.Background(), "pi_stub")

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("payment provider unavailable", func(t *testing.T) {
		t.Parallel()
		repo, ctx := unreachableCardAuthorizations(t)

		assert.ErrorIs(t, repo.Release(ctx, "pi_stub"), apperr.ErrUnavailable)
	})

	t.Run("payment provider error, then recovered", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/release "Payment provider error, then recovered"
		stub := &stripeStub{
			serverErrorFirst: true,
			cancel:           ok(paymentIntentBody("canceled", 16000, "jpy", "visa")),
			retrieve:         ok(paymentIntentBody("requires_capture", 16000, "jpy", "visa")),
		}
		repo := newStubRepo(t, stub, payment.LotteryCardAuthorizationPolicy)

		require.ErrorIs(t, repo.Release(context.Background(), "pi_stub"), apperr.ErrUnavailable)
		require.NoError(t, repo.Release(context.Background(), "pi_stub"))

		assert.Equal(t, 1, stub.cancels, "released once")
		assert.Zero(t, stub.captures, "nothing is charged")
		require.Len(t, stub.keys, 2)
		assert.NotEqual(t, stub.keys[0], stub.keys[1], "the later call does not reuse the failed call's key")
	})
}

// TestStripeCardAuthorizationProvider_ResaleEntry checks that a resale entry's
// card authorization carries its purchase and is read back as one.
func TestStripeCardAuthorizationProvider_ResaleEntry(t *testing.T) {
	t.Parallel()
	resale := entity.CardAuthorizationPurchase{
		Purpose: entity.CardAuthorizationPurposeResaleEntry, UserID: "user-1", TicketStockID: "stock-1", EventID: "event-1", TicketCount: 2,
	}

	t.Run("resale entry authorized", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/card-authorization/create "Resale entry authorized"
		stub := &stripeStub{create: ok(paymentIntentBody("requires_payment_method", 10000, "jpy", ""))}
		repo := newStubRepo(t, stub, payment.LotteryCardAuthorizationPolicy)

		got, err := repo.Create(context.Background(), resale, 10000)

		require.NoError(t, err)
		assert.Equal(t, entity.CardAuthorizationStatusPending, got.Status)
		assert.Equal(t, "10000", stub.createForm.Get("amount"))
		assert.Equal(t, "manual", stub.createForm.Get("capture_method"), "nothing is charged")
		assert.Equal(t, "resale_entry", stub.createForm.Get("metadata[purpose]"))
		assert.Equal(t, "user-1", stub.createForm.Get("metadata[user_id]"))
		assert.Equal(t, "stock-1", stub.createForm.Get("metadata[ticket_stock_id]"))
		assert.Equal(t, "2", stub.createForm.Get("metadata[ticket_count]"))
		assert.Empty(t, stub.createForm.Get("metadata[ticket_sale_id]"))
		assert.Zero(t, stub.captures)
	})

	t.Run("read back as a resale entry", func(t *testing.T) {
		t.Parallel()
		body := paymentIntentBody("requires_capture", 10000, "jpy", "amex")
		body["metadata"] = map[string]any{"purpose": "resale_entry", "user_id": "user-1", "ticket_stock_id": "stock-1", "event_id": "event-1", "ticket_count": "2"}
		body["latest_charge"].(map[string]any)["payment_method_details"].(map[string]any)["card"].(map[string]any)["capture_before"] = 1795000000
		repo := newStubRepo(t, &stripeStub{retrieve: ok(body)}, payment.LotteryCardAuthorizationPolicy)

		got, err := repo.Get(context.Background(), "pi_stub")

		require.NoError(t, err)
		assert.Equal(t, resale, got.Purchase)
		require.NotNil(t, got.ExpireTime)
		assert.Equal(t, int64(1795000000), got.ExpireTime.Unix())
		assert.NoError(t, got.Confirm(got.Purchase, 10000), "American Express is accepted for a resale entry")
	})
}

// A card authorization request Stripe did not process is retried by a
// workflow, whatever status says so.
//
// @spec components/infrastructure/backend/process/durable-workflows "Payment provider limits the rate"
func TestStripeCardAuthorizationProvider_TemporaryFailures(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusConflict} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			failed := &stubResponse{status: status, body: stripeErrorBody("api_error", "")}
			requires := ok(paymentIntentBody("requires_capture", 1000, "jpy", "visa"))
			ctx := context.Background()

			_, err := newStubRepo(t, &stripeStub{create: failed}, payment.LotteryCardAuthorizationPolicy).
				Create(ctx, entity.CardAuthorizationPurchase{Purpose: entity.CardAuthorizationPurposeLotteryEntry}, 1000)
			assert.ErrorIs(t, err, apperr.ErrUnavailable, "create")

			_, err = newStubRepo(t, &stripeStub{retrieve: failed}, payment.LotteryCardAuthorizationPolicy).Get(ctx, "pi_stub")
			assert.ErrorIs(t, err, apperr.ErrUnavailable, "get")

			err = newStubRepo(t, &stripeStub{cancel: failed, retrieve: requires}, payment.LotteryCardAuthorizationPolicy).
				Release(ctx, "pi_stub")
			assert.ErrorIs(t, err, apperr.ErrUnavailable, "release")
		})
	}
}
