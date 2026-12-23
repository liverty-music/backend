package rdb_test

import (
	"context"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedOrderForSettlement issues the Pending Order of the Won lottery entry
// with its Held settlement, atomically, via IssuanceRepository.Issue, which
// makes the Order Paid and stores its Settlement together (backend#468).
// Returns the Paid Order and the Settlement so callers can exercise
// ListHeld/MarkReleased against a real settlement row.
func seedOrderForSettlement(
	t *testing.T, db *rdb.Database,
	issuanceRepo *rdb.IssuanceRepository,
	lotteryEntryID entity.LotteryEntryID,
	organizerID, eventID string,
	settledAt time.Time,
) (*entity.Order, *entity.Settlement) {
	t.Helper()
	ctx := context.Background()
	order, err := rdb.NewOrderRepository(db).GetByLotteryEntryID(ctx, lotteryEntryID)
	require.NoError(t, err)
	order.Payment = entity.Payment{
		Provider:          entity.PaymentProviderStripe,
		ProviderPaymentID: "pi_settlement_itest_" + entity.NewID(),
		CardBrand:         "visa",
		CardLast4:         "4242",
	}
	order.PayTime = &settledAt
	settlement := &entity.Settlement{
		ID:          entity.SettlementID(entity.NewID()),
		OrderID:     order.ID,
		OrganizerID: organizerID,
		EventID:     eventID,
		Status:      entity.SettlementStatusHeld,
		CreateTime:  settledAt,
	}
	require.NoError(t, issuanceRepo.Issue(ctx, order, nil, settlement))
	order.Status = entity.OrderStatusPaid
	return order, settlement
}

// seedWonEntryForSettlement stores a Won lottery entry of userID for 2
// tickets of the stock, with its Pending Order, and returns the entry's id.
func seedWonEntryForSettlement(t *testing.T, db *rdb.Database, f *stockFixture, userID string) entity.LotteryEntryID {
	t.Helper()
	return seedLotteryEntryWithState(t, db, f, userID, entity.LotteryEntryStateWon, 2)
}

// insertSettlementSplit inserts a settlement_splits row directly, since no
// repository method creates splits yet (they are seeded by the payout
// sweeper's splits engine, out of scope here).
func insertSettlementSplit(t *testing.T, db *rdb.Database, id entity.SettlementID, payeeOrganizerID string, amount int64) {
	t.Helper()
	_, err := db.Pool.Exec(context.Background(),
		`INSERT INTO settlement_splits (settlement_id, payee_organizer_id, amount) VALUES ($1, $2, $3)`,
		string(id), payeeOrganizerID, amount,
	)
	require.NoError(t, err)
}

// TestSettlementRepository_Integration exercises the Settlement payout
// persistence against a real local Postgres: the Held settlement Order.Issue
// stores with the Paid Order (backend#468), ListHeld, and MarkReleased — both the happy path
// and, per #477, the atomicity of the status flip together with every
// split's provider_payout_id update.
func TestSettlementRepository_Integration(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()

	issuanceRepo := rdb.NewIssuanceRepository(db, testAnnouncer)
	settlementRepo := rdb.NewSettlementRepository(db)

	eventID := seedPublishedEvent(t, db)
	stock := seedStockForEvent(t, db, eventID, entity.TicketSaleMethodLottery, 100, 4)
	userID := seedUser(t, db, "settlement-fan", entity.NewID()+"@example.test", entity.NewID())
	entryID := seedWonEntryForSettlement(t, db, stock, userID)

	organizerID := entity.NewID()
	settledAt := time.Date(2026, 9, 13, 12, 30, 0, 0, time.UTC)

	// -- Order.Issue creates the Held settlement atomically with the Order
	//    (backend#468). --
	_, created := seedOrderForSettlement(t, db, issuanceRepo, entryID, organizerID, eventID, settledAt)
	assert.Equal(t, entity.SettlementStatusHeld, created.Status)

	// -- ListHeld includes the freshly created settlement. --
	held, err := settlementRepo.ListHeld(ctx)
	require.NoError(t, err)
	var found bool
	for _, h := range held {
		if h.ID == created.ID {
			found = true
		}
	}
	assert.True(t, found, "Held settlement must appear in ListHeld")

	// claim makes the settlement Releasing under a new claim.
	claim := func(t *testing.T, id entity.SettlementID) string {
		t.Helper()
		claim := entity.NewID()
		require.NoError(t, settlementRepo.Claim(ctx, id, claim))
		return claim
	}

	// @spec components/entity/settlement/mark-released "Releasing settlement released"
	// @spec components/entity/settlement/mark-released "Recorded before a lost response"
	// @spec components/entity/settlement/mark-released "Not claimed"
	t.Run("MarkReleased records a releasing settlement once", func(t *testing.T) {
		payeeID := entity.NewID()
		insertSettlementSplit(t, db, created.ID, payeeID, 8000)
		releasedAt := settledAt.Add(48 * time.Hour)
		splits := []entity.SettlementSplit{{PayeeOrganizerID: payeeID, Amount: 8000, ProviderPayoutID: "tr_settlement_itest"}}

		// A Held settlement is not claimed.
		err := settlementRepo.MarkReleased(ctx, created.ID, entity.NewID(), "ch_held", releasedAt, splits)
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)

		releaseClaim := claim(t, created.ID)
		// @spec components/entity/settlement "Releasing settlement"
		assert.ErrorIs(t, settlementRepo.Claim(ctx, created.ID, entity.NewID()), apperr.ErrFailedPrecondition, "a releasing settlement is not claimed again")
		err = settlementRepo.MarkReleased(ctx, created.ID, entity.NewID(), "ch_other_claim", releasedAt, splits)
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition, "another claim records nothing")

		require.NoError(t, settlementRepo.MarkReleased(ctx, created.ID, releaseClaim, "ch_settlement_itest", releasedAt, splits))

		got, err := settlementRepo.GetByOrderID(ctx, created.OrderID)
		require.NoError(t, err)
		assert.Equal(t, entity.SettlementStatusReleased, got.Status)
		assert.Equal(t, releaseClaim, got.ReleaseClaim)
		assert.Equal(t, "ch_settlement_itest", got.ProviderChargeID)
		require.Len(t, got.Splits, 1)
		assert.Equal(t, "tr_settlement_itest", got.Splits[0].ProviderPayoutID)

		// The record written again under the claim succeeds and changes nothing.
		require.NoError(t, settlementRepo.MarkReleased(ctx, created.ID, releaseClaim, "ch_settlement_itest", releasedAt.Add(time.Hour), splits))
		again, err := settlementRepo.GetByOrderID(ctx, created.OrderID)
		require.NoError(t, err)
		assert.True(t, releasedAt.Equal(again.ReleaseTime), "the first record is kept")

		// Other payouts under the claim are refused.
		other := []entity.SettlementSplit{{PayeeOrganizerID: payeeID, Amount: 8000, ProviderPayoutID: "tr_other"}}
		err = settlementRepo.MarkReleased(ctx, created.ID, releaseClaim, "ch_settlement_itest", releasedAt, other)
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		_, err = db.Pool.Exec(ctx, `UPDATE settlements SET status = 3 WHERE id = $1`, string(created.ID))
		require.NoError(t, err)
		err = settlementRepo.MarkReleased(ctx, created.ID, releaseClaim, "ch_settlement_itest", releasedAt, splits)
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition, "a reversed settlement is not claimed")
		// @spec components/entity/settlement "Reversed settlement"
		assert.ErrorIs(t, settlementRepo.Claim(ctx, created.ID, entity.NewID()), apperr.ErrFailedPrecondition, "a reversed settlement is not releasable")
	})

	// @spec components/entity/settlement/mark-released "Unknown id"
	t.Run("MarkReleased on an unknown id fails with FailedPrecondition", func(t *testing.T) {
		err := settlementRepo.MarkReleased(ctx, entity.SettlementID(entity.NewID()), entity.NewID(), "ch_unknown", settledAt, nil)
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	// #477: a failing split update must roll back the whole MarkReleased,
	// leaving the settlement Releasing with no split touched (atomicity).
	// @spec components/entity/settlement/mark-released "Failure changes nothing"
	t.Run("MarkReleased rolls back the status flip when a split update fails", func(t *testing.T) {
		// A fresh user keeps one entry per user, sale and event.
		otherUserID := seedUser(t, db, "settlement-fan-2", entity.NewID()+"@example.test", entity.NewID())
		otherEntryID := seedWonEntryForSettlement(t, db, stock, otherUserID)
		_, created := seedOrderForSettlement(t, db, issuanceRepo, otherEntryID, organizerID, eventID, settledAt)

		payeeOK := entity.NewID()
		payeeBad := entity.NewID()
		insertSettlementSplit(t, db, created.ID, payeeOK, 3000)
		insertSettlementSplit(t, db, created.ID, payeeBad, 5000)
		releaseClaim := claim(t, created.ID)

		releasedAt := settledAt.Add(48 * time.Hour)
		// The first split's provider_payout_id update would succeed; the second's
		// empty ProviderPayoutID violates chk_settlement_splits_provider_payout_id_not_empty,
		// forcing the whole transaction to roll back.
		err := settlementRepo.MarkReleased(ctx, created.ID, releaseClaim, "ch_should_not_persist", releasedAt, []entity.SettlementSplit{
			{PayeeOrganizerID: payeeOK, Amount: 3000, ProviderPayoutID: "tr_would_succeed"},
			{PayeeOrganizerID: payeeBad, Amount: 5000, ProviderPayoutID: ""},
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, apperr.ErrInvalidArgument, "a split constraint violation must surface as InvalidArgument")

		got, err := settlementRepo.GetByOrderID(ctx, created.OrderID)
		require.NoError(t, err)
		assert.Equal(t, entity.SettlementStatusReleasing, got.Status, "settlement must stay Releasing when the split update fails")
		assert.Empty(t, got.ProviderChargeID, "provider_charge_id must not be persisted on rollback")
		assert.True(t, got.ReleaseTime.IsZero(), "release_time must not be persisted on rollback")
		require.Len(t, got.Splits, 2)
		for _, split := range got.Splits {
			assert.Empty(t, split.ProviderPayoutID, "no split's provider_payout_id may be persisted when the transaction rolls back")
		}

		// The settlement being still Releasing means the release can record it
		// once the bad split is fixed.
		err = settlementRepo.MarkReleased(ctx, created.ID, releaseClaim, "ch_retry", releasedAt, []entity.SettlementSplit{
			{PayeeOrganizerID: payeeOK, Amount: 3000, ProviderPayoutID: "tr_retry_ok"},
			{PayeeOrganizerID: payeeBad, Amount: 5000, ProviderPayoutID: "tr_retry_bad"},
		})
		require.NoError(t, err, "a retry with valid splits must succeed after the rollback")
	})
}
