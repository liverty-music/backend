package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/analyticslog"
)

// disputeSettleFacts is the recorded result of reading what a Lost or Accepted
// dispute is settled from, besides the Settlement.
type disputeSettleFacts struct {
	Order          entity.Order
	EventCancelled bool
	// OwnRefundMade means the fan also got the Order's own refund.
	OwnRefundMade bool
	// InquiryRefund is the refund made for an accepted inquiry; nil for a
	// chargeback.
	InquiryRefund *entity.ProviderRefund
}

// disputeSettleState is the recorded result of one read of the Settlement with
// what its split sizes depend on.
type disputeSettleState struct {
	Settlement     entity.Settlement
	RemainingClaim int64
	// Splits is what is left of each split after the settled partial disputes.
	Splits []int64
}

// Settle implements [DisputeUseCase].
func (uc *disputeUseCase) Settle(ctx context.Context, f Flow, req SettleDisputeRequest) (struct{}, error) {
	if req.Outcome == DisputeOutcomeWon {
		accepted, err := uc.acceptRefundedInquiry(ctx, f, req)
		if err != nil || accepted {
			return struct{}{}, err
		}
	}
	synced, err := uc.sync(ctx, f, "sync", req.OrderID, req.ProviderDisputeID)
	if err != nil {
		return struct{}{}, err
	}
	d := synced.Dispute
	switch {
	case d.Status == entity.DisputeStatusAccepted && req.Outcome == DisputeOutcomeWon:
		// An accepted inquiry closed after its refund, or a late win of an
		// accepted dispute.
		return struct{}{}, nil
	case d.Status == entity.DisputeStatusWon:
		return uc.settleWon(ctx, f, req.OrderID)
	case d.Status != entity.DisputeStatusLost && d.Status != entity.DisputeStatusAccepted:
		return struct{}{}, apperr.New(codes.FailedPrecondition, "the dispute is not closed",
			slog.String("provider_dispute_id", d.ProviderDisputeID), slog.String("status", d.Status.String()))
	case d.SettleTime != nil:
		return struct{}{}, nil
	}

	facts, err := disputeStep(ctx, f, "read the order", func(ctx context.Context) (disputeSettleFacts, error) {
		return uc.settleFacts(ctx, req.OrderID, &d)
	})
	if err != nil {
		return struct{}{}, err
	}
	partial, err := uc.settleMoney(ctx, f, facts, &d)
	if err != nil {
		return struct{}{}, err
	}

	return uc.pageOwed(ctx, f, facts, &d, partial)
}

// pageOwed ends the settlement in error, which pages an admin, when the fan was
// paid twice or the rest of a cancellation refund is owed.
func (uc *disputeUseCase) pageOwed(ctx context.Context, f Flow, facts disputeSettleFacts, d *entity.Dispute, partial bool) (struct{}, error) {
	attrs := []slog.Attr{
		slog.String("order_id", string(facts.Order.ID)),
		slog.String("provider_dispute_id", d.ProviderDisputeID),
	}
	var owed error
	switch {
	case facts.OwnRefundMade:
		owed = apperr.New(codes.FailedPrecondition, "the fan was paid twice: the order's own refund was made and the dispute was lost", attrs...)
	case partial && facts.EventCancelled && facts.Order.Status == entity.OrderStatusPaid:
		owed = apperr.New(codes.FailedPrecondition, "the rest of a cancellation refund is owed: run the admin refund of the order", attrs...)
	}
	if owed == nil {
		return struct{}{}, nil
	}
	return disputeStep(ctx, f, "page an admin", func(context.Context) (struct{}, error) {
		return struct{}{}, owed
	})
}

// acceptRefundedInquiry records Accepted an inquiry whose payment was refunded
// but whose acceptance was not recorded, before the sync of a won notice would
// close it Won: the provider closes a refunded inquiry that way, and a Won
// dispute would keep the refunded Order paid out. The refund is the platform's
// own for the inquiry, or one an admin made at the provider; the latter must
// cover the disputed amount, or an admin is paged. It then starts the
// settlement of the acceptance and reports true.
func (uc *disputeUseCase) acceptRefundedInquiry(ctx context.Context, f Flow, req SettleDisputeRequest) (bool, error) {
	accepted, err := disputeStep(ctx, f, "accept a refunded inquiry", func(ctx context.Context) (bool, error) {
		disputes, err := uc.Disputes.ListByOrder(ctx, req.OrderID)
		if err != nil {
			return false, err
		}
		for _, d := range disputes {
			if d.ProviderDisputeID != req.ProviderDisputeID || !awaitsAcceptedSettlement(d) {
				continue
			}
			refund, err := uc.inquiryRefund(ctx, req.OrderID, d)
			if err != nil || refund == nil {
				return false, err
			}
			if refund.Amount < d.Amount {
				return false, apperr.New(codes.FailedPrecondition, "less than the disputed amount was refunded: resolve the inquiry's refund",
					slog.String("order_id", string(req.OrderID)), slog.String("provider_dispute_id", d.ProviderDisputeID),
					slog.String("provider_refund_id", refund.ProviderRefundID))
			}
			return true, uc.Disputes.RecordAccepted(ctx, d.ID)
		}
		return false, nil
	})
	if err != nil || !accepted {
		return false, err
	}
	lost := SettleDisputeRequest{OrderID: req.OrderID, ProviderDisputeID: req.ProviderDisputeID, Outcome: DisputeOutcomeLost}
	deadline, err := disputeStep(ctx, f, "settle deadline", func(context.Context) (time.Time, error) {
		return uc.Clock().Add(disputeSettleDeadline), nil
	})
	if err != nil {
		return false, err
	}
	return true, f.Start(context.WithoutCancel(ctx), WorkflowSettleDispute, settleWorkflowID(req.ProviderDisputeID, lost.Outcome), lost,
		settlesInOrder(req.OrderID), WithDeadline(deadline))
}

// awaitsAcceptedSettlement reports whether a refunded Dispute still has its
// acceptance or its settlement to do: an inquiry that is Open or Contested, or
// already recorded Accepted and not settled (an earlier attempt may have
// recorded it and stopped before saying so; starting a settlement that started
// starts nothing).
func awaitsAcceptedSettlement(d *entity.Dispute) bool {
	return d.Inquiry && (d.IsOpen() ||
		(d.Status == entity.DisputeStatusAccepted && d.SettleTime == nil))
}

// inquiryRefund returns the refund that answered the inquiry: the platform's
// own for the Dispute, or else what was refunded at the provider without the
// platform, up to the disputed amount; nil when there is neither. What was
// refunded outside the platform answers each inquiry once: the amounts of the
// Order's other inquiries accepted that way are not counted again.
func (uc *disputeUseCase) inquiryRefund(ctx context.Context, orderID entity.OrderID, d *entity.Dispute) (*entity.ProviderRefund, error) {
	own, err := uc.Orders.GetProviderRefund(ctx, orderID, entity.RefundPurpose{DisputeID: d.ID})
	if err != nil || own != nil {
		return own, err
	}
	outside, err := uc.Orders.GetProviderRefund(ctx, orderID, entity.RefundPurpose{OutsidePlatform: true})
	if err != nil || outside == nil {
		return nil, err
	}
	disputes, err := uc.Disputes.ListByOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	left := *outside
	for _, other := range disputes {
		if other.ID == d.ID || !other.Inquiry || other.Status != entity.DisputeStatusAccepted {
			continue
		}
		refunded, err := uc.Orders.GetProviderRefund(ctx, orderID, entity.RefundPurpose{DisputeID: other.ID})
		if err != nil {
			return nil, err
		}
		if refunded == nil {
			left.Amount -= other.Amount
		}
	}
	if left.Amount <= 0 {
		return nil, nil
	}
	left.Amount = min(left.Amount, d.Amount)
	return &left, nil
}

// settleWon leaves the money of a won dispute, unless the Event was cancelled
// while the order was disputed and its refund is still owed.
func (uc *disputeUseCase) settleWon(ctx context.Context, f Flow, orderID entity.OrderID) (struct{}, error) {
	return disputeStep(ctx, f, "check the cancellation refund", func(ctx context.Context) (struct{}, error) {
		order, err := uc.Orders.Get(ctx, orderID)
		if err != nil {
			return struct{}{}, err
		}
		eventID, err := uc.Orders.GetEventID(ctx, orderID)
		if err != nil {
			return struct{}{}, err
		}
		event, err := uc.Events.Get(ctx, eventID)
		if err != nil {
			return struct{}{}, err
		}
		if order.Status == entity.OrderStatusPaid && event.HasPublishState(entity.PublishStateCancelled) {
			return struct{}{}, apperr.New(codes.FailedPrecondition, "a cancellation refund is owed after a won dispute: run the admin refund of the order",
				slog.String("order_id", string(orderID)))
		}
		return struct{}{}, nil
	})
}

func (uc *disputeUseCase) settleFacts(ctx context.Context, orderID entity.OrderID, d *entity.Dispute) (disputeSettleFacts, error) {
	var out disputeSettleFacts
	order, err := uc.Orders.Get(ctx, orderID)
	if err != nil {
		return out, err
	}
	out.Order = *order
	eventID, err := uc.Orders.GetEventID(ctx, orderID)
	if err != nil {
		return out, err
	}
	event, err := uc.Events.Get(ctx, eventID)
	if err != nil {
		return out, err
	}
	out.EventCancelled = event.HasPublishState(entity.PublishStateCancelled)
	ownRefund, err := uc.Orders.GetProviderRefund(ctx, orderID, entity.RefundPurpose{})
	if err != nil {
		return out, err
	}
	out.OwnRefundMade = ownRefund != nil
	if d.Inquiry && d.Status == entity.DisputeStatusAccepted {
		if out.InquiryRefund, err = uc.inquiryRefund(ctx, orderID, d); err != nil {
			return out, err
		}
	}
	return out, nil
}

// settleMoney applies the dispute to the Order and its Settlement, waiting for
// a release under way and reading the Settlement again when its status moved
// before the write. It reports whether the dispute was partial.
func (uc *disputeUseCase) settleMoney(ctx context.Context, f Flow, facts disputeSettleFacts, d *entity.Dispute) (bool, error) {
	var waits, rereads int
	for read := 1; ; read++ {
		state, err := disputeStep(ctx, f, fmt.Sprintf("read the settlement %d", read), func(ctx context.Context) (disputeSettleState, error) {
			return uc.settleState(ctx, &facts.Order)
		})
		if err != nil {
			return false, err
		}
		partial := !d.CoversWholeOrder(state.RemainingClaim)
		if state.Settlement.Status == entity.SettlementStatusReleasing {
			if waits == releaseWaitAttempts {
				return partial, apperr.New(codes.FailedPrecondition, "the settlement stayed releasing: resolve its release, then run the settlement of the dispute again",
					slog.String("settlement_id", string(state.Settlement.ID)))
			}
			waits++
			if _, _, err := f.Recv(ctx, releaseWaitTopic, releaseWaitInterval); err != nil {
				return partial, err
			}
			continue
		}
		if partial {
			err = uc.settlePartial(ctx, f, read, state, d)
		} else {
			err = uc.settleWhole(ctx, f, read, facts, state, d)
		}
		var moved *settlementMovedError
		if errors.As(err, &moved) && rereads < settleRereads {
			rereads++
			continue
		}
		return partial, err
	}
}

func (uc *disputeUseCase) settleState(ctx context.Context, order *entity.Order) (disputeSettleState, error) {
	var out disputeSettleState
	settlement, err := uc.Settlements.GetByOrderID(ctx, order.ID)
	if err != nil {
		return out, err
	}
	resold, err := uc.resoldCount(ctx, order.ID)
	if err != nil {
		return out, err
	}
	disputes, err := uc.Disputes.ListByOrder(ctx, order.ID)
	if err != nil {
		return out, err
	}
	shares := settlement.SharesAfter(order, resold, disputes)
	out.Settlement = *settlement
	out.RemainingClaim = shares.RemainingClaim
	out.Splits = shares.Splits
	return out, nil
}

// settlementMovedError is the refusal of a write because the Settlement left
// the status it was read in. A recorded step keeps only an error's code, so
// the writes return it from outside their step.
type settlementMovedError struct{ cause error }

func (e *settlementMovedError) Error() string { return e.cause.Error() }
func (e *settlementMovedError) Unwrap() error { return e.cause }

// movedOr marks a FailedPrecondition of a compare-and-set as a moved
// Settlement.
func movedOr(err error) error {
	if errors.Is(err, apperr.ErrFailedPrecondition) {
		return &settlementMovedError{err}
	}
	return err
}

// settleWhole claws back what is left of the Organizer's share and records the
// Order refunded with the reason Dispute, its Tickets voided.
func (uc *disputeUseCase) settleWhole(ctx context.Context, f Flow, read int, facts disputeSettleFacts, state disputeSettleState, d *entity.Dispute) error {
	commit := entity.RefundCommit{
		OrderID:   facts.Order.ID,
		Reason:    entity.RefundReasonDispute,
		DisputeID: d.ID,
	}
	if r := facts.InquiryRefund; r != nil {
		commit.Amount, commit.ProviderRefundID = r.Amount, r.ProviderRefundID
	}
	s := state.Settlement
	switch s.Status {
	case entity.SettlementStatusHeld:
		commit.SettlementID, commit.SettlementStatus = s.ID, entity.SettlementStatusHeld
	case entity.SettlementStatusReleased:
		reversed := make([]entity.SettlementSplit, len(s.Splits))
		copy(reversed, s.Splits)
		for i := range reversed {
			split := &reversed[i]
			if split.ProviderPayoutID == "" || split.ProviderPayoutReversalID != "" || state.Splits[i] <= 0 {
				continue
			}
			id, err := uc.reverse(ctx, f, s.ID, *split, state.Splits[i], "")
			if err != nil {
				return err
			}
			split.ProviderPayoutReversalID = id
		}
		commit.SettlementID, commit.SettlementStatus, commit.ReversedSplits = s.ID, entity.SettlementStatusReleased, reversed
	case entity.SettlementStatusReversed:
	default:
		return unexpectedSettlement(s)
	}
	_, err := disputeTransaction(ctx, f, fmt.Sprintf("record the refund %d", read), func(ctx context.Context) (struct{}, error) {
		c := commit
		c.RefundTime = uc.Clock()
		return struct{}{}, uc.Refunds.CommitRefund(ctx, c)
	})
	if err != nil {
		return movedOr(err)
	}
	uc.Logger.Info(ctx, "dispute settled: order refunded", analyticslog.Attrs(analyticslog.TopicPayment,
		slog.String("order_id", string(facts.Order.ID)),
		slog.String("provider_dispute_id", d.ProviderDisputeID),
	)...)
	return nil
}

// settlePartial takes back the Organizer's share of the disputed amount and
// leaves the Order and its Tickets as they are.
func (uc *disputeUseCase) settlePartial(ctx context.Context, f Flow, read int, state disputeSettleState, d *entity.Dispute) error {
	s := state.Settlement
	switch s.Status {
	case entity.SettlementStatusHeld:
		_, err := disputeStep(ctx, f, fmt.Sprintf("give up the disputed share %d", read), func(ctx context.Context) (struct{}, error) {
			return struct{}{}, uc.Settlements.GiveUpDisputedShare(ctx, s.ID, d.ID, uc.Clock())
		})
		return movedOr(err)
	case entity.SettlementStatusReleased:
		shares := entity.DisputeShares{Splits: state.Splits, RemainingClaim: state.RemainingClaim}
		var reversalIDs []string
		for i, part := range shares.ShareOf(d.Amount) {
			split := s.Splits[i]
			if split.ProviderPayoutID == "" || part <= 0 {
				continue
			}
			id, err := uc.reverse(ctx, f, s.ID, split, part, d.ID)
			if err != nil {
				return err
			}
			reversalIDs = append(reversalIDs, id)
		}
		return uc.markSettled(ctx, f, d.ID, reversalIDs)
	case entity.SettlementStatusReversed:
		// A cancellation refund or full resale already reversed it.
		return uc.markSettled(ctx, f, d.ID, nil)
	default:
		return unexpectedSettlement(s)
	}
}

// reverse claws amount of the split's payout back, for the Order's refund when
// disputeID is empty and for that dispute otherwise.
func (uc *disputeUseCase) reverse(ctx context.Context, f Flow, id entity.SettlementID, split entity.SettlementSplit, amount int64, disputeID entity.DisputeID) (string, error) {
	return disputeStep(ctx, f, "reverse the payout "+split.ProviderPayoutID, func(ctx context.Context) (string, error) {
		return uc.Settlements.ReversePayout(ctx, entity.ReversePayoutParams{
			SettlementID:     id,
			DisputeID:        disputeID,
			ProviderPayoutID: split.ProviderPayoutID,
			Amount:           amount,
		})
	})
}

func (uc *disputeUseCase) markSettled(ctx context.Context, f Flow, id entity.DisputeID, reversalIDs []string) error {
	_, err := disputeTransaction(ctx, f, "mark the dispute settled", func(ctx context.Context) (struct{}, error) {
		return struct{}{}, uc.Disputes.MarkSettled(ctx, id, uc.Clock(), reversalIDs)
	})
	return err
}

func unexpectedSettlement(s entity.Settlement) error {
	return apperr.New(codes.Internal, "a settlement in an unknown status cannot be settled",
		slog.String("settlement_id", string(s.ID)), slog.Int("status", int(s.Status)))
}
