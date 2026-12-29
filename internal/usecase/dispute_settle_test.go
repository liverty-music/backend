package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
)

// settleRun runs Settle for du_1 with the outcome.
func (f *disputeFixture) settleRun(flow usecase.Flow, outcome usecase.DisputeOutcome) error {
	_, err := f.uc.Settle(context.Background(), flow,
		usecase.SettleDisputeRequest{OrderID: f.order.ID, ProviderDisputeID: "du_1", Outcome: outcome})
	return err
}

// closed returns the fixture's dispute of amount in the status.
func (f *disputeFixture) closed(status entity.DisputeStatus, amount int64) *entity.Dispute {
	d := f.open(entity.DisputeReasonNotReceived, amount)
	d.Status = status
	return d
}

// ledger makes the Order's Disputes, resale listings and own refund readable.
func (f *disputeFixture) ledger(ownRefund *entity.ProviderRefund, disputes ...*entity.Dispute) {
	f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{}).Return(ownRefund, nil).Maybe()
	f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return(disputes, nil).Maybe()
	f.listings.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return(nil, nil).Maybe()
}

// released makes the Settlement Released with its split paid as tr_1.
func (f *disputeFixture) released() {
	f.settle.Status = entity.SettlementStatusReleased
	f.settle.Splits[0].ProviderPayoutID = "tr_1"
}

// commits records the refund committed.
func (f *disputeFixture) commits() *[]entity.RefundCommit {
	var got []entity.RefundCommit
	f.refunds.EXPECT().CommitRefund(mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, c entity.RefundCommit) error {
			got = append(got, c)
			return nil
		}).Once()
	return &got
}

// reverses expects amount of tr_1 to be clawed back for disputeID.
func (f *disputeFixture) reverses(amount int64, disputeID entity.DisputeID) {
	f.settlements.EXPECT().ReversePayout(mock.Anything, entity.ReversePayoutParams{
		SettlementID: "settle-1", DisputeID: disputeID, ProviderPayoutID: "tr_1", Amount: amount,
	}).Return("trr_1", nil).Once()
}

func TestDisputeUseCase_Settle_Outcome(t *testing.T) {
	t.Parallel()

	t.Run("leave everything of a won dispute", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Contested dispute won"
		f := newDisputeFixture(t)
		d := f.closed(entity.DisputeStatusWon, 10000)
		d.Status = entity.DisputeStatusContested
		f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return([]*entity.Dispute{d}, nil).Once()
		f.syncs(f.closed(entity.DisputeStatusWon, 10000), false)
		f.readable(0)

		require.NoError(t, f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeWon))
	})

	t.Run("accept a refunded inquiry the provider closed before it was recorded", func(t *testing.T) {
		t.Parallel()
		f := newDisputeFixture(t)
		d := f.open(entity.DisputeReasonNotReceived, 10000)
		d.Inquiry = true
		f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return([]*entity.Dispute{d}, nil).Once()
		f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{DisputeID: d.ID}).
			Return(&entity.ProviderRefund{ProviderRefundID: "re_1", Amount: 10000}, nil).Once()
		f.inquiryAccepted()
		flow := &inlineFlow{}

		require.NoError(t, f.settleRun(flow, usecase.DisputeOutcomeWon))

		assertSettles(t, flow)
	})

	// refundedOutside is a Contested inquiry of 10000 yen refunded at the
	// provider without the platform.
	refundedOutside := func(f *disputeFixture, amount int64) *entity.Dispute {
		d := f.open(entity.DisputeReasonDuplicate, 10000)
		d.Inquiry, d.Status = true, entity.DisputeStatusContested
		f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return([]*entity.Dispute{d}, nil).Twice()
		f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{DisputeID: d.ID}).Return(nil, nil).Once()
		f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{OutsidePlatform: true}).
			Return(&entity.ProviderRefund{ProviderRefundID: "re_dashboard", Amount: amount}, nil).Once()
		return d
	}

	t.Run("accept an inquiry an admin refunded at the provider", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Inquiry refunded outside the platform"
		f := newDisputeFixture(t)
		refundedOutside(f, 10000)
		f.inquiryAccepted()
		flow := &inlineFlow{}

		require.NoError(t, f.settleRun(flow, usecase.DisputeOutcomeWon))

		assertSettles(t, flow)
	})

	t.Run("record an inquiry closed with no refund of any kind as won", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Inquiry closed with no refund"
		// @spec components/usecase/dispute/settle "Contested inquiry reported won"
		f := newDisputeFixture(t)
		d := f.open(entity.DisputeReasonNotReceived, 10000)
		d.Inquiry, d.Status = true, entity.DisputeStatusContested
		f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return([]*entity.Dispute{d}, nil).Once()
		f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{DisputeID: d.ID}).Return(nil, nil).Once()
		outside := f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{OutsidePlatform: true}).Return(nil, nil).Once()
		// The refunds are read before the sync.
		f.disputes.EXPECT().Sync(mock.Anything, f.order.ID, "du_1").
			Return(f.closed(entity.DisputeStatusWon, 10000), false, nil).Once().NotBefore(outside)
		f.readable(0)
		flow := &inlineFlow{}

		require.NoError(t, f.settleRun(flow, usecase.DisputeOutcomeWon))

		assert.Empty(t, flow.started, "the money stays and nothing is settled")
	})

	t.Run("page an admin when the refund outside the platform is too small", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Inquiry partly refunded outside the platform"
		f := newDisputeFixture(t)
		refundedOutside(f, 4000)
		flow := &inlineFlow{}

		err := f.settleRun(flow, usecase.DisputeOutcomeWon)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Empty(t, flow.started, "the inquiry stays as it is")
	})

	t.Run("leave a second inquiry won when the outside refund answered the first", func(t *testing.T) {
		t.Parallel()
		f := newDisputeFixture(t)
		first := &entity.Dispute{ID: "dispute-0", Inquiry: true, Status: entity.DisputeStatusAccepted, Amount: 5000, SettleTime: new(disputeNow.Add(-time.Hour))}
		d := f.open(entity.DisputeReasonDuplicate, 5000)
		d.Inquiry, d.Status = true, entity.DisputeStatusContested
		f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return([]*entity.Dispute{first, d}, nil).Twice()
		f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{DisputeID: d.ID}).Return(nil, nil).Once()
		f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{DisputeID: first.ID}).Return(nil, nil).Once()
		f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{OutsidePlatform: true}).
			Return(&entity.ProviderRefund{ProviderRefundID: "re_dashboard", Amount: 5000}, nil).Once()
		won := f.closed(entity.DisputeStatusWon, 5000)
		f.syncs(won, false)
		f.readable(0)
		flow := &inlineFlow{}

		require.NoError(t, f.settleRun(flow, usecase.DisputeOutcomeWon))

		assert.Empty(t, flow.started)
	})

	// 10000 yen was refunded outside the platform, 4000 of which answered
	// another inquiry: exactly 6000 counts for the named one.
	// @spec components/usecase/dispute/settle "Another inquiry already accepted without its own refund"
	for _, tt := range []struct {
		name     string
		disputed int64
		wantErr  error
	}{
		{name: "what another inquiry used is not counted again: 6000 is covered", disputed: 6000},
		{name: "what another inquiry used is not counted again: 6001 is not covered", disputed: 6001, wantErr: apperr.ErrFailedPrecondition},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newDisputeFixture(t)
			first := &entity.Dispute{ID: "dispute-0", Inquiry: true, Status: entity.DisputeStatusAccepted, Amount: 4000, SettleTime: new(disputeNow.Add(-time.Hour))}
			d := f.open(entity.DisputeReasonDuplicate, tt.disputed)
			d.Inquiry, d.Status = true, entity.DisputeStatusContested
			f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return([]*entity.Dispute{first, d}, nil).Twice()
			f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{DisputeID: d.ID}).Return(nil, nil).Once()
			f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{DisputeID: first.ID}).Return(nil, nil).Once()
			f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{OutsidePlatform: true}).
				Return(&entity.ProviderRefund{ProviderRefundID: "re_dashboard", Amount: 10000}, nil).Once()
			if tt.wantErr == nil {
				f.inquiryAccepted()
			}
			flow := &inlineFlow{}

			err := f.settleRun(flow, usecase.DisputeOutcomeWon)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				assert.Empty(t, flow.started)
				return
			}
			require.NoError(t, err)
			assertSettles(t, flow)
		})
	}

	t.Run("change nothing when an accepted inquiry closes", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Accepted inquiry closed"
		f := newDisputeFixture(t)
		d := f.closed(entity.DisputeStatusAccepted, 10000)
		d.Inquiry = true
		d.SettleTime = new(disputeNow.Add(-time.Hour))
		f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return([]*entity.Dispute{d}, nil).Once()
		f.syncs(d, false)

		require.NoError(t, f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeWon))
	})

	t.Run("start the settlement again when the acceptance was recorded and its result lost", func(t *testing.T) {
		t.Parallel()
		f := newDisputeFixture(t)
		d := f.closed(entity.DisputeStatusAccepted, 10000)
		d.Inquiry = true
		f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return([]*entity.Dispute{d}, nil).Once()
		f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{DisputeID: d.ID}).
			Return(&entity.ProviderRefund{ProviderRefundID: "re_1", Amount: 10000}, nil).Once()
		// Accept changes nothing for a Dispute already Accepted.
		f.inquiryAccepted()
		flow := &inlineFlow{}

		require.NoError(t, f.settleRun(flow, usecase.DisputeOutcomeWon))

		assertSettles(t, flow)
	})

	t.Run("page an admin about a late win", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Late win"
		f := newDisputeFixture(t)
		f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return(nil, nil).Once()
		f.disputes.EXPECT().Sync(mock.Anything, f.order.ID, "du_1").
			Return(nil, false, apperr.New(codes.FailedPrecondition, "the provider reports the other outcome")).Once()

		err := f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeWon)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	t.Run("page an admin about a cancellation refund owed after a win", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Cancelled while contested"
		f := newDisputeFixture(t)
		f.event.PublishState = new(entity.PublishStateCancelled)
		f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return(nil, nil).Once()
		f.syncs(f.closed(entity.DisputeStatusWon, 10000), false)
		f.readable(0)

		err := f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeWon)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
}

func TestDisputeUseCase_Settle_Whole(t *testing.T) {
	t.Parallel()

	t.Run("record the refund made outside the platform for an accepted inquiry", func(t *testing.T) {
		t.Parallel()
		f := newDisputeFixture(t)
		d := f.closed(entity.DisputeStatusAccepted, 10000)
		d.Inquiry = true
		f.syncs(d, false)
		f.readable(0)
		f.ledger(nil, d)
		f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{DisputeID: d.ID}).Return(nil, nil).Once()
		f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{OutsidePlatform: true}).
			Return(&entity.ProviderRefund{ProviderRefundID: "re_dashboard", Amount: 10000}, nil).Once()
		got := f.commits()

		require.NoError(t, f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeLost))

		assert.Equal(t, "re_dashboard", (*got)[0].ProviderRefundID)
		assert.Equal(t, int64(10000), (*got)[0].Amount)
		assert.Equal(t, entity.SettlementStatusHeld, (*got)[0].SettlementStatus)
	})

	t.Run("reverse a held settlement and refund the order", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Lost before the payout"
		f := newDisputeFixture(t)
		d := f.closed(entity.DisputeStatusLost, 10000)
		f.syncs(d, false)
		f.readable(0)
		f.ledger(nil, d)
		got := f.commits()

		require.NoError(t, f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeLost))

		assert.Equal(t, []entity.RefundCommit{{
			OrderID: "order-1", Reason: entity.RefundReasonDispute, DisputeID: "dispute-1", RefundTime: disputeNow,
			SettlementID: "settle-1", SettlementStatus: entity.SettlementStatusHeld,
		}}, *got)
	})

	t.Run("claw back a released payout and refund the order", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Lost after the payout"
		f := newDisputeFixture(t)
		f.released()
		d := f.closed(entity.DisputeStatusLost, 10000)
		f.syncs(d, false)
		f.readable(0)
		f.ledger(nil, d)
		f.reverses(9500, "")
		got := f.commits()

		require.NoError(t, f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeLost))

		c := (*got)[0]
		assert.Equal(t, entity.SettlementStatusReleased, c.SettlementStatus)
		assert.Equal(t, "trr_1", c.ReversedSplits[0].ProviderPayoutReversalID)
	})

	t.Run("record an accepted inquiry's refund", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Inquiry accepted"
		f := newDisputeFixture(t)
		d := f.closed(entity.DisputeStatusAccepted, 10000)
		d.Inquiry = true
		f.syncs(d, false)
		f.readable(0)
		f.ledger(nil, d)
		f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{DisputeID: d.ID}).
			Return(&entity.ProviderRefund{ProviderRefundID: "re_1", Amount: 10000}, nil).Once()
		got := f.commits()

		require.NoError(t, f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeLost))

		c := (*got)[0]
		assert.Equal(t, int64(10000), c.Amount)
		assert.Equal(t, "re_1", c.ProviderRefundID)
		assert.Equal(t, entity.SettlementStatusHeld, c.SettlementStatus)
	})

	// releaseThenReleased reports the Settlement in first once and then
	// Released with its split paid.
	releaseThenReleased := func(f *disputeFixture, first entity.SettlementStatus) {
		held := *f.settle
		held.Status = first
		held.Splits = []entity.SettlementSplit{{PayeeOrganizerID: "org-1", Amount: 9500}}
		f.settlements.EXPECT().GetByOrderID(mock.Anything, f.order.ID).Return(&held, nil).Once()
		f.released()
	}

	t.Run("wait for a release under way and claw back its payout", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Release under way"
		f := newDisputeFixture(t)
		d := f.closed(entity.DisputeStatusAccepted, 10000)
		f.syncs(d, false)
		releaseThenReleased(f, entity.SettlementStatusReleasing)
		f.readable(0)
		f.ledger(nil, d)
		f.reverses(9500, "")
		got := f.commits()

		require.NoError(t, f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeLost))

		assert.Equal(t, entity.SettlementStatusReleased, (*got)[0].SettlementStatus)
	})

	t.Run("page an admin when the release never ends", func(t *testing.T) {
		t.Parallel()
		f := newDisputeFixture(t)
		f.settle.Status = entity.SettlementStatusReleasing
		d := f.closed(entity.DisputeStatusLost, 10000)
		f.syncs(d, false)
		f.readable(0)
		f.ledger(nil, d)
		flow := &waitCountingFlow{}

		err := f.settleRun(flow, usecase.DisputeOutcomeLost)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Equal(t, 72, flow.waits)
		assert.Equal(t, 12*time.Hour, flow.waited)
	})

	t.Run("read again when a release claimed the settlement before the record", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Released between the read and the record"
		f := newDisputeFixture(t)
		d := f.closed(entity.DisputeStatusLost, 10000)
		f.syncs(d, false)
		releaseThenReleased(f, entity.SettlementStatusHeld)
		releasing := *f.settle
		releasing.Status = entity.SettlementStatusReleasing
		f.settlements.EXPECT().GetByOrderID(mock.Anything, f.order.ID).Return(&releasing, nil).Once()
		f.readable(0)
		f.ledger(nil, d)
		f.refunds.EXPECT().CommitRefund(mock.Anything, mock.Anything).
			Return(apperr.New(codes.FailedPrecondition, "claimed")).Once()
		f.reverses(9500, "")
		got := f.commits()

		require.NoError(t, f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeLost))

		assert.Equal(t, entity.SettlementStatusReleased, (*got)[0].SettlementStatus)
	})

	t.Run("claw back what a partial dispute left", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Whole dispute after a partial claw-back"
		f := newDisputeFixture(t)
		f.released()
		earlier := &entity.Dispute{ID: "dispute-0", Status: entity.DisputeStatusLost, Amount: 5000,
			SettleTime: new(disputeNow.Add(-time.Hour)), ProviderPayoutReversalIDs: []string{"trr_0"}}
		d := f.closed(entity.DisputeStatusLost, 5000)
		f.syncs(d, false)
		f.readable(0)
		f.ledger(nil, earlier, d)
		f.reverses(4750, "")
		got := f.commits()

		require.NoError(t, f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeLost))

		assert.Len(t, *got, 1)
	})

	t.Run("page an admin when the fan was already refunded for the cancellation", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Lost after a cancellation refund"
		f := newDisputeFixture(t)
		f.order.Status = entity.OrderStatusRefunded
		f.order.Refund = &entity.OrderRefund{Reason: entity.RefundReasonCancellation, Amount: 10000}
		f.settle.Status = entity.SettlementStatusReversed
		d := f.closed(entity.DisputeStatusLost, 10000)
		f.syncs(d, false)
		f.readable(0)
		f.ledger(&entity.ProviderRefund{ProviderRefundID: "re_own", Amount: 10000}, d)
		got := f.commits()

		err := f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeLost)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Empty(t, (*got)[0].SettlementID, "nothing more is clawed back")
	})

	t.Run("settle a second lost dispute without another claw-back", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Second lost dispute"
		f := newDisputeFixture(t)
		f.order.Status = entity.OrderStatusRefunded
		f.order.Refund = &entity.OrderRefund{Reason: entity.RefundReasonDispute}
		f.settle.Status = entity.SettlementStatusReversed
		first := &entity.Dispute{ID: "dispute-0", Status: entity.DisputeStatusLost, Amount: 10000, SettleTime: new(disputeNow.Add(-time.Hour))}
		d := f.closed(entity.DisputeStatusLost, 10000)
		f.syncs(d, false)
		f.readable(0)
		f.ledger(nil, first, d)
		got := f.commits()

		require.NoError(t, f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeLost))

		assert.Empty(t, (*got)[0].SettlementID)
		assert.Equal(t, d.ID, (*got)[0].DisputeID)
	})
}

func TestDisputeUseCase_Settle_Partial(t *testing.T) {
	t.Parallel()

	t.Run("lower a held settlement", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Partial dispute lost before the payout"
		f := newDisputeFixture(t)
		d := f.closed(entity.DisputeStatusLost, 5000)
		f.syncs(d, false)
		f.readable(0)
		f.ledger(nil, d)
		// GiveUpDisputedShare lowers the split to 4750 yen and settles the
		// Dispute; the Order is not touched.
		f.settlements.EXPECT().GiveUpDisputedShare(mock.Anything, entity.SettlementID("settle-1"), d.ID, disputeNow).Return(nil).Once()

		require.NoError(t, f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeLost))
	})

	t.Run("claw back the share of a released payout", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Partial dispute lost after the payout"
		f := newDisputeFixture(t)
		f.released()
		d := f.closed(entity.DisputeStatusLost, 5000)
		f.syncs(d, false)
		f.readable(0)
		f.ledger(nil, d)
		f.reverses(4750, d.ID)
		f.disputes.EXPECT().MarkSettled(mock.Anything, d.ID, disputeNow, []string{"trr_1"}).Return(nil).Once()

		require.NoError(t, f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeLost))
	})

	t.Run("settle without a claw-back after a cancellation refund", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Partial dispute after a cancellation refund"
		f := newDisputeFixture(t)
		f.order.Status = entity.OrderStatusRefunded
		f.order.Refund = &entity.OrderRefund{Reason: entity.RefundReasonCancellation, Amount: 10000}
		f.settle.Status = entity.SettlementStatusReversed
		d := f.closed(entity.DisputeStatusLost, 5000)
		f.syncs(d, false)
		f.readable(0)
		f.ledger(&entity.ProviderRefund{ProviderRefundID: "re_own", Amount: 10000}, d)
		f.disputes.EXPECT().MarkSettled(mock.Anything, d.ID, disputeNow, []string(nil)).Return(nil).Once()

		err := f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeLost)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	t.Run("page an admin for the rest of a cancelled concert", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/settle "Partial dispute on a cancelled concert"
		f := newDisputeFixture(t)
		f.event.PublishState = new(entity.PublishStateCancelled)
		d := f.closed(entity.DisputeStatusAccepted, 5000)
		f.syncs(d, false)
		f.readable(0)
		f.ledger(nil, d)
		f.settlements.EXPECT().GiveUpDisputedShare(mock.Anything, entity.SettlementID("settle-1"), d.ID, disputeNow).Return(nil).Once()

		err := f.settleRun(&inlineFlow{}, usecase.DisputeOutcomeLost)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
}

// waitCountingFlow runs steps inline and counts the durable waits.
type waitCountingFlow struct {
	inlineFlow
	waits  int
	waited time.Duration
}

func (f *waitCountingFlow) Recv(_ context.Context, _ string, timeout time.Duration) ([]byte, bool, error) {
	f.waits++
	f.waited += timeout
	return nil, false, nil
}
