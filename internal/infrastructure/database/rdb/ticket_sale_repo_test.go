package rdb_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"uuid"
)

// seriesEventDays counts the events seedEventInSeriesOf added, so each falls
// on its own date.
var seriesEventDays atomic.Int32

// seedEventInSeriesOf inserts another event of the Series of eventID, at the
// same venue on a later date, with its publish state and per-account limit,
// and returns its id.
func seedEventInSeriesOf(t *testing.T, db *rdb.Database, eventID string) string {
	t.Helper()
	ctx := context.Background()
	id := uuid.NewV7().String()
	_, err := db.Pool.Exec(ctx, `
		INSERT INTO events (id, series_id, venue_id, local_event_date, publish_state, per_account_limit)
		SELECT $1, series_id, venue_id, local_event_date + $3::int, publish_state, per_account_limit FROM events WHERE id = $2
	`, id, eventID, seriesEventDays.Add(1))
	require.NoError(t, err)
	return id
}

// seriesOf returns the Series id of the event.
func seriesOf(t *testing.T, db *rdb.Database, eventID string) string {
	t.Helper()
	var seriesID string
	require.NoError(t, db.Pool.QueryRow(context.Background(), `SELECT series_id FROM events WHERE id = $1`, eventID).Scan(&seriesID))
	return seriesID
}

// newSaleFor returns an unsaved sale named ファンクラブ先行 over the Series of
// the first event, naming the events.
func newSaleFor(t *testing.T, db *rdb.Database, method entity.TicketSaleMethod, start, end time.Time, eventIDs ...string) *entity.TicketSale {
	t.Helper()
	return entity.NewTicketSale(seriesOf(t, db, eventIDs[0]), "ファンクラブ先行", method, "Asia/Tokyo", start, end, eventIDs...)
}

// createSale stores the sale with the repository.
func createSale(t *testing.T, db *rdb.Database, sale *entity.TicketSale) *entity.TicketSale {
	t.Helper()
	created, err := rdb.NewTicketSaleRepository(db, testAnnouncer).Create(context.Background(), sale)
	require.NoError(t, err)
	return created
}

// saleIDs returns the ids of the sales, in order.
func saleIDs(sales []*entity.TicketSale) []entity.TicketSaleID {
	ids := make([]entity.TicketSaleID, len(sales))
	for i, s := range sales {
		ids[i] = s.ID
	}
	return ids
}

func TestTicketSaleRepository_Create(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	repo := rdb.NewTicketSaleRepository(db, testAnnouncer)
	ctx := context.Background()
	end := saleWindowStart.Add(7 * 24 * time.Hour)

	assertNothingStored := func(t *testing.T, sale *entity.TicketSale) {
		t.Helper()
		_, err := repo.Get(ctx, sale.ID)
		assert.ErrorIs(t, err, apperr.ErrNotFound)
		assert.Zero(t, queryCount(t, db, `SELECT COUNT(*) FROM ticket_sale_events WHERE ticket_sale_id = $1`, string(sale.ID)))
	}

	t.Run("sale stored", func(t *testing.T) {
		// @spec components/entity/ticket-sale/create "Sale stored"
		first := seedPublishedEvent(t, db)
		second := seedEventInSeriesOf(t, db, first)
		sale := newSaleFor(t, db, entity.TicketSaleMethodLottery, saleWindowStart, end, first, second)

		created, err := repo.Create(ctx, sale)

		require.NoError(t, err)
		assert.ElementsMatch(t, []string{first, second}, created.EventIDs)
		assert.False(t, created.IsDrawnAt(end.Add(-time.Second), 0), "the sale is not drawn before its close")
		stored, err := repo.Get(ctx, sale.ID)
		require.NoError(t, err)
		assert.Equal(t, sale.SeriesID, stored.SeriesID)
		assert.Equal(t, "ファンクラブ先行", stored.Name)
		assert.Equal(t, entity.TicketSaleMethodLottery, stored.Method)
		assert.True(t, stored.SaleStartTime.Equal(saleWindowStart))
		assert.True(t, stored.SaleEndTime.Equal(end))
		assert.Nil(t, stored.FindTime)
		assert.ElementsMatch(t, []string{first, second}, stored.EventIDs)
	})

	t.Run("unknown event", func(t *testing.T) {
		// @spec components/entity/ticket-sale/create "Unknown event"
		sale := newSaleFor(t, db, entity.TicketSaleMethodLottery, saleWindowStart, end, seedPublishedEvent(t, db))
		sale.EventIDs = append(sale.EventIDs, entity.NewID())

		_, err := repo.Create(ctx, sale)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assertNothingStored(t, sale)
	})

	t.Run("unknown series", func(t *testing.T) {
		sale := newSaleFor(t, db, entity.TicketSaleMethodLottery, saleWindowStart, end, seedPublishedEvent(t, db))
		sale.SeriesID = entity.NewID()

		_, err := repo.Create(ctx, sale)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assertNothingStored(t, sale)
	})

	t.Run("same event twice", func(t *testing.T) {
		// @spec components/entity/ticket-sale/create "Same event twice"
		eventID := seedPublishedEvent(t, db)
		sale := newSaleFor(t, db, entity.TicketSaleMethodLottery, saleWindowStart, end, eventID, eventID)

		_, err := repo.Create(ctx, sale)

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assertNothingStored(t, sale)
	})

	t.Run("event of another series", func(t *testing.T) {
		// @spec components/entity/ticket-sale/create "Event of another Series"
		sale := newSaleFor(t, db, entity.TicketSaleMethodLottery, saleWindowStart, end, seedPublishedEvent(t, db), seedPublishedEvent(t, db))

		_, err := repo.Create(ctx, sale)

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assertNothingStored(t, sale)
	})

	t.Run("sale without an event", func(t *testing.T) {
		sale := newSaleFor(t, db, entity.TicketSaleMethodLottery, saleWindowStart, end, seedPublishedEvent(t, db))
		sale.EventIDs = nil

		_, err := repo.Create(ctx, sale)

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assertNothingStored(t, sale)
	})
}

func TestTicketSaleRepository_Get(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	repo := rdb.NewTicketSaleRepository(db, testAnnouncer)
	ctx := context.Background()

	t.Run("sale covering several events", func(t *testing.T) {
		// @spec components/entity/ticket-sale/get "Sale covering several events"
		first := seedPublishedEvent(t, db)
		second := seedEventInSeriesOf(t, db, first)
		sale := createSale(t, db, newSaleFor(t, db, entity.TicketSaleMethodFirstCome, saleWindowStart, saleWindowStart.Add(10*24*time.Hour), first, second))

		got, err := repo.Get(ctx, sale.ID)

		require.NoError(t, err)
		assert.Equal(t, sale.ID, got.ID)
		assert.ElementsMatch(t, []string{first, second}, got.EventIDs)
	})

	t.Run("unknown sale", func(t *testing.T) {
		// @spec components/entity/ticket-sale/get "Unknown sale"
		_, err := repo.Get(ctx, entity.TicketSaleID(entity.NewID()))

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

// TestTicketSaleRepository_ListByEvent covers the sales naming an event. A
// sale is returned with its events; the event's stocks, with their counts,
// are read alongside it from TicketStockRepository.ListByEvent.
func TestTicketSaleRepository_ListByEvent(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	repo := rdb.NewTicketSaleRepository(db, testAnnouncer)
	stocks := rdb.NewTicketStockRepository(db)
	ctx := context.Background()
	at := saleWindowStart.Add(17 * time.Hour)

	t.Run("presale and general sale", func(t *testing.T) {
		// @spec components/entity/ticket-sale/list-by-event "Presale and general sale"
		eventID := seedPublishedEvent(t, db)
		nov20 := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
		general := createSale(t, db, newSaleFor(t, db, entity.TicketSaleMethodFirstCome, nov20, nov20.Add(5*24*time.Hour), eventID))
		presale := createSale(t, db, newSaleFor(t, db, entity.TicketSaleMethodLottery, saleWindowStart, saleWindowStart.Add(7*24*time.Hour), eventID))

		got, err := repo.ListByEvent(ctx, eventID)

		require.NoError(t, err)
		assert.Equal(t, []entity.TicketSaleID{presale.ID, general.ID}, saleIDs(got))
	})

	t.Run("sale covering several events", func(t *testing.T) {
		// @spec components/entity/ticket-sale/list-by-event "Sale covering several events"
		eventID := seedPublishedEvent(t, db)
		second, third := seedEventInSeriesOf(t, db, eventID), seedEventInSeriesOf(t, db, eventID)
		own := seedStockForEvent(t, db, eventID, entity.TicketSaleMethodLottery, 100, 4)
		seedStockForEvent(t, db, second, entity.TicketSaleMethodLottery, 100, 4)
		sale := createSale(t, db, newSaleFor(t, db, entity.TicketSaleMethodLottery, saleWindowStart, saleWindowStart.Add(7*24*time.Hour),
			eventID, second, third))

		got, err := repo.ListByEvent(ctx, eventID)

		require.NoError(t, err)
		require.Len(t, got, 2)
		var covering *entity.TicketSale
		for _, s := range got {
			if s.ID == sale.ID {
				require.Nil(t, covering, "the sale is returned once")
				covering = s
			}
		}
		require.NotNil(t, covering)
		assert.ElementsMatch(t, []string{eventID, second, third}, covering.EventIDs)
		eventStocks, err := stocks.ListByEvent(ctx, eventID, at)
		require.NoError(t, err)
		require.Len(t, eventStocks, 1, "this event's stocks only")
		assert.Equal(t, own.ID, eventStocks[0].ID)
	})

	t.Run("first-come sale with holds", func(t *testing.T) {
		// @spec components/entity/ticket-sale/list-by-event "First-come sale with holds"
		f := seedStock(t, db, entity.TicketSaleMethodFirstCome, 150, 4)
		insertHolds(t, db, f, at.Add(entity.CheckoutHoldDuration), 3)

		got, err := repo.ListByEvent(ctx, f.EventID)

		require.NoError(t, err)
		assert.Equal(t, []entity.TicketSaleID{f.SaleID}, saleIDs(got))
		eventStocks, err := stocks.ListByEvent(ctx, f.EventID, at)
		require.NoError(t, err)
		require.Len(t, eventStocks, 1)
		assert.Equal(t, 3, eventStocks[0].HeldCount)
	})

	t.Run("sold-out stock", func(t *testing.T) {
		// @spec components/entity/ticket-sale/list-by-event "Sold-out stock"
		f := seedStock(t, db, entity.TicketSaleMethodLottery, 150, 10)
		setStockSold(t, db, f, 150)

		got, err := repo.ListByEvent(ctx, f.EventID)

		require.NoError(t, err)
		assert.Equal(t, []entity.TicketSaleID{f.SaleID}, saleIDs(got))
		eventStocks, err := stocks.ListByEvent(ctx, f.EventID, at)
		require.NoError(t, err)
		require.Len(t, eventStocks, 1)
		assert.Equal(t, 150, eventStocks[0].SoldCount)
	})

	t.Run("no sale", func(t *testing.T) {
		// @spec components/entity/ticket-sale/list-by-event "No sale"
		got, err := repo.ListByEvent(ctx, seedPublishedEvent(t, db))

		require.NoError(t, err)
		assert.NotNil(t, got)
		assert.Empty(t, got)
	})
}

func TestTicketSaleRepository_ListDueForDraw(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	repo := rdb.NewTicketSaleRepository(db, testAnnouncer)
	ctx := context.Background()
	// closedAt is on a whole minute, as a sale's window is; now is 30 seconds
	// after it.
	closedAt := saleWindowStart.Add(7*24*time.Hour + 2*time.Minute)
	now := closedAt.Add(30 * time.Second)

	// lottery stores a lottery stock and a sale of it ending at end, with one
	// entry in each given state.
	lottery := func(t *testing.T, end time.Time, states ...entity.LotteryEntryState) entity.TicketSaleID {
		t.Helper()
		f := seedStock(t, db, entity.TicketSaleMethodLottery, 100, 4)
		_, err := db.Pool.Exec(ctx, `UPDATE ticket_sales SET local_end_time = $2::timestamptz AT TIME ZONE time_zone WHERE id = $1`, string(f.SaleID), end)
		require.NoError(t, err)
		for _, s := range states {
			orderStatus := entity.OrderStatusPending
			if s == entity.LotteryEntryStateLost {
				orderStatus = entity.OrderStatusVoid
			}
			insertStockEntry(t, db, f, saleFan(t, db), orderStatus, s, 1)
		}
		return f.SaleID
	}
	won, lost, entered := entity.LotteryEntryStateWon, entity.LotteryEntryStateLost, entity.LotteryEntryStateEntered

	closed := lottery(t, closedAt.Add(-2*time.Minute), entered, won)
	closedAMinuteAgo := lottery(t, closedAt.Add(-time.Minute), entered)
	justClosed := lottery(t, closedAt, entered)
	open := lottery(t, closedAt.Add(time.Minute), entered)
	drawn := lottery(t, closedAt.Add(-2*time.Minute), won, lost)
	empty := lottery(t, closedAt.Add(-2*time.Minute))
	// 01:30 occurs twice in New York on 1 November 2026: the sale closes at
	// the earlier one, 05:30 UTC.
	repeatedHour := lottery(t, closedAt, entered)
	_, err := db.Pool.Exec(ctx, `UPDATE ticket_sales SET time_zone = 'America/New_York',
		local_start_time = '2026-10-30 12:00', local_end_time = '2026-11-01 01:30' WHERE id = $1`, string(repeatedHour))
	require.NoError(t, err)
	discoveredID, _, err := repo.UpsertDiscovered(ctx, &entity.DiscoveredTicketSale{SeriesWide: true,
		TimeZone: "Asia/Tokyo",
		SeriesID: seedSeriesOnly(t, db, "Discovered Tour"), Name: "オフィシャル先行", Method: entity.TicketSaleMethodLottery,
		SaleStartTime: saleWindowStart, SaleEndTime: closedAt.Add(-time.Hour),
	}, time.Now())
	require.NoError(t, err)

	got, err := repo.ListDueForDraw(ctx, now)
	require.NoError(t, err)
	ids := saleIDs(got)

	t.Run("closed and undrawn", func(t *testing.T) {
		// @spec components/entity/ticket-sale/list-due-for-draw "Closed and undrawn"
		assert.Contains(t, ids, closed, "ended 2 minutes 30 seconds before the instant")
		assert.Contains(t, ids, closedAMinuteAgo)
		atBoundary, err := repo.ListDueForDraw(ctx, closedAt)
		require.NoError(t, err)
		assert.Contains(t, saleIDs(atBoundary), closedAMinuteAgo, "an end time 1 minute before the instant is due")
		for _, s := range got {
			assert.Len(t, s.EventIDs, 1, "each sale comes with its events")
		}
	})

	t.Run("an end in the repeated hour is the earlier instant", func(t *testing.T) {
		due, err := repo.ListDueForDraw(ctx, time.Date(2026, 11, 1, 5, 45, 0, 0, time.UTC))
		require.NoError(t, err)
		assert.Contains(t, saleIDs(due), repeatedHour)
		before, err := repo.ListDueForDraw(ctx, time.Date(2026, 11, 1, 5, 15, 0, 0, time.UTC))
		require.NoError(t, err)
		assert.NotContains(t, saleIDs(before), repeatedHour)
	})

	t.Run("just closed", func(t *testing.T) {
		// @spec components/entity/ticket-sale/list-due-for-draw "Just closed"
		assert.NotContains(t, ids, justClosed)
	})

	t.Run("still open", func(t *testing.T) {
		// @spec components/entity/ticket-sale/list-due-for-draw "Still open"
		assert.NotContains(t, ids, open)
	})

	t.Run("already drawn", func(t *testing.T) {
		// @spec components/entity/ticket-sale/list-due-for-draw "Already drawn"
		assert.NotContains(t, ids, drawn)
	})

	t.Run("closed without entries", func(t *testing.T) {
		// @spec components/entity/ticket-sale/list-due-for-draw "Closed without entries"
		assert.NotContains(t, ids, empty)
	})

	t.Run("discovered lottery has closed", func(t *testing.T) {
		// @spec components/entity/ticket-sale/list-due-for-draw "Discovered lottery has closed"
		assert.NotContains(t, ids, discoveredID)
	})

	t.Run("only the due sales", func(t *testing.T) {
		assert.ElementsMatch(t, []entity.TicketSaleID{closed, closedAMinuteAgo, repeatedHour}, ids)
	})
}

func TestTicketSaleRepository_SetWindow(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	repo := rdb.NewTicketSaleRepository(db, testAnnouncer)
	ctx := context.Background()
	nov := func(day int) time.Time { return time.Date(2026, 11, day, 1, 0, 0, 0, time.UTC) }

	t.Run("window moved", func(t *testing.T) {
		// @spec components/entity/ticket-sale/set-window "Window moved"
		first := seedPublishedEvent(t, db)
		sale := createSale(t, db, newSaleFor(t, db, entity.TicketSaleMethodFirstCome, nov(1), nov(10), first, seedEventInSeriesOf(t, db, first)))

		got, err := repo.SetWindow(ctx, sale.ID, "Asia/Tokyo", nov(2), nov(11))

		require.NoError(t, err)
		assert.True(t, got.SaleStartTime.Equal(nov(2)))
		assert.True(t, got.SaleEndTime.Equal(nov(11)))
		assert.ElementsMatch(t, sale.EventIDs, got.EventIDs)
		stored, err := repo.Get(ctx, sale.ID)
		require.NoError(t, err)
		assert.True(t, stored.SaleStartTime.Equal(nov(2)))
		assert.True(t, stored.SaleEndTime.Equal(nov(11)))
		assert.Equal(t, sale.Name, stored.Name)
		assert.Equal(t, sale.Method, stored.Method)
		assert.ElementsMatch(t, sale.EventIDs, stored.EventIDs)
	})

	t.Run("time zone changed with the window", func(t *testing.T) {
		// @spec components/entity/ticket-sale/set-window "Time zone changed with the window"
		sale := createSale(t, db, newSaleFor(t, db, entity.TicketSaleMethodFirstCome, nov(1), nov(7), seedPublishedEvent(t, db)))
		seoul, err := time.LoadLocation("Asia/Seoul")
		require.NoError(t, err)
		start := time.Date(2026, 11, 1, 12, 0, 0, 0, seoul)
		end := time.Date(2026, 11, 7, 23, 59, 0, 0, seoul)

		got, err := repo.SetWindow(ctx, sale.ID, "Asia/Seoul", start, end)

		require.NoError(t, err)
		assert.Equal(t, "Asia/Seoul", got.TimeZone)
		assert.True(t, got.SaleStartTime.Equal(start))
		assert.True(t, got.SaleEndTime.Equal(end))
		var localStart, localEnd, zone string
		require.NoError(t, db.Pool.QueryRow(ctx,
			`SELECT to_char(local_start_time, 'YYYY-MM-DD HH24:MI'), to_char(local_end_time, 'YYYY-MM-DD HH24:MI'), time_zone FROM ticket_sales WHERE id = $1`, string(sale.ID)).
			Scan(&localStart, &localEnd, &zone))
		assert.Equal(t, []string{"2026-11-01 12:00", "2026-11-07 23:59", "Asia/Seoul"}, []string{localStart, localEnd, zone})
		assert.Equal(t, sale.Name, got.Name)
		assert.Equal(t, sale.Method, got.Method)
		assert.Equal(t, sale.VerificationRequirement, got.VerificationRequirement)
		assert.Equal(t, sale.EventIDs, got.EventIDs)
	})

	t.Run("unknown time zone", func(t *testing.T) {
		// @spec components/entity/ticket-sale/set-window "Unknown time zone"
		sale := createSale(t, db, newSaleFor(t, db, entity.TicketSaleMethodFirstCome, nov(1), nov(8), seedPublishedEvent(t, db)))

		_, err := repo.SetWindow(ctx, sale.ID, "JST", nov(2), nov(9))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		stored, err := repo.Get(ctx, sale.ID)
		require.NoError(t, err)
		assert.Equal(t, "Asia/Tokyo", stored.TimeZone)
		assert.True(t, stored.SaleStartTime.Equal(nov(1)))
	})

	t.Run("lottery window too long", func(t *testing.T) {
		// @spec components/entity/ticket-sale/set-window "Lottery window too long"
		sale := createSale(t, db, newSaleFor(t, db, entity.TicketSaleMethodLottery, nov(1), nov(8), seedPublishedEvent(t, db)))

		_, err := repo.SetWindow(ctx, sale.ID, "Asia/Tokyo", nov(1), nov(16))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		stored, err := repo.Get(ctx, sale.ID)
		require.NoError(t, err)
		assert.True(t, stored.SaleEndTime.Equal(nov(8)))
	})

	t.Run("end not after start", func(t *testing.T) {
		sale := createSale(t, db, newSaleFor(t, db, entity.TicketSaleMethodFirstCome, nov(1), nov(8), seedPublishedEvent(t, db)))

		_, err := repo.SetWindow(ctx, sale.ID, "Asia/Tokyo", nov(8), nov(8))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("unknown sale", func(t *testing.T) {
		// @spec components/entity/ticket-sale/set-window "Unknown sale"
		_, err := repo.SetWindow(ctx, entity.TicketSaleID(entity.NewID()), "Asia/Tokyo", nov(2), nov(11))

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestTicketSaleRepository_SetVerificationRequirement(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	repo := rdb.NewTicketSaleRepository(db, testAnnouncer)
	ctx := context.Background()

	t.Run("requirement changed", func(t *testing.T) {
		// @spec components/entity/ticket-sale/set-verification-requirement "Requirement changed"
		opensSoon := time.Now().Add(time.Hour).Truncate(time.Minute)
		sale := createSale(t, db, newSaleFor(t, db, entity.TicketSaleMethodLottery, opensSoon, opensSoon.Add(7*24*time.Hour), seedPublishedEvent(t, db)))
		require.Equal(t, entity.VerificationRequirementNone, sale.VerificationRequirement)

		got, err := repo.SetVerificationRequirement(ctx, sale.ID, entity.VerificationRequirementJPKIOnly)

		require.NoError(t, err)
		assert.Equal(t, entity.VerificationRequirementJPKIOnly, got.VerificationRequirement)
		assert.True(t, got.SaleStartTime.Equal(sale.SaleStartTime))
		assert.True(t, got.SaleEndTime.Equal(sale.SaleEndTime))
		assert.Equal(t, sale.EventIDs, got.EventIDs)
		stored, err := repo.Get(ctx, sale.ID)
		require.NoError(t, err)
		assert.Equal(t, entity.VerificationRequirementJPKIOnly, stored.VerificationRequirement)
	})

	t.Run("sale opened", func(t *testing.T) {
		// @spec components/entity/ticket-sale/set-verification-requirement "Sale opened"
		// @spec components/usecase/ticket-sale/set-verification-requirement "Open sale"
		opened := time.Now().Add(-time.Minute).Truncate(time.Minute)
		for _, method := range []entity.TicketSaleMethod{entity.TicketSaleMethodLottery, entity.TicketSaleMethodFirstCome} {
			sale := createSale(t, db, newSaleFor(t, db, method, opened, opened.Add(7*24*time.Hour), seedPublishedEvent(t, db)))

			_, err := repo.SetVerificationRequirement(ctx, sale.ID, entity.VerificationRequirementJPKIOnly)

			assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
			stored, err := repo.Get(ctx, sale.ID)
			require.NoError(t, err)
			assert.Equal(t, entity.VerificationRequirementNone, stored.VerificationRequirement)
		}
	})

	t.Run("unknown id", func(t *testing.T) {
		// @spec components/entity/ticket-sale/set-verification-requirement "Unknown id"
		_, err := repo.SetVerificationRequirement(ctx, entity.TicketSaleID(entity.NewID()), entity.VerificationRequirementJPKIOnly)

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("no id", func(t *testing.T) {
		_, err := repo.SetVerificationRequirement(ctx, "", entity.VerificationRequirementJPKIOnly)

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})
}
