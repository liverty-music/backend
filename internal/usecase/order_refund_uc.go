package usecase

import (
	"context"
	"errors"
	"log/slog"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/analyticslog"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// RefundReason is why an Order is refunded; see [entity.RefundReason].
type RefundReason = entity.RefundReason

const (
	// RefundReasonUnspecified is the zero value; rejected at the boundary.
	RefundReasonUnspecified = entity.RefundReasonUnspecified
	// RefundReasonCancellation is an event cancellation (中止).
	RefundReasonCancellation = entity.RefundReasonCancellation
	// RefundReasonDispute is a chargeback / dispute.
	RefundReasonDispute = entity.RefundReasonDispute
)

// Refund implements [OrderUseCase].
func (uc *orderUseCase) Refund(ctx context.Context, orderID entity.OrderID, reason RefundReason) (*entity.Order, error) {
	if reason != RefundReasonCancellation {
		return nil, apperr.New(codes.InvalidArgument, "only a cancellation is refunded; a dispute is settled by its outcome",
			slog.String("reason", reason.String()))
	}

	order, err := uc.orderRepo.Get(ctx, orderID)
	if err != nil {
		return nil, err // propagates NotFound
	}

	// -- idempotency: already refunded → return as-is (no double-refund). --
	if order.Status == entity.OrderStatusRefunded {
		uc.logger.Info(ctx, "refund order: already refunded (idempotent replay)",
			slog.String("order_id", string(orderID)),
		)
		return order, nil
	}
	if order.Status != entity.OrderStatusPaid {
		return nil, order.CheckRefundable(nil)
	}

	// While the payment is disputed the dispute's answer and outcome decide
	// the money.
	disputes, err := uc.disputeRepo.ListByOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if entity.IsDisputed(disputes) {
		return nil, apperr.New(codes.FailedPrecondition, "the order's payment is disputed",
			slog.String("order_id", string(orderID)))
	}

	// A cancellation (中止) refund is only for a cancelled Event, checked
	// before any money moves.
	event, err := uc.eventOfOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if err := order.CheckRefundable(event); err != nil {
		return nil, err
	}

	settlement, err := uc.refundSettlement(ctx, orderID)
	if err != nil {
		return nil, err
	}

	// The refund carries a stable idempotency key ("order-refund:<orderID>"),
	// and one made but not recorded, found at the provider also after the key
	// was pruned, is recorded instead of made again.
	refundAmount, providerRefundID, err := uc.refundToCard(ctx, order, disputes, settlement)
	if err != nil {
		return nil, err
	}

	commit := entity.RefundCommit{
		OrderID:          orderID,
		Reason:           RefundReasonCancellation,
		Amount:           refundAmount,
		ProviderRefundID: providerRefundID,
		RefundTime:       uc.clock(),
	}
	if settlement != nil {
		// Held: no payout was made, and becoming Reversed it is never paid.
		commit.SettlementID, commit.SettlementStatus = settlement.ID, entity.SettlementStatusHeld
	}
	return uc.commitRefund(ctx, commit)
}

// refundSettlement loads the Order's settlement: Order.Issue stored it with
// the Paid Order, so a missing one is broken data and nothing is refunded
// silently (Internal). A settlement given up because every ticket was resold
// has nothing left to reverse, and is returned as nil. A CANCELLED event is
// never eligible for release and cannot be cancelled once its payout is due,
// so a Releasing or Released settlement is broken data too (Internal).
func (uc *orderUseCase) refundSettlement(ctx context.Context, orderID entity.OrderID) (*entity.Settlement, error) {
	settlement, err := uc.settlementRepo.GetByOrderID(ctx, orderID)
	if errors.Is(err, apperr.ErrNotFound) {
		return nil, apperr.Wrap(err, codes.Internal, "the Paid Order has no Settlement",
			slog.String("order_id", string(orderID)))
	}
	if err != nil {
		return nil, err
	}
	switch settlement.Status {
	case entity.SettlementStatusReversed:
		return nil, nil
	case entity.SettlementStatusHeld:
		return settlement, nil
	default:
		return nil, apperr.New(codes.Internal, "the Settlement of a cancelled event was released",
			slog.String("order_id", string(orderID)), slog.String("settlement_status", settlement.Status.String()))
	}
}

// refundToCard refunds the price of the Order's Tickets still Issued, less what
// its settled partial Disputes already returned, to the fan's card, and returns
// the amount and the provider's refund id; 0 and none when nothing is left, as
// when every ticket was resold. A ticket resold through official resale was
// already refunded less the resale fee. The processor fee is not subtracted:
// the platform absorbs it, which is the JP norm.
func (uc *orderUseCase) refundToCard(ctx context.Context, order *entity.Order, disputes []*entity.Dispute, settlement *entity.Settlement) (int64, string, error) {
	made, err := uc.orderRepo.GetProviderRefund(ctx, order.ID, entity.RefundPurpose{})
	if err != nil {
		return 0, "", err
	}
	if made != nil {
		return made.Amount, made.ProviderRefundID, nil
	}
	tickets, err := uc.ticketRepo.ListByOrder(ctx, order.ID)
	if err != nil {
		return 0, "", err
	}
	refundAmount := order.RefundableAmount(tickets, disputes)
	if refundAmount == 0 {
		return 0, "", nil
	}
	// Resolve the provider charge ID: prefer the value cached on the settlement
	// row, fall back to a live lookup at the payment provider.
	providerChargeID, err := uc.resolveProviderChargeID(ctx, order, settlement)
	if err != nil {
		return 0, "", err
	}
	providerRefundID, err := uc.orderRepo.CreateRefund(ctx, entity.RefundParams{
		OrderID:          order.ID,
		ProviderChargeID: providerChargeID,
		Amount:           refundAmount,
	})
	if err != nil {
		return 0, "", err
	}
	return refundAmount, providerRefundID, nil
}

// commitRefund commits the refund and returns the Order as stored.
func (uc *orderUseCase) commitRefund(ctx context.Context, commit entity.RefundCommit) (*entity.Order, error) {
	orderID := commit.OrderID
	if err := uc.refundRepo.CommitRefund(ctx, commit); err != nil {
		// Another refund of the same Order may have got there first (its
		// Settlement is already Reversed): the Order read again is Refunded,
		// and that is the result. Any other refusal is returned, so the refund
		// fails and is seen instead of reported as done.
		if errors.Is(err, apperr.ErrFailedPrecondition) {
			current, getErr := uc.orderRepo.Get(ctx, orderID)
			if getErr != nil {
				return nil, getErr
			}
			if current.Status != entity.OrderStatusRefunded {
				return nil, err
			}
			uc.logger.Info(ctx, "refund order: concurrent refund applied; returning the refunded order",
				slog.String("order_id", string(orderID)),
			)
			return current, nil
		}
		return nil, err
	}

	uc.logger.Info(ctx, "refund order: completed", analyticslog.Attrs(analyticslog.TopicPayment,
		slog.String("order_id", string(orderID)),
		slog.String("reason", commit.Reason.String()),
		slog.String("provider_refund_id", commit.ProviderRefundID),
	)...)
	// Return the Order as stored: CommitRefund changes nothing when a
	// concurrent refund of the Order without a Settlement got there first,
	// and the refund kept is then that one.
	return uc.orderRepo.Get(ctx, orderID)
}

// resolveProviderChargeID returns the charge ref. Prefers the value already stored on
// the settlement row, then falls back to a live lookup at the payment provider.
func (uc *orderUseCase) resolveProviderChargeID(ctx context.Context, order *entity.Order, settlement *entity.Settlement) (string, error) {
	if settlement != nil && settlement.ProviderChargeID != "" {
		return settlement.ProviderChargeID, nil
	}
	return uc.orderRepo.GetProviderChargeID(ctx, order.Payment.ProviderPaymentID)
}

// eventOfOrder reads the Event the Order is for.
func (uc *orderUseCase) eventOfOrder(ctx context.Context, orderID entity.OrderID) (*entity.Event, error) {
	eventID, err := uc.orderRepo.GetEventID(ctx, orderID)
	if err != nil {
		return nil, err
	}
	return uc.eventRepo.Get(ctx, eventID)
}
