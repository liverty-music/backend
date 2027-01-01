package payment_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/payment"
)

const (
	hallPrice  = "price_hall"
	arenaPrice = "price_arena"
	portalID   = "bpc_follow_plan"
)

var followPlanPrices = payment.FollowPlanPriceIDs{Hall: hallPrice, Arena: arenaPrice}

// followPlanCall is one request the stub received, its query and form merged.
type followPlanCall struct {
	method, path   string
	form           url.Values
	idempotencyKey string
}

// followPlanStub is a minimal Stripe API keyed by "METHOD /path". A route
// answers with its canned response; an unknown route answers 404
// resource_missing. Both Prices answer as configured in the deployment, and an
// update of cus_1 succeeds, unless a test replaces them.
type followPlanStub struct {
	mu     sync.Mutex
	routes map[string]*stubResponse
	calls  []followPlanCall
	// hooks run before a route answers.
	hooks map[string]func()
}

func newFollowPlanStub(routes map[string]*stubResponse) *followPlanStub {
	all := map[string]*stubResponse{
		"GET /v1/prices/" + hallPrice:  ok(priceBody(hallPrice, 300, "jpy", "month", "inclusive")),
		"GET /v1/prices/" + arenaPrice: ok(priceBody(arenaPrice, 700, "jpy", "month", "inclusive")),
		updateCustomer:                 customerUpdated,
	}
	maps.Copy(all, routes)
	return &followPlanStub{routes: all}
}

func (s *followPlanStub) handler(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(raw))
	maps.Copy(form, r.URL.Query())
	s.calls = append(s.calls, followPlanCall{method: r.Method, path: r.URL.Path, form: form, idempotencyKey: r.Header.Get("Idempotency-Key")})
	if hook := s.hooks[r.Method+" "+r.URL.Path]; hook != nil {
		hook()
	}
	resp, found := s.routes[r.Method+" "+r.URL.Path]
	if !found {
		resp = &stubResponse{status: http.StatusNotFound, body: stripeErrorBody("invalid_request_error", "resource_missing")}
	}
	w.Header().Set("Content-Type", "application/json")
	if resp.status >= http.StatusInternalServerError {
		w.Header().Set("Stripe-Should-Retry", "false")
	}
	w.WriteHeader(resp.status)
	_ = json.NewEncoder(w).Encode(resp.body)
}

// setRoute replaces the response of a route.
func (s *followPlanStub) setRoute(route string, resp *stubResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes[route] = resp
}

// beforeAnswer runs hook before the route answers.
func (s *followPlanStub) beforeAnswer(route string, hook func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hooks == nil {
		s.hooks = map[string]func(){}
	}
	s.hooks[route] = hook
}

// writes returns the requests other than reads, in order, as "METHOD /path".
func (s *followPlanStub) writes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, c := range s.calls {
		if c.method != http.MethodGet {
			out = append(out, c.method+" "+c.path)
		}
	}
	return out
}

// form returns the form of the n-th request to route (0-based).
func (s *followPlanStub) form(t *testing.T, route string, n int) url.Values {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		if c.method+" "+c.path != route {
			continue
		}
		if n == 0 {
			return c.form
		}
		n--
	}
	t.Fatalf("no request %d to %s", n, route)
	return nil
}

// newFollowPlans starts the stub and the adapter on it.
func newFollowPlans(t *testing.T, stub *followPlanStub) *payment.StripeFollowPlanSubscriptions {
	t.Helper()
	return newFollowPlansWithLogger(t, stub, mustLogger(t))
}

// newFollowPlansWithLogger is newFollowPlans for an adapter that logs to logger.
func newFollowPlansWithLogger(t *testing.T, stub *followPlanStub, logger *logging.Logger) *payment.StripeFollowPlanSubscriptions {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(stub.handler))
	t.Cleanup(srv.Close)
	plans, err := payment.NewStripeFollowPlanSubscriptionsForTest(context.Background(), "sk_test_stub", srv.URL, followPlanPrices, portalID, logger)
	require.NoError(t, err)
	return plans
}

// unreachableFollowPlans returns an adapter whose Stripe API stopped answering
// after the startup check, and a context that bounds the client's retries. The
// server keeps its port and drops every connection: a closed server's port can
// go to another test's server, which would then answer.
func unreachableFollowPlans(t *testing.T) (*payment.StripeFollowPlanSubscriptions, context.Context) {
	t.Helper()
	stub := newFollowPlanStub(nil)
	var stopped atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stopped.Load() {
			panic(http.ErrAbortHandler) // closes the connection without an answer
		}
		stub.handler(w, r)
	}))
	t.Cleanup(srv.Close)
	plans, err := payment.NewStripeFollowPlanSubscriptionsForTest(context.Background(), "sk_test_stub", srv.URL, followPlanPrices, portalID, mustLogger(t))
	require.NoError(t, err)
	stopped.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	t.Cleanup(cancel)
	return plans, ctx
}

func priceBody(id string, amount int64, currency, interval, taxBehavior string) map[string]any {
	return map[string]any{
		"id": id, "object": "price", "unit_amount": amount, "currency": currency,
		"recurring":    map[string]any{"interval": interval, "interval_count": 1},
		"tax_behavior": taxBehavior,
	}
}

// updateCustomer is the route that changes the Customer cus_1.
const updateCustomer = "POST /v1/customers/cus_1"

var customerUpdated = ok(map[string]any{"id": "cus_1", "object": "customer"})

// periodEnd is the end of the stub subscriptions' current period.
var periodEnd = time.Date(2027, 1, 7, 0, 0, 0, 0, time.UTC)

// subscriptionBody is the Subscription sub_1 of cus_1 at the Price, in the
// status. Options add fields such as cancel_at_period_end or a schedule.
func subscriptionBody(status, price string, extra map[string]any) map[string]any {
	body := map[string]any{
		"id": "sub_1", "object": "subscription", "status": status, "customer": "cus_1",
		"metadata": map[string]any{"user_id": "user-1"},
		"items": map[string]any{"object": "list", "data": []any{map[string]any{
			"id": "si_1", "object": "subscription_item",
			"price":                map[string]any{"id": price, "object": "price"},
			"current_period_start": periodEnd.AddDate(0, -1, 0).Unix(),
			"current_period_end":   periodEnd.Unix(),
		}}},
	}
	maps.Copy(body, extra)
	return body
}

// invoiceWithSecret is an invoice of sub_1 with its payment's secret expanded.
func invoiceWithSecret(status string) map[string]any {
	return map[string]any{
		"id": "in_1", "object": "invoice", "status": status,
		"confirmation_secret": map[string]any{"client_secret": "pi_1_secret_x", "type": "payment_intent"},
	}
}

// waitingUpgradeBody is sub_1 at HALL while its upgrade to ARENA waits for the
// fan to pay the difference.
func waitingUpgradeBody(extra map[string]any) map[string]any {
	body := subscriptionBody("active", hallPrice, map[string]any{
		"pending_update": map[string]any{"expires_at": periodEnd.Unix()},
		"latest_invoice": invoiceWithSecret("open"),
	})
	maps.Copy(body, extra)
	return body
}

// scheduleBody is the active Schedule sched_1 in its first phase, moving to
// nextPrice when the period ends ("" for a Schedule in its last phase).
func scheduleBody(currentPrice, nextPrice string) map[string]any {
	start, end := periodEnd.AddDate(0, -1, 0).Unix(), periodEnd.Unix()
	phases := []any{map[string]any{"start_date": start, "end_date": end, "items": []any{map[string]any{"price": currentPrice}}}}
	if nextPrice != "" {
		phases = append(phases, map[string]any{"start_date": end, "end_date": periodEnd.AddDate(0, 1, 0).Unix(), "items": []any{map[string]any{"price": nextPrice}}})
	}
	return map[string]any{
		"id": "sched_1", "object": "subscription_schedule", "status": "active", "end_behavior": "release",
		"current_phase": map[string]any{"start_date": start, "end_date": end},
		"phases":        phases,
	}
}

func assertCode(t *testing.T, want, err error) {
	t.Helper()
	require.Error(t, err)
	assert.ErrorIs(t, err, want)
}

func TestStripeFollowPlanSubscriptions_PriceCheck(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		price map[string]any
	}{
		{name: "amount differs from the tier table", price: priceBody(hallPrice, 330, "jpy", "month", "inclusive")},
		{name: "currency is not jpy", price: priceBody(hallPrice, 300, "usd", "month", "inclusive")},
		{name: "interval is not a month", price: priceBody(hallPrice, 300, "jpy", "year", "inclusive")},
		{name: "tax is not included", price: priceBody(hallPrice, 300, "jpy", "month", "exclusive")},
	}
	// @spec components/entity/follow-plan "A price differs from the table"
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			stub := newFollowPlanStub(map[string]*stubResponse{"GET /v1/prices/" + hallPrice: ok(tt.price)})
			srv := httptest.NewServer(http.HandlerFunc(stub.handler))
			t.Cleanup(srv.Close)

			_, err := payment.NewStripeFollowPlanSubscriptionsForTest(context.Background(), "sk_test_stub", srv.URL, followPlanPrices, portalID, mustLogger(t))

			require.Error(t, err)
			assert.Contains(t, err.Error(), hallPrice)
		})
	}

	t.Run("a Price id is missing", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(newFollowPlanStub(nil).handler))
		t.Cleanup(srv.Close)

		_, err := payment.NewStripeFollowPlanSubscriptionsForTest(context.Background(), "sk_test_stub", srv.URL,
			payment.FollowPlanPriceIDs{Hall: hallPrice}, portalID, mustLogger(t))

		require.Error(t, err)
	})

	t.Run("a Price Stripe does not know", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			"GET /v1/prices/" + arenaPrice: {status: http.StatusNotFound, body: stripeErrorBody("invalid_request_error", "resource_missing")},
		})
		srv := httptest.NewServer(http.HandlerFunc(stub.handler))
		t.Cleanup(srv.Close)

		_, err := payment.NewStripeFollowPlanSubscriptionsForTest(context.Background(), "sk_test_stub", srv.URL, followPlanPrices, portalID, mustLogger(t))

		require.Error(t, err)
		assert.Contains(t, err.Error(), arenaPrice)
	})

	// refused is Stripe's answer to a restricted key without the permission.
	refused := &stubResponse{status: http.StatusForbidden, body: stripeErrorBody("invalid_request_error", "")}

	// @spec components/entity/follow-plan "The key may not read the prices"
	t.Run("the key may not read the Prices", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{"GET /v1/prices/" + hallPrice: refused})
		srv := httptest.NewServer(http.HandlerFunc(stub.handler))
		t.Cleanup(srv.Close)

		_, err := payment.NewStripeFollowPlanSubscriptionsForTest(context.Background(), "rk_test_stub", srv.URL, followPlanPrices, portalID, mustLogger(t))

		require.Error(t, err)
		assert.Contains(t, err.Error(), hallPrice)
	})

	// @spec components/entity/follow-plan "The refusal shows only after the start"
	t.Run("the refusal shows only after the start", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{"GET /v1/prices/" + hallPrice: serverError})
		plans := newFollowPlans(t, stub)
		stub.setRoute("GET /v1/prices/"+hallPrice, refused)

		_, err := plans.StartSubscription(context.Background(), "user-1", entity.FollowPlanTierHall, nil)

		assertCode(t, apperr.ErrInternal, err)
		assert.Empty(t, stub.writes(), "nothing is charged")
	})

	// @spec components/entity/follow-plan "Provider unreachable at startup"
	t.Run("Stripe unreachable at startup defers the check to the first charge", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			"GET /v1/prices/" + hallPrice: serverError,
			"GET /v1/subscriptions":       subscriptionList(),
			"POST /v1/subscriptions": ok(subscriptionBody("incomplete", hallPrice, map[string]any{
				"latest_invoice": map[string]any{"id": "in_1", "object": "invoice", "confirmation_secret": map[string]any{"client_secret": "pi_1_secret"}},
			})),
		})
		plans := newFollowPlans(t, stub)
		customer := "cus_1"

		_, err := plans.StartSubscription(context.Background(), "user-1", entity.FollowPlanTierHall, &customer)
		assertCode(t, apperr.ErrUnavailable, err)
		assert.Empty(t, stub.writes(), "nothing is charged before the Prices are checked")

		stub.setRoute("GET /v1/prices/"+hallPrice, ok(priceBody(hallPrice, 300, "jpy", "month", "inclusive")))
		_, err = plans.StartSubscription(context.Background(), "user-1", entity.FollowPlanTierHall, &customer)
		require.NoError(t, err)
	})

	t.Run("a Price found different after startup refuses every charge", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{"GET /v1/prices/" + arenaPrice: serverError})
		plans := newFollowPlans(t, stub)
		stub.setRoute("GET /v1/prices/"+arenaPrice, ok(priceBody(arenaPrice, 770, "jpy", "month", "inclusive")))

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierArena, nil)

		assertCode(t, apperr.ErrInternal, err)
		assert.Empty(t, stub.writes())
	})

	t.Run("the billing portal configuration is missing", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(newFollowPlanStub(nil).handler))
		t.Cleanup(srv.Close)

		_, err := payment.NewStripeFollowPlanSubscriptionsForTest(context.Background(), "sk_test_stub", srv.URL, followPlanPrices, "", mustLogger(t))

		require.Error(t, err)
	})
}

func TestStripeFollowPlanSubscriptions_StartSubscription(t *testing.T) {
	t.Parallel()
	created := ok(subscriptionBody("incomplete", hallPrice, map[string]any{
		"latest_invoice": map[string]any{"id": "in_1", "object": "invoice", "confirmation_secret": map[string]any{"client_secret": "pi_1_secret"}},
	}))

	// @spec components/entity/follow-plan/start-subscription "Fan pays for the first time"
	t.Run("Fan pays for the first time", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			"POST /v1/customers":     ok(map[string]any{"id": "cus_new", "object": "customer"}),
			"POST /v1/subscriptions": created,
		})
		plans := newFollowPlans(t, stub)

		got, err := plans.StartSubscription(context.Background(), "user-1", entity.FollowPlanTierHall, nil)

		require.NoError(t, err)
		assert.Equal(t, &entity.StartedFollowPlanSubscription{
			ProviderCustomerID: "cus_new", ProviderSubscriptionID: "sub_1", PaymentConfirmationSecret: "pi_1_secret",
		}, got)
		customerForm := stub.form(t, "POST /v1/customers", 0)
		assert.Equal(t, "user-1", customerForm.Get("metadata[user_id]"))
		assert.False(t, customerForm.Has("email"), "the address waits until the customer id is stored")
		form := stub.form(t, "POST /v1/subscriptions", 0)
		assert.Equal(t, "cus_new", form.Get("customer"))
		assert.Equal(t, hallPrice, form.Get("items[0][price]"))
		assert.Equal(t, "default_incomplete", form.Get("payment_behavior"), "the subscription waits for the first payment")
		assert.Equal(t, "on_subscription", form.Get("payment_settings[save_default_payment_method]"))
		assert.Equal(t, "user-1", form.Get("metadata[user_id]"))
	})

	// @spec components/entity/follow-plan/start-subscription "Returning customer"
	t.Run("Returning customer", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			"GET /v1/subscriptions":  subscriptionList(withSubscriptionID("sub_old", subscriptionBody("canceled", hallPrice, nil))),
			"POST /v1/subscriptions": created,
		})
		plans := newFollowPlans(t, stub)
		customer := "cus_1"

		got, err := plans.StartSubscription(context.Background(), "user-1", entity.FollowPlanTierArena, &customer)

		require.NoError(t, err)
		assert.Equal(t, "cus_1", got.ProviderCustomerID)
		assert.Equal(t, []string{"POST /v1/subscriptions"}, stub.writes(), "no customer is created")
		form := stub.form(t, "POST /v1/subscriptions", 0)
		assert.Equal(t, "cus_1", form.Get("customer"))
		assert.Equal(t, arenaPrice, form.Get("items[0][price]"))
	})

	// @spec components/entity/follow-plan/start-subscription "Payment already made"
	t.Run("Payment already made", func(t *testing.T) {
		t.Parallel()
		for _, status := range []string{"active", "past_due"} {
			stub := newFollowPlanStub(map[string]*stubResponse{
				"GET /v1/subscriptions": subscriptionList(subscriptionBody(status, hallPrice, nil)),
			})
			plans := newFollowPlans(t, stub)
			customer := "cus_1"

			_, err := plans.StartSubscription(context.Background(), "user-1", entity.FollowPlanTierArena, &customer)

			assertCode(t, apperr.ErrFailedPrecondition, err)
			assert.Empty(t, stub.writes(), "nothing is created")
		}
	})

	// @spec components/entity/follow-plan/start-subscription "Pending payment asked again"
	t.Run("Pending payment asked again", func(t *testing.T) {
		t.Parallel()
		pending := subscriptionBody("incomplete", hallPrice, map[string]any{
			"latest_invoice": map[string]any{"id": "in_1", "object": "invoice", "confirmation_secret": map[string]any{"client_secret": "pi_pending_secret"}},
		})
		stub := newFollowPlanStub(map[string]*stubResponse{"GET /v1/subscriptions": subscriptionList(pending)})
		plans := newFollowPlans(t, stub)
		customer := "cus_1"

		got, err := plans.StartSubscription(context.Background(), "user-1", entity.FollowPlanTierHall, &customer)

		require.NoError(t, err)
		assert.Equal(t, "sub_1", got.ProviderSubscriptionID)
		assert.Equal(t, "pi_pending_secret", got.PaymentConfirmationSecret)
		assert.Empty(t, stub.writes(), "nothing is created")
		form := stub.form(t, "GET /v1/subscriptions", 0)
		assert.Equal(t, "cus_1", form.Get("customer"))
		assert.Equal(t, "data.latest_invoice.confirmation_secret", form.Get("expand[0]"))
	})

	// @spec components/entity/follow-plan/start-subscription "Pending payment at another tier"
	t.Run("Pending payment at another tier", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			"GET /v1/subscriptions":          subscriptionList(subscriptionBody("incomplete", hallPrice, nil)),
			"DELETE /v1/subscriptions/sub_1": ok(subscriptionBody("canceled", hallPrice, nil)),
			"POST /v1/subscriptions":         created,
		})
		plans := newFollowPlans(t, stub)
		customer := "cus_1"

		_, err := plans.StartSubscription(context.Background(), "user-1", entity.FollowPlanTierArena, &customer)

		require.NoError(t, err)
		assert.Equal(t, []string{"DELETE /v1/subscriptions/sub_1", "POST /v1/subscriptions"}, stub.writes(), "the pending Hall one ends first")
		assert.Equal(t, arenaPrice, stub.form(t, "POST /v1/subscriptions", 0).Get("items[0][price]"))
	})

	t.Run("an unpaid subscription is ended before a new one", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			"GET /v1/subscriptions":          subscriptionList(subscriptionBody("unpaid", arenaPrice, nil)),
			"DELETE /v1/subscriptions/sub_1": ok(subscriptionBody("canceled", arenaPrice, nil)),
			"POST /v1/subscriptions":         created,
		})
		plans := newFollowPlans(t, stub)
		customer := "cus_1"

		_, err := plans.StartSubscription(context.Background(), "user-1", entity.FollowPlanTierHall, &customer)

		require.NoError(t, err)
		assert.Equal(t, []string{"DELETE /v1/subscriptions/sub_1", "POST /v1/subscriptions"}, stub.writes(), "it can never bill next to the new one")
	})

	t.Run("another fan's subscription of the customer is not looked at", func(t *testing.T) {
		t.Parallel()
		other := subscriptionBody("active", hallPrice, map[string]any{"metadata": map[string]any{"user_id": "user-2"}})
		stub := newFollowPlanStub(map[string]*stubResponse{
			"GET /v1/subscriptions":  subscriptionList(other),
			"POST /v1/subscriptions": created,
		})
		plans := newFollowPlans(t, stub)
		customer := "cus_1"

		_, err := plans.StartSubscription(context.Background(), "user-1", entity.FollowPlanTierHall, &customer)

		require.NoError(t, err)
	})

	// @spec components/entity/follow-plan/start-subscription "Free tier"
	t.Run("Free tier", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(nil)
		plans := newFollowPlans(t, stub)

		_, err := plans.StartSubscription(context.Background(), "user-1", entity.FollowPlanTierLiveHouse, nil)

		assertCode(t, apperr.ErrInvalidArgument, err)
		assert.Empty(t, stub.writes(), "nothing is created")
	})

	// @spec components/entity/follow-plan/start-subscription "Provider unreachable"
	t.Run("Provider unreachable", func(t *testing.T) {
		t.Parallel()
		plans, ctx := unreachableFollowPlans(t)

		_, err := plans.StartSubscription(ctx, "user-1", entity.FollowPlanTierHall, nil)

		assertCode(t, apperr.ErrUnavailable, err)
	})
}

func TestStripeFollowPlanSubscriptions_PreviewSubscriptionChange(t *testing.T) {
	t.Parallel()
	const (
		getSub  = "GET /v1/subscriptions/sub_1"
		preview = "POST /v1/invoices/create_preview"
	)
	// The stub subscriptions' period ends on periodEnd.
	quoteTime := periodEnd.Add(-15 * 24 * time.Hour)
	due := func(amount int64) *stubResponse {
		return ok(map[string]any{"id": "upcoming_in_1", "object": "invoice", "amount_due": amount})
	}

	tests := []struct {
		name       string
		amountDue  int64
		wantCharge int64
		wantNext   int64
	}{
		// @spec components/entity/follow-plan/preview-subscription-change "Halfway through the period"
		{"charged at once", 200, 200, 700},
		{"exactly Stripe's minimum", 50, 50, 700},
		// @spec components/entity/follow-plan/preview-subscription-change "A day before the renewal"
		{"below the minimum goes to the renewal", 13, 0, 713},
		{"just below the minimum", 49, 0, 749},
		{"nothing left of the period", 0, 0, 700},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			stub := newFollowPlanStub(map[string]*stubResponse{
				getSub:  ok(subscriptionBody("active", hallPrice, nil)),
				preview: due(tt.amountDue),
			})
			plans := newFollowPlans(t, stub)

			quote, err := plans.PreviewSubscriptionChange(context.Background(), "sub_1", entity.FollowPlanTierArena, quoteTime)

			require.NoError(t, err)
			assert.Equal(t, &entity.FollowPlanQuote{ChargeAmount: tt.wantCharge, NextChargeAmount: tt.wantNext, NextChargeTime: periodEnd, QuoteTime: quoteTime}, quote)
			assert.Equal(t, []string{preview}, stub.writes(), "nothing is changed")
			form := stub.form(t, preview, 0)
			assert.Equal(t, "sub_1", form.Get("subscription"))
			assert.Equal(t, "si_1", form.Get("subscription_details[items][0][id]"))
			assert.Equal(t, arenaPrice, form.Get("subscription_details[items][0][price]"))
			assert.Equal(t, "always_invoice", form.Get("subscription_details[proration_behavior]"))
			assert.Equal(t, strconv.FormatInt(quoteTime.Unix(), 10), form.Get("subscription_details[proration_date]"))
		})
	}

	// The date comes from the subscription the provider holds now, whatever a
	// FollowPlan stored before the renewal says.
	// @spec components/entity/follow-plan/preview-subscription-change "Renewal not yet synced"
	t.Run("the next charge time is the end of the provider's current period", func(t *testing.T) {
		t.Parallel()
		renewedEnd := periodEnd.AddDate(0, 1, 0)
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub: ok(subscriptionBody("active", hallPrice, map[string]any{"items": map[string]any{
				"object": "list",
				"data": []any{map[string]any{
					"id": "si_1", "object": "subscription_item",
					"price":                map[string]any{"id": hallPrice, "object": "price"},
					"current_period_start": periodEnd.Unix(),
					"current_period_end":   renewedEnd.Unix(),
				}},
			}})),
			preview: due(200),
		})

		quote, err := newFollowPlans(t, stub).PreviewSubscriptionChange(context.Background(), "sub_1", entity.FollowPlanTierArena, periodEnd.Add(time.Hour))

		require.NoError(t, err)
		assert.Equal(t, renewedEnd, quote.NextChargeTime)
	})

	t.Run("a scheduled end is previewed as withdrawn", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:  ok(subscriptionBody("active", hallPrice, map[string]any{"cancel_at_period_end": true})),
			preview: due(200),
		})
		plans := newFollowPlans(t, stub)

		_, err := plans.PreviewSubscriptionChange(context.Background(), "sub_1", entity.FollowPlanTierArena, quoteTime)

		require.NoError(t, err)
		assert.Equal(t, "false", stub.form(t, preview, 0).Get("subscription_details[cancel_at_period_end]"))
	})

	// @spec components/entity/follow-plan/preview-subscription-change "Quote for an ended subscription"
	t.Run("ended subscription", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{getSub: ok(subscriptionBody("canceled", hallPrice, nil))})
		plans := newFollowPlans(t, stub)

		_, err := plans.PreviewSubscriptionChange(context.Background(), "sub_1", entity.FollowPlanTierArena, quoteTime)

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	// @spec components/entity/follow-plan/preview-subscription-change "Provider unreachable during a quote"
	t.Run("Provider unreachable", func(t *testing.T) {
		t.Parallel()
		plans, ctx := unreachableFollowPlans(t)

		_, err := plans.PreviewSubscriptionChange(ctx, "sub_1", entity.FollowPlanTierArena, quoteTime)

		assertCode(t, apperr.ErrUnavailable, err)
	})
}

func TestStripeFollowPlanSubscriptions_ChangeSubscription(t *testing.T) {
	t.Parallel()
	const (
		getSub       = "GET /v1/subscriptions/sub_1"
		updateSub    = "POST /v1/subscriptions/sub_1"
		createSched  = "POST /v1/subscription_schedules"
		updateSched  = "POST /v1/subscription_schedules/sched_1"
		releaseSched = "POST /v1/subscription_schedules/sched_1/release"
	)
	updated := ok(subscriptionBody("active", arenaPrice, nil))

	// @spec components/entity/follow-plan/change-subscription "Quote of an earlier period"
	t.Run("a quote time before the current period charges nothing", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{getSub: ok(subscriptionBody("active", hallPrice, nil))})
		plans := newFollowPlans(t, stub)
		old := periodEnd.AddDate(-1, 0, 0)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierArena, &old)

		assert.ErrorIs(t, err, apperr.ErrAborted)
		assert.Empty(t, stub.writes())
	})

	// @spec components/entity/follow-plan/change-subscription "Charged what was quoted"
	t.Run("the upgrade prorates from the quote time", func(t *testing.T) {
		t.Parallel()
		quoteTime := periodEnd.Add(-15 * 24 * time.Hour)
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:    ok(subscriptionBody("active", hallPrice, nil)),
			updateSub: ok(subscriptionBody("active", arenaPrice, nil)),
		})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierArena, &quoteTime)

		require.NoError(t, err)
		assert.Equal(t, strconv.FormatInt(quoteTime.Unix(), 10), stub.form(t, updateSub, 0).Get("proration_date"))
		charge := stub.calls[len(stub.calls)-1]
		assert.Equal(t, "/v1/subscriptions/sub_1", charge.path)
		assert.Equal(t, "follow-plan-change:change-1", charge.idempotencyKey, "a repeat of the change charges once")
	})

	// @spec components/entity/follow-plan/change-subscription "Same change sent again"
	t.Run("a repeated change is one charge to Stripe", func(t *testing.T) {
		t.Parallel()
		// The subscription still reads Hall, as when the first answer was lost.
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:    ok(subscriptionBody("active", hallPrice, nil)),
			updateSub: updated,
		})
		plans := newFollowPlans(t, stub)

		for _, changeID := range []string{"change-1", "change-1", "change-2"} {
			require.NoError(t, plans.ChangeSubscription(context.Background(), changeID, "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierArena, nil))
		}

		var keys []string
		for _, call := range stub.calls {
			if call.method == http.MethodPost {
				keys = append(keys, call.idempotencyKey)
			}
		}
		assert.Equal(t, []string{"follow-plan-change:change-1", "follow-plan-change:change-1", "follow-plan-change:change-2"}, keys,
			"Stripe charges once per idempotency key")
	})

	// @spec components/entity/follow-plan/change-subscription "Hall to Arena"
	t.Run("Hall to Arena", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:    ok(subscriptionBody("active", hallPrice, nil)),
			updateSub: updated,
		})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierArena, nil)

		require.NoError(t, err)
		assert.Equal(t, []string{updateSub}, stub.writes())
		form := stub.form(t, updateSub, 0)
		assert.Equal(t, "si_1", form.Get("items[0][id]"))
		assert.Equal(t, arenaPrice, form.Get("items[0][price]"), "the subscription is at Arena at once")
		assert.Equal(t, "always_invoice", form.Get("proration_behavior"), "the rest of the period's difference is charged now")
		assert.Equal(t, "pending_if_incomplete", form.Get("payment_behavior"))
	})

	// @spec components/entity/follow-plan/change-subscription "Arena to Hall"
	t.Run("Arena to Hall", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:      ok(subscriptionBody("active", arenaPrice, nil)),
			createSched: ok(scheduleBody(arenaPrice, "")),
			updateSched: ok(scheduleBody(arenaPrice, hallPrice)),
		})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierArena, entity.FollowPlanTierHall, nil)

		require.NoError(t, err)
		assert.Equal(t, []string{createSched, updateSched}, stub.writes(), "the price is not changed now")
		assert.Equal(t, "sub_1", stub.form(t, createSched, 0).Get("from_subscription"))
		form := stub.form(t, updateSched, 0)
		assert.Equal(t, arenaPrice, form.Get("phases[0][items][0][price]"), "it stays at Arena until the period ends")
		assert.Equal(t, hallPrice, form.Get("phases[1][items][0][price]"), "then renews at Hall")
		assert.Equal(t, "release", form.Get("end_behavior"))
	})

	// @spec components/entity/follow-plan/change-subscription "Back to LiveHouse"
	t.Run("Back to LiveHouse", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:    ok(subscriptionBody("active", hallPrice, nil)),
			updateSub: ok(subscriptionBody("active", hallPrice, map[string]any{"cancel_at_period_end": true})),
		})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierLiveHouse, nil)

		require.NoError(t, err)
		assert.Equal(t, []string{updateSub}, stub.writes())
		form := stub.form(t, updateSub, 0)
		assert.Equal(t, "true", form.Get("cancel_at_period_end"), "it ends with the period")
		assert.Empty(t, form.Get("items[0][price]"), "it stays at Hall until then")
	})

	// @spec components/entity/follow-plan/change-subscription "Scheduled change withdrawn"
	t.Run("Scheduled change withdrawn", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:    ok(subscriptionBody("active", hallPrice, map[string]any{"cancel_at_period_end": true})),
			updateSub: ok(subscriptionBody("active", hallPrice, nil)),
		})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierHall, nil)

		require.NoError(t, err)
		assert.Equal(t, []string{updateSub}, stub.writes())
		assert.Equal(t, "false", stub.form(t, updateSub, 0).Get("cancel_at_period_end"), "it no longer ends")
	})

	// @spec components/entity/follow-plan/change-subscription "Current tier chosen while a charge waits"
	t.Run("Current tier chosen while a charge waits", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:    ok(waitingUpgradeBody(nil)),
			updateSub: ok(subscriptionBody("active", hallPrice, nil)),
		})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierHall, nil)

		require.NoError(t, err)
		require.Equal(t, []string{updateSub}, stub.writes())
		form := stub.form(t, updateSub, 0)
		assert.Equal(t, "1", form.Get("items[0][quantity]"), "an update of the item voids the waiting charge")
		assert.False(t, form.Has("items[0][price]"), "a fan who pays at the same moment keeps the bigger tier")
		assert.Equal(t, "none", form.Get("proration_behavior"))
		assert.Equal(t, "false", form.Get("cancel_at_period_end"))
	})

	// @spec components/entity/follow-plan/change-subscription "Upgrade while an end is scheduled"
	t.Run("Upgrade while an end is scheduled", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:    ok(subscriptionBody("active", hallPrice, map[string]any{"cancel_at_period_end": true})),
			updateSub: updated,
		})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierArena, nil)

		require.NoError(t, err)
		assert.Equal(t, []string{updateSub}, stub.writes(), "the charge and the withdrawal are one update")
		form := stub.form(t, updateSub, 0)
		assert.Equal(t, arenaPrice, form.Get("items[0][price]"))
		assert.Equal(t, "always_invoice", form.Get("proration_behavior"))
		assert.Equal(t, "pending_if_incomplete", form.Get("payment_behavior"), "an unpaid charge changes nothing")
		assert.Equal(t, "false", form.Get("cancel_at_period_end"), "it renews at Arena")
	})

	// @spec components/entity/follow-plan/change-subscription "Another smaller tier while one is scheduled"
	t.Run("Another smaller tier while one is scheduled", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:       ok(subscriptionBody("active", arenaPrice, map[string]any{"schedule": scheduleBody(arenaPrice, hallPrice)})),
			releaseSched: ok(scheduleBody(arenaPrice, hallPrice)),
			updateSub:    ok(subscriptionBody("active", arenaPrice, map[string]any{"cancel_at_period_end": true})),
		})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierArena, entity.FollowPlanTierLiveHouse, nil)

		require.NoError(t, err)
		assert.Equal(t, []string{releaseSched, updateSub}, stub.writes(), "the move to Hall is withdrawn first")
		assert.Equal(t, "true", stub.form(t, updateSub, 0).Get("cancel_at_period_end"), "it ends with the period")
		assert.Equal(t, "schedule", stub.form(t, getSub, 0).Get("expand[0]"))
	})

	// @spec components/entity/follow-plan/change-subscription "Card declined"
	// @spec components/entity/follow-plan/change-subscription "The bank asks for authentication"
	t.Run("the saved card does not pay the upgrade", func(t *testing.T) {
		t.Parallel()
		waiting := waitingUpgradeBody(map[string]any{"cancel_at_period_end": true})
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:    ok(subscriptionBody("active", hallPrice, map[string]any{"cancel_at_period_end": true})),
			updateSub: ok(waiting),
		})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierArena, nil)

		require.NoError(t, err)
		assert.Equal(t, []string{updateSub}, stub.writes(), "the scheduled end is left in place")
		assert.Equal(t, "pending_if_incomplete", stub.form(t, updateSub, 0).Get("payment_behavior"), "Stripe applies the change once it is paid")
	})

	t.Run("a failed Schedule puts the scheduled end back", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:      ok(subscriptionBody("active", arenaPrice, map[string]any{"cancel_at_period_end": true})),
			updateSub:   ok(subscriptionBody("active", arenaPrice, nil)),
			createSched: serverError,
		})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierArena, entity.FollowPlanTierHall, nil)

		require.Error(t, err)
		assert.Equal(t, []string{updateSub, createSched, updateSub}, stub.writes())
		assert.Equal(t, "false", stub.form(t, updateSub, 0).Get("cancel_at_period_end"))
		assert.Equal(t, "true", stub.form(t, updateSub, 1).Get("cancel_at_period_end"), "the fan still stops paying Arena")
	})

	t.Run("a Schedule whose answer was lost is released before putting the end back", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:       ok(subscriptionBody("active", arenaPrice, map[string]any{"cancel_at_period_end": true})),
			updateSub:    ok(subscriptionBody("active", arenaPrice, nil)),
			createSched:  serverError,
			releaseSched: ok(scheduleBody(arenaPrice, "")),
		})
		// Stripe created the Schedule, but its answer did not arrive; while it
		// is attached, Stripe refuses the cancel.
		refused := &stubResponse{status: http.StatusBadRequest, body: stripeErrorBody("invalid_request_error", "")}
		stub.beforeAnswer(createSched, func() {
			stub.routes[getSub] = ok(subscriptionBody("active", arenaPrice, map[string]any{"schedule": scheduleBody(arenaPrice, "")}))
			stub.routes[updateSub] = refused
		})
		stub.beforeAnswer(releaseSched, func() { stub.routes[updateSub] = ok(subscriptionBody("active", arenaPrice, nil)) })
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierArena, entity.FollowPlanTierHall, nil)

		require.Error(t, err)
		assert.Equal(t, []string{updateSub, createSched, updateSub, releaseSched, updateSub}, stub.writes())
		assert.Equal(t, "true", stub.form(t, updateSub, 2).Get("cancel_at_period_end"))
	})

	t.Run("a move a concurrent request scheduled is kept", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:      ok(subscriptionBody("active", arenaPrice, map[string]any{"cancel_at_period_end": true})),
			updateSub:   ok(subscriptionBody("active", arenaPrice, nil)),
			createSched: {status: http.StatusBadRequest, body: stripeErrorBody("invalid_request_error", "")},
		})
		// Another request scheduled the same move first.
		stub.beforeAnswer(createSched, func() {
			stub.routes[getSub] = ok(subscriptionBody("active", arenaPrice, map[string]any{"schedule": scheduleBody(arenaPrice, hallPrice)}))
			stub.routes[updateSub] = &stubResponse{status: http.StatusBadRequest, body: stripeErrorBody("invalid_request_error", "")}
		})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierArena, entity.FollowPlanTierHall, nil)

		require.NoError(t, err, "the move to Hall is in place")
		assert.Equal(t, []string{updateSub, createSched, updateSub}, stub.writes(), "the other request's Schedule is not released")
	})

	t.Run("the end is put back even when the Subscription cannot be re-read", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:      ok(subscriptionBody("active", arenaPrice, map[string]any{"cancel_at_period_end": true})),
			updateSub:   ok(subscriptionBody("active", arenaPrice, nil)),
			createSched: serverError,
		})
		stub.beforeAnswer(createSched, func() { stub.routes[getSub] = serverError })
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierArena, entity.FollowPlanTierHall, nil)

		require.Error(t, err)
		assert.Equal(t, []string{updateSub, createSched, updateSub}, stub.writes(), "the cancel is tried without a re-read")
		assert.Equal(t, "true", stub.form(t, updateSub, 1).Get("cancel_at_period_end"))
	})

	t.Run("a put-back that fails is an error only when the change is not made again", func(t *testing.T) {
		t.Parallel()
		for level, failure := range map[string]*stubResponse{
			"WARN":  {status: http.StatusTooManyRequests, body: stripeErrorBody("invalid_request_error", "rate_limit")},
			"ERROR": {status: http.StatusBadRequest, body: stripeErrorBody("invalid_request_error", "")},
		} {
			stub := newFollowPlanStub(map[string]*stubResponse{
				getSub:      ok(subscriptionBody("active", arenaPrice, map[string]any{"cancel_at_period_end": true})),
				updateSub:   ok(subscriptionBody("active", arenaPrice, nil)),
				createSched: failure,
			})
			stub.beforeAnswer(createSched, func() { stub.routes[updateSub] = serverError })
			var logs bytes.Buffer
			logger, err := logging.New(logging.WithWriter(&logs), logging.WithFormat(logging.FormatJSON))
			require.NoError(t, err)

			err = newFollowPlansWithLogger(t, stub, logger).ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierArena, entity.FollowPlanTierHall, nil)

			require.Error(t, err)
			assert.Contains(t, logs.String(), `"level":"`+level+`","msg":"failed to put back the scheduled end`)
		}
	})

	t.Run("a failed Schedule update releases the new Schedule before putting the end back", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:       ok(subscriptionBody("active", arenaPrice, map[string]any{"cancel_at_period_end": true})),
			updateSub:    ok(subscriptionBody("active", arenaPrice, nil)),
			createSched:  ok(scheduleBody(arenaPrice, "")),
			updateSched:  serverError,
			releaseSched: ok(scheduleBody(arenaPrice, "")),
		})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierArena, entity.FollowPlanTierHall, nil)

		require.Error(t, err)
		assert.Equal(t, []string{updateSub, createSched, updateSched, releaseSched, updateSub}, stub.writes())
		assert.Equal(t, "true", stub.form(t, updateSub, 1).Get("cancel_at_period_end"))
	})

	t.Run("the put-back outlives the request's context", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:       ok(subscriptionBody("active", arenaPrice, map[string]any{"schedule": scheduleBody(arenaPrice, hallPrice)})),
			releaseSched: ok(scheduleBody(arenaPrice, hallPrice)),
			createSched:  ok(scheduleBody(arenaPrice, "")),
			updateSched:  ok(scheduleBody(arenaPrice, hallPrice)),
		})
		ctx, cancel := context.WithCancel(context.Background())
		// The cancel fails because the request's context ends during it.
		stub.beforeAnswer(updateSub, cancel)
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(ctx, "change-1", "sub_1", entity.FollowPlanTierArena, entity.FollowPlanTierLiveHouse, nil)

		require.Error(t, err)
		assert.Equal(t, []string{releaseSched, updateSub, createSched, updateSched}, stub.writes(), "the move to Hall is scheduled again")
	})

	t.Run("moving to LiveHouse needs no Price check", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			"GET /v1/prices/" + hallPrice: serverError,
			getSub:                        ok(subscriptionBody("active", hallPrice, nil)),
			updateSub:                     ok(subscriptionBody("active", hallPrice, map[string]any{"cancel_at_period_end": true})),
		})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierLiveHouse, nil)

		require.NoError(t, err, "a fan can stop paying while the Prices cannot be checked")
	})

	t.Run("a failed end puts the scheduled smaller tier back", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:       ok(subscriptionBody("active", arenaPrice, map[string]any{"schedule": scheduleBody(arenaPrice, hallPrice)})),
			releaseSched: ok(scheduleBody(arenaPrice, hallPrice)),
			updateSub:    serverError,
			createSched:  ok(scheduleBody(arenaPrice, "")),
			updateSched:  ok(scheduleBody(arenaPrice, hallPrice)),
		})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierArena, entity.FollowPlanTierLiveHouse, nil)

		require.Error(t, err)
		assert.Equal(t, []string{releaseSched, updateSub, createSched, updateSched}, stub.writes())
		assert.Equal(t, hallPrice, stub.form(t, updateSched, 0).Get("phases[1][items][0][price]"), "the move to Hall is scheduled again")
	})

	t.Run("a Schedule in its last phase is released before the upgrade", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub:       ok(subscriptionBody("active", hallPrice, map[string]any{"schedule": scheduleBody(hallPrice, "")})),
			releaseSched: ok(scheduleBody(hallPrice, "")),
			updateSub:    updated,
		})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierArena, nil)

		require.NoError(t, err)
		assert.Equal(t, []string{releaseSched, updateSub}, stub.writes())
	})

	// @spec components/entity/follow-plan/change-subscription "Change of an ended subscription"
	t.Run("an ended subscription is NotFound", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{getSub: ok(subscriptionBody("canceled", hallPrice, nil))})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierArena, nil)

		assertCode(t, apperr.ErrNotFound, err)
		assert.Empty(t, stub.writes())
	})

	t.Run("an unknown subscription is NotFound", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub: {status: http.StatusBadRequest, body: stripeErrorBody("invalid_request_error", "resource_missing")},
		})
		plans := newFollowPlans(t, stub)

		err := plans.ChangeSubscription(context.Background(), "change-1", "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierArena, nil)

		assertCode(t, apperr.ErrNotFound, err)
	})

	// @spec components/entity/follow-plan/change-subscription "Provider unreachable during a change"
	t.Run("Provider unreachable", func(t *testing.T) {
		t.Parallel()
		plans, ctx := unreachableFollowPlans(t)

		// A move to LiveHouse checks no Price, so the failure is the
		// subscription read.
		err := plans.ChangeSubscription(ctx, "change-1", "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierLiveHouse, nil)

		assertCode(t, apperr.ErrUnavailable, err)
	})
}

func TestStripeFollowPlanSubscriptions_SetCustomerEmail(t *testing.T) {
	t.Parallel()

	// @spec components/entity/follow-plan/set-customer-email "Address set"
	t.Run("Address set", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(nil)
		plans := newFollowPlans(t, stub)

		require.NoError(t, plans.SetCustomerEmail(context.Background(), "cus_1", "fan@example.com"))

		assert.Equal(t, []string{updateCustomer}, stub.writes())
		assert.Equal(t, "fan@example.com", stub.form(t, updateCustomer, 0).Get("email"))
	})

	// @spec components/entity/follow-plan/set-customer-email "Unknown customer"
	t.Run("Unknown customer", func(t *testing.T) {
		t.Parallel()
		plans := newFollowPlans(t, newFollowPlanStub(nil))

		assertCode(t, apperr.ErrNotFound, plans.SetCustomerEmail(context.Background(), "cus_none", "fan@example.com"))
	})

	// @spec components/entity/follow-plan/set-customer-email "Provider unreachable"
	t.Run("Provider unreachable", func(t *testing.T) {
		t.Parallel()
		plans, ctx := unreachableFollowPlans(t)

		assertCode(t, apperr.ErrUnavailable, plans.SetCustomerEmail(ctx, "cus_1", "fan@example.com"))
	})
}

func TestStripeFollowPlanSubscriptions_EndSubscriptions(t *testing.T) {
	t.Parallel()
	const listSubs = "GET /v1/subscriptions"
	list := func(subs ...map[string]any) *stubResponse {
		data := make([]any, len(subs))
		for i, s := range subs {
			data[i] = s
		}
		return ok(map[string]any{"object": "list", "url": "/v1/subscriptions", "has_more": false, "data": data})
	}
	withID := func(id string, body map[string]any) map[string]any {
		body["id"] = id
		return body
	}

	// @spec components/entity/follow-plan/end-subscriptions "Active subscription"
	// @spec components/entity/follow-plan/end-subscriptions "Address of a deleted account"
	t.Run("Active subscription", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			listSubs:                         list(subscriptionBody("active", arenaPrice, nil)),
			"DELETE /v1/subscriptions/sub_1": ok(subscriptionBody("canceled", arenaPrice, nil)),
		})
		plans := newFollowPlans(t, stub)

		err := plans.EndSubscriptions(context.Background(), "cus_1")

		require.NoError(t, err)
		assert.Equal(t, []string{"DELETE /v1/subscriptions/sub_1", updateCustomer}, stub.writes(), "it ends at once")
		emails, sent := stub.form(t, updateCustomer, 0)["email"]
		assert.True(t, sent, "the address is unset, which Stripe reads from an empty value")
		assert.Equal(t, []string{""}, emails)
		listForm := stub.form(t, listSubs, 0)
		assert.Equal(t, "cus_1", listForm.Get("customer"))
		assert.Equal(t, "all", listForm.Get("status"))
		form := stub.form(t, "DELETE /v1/subscriptions/sub_1", 0)
		assert.Equal(t, "false", form.Get("prorate"), "nothing is refunded")
		assert.Equal(t, "false", form.Get("invoice_now"), "nothing more is charged")
	})

	// @spec components/entity/follow-plan/end-subscriptions "Subscription waiting for payment"
	t.Run("Subscription waiting for payment", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			listSubs: list(
				subscriptionBody("active", arenaPrice, nil),
				withID("sub_2", subscriptionBody("incomplete", hallPrice, nil)),
			),
			"DELETE /v1/subscriptions/sub_1": ok(subscriptionBody("canceled", arenaPrice, nil)),
			"DELETE /v1/subscriptions/sub_2": ok(withID("sub_2", subscriptionBody("incomplete_expired", hallPrice, nil))),
		})
		plans := newFollowPlans(t, stub)

		err := plans.EndSubscriptions(context.Background(), "cus_1")

		require.NoError(t, err)
		assert.Equal(t, []string{"DELETE /v1/subscriptions/sub_1", "DELETE /v1/subscriptions/sub_2", updateCustomer}, stub.writes())
	})

	// @spec components/entity/follow-plan/end-subscriptions "Already ended"
	// @spec components/entity/follow-plan/end-subscriptions "Address when every subscription has already ended"
	t.Run("Already ended", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			listSubs: list(
				subscriptionBody("canceled", arenaPrice, nil),
				withID("sub_2", subscriptionBody("incomplete_expired", hallPrice, nil)),
			),
		})
		plans := newFollowPlans(t, stub)

		err := plans.EndSubscriptions(context.Background(), "cus_1")

		require.NoError(t, err)
		assert.Equal(t, []string{updateCustomer}, stub.writes(), "no subscription changes")
	})

	// @spec components/entity/follow-plan/end-subscriptions "Provider unreachable while removing the address"
	t.Run("Provider unreachable while removing the address", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			listSubs:       list(subscriptionBody("canceled", arenaPrice, nil)),
			updateCustomer: {status: http.StatusBadGateway, body: stripeErrorBody("api_error", "")},
		})
		plans := newFollowPlans(t, stub)

		assertCode(t, apperr.ErrUnavailable, plans.EndSubscriptions(context.Background(), "cus_1"))

		stub.setRoute(updateCustomer, customerUpdated)
		require.NoError(t, plans.EndSubscriptions(context.Background(), "cus_1"))
	})

	t.Run("a customer record deleted at Stripe counts as done", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			listSubs:       list(),
			updateCustomer: {status: http.StatusNotFound, body: stripeErrorBody("invalid_request_error", "resource_missing")},
		})
		plans := newFollowPlans(t, stub)

		require.NoError(t, plans.EndSubscriptions(context.Background(), "cus_1"))
	})

	t.Run("a subscription that ended meanwhile counts as done", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			listSubs:                         list(subscriptionBody("active", arenaPrice, nil)),
			"DELETE /v1/subscriptions/sub_1": {status: http.StatusBadRequest, body: stripeErrorBody("invalid_request_error", "")},
			"GET /v1/subscriptions/sub_1":    ok(subscriptionBody("canceled", arenaPrice, nil)),
		})
		plans := newFollowPlans(t, stub)

		require.NoError(t, plans.EndSubscriptions(context.Background(), "cus_1"))
	})

	t.Run("provider unreachable", func(t *testing.T) {
		t.Parallel()
		plans, ctx := unreachableFollowPlans(t)

		assertCode(t, apperr.ErrUnavailable, plans.EndSubscriptions(ctx, "cus_1"))
	})

	t.Run("a server error is retried", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			listSubs:                         list(subscriptionBody("active", arenaPrice, nil)),
			"DELETE /v1/subscriptions/sub_1": {status: http.StatusBadGateway, body: stripeErrorBody("api_error", "")},
			"GET /v1/subscriptions/sub_1":    {status: http.StatusBadGateway, body: stripeErrorBody("api_error", "")},
		})
		plans := newFollowPlans(t, stub)

		assertCode(t, apperr.ErrUnavailable, plans.EndSubscriptions(context.Background(), "cus_1"))
	})
}

func TestStripeFollowPlanSubscriptions_GetSubscription(t *testing.T) {
	t.Parallel()
	const getSub = "GET /v1/subscriptions/sub_1"
	get := func(t *testing.T, body map[string]any) *entity.FollowPlanSubscription {
		t.Helper()
		plans := newFollowPlans(t, newFollowPlanStub(map[string]*stubResponse{getSub: ok(body)}))
		got, err := plans.GetSubscription(context.Background(), "sub_1")
		require.NoError(t, err)
		return got
	}
	liveHouse, hall := entity.FollowPlanTierLiveHouse, entity.FollowPlanTierHall

	t.Run("Stripe answers with a server error", func(t *testing.T) {
		t.Parallel()
		plans := newFollowPlans(t, newFollowPlanStub(map[string]*stubResponse{
			getSub: {status: http.StatusInternalServerError, body: stripeErrorBody("api_error", "")},
		}))

		_, err := plans.GetSubscription(context.Background(), "sub_1")

		assert.ErrorIs(t, err, apperr.ErrUnavailable, "a read is tried again")
	})

	// @spec components/entity/follow-plan/get-subscription "Paid subscription"
	t.Run("Paid subscription", func(t *testing.T) {
		t.Parallel()
		got := get(t, subscriptionBody("active", arenaPrice, nil))

		assert.Equal(t, &entity.FollowPlanSubscription{
			ProviderSubscriptionID: "sub_1", ProviderCustomerID: "cus_1", UserID: "user-1",
			State: entity.FollowPlanSubscriptionActive, Tier: entity.FollowPlanTierArena, PeriodEndTime: &periodEnd,
		}, got)
	})

	// @spec components/entity/follow-plan/get-subscription "Scheduled to end"
	t.Run("Scheduled to end", func(t *testing.T) {
		t.Parallel()
		got := get(t, subscriptionBody("active", hallPrice, map[string]any{"cancel_at_period_end": true}))

		assert.Equal(t, entity.FollowPlanSubscriptionActive, got.State)
		assert.Equal(t, entity.FollowPlanTierHall, got.Tier)
		assert.Equal(t, &liveHouse, got.NextTier)
	})

	t.Run("scheduled to move to a smaller tier", func(t *testing.T) {
		t.Parallel()
		got := get(t, subscriptionBody("active", arenaPrice, map[string]any{"schedule": scheduleBody(arenaPrice, hallPrice)}))

		assert.Equal(t, entity.FollowPlanTierArena, got.Tier)
		assert.Equal(t, &hall, got.NextTier)
	})

	t.Run("a Schedule in its last phase is no next tier", func(t *testing.T) {
		t.Parallel()
		got := get(t, subscriptionBody("active", hallPrice, map[string]any{"schedule": scheduleBody(hallPrice, "")}))

		assert.Nil(t, got.NextTier)
	})

	// @spec components/entity/follow-plan/get-subscription "Renewal failing"
	t.Run("Renewal failing", func(t *testing.T) {
		t.Parallel()
		got := get(t, subscriptionBody("past_due", hallPrice, nil))

		assert.Equal(t, entity.FollowPlanSubscriptionPaymentFailed, got.State)
		assert.Equal(t, entity.FollowPlanTierHall, got.Tier)
		assert.Equal(t, &periodEnd, got.PeriodEndTime)
	})

	// @spec components/entity/follow-plan/get-subscription "Not yet paid"
	t.Run("Not yet paid", func(t *testing.T) {
		t.Parallel()
		for _, status := range []string{"incomplete", "incomplete_expired"} {
			got := get(t, subscriptionBody(status, hallPrice, nil))

			assert.Equal(t, entity.FollowPlanSubscriptionPending, got.State, status)
			assert.Equal(t, "user-1", got.UserID)
			assert.Equal(t, "cus_1", got.ProviderCustomerID)
		}
	})

	// @spec components/entity/follow-plan/get-subscription "Ended"
	t.Run("Ended", func(t *testing.T) {
		t.Parallel()
		got := get(t, subscriptionBody("canceled", hallPrice, nil))

		assert.Equal(t, entity.FollowPlanSubscriptionEnded, got.State)
	})

	t.Run("unknown subscription", func(t *testing.T) {
		t.Parallel()
		plans := newFollowPlans(t, newFollowPlanStub(map[string]*stubResponse{
			getSub: {status: http.StatusBadRequest, body: stripeErrorBody("invalid_request_error", "resource_missing")},
		}))

		_, err := plans.GetSubscription(context.Background(), "sub_1")

		assertCode(t, apperr.ErrNotFound, err)
	})

	// @spec components/entity/follow-plan/get-subscription "Subscription on a replaced price"
	t.Run("a subscription on a replaced Price keeps its tier", func(t *testing.T) {
		t.Parallel()
		body := subscriptionBody("active", "price_old_hall", nil)
		item := body["items"].(map[string]any)["data"].([]any)[0].(map[string]any)
		item["price"] = map[string]any{"id": "price_old_hall", "object": "price", "metadata": map[string]any{"follow_plan_tier": "hall"}}
		plans := newFollowPlans(t, newFollowPlanStub(map[string]*stubResponse{getSub: ok(body)}))

		got, err := plans.GetSubscription(context.Background(), "sub_1")

		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierHall, got.Tier)
	})

	t.Run("a scheduled move to a replaced Price keeps its tier", func(t *testing.T) {
		t.Parallel()
		schedule := scheduleBody(arenaPrice, "price_old_hall")
		phases := schedule["phases"].([]any)
		next := phases[1].(map[string]any)["items"].([]any)[0].(map[string]any)
		next["price"] = map[string]any{"id": "price_old_hall", "object": "price", "metadata": map[string]any{"follow_plan_tier": "hall"}}
		stub := newFollowPlanStub(map[string]*stubResponse{
			getSub: ok(subscriptionBody("active", arenaPrice, map[string]any{"schedule": schedule})),
		})
		plans := newFollowPlans(t, stub)

		got, err := plans.GetSubscription(context.Background(), "sub_1")

		require.NoError(t, err)
		require.NotNil(t, got.NextTier)
		assert.Equal(t, entity.FollowPlanTierHall, *got.NextTier)
		assert.Equal(t, "schedule.phases.items.price", stub.form(t, getSub, 0).Get("expand[1]"))
	})

	// @spec components/entity/follow-plan/get-subscription "Not a follow plan subscription"
	notPlan := []struct {
		name string
		body map[string]any
	}{
		{name: "a subscription that names no fan is NotFound", body: subscriptionBody("active", hallPrice, map[string]any{"metadata": map[string]any{}})},
		{name: "a pending subscription that names no fan is NotFound", body: subscriptionBody("incomplete", hallPrice, map[string]any{"metadata": map[string]any{"user_id": ""}})},
		{name: "a paid subscription whose Price is no tier's is NotFound", body: subscriptionBody("active", "price_other", nil)},
		{name: "a failing subscription whose Price is no tier's is NotFound", body: subscriptionBody("past_due", "price_other", nil)},
	}
	for _, tt := range notPlan {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			plans := newFollowPlans(t, newFollowPlanStub(map[string]*stubResponse{getSub: ok(tt.body)}))

			_, err := plans.GetSubscription(context.Background(), "sub_1")

			assertCode(t, apperr.ErrNotFound, err)
		})
	}
}

func TestStripeFollowPlanSubscriptions_GetSubscription_WaitingUpgrade(t *testing.T) {
	t.Parallel()
	const getSub = "GET /v1/subscriptions/sub_1"

	// @spec components/entity/follow-plan/get-subscription "Upgrade waiting for payment"
	t.Run("Upgrade waiting for payment", func(t *testing.T) {
		t.Parallel()
		plans := newFollowPlans(t, newFollowPlanStub(map[string]*stubResponse{getSub: ok(waitingUpgradeBody(nil))}))

		got, err := plans.GetSubscription(context.Background(), "sub_1")

		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanSubscriptionActive, got.State)
		assert.Equal(t, entity.FollowPlanTierHall, got.Tier)
		assert.Equal(t, "pi_1_secret_x", got.PaymentConfirmationSecret)
	})

	// @spec components/entity/follow-plan/get-subscription "First payment waiting"
	t.Run("First payment waiting", func(t *testing.T) {
		t.Parallel()
		body := subscriptionBody("incomplete", hallPrice, map[string]any{"latest_invoice": invoiceWithSecret("open")})
		plans := newFollowPlans(t, newFollowPlanStub(map[string]*stubResponse{getSub: ok(body)}))

		got, err := plans.GetSubscription(context.Background(), "sub_1")

		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanSubscriptionPending, got.State)
		assert.Equal(t, "pi_1_secret_x", got.PaymentConfirmationSecret)
	})

	// @spec components/entity/follow-plan/get-subscription "First payment lapsed"
	t.Run("First payment lapsed", func(t *testing.T) {
		t.Parallel()
		body := subscriptionBody("incomplete_expired", hallPrice, map[string]any{"latest_invoice": invoiceWithSecret("void")})
		plans := newFollowPlans(t, newFollowPlanStub(map[string]*stubResponse{getSub: ok(body)}))

		got, err := plans.GetSubscription(context.Background(), "sub_1")

		require.NoError(t, err)
		assert.Empty(t, got.PaymentConfirmationSecret)
	})

	// @spec components/entity/follow-plan/get-subscription "Upgrade paid"
	t.Run("Upgrade paid", func(t *testing.T) {
		t.Parallel()
		// Stripe still returns the secret of the paid invoice.
		paid := subscriptionBody("active", arenaPrice, map[string]any{"latest_invoice": invoiceWithSecret("paid")})
		plans := newFollowPlans(t, newFollowPlanStub(map[string]*stubResponse{getSub: ok(paid)}))

		got, err := plans.GetSubscription(context.Background(), "sub_1")

		require.NoError(t, err)
		assert.Equal(t, entity.FollowPlanTierArena, got.Tier)
		assert.Empty(t, got.PaymentConfirmationSecret)
	})
}

func TestStripeFollowPlanSubscriptions_GetSubscriptionIDByPayment(t *testing.T) {
	t.Parallel()
	const list = "GET /v1/invoice_payments"
	payments := func(parents ...any) *stubResponse {
		data := []any{}
		for _, parent := range parents {
			data = append(data, map[string]any{"id": "inpay_1", "object": "invoice_payment", "invoice": map[string]any{"id": "in_1", "object": "invoice", "parent": parent}})
		}
		return ok(map[string]any{"object": "list", "url": "/v1/invoice_payments", "has_more": false, "data": data})
	}
	subscription := func(metadata map[string]any) map[string]any {
		return map[string]any{"type": "subscription_details", "subscription_details": map[string]any{"subscription": "sub_1", "metadata": metadata}}
	}

	tests := []struct {
		name string
		resp *stubResponse
		want string
		err  error
	}{
		// @spec components/entity/follow-plan/get-subscription-id-by-payment "Payment of a renewal"
		{"Payment of a renewal", payments(subscription(map[string]any{"user_id": "user-1"})), "sub_1", nil},
		// @spec components/entity/follow-plan/get-subscription-id-by-payment "Payment of a ticket"
		{"Payment of a ticket", payments(), "", apperr.ErrNotFound},
		{"an invoice of no subscription", payments(nil), "", apperr.ErrNotFound},
		{"a subscription that names no fan", payments(subscription(nil)), "", apperr.ErrNotFound},
		{"Stripe answers with a server error", &stubResponse{status: http.StatusInternalServerError, body: stripeErrorBody("api_error", "")}, "", apperr.ErrUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			plans := newFollowPlans(t, newFollowPlanStub(map[string]*stubResponse{list: tt.resp}))

			got, err := plans.GetSubscriptionIDByPayment(context.Background(), "pi_1")

			assert.ErrorIs(t, err, tt.err)
			assert.Equal(t, tt.want, got)
		})
	}

	// @spec components/entity/follow-plan/get-subscription-id-by-payment "Provider unreachable"
	t.Run("Provider unreachable", func(t *testing.T) {
		t.Parallel()
		plans, ctx := unreachableFollowPlans(t)

		_, err := plans.GetSubscriptionIDByPayment(ctx, "pi_1")

		assertCode(t, apperr.ErrUnavailable, err)
	})
}

func TestStripeFollowPlanSubscriptions_CreateBillingPageLink(t *testing.T) {
	t.Parallel()
	const createSession = "POST /v1/billing_portal/sessions"

	// @spec components/entity/follow-plan/create-billing-page-link "Paying fan"
	t.Run("Paying fan", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			createSession: ok(map[string]any{"id": "bps_1", "object": "billing_portal.session", "url": "https://billing.stripe.com/p/session/bps_1"}),
		})
		plans := newFollowPlans(t, stub)

		got, err := plans.CreateBillingPageLink(context.Background(), "cus_1", "https://liverty-music.app/settings/plan")

		require.NoError(t, err)
		assert.Equal(t, "https://billing.stripe.com/p/session/bps_1", got)
		form := stub.form(t, createSession, 0)
		assert.Equal(t, "cus_1", form.Get("customer"))
		assert.Equal(t, "https://liverty-music.app/settings/plan", form.Get("return_url"))
		assert.Equal(t, portalID, form.Get("configuration"), "the configuration that cannot change or end the plan")
	})

	// @spec components/entity/follow-plan/create-billing-page-link "Unknown customer"
	t.Run("Unknown customer", func(t *testing.T) {
		t.Parallel()
		stub := newFollowPlanStub(map[string]*stubResponse{
			createSession: {status: http.StatusBadRequest, body: stripeErrorBody("invalid_request_error", "resource_missing")},
		})
		plans := newFollowPlans(t, stub)

		_, err := plans.CreateBillingPageLink(context.Background(), "cus_unknown", "https://liverty-music.app/settings/plan")

		assertCode(t, apperr.ErrNotFound, err)
	})
}

func TestNoopFollowPlanSubscriptions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	noop := payment.NewNoopFollowPlanSubscriptions(mustLogger(t))

	_, err := noop.StartSubscription(ctx, "user-1", entity.FollowPlanTierHall, nil)
	assertCode(t, apperr.ErrUnavailable, err)
	assertCode(t, apperr.ErrUnavailable, noop.ChangeSubscription(ctx, "change-1", "sub_1", entity.FollowPlanTierHall, entity.FollowPlanTierArena, nil))
	assertCode(t, apperr.ErrUnavailable, noop.EndSubscriptions(ctx, "cus_1"))
	assertCode(t, apperr.ErrUnavailable, noop.SetCustomerEmail(ctx, "cus_1", "fan@example.com"))
	_, err = noop.GetSubscription(ctx, "sub_1")
	assertCode(t, apperr.ErrUnavailable, err)
	_, err = noop.GetSubscriptionIDByPayment(ctx, "pi_1")
	assertCode(t, apperr.ErrUnavailable, err)
	_, err = noop.CreateBillingPageLink(ctx, "cus_1", "https://liverty-music.app/settings/plan")
	assertCode(t, apperr.ErrUnavailable, err)
}

// subscriptionList is a one-page list of the given Subscriptions.
func subscriptionList(subs ...map[string]any) *stubResponse {
	data := make([]any, len(subs))
	for i, sub := range subs {
		data[i] = sub
	}
	return ok(map[string]any{"object": "list", "url": "/v1/subscriptions", "has_more": false, "data": data})
}

// withSubscriptionID sets the id of a Subscription body.
func withSubscriptionID(id string, body map[string]any) map[string]any {
	body["id"] = id
	return body
}
