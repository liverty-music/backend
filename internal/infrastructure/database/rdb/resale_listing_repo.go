package rdb

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// ResaleListingRepository implements entity.ResaleListingRepository for
// PostgreSQL. A withdrawal takes the ticket stock's row lock before the
// listing's, as every change of the stock's counts does (design D5).
type ResaleListingRepository struct {
	db     *Database
	outbox Announcer
}

// Compile-time interface compliance check.
var _ entity.ResaleListingRepository = (*ResaleListingRepository)(nil)

const resaleListingColumns = `
	rl.id, rl.ticket_id, t.order_id, rl.user_id, t.event_id, rl.ticket_stock_id, rl.price, rl.status,
	rl.create_time, rl.sell_time, rl.withdraw_time, rl.provider_refund_id,
	rl.refund_time, rl.sold_email_send_time, rl.resale_entry_id, ra.state
`

const (
	resaleListingFrom = ` FROM resale_listings rl JOIN tickets t ON t.id = rl.ticket_id
		LEFT JOIN resale_entries ra ON ra.id = rl.resale_entry_id `
	resaleListingGetQuery = `SELECT ` + resaleListingColumns + resaleListingFrom + `WHERE rl.id = $1`
	// resaleListingLockTicketQuery locks the ticket being listed, so a refund
	// voiding it or an admission waits for the listing (or the other way
	// round).
	resaleListingLockTicketQuery = `SELECT status, admit_time FROM tickets WHERE id = $1 FOR UPDATE`
	resaleListingInsertQuery     = `
		INSERT INTO resale_listings (id, ticket_id, user_id, ticket_stock_id, price, status, create_time)
		VALUES ($1, $2, $3, $4, $5, 1, $6)
	`
	resaleListingTicketStockQuery = `SELECT ticket_stock_id FROM resale_listings WHERE id = $1`
	// resaleListingLockedQuery reads the listing under its row lock, with its
	// event's local date and start time and its Venue's time zone for the
	// deadline.
	resaleListingLockedQuery = `
		SELECT ` + resaleListingColumns + `, e.local_event_date, e.local_start_time::text, v.time_zone` + resaleListingFrom + `
		JOIN events e ON e.id = t.event_id
		JOIN venues v ON v.id = e.venue_id
		WHERE rl.id = $1
		FOR UPDATE OF rl
	`
	resaleListingWithdrawQuery = `UPDATE resale_listings SET status = 3, withdraw_time = $2 WHERE id = $1 AND status = 1`
	resaleListingByUserQuery   = `SELECT ` + resaleListingColumns + resaleListingFrom + `
		WHERE rl.user_id = $1
		ORDER BY rl.create_time DESC, rl.id DESC
	`
	resaleListingRecordRefundQuery = `
		UPDATE resale_listings SET provider_refund_id = $2, refund_time = $3
		WHERE id = $1 AND status = 2 AND refund_time IS NULL
	`
	resaleListingByOrderQuery = `SELECT ` + resaleListingColumns + resaleListingFrom + `
		WHERE t.order_id = $1
		ORDER BY rl.create_time, rl.id
	`
	// resaleListingTicketOrderQuery reads the Order that issued a Ticket.
	resaleListingTicketOrderQuery = `SELECT order_id FROM tickets WHERE id = $1`
	// resaleListingShareOrderQuery share-locks the Order of the ticket being
	// listed, before the ticket, so a Dispute recorded under the Order's row
	// lock is either seen here or recorded after the listing.
	resaleListingShareOrderQuery = `SELECT 1 FROM orders WHERE id = $1 FOR SHARE`
	// resaleListingOrderStockQuery reads the TicketStock of an Order, whose
	// listings are of it.
	resaleListingOrderStockQuery = `SELECT ticket_stock_id FROM orders WHERE id = $1`
	// resaleListingCancelByOrderQuery cancels the Order's Listed listings that
	// are not allocated to a Won entry, whose fan is being charged.
	resaleListingCancelByOrderQuery = `
		UPDATE resale_listings rl SET status = 4
		FROM tickets t
		WHERE t.id = rl.ticket_id AND t.order_id = $1 AND rl.status = 1
		  AND NOT EXISTS (SELECT 1 FROM resale_entries x WHERE x.id = rl.resale_entry_id AND x.state = 2)
	`
	resaleListingMarkSoldEmailSentQuery = `
		UPDATE resale_listings SET sold_email_send_time = $2
		WHERE id = $1 AND sold_email_send_time IS NULL
	`
)

// NewResaleListingRepository creates a new resale listing repository
// instance.
func NewResaleListingRepository(db *Database, outbox Announcer) *ResaleListingRepository {
	return &ResaleListingRepository{db: db, outbox: outbox}
}

// Create stores a Listed listing. It locks, in this order, the user's shared
// deletion lock, the listing's TicketStock row, the Order's shared row lock
// and the ticket's row lock: the order of every purchase path (user, stock,
// then the stock's Orders and Tickets). The INSERT's foreign-key check also
// locks the stock row, but only at INSERT time, after the Order; taking the
// stock explicitly first makes Create wait for a checkout, draw, issuance or
// listing cancellation of the same stock instead of deadlocking with it
// (design D3 of fix-db-lock-races).
func (r *ResaleListingRepository) Create(ctx context.Context, listing *entity.ResaleListing) (*entity.ResaleListing, error) {
	attrs := []slog.Attr{slog.String("ticket_id", string(listing.TicketID))}
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return nil, toAppErr(err, "failed to begin resale listing", attrs...)
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		status  int16
		admitAt sql.NullTime
	)
	if err := lockUserForCreate(ctx, tx, listing.UserID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, ticketStockLockQuery, string(listing.TicketStockID)); err != nil {
		return nil, toAppErr(err, "failed to lock ticket stock", attrs...)
	}
	var orderID string
	if err := tx.QueryRow(ctx, resaleListingTicketOrderQuery, string(listing.TicketID)).Scan(&orderID); err != nil {
		return nil, toAppErr(err, "failed to read the ticket's order", attrs...)
	}
	if _, err := tx.Exec(ctx, resaleListingShareOrderQuery, orderID); err != nil {
		return nil, toAppErr(err, "failed to lock the ticket's order", attrs...)
	}
	var disputed bool
	if err := tx.QueryRow(ctx, `SELECT `+disputedOrderCondition("$1"), orderID).Scan(&disputed); err != nil {
		return nil, toAppErr(err, "failed to read the ticket's order disputes", attrs...)
	}
	if err := tx.QueryRow(ctx, resaleListingLockTicketQuery, string(listing.TicketID)).Scan(&status, &admitAt); err != nil {
		return nil, toAppErr(err, "failed to lock ticket", attrs...)
	}
	ticket := entity.Ticket{ID: listing.TicketID, Status: entity.TicketStatus(status)}
	if admitAt.Valid {
		ticket.AdmitTime = &admitAt.Time
	}
	if err := ticket.CheckListable(disputed); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, resaleListingInsertQuery,
		string(listing.ID), string(listing.TicketID), string(listing.UserID), string(listing.TicketStockID),
		listing.Price, listing.CreateTime,
	); err != nil {
		return nil, toAppErr(err, "failed to insert resale listing", attrs...)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, toAppErr(err, "failed to commit resale listing", attrs...)
	}
	return r.Get(ctx, listing.ID)
}

// Get returns the listing.
func (r *ResaleListingRepository) Get(ctx context.Context, id entity.ResaleListingID) (*entity.ResaleListing, error) {
	l, err := scanResaleListing(r.db.Pool.QueryRow(ctx, resaleListingGetQuery, string(id)))
	if err != nil {
		return nil, toAppErr(err, "failed to get resale listing", slog.String("resale_listing_id", string(id)))
	}
	return l, nil
}

// Withdraw makes an open listing Withdrawn under its ticket stock's row lock.
func (r *ResaleListingRepository) Withdraw(ctx context.Context, id entity.ResaleListingID, now time.Time) error {
	attrs := slog.String("resale_listing_id", string(id))
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin resale withdrawal", attrs)
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(ctx) }()

	var stockID string
	if err := tx.QueryRow(ctx, resaleListingTicketStockQuery, string(id)).Scan(&stockID); err != nil {
		return toAppErr(err, "failed to read the listing's ticket stock", attrs)
	}
	if _, err := tx.Exec(ctx, ticketStockLockQuery, stockID); err != nil {
		return toAppErr(err, "failed to lock ticket stock", attrs)
	}
	var (
		eventDate time.Time
		startAt   *string
		zone      string
	)
	l, err := scanResaleListing(tx.QueryRow(ctx, resaleListingLockedQuery, string(id)), &eventDate, &startAt, &zone)
	if err != nil {
		return toAppErr(err, "failed to lock resale listing", attrs)
	}
	if l.Status == entity.ResaleListingStatusWithdrawn {
		return nil
	}
	deadline, ok := entity.ResaleDeadlineOf(&entity.Event{LocalDate: eventDate, StartTime: timeOfDayFromText(startAt), Venue: &entity.Venue{TimeZone: &zone}})
	if !ok || !l.IsWithdrawableAt(now, deadline) {
		return apperr.New(codes.FailedPrecondition, "the listing is sold, cancelled, expired or allocated to a resale entry being charged", attrs)
	}
	if _, err := tx.Exec(ctx, resaleListingWithdrawQuery, string(id), now); err != nil {
		return toAppErr(err, "failed to withdraw resale listing", attrs)
	}
	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit resale withdrawal", attrs)
	}
	return nil
}

// ListByUser returns the user's listings, newest first.
func (r *ResaleListingRepository) ListByUser(ctx context.Context, userID entity.UserID) ([]*entity.ResaleListing, error) {
	return r.list(ctx, "failed to list the user's resale listings", resaleListingByUserQuery, string(userID))
}

// RecordRefund sets the refund of a Sold listing once.
//
// # Announces
//
// RESALE_LISTING.refunded with the ResaleListing as refunded, in the
// transaction of the refund, when it sets the refund. Nothing when the
// listing already has a refund time.
func (r *ResaleListingRepository) RecordRefund(ctx context.Context, id entity.ResaleListingID, providerRefundID string, at time.Time) error {
	attrs := slog.String("resale_listing_id", string(id))
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin resale refund", attrs)
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, resaleListingRecordRefundQuery, string(id), providerRefundID, at)
	if err != nil {
		return toAppErr(err, "failed to record resale refund", attrs)
	}
	if tag.RowsAffected() == 0 {
		_ = tx.Rollback(ctx)
		current, err := r.Get(ctx, id)
		if err != nil {
			return err
		}
		if current.RefundTime != nil {
			return nil
		}
		return apperr.New(codes.FailedPrecondition, "the listing is not Sold", attrs)
	}
	refunded, err := scanResaleListing(tx.QueryRow(ctx, resaleListingGetQuery, string(id)))
	if err != nil {
		return toAppErr(err, "failed to read the refunded resale listing", attrs)
	}
	if err := announce(ctx, r.outbox, tx, entity.SubjectResaleListingRefunded, refunded); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit resale refund", attrs)
	}
	return nil
}

// ListByOrder returns the listings of the Order's Tickets, oldest first.
func (r *ResaleListingRepository) ListByOrder(ctx context.Context, orderID entity.OrderID) ([]*entity.ResaleListing, error) {
	return r.list(ctx, "failed to list the order's resale listings", resaleListingByOrderQuery, string(orderID))
}

// CancelListedByOrder cancels the Order's Listed listings not allocated to a
// Won entry. It takes the TicketStock's row lock, as every change a draw can
// meet does, then the Order's.
func (r *ResaleListingRepository) CancelListedByOrder(ctx context.Context, orderID entity.OrderID) (int, error) {
	attrs := slog.String("order_id", string(orderID))
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return 0, toAppErr(err, "failed to begin listing cancellation", attrs)
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(ctx) }()

	var stockID string
	if err := tx.QueryRow(ctx, resaleListingOrderStockQuery, string(orderID)).Scan(&stockID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil
		}
		return 0, toAppErr(err, "failed to read the order's ticket stock", attrs)
	}
	if _, err := tx.Exec(ctx, ticketStockLockQuery, stockID); err != nil {
		return 0, toAppErr(err, "failed to lock ticket stock", attrs)
	}
	if _, err := lockOrder(ctx, tx, orderID); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, resaleListingCancelByOrderQuery, string(orderID))
	if err != nil {
		return 0, toAppErr(err, "failed to cancel the order's resale listings", attrs)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, toAppErr(err, "failed to commit listing cancellation", attrs)
	}
	return int(tag.RowsAffected()), nil
}

// MarkSoldEmailSent sets the listing's sold email send time when it is unset;
// an already set time is kept.
func (r *ResaleListingRepository) MarkSoldEmailSent(ctx context.Context, id entity.ResaleListingID, at time.Time) error {
	attrs := slog.String("resale_listing_id", string(id))
	tag, err := r.db.Pool.Exec(ctx, resaleListingMarkSoldEmailSentQuery, string(id), at)
	if err != nil {
		return toAppErr(err, "failed to record the sold email", attrs)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	_, err = r.Get(ctx, id)
	return err
}

// list runs a query selecting resaleListingColumns and returns its rows.
func (r *ResaleListingRepository) list(ctx context.Context, msg, query string, args ...any) ([]*entity.ResaleListing, error) {
	rows, err := r.db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, toAppErr(err, msg)
	}
	listings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*entity.ResaleListing, error) {
		return scanResaleListing(row)
	})
	if err != nil {
		return nil, toAppErr(err, msg)
	}
	return listings, nil
}

// scanResaleListing maps one row selected with resaleListingColumns,
// followed by the extra destinations, if any.
func scanResaleListing(row pgx.Row, extra ...any) (*entity.ResaleListing, error) {
	var (
		l                                       entity.ResaleListing
		id, ticketID, orderID, userID, eventID  string
		stockID                                 string
		status                                  int16
		providerRefundID                        sql.NullString
		soldAt, withdrawAt, refundAt, emailedAt sql.NullTime
		entryID                                 sql.NullString
		entryState                              sql.NullInt16
	)
	dest := append([]any{
		&id, &ticketID, &orderID, &userID, &eventID, &stockID, &l.Price, &status,
		&l.CreateTime, &soldAt, &withdrawAt, &providerRefundID,
		&refundAt, &emailedAt, &entryID, &entryState,
	}, extra...)
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	l.ID = entity.ResaleListingID(id)
	l.TicketID = entity.TicketID(ticketID)
	l.OrderID = entity.OrderID(orderID)
	l.UserID = entity.UserID(userID)
	l.EventID = eventID
	l.TicketStockID = entity.TicketStockID(stockID)
	l.Status = entity.ResaleListingStatus(status)
	if providerRefundID.Valid {
		l.ProviderRefundID = providerRefundID.String
	}
	l.SellTime = optionalTime(soldAt)
	l.WithdrawTime = optionalTime(withdrawAt)
	l.RefundTime = optionalTime(refundAt)
	l.SoldEmailSendTime = optionalTime(emailedAt)
	if entryID.Valid {
		l.ResaleEntryID = entity.ResaleEntryID(entryID.String)
		l.ResaleEntryState = entity.ResaleEntryState(entryState.Int16)
	}
	return &l, nil
}
