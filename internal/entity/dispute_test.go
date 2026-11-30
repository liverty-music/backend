package entity_test

import (
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"

	"github.com/liverty-music/backend/internal/entity"
)

func TestDispute_Lifecycle(t *testing.T) {
	t.Parallel()
	settled := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	t.Run("a contested dispute is open", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute "Contested dispute is open"
		assert.True(t, (&entity.Dispute{Status: entity.DisputeStatusContested}).IsOpen())
	})

	t.Run("an accepted dispute is closed for good", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute "Accepted dispute is closed"
		d := &entity.Dispute{Status: entity.DisputeStatusAccepted, ProviderDisputeID: "du_1"}
		assert.False(t, d.IsOpen())
		escalated, changed, err := d.SyncWith(&entity.ProviderDispute{State: entity.ProviderDisputeStateAwaitingResponse})
		assert.NoError(t, err)
		assert.False(t, escalated)
		assert.False(t, changed)
		assert.Equal(t, entity.DisputeStatusAccepted, d.Status)
	})

	t.Run("a lost dispute not yet applied is unsettled and its order disputed", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute "Lost and not yet applied"
		d := &entity.Dispute{Status: entity.DisputeStatusLost}
		assert.True(t, d.IsUnsettled())
		assert.True(t, entity.IsDisputed([]*entity.Dispute{d}))
	})

	t.Run("a lost dispute applied is not unsettled", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute "Lost and applied"
		d := &entity.Dispute{Status: entity.DisputeStatusLost, SettleTime: &settled}
		assert.False(t, d.IsUnsettled())
		assert.False(t, entity.IsDisputed([]*entity.Dispute{d}))
	})
}

func TestDispute_Response(t *testing.T) {
	t.Parallel()
	due := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	dispute := func(reason entity.DisputeReason) *entity.Dispute {
		return &entity.Dispute{Reason: reason, EvidenceDueTime: &due}
	}
	noDue := &entity.Dispute{Reason: entity.DisputeReasonNotReceived}

	tests := []struct {
		name    string
		dispute *entity.Dispute
		facts   entity.DisputeFacts
		want    entity.DisputeResponse
	}{
		// @spec components/entity/dispute "Cannot be contested"
		{"no evidence due time", noDue, entity.DisputeFacts{}, entity.DisputeResponseAccept},
		// @spec components/entity/dispute "Already refunded for a cancellation"
		{"already refunded", dispute(entity.DisputeReasonNotReceived), entity.DisputeFacts{OwnRefundMade: true}, entity.DisputeResponseContest},
		// @spec components/entity/dispute "Refund made but not yet recorded"
		{"refund made on a cancelled event", dispute(entity.DisputeReasonNotReceived), entity.DisputeFacts{OwnRefundMade: true, EventCancelled: true}, entity.DisputeResponseContest},
		// @spec components/entity/dispute "Cancelled event not yet refunded"
		{"cancelled event", dispute(entity.DisputeReasonNotReceived), entity.DisputeFacts{EventCancelled: true}, entity.DisputeResponseAccept},
		// @spec components/entity/dispute "Nobody entered the concert"
		{"nobody entered", dispute(entity.DisputeReasonNotReceived), entity.DisputeFacts{CancellationLimitPassed: true}, entity.DisputeResponseReview},
		// @spec components/entity/dispute "Verified fraud claim on a concert nobody entered"
		{"verified fraud, nobody entered", dispute(entity.DisputeReasonFraud), entity.DisputeFacts{CancellationLimitPassed: true, CardholderVerified: true}, entity.DisputeResponseReview},
		// @spec components/entity/dispute "Fraud claim on a verified payment"
		// @spec components/entity/dispute "Fraud claim on a wallet payment"
		{"verified fraud", dispute(entity.DisputeReasonFraud), entity.DisputeFacts{CardholderVerified: true}, entity.DisputeResponseContest},
		// @spec components/entity/dispute "Attempt acknowledged without authentication"
		// @spec components/entity/dispute "Fraud claim without verification"
		{"unverified fraud", dispute(entity.DisputeReasonFraud), entity.DisputeFacts{}, entity.DisputeResponseAccept},
		// @spec components/entity/dispute "Duplicate claim"
		{"duplicate", dispute(entity.DisputeReasonDuplicate), entity.DisputeFacts{}, entity.DisputeResponseReview},
		{"not as described", dispute(entity.DisputeReasonNotAsDescribed), entity.DisputeFacts{}, entity.DisputeResponseReview},
		{"compliance", dispute(entity.DisputeReasonCompliance), entity.DisputeFacts{}, entity.DisputeResponseReview},
		// @spec components/entity/dispute "Not received before the event"
		{"not received before the event", dispute(entity.DisputeReasonNotReceived), entity.DisputeFacts{}, entity.DisputeResponseContest},
		// @spec components/entity/dispute "No-show after the event"
		{"no-show after the event", dispute(entity.DisputeReasonCreditNotProcessed), entity.DisputeFacts{CancellationLimitPassed: true, AnyoneAdmitted: true}, entity.DisputeResponseContest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.dispute.Response(tt.facts))
		})
	}
}

func TestDispute_Shares(t *testing.T) {
	t.Parallel()
	settleTime := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	order := &entity.Order{Amount: 10000, TicketCount: 2}
	settled := &entity.Dispute{Status: entity.DisputeStatusLost, Amount: 5000, SettleTime: &settleTime}
	covers := func(amount int64, resold int, disputes ...*entity.Dispute) bool {
		return (&entity.Dispute{Amount: amount}).CoversWholeOrder(order.RemainingClaim(resold, disputes))
	}

	t.Run("whole or partial", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute "Whole order disputed"
		assert.True(t, covers(10000, 0))
		// @spec components/entity/dispute "Rest of a partly resold order"
		assert.True(t, covers(5000, 1))
		// @spec components/entity/dispute "Part of an order disputed"
		assert.False(t, covers(5000, 0))
		// @spec components/entity/dispute "Rest after a settled partial dispute"
		assert.True(t, covers(5000, 0, settled))
	})

	settlement := func(split int64) *entity.Settlement {
		return &entity.Settlement{Status: entity.SettlementStatusHeld, Splits: []entity.SettlementSplit{{Amount: split}}}
	}

	t.Run("half of an order lost", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute "Half of an order lost"
		shares := settlement(9500).SharesAfter(order, 0, nil)
		assert.Equal(t, []int64{4750}, shares.ShareOf(5000))
	})

	t.Run("after a resale", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute "After a resale"
		shares := settlement(4750).SharesAfter(order, 1, nil)
		assert.Equal(t, []int64{2375}, shares.ShareOf(2500))
	})

	t.Run("second partial dispute, the first given up before the payout", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute "Second partial dispute"
		shares := settlement(4750).SharesAfter(order, 0, []*entity.Dispute{settled})
		assert.Equal(t, []int64{2375}, shares.ShareOf(2500))
	})

	t.Run("a claw-back after the payout is computed again from its dispute", func(t *testing.T) {
		t.Parallel()
		clawed := *settled
		clawed.ProviderPayoutReversalIDs = []string{"trr_1"}
		shares := settlement(9500).SharesAfter(order, 0, []*entity.Dispute{&clawed})
		assert.Equal(t, []int64{4750}, shares.Splits)
		assert.Equal(t, int64(5000), shares.RemainingClaim)
		assert.Equal(t, []int64{2375}, shares.ShareOf(2500))
	})

	t.Run("a dispute that covers the whole claim gives up no share", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/settlement/give-up-disputed-share "Dispute grown to the whole claim"
		s := settlement(4750)
		d := &entity.Dispute{Status: entity.DisputeStatusLost, Amount: 5000}
		err := s.GiveUpDisputedShare(d, s.SharesAfter(order, 0, []*entity.Dispute{settled}))
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Equal(t, int64(4750), s.Splits[0].Amount)
	})

	t.Run("the share is rounded down", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, int64(3166), entity.OrganizerShare(3333, 9500, 10000))
		assert.Equal(t, int64(9500), entity.OrganizerShare(20000, 9500, 10000))
		assert.Zero(t, entity.OrganizerShare(100, 9500, 0))
	})
}

func TestDispute_Validate(t *testing.T) {
	t.Parallel()

	valid := &entity.Dispute{Amount: 1, ProviderDisputeID: "du_1"}
	assert.NoError(t, valid.Validate())

	t.Run("zero amount", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute "Zero amount"
		assert.ErrorIs(t, (&entity.Dispute{ProviderDisputeID: "du_1"}).Validate(), apperr.ErrInvalidArgument)
	})

	t.Run("a provider dispute id out of range", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, (&entity.Dispute{Amount: 1}).Validate(), apperr.ErrInvalidArgument)
		long := make([]byte, 256)
		assert.ErrorIs(t, (&entity.Dispute{Amount: 1, ProviderDisputeID: string(long)}).Validate(), apperr.ErrInvalidArgument)
	})
}
