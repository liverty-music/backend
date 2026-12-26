package rdb

import (
	"context"
	"database/sql"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/entity"
)

// eventOrderIDsSubquery selects the ids of every Order of a TicketStock of the
// events bound to $1 (a uuid array).
const eventOrderIDsSubquery = `
	SELECT o.id FROM orders o
	JOIN ticket_stocks s ON s.id = o.ticket_stock_id
	WHERE s.event_id = ANY($1::uuid[])
`

// eventRemovalLockQueries lock, FOR UPDATE, the Series of the events bound to
// $1, which every change by an Organizer (a cancellation among them) locks
// first and the removal deletes once emptied, then the events' TicketStocks,
// then their checkouts, lottery entries and resale entries, then their
// Orders, then the events: the order every purchase path takes them in (the
// stock before the rows that change its counts, a checkout or entry before its
// Order), so the
// removal never deadlocks with one. A purchase that inserts an Order reaches
// its stock only through the stock's row lock or a foreign-key check (FOR KEY
// SHARE): one that inserts before the stocks are locked is waited for and
// then seen by the later statements and the blocker check; one that inserts
// after waits and then fails on the removed rows.
var eventRemovalLockQueries = []string{
	`SELECT 1 FROM series WHERE id IN (
		SELECT series_id FROM events WHERE id = ANY($1::uuid[])
		UNION SELECT draft_series_id FROM events WHERE id = ANY($1::uuid[])
	) ORDER BY id FOR UPDATE`,
	`SELECT 1 FROM ticket_stocks WHERE event_id = ANY($1::uuid[]) ORDER BY id FOR UPDATE`,
	`SELECT 1 FROM checkouts c JOIN orders o ON o.id = c.order_id JOIN ticket_stocks s ON s.id = o.ticket_stock_id
	 WHERE s.event_id = ANY($1::uuid[]) ORDER BY c.id FOR UPDATE OF c`,
	`SELECT 1 FROM lottery_entries le JOIN orders o ON o.id = le.order_id JOIN ticket_stocks s ON s.id = o.ticket_stock_id
	 WHERE s.event_id = ANY($1::uuid[]) ORDER BY le.id FOR UPDATE OF le`,
	`SELECT 1 FROM resale_entries re JOIN orders o ON o.id = re.order_id JOIN ticket_stocks s ON s.id = o.ticket_stock_id
	 WHERE s.event_id = ANY($1::uuid[]) ORDER BY re.id FOR UPDATE OF re`,
	`SELECT 1 FROM orders o JOIN ticket_stocks s ON s.id = o.ticket_stock_id
	 WHERE s.event_id = ANY($1::uuid[]) ORDER BY o.id FOR UPDATE OF o`,
	`SELECT 1 FROM events WHERE id = ANY($1::uuid[]) ORDER BY id FOR UPDATE`,
}

const (
	// eventRemovalBlockersQuery reports, for the events bound to $1, whether
	// any has a Paid Order, a Settlement that is not Reversed, or a purchase in
	// progress: a Pending Order. A Void Order's card authorization is
	// released by its own workflow, which reports a removed Order to an admin.
	eventRemovalBlockersQuery = `
		SELECT
			EXISTS (
				SELECT 1 FROM orders o
				WHERE o.id IN (` + eventOrderIDsSubquery + `) AND o.status = $2
			),
			EXISTS (
				SELECT 1 FROM settlements st
				WHERE st.event_id = ANY($1::uuid[]) AND st.status <> $3
			),
			EXISTS (
				SELECT 1 FROM orders o
				WHERE o.id IN (` + eventOrderIDsSubquery + `) AND o.status = $4
			),
			EXISTS (
				SELECT 1 FROM disputes blocking
				WHERE blocking.order_id IN (` + eventOrderIDsSubquery + `)
				  AND (blocking.status IN (1, 2) OR (blocking.status IN (3, 5) AND blocking.settle_time IS NULL))
			)
	`
	selectEventTicketSaleIDsQuery = `
		SELECT DISTINCT ticket_sale_id FROM ticket_sale_events WHERE event_id = ANY($1::uuid[])
	`
	selectEventSeriesIDsQuery = `
		SELECT DISTINCT s FROM events e, unnest(ARRAY[e.series_id, e.draft_series_id]) AS s
		WHERE e.id = ANY($1::uuid[]) AND s IS NOT NULL
	`
	removeEventAdmissionsQuery     = `DELETE FROM admissions WHERE event_id = ANY($1::uuid[])`
	removeEventRejectedScansQuery  = `DELETE FROM rejected_scans WHERE event_id = ANY($1::uuid[])`
	removeEventScannersQuery       = `DELETE FROM scanners WHERE event_id = ANY($1::uuid[])`
	removeEventResaleListingsQuery = `
		DELETE FROM resale_listings rl USING ticket_stocks s
		WHERE rl.ticket_stock_id = s.id AND s.event_id = ANY($1::uuid[])
	`
	// The purchase deletions below are filtered by the Order statuses the
	// blocker check allows, as a second guard behind the locks: a row of any
	// other Order is left in place, and a RESTRICT foreign key then fails the
	// whole removal.
	removeEventSettlementsQuery = `
		DELETE FROM settlements WHERE event_id = ANY($1::uuid[]) AND status = $2
	`
	removeEventTicketsQuery = `
		DELETE FROM tickets t USING orders o
		WHERE t.order_id = o.id AND t.event_id = ANY($1::uuid[]) AND o.status = ANY($2::smallint[])
	`
	removeEventCheckoutsQuery = `
		DELETE FROM checkouts c USING orders o
		WHERE c.order_id = o.id AND o.id IN (` + eventOrderIDsSubquery + `) AND o.status = ANY($2::smallint[])
	`
	removeEventLotteryEntriesQuery = `
		DELETE FROM lottery_entries le USING orders o
		WHERE le.order_id = o.id AND o.id IN (` + eventOrderIDsSubquery + `) AND o.status = ANY($2::smallint[])
	`
	removeEventResaleEntriesQuery = `
		DELETE FROM resale_entries re USING orders o
		WHERE re.order_id = o.id AND o.id IN (` + eventOrderIDsSubquery + `) AND o.status = ANY($2::smallint[])
	`
	// removeEventDisputesQuery removes the Disputes of the removed Orders, only
	// the closed and settled ones the blocker check allows.
	removeEventDisputesQuery = `
		DELETE FROM disputes d USING orders o
		WHERE d.order_id = o.id AND o.id IN (` + eventOrderIDsSubquery + `) AND o.status = ANY($2::smallint[])
		  AND (d.status = 4 OR d.settle_time IS NOT NULL)
	`
	// removeEventOrdersQuery removes the Orders and then the card
	// authorizations they named, which nothing else names.
	removeEventOrdersQuery = `
		WITH removed AS (
			DELETE FROM orders o
			WHERE o.id IN (` + eventOrderIDsSubquery + `) AND o.status = ANY($2::smallint[])
			RETURNING o.card_authorization_id
		)
		DELETE FROM card_authorizations WHERE id IN (SELECT card_authorization_id FROM removed)
	`
	// removeEventsQuery cascades the events' ticket stocks and sale events.
	removeEventsQuery = `DELETE FROM events WHERE id = ANY($1::uuid[])`
	// removeEmptiedTicketSalesQuery removes the Organizer's TicketSales bound
	// to $1 that name no event any more. A discovered sale stays whatever it
	// names: one left naming no event, which is not series-wide, is for no
	// event, and no sale becomes series-wide.
	removeEmptiedTicketSalesQuery = `
		DELETE FROM ticket_sales ts
		WHERE ts.id = ANY($1::uuid[]) AND ts.find_time IS NULL
		  AND NOT EXISTS (SELECT 1 FROM ticket_sale_events tse WHERE tse.ticket_sale_id = ts.id)
	`
	// selectEmptiedSeriesQuery reads the Series bound to $1 that have no event
	// left, with the Organizer of a first-party one.
	selectEmptiedSeriesQuery = `
		SELECT s.id, s.organizer_id FROM series s
		WHERE s.id = ANY($1::uuid[])
		  AND NOT EXISTS (SELECT 1 FROM events e WHERE e.series_id = s.id OR e.draft_series_id = s.id)
	`
	// removeEmptiedSeriesQuery removes the Series bound to $1, with their seat
	// types, that still have no event.
	removeEmptiedSeriesQuery = `
		DELETE FROM series s
		WHERE s.id = ANY($1::uuid[])
		  AND NOT EXISTS (SELECT 1 FROM events e WHERE e.series_id = s.id OR e.draft_series_id = s.id)
	`
)

// lockAndCheckEventRemoval takes the row locks of eventRemovalLockQueries,
// which hold until tx ends, and then fails with FailedPrecondition when any of
// the events has a purchase that is still live: a Paid Order, a Settlement that
// is not Reversed, a purchase in progress, or a disputed Order. It is the one entry point for the
// locks and the check of Concert deletion and Organizer deletion, so neither
// can check without locking; a purchase started after the check is refused
// rather than removed.
func lockAndCheckEventRemoval(ctx context.Context, tx pgx.Tx, eventIDs []string) error {
	for _, q := range eventRemovalLockQueries {
		if _, err := tx.Exec(ctx, q, eventIDs); err != nil {
			return toAppErr(err, "failed to lock the events' purchase records")
		}
	}
	var blockers entity.EventRemovalBlockers
	if err := tx.QueryRow(ctx, eventRemovalBlockersQuery, eventIDs,
		int16(entity.OrderStatusPaid), int16(entity.SettlementStatusReversed),
		int16(entity.OrderStatusPending),
	).Scan(&blockers.PaidOrder, &blockers.UnreversedSettlement, &blockers.PurchaseInProgress, &blockers.DisputedOrder); err != nil {
		return toAppErr(err, "failed to check event removal blockers")
	}
	return blockers.Check()
}

// removeEvents removes the events and every record that depends only on them,
// within tx, in RESTRICT-safe order: the admission records (admissions,
// rejected scans, Scanners), the resale listings of the events' TicketStocks,
// the Reversed Settlements, the Tickets, Checkouts, lottery entries, resale
// entries and Disputes of the Void and Refunded Orders, those Orders and their card
// authorizations, then the events (which cascades
// their TicketStocks, sale events, concerts, performers and ticket journeys),
// then the Organizer's TicketSales the removal leaves naming no event and the Series it
// leaves empty that leave with their last event.
//
// The caller runs lockAndCheckEventRemoval first in the same transaction; a
// live purchase left in place makes a RESTRICT foreign key fail the removal.
func removeEvents(ctx context.Context, tx pgx.Tx, eventIDs []string) error {
	saleIDs, err := collectIDs(ctx, tx, selectEventTicketSaleIDsQuery, eventIDs)
	if err != nil {
		return toAppErr(err, "failed to read the events' ticket sales")
	}
	seriesIDs, err := collectIDs(ctx, tx, selectEventSeriesIDsQuery, eventIDs)
	if err != nil {
		return toAppErr(err, "failed to read the events' series")
	}

	endedOrders := ordersLeavingWithEvent()
	statements := []struct {
		query string
		args  []any
		what  string
	}{
		{removeEventAdmissionsQuery, []any{eventIDs}, "admissions"},
		{removeEventRejectedScansQuery, []any{eventIDs}, "rejected scans"},
		{removeEventScannersQuery, []any{eventIDs}, "scanners"},
		{removeEventResaleListingsQuery, []any{eventIDs}, "resale listings"},
		{removeEventSettlementsQuery, []any{eventIDs, int16(entity.SettlementStatusReversed)}, "settlements"},
		{removeEventTicketsQuery, []any{eventIDs, endedOrders}, "tickets"},
		{removeEventCheckoutsQuery, []any{eventIDs, endedOrders}, "checkouts"},
		{removeEventLotteryEntriesQuery, []any{eventIDs, endedOrders}, "lottery entries"},
		{removeEventResaleEntriesQuery, []any{eventIDs, endedOrders}, "resale entries"},
		{removeEventDisputesQuery, []any{eventIDs, endedOrders}, "disputes"},
		{removeEventOrdersQuery, []any{eventIDs, endedOrders}, "orders"},
		{removeEventsQuery, []any{eventIDs}, "events"},
		{removeEmptiedTicketSalesQuery, []any{saleIDs}, "ticket sales"},
	}
	for _, st := range statements {
		if _, err := tx.Exec(ctx, st.query, st.args...); err != nil {
			return toAppErr(err, "failed to remove the events' "+st.what, slog.Int("events", len(eventIDs)))
		}
	}
	return removeEmptiedSeries(ctx, tx, seriesIDs)
}

// ordersLeavingWithEvent returns the Order statuses, as stored, of the Orders
// removed together with their Event (entity.OrderStatus.LeavesWithEvent).
func ordersLeavingWithEvent() []int16 {
	var statuses []int16
	for _, s := range entity.OrderStatuses {
		if s.LeavesWithEvent() {
			statuses = append(statuses, int16(s))
		}
	}
	return statuses
}

// removeEmptiedSeries removes, within tx, the Series among seriesIDs that the
// removal left with no event and that leave with their last event
// (entity.Series.LeavesWithLastEvent), with their seat types. The delete
// checks again that each still has no event.
func removeEmptiedSeries(ctx context.Context, tx pgx.Tx, seriesIDs []string) error {
	rows, err := tx.Query(ctx, selectEmptiedSeriesQuery, seriesIDs)
	if err != nil {
		return toAppErr(err, "failed to read the series the removal emptied")
	}
	emptied, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*entity.Series, error) {
		var (
			s           entity.Series
			organizerID sql.NullString
		)
		if err := row.Scan(&s.ID, &organizerID); err != nil {
			return nil, err
		}
		if organizerID.Valid {
			s.OrganizerID = &organizerID.String
		}
		return &s, nil
	})
	if err != nil {
		return toAppErr(err, "failed to read the series the removal emptied")
	}
	var leaving []string
	for _, s := range emptied {
		if s.LeavesWithLastEvent() {
			leaving = append(leaving, s.ID)
		}
	}
	if len(leaving) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, removeEmptiedSeriesQuery, leaving); err != nil {
		return toAppErr(err, "failed to remove the events' series", slog.Int("series", len(leaving)))
	}
	return nil
}

// collectIDs runs a query returning one uuid column and collects it as strings.
func collectIDs(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
