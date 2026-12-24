package event

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-logging/logging"
)

// OrderPaidConsumer handles ORDER.paid events with two independent receivers:
// the purchase confirmation (email then push) and the ticket journey update.
// Each is idempotent by the Order id, so a redelivery sends no second email
// and leaves the journey Paid. A returned error fails the step of that
// receiver, which is tried again when its code says so and else needs an admin.
type OrderPaidConsumer struct {
	notificationUC  usecase.NotificationUseCase
	ticketJourneyUC usecase.TicketJourneyUseCase
	stocks          ticketStockReader
	logger          *logging.Logger
}

// ticketStockReader reads the TicketStock of a paid Order, whose event the
// Order does not carry (TicketStock.Get).
type ticketStockReader interface {
	Get(ctx context.Context, id entity.TicketStockID, at time.Time) (*entity.TicketStock, error)
}

// NewOrderPaidConsumer creates a new OrderPaidConsumer.
func NewOrderPaidConsumer(
	notificationUC usecase.NotificationUseCase,
	ticketJourneyUC usecase.TicketJourneyUseCase,
	stocks ticketStockReader,
	logger *logging.Logger,
) *OrderPaidConsumer {
	return &OrderPaidConsumer{notificationUC: notificationUC, ticketJourneyUC: ticketJourneyUC, stocks: stocks, logger: logger}
}

// parse reads the ORDER.paid announcement: the paid Order, with the event of
// its TicketStock read by id.
func (h *OrderPaidConsumer) parse(ctx context.Context, a entity.Announcement) (entity.OrderPaidData, error) {
	data, err := h.decode(ctx, a)
	if err != nil {
		h.logger.Error(ctx, "failed to parse ORDER.paid event", err)
		return data, fmt.Errorf("parse ORDER.paid event: %w", err)
	}
	return data, nil
}

func (h *OrderPaidConsumer) decode(ctx context.Context, a entity.Announcement) (entity.OrderPaidData, error) {
	var order entityv1.Order
	if err := parsePayload(a, &order); err != nil {
		return entity.OrderPaidData{}, err
	}
	data := entity.OrderPaidData{
		OrderID:     order.GetId().GetValue(),
		UserID:      order.GetUserId().GetValue(),
		TicketCount: int(order.GetTicketCount()),
		Amount:      order.GetAmount(),
		Currency:    order.GetCurrency(),
	}
	stockID := order.GetTicketStockId().GetValue()
	if data.OrderID == "" || stockID == "" {
		return entity.OrderPaidData{}, errors.New("the Order has no id or no TicketStock")
	}
	stock, err := h.stocks.Get(ctx, entity.TicketStockID(stockID), time.Now())
	if err != nil {
		return entity.OrderPaidData{}, fmt.Errorf("read the TicketStock %s of order %s: %w", stockID, data.OrderID, err)
	}
	data.EventID = stock.EventID
	return data, nil
}

// HandleSendOrderConfirmation sends the fan's confirmation email and push.
func (h *OrderPaidConsumer) HandleSendOrderConfirmation(ctx context.Context, a entity.Announcement) error {
	data, err := h.parse(ctx, a)
	if err != nil {
		return err
	}
	h.logger.Info(ctx, "processing ORDER.paid for the order confirmation",
		slog.String("order_id", data.OrderID))
	if err := h.notificationUC.SendOrderConfirmation(ctx, data); err != nil {
		return fmt.Errorf("send order confirmation for order %s: %w", data.OrderID, err)
	}
	return nil
}

// HandleMarkPaid sets the fan's ticket journey for the event to Paid.
func (h *OrderPaidConsumer) HandleMarkPaid(ctx context.Context, a entity.Announcement) error {
	data, err := h.parse(ctx, a)
	if err != nil {
		return err
	}
	if err := h.ticketJourneyUC.MarkPaid(ctx, data); err != nil {
		return fmt.Errorf("mark ticket journey paid for order %s: %w", data.OrderID, err)
	}
	return nil
}
