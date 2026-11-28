package rdb

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// RefundRepository implements entity.RefundRepository for PostgreSQL.
// It commits all refund-related DB mutations atomically in a single pgx
// transaction so a crash between Stripe and the DB is recoverable without
// leaving the system in a split state.
type RefundRepository struct {
	db     *Database
	outbox Announcer
}

// Compile-time interface compliance check.
var _ entity.RefundRepository = (*RefundRepository)(nil)

// NewRefundRepository creates a new RefundRepository.
func NewRefundRepository(db *Database, outbox Announcer) *RefundRepository {
	return &RefundRepository{db: db, outbox: outbox}
}

// markReversedTxQuery makes the settlement Reversed from the status $2 the
// caller read it in, so a settlement claimed or reversed meanwhile is left as
// it is.
const markReversedTxQuery = `
	UPDATE settlements
	SET status = 3
	WHERE id = $1 AND status = $2
`

// settlementStatusTxQuery reads the status of a settlement under its row lock.
const settlementStatusTxQuery = `SELECT status FROM settlements WHERE id = $1 FOR UPDATE`

const upsertSplitReversalRefTxQuery = `
	UPDATE settlement_splits
	SET provider_payout_reversal_id = $3
	WHERE settlement_id = $1 AND payee_organizer_id = $2
`

// lockTicketsByOrderTxQuery locks the order's tickets in id order. Rows are
// locked in the order Order, tickets, listings, settlement (see
// lockOrderQuery), so no two writers of an Order's rows deadlock; and a listing
// being created for one of the tickets either commits before the cancellation
// below or sees the ticket Voided.
const lockTicketsByOrderTxQuery = `
	SELECT id FROM tickets WHERE order_id = $1 ORDER BY id FOR UPDATE
`

// voidTicketsByOrderTxQuery moves the order's tickets that are in one of the
// states $3 to $2 (the refund plan voids the Issued ones); one already Voided
// by a resale stays as it is.
const voidTicketsByOrderTxQuery = `
	UPDATE tickets SET status = $2 WHERE order_id = $1 AND status = ANY($3::smallint[])
`

// cancelListingsByOrderTxQuery moves the resale listings of the order's
// tickets that are in one of the states $3 to $2 (the refund plan cancels the
// Listed ones); a Sold listing stays as it is.
const cancelListingsByOrderTxQuery = `
	UPDATE resale_listings SET status = $2
	WHERE status = ANY($3::smallint[]) AND ticket_id IN (SELECT id FROM tickets WHERE order_id = $1)
`

// refundOrderTxQuery moves the order from one of the states $3 to $2 (the
// refund plan makes the Paid order Refunded), under the row lock
// lockOrderQuery took, so of two concurrent calls only one stores the refund
// and announces it.
const refundOrderTxQuery = `
	UPDATE orders SET status = $2 WHERE id = $1 AND status = ANY($3::smallint[])
`

// insertOrderRefundTxQuery stores the refund of the order refundOrderTxQuery
// made Refunded.
const insertOrderRefundTxQuery = `
	INSERT INTO order_refunds (order_id, reason, amount, provider_refund_id, refund_time)
	VALUES ($1, $2, $3, $4, $5)
`

// voidTicketsAndCancelListings locks the order's tickets, voids the Issued ones
// and cancels their Listed listings; a resold ticket's Sold listing is
// untouched.
func voidTicketsAndCancelListings(ctx context.Context, tx pgx.Tx, orderID entity.OrderID, plan entity.RefundPlan, attrs slog.Attr) error {
	if _, err := tx.Exec(ctx, lockTicketsByOrderTxQuery, string(orderID)); err != nil {
		return toAppErr(err, "failed to lock tickets in refund tx", attrs)
	}
	if _, err := tx.Exec(ctx, voidTicketsByOrderTxQuery,
		string(orderID), int16(plan.Tickets.To), statesOf(plan.Tickets.From),
	); err != nil {
		return toAppErr(err, "failed to void tickets in refund tx", attrs)
	}
	if _, err := tx.Exec(ctx, cancelListingsByOrderTxQuery, string(orderID), int16(plan.Listings.To), statesOf(plan.Listings.From)); err != nil {
		return toAppErr(err, "failed to cancel resale listings in refund tx", attrs)
	}
	return nil
}

// reverseSettlement flips the order's settlement to Reversed, when one is
// given, from the status the caller read it in, and persists the reversal id of
// each split that was reversed. A settlement no longer in that status fails with
// FailedPrecondition, which tells the usecase to read it again.
func reverseSettlement(ctx context.Context, tx pgx.Tx, commit entity.RefundCommit) error {
	if commit.SettlementID == "" {
		return nil
	}
	tag, err := tx.Exec(ctx, markReversedTxQuery, string(commit.SettlementID), int16(commit.SettlementStatus))
	if err != nil {
		return toAppErr(err, "failed to mark settlement reversed in refund tx",
			slog.String("settlement_id", string(commit.SettlementID)))
	}
	if tag.RowsAffected() == 0 {
		return settlementMoved(commit)
	}
	for _, split := range commit.ReversedSplits {
		if split.ProviderPayoutReversalID == "" {
			continue
		}
		if _, err := tx.Exec(ctx, upsertSplitReversalRefTxQuery,
			string(commit.SettlementID), split.PayeeOrganizerID, split.ProviderPayoutReversalID,
		); err != nil {
			return toAppErr(err, "failed to update split reversal ref in refund tx",
				slog.String("settlement_id", string(commit.SettlementID)),
				slog.String("payee_organizer_id", split.PayeeOrganizerID))
		}
	}
	return nil
}

func settlementMoved(commit entity.RefundCommit) error {
	return apperr.New(codes.FailedPrecondition, "the settlement is no longer in the status it was read in",
		slog.String("settlement_id", string(commit.SettlementID)),
		slog.String("expected", commit.SettlementStatus.String()))
}

// checkSettlementUnmoved fails with FailedPrecondition when the given
// settlement of an order already Refunded left the status it was read in.
func checkSettlementUnmoved(ctx context.Context, tx pgx.Tx, commit entity.RefundCommit) error {
	if commit.SettlementID == "" {
		return nil
	}
	var status int16
	err := tx.QueryRow(ctx, settlementStatusTxQuery, string(commit.SettlementID)).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return settlementMoved(commit)
	}
	if err != nil {
		return toAppErr(err, "failed to read the settlement status in refund tx",
			slog.String("settlement_id", string(commit.SettlementID)))
	}
	if entity.SettlementStatus(status) != commit.SettlementStatus {
		return settlementMoved(commit)
	}
	return nil
}

// settleDispute records the settle time of the dispute the refund settles, once.
func settleDispute(ctx context.Context, tx pgx.Tx, commit entity.RefundCommit) error {
	if commit.DisputeID == "" {
		return nil
	}
	attrs := slog.String("dispute_id", string(commit.DisputeID))
	d, err := scanDispute(tx.QueryRow(ctx, disputeGetQuery+" FOR UPDATE", string(commit.DisputeID)))
	if err != nil {
		return toAppErr(err, "failed to read the dispute in refund tx", attrs)
	}
	switch {
	case d.OrderID != commit.OrderID:
		return apperr.New(codes.NotFound, "the order has no such dispute", attrs)
	case d.IsSettled():
		return nil
	case !d.IsUnsettled():
		return apperr.New(codes.FailedPrecondition, "only a lost or accepted dispute is settled", attrs)
	}
	if _, err := tx.Exec(ctx, disputeSettleQuery, string(commit.DisputeID), commit.RefundTime, []string{}); err != nil {
		return toAppErr(err, "failed to settle the dispute in refund tx", attrs)
	}
	return nil
}

// refundOrder makes the Paid order Refunded, stores its refund and announces
// it.
func (r *RefundRepository) refundOrder(ctx context.Context, tx pgx.Tx, commit entity.RefundCommit, plan entity.RefundPlan, attrs slog.Attr) error {
	if _, err := tx.Exec(ctx, refundOrderTxQuery, string(commit.OrderID), int16(plan.Order.To), statesOf(plan.Order.From)); err != nil {
		return toAppErr(err, "failed to update order status in refund tx", attrs)
	}
	var providerRefundID *string
	if commit.ProviderRefundID != "" {
		providerRefundID = &commit.ProviderRefundID
	}
	if _, err := tx.Exec(ctx, insertOrderRefundTxQuery,
		string(commit.OrderID), int16(commit.Reason), commit.Amount, providerRefundID, commit.RefundTime,
	); err != nil {
		return toAppErr(err, "failed to insert the order refund in refund tx", attrs)
	}
	refunded, err := scanOrder(tx.QueryRow(ctx, orderGetQuery, string(commit.OrderID)))
	if err != nil {
		return toAppErr(err, "failed to read the refunded order in refund tx", attrs)
	}
	return announce(ctx, r.outbox, tx, entity.SubjectOrderRefunded, refunded)
}

// CommitRefund implements [entity.RefundRepository].
//
// The mutations run inside one transaction:
//  1. lock the Order; for a Paid one:
//  2. lock its tickets; UPDATE tickets → Voided (Issued ones) and
//     resale_listings → Cancelled (Listed ones)
//  3. UPDATE settlements → Reversed from the status read (if SettlementID is
//     set), with each split's provider_payout_reversal_id
//  4. UPDATE orders → Refunded; INSERT the order_refunds row and record the
//     ORDER.refunded announcement
//  5. record the settle time of the dispute (if DisputeID is set)
//
// Rows are locked Order, tickets, listings, settlement (see lockOrderQuery).
//
// An Order already Refunded keeps its first refund, tickets and settlement:
// only step 5 runs, once the given settlement is checked to be unmoved.
func (r *RefundRepository) CommitRefund(ctx context.Context, commit entity.RefundCommit) error {
	attrs := slog.String("order_id", string(commit.OrderID))
	if err := checkRefundCommit(commit, attrs); err != nil {
		return err
	}

	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin refund commit transaction")
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(ctx) }()

	status, err := lockOrder(ctx, tx, commit.OrderID)
	if err != nil {
		return err
	}
	if err := r.applyRefund(ctx, tx, status, commit, attrs); err != nil {
		return err
	}
	if err := settleDispute(ctx, tx, commit); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit refund transaction")
	}

	r.db.logger.Info(ctx, "refund committed", attrs,
		slog.String("settlement_id", string(commit.SettlementID)),
		slog.String("reason", commit.Reason.String()),
	)
	return nil
}

// checkUndisputed fails with FailedPrecondition when a cancellation that
// returned no money is for a disputed Order. The caller holds the Order row,
// which a Dispute's Sync also takes, so no Dispute appears before the commit.
// A refund whose money already moved is recorded whatever the disputes are.
func checkUndisputed(ctx context.Context, tx pgx.Tx, commit entity.RefundCommit, attrs slog.Attr) error {
	if commit.Reason != entity.RefundReasonCancellation || commit.ProviderRefundID != "" {
		return nil
	}
	var disputed bool
	if err := tx.QueryRow(ctx, `SELECT `+disputedOrderCondition("$1"), string(commit.OrderID)).Scan(&disputed); err != nil {
		return toAppErr(err, "failed to check the order's disputes in refund tx", attrs)
	}
	if disputed {
		return apperr.New(codes.FailedPrecondition, "the order is disputed; the dispute decides the money", attrs)
	}
	return nil
}

// checkRefundCommit fails with InvalidArgument when the commit lacks what a
// refund records.
func checkRefundCommit(commit entity.RefundCommit, attrs slog.Attr) error {
	if !commit.Reason.IsValid() {
		return apperr.New(codes.InvalidArgument, "the refund reason must be given", attrs)
	}
	if commit.Amount < 0 {
		return apperr.New(codes.InvalidArgument, "the refund amount must not be below 0", attrs)
	}
	if commit.SettlementID != "" && commit.SettlementStatus != entity.SettlementStatusHeld && commit.SettlementStatus != entity.SettlementStatusReleased {
		return apperr.New(codes.InvalidArgument, "a settlement is given as Held or Released", attrs)
	}
	return nil
}

// applyRefund applies the refund to the Order of status, whose row is locked.
func (r *RefundRepository) applyRefund(ctx context.Context, tx pgx.Tx, status entity.OrderStatus, commit entity.RefundCommit, attrs slog.Attr) error {
	switch status {
	case entity.OrderStatusPaid:
		if err := checkUndisputed(ctx, tx, commit, attrs); err != nil {
			return err
		}
		// The entity decides what a refund changes; the statements below apply
		// each change only to rows in the states it names.
		plan := (&entity.Order{ID: commit.OrderID}).RefundPlan()
		if err := voidTicketsAndCancelListings(ctx, tx, commit.OrderID, plan, attrs); err != nil {
			return err
		}
		if err := reverseSettlement(ctx, tx, commit); err != nil {
			return err
		}
		return r.refundOrder(ctx, tx, commit, plan, attrs)
	case entity.OrderStatusRefunded:
		r.db.logger.Info(ctx, "refund not committed: the order is already refunded", attrs)
		return checkSettlementUnmoved(ctx, tx, commit)
	default:
		// Pending or Void: the order was never paid, so a refund recorded
		// against it is an error, not a repeat.
		return apperr.New(codes.FailedPrecondition, "the order was never paid; no refund is recorded", attrs)
	}
}
