package rdb

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
)

// disputedHead and disputedTail enclose the expression naming an Order in the
// SQL condition that the Order is disputed: it has an open (Open, Contested) or
// an unsettled (Accepted, Lost without settle time) Dispute, as
// [entity.IsDisputed] reads it. They and the conditions below are constants, so
// the privileges a statement needs can be read from its text.
const (
	disputedHead = `EXISTS (
		SELECT 1 FROM disputes disputed
		WHERE disputed.order_id = `
	disputedTail = `
		  AND (disputed.status IN (1, 2) OR (disputed.status IN (3, 5) AND disputed.settle_time IS NULL)))`

	orderDisputedQuery          = `SELECT ` + disputedHead + `$1` + disputedTail
	disputedSettlementCondition = disputedHead + `settlements.order_id` + disputedTail
	disputedListedCondition     = disputedHead + `listed.order_id` + disputedTail
)

// lockOrderQuery takes the Order row for update, before any row of the Order
// (Tickets, listings, Settlement) is locked, and reads its status. Every path
// that writes an Order's rows locks in the order Order, Tickets, listings,
// Settlement, so none deadlocks with another.
const lockOrderQuery = `SELECT status FROM orders WHERE id = $1 FOR UPDATE`

// lockOrder runs lockOrderQuery, failing with NotFound when no Order has the
// id.
func lockOrder(ctx context.Context, tx pgx.Tx, orderID entity.OrderID) (entity.OrderStatus, error) {
	var status int16
	if err := tx.QueryRow(ctx, lockOrderQuery, string(orderID)).Scan(&status); err != nil {
		return 0, toAppErr(err, "failed to lock the order", slog.String("order_id", string(orderID)))
	}
	return entity.OrderStatus(status), nil
}

// DisputeProvider is the payment provider side of Disputes. The Stripe and
// no-op providers of package payment implement it.
type DisputeProvider interface {
	// Retrieve reads the dispute as the provider reports it now; NotFound
	// when it has none with the id.
	Retrieve(ctx context.Context, providerDisputeID string) (*entity.ProviderDispute, error)
	// Concede concedes the chargeback to the provider. A chargeback already
	// conceded succeeds; one closed with another outcome, or that the provider
	// no longer lets the platform concede, fails with FailedPrecondition.
	Concede(ctx context.Context, providerDisputeID string) error
	// SubmitEvidence submits the evidence as final. A dispute whose evidence
	// the provider already took succeeds without submitting again; one closed
	// or, for an inquiry, escalated, or that accepts no evidence, fails with
	// FailedPrecondition.
	SubmitEvidence(ctx context.Context, providerDisputeID string, inquiry bool, evidence *entity.DisputeEvidence) error
}

// DisputeRepository implements [entity.DisputeRepository]: the Disputes in the
// disputes table, answered at the payment provider.
type DisputeRepository struct {
	db       *Database
	provider DisputeProvider
}

// Compile-time interface compliance check.
var _ entity.DisputeRepository = (*DisputeRepository)(nil)

// NewDisputeRepository creates a DisputeRepository over the payment provider.
func NewDisputeRepository(db *Database, provider DisputeProvider) *DisputeRepository {
	return &DisputeRepository{db: db, provider: provider}
}

const (
	disputeColumns = `id, order_id, provider_dispute_id, inquiry, reason, amount, status,
		evidence_due_time, open_time, settle_time, provider_payout_reversal_ids`

	disputeGetQuery             = `SELECT ` + disputeColumns + ` FROM disputes WHERE id = $1`
	disputeGetByProviderIDQuery = `SELECT ` + disputeColumns + ` FROM disputes WHERE provider_dispute_id = $1 FOR UPDATE`
	disputeListByOrderQuery     = `SELECT ` + disputeColumns + ` FROM disputes WHERE order_id = $1 ORDER BY open_time, id`

	disputeInsertQuery = `
		INSERT INTO disputes (id, order_id, provider_dispute_id, inquiry, reason, amount, status,
			evidence_due_time, open_time)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`

	disputeSyncQuery = `
		UPDATE disputes
		SET inquiry = $2, reason = $3, amount = $4, status = $5,
		    evidence_due_time = $6
		WHERE id = $1
	`

	disputeAcceptQuery = `
		UPDATE disputes SET status = 3
		WHERE id = $1 AND (status = 1 OR (status = 2 AND inquiry))
	`

	// disputeContestQuery matches the inquiry the evidence was submitted for,
	// so an escalation recorded meanwhile stays Open for its own answer.
	disputeContestQuery = `
		UPDATE disputes SET status = 2
		WHERE id = $1 AND status = 1 AND inquiry = $2
	`

	// disputeSettleQuery records the settle time of a Lost or Accepted Dispute
	// once.
	disputeSettleQuery = `
		UPDATE disputes SET settle_time = $2, provider_payout_reversal_ids = $3
		WHERE id = $1 AND status IN (3, 5) AND settle_time IS NULL
	`
)

// Sync implements [entity.DisputeRepository]. It reads the provider first,
// holding no lock across the call, then writes under the Order's row lock.
func (r *DisputeRepository) Sync(ctx context.Context, orderID entity.OrderID, providerDisputeID string) (*entity.Dispute, bool, error) {
	attrs := []slog.Attr{slog.String("order_id", string(orderID)), slog.String("provider_dispute_id", providerDisputeID)}
	reported, err := r.provider.Retrieve(ctx, providerDisputeID)
	if err != nil {
		return nil, false, err
	}

	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return nil, false, toAppErr(err, "failed to begin dispute sync transaction", attrs...)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := lockOrder(ctx, tx, orderID); err != nil {
		return nil, false, err
	}
	var escalated bool
	d, err := scanDispute(tx.QueryRow(ctx, disputeGetByProviderIDQuery, providerDisputeID))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		d = entity.NewDispute(orderID, providerDisputeID, reported)
		if err := d.Validate(); err != nil {
			return nil, false, err
		}
		if _, err := tx.Exec(ctx, disputeInsertQuery,
			string(d.ID), string(d.OrderID), d.ProviderDisputeID, d.Inquiry, int16(d.Reason), d.Amount, int16(d.Status),
			d.EvidenceDueTime, d.OpenTime,
		); err != nil {
			return nil, false, toAppErr(err, "failed to insert the dispute", attrs...)
		}
	case err != nil:
		return nil, false, toAppErr(err, "failed to read the dispute", attrs...)
	case d.OrderID != orderID:
		return nil, false, apperr.New(codes.NotFound, "the order has no such dispute", attrs...)
	default:
		var changed bool
		escalated, changed, err = d.SyncWith(reported)
		if err != nil {
			return nil, false, err
		}
		if !changed {
			return d, false, nil
		}
		if _, err := tx.Exec(ctx, disputeSyncQuery,
			string(d.ID), d.Inquiry, int16(d.Reason), d.Amount, int16(d.Status),
			d.EvidenceDueTime,
		); err != nil {
			return nil, false, toAppErr(err, "failed to update the dispute", attrs...)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, toAppErr(err, "failed to commit dispute sync", attrs...)
	}
	return d, escalated, nil
}

// Get implements [entity.DisputeRepository].
func (r *DisputeRepository) Get(ctx context.Context, id entity.DisputeID) (*entity.Dispute, error) {
	d, err := scanDispute(r.db.Pool.QueryRow(ctx, disputeGetQuery, string(id)))
	if err != nil {
		return nil, toAppErr(err, "failed to get dispute", slog.String("dispute_id", string(id)))
	}
	return d, nil
}

// ListByOrder implements [entity.DisputeRepository].
func (r *DisputeRepository) ListByOrder(ctx context.Context, orderID entity.OrderID) ([]*entity.Dispute, error) {
	return listDisputesByOrder(ctx, r.db.Pool, orderID)
}

// rowsQuerier is satisfied by the pool and by a transaction.
type rowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func listDisputesByOrder(ctx context.Context, q rowsQuerier, orderID entity.OrderID) ([]*entity.Dispute, error) {
	attrs := slog.String("order_id", string(orderID))
	rows, err := q.Query(ctx, disputeListByOrderQuery, string(orderID))
	if err != nil {
		return nil, toAppErr(err, "failed to list disputes by order", attrs)
	}
	defer rows.Close()
	disputes := []*entity.Dispute{}
	for rows.Next() {
		d, err := scanDispute(rows)
		if err != nil {
			return nil, toAppErr(err, "failed to scan dispute", attrs)
		}
		disputes = append(disputes, d)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "disputes iteration ended with error", attrs)
	}
	return disputes, nil
}

// Accept implements [entity.DisputeRepository].
func (r *DisputeRepository) Accept(ctx context.Context, id entity.DisputeID) error {
	d, err := r.Get(ctx, id)
	if err != nil {
		return err
	}
	attrs := slog.String("dispute_id", string(id))
	if repeat, err := d.CheckAccept(); err != nil || repeat {
		return err
	}
	if !d.Inquiry {
		if err := r.provider.Concede(ctx, d.ProviderDisputeID); err != nil {
			return err
		}
	}
	tag, err := r.db.Pool.Exec(ctx, disputeAcceptQuery, string(id))
	if err != nil {
		return toAppErr(err, "failed to record the dispute accepted", attrs)
	}
	if tag.RowsAffected() == 0 {
		return r.expectStatus(ctx, id, entity.DisputeStatusAccepted)
	}
	return nil
}

// SubmitEvidence implements [entity.DisputeRepository].
func (r *DisputeRepository) SubmitEvidence(ctx context.Context, id entity.DisputeID, evidence *entity.DisputeEvidence) error {
	d, err := r.Get(ctx, id)
	if err != nil {
		return err
	}
	attrs := slog.String("dispute_id", string(id))
	if repeat, err := d.CheckSubmitEvidence(); err != nil || repeat {
		return err
	}
	if err := r.provider.SubmitEvidence(ctx, d.ProviderDisputeID, d.Inquiry, evidence); err != nil {
		return err
	}
	tag, err := r.db.Pool.Exec(ctx, disputeContestQuery, string(id), d.Inquiry)
	if err != nil {
		return toAppErr(err, "failed to record the dispute contested", attrs)
	}
	if tag.RowsAffected() == 0 {
		return r.expectStatus(ctx, id, entity.DisputeStatusContested)
	}
	return nil
}

// Concede implements [entity.DisputeRepository].
func (r *DisputeRepository) Concede(ctx context.Context, id entity.DisputeID) error {
	d, err := r.Get(ctx, id)
	if err != nil {
		return err
	}
	if repeat, err := d.CheckAccept(); err != nil || repeat || d.Inquiry {
		return err
	}
	return r.provider.Concede(ctx, d.ProviderDisputeID)
}

// RecordAccepted implements [entity.DisputeRepository].
func (r *DisputeRepository) RecordAccepted(ctx context.Context, id entity.DisputeID) error {
	d, err := r.Get(ctx, id)
	if err != nil {
		return err
	}
	if repeat, err := d.CheckAccept(); err != nil || repeat {
		return err
	}
	tag, err := r.db.Pool.Exec(ctx, disputeAcceptQuery, string(id))
	if err != nil {
		return toAppErr(err, "failed to record the dispute accepted", slog.String("dispute_id", string(id)))
	}
	if tag.RowsAffected() == 0 {
		return r.expectStatus(ctx, id, entity.DisputeStatusAccepted)
	}
	return nil
}

// SendEvidence implements [entity.DisputeRepository].
func (r *DisputeRepository) SendEvidence(ctx context.Context, id entity.DisputeID, evidence *entity.DisputeEvidence) (bool, error) {
	d, err := r.Get(ctx, id)
	if err != nil {
		return false, err
	}
	if repeat, err := d.CheckSubmitEvidence(); err != nil || repeat {
		return d.Inquiry, err
	}
	return d.Inquiry, r.provider.SubmitEvidence(ctx, d.ProviderDisputeID, d.Inquiry, evidence)
}

// RecordContested implements [entity.DisputeRepository].
func (r *DisputeRepository) RecordContested(ctx context.Context, id entity.DisputeID, inquiry bool) error {
	d, err := r.Get(ctx, id)
	if err != nil {
		return err
	}
	if repeat, err := d.CheckSubmitEvidence(); err != nil || repeat {
		return err
	}
	tag, err := r.db.Pool.Exec(ctx, disputeContestQuery, string(id), inquiry)
	if err != nil {
		return toAppErr(err, "failed to record the dispute contested", slog.String("dispute_id", string(id)))
	}
	if tag.RowsAffected() == 0 {
		return r.expectStatus(ctx, id, entity.DisputeStatusContested)
	}
	return nil
}

// expectStatus succeeds when a concurrent writer already made the Dispute
// want, and fails with FailedPrecondition otherwise.
func (r *DisputeRepository) expectStatus(ctx context.Context, id entity.DisputeID, want entity.DisputeStatus) error {
	d, err := r.Get(ctx, id)
	if err != nil {
		return err
	}
	if d.Status != want {
		return apperr.New(codes.FailedPrecondition, "the dispute was changed concurrently",
			slog.String("dispute_id", string(id)), slog.String("status", d.Status.String()))
	}
	return nil
}

// MarkSettled implements [entity.DisputeRepository].
func (r *DisputeRepository) MarkSettled(ctx context.Context, id entity.DisputeID, settleTime time.Time, providerPayoutReversalIDs []string) error {
	attrs := slog.String("dispute_id", string(id))
	if providerPayoutReversalIDs == nil {
		providerPayoutReversalIDs = []string{}
	}
	tag, err := r.db.Pool.Exec(ctx, disputeSettleQuery, string(id), settleTime, providerPayoutReversalIDs)
	if err != nil {
		return toAppErr(err, "failed to mark the dispute settled", attrs)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	d, err := r.Get(ctx, id)
	if err != nil {
		return err
	}
	if repeat, err := d.CheckSettleBy(d.OrderID); err != nil || repeat {
		return err
	}
	return apperr.New(codes.FailedPrecondition, "the dispute was changed concurrently", attrs, slog.String("status", d.Status.String()))
}

// scanDispute maps one row of disputeColumns.
func scanDispute(row pgx.Row) (*entity.Dispute, error) {
	var (
		d                   entity.Dispute
		id, orderID         string
		reason, status      int16
		dueTime, settleTime sql.NullTime
		reversalIDs         []string
	)
	if err := row.Scan(&id, &orderID, &d.ProviderDisputeID, &d.Inquiry, &reason, &d.Amount, &status,
		&dueTime, &d.OpenTime, &settleTime, &reversalIDs); err != nil {
		return nil, err
	}
	d.ID = entity.DisputeID(id)
	d.OrderID = entity.OrderID(orderID)
	d.Reason = entity.DisputeReason(reason)
	d.Status = entity.DisputeStatus(status)
	d.EvidenceDueTime = optionalTime(dueTime)
	d.SettleTime = optionalTime(settleTime)
	if len(reversalIDs) > 0 {
		d.ProviderPayoutReversalIDs = reversalIDs
	}
	return &d, nil
}
