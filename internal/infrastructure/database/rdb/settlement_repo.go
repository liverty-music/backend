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

// SettlementRepository is the PostgreSQL part of entity.SettlementRepository;
// package repository adds the payment provider part.
type SettlementRepository struct {
	db *Database
}

// NewSettlementRepository creates a new settlement repository instance.
func NewSettlementRepository(db *Database) *SettlementRepository {
	return &SettlementRepository{db: db}
}

const (
	settlementColumns = `id, order_id, organizer_id, event_id, provider_charge_id, status, release_time, create_time, release_claim`

	getSettlementByOrderIDQuery = `
		SELECT ` + settlementColumns + `
		FROM settlements WHERE order_id = $1
	`

	// listHeldSettlementsQuery returns all settlements in Held status.
	// The splits are fetched separately via listSplitsBySettlementIDsQuery.
	listHeldSettlementsQuery = `
		SELECT ` + settlementColumns + `
		FROM settlements
		WHERE status = 1
		ORDER BY create_time
	`

	listReleasingSettlementsQuery = `
		SELECT ` + settlementColumns + `
		FROM settlements
		WHERE status = 4
		ORDER BY create_time
	`

	listSplitsBySettlementIDsQuery = `
		SELECT settlement_id, payee_organizer_id, amount, provider_payout_id, provider_payout_reversal_id
		FROM settlement_splits
		WHERE settlement_id = ANY($1::uuid[])
		ORDER BY settlement_id
	`

	// markReleasedSettlementQuery makes the Settlement Releasing under the
	// claim $4 Released.
	markReleasedSettlementQuery = `
		UPDATE settlements
		SET status      = 2,
		    provider_charge_id  = $2,
		    release_time = $3
		WHERE id = $1 AND status = 4 AND release_claim = $4
	`

	// releasedUnderClaimQuery reads whether the Settlement is already Released
	// under the claim.
	releasedUnderClaimQuery = `
		SELECT status = 2 AND release_claim = $2 FROM settlements WHERE id = $1
	`

	unclaimSettlementQuery = `
		UPDATE settlements SET status = 1, release_claim = NULL
		WHERE id = $1 AND status = 4 AND release_claim = $2
		  AND NOT EXISTS (
		    SELECT 1 FROM settlement_splits sp
		    WHERE sp.settlement_id = settlements.id AND sp.provider_payout_id IS NOT NULL)
	`

	lockSettlementByIDQuery = `
		SELECT ` + settlementColumns + `
		FROM settlements WHERE id = $1 FOR UPDATE
	`

	settlementOrderIDQuery = `SELECT order_id FROM settlements WHERE id = $1`

	countResoldTicketsByOrderQuery = `
		SELECT count(*) FROM resale_listings rl
		JOIN tickets t ON t.id = rl.ticket_id
		WHERE t.order_id = $1 AND rl.status = 2
	`

	reverseHeldSettlementQuery = `UPDATE settlements SET status = 3 WHERE id = $1 AND status = 1`

	lowerSplitQuery = `
		UPDATE settlement_splits SET amount = $3
		WHERE settlement_id = $1 AND payee_organizer_id = $2
	`

	upsertSplitProviderPayoutIDQuery = `
		UPDATE settlement_splits
		SET provider_payout_id = $3
		WHERE settlement_id = $1 AND payee_organizer_id = $2
	`
)

// claimSettlementQuery makes a Held Settlement of an Order that is not
// disputed Releasing under the claim. The dispute check takes no lock: a
// Dispute recorded after the claim lets that payout go ahead, and its settlement
// claws it back if it is lost.
var claimSettlementQuery = `
	UPDATE settlements SET status = 4, release_claim = $2
	WHERE id = $1 AND status = 1 AND NOT ` + disputedOrderCondition("settlements.order_id")

// GetByOrderID implements [entity.SettlementRepository].
func (r *SettlementRepository) GetByOrderID(ctx context.Context, orderID entity.OrderID) (*entity.Settlement, error) {
	row := r.db.Pool.QueryRow(ctx, getSettlementByOrderIDQuery, string(orderID))
	s, err := scanSettlement(row)
	if err != nil {
		return nil, toAppErr(err, "failed to get settlement by order id",
			slog.String("order_id", string(orderID)))
	}
	splits, err := r.loadSplits(ctx, []string{string(s.ID)})
	if err != nil {
		return nil, err
	}
	s.Splits = splits[string(s.ID)]
	return s, nil
}

// ListHeld implements [entity.SettlementRepository].
func (r *SettlementRepository) ListHeld(ctx context.Context) ([]*entity.Settlement, error) {
	return r.list(ctx, listHeldSettlementsQuery)
}

// list returns the settlements the query selects, with their splits.
func (r *SettlementRepository) list(ctx context.Context, query string) ([]*entity.Settlement, error) {
	rows, err := r.db.Pool.Query(ctx, query)
	if err != nil {
		return nil, toAppErr(err, "failed to list settlements")
	}
	defer rows.Close()

	var settlements []*entity.Settlement
	var ids []string
	for rows.Next() {
		s, err := scanSettlement(rows)
		if err != nil {
			return nil, toAppErr(err, "failed to scan settlement")
		}
		settlements = append(settlements, s)
		ids = append(ids, string(s.ID))
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "settlements iteration error")
	}

	if len(ids) == 0 {
		return settlements, nil
	}

	// Bulk-load splits for all returned settlements.
	splitsByID, err := r.loadSplits(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, s := range settlements {
		s.Splits = splitsByID[string(s.ID)]
	}
	return settlements, nil
}

// Claim implements [entity.SettlementRepository].
func (r *SettlementRepository) Claim(ctx context.Context, id entity.SettlementID, releaseClaim string) error {
	tag, err := r.db.Pool.Exec(ctx, claimSettlementQuery, string(id), releaseClaim)
	if err != nil {
		return toAppErr(err, "failed to claim settlement", slog.String("settlement_id", string(id)))
	}
	if tag.RowsAffected() == 0 {
		return apperr.New(codes.FailedPrecondition, "the settlement is not held, or its order is disputed",
			slog.String("settlement_id", string(id)))
	}
	return nil
}

// Unclaim implements [entity.SettlementRepository].
func (r *SettlementRepository) Unclaim(ctx context.Context, id entity.SettlementID, releaseClaim string) error {
	tag, err := r.db.Pool.Exec(ctx, unclaimSettlementQuery, string(id), releaseClaim)
	if err != nil {
		return toAppErr(err, "failed to unclaim settlement", slog.String("settlement_id", string(id)))
	}
	if tag.RowsAffected() == 0 {
		return apperr.New(codes.FailedPrecondition, "the settlement is not releasing under the claim, or a split was paid",
			slog.String("settlement_id", string(id)))
	}
	return nil
}

// ListReleasing implements [entity.SettlementRepository].
func (r *SettlementRepository) ListReleasing(ctx context.Context) ([]*entity.Settlement, error) {
	return r.list(ctx, listReleasingSettlementsQuery)
}

// MarkReleased implements [entity.SettlementRepository].
//
// The status flip and every split's provider_payout_id update run inside one pgx
// transaction, so a failure partway through (e.g. a split update violating a
// constraint) rolls back the whole operation and leaves the settlement
// Releasing — never Released with a split missing its payout.
func (r *SettlementRepository) MarkReleased(ctx context.Context, id entity.SettlementID, releaseClaim, providerChargeID string, releasedAt time.Time, splits []entity.SettlementSplit) error {
	attrs := slog.String("settlement_id", string(id))
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin mark-released transaction", attrs)
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, markReleasedSettlementQuery,
		string(id), providerChargeID, releasedAt, releaseClaim)
	if err != nil {
		return toAppErr(err, "failed to mark settlement released", attrs)
	}
	if tag.RowsAffected() == 0 {
		return r.checkAlreadyReleased(ctx, id, releaseClaim, splits)
	}

	// Persist the provider_payout_id for each split, in the same transaction as the
	// status flip above.
	for _, split := range splits {
		if _, err := tx.Exec(ctx, upsertSplitProviderPayoutIDQuery,
			string(id), split.PayeeOrganizerID, split.ProviderPayoutID); err != nil {
			return toAppErr(err, "failed to update split transfer ref", attrs,
				slog.String("payee_organizer_id", split.PayeeOrganizerID))
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit mark-released transaction", attrs)
	}
	return nil
}

// checkAlreadyReleased succeeds when the release was recorded before and its
// caller did not learn it: the Settlement is Released under the claim with the
// same provider payout IDs. It fails with FailedPrecondition otherwise.
func (r *SettlementRepository) checkAlreadyReleased(ctx context.Context, id entity.SettlementID, releaseClaim string, splits []entity.SettlementSplit) error {
	attrs := slog.String("settlement_id", string(id))
	notReleasing := apperr.New(codes.FailedPrecondition, "the settlement is not releasing under the claim", attrs)

	var released bool
	err := r.db.Pool.QueryRow(ctx, releasedUnderClaimQuery, string(id), releaseClaim).Scan(&released)
	if errors.Is(err, pgx.ErrNoRows) {
		return notReleasing
	}
	if err != nil {
		return toAppErr(err, "failed to read the settlement release", attrs)
	}
	if !released {
		return notReleasing
	}
	stored, err := r.loadSplits(ctx, []string{string(id)})
	if err != nil {
		return err
	}
	paid := make(map[string]string, len(stored[string(id)]))
	for _, split := range stored[string(id)] {
		paid[split.PayeeOrganizerID] = split.ProviderPayoutID
	}
	for _, split := range splits {
		if paid[split.PayeeOrganizerID] != split.ProviderPayoutID {
			return notReleasing
		}
	}
	return nil
}

// GiveUpDisputedShare implements [entity.SettlementRepository]. It locks the
// Order row, then the Settlement.
func (r *SettlementRepository) GiveUpDisputedShare(ctx context.Context, id entity.SettlementID, disputeID entity.DisputeID, settleTime time.Time) error {
	attrs := slog.String("settlement_id", string(id))
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin give-up-disputed-share transaction", attrs)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	in, err := lockDisputedShare(ctx, tx, id, disputeID)
	if err != nil {
		return err
	}
	if in.dispute.SettleTime != nil {
		return nil
	}
	s := in.settlement
	if err := s.GiveUpDisputedShare(in.dispute, s.SharesAfter(in.order, in.resold, in.disputes)); err != nil {
		return err
	}
	if s.Status == entity.SettlementStatusReversed {
		if _, err := tx.Exec(ctx, reverseHeldSettlementQuery, string(id)); err != nil {
			return toAppErr(err, "failed to reverse the settlement", attrs)
		}
	}
	for _, split := range s.Splits {
		if _, err := tx.Exec(ctx, lowerSplitQuery, string(id), split.PayeeOrganizerID, split.Amount); err != nil {
			return toAppErr(err, "failed to lower a settlement split", attrs)
		}
	}
	if _, err := tx.Exec(ctx, disputeSettleQuery, string(disputeID), settleTime, []string{}); err != nil {
		return toAppErr(err, "failed to mark the dispute settled", attrs)
	}
	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit give-up-disputed-share", attrs)
	}
	return nil
}

// disputedShare is what giving up the disputed share of a Settlement reads.
type disputedShare struct {
	order      *entity.Order
	settlement *entity.Settlement
	disputes   []*entity.Dispute
	dispute    *entity.Dispute
	resold     int
}

// lockDisputedShare locks the Order row of the Settlement, then the
// Settlement, and reads what the share of the Dispute is computed from.
func lockDisputedShare(ctx context.Context, tx pgx.Tx, id entity.SettlementID, disputeID entity.DisputeID) (*disputedShare, error) {
	attrs := slog.String("settlement_id", string(id))
	var orderID string
	if err := tx.QueryRow(ctx, settlementOrderIDQuery, string(id)).Scan(&orderID); err != nil {
		return nil, toAppErr(err, "failed to find the settlement", attrs)
	}
	if _, err := lockOrder(ctx, tx, entity.OrderID(orderID)); err != nil {
		return nil, err
	}
	var (
		out disputedShare
		err error
	)
	if out.order, err = scanOrder(tx.QueryRow(ctx, orderGetQuery, orderID)); err != nil {
		return nil, toAppErr(err, "failed to read the order of the settlement", attrs)
	}
	if out.settlement, err = scanSettlement(tx.QueryRow(ctx, lockSettlementByIDQuery, string(id))); err != nil {
		return nil, toAppErr(err, "failed to lock the settlement", attrs)
	}
	splits, err := loadSplits(ctx, tx, []string{string(id)})
	if err != nil {
		return nil, err
	}
	out.settlement.Splits = splits[string(id)]
	if out.disputes, err = listDisputesByOrder(ctx, tx, out.order.ID); err != nil {
		return nil, err
	}
	for _, d := range out.disputes {
		if d.ID == disputeID {
			out.dispute = d
		}
	}
	if out.dispute == nil {
		return nil, apperr.New(codes.NotFound, "the order has no such dispute", attrs, slog.String("dispute_id", string(disputeID)))
	}
	if err := tx.QueryRow(ctx, countResoldTicketsByOrderQuery, orderID).Scan(&out.resold); err != nil {
		return nil, toAppErr(err, "failed to count the resold tickets", attrs)
	}
	return &out, nil
}

// loadSplits bulk-fetches splits for the given settlement ids.
// Returns a map of settlement_id → []SettlementSplit.
func (r *SettlementRepository) loadSplits(ctx context.Context, ids []string) (map[string][]entity.SettlementSplit, error) {
	return loadSplits(ctx, r.db.Pool, ids)
}

// loadSplits reads the splits through q, the pool or a transaction.
func loadSplits(ctx context.Context, q rowsQuerier, ids []string) (map[string][]entity.SettlementSplit, error) {
	rows, err := q.Query(ctx, listSplitsBySettlementIDsQuery, ids)
	if err != nil {
		return nil, toAppErr(err, "failed to load settlement splits")
	}
	defer rows.Close()

	result := make(map[string][]entity.SettlementSplit, len(ids))
	for rows.Next() {
		var (
			settlementID             string
			split                    entity.SettlementSplit
			providerPayoutID         sql.NullString
			providerPayoutReversalID sql.NullString
		)
		if err := rows.Scan(
			&settlementID,
			&split.PayeeOrganizerID,
			&split.Amount,
			&providerPayoutID,
			&providerPayoutReversalID,
		); err != nil {
			return nil, toAppErr(err, "failed to scan settlement split")
		}
		if providerPayoutID.Valid {
			split.ProviderPayoutID = providerPayoutID.String
		}
		if providerPayoutReversalID.Valid {
			split.ProviderPayoutReversalID = providerPayoutReversalID.String
		}
		result[settlementID] = append(result[settlementID], split)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "settlement splits iteration error")
	}
	return result, nil
}

// settlementScanner is satisfied by both pgx.Row and pgx.Rows so scanSettlement
// works for single-row and multi-row reads.
type settlementScanner interface {
	Scan(dest ...any) error
}

// scanSettlement maps one settlements row into an entity.Settlement.
// Splits are not populated here; callers must call loadSplits separately.
func scanSettlement(s settlementScanner) (*entity.Settlement, error) {
	var (
		st               entity.Settlement
		id               string
		orderID          string
		providerChargeID sql.NullString
		releasedAt       sql.NullTime
		status           int16
		releaseClaim     sql.NullString
	)
	if err := s.Scan(
		&id,
		&orderID,
		&st.OrganizerID,
		&st.EventID,
		&providerChargeID,
		&status,
		&releasedAt,
		&st.CreateTime,
		&releaseClaim,
	); err != nil {
		return nil, err
	}
	st.ID = entity.SettlementID(id)
	st.OrderID = entity.OrderID(orderID)
	st.Status = entity.SettlementStatus(status)
	if providerChargeID.Valid {
		st.ProviderChargeID = providerChargeID.String
	}
	if releasedAt.Valid {
		st.ReleaseTime = releasedAt.Time
	}
	if releaseClaim.Valid {
		st.ReleaseClaim = releaseClaim.String
	}
	return &st, nil
}
