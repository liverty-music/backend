package usecase

import (
	"context"
	"errors"
	"log/slog"
	"slices"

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

// WorkflowRefundOrder is the stable name of the workflow that refunds a Paid
// Order of a cancelled Event ([OrderUseCase.RunRefund]).
const WorkflowRefundOrder = "refund-order"

// refundWorkflowID names one request to refund the Order. Each request has an
// id of its own, since a recorded refusal, for one because of an open Dispute,
// must not answer a later request.
func refundWorkflowID(orderID entity.OrderID) string {
	return WorkflowRefundOrder + ":" + string(orderID) + ":" + entity.NewID()
}

// RefundRequest is the input of [OrderUseCase.RunRefund]. The tag pins the
// recorded name, which a resumed run reads.
type RefundRequest struct {
	// OrderID is the Order to refund.
	OrderID entity.OrderID `json:"order_id"`
}

// RefundResult is the outcome of [OrderUseCase.RunRefund]: the Order is
// Refunded, or the refund was refused and no money moved.
type RefundResult struct {
	// Refusal is why the Order was not refunded; nil when it was.
	Refusal *Refusal `json:"refusal,omitempty"`
}

// orderRefundPlan is what RunRefund's check decides, as its step records it.
type orderRefundPlan struct {
	// Refusal is why the Order cannot be refunded; nil when it can.
	Refusal *Refusal `json:"refusal,omitempty"`
	// Refunded is true when the Order already is Refunded.
	Refunded bool `json:"refunded,omitempty"`
	// Amount is what is left to refund to the fan's card, in yen.
	Amount int64 `json:"amount"`
	// ProviderPaymentID is the captured payment the refund is made from.
	ProviderPaymentID string `json:"provider_payment_id,omitempty"`
	// ProviderChargeID is its charge when the Settlement holds it.
	ProviderChargeID string `json:"provider_charge_id,omitempty"`
	// SettlementID is the Held Settlement to reverse; empty for none.
	SettlementID entity.SettlementID `json:"settlement_id,omitempty"`
}

// madeRefund is the refund at the payment provider, as its step records it.
type madeRefund struct {
	Amount           int64  `json:"amount"`
	ProviderRefundID string `json:"provider_refund_id,omitempty"`
	// Refusal is why the payment provider refused the refund.
	Refusal *Refusal `json:"refusal,omitempty"`
}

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
	if order.Status == entity.OrderStatusRefunded {
		return order, nil
	}

	id := refundWorkflowID(orderID)
	if err := uc.workflows.Start(ctx, WorkflowRefundOrder, id, RefundRequest{OrderID: orderID},
		WithQueue(CheckoutQueue), WithDeadline(uc.clock().Add(paymentWorkflowDeadline))); err != nil {
		return nil, err
	}
	result, err := awaitForCaller[RefundResult](ctx, uc.workflows, id, "the refund is still being completed")
	if err != nil {
		return nil, err
	}
	if err := result.Refusal.err(slog.String("order_id", string(orderID))); err != nil {
		return nil, err
	}
	// The refund stored is the first one's when two ran at once.
	return uc.orderRepo.Get(ctx, orderID)
}

// RunRefund implements [OrderUseCase].
func (uc *orderUseCase) RunRefund(ctx context.Context, f Flow, in RefundRequest) (RefundResult, error) {
	plan, err := Step(ctx, f, "check", func(ctx context.Context) (orderRefundPlan, error) {
		return uc.planRefund(ctx, in.OrderID)
	})
	if err != nil || plan.Refusal != nil || plan.Refunded {
		return RefundResult{Refusal: plan.Refusal}, err
	}
	made, err := Step(ctx, f, "refund", func(ctx context.Context) (madeRefund, error) {
		return uc.refundToCard(ctx, in.OrderID, plan)
	})
	if err != nil || made.Refusal != nil {
		return RefundResult{Refusal: made.Refusal}, err
	}
	refusal, err := Transaction(ctx, f, "commit", func(ctx context.Context) (*Refusal, error) {
		return uc.commitRefund(ctx, in.OrderID, plan, made)
	})
	if err != nil || refusal != nil {
		return RefundResult{Refusal: refusal}, err
	}
	uc.logger.Info(ctx, "refund order: completed", analyticslog.Attrs(analyticslog.TopicPayment,
		slog.String("order_id", string(in.OrderID)),
		slog.String("reason", RefundReasonCancellation.String()),
		slog.String("provider_refund_id", made.ProviderRefundID),
	)...)
	return RefundResult{}, nil
}

// planRefund decides, before any money moves, whether the Order is refunded and
// how much. A FailedPrecondition is a refusal; any other failure is returned.
func (uc *orderUseCase) planRefund(ctx context.Context, orderID entity.OrderID) (orderRefundPlan, error) {
	plan, err := uc.checkRefund(ctx, orderID)
	if errors.Is(err, apperr.ErrFailedPrecondition) {
		return orderRefundPlan{Refusal: newRefusal(err)}, nil
	}
	return plan, err
}

func (uc *orderUseCase) checkRefund(ctx context.Context, orderID entity.OrderID) (orderRefundPlan, error) {
	attrs := slog.String("order_id", string(orderID))
	order, err := uc.orderRepo.Get(ctx, orderID)
	if err != nil {
		return orderRefundPlan{}, err
	}
	if order.Status == entity.OrderStatusRefunded {
		return orderRefundPlan{Refunded: true}, nil
	}
	if order.Status != entity.OrderStatusPaid {
		return orderRefundPlan{}, order.CheckRefundable(nil)
	}

	// While the payment is disputed the dispute's answer and outcome decide
	// the money.
	disputes, err := uc.disputeRepo.ListByOrder(ctx, orderID)
	if err != nil {
		return orderRefundPlan{}, err
	}
	if entity.IsDisputed(disputes) {
		return orderRefundPlan{}, apperr.New(codes.FailedPrecondition, "the order's payment is disputed", attrs)
	}

	// A cancellation (中止) refund is only for a cancelled Event.
	event, err := uc.eventOfOrder(ctx, orderID)
	if err != nil {
		return orderRefundPlan{}, err
	}
	if err := order.CheckRefundable(event); err != nil {
		return orderRefundPlan{}, err
	}

	// The sale of a ticket whose buyer is being charged refunds the seller
	// itself. The Event is cancelled, so once none is left no other can
	// begin: the win of a cancelled Event is not charged a first time.
	listings, err := uc.resaleListingRepo.ListByOrder(ctx, orderID)
	if err != nil {
		return orderRefundPlan{}, err
	}
	if slices.ContainsFunc(listings, (*entity.ResaleListing).IsBeingSold) {
		return orderRefundPlan{}, apperr.New(codes.FailedPrecondition, "a resale of one of the order's tickets is being completed", attrs)
	}

	settlement, err := uc.refundSettlement(ctx, orderID)
	if err != nil {
		return orderRefundPlan{}, err
	}
	tickets, err := uc.ticketRepo.ListByOrder(ctx, orderID)
	if err != nil {
		return orderRefundPlan{}, err
	}
	plan := orderRefundPlan{Amount: order.RefundableAmount(tickets, disputes), ProviderPaymentID: order.Payment.ProviderPaymentID}
	if settlement != nil {
		plan.SettlementID, plan.ProviderChargeID = settlement.ID, settlement.ProviderChargeID
	}
	return plan, nil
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

// refundToCard refunds the plan's amount to the fan's card: the price of the
// Order's Tickets still Issued, less what its settled partial Disputes already
// returned; no refund when nothing is left, as when every ticket was resold. A
// ticket resold through official resale was already refunded less the resale
// fee. The processor fee is not subtracted: the platform absorbs it, which is
// the JP norm.
//
// The refund is made once however often the step runs: one made earlier but not
// recorded is found at the provider, and the request carries a stable
// idempotency key ("order-refund:<order id>").
func (uc *orderUseCase) refundToCard(ctx context.Context, orderID entity.OrderID, plan orderRefundPlan) (madeRefund, error) {
	made, err := uc.orderRepo.GetProviderRefund(ctx, orderID, entity.RefundPurpose{})
	if err != nil {
		return madeRefund{}, err
	}
	if made != nil {
		return madeRefund{Amount: made.Amount, ProviderRefundID: made.ProviderRefundID}, nil
	}
	if plan.Amount == 0 {
		return madeRefund{}, nil
	}
	providerChargeID := plan.ProviderChargeID
	if providerChargeID == "" {
		if providerChargeID, err = uc.orderRepo.GetProviderChargeID(ctx, plan.ProviderPaymentID); err != nil {
			return madeRefund{}, err
		}
	}
	providerRefundID, err := uc.orderRepo.CreateRefund(ctx, entity.RefundParams{
		OrderID:          orderID,
		ProviderChargeID: providerChargeID,
		Amount:           plan.Amount,
	})
	if errors.Is(err, apperr.ErrFailedPrecondition) {
		return madeRefund{Refusal: newRefusal(err)}, nil
	}
	if err != nil {
		return madeRefund{}, err
	}
	return madeRefund{Amount: plan.Amount, ProviderRefundID: providerRefundID}, nil
}

// commitRefund records the refund. When another refund of the Order got there
// first, the Order read again is Refunded, and that is the result. Any other
// FailedPrecondition is a refusal while no money moved, as for a Dispute opened
// since the check; once money moved it is an error, so an admin is told of a
// refund that is not recorded.
func (uc *orderUseCase) commitRefund(ctx context.Context, orderID entity.OrderID, plan orderRefundPlan, made madeRefund) (*Refusal, error) {
	commit := entity.RefundCommit{
		OrderID:          orderID,
		Reason:           RefundReasonCancellation,
		Amount:           made.Amount,
		ProviderRefundID: made.ProviderRefundID,
		RefundTime:       uc.clock(),
	}
	if plan.SettlementID != "" {
		// Held: no payout was made, and becoming Reversed it is never paid.
		commit.SettlementID, commit.SettlementStatus = plan.SettlementID, entity.SettlementStatusHeld
	}
	err := uc.refundRepo.CommitRefund(ctx, commit)
	if !errors.Is(err, apperr.ErrFailedPrecondition) {
		return nil, err
	}
	current, getErr := uc.orderRepo.Get(ctx, orderID)
	if getErr != nil {
		return nil, getErr
	}
	if current.Status == entity.OrderStatusRefunded {
		return nil, nil
	}
	if made.ProviderRefundID != "" {
		return nil, err
	}
	return newRefusal(err), nil
}

// eventOfOrder reads the Event the Order is for.
func (uc *orderUseCase) eventOfOrder(ctx context.Context, orderID entity.OrderID) (*entity.Event, error) {
	eventID, err := uc.orderRepo.GetEventID(ctx, orderID)
	if err != nil {
		return nil, err
	}
	return uc.eventRepo.Get(ctx, eventID)
}
