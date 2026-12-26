package entity_test

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
)

// novJST returns the time on the given day of November 2026, Japan time.
func novJST(day, hour int) time.Time {
	return time.Date(2026, 11, day, hour, 0, 0, 0, jst)
}

// entered returns an Entered entry of a Pending Order for count tickets whose
// card authorization expires at expire.
func entered(count int, expire time.Time) *entity.ResaleEntry {
	order := &entity.Order{ID: entity.OrderID(entity.NewID()), TicketCount: count, Status: entity.OrderStatusPending, CardAuthorizationID: entity.NewID()}
	e := entity.NewResaleEntry(order, novJST(1, 10))
	e.CardAuthorizationExpireTime = &expire
	return e
}

func TestNewResaleEntry(t *testing.T) {
	t.Parallel()
	// @spec components/entity/resale-entry "New entry"
	order := &entity.Order{ID: entity.OrderID(entity.NewID()), TicketCount: 2, Status: entity.OrderStatusPending, CardAuthorizationID: entity.NewID()}

	e := entity.NewResaleEntry(order, novJST(5, 15))

	assert.Equal(t, entity.ResaleEntryStateEntered, e.State)
	assert.Equal(t, entity.OrderStatusPending, e.Order.Status)
	assert.NotEmpty(t, e.Order.CardAuthorizationID)
	assert.Nil(t, e.DrawTime)
	assert.Equal(t, e.ID, order.ResaleEntryID, "the entry names its Order as its source")
	assert.NoError(t, order.ValidateSource())
}

func TestResaleDrawDue(t *testing.T) {
	t.Parallel()

	t.Run("day before the event", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-entry "Day before the event"
		due, last := entity.ResaleDrawDue(novJST(9, 12), novJST(10, 19), jst)
		assert.True(t, due)
		assert.False(t, last)
	})

	t.Run("evening show", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-entry "Evening show"
		due, last := entity.ResaleDrawDue(novJST(10, 15), novJST(10, 19), jst)
		assert.True(t, due)
		assert.True(t, last)
		due, _ = entity.ResaleDrawDue(novJST(10, 12), novJST(10, 19), jst)
		assert.False(t, due, "no draw at 12:00 that day")
	})

	t.Run("matinee", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-entry "Matinee"
		due, last := entity.ResaleDrawDue(novJST(10, 10), novJST(10, 14), jst)
		assert.True(t, due)
		assert.True(t, last)
		due, _ = entity.ResaleDrawDue(novJST(10, 9), novJST(10, 14), jst)
		assert.False(t, due)
	})

	t.Run("start shortly after midnight", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-entry "Start shortly after midnight"
		start := novJST(10, 2)
		due, last := entity.ResaleDrawDue(novJST(9, 12), start, jst)
		assert.True(t, due)
		assert.False(t, last)
		due, last = entity.ResaleDrawDue(novJST(9, 22), start, jst)
		assert.True(t, due)
		assert.True(t, last)
	})

	t.Run("start time with seconds", func(t *testing.T) {
		t.Parallel()
		// The schedule runs on whole minutes: a start at 14:00:30 has its last
		// draw at 10:00, not at 10:00:30, which no run would reach.
		due, last := entity.ResaleDrawDue(novJST(10, 10), novJST(10, 14).Add(30*time.Second), jst)
		assert.True(t, due)
		assert.True(t, last)
	})

	t.Run("between draws", func(t *testing.T) {
		t.Parallel()
		due, _ := entity.ResaleDrawDue(novJST(9, 13), novJST(10, 19), jst)
		assert.False(t, due)
	})

	t.Run("past the deadline: the last draw was missed", func(t *testing.T) {
		t.Parallel()
		due, last := entity.ResaleDrawDue(novJST(10, 15).Add(time.Minute), novJST(10, 19), jst)
		assert.True(t, due)
		assert.True(t, last)
	})
}

func TestResaleDrawDue_EventAbroad(t *testing.T) {
	t.Parallel()
	// @spec components/entity/resale-entry "Event abroad"
	london := wallZone(t, "Europe/London")
	// 19:30 on 10 November 2026 in London (GMT, UTC+0).
	start := time.Date(2026, 11, 10, 19, 30, 0, 0, london)

	dayBefore := time.Date(2026, 11, 9, 12, 0, 0, 0, london)
	assert.Equal(t, 21, dayBefore.In(jst).Hour(), "12:00 in London is 21:00 in Japan time")
	due, last := entity.ResaleDrawDue(dayBefore, start, london)
	assert.True(t, due)
	assert.False(t, last)

	due, _ = entity.ResaleDrawDue(time.Date(2026, 11, 9, 12, 0, 0, 0, jst), start, london)
	assert.False(t, due, "noon in Japan time is not a draw of a London event")

	deadline := time.Date(2026, 11, 10, 15, 30, 0, 0, london)
	assert.True(t, deadline.Equal(entity.ResaleDeadlineAt(start, london)))
	due, last = entity.ResaleDrawDue(deadline, start, london)
	assert.True(t, due)
	assert.True(t, last)
}

func TestNextResaleDrawTime(t *testing.T) {
	t.Parallel()

	next, ok := entity.NextResaleDrawTime(time.Date(2026, 11, 5, 15, 0, 0, 0, jst), novJST(10, 19), jst)
	require.True(t, ok)
	assert.True(t, next.Equal(novJST(6, 12)))

	next, ok = entity.NextResaleDrawTime(time.Date(2026, 11, 10, 9, 0, 0, 0, jst), novJST(10, 14), jst)
	require.True(t, ok)
	assert.True(t, next.Equal(novJST(10, 10)), "the matinee's last draw")

	next, ok = entity.NextResaleDrawTime(time.Date(2026, 11, 9, 13, 0, 0, 0, jst), novJST(10, 19), jst)
	require.True(t, ok)
	assert.True(t, next.Equal(novJST(10, 15)), "no draw at 12:00 on the event's day")

	_, ok = entity.NextResaleDrawTime(novJST(10, 10), novJST(10, 14), jst)
	assert.False(t, ok, "resale closed")
}

func TestResaleEntry_TakesPartInDrawAt(t *testing.T) {
	t.Parallel()

	t.Run("card authorization valid for weeks", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-entry "Card authorization valid for weeks"
		assert.True(t, entered(1, novJST(30, 0)).TakesPartInDrawAt(novJST(10, 12)))
	})

	t.Run("card authorization about to expire", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-entry "Card authorization about to expire"
		e := entered(1, novJST(11, 9))
		assert.False(t, e.TakesPartInDrawAt(novJST(10, 12)))
		out := entity.DrawResale([]*entity.ResaleEntry{e}, []entity.ResaleListingID{"l1"}, novJST(10, 12), false, false)
		assert.Equal(t, []*entity.ResaleEntry{e}, out.Lapsed, "it lapses at that draw")
		assert.Empty(t, out.Winners)
	})
}

func TestDrawResale(t *testing.T) {
	t.Parallel()
	far := novJST(30, 0)

	t.Run("group of two, one listing left", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-entry "Group of two, one listing left"
		e := entered(2, far)
		out := entity.DrawResale([]*entity.ResaleEntry{e}, []entity.ResaleListingID{"l1"}, novJST(9, 12), false, false)
		assert.Empty(t, out.Winners)
		assert.Empty(t, out.Lost, "stays Entered for the next draw")
		assert.Empty(t, out.Lapsed)

		last := entity.DrawResale([]*entity.ResaleEntry{e}, []entity.ResaleListingID{"l1"}, novJST(10, 12), true, false)
		assert.Equal(t, []*entity.ResaleEntry{e}, last.Lost, "at the last draw it is Lost")
		assert.Equal(t, entity.ResaleEntryLostReasonNoTicketLeft, last.LostReason)
	})

	t.Run("group of two, two listings left", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-entry "Group of two, two listings left"
		e := entered(2, far)
		out := entity.DrawResale([]*entity.ResaleEntry{e}, []entity.ResaleListingID{"l1", "l2", "l3"}, novJST(9, 12), false, false)
		require.Len(t, out.Winners, 1)
		assert.Equal(t, []entity.ResaleListingID{"l1", "l2"}, out.Winners[0].Listings, "the two oldest; one stays free")
	})

	t.Run("in the given order, all or nothing", func(t *testing.T) {
		t.Parallel()
		first, second, third := entered(2, far), entered(1, far), entered(1, far)
		out := entity.DrawResale([]*entity.ResaleEntry{first, second, third}, []entity.ResaleListingID{"l1", "l2"}, novJST(9, 12), false, false)
		require.Len(t, out.Winners, 1)
		assert.Same(t, first, out.Winners[0].Entry)
		assert.Empty(t, out.Lost, "the others wait for the next draw")
	})

	t.Run("concert cancelled", func(t *testing.T) {
		t.Parallel()
		a, b := entered(1, far), entered(1, novJST(10, 13))
		out := entity.DrawResale([]*entity.ResaleEntry{a, b}, []entity.ResaleListingID{"l1", "l2"}, novJST(9, 12), false, true)
		assert.Empty(t, out.Winners)
		assert.Equal(t, []*entity.ResaleEntry{a, b}, out.Lost)
		assert.Equal(t, entity.ResaleEntryLostReasonConcertCancelled, out.LostReason)
	})
}

func TestResaleEntry_RevertWin(t *testing.T) {
	t.Parallel()

	t.Run("card declined at capture", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-entry "Card declined at capture"
		e := entered(1, novJST(30, 0))
		e.State = entity.ResaleEntryStateWon
		listing := &entity.ResaleListing{Status: entity.ResaleListingStatusListed, ResaleEntryID: e.ID, ResaleEntryState: e.State}
		require.False(t, listing.IsFreeForDrawAt(novJST(9, 13), unusedTicket(), novJST(10, 16)))

		require.NoError(t, e.RevertWin(entity.ResaleEntryLostReasonCardNotCharged))

		assert.Equal(t, entity.ResaleEntryStateLost, e.State)
		assert.Equal(t, entity.ResaleEntryLostReasonCardNotCharged, e.LostReason)
		assert.Equal(t, entity.OrderStatusVoid, e.Order.Status)
		listing.ResaleEntryState = e.State
		assert.True(t, listing.IsFreeForDrawAt(novJST(9, 13), unusedTicket(), novJST(10, 16)), "its listings are free again")
	})

	t.Run("already lost", func(t *testing.T) {
		t.Parallel()
		e := entered(1, novJST(30, 0))
		e.State = entity.ResaleEntryStateLost
		assert.NoError(t, e.RevertWin(entity.ResaleEntryLostReasonCardNotCharged))
	})

	t.Run("not a pending win", func(t *testing.T) {
		t.Parallel()
		e := entered(1, novJST(30, 0))
		assert.ErrorIs(t, e.RevertWin(entity.ResaleEntryLostReasonCardNotCharged), apperr.ErrFailedPrecondition)
		e.State, e.Order.Status = entity.ResaleEntryStateWon, entity.OrderStatusPaid
		assert.ErrorIs(t, e.RevertWin(entity.ResaleEntryLostReasonCardNotCharged), apperr.ErrFailedPrecondition)
	})
}

func TestResaleEntry_IsWithdrawable(t *testing.T) {
	t.Parallel()

	t.Run("waiting for the draw", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-entry "Waiting for the draw"
		assert.True(t, entered(1, novJST(30, 0)).IsWithdrawable())
	})

	t.Run("already won", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-entry "Already won"
		e := entered(1, novJST(30, 0))
		e.State = entity.ResaleEntryStateWon
		assert.False(t, e.IsWithdrawable())
	})
}

// unusedTicket is an Issued Ticket that was not admitted.
func unusedTicket() *entity.Ticket {
	return &entity.Ticket{Status: entity.TicketStatusIssued}
}

func TestResaleListing_IsFreeForDrawAt(t *testing.T) {
	t.Parallel()
	// Close time 15:00, admission opens at 16:00.
	before, deadline, opens := novJST(9, 12), novJST(10, 15), novJST(10, 16)

	t.Run("never allocated", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-listing "Never allocated"
		l := &entity.ResaleListing{Status: entity.ResaleListingStatusListed}
		assert.True(t, l.IsFreeForDrawAt(before, unusedTicket(), opens))
		assert.False(t, l.IsBeingSold())
	})

	t.Run("won by an entry being charged", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-listing "Won by an entry being charged"
		l := &entity.ResaleListing{Status: entity.ResaleListingStatusListed, ResaleEntryID: "e1", ResaleEntryState: entity.ResaleEntryStateWon}
		assert.False(t, l.IsFreeForDrawAt(before, unusedTicket(), opens))
		assert.False(t, l.IsWithdrawableAt(before, deadline, unusedTicket()), "a listing being bought cannot be withdrawn")
	})

	t.Run("winner could not be charged", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-listing "Winner could not be charged"
		l := &entity.ResaleListing{Status: entity.ResaleListingStatusListed, ResaleEntryID: "e1", ResaleEntryState: entity.ResaleEntryStateLost}
		assert.True(t, l.IsFreeForDrawAt(before, unusedTicket(), opens))
	})

	t.Run("last draw running late", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-listing "Last draw running late"
		l := &entity.ResaleListing{Status: entity.ResaleListingStatusListed}
		late := deadline.Add(20 * time.Minute)
		assert.True(t, l.IsFreeForDrawAt(late, unusedTicket(), opens))
		assert.False(t, l.IsWithdrawableAt(late, deadline, unusedTicket()))
	})

	t.Run("admission has opened", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-listing "Admission has opened"
		l := &entity.ResaleListing{Status: entity.ResaleListingStatusListed}
		assert.False(t, l.IsFreeForDrawAt(opens, unusedTicket(), opens))
	})

	t.Run("ticket admitted", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-listing "Ticket admitted"
		l := &entity.ResaleListing{Status: entity.ResaleListingStatusListed}
		admitted := &entity.Ticket{Status: entity.TicketStatusIssued, AdmitTime: &before}
		assert.False(t, l.IsFreeForDrawAt(before, admitted, opens))
		assert.False(t, l.IsWithdrawableAt(before, deadline, admitted))
	})
}

func TestResaleListing_IsBeingSold(t *testing.T) {
	t.Parallel()
	listing := func(status entity.ResaleListingStatus, state entity.ResaleEntryState) *entity.ResaleListing {
		return &entity.ResaleListing{Status: status, ResaleEntryID: "e1", ResaleEntryState: state}
	}

	t.Run("won entry being charged", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-listing "Won entry being charged"
		assert.True(t, listing(entity.ResaleListingStatusListed, entity.ResaleEntryStateWon).IsBeingSold())
	})

	t.Run("never allocated", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-listing "Never allocated"
		assert.False(t, (&entity.ResaleListing{Status: entity.ResaleListingStatusListed}).IsBeingSold())
	})

	t.Run("winner became Lost", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-listing "Winner became Lost"
		assert.False(t, listing(entity.ResaleListingStatusListed, entity.ResaleEntryStateLost).IsBeingSold())
	})

	t.Run("sale completed", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/resale-listing "Sale completed"
		assert.False(t, listing(entity.ResaleListingStatusSold, entity.ResaleEntryStateWon).IsBeingSold())
	})
}

func TestResaleEntry_CheckChargeable(t *testing.T) {
	t.Parallel()
	for _, state := range []entity.ResaleEntryState{entity.ResaleEntryStateEntered, entity.ResaleEntryStateWon, entity.ResaleEntryStateLost} {
		for _, status := range []entity.OrderStatus{entity.OrderStatusPending, entity.OrderStatusPaid, entity.OrderStatusVoid} {
			e := &entity.ResaleEntry{State: state, Order: &entity.Order{Status: status}}
			err := e.CheckChargeable()
			if state == entity.ResaleEntryStateWon && status == entity.OrderStatusPending {
				assert.NoError(t, err)
				continue
			}
			assert.ErrorIs(t, err, apperr.ErrFailedPrecondition, state.String()+"/"+status.String())
		}
	}
}

func TestResaleCharge(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC)
	opens := start.Add(-3 * time.Hour)
	before, after := opens.Add(-time.Minute), opens.Add(time.Minute)

	t.Run("gate", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name      string
			published bool
			now       time.Time
			want      entity.ResaleChargeGate
		}{
			{"published before admission opens", true, before, entity.ResaleChargeGateOpen},
			{"published when admission opens", true, opens, entity.ResaleChargeGateAdmissionOpened},
			{"published after admission opened", true, after, entity.ResaleChargeGateAdmissionOpened},
			{"stopped before admission opens", false, before, entity.ResaleChargeGateConcertStopped},
			{"stopped after admission opened: the concert comes first", false, after, entity.ResaleChargeGateConcertStopped},
		}
		for _, tt := range tests {
			assert.Equal(t, tt.want, entity.ResaleChargeGateAt(tt.published, tt.now, start), tt.name)
		}
	})

	t.Run("outcome and lost reason", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name       string
			gate       entity.ResaleChargeGate
			charged    bool
			wantResult entity.ResaleChargeOutcome
			wantReason entity.ResaleEntryLostReason
		}{
			{"charged while open", entity.ResaleChargeGateOpen, true, entity.ResaleChargeOutcomeCharged, entity.ResaleEntryLostReasonUnspecified},
			{"card cannot be charged", entity.ResaleChargeGateOpen, false, entity.ResaleChargeOutcomeCardNotCharged, entity.ResaleEntryLostReasonCardNotCharged},
			{"stopped, already captured", entity.ResaleChargeGateConcertStopped, true, entity.ResaleChargeOutcomeCharged, entity.ResaleEntryLostReasonUnspecified},
			{"stopped, nothing charged", entity.ResaleChargeGateConcertStopped, false, entity.ResaleChargeOutcomeConcertCancelled, entity.ResaleEntryLostReasonConcertCancelled},
			{"admission opened", entity.ResaleChargeGateAdmissionOpened, false, entity.ResaleChargeOutcomeAdmissionOpened, entity.ResaleEntryLostReasonPaymentNotCompletedBeforeShow},
			{"admission opened, whatever the charge says", entity.ResaleChargeGateAdmissionOpened, true, entity.ResaleChargeOutcomeAdmissionOpened, entity.ResaleEntryLostReasonPaymentNotCompletedBeforeShow},
		}
		for _, tt := range tests {
			got := entity.ResaleChargeOutcomeAt(tt.gate, tt.charged)
			assert.Equal(t, tt.wantResult, got, tt.name)
			assert.Equal(t, tt.wantReason, got.LostReason(), tt.name)
		}
	})
}

func TestResaleEntry_CheckCreate(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC) // 18:00 JST; the deadline is 14:00 JST
	deadline := entity.ResaleDeadlineAt(start, jst)
	tokyo := "Asia/Tokyo"
	startTime := &entity.TimeOfDay{Hour: 18}
	soldOut := &entity.TicketStock{ID: "stock-1", SeatTypeID: "seat-1", Quantity: 4, SoldCount: 4}
	event := func(mutate func(*entity.Event)) *entity.Event {
		e := &entity.Event{LocalDate: localDay(2026, 12, 20), StartTime: startTime, Venue: &entity.Venue{TimeZone: &tokyo}}
		if mutate != nil {
			mutate(e)
		}
		return e
	}
	entry := func(at time.Time, count int) *entity.ResaleEntry {
		return &entity.ResaleEntry{CreateTime: at, Order: &entity.Order{TicketCount: count}}
	}
	seat := entity.SeatTypeID("seat-1")
	other := entity.SeatTypeID("seat-2")

	tests := []struct {
		name     string
		entry    *entity.ResaleEntry
		snapshot entity.ResaleCreateSnapshot
		wantErr  error
	}{
		{"open", entry(deadline.Add(-time.Hour), 2), entity.ResaleCreateSnapshot{Stock: soldOut, Event: event(nil)}, nil},
		{"event without a start time", entry(deadline.Add(-time.Hour), 1), entity.ResaleCreateSnapshot{Stock: soldOut, Event: &entity.Event{Venue: &entity.Venue{TimeZone: &tokyo}}}, apperr.ErrInternal},
		{"at the deadline", entry(deadline, 1), entity.ResaleCreateSnapshot{Stock: soldOut, Event: event(nil)}, apperr.ErrFailedPrecondition},
		{"stock not sold out", entry(deadline.Add(-time.Hour), 1), entity.ResaleCreateSnapshot{Stock: &entity.TicketStock{Quantity: 4, SoldCount: 3}, Event: event(nil)}, apperr.ErrFailedPrecondition},
		{"cancelled event", entry(deadline.Add(-time.Hour), 1), entity.ResaleCreateSnapshot{Stock: soldOut, Event: event(func(e *entity.Event) {
			state := entity.PublishStateCancelled
			e.PublishState = &state
		})}, apperr.ErrFailedPrecondition},
		{"already entered", entry(deadline.Add(-time.Hour), 1), entity.ResaleCreateSnapshot{Stock: soldOut, Event: event(nil), EnteredForEvent: true}, apperr.ErrAlreadyExists},
		{"over the limit", entry(deadline.Add(-time.Hour), 2), entity.ResaleCreateSnapshot{Stock: soldOut, Event: event(nil), Held: entity.HeldTickets{Count: 3, SeatTypeID: &seat}}, apperr.ErrFailedPrecondition},
		{"another seat type held", entry(deadline.Add(-time.Hour), 1), entity.ResaleCreateSnapshot{Stock: soldOut, Event: event(nil), Held: entity.HeldTickets{Count: 1, SeatTypeID: &other}}, apperr.ErrFailedPrecondition},
		{"fits what is held", entry(deadline.Add(-time.Hour), 1), entity.ResaleCreateSnapshot{Stock: soldOut, Event: event(nil), Held: entity.HeldTickets{Count: 3, SeatTypeID: &seat}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.entry.CheckCreate(tt.snapshot)
			if tt.wantErr == nil {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func TestResaleEntry_Drawn(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	entry := &entity.ResaleEntry{State: entity.ResaleEntryStateEntered, Order: &entity.Order{Status: entity.OrderStatusPending}}

	won := entry.Drawn(entity.ResaleEntryStateWon, entity.ResaleEntryLostReasonUnspecified, at)
	assert.Equal(t, entity.ResaleEntryStateWon, won.State)
	assert.Equal(t, entity.OrderStatusPending, won.Order.Status, "a Won entry's Order waits to be charged")

	lost := entry.Drawn(entity.ResaleEntryStateLost, entity.ResaleEntryLostReasonNoTicketLeft, at)
	assert.Equal(t, entity.ResaleEntryLostReasonNoTicketLeft, lost.LostReason)
	assert.Equal(t, entity.OrderStatusVoid, lost.Order.Status)

	lapsed := entry.Drawn(entity.ResaleEntryStateLapsed, entity.ResaleEntryLostReasonNoTicketLeft, at)
	assert.Equal(t, entity.ResaleEntryLostReasonUnspecified, lapsed.LostReason, "only a Lost entry has a reason")
	assert.Equal(t, entity.OrderStatusVoid, lapsed.Order.Status)

	for _, drawn := range []*entity.ResaleEntry{won, lost, lapsed} {
		require.NotNil(t, drawn.DrawTime)
		assert.Equal(t, at, *drawn.DrawTime)
	}
	assert.Equal(t, entity.ResaleEntryStateEntered, entry.State, "the entry itself is not changed")
	assert.Equal(t, entity.OrderStatusPending, entry.Order.Status)
}

func TestShuffleDrawOrder_Resale(t *testing.T) {
	t.Parallel()

	entries := []*entity.ResaleEntry{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}
	got := entity.ShuffleDrawOrder(entries, rand.New(rand.NewPCG(1, 2)))

	assert.ElementsMatch(t, entries, got, "every entry takes part once")
	assert.Equal(t, entity.ResaleEntryID("a"), entries[0].ID, "the input is left as it is")
	assert.Equal(t, got, entity.ShuffleDrawOrder(entries, rand.New(rand.NewPCG(1, 2))), "the same seed gives the same order")
}

func TestResaleEntry_NextDrawTimeAndEndedEmail(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	wantNext, ok := entity.NextResaleDrawTime(now, start, jst)
	require.True(t, ok)

	for state, want := range map[entity.ResaleEntryState]struct{ next, ended bool }{
		entity.ResaleEntryStateEntered:   {true, false},
		entity.ResaleEntryStateWon:       {false, false},
		entity.ResaleEntryStateLost:      {false, true},
		entity.ResaleEntryStateLapsed:    {false, true},
		entity.ResaleEntryStateWithdrawn: {false, false},
	} {
		e := &entity.ResaleEntry{State: state}
		next := e.NextDrawTime(now, &start, jst)
		if want.next {
			require.NotNil(t, next, state.String())
			assert.Equal(t, wantNext, *next, state.String())
		} else {
			assert.Nil(t, next, state.String())
		}
		assert.Equal(t, want.ended, e.NeedsEndedEmail(), state.String())
	}

	entered := &entity.ResaleEntry{State: entity.ResaleEntryStateEntered}
	assert.Nil(t, entered.NextDrawTime(now, nil, jst), "an event without a start time has no draw")
	assert.Nil(t, entered.NextDrawTime(start, &start, jst), "the last draw has passed")
}
