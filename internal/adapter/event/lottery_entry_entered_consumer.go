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

// LotteryEntryEnteredConsumer handles LOTTERY_ENTRY.entered: it records
// the entering fan's ticket journey for the event as Applied, set by the
// platform. MarkApplied stores nothing the second time, so a redelivery
// changes nothing. A returned error fails the step, which is tried again
// when its code says so and else needs an admin (receivers.go in internal/di).
type LotteryEntryEnteredConsumer struct {
	ticketJourneyUC usecase.TicketJourneyUseCase
	stocks          ticketStockReader
	logger          *logging.Logger
}

// NewLotteryEntryEnteredConsumer creates a new LotteryEntryEnteredConsumer.
func NewLotteryEntryEnteredConsumer(
	ticketJourneyUC usecase.TicketJourneyUseCase,
	stocks ticketStockReader,
	logger *logging.Logger,
) *LotteryEntryEnteredConsumer {
	return &LotteryEntryEnteredConsumer{ticketJourneyUC: ticketJourneyUC, stocks: stocks, logger: logger}
}

// decode reads the announcement: the new entry's Pending Order, with the
// event of its TicketStock read by id.
func (h *LotteryEntryEnteredConsumer) decode(ctx context.Context, a entity.Announcement) (entity.LotteryEntryEnteredData, error) {
	var order entityv1.Order
	if err := parsePayload(a, &order); err != nil {
		return entity.LotteryEntryEnteredData{}, err
	}
	data := entity.LotteryEntryEnteredData{
		LotteryEntryID: entity.LotteryEntryID(order.GetLotteryEntryId().GetValue()),
		UserID:         order.GetUserId().GetValue(),
	}
	stockID := order.GetTicketStockId().GetValue()
	if data.LotteryEntryID == "" || data.UserID == "" || stockID == "" {
		return entity.LotteryEntryEnteredData{}, errors.New("the Order names no lottery entry, user or TicketStock")
	}
	stock, err := h.stocks.Get(ctx, entity.TicketStockID(stockID), time.Now())
	if err != nil {
		return entity.LotteryEntryEnteredData{}, fmt.Errorf("read the TicketStock %s of lottery entry %s: %w", stockID, data.LotteryEntryID, err)
	}
	data.EventID = stock.EventID
	return data, nil
}

// HandleMarkApplied records the fan's ticket journey for the event as Applied.
func (h *LotteryEntryEnteredConsumer) HandleMarkApplied(ctx context.Context, a entity.Announcement) error {
	data, err := h.decode(ctx, a)
	if err != nil {
		h.logger.Error(ctx, "failed to parse LOTTERY_ENTRY.entered event", err)
		return fmt.Errorf("parse LOTTERY_ENTRY.entered event: %w", err)
	}
	h.logger.Info(ctx, "processing LOTTERY_ENTRY.entered for the ticket journey",
		slog.String("lottery_entry_id", string(data.LotteryEntryID)))
	if err := h.ticketJourneyUC.MarkApplied(ctx, data); err != nil {
		return fmt.Errorf("mark ticket journey applied for lottery entry %s: %w", data.LotteryEntryID, err)
	}
	return nil
}
