package rdb_test

import (
	"context"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
)

// disputeProvider is the payment provider side of Disputes in memory: it
// reports the disputes set on it and records what it was asked to do.
type disputeProvider struct {
	disputes  map[string]*entity.ProviderDispute
	failWith  error
	conceded  []string
	submitted []string
}

func newDisputeProvider() *disputeProvider {
	return &disputeProvider{disputes: map[string]*entity.ProviderDispute{}}
}

func (p *disputeProvider) Retrieve(_ context.Context, id string) (*entity.ProviderDispute, error) {
	if p.failWith != nil {
		return nil, p.failWith
	}
	d, ok := p.disputes[id]
	if !ok {
		return nil, apperr.New(codes.NotFound, "no such dispute")
	}
	cp := *d
	return &cp, nil
}

func (p *disputeProvider) Concede(_ context.Context, id string) error {
	if p.failWith != nil {
		return p.failWith
	}
	p.conceded = append(p.conceded, id)
	return nil
}

func (p *disputeProvider) SubmitEvidence(_ context.Context, id string, _ bool, _ *entity.DisputeEvidence) error {
	if p.failWith != nil {
		return p.failWith
	}
	p.submitted = append(p.submitted, id)
	return nil
}

var (
	disputeOpenTime = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	disputeDueTime  = time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	disputeNow      = time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
)

// reported is a chargeback awaiting a response, as the provider reports it.
func reported(state entity.ProviderDisputeState) *entity.ProviderDispute {
	return &entity.ProviderDispute{
		Reason: entity.DisputeReasonNotReceived, Amount: 6000, State: state,
		EvidenceDueTime: new(disputeDueTime), OpenTime: disputeOpenTime,
	}
}

// seedDispute stores a Dispute of the Order in the status, opened at openTime,
// settled when settled, and returns its id.
func seedDispute(t *testing.T, db *rdb.Database, orderID entity.OrderID, status entity.DisputeStatus, openTime time.Time, settled bool) entity.DisputeID {
	t.Helper()
	id := entity.NewID()
	var settleTime *time.Time
	if settled {
		settleTime = new(openTime.Add(2 * time.Hour))
	}
	_, err := db.Pool.Exec(context.Background(), `
		INSERT INTO disputes (id, order_id, provider_dispute_id, inquiry, reason, amount, status, evidence_due_time, open_time, settle_time)
		VALUES ($1, $2, $3, false, 2, 6000, $4, $5, $6, $7)`,
		id, string(orderID), "du_"+id, int16(status), disputeDueTime, openTime, settleTime)
	require.NoError(t, err)
	return entity.DisputeID(id)
}

func TestDisputeRepository_Sync(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()

	// setup returns a Paid Order, a provider reporting du_1 and the repository.
	setup := func(t *testing.T, state *entity.ProviderDispute) (*refundablePurchase, *disputeProvider, *rdb.DisputeRepository) {
		t.Helper()
		cleanTables(t, db)
		p := seedRefundablePurchase(t, db, 2)
		provider := newDisputeProvider()
		provider.disputes["du_1"] = state
		return p, provider, rdb.NewDisputeRepository(db, provider)
	}

	t.Run("new dispute recorded", func(t *testing.T) {
		// @spec components/entity/dispute/sync "New dispute recorded"
		p, _, repo := setup(t, reported(entity.ProviderDisputeStateAwaitingResponse))

		got, escalated, err := repo.Sync(ctx, p.orderID, "du_1")

		require.NoError(t, err)
		assert.False(t, escalated)
		stored, err := repo.Get(ctx, got.ID)
		require.NoError(t, err)
		assert.Equal(t, entity.DisputeStatusOpen, stored.Status)
		assert.Equal(t, entity.DisputeReasonNotReceived, stored.Reason)
		assert.Equal(t, int64(6000), stored.Amount)
		assert.True(t, disputeDueTime.Equal(*stored.EvidenceDueTime))
		assert.True(t, disputeOpenTime.Equal(stored.OpenTime))
	})

	t.Run("notice delivered again", func(t *testing.T) {
		// @spec components/entity/dispute/sync "Notice delivered again"
		p, provider, repo := setup(t, reported(entity.ProviderDisputeStateAwaitingResponse))
		first, _, err := repo.Sync(ctx, p.orderID, "du_1")
		require.NoError(t, err)
		require.NoError(t, contestDispute(ctx, repo, first.ID, &entity.DisputeEvidence{}))
		provider.disputes["du_1"] = reported(entity.ProviderDisputeStateUnderReview)

		got, escalated, err := repo.Sync(ctx, p.orderID, "du_1")

		require.NoError(t, err)
		assert.False(t, escalated)
		assert.Equal(t, entity.DisputeStatusContested, got.Status)
	})

	t.Run("escalation seen before the inquiry was stored", func(t *testing.T) {
		// @spec components/entity/dispute/sync "Escalation seen before the inquiry was stored"
		p, _, repo := setup(t, reported(entity.ProviderDisputeStateAwaitingResponse))

		got, escalated, err := repo.Sync(ctx, p.orderID, "du_1")

		require.NoError(t, err)
		assert.False(t, escalated)
		assert.False(t, got.Inquiry)
		assert.Equal(t, entity.DisputeStatusOpen, got.Status)
	})

	t.Run("contested inquiry escalates", func(t *testing.T) {
		// @spec components/entity/dispute/sync "Contested inquiry escalates"
		inquiry := reported(entity.ProviderDisputeStateAwaitingResponse)
		inquiry.Inquiry = true
		p, provider, repo := setup(t, inquiry)
		first, _, err := repo.Sync(ctx, p.orderID, "du_1")
		require.NoError(t, err)
		require.NoError(t, contestDispute(ctx, repo, first.ID, &entity.DisputeEvidence{}))
		chargeback := reported(entity.ProviderDisputeStateAwaitingResponse)
		chargeback.EvidenceDueTime = new(disputeDueTime.AddDate(0, 0, 14))
		provider.disputes["du_1"] = chargeback

		got, escalated, err := repo.Sync(ctx, p.orderID, "du_1")

		require.NoError(t, err)
		assert.True(t, escalated)
		assert.Equal(t, entity.DisputeStatusOpen, got.Status)
		assert.False(t, got.Inquiry)
		assert.True(t, chargeback.EvidenceDueTime.Equal(*got.EvidenceDueTime))

		// A late read of the inquiry moves nothing back.
		provider.disputes["du_1"] = inquiry
		got, escalated, err = repo.Sync(ctx, p.orderID, "du_1")
		require.NoError(t, err)
		assert.False(t, escalated)
		assert.False(t, got.Inquiry)
	})

	t.Run("outcome reported", func(t *testing.T) {
		// @spec components/entity/dispute/sync "Outcome reported"
		p, provider, repo := setup(t, reported(entity.ProviderDisputeStateUnderReview))
		_, _, err := repo.Sync(ctx, p.orderID, "du_1")
		require.NoError(t, err)
		provider.disputes["du_1"] = reported(entity.ProviderDisputeStateWon)

		got, _, err := repo.Sync(ctx, p.orderID, "du_1")

		require.NoError(t, err)
		assert.Equal(t, entity.DisputeStatusWon, got.Status)
	})

	t.Run("accepted dispute reported closed", func(t *testing.T) {
		// @spec components/entity/dispute/sync "Accepted dispute reported closed"
		p, provider, repo := setup(t, reported(entity.ProviderDisputeStateAwaitingResponse))
		first, _, err := repo.Sync(ctx, p.orderID, "du_1")
		require.NoError(t, err)
		require.NoError(t, acceptDispute(ctx, repo, first.ID))
		provider.disputes["du_1"] = reported(entity.ProviderDisputeStateLost)

		got, _, err := repo.Sync(ctx, p.orderID, "du_1")

		require.NoError(t, err)
		assert.Equal(t, entity.DisputeStatusAccepted, got.Status)
	})

	t.Run("lost dispute reported won", func(t *testing.T) {
		// @spec components/entity/dispute/sync "Lost dispute reported won"
		p, provider, repo := setup(t, reported(entity.ProviderDisputeStateLost))
		first, _, err := repo.Sync(ctx, p.orderID, "du_1")
		require.NoError(t, err)
		provider.disputes["du_1"] = reported(entity.ProviderDisputeStateWon)

		_, _, err = repo.Sync(ctx, p.orderID, "du_1")

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		got, err := repo.Get(ctx, first.ID)
		require.NoError(t, err)
		assert.Equal(t, entity.DisputeStatusLost, got.Status)
	})

	t.Run("second dispute on the same payment", func(t *testing.T) {
		// @spec components/entity/dispute/sync "Second dispute on the same payment"
		p, provider, repo := setup(t, reported(entity.ProviderDisputeStateLost))
		_, _, err := repo.Sync(ctx, p.orderID, "du_1")
		require.NoError(t, err)
		provider.disputes["du_2"] = reported(entity.ProviderDisputeStateAwaitingResponse)

		_, _, err = repo.Sync(ctx, p.orderID, "du_2")

		require.NoError(t, err)
		got, err := repo.ListByOrder(ctx, p.orderID)
		require.NoError(t, err)
		assert.Len(t, got, 2)
	})

	t.Run("unknown order and unknown dispute", func(t *testing.T) {
		p, _, repo := setup(t, reported(entity.ProviderDisputeStateAwaitingResponse))

		_, _, err := repo.Sync(ctx, entity.OrderID(entity.NewID()), "du_1")
		assert.ErrorIs(t, err, apperr.ErrNotFound)
		_, _, err = repo.Sync(ctx, p.orderID, "du_none")
		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

// acceptDispute concedes the Dispute and records it Accepted, as the workflow
// does in two steps.
func acceptDispute(ctx context.Context, repo *rdb.DisputeRepository, id entity.DisputeID) error {
	if err := repo.Concede(ctx, id); err != nil {
		return err
	}
	return repo.RecordAccepted(ctx, id)
}

// contestDispute sends the evidence of the Dispute and records it Contested, as
// the workflow does in two steps.
func contestDispute(ctx context.Context, repo *rdb.DisputeRepository, id entity.DisputeID, evidence *entity.DisputeEvidence) error {
	inquiry, err := repo.SendEvidence(ctx, id, evidence)
	if err != nil {
		return err
	}
	return repo.RecordContested(ctx, id, inquiry)
}

func TestDisputeRepository_Accept(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	p := seedRefundablePurchase(t, db, 1)

	t.Run("open chargeback accepted", func(t *testing.T) {
		// @spec components/entity/dispute/accept "Open chargeback accepted"
		// @spec components/entity/dispute/accept "Conceded before a lost response"
		provider := newDisputeProvider()
		repo := rdb.NewDisputeRepository(db, provider)
		id := seedDispute(t, db, p.orderID, entity.DisputeStatusOpen, disputeOpenTime, false)

		require.NoError(t, acceptDispute(ctx, repo, id))
		require.NoError(t, acceptDispute(ctx, repo, id))

		got, err := repo.Get(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, entity.DisputeStatusAccepted, got.Status)
		assert.Len(t, provider.conceded, 1, "nothing is conceded again once recorded")
	})

	t.Run("open inquiry accepted", func(t *testing.T) {
		// @spec components/entity/dispute/accept "Open inquiry accepted"
		provider := newDisputeProvider()
		repo := rdb.NewDisputeRepository(db, provider)
		id := seedDispute(t, db, p.orderID, entity.DisputeStatusOpen, disputeOpenTime, false)
		_, err := db.Pool.Exec(ctx, `UPDATE disputes SET inquiry = true WHERE id = $1`, string(id))
		require.NoError(t, err)

		require.NoError(t, acceptDispute(ctx, repo, id))

		got, err := repo.Get(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, entity.DisputeStatusAccepted, got.Status)
		assert.Empty(t, provider.conceded)
	})

	t.Run("already contested", func(t *testing.T) {
		// @spec components/entity/dispute/accept "Already contested"
		repo := rdb.NewDisputeRepository(db, newDisputeProvider())
		id := seedDispute(t, db, p.orderID, entity.DisputeStatusContested, disputeOpenTime, false)

		assert.ErrorIs(t, acceptDispute(ctx, repo, id), apperr.ErrFailedPrecondition)

		got, err := repo.Get(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, entity.DisputeStatusContested, got.Status)
	})

	t.Run("contested inquiry refunded", func(t *testing.T) {
		// @spec components/entity/dispute/accept "Contested inquiry refunded"
		provider := newDisputeProvider()
		repo := rdb.NewDisputeRepository(db, provider)
		id := seedDispute(t, db, p.orderID, entity.DisputeStatusContested, disputeOpenTime, false)
		_, err := db.Pool.Exec(ctx, `UPDATE disputes SET inquiry = true WHERE id = $1`, string(id))
		require.NoError(t, err)

		require.NoError(t, acceptDispute(ctx, repo, id))

		got, err := repo.Get(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, entity.DisputeStatusAccepted, got.Status)
		assert.Empty(t, provider.conceded)
	})

	t.Run("payment provider unreachable", func(t *testing.T) {
		// @spec components/entity/dispute/accept "Payment provider unreachable"
		provider := newDisputeProvider()
		provider.failWith = apperr.New(codes.Unavailable, "down")
		repo := rdb.NewDisputeRepository(db, provider)
		id := seedDispute(t, db, p.orderID, entity.DisputeStatusOpen, disputeOpenTime, false)

		assert.ErrorIs(t, acceptDispute(ctx, repo, id), apperr.ErrUnavailable)

		got, err := repo.Get(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, entity.DisputeStatusOpen, got.Status)
	})

	t.Run("unknown id", func(t *testing.T) {
		repo := rdb.NewDisputeRepository(db, newDisputeProvider())
		assert.ErrorIs(t, acceptDispute(ctx, repo, entity.DisputeID(entity.NewID())), apperr.ErrNotFound)
	})
}

func TestDisputeRepository_SubmitEvidence(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	p := seedRefundablePurchase(t, db, 2)
	evidence := &entity.DisputeEvidence{}

	// contested asserts the stored status of the Dispute.
	status := func(t *testing.T, repo *rdb.DisputeRepository, id entity.DisputeID) *entity.Dispute {
		t.Helper()
		got, err := repo.Get(ctx, id)
		require.NoError(t, err)
		return got
	}

	t.Run("evidence submitted", func(t *testing.T) {
		// @spec components/entity/dispute/submit-evidence "Evidence submitted"
		// @spec components/entity/dispute/submit-evidence "Submitted before a lost response"
		provider := newDisputeProvider()
		repo := rdb.NewDisputeRepository(db, provider)
		id := seedDispute(t, db, p.orderID, entity.DisputeStatusOpen, disputeOpenTime, false)

		require.NoError(t, contestDispute(ctx, repo, id, evidence))
		require.NoError(t, contestDispute(ctx, repo, id, evidence))

		got := status(t, repo, id)
		assert.Equal(t, entity.DisputeStatusContested, got.Status)
		assert.Len(t, provider.submitted, 1)
	})

	for name, tc := range map[string]struct {
		failure error
		want    error
	}{
		// @spec components/entity/dispute/submit-evidence "Dispute that cannot be contested"
		"cannot be contested": {apperr.New(codes.FailedPrecondition, "cannot be contested"), apperr.ErrFailedPrecondition},
		// @spec components/entity/dispute/submit-evidence "Closed at the payment provider"
		"closed at the payment provider": {apperr.New(codes.FailedPrecondition, "closed"), apperr.ErrFailedPrecondition},
		// @spec components/entity/dispute/submit-evidence "Payment provider unreachable"
		"payment provider unreachable": {apperr.New(codes.Unavailable, "down"), apperr.ErrUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			provider := newDisputeProvider()
			provider.failWith = tc.failure
			repo := rdb.NewDisputeRepository(db, provider)
			id := seedDispute(t, db, p.orderID, entity.DisputeStatusOpen, disputeOpenTime, false)

			assert.ErrorIs(t, contestDispute(ctx, repo, id, evidence), tc.want)

			got := status(t, repo, id)
			assert.Equal(t, entity.DisputeStatusOpen, got.Status)
		})
	}

	t.Run("closed dispute", func(t *testing.T) {
		provider := newDisputeProvider()
		repo := rdb.NewDisputeRepository(db, provider)
		id := seedDispute(t, db, p.orderID, entity.DisputeStatusWon, disputeOpenTime, false)

		assert.ErrorIs(t, contestDispute(ctx, repo, id, evidence), apperr.ErrFailedPrecondition)
		assert.Empty(t, provider.submitted)
	})
}

func TestDisputeRepository_Reads(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	repo := rdb.NewDisputeRepository(db, newDisputeProvider())

	t.Run("get", func(t *testing.T) {
		// @spec components/entity/dispute/get "Stored dispute"
		// @spec components/entity/dispute/get "Unknown id"
		p := seedRefundablePurchase(t, db, 1)
		id := seedDispute(t, db, p.orderID, entity.DisputeStatusOpen, disputeOpenTime, false)

		got, err := repo.Get(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, entity.DisputeStatusOpen, got.Status)
		assert.True(t, disputeDueTime.Equal(*got.EvidenceDueTime))

		_, err = repo.Get(ctx, entity.DisputeID(entity.NewID()))
		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("list by order", func(t *testing.T) {
		// @spec components/entity/dispute/list-by-order "One won and one open"
		// @spec components/entity/dispute/list-by-order "Never disputed"
		p := seedRefundablePurchase(t, db, 1)
		got, err := repo.ListByOrder(ctx, p.orderID)
		require.NoError(t, err)
		assert.Empty(t, got)

		open := seedDispute(t, db, p.orderID, entity.DisputeStatusOpen, disputeOpenTime.Add(time.Hour), false)
		won := seedDispute(t, db, p.orderID, entity.DisputeStatusWon, disputeOpenTime, false)
		got, err = repo.ListByOrder(ctx, p.orderID)
		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, []entity.DisputeID{won, open}, []entity.DisputeID{got[0].ID, got[1].ID})
	})

	t.Run("mark settled", func(t *testing.T) {
		// @spec components/entity/dispute/mark-settled "Partial dispute settled after the payout"
		// @spec components/entity/dispute/mark-settled "Won dispute"
		p := seedRefundablePurchase(t, db, 2)
		lost := seedDispute(t, db, p.orderID, entity.DisputeStatusLost, disputeOpenTime, false)

		require.NoError(t, repo.MarkSettled(ctx, lost, disputeNow, []string{"trr_1"}))
		require.NoError(t, repo.MarkSettled(ctx, lost, disputeNow.Add(time.Hour), []string{"trr_2"}))

		got, err := repo.Get(ctx, lost)
		require.NoError(t, err)
		assert.True(t, disputeNow.Equal(*got.SettleTime), "the first settle time is kept")
		assert.Equal(t, []string{"trr_1"}, got.ProviderPayoutReversalIDs)

		won := seedDispute(t, db, p.orderID, entity.DisputeStatusWon, disputeOpenTime, false)
		assert.ErrorIs(t, repo.MarkSettled(ctx, won, disputeNow, nil), apperr.ErrFailedPrecondition)
		got, err = repo.Get(ctx, won)
		require.NoError(t, err)
		assert.Nil(t, got.SettleTime)
		assert.ErrorIs(t, repo.MarkSettled(ctx, entity.DisputeID(entity.NewID()), disputeNow, nil), apperr.ErrNotFound)
	})
}

func TestSettlementRepository_ReleaseClaim(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	repo := rdb.NewSettlementRepository(db)
	get := func(t *testing.T, p *refundablePurchase) *entity.Settlement {
		t.Helper()
		s, err := repo.GetByOrderID(ctx, p.orderID)
		require.NoError(t, err)
		return s
	}

	t.Run("claimed once", func(t *testing.T) {
		// @spec components/entity/settlement/claim "Held settlement claimed"
		// @spec components/entity/settlement/claim "Claimed twice"
		p := seedRefundablePurchase(t, db, 1)
		claim := entity.NewID()

		require.NoError(t, repo.Claim(ctx, p.settlement, claim))
		assert.ErrorIs(t, repo.Claim(ctx, p.settlement, entity.NewID()), apperr.ErrFailedPrecondition)

		got := get(t, p)
		assert.Equal(t, entity.SettlementStatusReleasing, got.Status)
		assert.Equal(t, claim, got.ReleaseClaim)
		assert.ErrorIs(t, repo.Claim(ctx, entity.SettlementID(entity.NewID()), claim), apperr.ErrFailedPrecondition)
	})

	for name, tc := range map[string]struct {
		status  entity.DisputeStatus
		claimed bool
	}{
		// @spec components/entity/settlement/claim "Payment disputed"
		"contested": {entity.DisputeStatusContested, false},
		// @spec components/entity/settlement/claim "Lost dispute not yet settled"
		"lost and unsettled": {entity.DisputeStatusLost, false},
		// @spec components/entity/settlement/claim "Dispute already won"
		"won": {entity.DisputeStatusWon, true},
	} {
		t.Run("claim of a "+name+" dispute", func(t *testing.T) {
			p := seedRefundablePurchase(t, db, 1)
			seedDispute(t, db, p.orderID, tc.status, disputeOpenTime, false)

			err := repo.Claim(ctx, p.settlement, entity.NewID())

			want := entity.SettlementStatusHeld
			if tc.claimed {
				require.NoError(t, err)
				want = entity.SettlementStatusReleasing
			} else {
				assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
			}
			assert.Equal(t, want, get(t, p).Status)
		})
	}

	t.Run("unclaim", func(t *testing.T) {
		// @spec components/entity/settlement/unclaim "Payout never started"
		// @spec components/entity/settlement/unclaim "Not releasing"
		p := seedRefundablePurchase(t, db, 1)
		claim := entity.NewID()
		require.NoError(t, repo.Claim(ctx, p.settlement, claim))
		assert.ErrorIs(t, repo.Unclaim(ctx, p.settlement, entity.NewID()), apperr.ErrFailedPrecondition)

		require.NoError(t, repo.Unclaim(ctx, p.settlement, claim))

		got := get(t, p)
		assert.Equal(t, entity.SettlementStatusHeld, got.Status)
		assert.Empty(t, got.ReleaseClaim)

		released := entity.NewID()
		require.NoError(t, repo.Claim(ctx, p.settlement, released))
		splits := got.Splits
		splits[0].ProviderPayoutID = "tr_1"
		require.NoError(t, repo.MarkReleased(ctx, p.settlement, released, "ch_1", disputeNow, splits))
		assert.ErrorIs(t, repo.Unclaim(ctx, p.settlement, released), apperr.ErrFailedPrecondition)
		assert.Equal(t, entity.SettlementStatusReleased, get(t, p).Status)
	})

	t.Run("give up a disputed share", func(t *testing.T) {
		// @spec components/entity/settlement/give-up-disputed-share "Half of an order lost before the payout"
		// @spec components/entity/settlement/give-up-disputed-share "Settlement claimed meanwhile"
		p := seedRefundablePurchase(t, db, 2)
		_, err := db.Pool.Exec(ctx, `UPDATE settlement_splits SET amount = 5700 WHERE settlement_id = $1`, string(p.settlement))
		require.NoError(t, err)
		id := seedDispute(t, db, p.orderID, entity.DisputeStatusLost, disputeOpenTime, false)
		_, err = db.Pool.Exec(ctx, `UPDATE disputes SET amount = 3000 WHERE id = $1`, string(id))
		require.NoError(t, err)

		require.NoError(t, repo.GiveUpDisputedShare(ctx, p.settlement, id, disputeNow))
		require.NoError(t, repo.GiveUpDisputedShare(ctx, p.settlement, id, disputeNow))

		got := get(t, p)
		assert.Equal(t, entity.SettlementStatusHeld, got.Status)
		assert.Equal(t, int64(2850), got.Splits[0].Amount, "half of the split, once")
		d, err := rdb.NewDisputeRepository(db, nil).Get(ctx, id)
		require.NoError(t, err)
		assert.NotNil(t, d.SettleTime)

		other := seedRefundablePurchase(t, db, 2)
		otherDispute := seedDispute(t, db, other.orderID, entity.DisputeStatusLost, disputeOpenTime, false)
		_, err = db.Pool.Exec(ctx, `UPDATE settlements SET status = 4, release_claim = $2 WHERE id = $1`, string(other.settlement), entity.NewID())
		require.NoError(t, err)
		err = repo.GiveUpDisputedShare(ctx, other.settlement, otherDispute, disputeNow)
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Equal(t, int64(2700), get(t, other).Splits[0].Amount)
	})

	t.Run("list releasing", func(t *testing.T) {
		// @spec components/entity/settlement/list-releasing "One releasing"
		// @spec components/entity/settlement/list-releasing "None releasing"
		cleanTables(t, db)
		got, err := repo.ListReleasing(ctx)
		require.NoError(t, err)
		assert.Empty(t, got)

		releasing := seedRefundablePurchase(t, db, 1)
		seedRefundablePurchase(t, db, 1)
		claim := entity.NewID()
		require.NoError(t, repo.Claim(ctx, releasing.settlement, claim))

		got, err = repo.ListReleasing(ctx)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, releasing.settlement, got[0].ID)
		assert.Equal(t, claim, got[0].ReleaseClaim)
		assert.Len(t, got[0].Splits, 1)
	})
}

func TestOrderRecords_ByOrder(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	tickets := rdb.NewTicketRepository(db, testAnnouncer)
	listings := rdb.NewResaleListingRepository(db, testAnnouncer)

	t.Run("tickets of an order", func(t *testing.T) {
		// @spec components/entity/ticket/list-by-order "One ticket admitted, one resold"
		// @spec components/entity/ticket/list-by-order "Order without tickets"
		p := seedRefundablePurchase(t, db, 2)
		_, err := db.Pool.Exec(ctx, `UPDATE tickets SET admit_time = $2 WHERE id = $1`, string(p.tickets[0]), disputeNow)
		require.NoError(t, err)
		voidTickets(t, db, p.tickets[1])

		got, err := tickets.ListByOrder(ctx, p.orderID)
		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.NotNil(t, got[0].AdmitTime)
		assert.Equal(t, entity.TicketStatusVoided, got[1].Status)

		got, err = tickets.ListByOrder(ctx, entity.OrderID(entity.NewID()))
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("listings of an order", func(t *testing.T) {
		// @spec components/entity/resale-listing/list-by-order "One ticket resold"
		// @spec components/entity/resale-listing/list-by-order "Never listed"
		p := seedRefundablePurchase(t, db, 2)
		got, err := listings.ListByOrder(ctx, p.orderID)
		require.NoError(t, err)
		assert.Empty(t, got)

		sold := p.list(t, 0, entity.ResaleListingStatusSold)
		_, err = db.Pool.Exec(ctx, `UPDATE resale_listings SET provider_refund_id = 're_1', refund_time = $2 WHERE id = $1`, string(sold), disputeNow)
		require.NoError(t, err)
		got, err = listings.ListByOrder(ctx, p.orderID)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.NotNil(t, got[0].RefundTime)
	})

	t.Run("cancel the listed listings", func(t *testing.T) {
		// @spec components/entity/resale-listing/cancel-listed-by-order "Two tickets listed"
		// @spec components/entity/resale-listing/cancel-listed-by-order "Nothing listed"
		p := seedRefundablePurchase(t, db, 2)
		n, err := listings.CancelListedByOrder(ctx, p.orderID)
		require.NoError(t, err)
		assert.Zero(t, n)

		first := p.list(t, 0, entity.ResaleListingStatusListed)
		second := p.list(t, 1, entity.ResaleListingStatusListed)
		n, err = listings.CancelListedByOrder(ctx, p.orderID)
		require.NoError(t, err)
		assert.Equal(t, 2, n)
		assert.Equal(t, entity.ResaleListingStatusCancelled, resaleListingStatus(t, db, first))
		assert.Equal(t, entity.ResaleListingStatusCancelled, resaleListingStatus(t, db, second))

		n, err = listings.CancelListedByOrder(ctx, entity.OrderID(entity.NewID()))
		require.NoError(t, err)
		assert.Zero(t, n)
	})

	for name, tc := range map[string]struct {
		state     entity.ResaleEntryState
		cancelled int
	}{
		// @spec components/entity/resale-listing/cancel-listed-by-order "Entry being charged"
		"won": {entity.ResaleEntryStateWon, 0},
		// @spec components/entity/resale-listing/cancel-listed-by-order "Entry's charge failed"
		"lapsed": {entity.ResaleEntryStateLapsed, 1},
	} {
		t.Run("cancel a listing allocated to a "+name+" entry", func(t *testing.T) {
			p := seedRefundablePurchase(t, db, 1)
			listing := p.list(t, 0, entity.ResaleListingStatusListed)
			orderID, entryID := entity.NewID(), entity.NewID()
			_, err := db.Pool.Exec(ctx, `INSERT INTO orders (id, user_id, ticket_stock_id, ticket_count, card_authorization_id, provider, status, amount, currency)
				VALUES ($1, $2, $3, 1, $4, 1, 4, 3000, 'JPY')`, orderID, seedFanUser(t, db), string(p.stock.ID), newCardAuthorizationID(db))
			require.NoError(t, err)
			var lostReason any
			if tc.state == entity.ResaleEntryStateLapsed {
				lostReason = nil
			}
			_, err = db.Pool.Exec(ctx, `INSERT INTO resale_entries (id, order_id, state, lost_reason, create_time, draw_time) VALUES ($1, $2, $3, $4, $5, $5)`,
				entryID, orderID, int16(tc.state), lostReason, disputeNow)
			require.NoError(t, err)
			_, err = db.Pool.Exec(ctx, `UPDATE resale_listings SET resale_entry_id = $2 WHERE id = $1`, string(listing), entryID)
			require.NoError(t, err)

			n, err := listings.CancelListedByOrder(ctx, p.orderID)

			require.NoError(t, err)
			assert.Equal(t, tc.cancelled, n)
		})
	}

	t.Run("listing a ticket of a disputed order", func(t *testing.T) {
		// @spec components/entity/resale-listing/create "Ticket of a disputed order"
		// @spec components/entity/resale-listing/create "Dispute won"
		p := seedRefundablePurchase(t, db, 1)
		dispute := seedDispute(t, db, p.orderID, entity.DisputeStatusOpen, disputeOpenTime, false)
		ts, err := tickets.ListByOrder(ctx, p.orderID)
		require.NoError(t, err)
		listing := entity.NewResaleListing(ts[0], p.stock.ID, p.stock.SeatType, disputeNow)

		_, err = listings.Create(ctx, listing)
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		stored, err := listings.ListByOrder(ctx, p.orderID)
		require.NoError(t, err)
		assert.Empty(t, stored)

		_, err = db.Pool.Exec(ctx, `UPDATE disputes SET status = 4 WHERE id = $1`, string(dispute))
		require.NoError(t, err)
		_, err = listings.Create(ctx, listing)
		require.NoError(t, err)
	})

	t.Run("a draw leaves out the listings of a disputed order", func(t *testing.T) {
		// @spec components/usecase/resale-entry/draw "Listing of a disputed order"
		p := seedRefundablePurchase(t, db, 1)
		p.list(t, 0, entity.ResaleListingStatusListed)
		other := p.stock
		seedDispute(t, db, p.orderID, entity.DisputeStatusOpen, disputeOpenTime, false)
		var free []entity.ResaleListingID

		_, err := rdb.NewResaleEntryRepository(db, testAnnouncer).DrawUnderLock(ctx, other.ID, resaleDrawTime,
			func(_ []*entity.ResaleEntry, listings []entity.ResaleListingID) entity.ResaleDrawOutcome {
				free = listings
				return entity.ResaleDrawOutcome{}
			})

		require.NoError(t, err)
		assert.Empty(t, free)
	})

	t.Run("admissions of an event", func(t *testing.T) {
		// @spec components/entity/admission/count-by-event "Concert attended"
		// @spec components/entity/admission/count-by-event "Nobody entered"
		admissions := rdb.NewAdmissionRepository(db)
		p := seedRefundablePurchase(t, db, 2)
		n, err := admissions.CountByEvent(ctx, p.stock.EventID)
		require.NoError(t, err)
		assert.Zero(t, n)
		scanner := seedScanner(t, db, p.stock.EventID)
		for _, id := range p.tickets {
			_, err = tickets.Admit(ctx, id, scanner.ID, disputeNow)
			require.NoError(t, err)
		}

		n, err = admissions.CountByEvent(ctx, p.stock.EventID)
		require.NoError(t, err)
		assert.Equal(t, 2, n)
	})
}

func TestRefundRepository_CommitRefund_Disputes(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	refunds := rdb.NewRefundRepository(db, testAnnouncer)
	disputes := rdb.NewDisputeRepository(db, nil)
	settlements := rdb.NewSettlementRepository(db)
	dispute := func(p *refundablePurchase, id entity.DisputeID) entity.RefundCommit {
		return entity.RefundCommit{OrderID: p.orderID, Reason: entity.RefundReasonDispute, DisputeID: id, RefundTime: disputeNow}
	}

	t.Run("dispute settled with the refund", func(t *testing.T) {
		// @spec components/entity/order/commit-refund "Dispute recorded"
		// @spec components/entity/order/commit-refund "Second dispute on a refunded order"
		p := seedRefundablePurchase(t, db, 1)
		first := seedDispute(t, db, p.orderID, entity.DisputeStatusLost, disputeOpenTime, false)
		second := seedDispute(t, db, p.orderID, entity.DisputeStatusLost, disputeOpenTime.Add(time.Hour), false)

		commit := dispute(p, first)
		commit.SettlementID, commit.SettlementStatus = p.settlement, entity.SettlementStatusHeld
		require.NoError(t, refunds.CommitRefund(ctx, commit))
		require.NoError(t, refunds.CommitRefund(ctx, dispute(p, second)))

		order, err := rdb.NewOrderRepository(db).Get(ctx, p.orderID)
		require.NoError(t, err)
		assert.Equal(t, entity.OrderStatusRefunded, order.Status)
		assert.Equal(t, entity.RefundReasonDispute, order.Refund.Reason)
		assert.Zero(t, order.Refund.Amount)
		assert.Equal(t, 1, orderRefundRows(t, db, p.orderID), "the first refund is kept")
		for _, id := range []entity.DisputeID{first, second} {
			got, err := disputes.Get(ctx, id)
			require.NoError(t, err)
			assert.NotNil(t, got.SettleTime)
		}
	})

	t.Run("a cancellation that moved no money on a disputed order", func(t *testing.T) {
		// @spec components/entity/order/commit-refund "Disputed order with nothing refunded"
		p := seedRefundablePurchase(t, db, 1)
		seedDispute(t, db, p.orderID, entity.DisputeStatusOpen, disputeOpenTime, false)
		commit := entity.RefundCommit{
			OrderID: p.orderID, Reason: entity.RefundReasonCancellation, RefundTime: disputeNow,
			SettlementID: p.settlement, SettlementStatus: entity.SettlementStatusHeld,
		}

		assert.ErrorIs(t, refunds.CommitRefund(ctx, commit), apperr.ErrFailedPrecondition)

		order, err := rdb.NewOrderRepository(db).Get(ctx, p.orderID)
		require.NoError(t, err)
		assert.Equal(t, entity.OrderStatusPaid, order.Status)
	})

	t.Run("a cancellation whose money moved on a disputed order", func(t *testing.T) {
		// @spec components/entity/order/commit-refund "Disputed order already refunded at the provider"
		p := seedRefundablePurchase(t, db, 1)
		seedDispute(t, db, p.orderID, entity.DisputeStatusOpen, disputeOpenTime, false)
		commit := entity.RefundCommit{
			OrderID: p.orderID, Reason: entity.RefundReasonCancellation, Amount: 3000, ProviderRefundID: "re_moved",
			RefundTime: disputeNow, SettlementID: p.settlement, SettlementStatus: entity.SettlementStatusHeld,
		}

		require.NoError(t, refunds.CommitRefund(ctx, commit))

		order, err := rdb.NewOrderRepository(db).Get(ctx, p.orderID)
		require.NoError(t, err)
		assert.Equal(t, entity.OrderStatusRefunded, order.Status)
	})

	t.Run("settlement claimed after it was read", func(t *testing.T) {
		// @spec components/entity/order/commit-refund "Settlement claimed after it was read"
		p := seedRefundablePurchase(t, db, 1)
		id := seedDispute(t, db, p.orderID, entity.DisputeStatusLost, disputeOpenTime, false)
		_, err := db.Pool.Exec(ctx, `UPDATE settlements SET status = 4, release_claim = $2 WHERE id = $1`, string(p.settlement), entity.NewID())
		require.NoError(t, err)
		commit := dispute(p, id)
		commit.SettlementID, commit.SettlementStatus = p.settlement, entity.SettlementStatusHeld

		assert.ErrorIs(t, refunds.CommitRefund(ctx, commit), apperr.ErrFailedPrecondition)

		order, err := rdb.NewOrderRepository(db).Get(ctx, p.orderID)
		require.NoError(t, err)
		assert.Equal(t, entity.OrderStatusPaid, order.Status)
		s, err := settlements.GetByOrderID(ctx, p.orderID)
		require.NoError(t, err)
		assert.Equal(t, entity.SettlementStatusReleasing, s.Status)
		got, err := disputes.Get(ctx, id)
		require.NoError(t, err)
		assert.Nil(t, got.SettleTime)
	})

	t.Run("a claim and a refund of the same held settlement cannot both succeed", func(t *testing.T) {
		for range 20 {
			p := seedRefundablePurchase(t, db, 1)
			commit := entity.RefundCommit{
				OrderID: p.orderID, Reason: entity.RefundReasonCancellation, RefundTime: disputeNow,
				SettlementID: p.settlement, SettlementStatus: entity.SettlementStatusHeld,
			}
			start := make(chan struct{})
			errs := make(chan error, 2)
			go func() { <-start; errs <- settlements.Claim(ctx, p.settlement, entity.NewID()) }()
			go func() { <-start; errs <- refunds.CommitRefund(ctx, commit) }()
			close(start)
			var succeeded int
			for range 2 {
				if err := <-errs; err == nil {
					succeeded++
				} else {
					assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
				}
			}
			assert.Equal(t, 1, succeeded)
		}
	})

	t.Run("a listing and a refund of the same order never deadlock", func(t *testing.T) {
		listings := rdb.NewResaleListingRepository(db, testAnnouncer)
		for range 20 {
			p := seedRefundablePurchase(t, db, 1)
			ts, err := rdb.NewTicketRepository(db, testAnnouncer).ListByOrder(ctx, p.orderID)
			require.NoError(t, err)
			start := make(chan struct{})
			created := make(chan error, 1)
			refunded := make(chan error, 1)
			go func() {
				<-start
				_, err := listings.Create(ctx, entity.NewResaleListing(ts[0], p.stock.ID, p.stock.SeatType, disputeNow))
				created <- err
			}()
			go func() {
				<-start
				refunded <- refunds.CommitRefund(ctx, entity.RefundCommit{
					OrderID: p.orderID, Reason: entity.RefundReasonCancellation, RefundTime: disputeNow,
				})
			}()
			close(start)
			require.NoError(t, <-refunded)
			if err := <-created; err != nil {
				assert.ErrorIs(t, err, apperr.ErrFailedPrecondition, "the ticket was voided first")
			}
		}
	})
}

func TestEventRemoval_Disputes(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()

	t.Run("a contested dispute blocks the concert delete", func(t *testing.T) {
		// @spec components/entity/concert/delete "Concert with a contested dispute"
		// @spec components/entity/organizer/delete "Contested dispute"
		cleanTables(t, db)
		e := seedRemovableEvent(t, db, entity.OrganizerStatusDeactivated)
		seedDispute(t, db, entity.OrderID(e.lottery.orderID), entity.DisputeStatusContested, disputeOpenTime, false)

		err := rdb.NewConcertRepository(db, testAnnouncer).Delete(ctx, e.eventID)
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		err = rdb.NewOrganizerRepository(db, testAnnouncer).Delete(ctx, e.organizerID)
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.True(t, rowExists(t, db, `SELECT 1 FROM events WHERE id = $1`, e.eventID))
	})

	t.Run("a settled dispute is removed with the concert", func(t *testing.T) {
		// @spec components/entity/concert/delete "Refunded order with a settled dispute"
		cleanTables(t, db)
		e := seedRemovableEvent(t, db, entity.OrganizerStatusActive)
		id := seedDispute(t, db, entity.OrderID(e.lottery.orderID), entity.DisputeStatusLost, disputeOpenTime, true)

		require.NoError(t, rdb.NewConcertRepository(db, testAnnouncer).Delete(ctx, e.eventID))

		assert.False(t, rowExists(t, db, `SELECT 1 FROM disputes WHERE id = $1`, string(id)))
		assert.False(t, rowExists(t, db, `SELECT 1 FROM orders WHERE id = $1`, e.lottery.orderID))
	})

	t.Run("a settled dispute is removed with the organizer", func(t *testing.T) {
		// @spec components/entity/organizer/delete "Settled dispute"
		cleanTables(t, db)
		e := seedRemovableEvent(t, db, entity.OrganizerStatusDeactivated)
		id := seedDispute(t, db, entity.OrderID(e.lottery.orderID), entity.DisputeStatusLost, disputeOpenTime, true)

		require.NoError(t, rdb.NewOrganizerRepository(db, testAnnouncer).Delete(ctx, e.organizerID))

		assert.False(t, rowExists(t, db, `SELECT 1 FROM disputes WHERE id = $1`, string(id)))
		assert.False(t, rowExists(t, db, `SELECT 1 FROM organizers WHERE id = $1`, e.organizerID))
	})
}

// The provider call and the record are separate methods, so a workflow can run
// the first as a step and the second as a transaction step.
func TestDisputeRepository_ProviderCallAndRecordAreSeparate(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	p := seedRefundablePurchase(t, db, 2)
	evidence := &entity.DisputeEvidence{}

	t.Run("concession", func(t *testing.T) {
		provider := newDisputeProvider()
		repo := rdb.NewDisputeRepository(db, provider)
		id := seedDispute(t, db, p.orderID, entity.DisputeStatusOpen, disputeOpenTime, false)

		require.NoError(t, repo.Concede(ctx, id))
		got, err := repo.Get(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, entity.DisputeStatusOpen, got.Status, "the concession records nothing")
		assert.Len(t, provider.conceded, 1)

		require.NoError(t, repo.RecordAccepted(ctx, id))
		require.NoError(t, repo.RecordAccepted(ctx, id))
		got, err = repo.Get(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, entity.DisputeStatusAccepted, got.Status)
		assert.Len(t, provider.conceded, 1, "the record calls no provider")
	})

	t.Run("evidence", func(t *testing.T) {
		provider := newDisputeProvider()
		repo := rdb.NewDisputeRepository(db, provider)
		id := seedDispute(t, db, p.orderID, entity.DisputeStatusOpen, disputeOpenTime, false)

		inquiry, err := repo.SendEvidence(ctx, id, evidence)
		require.NoError(t, err)
		got, err := repo.Get(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, entity.DisputeStatusOpen, got.Status, "sending records nothing")
		assert.Len(t, provider.submitted, 1)

		require.NoError(t, repo.RecordContested(ctx, id, inquiry))
		require.NoError(t, repo.RecordContested(ctx, id, inquiry))
		got, err = repo.Get(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, entity.DisputeStatusContested, got.Status)
		assert.Len(t, provider.submitted, 1, "the record calls no provider")
	})

	// The evidence went to the provider for an inquiry: an escalation recorded
	// before the record stays Open for its own answer.
	t.Run("an escalation between the evidence and its record stays open", func(t *testing.T) {
		provider := newDisputeProvider()
		repo := rdb.NewDisputeRepository(db, provider)
		id := seedDispute(t, db, p.orderID, entity.DisputeStatusOpen, disputeOpenTime, false)
		_, err := db.Pool.Exec(ctx, `UPDATE disputes SET inquiry = true WHERE id = $1`, string(id))
		require.NoError(t, err)

		inquiry, err := repo.SendEvidence(ctx, id, evidence)
		require.NoError(t, err)
		require.True(t, inquiry)
		_, err = db.Pool.Exec(ctx, `UPDATE disputes SET inquiry = false WHERE id = $1`, string(id))
		require.NoError(t, err)

		assert.ErrorIs(t, repo.RecordContested(ctx, id, inquiry), apperr.ErrFailedPrecondition)
		got, err := repo.Get(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, entity.DisputeStatusOpen, got.Status)
	})

	t.Run("an inquiry concedes nothing", func(t *testing.T) {
		provider := newDisputeProvider()
		repo := rdb.NewDisputeRepository(db, provider)
		id := seedDispute(t, db, p.orderID, entity.DisputeStatusOpen, disputeOpenTime, false)
		_, err := db.Pool.Exec(ctx, `UPDATE disputes SET inquiry = true WHERE id = $1`, string(id))
		require.NoError(t, err)

		require.NoError(t, repo.Concede(ctx, id))

		assert.Empty(t, provider.conceded)
	})
}
