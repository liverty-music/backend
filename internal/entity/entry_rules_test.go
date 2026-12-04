package entity_test

import (
	"errors"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
)

func TestLotteryEntry_CheckCreate(t *testing.T) {
	t.Parallel()

	stock := entity.NewTicketStock("event-1", "seat-s", 150)
	lottery := entity.NewTicketSale("series-1", "FC先行", entity.TicketSaleMethodLottery, "Asia/Tokyo", nov(1, 10, 0), nov(10, 10, 0), "event-1")
	limit4 := 4
	event := &entity.Event{ID: "event-1", PerAccountLimit: &limit4}
	entry := func(count int) *entity.LotteryEntry {
		return entity.NewLotteryEntry(&entity.Order{TicketStockID: stock.ID, TicketCount: count, CardAuthorizationID: "pi_1"}, lottery.ID)
	}
	snapshot := func() entity.LotteryEntryCreateSnapshot {
		return entity.LotteryEntryCreateSnapshot{Sale: lottery, Stock: stock, Event: event}
	}

	t.Run("First entry that fits", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/lottery-entry "First entry that fits"
		assert.NoError(t, entry(2).CheckCreate(snapshot()))
	})

	t.Run("No sale", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/lottery-entry "No sale"
		s := snapshot()
		s.Sale = nil
		assert.ErrorIs(t, entry(2).CheckCreate(s), apperr.ErrFailedPrecondition)
	})

	t.Run("Entry in a first-come sale", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/lottery-entry "Entry in a first-come sale"
		s := snapshot()
		s.Sale = entity.NewTicketSale("series-1", "一般発売", entity.TicketSaleMethodFirstCome, "Asia/Tokyo", nov(1, 10, 0), nov(20, 18, 0), "event-1")
		assert.ErrorIs(t, entry(2).CheckCreate(s), apperr.ErrFailedPrecondition)
	})

	t.Run("Second entry for the event", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/lottery-entry "Second entry for the event"
		s := snapshot()
		s.EnteredForEvent = true
		assert.ErrorIs(t, entry(2).CheckCreate(s), apperr.ErrAlreadyExists)
	})

	t.Run("Application does not fit", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/lottery-entry "Application does not fit"
		s := snapshot()
		seatS := stock.SeatTypeID
		s.Held = entity.HeldTickets{Count: 4, SeatTypeID: &seatS}
		assert.ErrorIs(t, entry(1).CheckCreate(s), apperr.ErrFailedPrecondition)
	})

	t.Run("a refused sale decides before a second entry", func(t *testing.T) {
		t.Parallel()
		s := snapshot()
		s.Sale = nil
		s.EnteredForEvent = true
		assert.ErrorIs(t, entry(2).CheckCreate(s), apperr.ErrFailedPrecondition)
	})
}

func TestOrder_CheckEntryCardAuthorization(t *testing.T) {
	t.Parallel()

	t.Run("Lottery entry with its card authorization", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order "Lottery entry with its card authorization"
		order := &entity.Order{CardAuthorizationID: "pi_1"}
		entity.NewLotteryEntry(order, "sale-1")
		assert.NoError(t, order.CheckEntryCardAuthorization())
	})

	t.Run("Lottery entry without a card authorization", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order "Lottery entry without a card authorization"
		order := &entity.Order{}
		entity.NewLotteryEntry(order, "sale-1")
		assert.ErrorIs(t, order.CheckEntryCardAuthorization(), apperr.ErrInvalidArgument)
	})

	t.Run("Resale entry without a card authorization", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order "Resale entry without a card authorization"
		order := &entity.Order{ResaleEntryID: "resale-entry-1"}
		assert.ErrorIs(t, order.CheckEntryCardAuthorization(), apperr.ErrInvalidArgument)
	})
}

func TestRefundCommit_Validate(t *testing.T) {
	t.Parallel()

	complete := entity.RefundCommit{
		OrderID: "order-1", Reason: entity.RefundReasonCancellation, Amount: 6000,
		SettlementID: "settlement-1", SettlementStatus: entity.SettlementStatusHeld,
	}

	t.Run("Complete refund", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order "Complete refund"
		assert.NoError(t, complete.Validate())
	})

	t.Run("Reason missing", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order "Reason missing"
		c := complete
		c.Reason = 0
		assert.ErrorIs(t, c.Validate(), apperr.ErrInvalidArgument)
	})

	t.Run("Amount below zero", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order "Amount below zero"
		c := complete
		c.Amount = -1
		assert.ErrorIs(t, c.Validate(), apperr.ErrInvalidArgument)
	})

	t.Run("Settlement in another status", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order "Settlement in another status"
		c := complete
		c.SettlementStatus = entity.SettlementStatusReversed
		assert.ErrorIs(t, c.Validate(), apperr.ErrInvalidArgument)
	})

	t.Run("no settlement needs no status", func(t *testing.T) {
		t.Parallel()
		c := complete
		c.SettlementID, c.SettlementStatus = "", 0
		assert.NoError(t, c.Validate())
	})
}

func TestRefundCommit_OutcomeOn(t *testing.T) {
	t.Parallel()

	cancellation := func(providerRefundID string) entity.RefundCommit {
		return entity.RefundCommit{OrderID: "order-1", Reason: entity.RefundReasonCancellation, Amount: 3000, ProviderRefundID: providerRefundID}
	}
	disputed := func(called *bool, d bool) func() (bool, error) {
		return func() (bool, error) { *called = true; return d, nil }
	}

	t.Run("Refund on a Paid order", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order "Refund on a Paid order"
		var called bool
		got, err := cancellation("re_1").OutcomeOn(entity.OrderStatusPaid, disputed(&called, false))
		assert.NoError(t, err)
		assert.Equal(t, entity.RefundApplied, got)
	})

	t.Run("Disputed order with nothing refunded", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order "Disputed order with nothing refunded"
		var called bool
		_, err := cancellation("").OutcomeOn(entity.OrderStatusPaid, disputed(&called, true))
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.True(t, called)
	})

	t.Run("Disputed order already refunded at the provider", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order "Disputed order already refunded at the provider"
		var called bool
		got, err := cancellation("re_1").OutcomeOn(entity.OrderStatusPaid, disputed(&called, true))
		assert.NoError(t, err)
		assert.Equal(t, entity.RefundApplied, got)
		assert.False(t, called, "the Disputes are not read for money that already moved")
	})

	t.Run("a dispute refund is applied whatever the Disputes are", func(t *testing.T) {
		t.Parallel()
		var called bool
		c := entity.RefundCommit{OrderID: "order-1", Reason: entity.RefundReasonDispute}
		got, err := c.OutcomeOn(entity.OrderStatusPaid, disputed(&called, true))
		assert.NoError(t, err)
		assert.Equal(t, entity.RefundApplied, got)
		assert.False(t, called)
	})

	t.Run("Order already refunded", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order "Order already refunded"
		var called bool
		got, err := cancellation("").OutcomeOn(entity.OrderStatusRefunded, disputed(&called, true))
		assert.NoError(t, err)
		assert.Equal(t, entity.RefundRepeated, got)
	})

	t.Run("Order never paid", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order "Order never paid"
		for _, status := range []entity.OrderStatus{entity.OrderStatusPending, entity.OrderStatusVoid} {
			var called bool
			_, err := cancellation("re_1").OutcomeOn(status, disputed(&called, false))
			assert.ErrorIs(t, err, apperr.ErrFailedPrecondition, status)
		}
	})

	t.Run("an error reading the Disputes is returned as it is", func(t *testing.T) {
		t.Parallel()
		failure := errors.New("read failed")
		_, err := cancellation("").OutcomeOn(entity.OrderStatusPaid, func() (bool, error) { return false, failure })
		assert.ErrorIs(t, err, failure)
	})
}
