package main

import (
	"context"
	"crypto/sha256"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/payment"
	"github.com/liverty-music/backend/internal/infrastructure/server"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/testutil/stripesandbox"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	stripe "github.com/stripe/stripe-go/v87"
)

// Stripe's test evidence values: in test mode a dispute closes with the outcome
// the submitted text names.
const (
	winningEvidence         = "winning_evidence"
	escalateInquiryEvidence = "escalate_inquiry_evidence"
)

// releaseWait covers one run of the release sweep, scheduled every 5 minutes,
// and the release it starts.
const releaseWait = 7 * time.Minute

// TestWorker_StripeDisputes_Integration runs the workflow worker as it is
// deployed, against a database of its own and the Stripe test API: Stripe opens
// disputes on charges made with its dispute test cards, the test starts the
// workflows the webhook would start, and checks the Dispute, the Order and the
// Settlement they leave.
//
// A fraud claim on a payment the cardholder authenticated with 3D Secure is not
// covered: no server call can complete the authentication.
//
// Opt-in: set STRIPE_INTEGRATION_TEST=1 and STRIPE_SECRET_KEY=sk_test_… of a
// sandbox that has a connected account able to receive transfers, which the
// settlement suites of internal/infrastructure/payment provision.
func TestWorker_StripeDisputes_Integration(t *testing.T) {
	key := os.Getenv("STRIPE_SECRET_KEY")
	if os.Getenv("STRIPE_INTEGRATION_TEST") != "1" ||
		(!strings.HasPrefix(key, "sk_test_") && !strings.HasPrefix(key, "rk_test_")) {
		t.Skip("opt-in: set STRIPE_INTEGRATION_TEST=1 and a test-mode STRIPE_SECRET_KEY to run")
	}
	e := newDisputeE2E(t, key)

	t.Run("a contested chargeback holds the payout", func(t *testing.T) {
		t.Parallel()
		p := e.purchase(t, "pm_card_createDisputeProductNotReceived", admitted)
		id := e.disputes(t, p, 1)[0]

		e.respond(t, p, id, false)

		e.eventually(t, time.Minute, func(c *assert.CollectT) {
			d := e.dispute(c, id)
			assert.Equal(c, entity.DisputeStatusContested, d.status)
		})
		assert.NotContains(t, []stripe.DisputeStatus{stripe.DisputeStatusNeedsResponse}, e.stripeDispute(t, id).Status)
		assert.Equal(t, entity.OrderStatusPaid, e.orderStatus(t, p))
		assert.Equal(t, entity.SettlementStatusHeld, e.settlementStatus(t, p))
	})

	t.Run("a won chargeback is paid out afterwards", func(t *testing.T) {
		t.Parallel()
		p := e.purchase(t, "pm_card_createDisputeProductNotReceived", admitted)
		id := e.disputes(t, p, 1)[0]
		e.submitTestEvidence(t, id, winningEvidence)
		e.eventually(t, time.Minute, func(c *assert.CollectT) {
			assert.Equal(c, stripe.DisputeStatusWon, e.stripeDispute(c, id).Status)
		})

		e.respond(t, p, id, false)
		e.settle(t, p, id, usecase.DisputeOutcomeWon)
		e.eventually(t, time.Minute, func(c *assert.CollectT) {
			assert.Equal(c, entity.DisputeStatusWon, e.dispute(c, id).status)
		})
		// The release buffer passes only now, with the won Dispute stored.
		e.holdEventDaysAgo(t, p, 9)

		e.eventually(t, releaseWait, func(c *assert.CollectT) {
			assert.Equal(c, entity.DisputeStatusWon, e.dispute(c, id).status)
			assert.Equal(c, entity.SettlementStatusReleased, e.settlementStatus(c, p))
		})
		assert.Equal(t, entity.OrderStatusPaid, e.orderStatus(t, p))
	})

	t.Run("a fraud claim on an unauthenticated payment is accepted", func(t *testing.T) {
		t.Parallel()
		p := e.purchase(t, "pm_card_createDispute", admitted)
		id := e.disputes(t, p, 1)[0]

		e.respond(t, p, id, false)

		e.eventually(t, 2*time.Minute, func(c *assert.CollectT) {
			d := e.dispute(c, id)
			assert.Equal(c, entity.DisputeStatusAccepted, d.status)
			assert.True(c, d.settled)
			assert.Equal(c, entity.OrderStatusRefunded, e.orderStatus(c, p))
			assert.Equal(c, entity.RefundReasonDispute, e.refundReason(c, p))
			assert.Equal(c, entity.SettlementStatusReversed, e.settlementStatus(c, p))
		})
		assert.Equal(t, stripe.DisputeStatusLost, e.stripeDispute(t, id).Status)
	})

	// The steps of the runbook's "A dispute to review" (cloud-provisioning
	// docs/runbooks/workflow-needs-admin.md).
	t.Run("a dispute to review is answered by an admin", func(t *testing.T) {
		t.Parallel()
		p := e.purchase(t, "pm_card_createDisputeProductNotReceived", nobodyAdmitted)
		id := e.disputes(t, p, 1)[0]

		e.respond(t, p, id, false)

		var review string
		e.eventually(t, time.Minute, func(c *assert.CollectT) {
			var status string
			err := e.db.QueryRow(context.Background(),
				`SELECT workflow_uuid, status FROM dbos.workflow_status WHERE workflow_uuid LIKE $1`,
				"dispute-review:"+id+":%").Scan(&review, &status)
			require.NoError(c, err)
			assert.Equal(c, "ERROR", status)
		})
		assert.Equal(t, entity.DisputeStatusOpen, e.dispute(t, id).status)

		// The admin concedes the chargeback with the provider, which settles
		// it when it closes, and deletes the workflow.
		_, err := e.stripe.V1Disputes.Close(context.Background(), id, &stripe.DisputeCloseParams{})
		require.NoError(t, err)
		e.settle(t, p, id, usecase.DisputeOutcomeLost)
		e.eventually(t, 2*time.Minute, func(c *assert.CollectT) {
			assert.Equal(c, entity.DisputeStatusLost, e.dispute(c, id).status)
			assert.Equal(c, entity.OrderStatusRefunded, e.orderStatus(c, p))
			assert.Equal(c, entity.SettlementStatusReversed, e.settlementStatus(c, p))
		})
		require.NoError(t, e.workflows.Delete(context.Background(), review))
	})

	// Stripe's inquiry card claims fraud, which on an unauthenticated payment
	// the platform accepts, by refunding the inquiry.
	t.Run("an inquiry is recorded as one and accepted with a refund", func(t *testing.T) {
		t.Parallel()
		p := e.purchase(t, "pm_card_createDisputeInquiry", admitted)
		id := e.disputes(t, p, 1)[0]

		e.respond(t, p, id, false)

		e.eventually(t, 2*time.Minute, func(c *assert.CollectT) {
			d := e.dispute(c, id)
			assert.True(c, d.inquiry)
			assert.Equal(c, entity.DisputeStatusAccepted, d.status)
			assert.True(c, d.settled)
			assert.Equal(c, entity.OrderStatusRefunded, e.orderStatus(c, p))
			assert.Equal(c, entity.SettlementStatusReversed, e.settlementStatus(c, p))
		})
		refunds := e.stripe.V1Refunds.List(context.Background(), &stripe.RefundListParams{PaymentIntent: stripe.String(p.paymentID)})
		var refunded int64
		for r, err := range refunds.All(context.Background()) {
			require.NoError(t, err)
			refunded += r.Amount
		}
		assert.Equal(t, int64(5000), refunded)
	})

	// Stripe does not document whether an escalation is the same dispute or a
	// new one (design Risks), so the test records which. The inquiry is only
	// synced, as the first step of its answer does, so that it is still open
	// when it escalates.
	t.Run("an escalated inquiry is answered as a chargeback", func(t *testing.T) {
		t.Parallel()
		p := e.purchase(t, "pm_card_createDisputeInquiry", admitted)
		id := e.disputes(t, p, 1)[0]
		stored, _, err := e.store.Sync(context.Background(), p.orderID, id)
		require.NoError(t, err)
		require.True(t, stored.Inquiry)
		e.submitTestEvidence(t, id, escalateInquiryEvidence)

		var chargeback string
		e.eventually(t, 2*time.Minute, func(c *assert.CollectT) {
			for _, d := range e.listDisputes(c, p) {
				if !strings.HasPrefix(string(d.Status), "warning_") {
					chargeback = d.ID
				}
			}
			assert.NotEmpty(c, chargeback)
		})
		same := chargeback == id
		t.Logf("escalation of inquiry %s arrived as dispute %s (same object: %t)", id, chargeback, same)

		// The webhook starts the escalation run for the same dispute, and the
		// opening run for a new one.
		e.respond(t, p, chargeback, same)

		e.eventually(t, 2*time.Minute, func(c *assert.CollectT) {
			d := e.dispute(c, chargeback)
			assert.False(c, d.inquiry)
			assert.Equal(c, entity.DisputeStatusAccepted, d.status)
			assert.True(c, d.settled)
			assert.Equal(c, entity.OrderStatusRefunded, e.orderStatus(c, p))
		})
		assert.Equal(t, stripe.DisputeStatusLost, e.stripeDispute(t, chargeback).Status)
	})

	// An admin who refunds an inquiry in the Stripe Dashboard closes it as if
	// it were won; the platform has to see the refund. The inquiry is only
	// synced, so that no answer refunds it first.
	t.Run("an inquiry refunded outside the platform is accepted when it closes", func(t *testing.T) {
		t.Parallel()
		p := e.purchase(t, "pm_card_createDisputeInquiry", admitted)
		id := e.disputes(t, p, 1)[0]
		_, _, err := e.store.Sync(context.Background(), p.orderID, id)
		require.NoError(t, err)

		_, err = e.stripe.V1Refunds.Create(context.Background(), &stripe.RefundCreateParams{PaymentIntent: stripe.String(p.paymentID)})
		require.NoError(t, err)
		e.eventually(t, 2*time.Minute, func(c *assert.CollectT) {
			assert.Equal(c, stripe.DisputeStatusWarningClosed, e.stripeDispute(c, id).Status)
		})
		e.settle(t, p, id, usecase.DisputeOutcomeWon)

		e.eventually(t, 2*time.Minute, func(c *assert.CollectT) {
			d := e.dispute(c, id)
			assert.Equal(c, entity.DisputeStatusAccepted, d.status)
			assert.True(c, d.settled)
			assert.Equal(c, entity.OrderStatusRefunded, e.orderStatus(c, p))
			assert.Equal(c, entity.SettlementStatusReversed, e.settlementStatus(c, p))
		})
	})

	t.Run("two disputes on one payment are each handled", func(t *testing.T) {
		t.Parallel()
		p := e.purchase(t, "pm_card_createMultipleDisputes", admitted)
		ids := e.disputes(t, p, 2)

		for _, id := range ids {
			e.respond(t, p, id, false)
		}

		e.eventually(t, 3*time.Minute, func(c *assert.CollectT) {
			for _, id := range ids {
				d := e.dispute(c, id)
				assert.NotEqual(c, entity.DisputeStatusOpen, d.status, id)
				if d.status == entity.DisputeStatusAccepted || d.status == entity.DisputeStatusLost {
					assert.True(c, d.settled, id)
				}
			}
		})
		for _, id := range ids {
			d, s := e.dispute(t, id), e.stripeDispute(t, id)
			t.Logf("dispute %s: reason %s, amount %d, provider status %s, status %s", id, s.Reason, s.Amount, s.Status, d.status)
		}
		t.Logf("order %s, settlement %s", e.orderStatus(t, p), e.settlementStatus(t, p))
	})
}

// disputeE2E is the running worker with the clients the test drives it with.
type disputeE2E struct {
	key       string
	stripe    *stripe.Client
	db        *pgxpool.Pool
	workflows interface {
		usecase.WorkflowStarter
		Delete(ctx context.Context, id string) error
	}
	uc     usecase.DisputeUseCase
	payee  string
	logger *logging.Logger
	// store is the Dispute's repository, for a sync without an answer.
	store entity.DisputeRepository
}

func newDisputeE2E(t *testing.T, key string) *disputeE2E {
	t.Helper()
	ctx := context.Background()
	database := setupScratchDatabase(t)
	t.Setenv("ENVIRONMENT", "local")
	t.Setenv("DATABASE_HOST", "127.0.0.1")
	t.Setenv("DATABASE_PORT", strconv.Itoa(testutil.DatabasePort()))
	t.Setenv("DATABASE_NAME", database)
	t.Setenv("DATABASE_USER", "test-user")
	t.Setenv("LOGGING_LEVEL", "info")
	t.Setenv("STRIPE_SECRET_KEY", key)
	// The worker checks the follow plans' Prices when it starts.
	prices, billingPortal := stripesandbox.ProvisionFollowPlan(t, stripe.NewClient(key))
	t.Setenv("STRIPE_FOLLOW_PLAN_HALL_PRICE_ID", prices.Hall)
	t.Setenv("STRIPE_FOLLOW_PLAN_ARENA_PRICE_ID", prices.Arena)
	t.Setenv("STRIPE_FOLLOW_PLAN_BILLING_PORTAL_CONFIGURATION_ID", billingPortal)

	logger, err := logging.New(logging.WithWriter(io.Discard))
	require.NoError(t, err)
	health := server.NewHealthServer("127.0.0.1:0")
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- run(runCtx, logger, health, di.InitializeWorkerApp) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})
	ready := time.After(90 * time.Second)
	for probe(health, "/readyz") != 200 {
		select {
		case err := <-done:
			done <- err // the cleanup reads it too
			require.FailNow(t, "the worker stopped before it was ready", "%v", err)
		case <-ready:
			require.FailNow(t, "the worker was not ready within 90 seconds")
		case <-time.After(200 * time.Millisecond):
		}
	}

	workflows, _, err := di.InitializeWorkflowAdmin(ctx)
	require.NoError(t, err)
	db, err := pgxpool.New(ctx, testutil.TestDatabase{Port: testutil.DatabasePort(), Name: database}.URL("app"))
	require.NoError(t, err)
	t.Cleanup(db.Close)

	appDB, err := rdb.New(ctx, config.DatabaseConfig{
		Host: "127.0.0.1", Port: testutil.DatabasePort(), Name: database, User: "test-user",
		SSLMode: "disable", Schema: "app", MaxOpenConns: 2, MaxIdleConns: 1, ConnMaxLifetime: 1800,
		MaxConnIdleTime: 600, HealthCheckPeriod: 60,
	}, true, logger)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, appDB.Close()) })

	e := &disputeE2E{store: rdb.NewDisputeRepository(appDB, payment.NewStripeDisputes(key, logger)), key: key, stripe: stripe.NewClient(key), db: db, workflows: workflows, logger: logger}
	e.uc = usecase.NewDisputeUseCase(usecase.DisputeDeps{Workflows: workflows, Clock: time.Now, Logger: logger})
	for account, err := range e.stripe.V1Accounts.List(ctx, &stripe.AccountListParams{}).All(ctx) {
		require.NoError(t, err)
		if account.Capabilities != nil && account.Capabilities.Transfers == stripe.AccountCapabilityStatusActive {
			e.payee = account.ID
			break
		}
	}
	require.NotEmpty(t, e.payee, "the sandbox needs a connected account able to receive transfers")
	return e
}

type attendance bool

const (
	admitted       attendance = true
	nobodyAdmitted attendance = false
)

type e2ePurchase struct {
	orderID   entity.OrderID
	paymentID string
}

// purchase charges the card and stores the Paid Order it pays for, with its
// Ticket and Held Settlement, on an Event held 3 days ago: past its
// cancellation limit, so evidence is due at once, and inside its release
// buffer, so the sweep leaves the Settlement alone while Stripe opens the
// dispute.
func (e *disputeE2E) purchase(t *testing.T, paymentMethod string, who attendance) e2ePurchase {
	t.Helper()
	ctx := context.Background()
	const amount, net int64 = 5000, 4500
	orderID, userID, stockID, eventID := entity.NewID(), entity.NewID(), entity.NewID(), entity.NewID()

	authorizations := payment.NewStripeCardAuthorizationProvider(e.key, payment.CheckoutCardAuthorizationPolicy, e.logger)
	opened, err := authorizations.Create(ctx, entity.CardAuthorizationPurchase{
		Purpose: entity.CardAuthorizationPurposeCheckout, CheckoutID: entity.CheckoutID(entity.NewID()),
		UserID: entity.UserID(userID), TicketStockID: entity.TicketStockID(stockID), EventID: eventID, TicketCount: 1,
	}, amount)
	require.NoError(t, err)
	// A server cannot complete the 3D Secure the authorization asks for.
	_, err = e.stripe.V1PaymentIntents.Confirm(ctx, opened.ProviderID, &stripe.PaymentIntentConfirmParams{
		PaymentMethod: stripe.String(paymentMethod),
		PaymentMethodOptions: &stripe.PaymentIntentPaymentMethodOptionsParams{
			Card: &stripe.PaymentIntentPaymentMethodOptionsCardParams{RequestThreeDSecure: stripe.String("automatic")},
		},
	})
	require.NoError(t, err)
	require.NoError(t, authorizations.Capture(ctx, opened.ProviderID))

	organizerID, venueID, seriesID, seatTypeID := entity.NewID(), entity.NewID(), entity.NewID(), entity.NewID()
	authorizationID, ticketID, settlementID := entity.NewID(), entity.NewID(), entity.NewID()
	held := time.Now().AddDate(0, 0, -3)
	exec := func(query string, args ...any) {
		_, err := e.db.Exec(ctx, query, args...)
		require.NoError(t, err, query)
	}
	exec(`INSERT INTO users (id, provider_user_id, name, email, preferred_language) VALUES ($1, $2, 'Test Fan', $3, 'ja')`,
		userID, "e2e-"+userID, "fan-"+userID+"@example.com")
	exec(`INSERT INTO organizers (id, name, owner_email, status, short_name) VALUES ($1, 'E2E Organizer', 'owner@example.com', $2, $3)`,
		organizerID, int16(entity.OrganizerStatusActive), "e2e-"+organizerID[len(organizerID)-12:])
	exec(`INSERT INTO payout_accounts (organizer_id, provider_account_id, status) VALUES ($1, $2, $3)`,
		organizerID, e.payee, int16(entity.PayoutOnboardingStatusActive))
	exec(`INSERT INTO venues (id, name, admin_area, time_zone) VALUES ($1, 'E2E Hall', 'JP-13', 'Asia/Tokyo')`, venueID)
	exec(`INSERT INTO series (id, title, type, organizer_id, visibility) VALUES ($1, 'E2E concert', 'SINGLE', $2, 'PUBLIC')`,
		seriesID, organizerID)
	exec(`INSERT INTO events (id, series_id, venue_id, local_event_date, local_start_time, publish_state, per_account_limit)
		VALUES ($1, $2, $3, $4, '18:00', 'PUBLISHED', 4)`, eventID, seriesID, venueID, held.Format(time.DateOnly))
	exec(`INSERT INTO seat_types (id, series_id, name, price) VALUES ($1, $2, 'S', $3)`, seatTypeID, seriesID, amount)
	exec(`INSERT INTO ticket_stocks (id, event_id, seat_type_id, quantity) VALUES ($1, $2, $3, 10)`, stockID, eventID, seatTypeID)
	exec(`INSERT INTO card_authorizations (id, provider_card_authorization_id) VALUES ($1, $2)`, authorizationID, opened.ProviderID)
	exec(`INSERT INTO orders (id, user_id, provider, provider_payment_id, status, amount, currency, pay_time, ticket_stock_id, ticket_count, card_authorization_id)
		VALUES ($1, $2, $3, $4, $5, $6, 'JPY', $7, $8, 1, $9)`,
		orderID, userID, int16(entity.PaymentProviderStripe), opened.ProviderID, int16(entity.OrderStatusPaid), amount,
		held.AddDate(0, 0, -1), stockID, authorizationID)
	exec(`INSERT INTO tickets (id, order_id, user_id, event_id, status, issue_time) VALUES ($1, $2, $3, $4, $5, $6)`,
		ticketID, orderID, userID, eventID, int16(entity.TicketStatusIssued), held.AddDate(0, 0, -1))
	exec(`INSERT INTO settlements (id, order_id, organizer_id, event_id, status, create_time) VALUES ($1, $2, $3, $4, $5, $6)`,
		settlementID, orderID, organizerID, eventID, int16(entity.SettlementStatusHeld), held.AddDate(0, 0, -1))
	exec(`INSERT INTO settlement_splits (settlement_id, payee_organizer_id, amount) VALUES ($1, $2, $3)`, settlementID, organizerID, net)
	p := e2ePurchase{orderID: entity.OrderID(orderID), paymentID: opened.ProviderID}
	if who == admitted {
		e.admit(t, p)
	}
	return p
}

// admit admits the Order's Ticket at its Event's entrance.
func (e *disputeE2E) admit(t *testing.T, p e2ePurchase) {
	t.Helper()
	ctx := context.Background()
	scannerID := entity.NewID()
	tokenHash := sha256.Sum256([]byte(scannerID))
	publicKey := append([]byte{4}, make([]byte, 64)...)
	var ticketID, eventID string
	require.NoError(t, e.db.QueryRow(ctx, `SELECT id, event_id FROM tickets WHERE order_id = $1`, string(p.orderID)).Scan(&ticketID, &eventID))
	_, err := e.db.Exec(ctx, `INSERT INTO scanners (id, event_id, number, link_token_hash, bound_public_key, status, bind_time) VALUES ($1, $2, 1, $3, $4, $5, now())`,
		scannerID, eventID, tokenHash[:], publicKey, int16(entity.ScannerStatusInUse))
	require.NoError(t, err)
	_, err = e.db.Exec(ctx, `UPDATE tickets SET admit_time = now() WHERE id = $1`, ticketID)
	require.NoError(t, err)
	_, err = e.db.Exec(ctx, `INSERT INTO admissions (ticket_id, event_id, scanner_id, admit_time) VALUES ($1, $2, $3, now())`,
		ticketID, eventID, scannerID)
	require.NoError(t, err)
}

// holdEventDaysAgo moves the Order's Event to the day that many days ago.
func (e *disputeE2E) holdEventDaysAgo(t *testing.T, p e2ePurchase, days int) {
	t.Helper()
	_, err := e.db.Exec(context.Background(),
		`UPDATE events SET local_event_date = $2 WHERE id = (SELECT event_id FROM tickets WHERE order_id = $1)`,
		string(p.orderID), time.Now().AddDate(0, 0, -days).Format(time.DateOnly))
	require.NoError(t, err)
}

func (e *disputeE2E) listDisputes(t require.TestingT, p e2ePurchase) []*stripe.Dispute {
	ctx := context.Background()
	var out []*stripe.Dispute
	list := &stripe.DisputeListParams{PaymentIntent: stripe.String(p.paymentID)}
	for d, err := range e.stripe.V1Disputes.List(ctx, list).All(ctx) {
		require.NoError(t, err)
		out = append(out, d)
	}
	return out
}

// disputes waits for Stripe to open n disputes on the payment.
func (e *disputeE2E) disputes(t *testing.T, p e2ePurchase, n int) []string {
	t.Helper()
	var ids []string
	e.eventually(t, 2*time.Minute, func(c *assert.CollectT) {
		ids = nil
		for _, d := range e.listDisputes(c, p) {
			ids = append(ids, d.ID)
		}
		assert.Len(c, ids, n)
	})
	return ids
}

func (e *disputeE2E) stripeDispute(t require.TestingT, id string) *stripe.Dispute {
	d, err := e.stripe.V1Disputes.Retrieve(context.Background(), id, &stripe.DisputeRetrieveParams{})
	require.NoError(t, err)
	return d
}

func (e *disputeE2E) submitTestEvidence(t *testing.T, id, value string) {
	t.Helper()
	_, err := e.stripe.V1Disputes.Update(context.Background(), id, &stripe.DisputeUpdateParams{
		Evidence: &stripe.DisputeUpdateEvidenceParams{UncategorizedText: stripe.String(value)},
		Submit:   new(true),
	})
	require.NoError(t, err)
}

// respond starts the answer the webhook starts for an opened or escalated
// dispute.
func (e *disputeE2E) respond(t *testing.T, p e2ePurchase, id string, escalation bool) {
	t.Helper()
	require.NoError(t, e.uc.StartRespond(context.Background(),
		usecase.RespondDisputeRequest{OrderID: p.orderID, ProviderDisputeID: id, Escalation: escalation}, nil))
}

// settle starts the settlement the webhook starts for a closed dispute.
func (e *disputeE2E) settle(t *testing.T, p e2ePurchase, id string, outcome usecase.DisputeOutcome) {
	t.Helper()
	require.NoError(t, e.uc.StartSettle(context.Background(),
		usecase.SettleDisputeRequest{OrderID: p.orderID, ProviderDisputeID: id, Outcome: outcome}))
}

func (e *disputeE2E) eventually(t *testing.T, wait time.Duration, check func(c *assert.CollectT)) {
	t.Helper()
	require.EventuallyWithT(t, check, wait, 3*time.Second)
}

type storedDispute struct {
	status           entity.DisputeStatus
	inquiry, settled bool
}

func (e *disputeE2E) dispute(t require.TestingT, id string) storedDispute {
	var d storedDispute
	require.NoError(t, e.db.QueryRow(context.Background(),
		`SELECT status, inquiry, settle_time IS NOT NULL FROM disputes WHERE provider_dispute_id = $1`, id).
		Scan(&d.status, &d.inquiry, &d.settled))
	return d
}

func (e *disputeE2E) orderStatus(t require.TestingT, p e2ePurchase) entity.OrderStatus {
	var s entity.OrderStatus
	require.NoError(t, e.db.QueryRow(context.Background(), `SELECT status FROM orders WHERE id = $1`, string(p.orderID)).Scan(&s))
	return s
}

func (e *disputeE2E) refundReason(t require.TestingT, p e2ePurchase) entity.RefundReason {
	var r entity.RefundReason
	require.NoError(t, e.db.QueryRow(context.Background(), `SELECT reason FROM order_refunds WHERE order_id = $1`, string(p.orderID)).Scan(&r))
	return r
}

func (e *disputeE2E) settlementStatus(t require.TestingT, p e2ePurchase) entity.SettlementStatus {
	var s entity.SettlementStatus
	require.NoError(t, e.db.QueryRow(context.Background(), `SELECT status FROM settlements WHERE order_id = $1`, string(p.orderID)).Scan(&s))
	return s
}
