package migrationtest

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// deleteSandboxPaymentsPrevious is the last migration before
	// 20261222080000_delete_sandbox_payments.sql.
	deleteSandboxPaymentsPrevious = "20261220012515"
	// deleteSandboxPaymentsVersion is 20261222080000_delete_sandbox_payments.sql.
	deleteSandboxPaymentsVersion = "20261222080000"

	// sandboxE2EOrganizerID is production's Organizer "E2E Test".
	sandboxE2EOrganizerID = "01a124ae-c0b7-7a11-8bbe-5cfedacd9082"
)

// sandboxPaymentTables are the tables the migration empties in production.
var sandboxPaymentTables = []string{
	"disputes", "settlement_splits", "settlements", "tickets", "checkouts", "order_refunds", "orders",
	"card_authorizations", "payout_accounts", "follow_plans",
}

// loadSandboxPayments inserts one test purchase of an Organizer in the shape read in production: a Refunded Order
// with its card authorization, Checkout, Ticket, refund, Settlement with a split, and Dispute; the Organizer's
// payout account; and a fan with a follow whose FollowPlan is paid by a sandbox subscription.
func loadSandboxPayments(t *testing.T, ctx context.Context, conn *pgx.Conn, organizerID string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := conn.Exec(ctx, sql, args...)
		require.NoError(t, err, sql)
	}
	venueID, seriesID, eventID, saleID := id(1), id(2), id(3), id(4)
	seatTypeID, stockID, fanID, artistID := id(5), id(6), id(7), id(8)
	orderID, authorizationID, settlementID := id(9), id(10), id(11)

	exec(`INSERT INTO time_zones (name, name_en) VALUES ('Asia/Tokyo', 'Japan')`)
	exec(`INSERT INTO country_time_zones (country_code, time_zone) VALUES ('JP', 'Asia/Tokyo')`)
	exec(`INSERT INTO organizers (id, name, owner_email, status, short_name) VALUES ($1, 'E2E Test', 'owner@example.com', 2, 'e2e-test')`, organizerID)
	exec(`INSERT INTO areas (code, kind, country_code, name_en, time_zone) VALUES ('JP-13', 'subdivision', 'JP', 'Tokyo', 'Asia/Tokyo')`)
	exec(`INSERT INTO venues (id, name, admin_area, time_zone) VALUES ($1, 'Test Hall', 'JP-13', 'Asia/Tokyo')`, venueID)
	exec(`INSERT INTO series (id, title, type, organizer_id, visibility) VALUES ($1, 'Test Series', 'TOUR', $2, 'PUBLIC')`, seriesID, organizerID)
	exec(`INSERT INTO events (id, series_id, venue_id, local_event_date, publish_state, per_account_limit) VALUES ($1, $2, $3, '2027-03-17', 'PUBLISHED', 4)`,
		eventID, seriesID, venueID)
	exec(`INSERT INTO ticket_sales (id, series_id, name, method, time_zone, local_start_time, local_end_time)
		VALUES ($1, $2, 'First come', 1, 'Asia/Tokyo', '2026-10-30 14:54', '2027-03-16 18:00')`, saleID, seriesID)
	exec(`INSERT INTO seat_types (id, series_id, name, price) VALUES ($1, $2, 'Standing', 3000)`, seatTypeID, seriesID)
	exec(`INSERT INTO ticket_stocks (id, event_id, seat_type_id, quantity) VALUES ($1, $2, $3, 100)`, stockID, eventID, seatTypeID)

	exec(`INSERT INTO card_authorizations (id, provider_card_authorization_id) VALUES ($1, 'pi_sandbox')`, authorizationID)
	exec(`INSERT INTO orders (id, user_id, provider, provider_payment_id, status, amount, currency, pay_time, ticket_stock_id, ticket_count, card_authorization_id)
		VALUES ($1, $2, 1, 'pi_sandbox', 2, 3000, 'JPY', now(), $3, 1, $4)`, orderID, fanID, stockID, authorizationID)
	exec(`INSERT INTO order_refunds (order_id, reason, amount, provider_refund_id, refund_time) VALUES ($1, 1, 3000, 're_sandbox', now())`, orderID)
	exec(`INSERT INTO checkouts (id, status, hold_expire_time, commit_time, capture_time, order_id, ticket_sale_id) VALUES ($1, 3, now(), now(), now(), $2, $3)`,
		id(12), orderID, saleID)
	exec(`INSERT INTO tickets (id, order_id, user_id, event_id, status, issue_time) VALUES ($1, $2, $3, $4, 1, now())`, id(13), orderID, fanID, eventID)
	exec(`INSERT INTO settlements (id, order_id, organizer_id, event_id, provider_charge_id, status, create_time) VALUES ($1, $2, $3, $4, 'ch_sandbox', 1, now())`,
		settlementID, orderID, organizerID, eventID)
	exec(`INSERT INTO settlement_splits (settlement_id, payee_organizer_id, amount) VALUES ($1, $2, 2760)`, settlementID, organizerID)
	exec(`INSERT INTO disputes (id, order_id, provider_dispute_id, inquiry, reason, amount, status, open_time) VALUES ($1, $2, 'du_sandbox', false, 1, 3000, 3, now())`,
		id(14), orderID)
	exec(`INSERT INTO payout_accounts (organizer_id, provider_account_id, status) VALUES ($1, 'acct_sandbox', 2)`, organizerID)

	exec(`INSERT INTO users (id, provider_user_id, email, name, preferred_language) VALUES ($1, 'fan', 'fan@example.com', 'Fan', 'ja')`, fanID)
	exec(`INSERT INTO artists (id, name, mbid, listening_mbid) VALUES ($1, 'Followed', $2, $2)`, artistID, id(15))
	exec(`INSERT INTO followed_artists (user_id, artist_id) VALUES ($1, $2)`, fanID, artistID)
	exec(`INSERT INTO follow_plans (user_id, tier, status, provider_customer_id, provider_subscription_id, period_end_time)
		VALUES ($1, 'arena', 'active', 'cus_sandbox', 'sub_sandbox', now())`, fanID)
}

func countRows(t *testing.T, ctx context.Context, conn *pgx.Conn, table string) (n int) {
	t.Helper()
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM `+pgx.Identifier{table}.Sanitize()).Scan(&n))
	return n
}

// runSandboxPaymentsMigration runs the migration's SQL on conn, for the case in which it must fail.
func runSandboxPaymentsMigration(t *testing.T, ctx context.Context, conn *pgx.Conn) error {
	t.Helper()
	sql, err := os.ReadFile("../../../../../k8s/atlas/base/migrations/" + deleteSandboxPaymentsVersion + "_delete_sandbox_payments.sql")
	require.NoError(t, err)
	_, err = conn.Exec(ctx, string(sql))
	return err
}

// TestMigration_DeleteSandboxPayments applies 20261222080000_delete_sandbox_payments.sql to a test purchase of
// production's E2E Organizer and checks that every record holding a sandbox id is gone, while the Organizer, its
// Series and the fan's follow stay.
func TestMigration_DeleteSandboxPayments(t *testing.T) {
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx)
	apply(deleteSandboxPaymentsPrevious)
	loadSandboxPayments(t, ctx, conn, sandboxE2EOrganizerID)
	for _, table := range sandboxPaymentTables {
		require.Equal(t, 1, countRows(t, ctx, conn, table), "loaded: %s", table)
	}

	apply(deleteSandboxPaymentsVersion)

	for _, table := range sandboxPaymentTables {
		assert.Zero(t, countRows(t, ctx, conn, table), table)
	}
	for _, table := range []string{"organizers", "series", "events", "ticket_sales", "ticket_stocks", "users", "followed_artists"} {
		assert.Equal(t, 1, countRows(t, ctx, conn, table), "stays: %s", table)
	}
}

// TestMigration_DeleteSandboxPaymentsKeepsOtherDatabases checks that a database without production's E2E
// Organizer, such as dev, keeps its purchases and FollowPlans.
func TestMigration_DeleteSandboxPaymentsKeepsOtherDatabases(t *testing.T) {
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx)
	apply(deleteSandboxPaymentsPrevious)
	loadSandboxPayments(t, ctx, conn, id(20))

	apply(deleteSandboxPaymentsVersion)

	for _, table := range sandboxPaymentTables {
		assert.Equal(t, 1, countRows(t, ctx, conn, table), table)
	}
}

// TestMigration_DeleteSandboxPaymentsAborts checks that the migration fails and deletes nothing when an Order
// belongs to another Organizer.
func TestMigration_DeleteSandboxPaymentsAborts(t *testing.T) {
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx)
	apply(deleteSandboxPaymentsPrevious)
	loadSandboxPayments(t, ctx, conn, sandboxE2EOrganizerID)
	_, err := conn.Exec(ctx, `INSERT INTO organizers (id, name, owner_email, status, short_name)
		VALUES ($1, 'Another', 'another@example.com', 2, 'another')`, id(21))
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `UPDATE series SET organizer_id = $1`, id(21))
	require.NoError(t, err)

	err = runSandboxPaymentsMigration(t, ctx, conn)

	require.ErrorContains(t, err, "does not belong to the Organizer E2E Test")
	for _, table := range sandboxPaymentTables {
		assert.Equal(t, 1, countRows(t, ctx, conn, table), table)
	}
}
