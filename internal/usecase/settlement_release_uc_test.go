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

// releaseOf returns a fixture whose one Settlement is Releasing under claim-1,
// with one split of 9500 yen and the Organizer's Active payout account.
func releaseOf(t *testing.T) (*settlementFixture, *entity.Settlement, *entity.Order, usecase.ReleaseSettlementRequest) {
	t.Helper()
	s, order := dueSettlement("1")
	s.Status, s.ReleaseClaim = entity.SettlementStatusReleasing, "claim-1"
	f := newSettlementFixture(t, 7*24*time.Hour, func() time.Time { return dueNow })
	f.orders.EXPECT().Get(mock.Anything, s.OrderID).Return(order, nil)
	f.settlements.EXPECT().GetByOrderID(mock.Anything, s.OrderID).Return(s, nil).Maybe()
	f.accounts.EXPECT().GetByOrganizerID(mock.Anything, "org-1").Return(activeAccount(), nil).Maybe()
	return f, s, order, usecase.ReleaseSettlementRequest{OrderID: order.ID, ReleaseClaim: "claim-1"}
}

// paidSplits is the release record of the fixture's split paid as tr_1.
var paidSplits = []entity.SettlementSplit{{PayeeOrganizerID: "org-1", Amount: 9500, ProviderPayoutID: "tr_1"}}

func TestSettlementUseCase_Release(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("pay the split and record the release", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release "Settlement released"
		f, s, order, in := releaseOf(t)
		f.orders.EXPECT().GetProviderChargeID(mock.Anything, order.Payment.ProviderPaymentID).Return("ch_1", nil).Once()
		f.settlements.EXPECT().CreatePayout(mock.Anything, entity.PayoutParams{
			SettlementID: s.ID, PayeeProviderAccountID: "acct_1", ProviderChargeID: "ch_1", Amount: 9500, Currency: "JPY",
		}).Return("tr_1", nil).Once()
		f.settlements.EXPECT().MarkReleased(mock.Anything, s.ID, "claim-1", "ch_1", dueNow, paidSplits).Return(nil).Once()

		_, err := f.uc.Release(ctx, &inlineFlow{}, in)

		require.NoError(t, err)
	})

	t.Run("pay nothing under a claim the settlement left", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release "Claimed again after a hand-back"
		f, s, order, in := releaseOf(t)
		s.ReleaseClaim = "claim-2"

		_, err := f.uc.Release(ctx, &inlineFlow{}, in)
		require.NoError(t, err)
		f.assertNotPaidOut(t)

		// The new claim has a release of its own.
		f.orders.EXPECT().GetProviderChargeID(mock.Anything, order.Payment.ProviderPaymentID).Return("ch_1", nil).Once()
		f.settlements.EXPECT().CreatePayout(mock.Anything, mock.Anything).Return("tr_1", nil).Once()
		f.settlements.EXPECT().MarkReleased(mock.Anything, s.ID, "claim-2", "ch_1", dueNow, paidSplits).Return(nil).Once()
		_, err = f.uc.Release(ctx, &inlineFlow{}, usecase.ReleaseSettlementRequest{OrderID: order.ID, ReleaseClaim: "claim-2"})
		require.NoError(t, err)
	})

	t.Run("resume after paying without paying again", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release "Interrupted after paying"
		f, s, order, in := releaseOf(t)
		f.orders.EXPECT().GetProviderChargeID(mock.Anything, order.Payment.ProviderPaymentID).Return("ch_1", nil).Once()
		f.settlements.EXPECT().CreatePayout(mock.Anything, mock.Anything).Return("tr_1", nil).Once()
		f.settlements.EXPECT().MarkReleased(mock.Anything, s.ID, "claim-1", "ch_1", dueNow, paidSplits).Return(nil).Once()
		flow := newReplayFlow()
		flow.stopAt = "mark released"

		_, err := f.uc.Release(ctx, flow, in)
		require.ErrorIs(t, err, errStopped)
		flow.stopAt = ""
		_, err = f.uc.Release(ctx, flow, in)

		require.NoError(t, err)
	})

	t.Run("resume after recording", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release "Interrupted after recording"
		f, s, order, in := releaseOf(t)
		f.orders.EXPECT().GetProviderChargeID(mock.Anything, order.Payment.ProviderPaymentID).Return("ch_1", nil).Once()
		f.settlements.EXPECT().CreatePayout(mock.Anything, mock.Anything).Return("tr_1", nil).Once()
		// The release is recorded and the worker stops before it learns so:
		// the record is written again, and succeeds again.
		f.settlements.EXPECT().MarkReleased(mock.Anything, s.ID, "claim-1", "ch_1", dueNow, paidSplits).
			Return(apperr.New(codes.Unavailable, "response lost")).Once()
		f.settlements.EXPECT().MarkReleased(mock.Anything, s.ID, "claim-1", "ch_1", dueNow, paidSplits).Return(nil).Once()
		flow := newReplayFlow()

		_, err := f.uc.Release(ctx, flow, in)
		require.ErrorIs(t, err, apperr.ErrUnavailable)
		_, err = f.uc.Release(ctx, flow, in)

		require.NoError(t, err)
	})

	t.Run("retry an unreachable payout and pay once", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release "Payments unreachable for a while"
		f, s, order, in := releaseOf(t)
		f.orders.EXPECT().GetProviderChargeID(mock.Anything, order.Payment.ProviderPaymentID).Return("ch_1", nil).Once()
		f.settlements.EXPECT().CreatePayout(mock.Anything, mock.Anything).Return("", apperr.New(codes.Unavailable, "down")).Once()
		f.settlements.EXPECT().CreatePayout(mock.Anything, mock.Anything).Return("tr_1", nil).Once()
		f.settlements.EXPECT().MarkReleased(mock.Anything, s.ID, "claim-1", "ch_1", mock.Anything, paidSplits).Return(nil).Once()

		_, err := f.uc.Release(ctx, &retryingFlow{}, in)

		require.NoError(t, err)
		f.settlements.AssertNotCalled(t, "Unclaim", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("hand back a refused payout", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release "Payout account refuses the payout"
		f, s, order, in := releaseOf(t)
		f.orders.EXPECT().GetProviderChargeID(mock.Anything, order.Payment.ProviderPaymentID).Return("ch_1", nil).Once()
		f.settlements.EXPECT().CreatePayout(mock.Anything, mock.Anything).
			Return("", apperr.New(codes.FailedPrecondition, "the account cannot receive transfers")).Once()
		f.settlements.EXPECT().Unclaim(mock.Anything, s.ID, "claim-1").Return(nil).Once()

		_, err := f.uc.Release(ctx, &inlineFlow{}, in)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	t.Run("leave an unknown outcome releasing", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release "Outcome unknown"
		f, _, order, in := releaseOf(t)
		f.orders.EXPECT().GetProviderChargeID(mock.Anything, order.Payment.ProviderPaymentID).Return("ch_1", nil).Once()
		f.settlements.EXPECT().CreatePayout(mock.Anything, mock.Anything).Return("", apperr.New(codes.Internal, "500")).Once()

		_, err := f.uc.Release(ctx, &inlineFlow{}, in)

		assert.ErrorIs(t, err, apperr.ErrInternal)
		f.settlements.AssertNotCalled(t, "Unclaim", mock.Anything, mock.Anything, mock.Anything)
		f.settlements.AssertNotCalled(t, "MarkReleased", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("leave a failure after a paid split releasing", func(t *testing.T) {
		t.Parallel()
		f, s, order, in := releaseOf(t)
		s.Splits = []entity.SettlementSplit{{PayeeOrganizerID: "org-1", Amount: 5000}, {PayeeOrganizerID: "org-2", Amount: 4000}}
		f.orders.EXPECT().GetProviderChargeID(mock.Anything, order.Payment.ProviderPaymentID).Return("ch_1", nil).Once()
		f.settlements.EXPECT().CreatePayout(mock.Anything, mock.Anything).Return("tr_1", nil).Once()
		f.settlements.EXPECT().CreatePayout(mock.Anything, mock.Anything).
			Return("", apperr.New(codes.FailedPrecondition, "refused")).Once()

		_, err := f.uc.Release(ctx, &inlineFlow{}, in)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		f.settlements.AssertNotCalled(t, "Unclaim", mock.Anything, mock.Anything, mock.Anything)
	})
}
