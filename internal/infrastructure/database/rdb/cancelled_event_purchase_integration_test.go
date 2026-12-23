package rdb_test

import (
	"context"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
)

// duringCancellation runs purchase while a transaction that made the event
// CANCELLED is still open, commits the cancellation 200 ms later and returns
// purchase's error.
func duringCancellation(t *testing.T, db *rdb.Database, eventID string, purchase func() error) error {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `UPDATE events SET publish_state = 'CANCELLED' WHERE id = $1`, eventID)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- purchase() }()
	time.Sleep(200 * time.Millisecond)
	require.NoError(t, tx.Commit(ctx))
	return <-done
}

// openSale starts an open sale of the fixture an hour ago, by the database's
// clock, and gives its event a start time a month ahead, so that it can be
// cancelled.
func openSale(t *testing.T, db *rdb.Database, f *stockFixture) {
	t.Helper()
	now := time.Now().Truncate(time.Minute)
	f.SaleID = seedSale(t, db, f.EventID, entity.TicketSaleMethodLottery, now.Add(-time.Hour), now.Add(24*time.Hour))
	setEventStartInstant(t, db, f.EventID, time.Now().AddDate(0, 1, 0))
}

func TestPurchaseOfACancelledEvent(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	entries := rdb.NewLotteryEntryRepository(db, testAnnouncer)
	checkouts := rdb.NewCheckoutRepository(db, testAnnouncer)

	t.Run("lottery entry", func(t *testing.T) {
		// @spec components/entity/lottery-entry/create "Concert cancelled at the same moment"
		f := seedStock(t, db, entity.TicketSaleMethodLottery, 10, 4)
		openSale(t, db, f)
		fan := nextFan(t, db)
		create := func() error {
			_, err := entries.Create(ctx, newEntry(db, f, f.SaleID, fan, 2, nil), time.Now())
			return err
		}

		require.ErrorIs(t, duringCancellation(t, db, f.EventID, create), apperr.ErrFailedPrecondition)
		require.ErrorIs(t, create(), apperr.ErrFailedPrecondition, "after the cancellation too")

		stored, err := entries.ListByUser(ctx, fan)
		require.NoError(t, err)
		assert.Empty(t, stored)
	})

	t.Run("checkout", func(t *testing.T) {
		// @spec components/entity/checkout/commit "Concert cancelled before the commit"
		for _, atOnce := range []bool{true, false} {
			f := seedStock(t, db, entity.TicketSaleMethodFirstCome, 10, 4)
			c, err := checkouts.GetOrCreateHeld(ctx, f.ID, f.SaleID, nextFan(t, db), 2, nil)
			require.NoError(t, err)
			var outcome entity.CommitOutcome
			commit := func() (err error) {
				outcome, err = checkouts.Commit(ctx, c.ID)
				return err
			}

			if atOnce {
				err = duringCancellation(t, db, f.EventID, commit)
			} else {
				_, err = db.Pool.Exec(ctx, `UPDATE events SET publish_state = 'CANCELLED' WHERE id = $1`, f.EventID)
				require.NoError(t, err)
				err = commit()
			}

			require.NoError(t, err)
			assert.Equal(t, entity.CommitOutcomeNotHeld, outcome)
			got, err := checkouts.Get(ctx, c.ID)
			require.NoError(t, err)
			assert.Equal(t, entity.CheckoutStatusHeld, got.Status)
		}
	})

	// Cancellation, removal of the concert, entries, checkout starts and
	// commits, and stock changes of one event at once: none is the victim of a
	// deadlock (Unavailable), and no Entered entry of a CANCELLED event is
	// left once the cancellation's receiver has run.
	t.Run("everything at once", func(t *testing.T) {
		series := rdb.NewSeriesRepository(db, testAnnouncer)
		concerts := rdb.NewConcertRepository(db, testAnnouncer)
		stocks := rdb.NewTicketStockRepository(db)
		const rounds = 40
		entered, committed, refused, removed := 0, 0, 0, 0
		for round := range rounds {
			f := seedStock(t, db, entity.TicketSaleMethodFirstCome, 50, 4)
			firstCome := f.SaleID
			openSale(t, db, f)
			var seriesID string
			require.NoError(t, db.Pool.QueryRow(ctx, `SELECT series_id FROM events WHERE id = $1`, f.EventID).Scan(&seriesID))
			seat := entity.NewSeatType(seriesID, "extra", 3000)
			_, err := db.Pool.Exec(ctx, `INSERT INTO seat_types (id, series_id, name, price) VALUES ($1, $2, $3, $4)`, string(seat.ID), seriesID, seat.Name, seat.Price)
			require.NoError(t, err)
			extra, err := stocks.Create(ctx, entity.NewTicketStock(f.EventID, seat.ID, 5))
			require.NoError(t, err)

			var (
				wg sync.WaitGroup
				mu sync.Mutex
			)
			start := make(chan struct{})
			run := func(count *int, fn func() error) {
				delay := time.Duration(rand.Int64N(int64(4 * time.Millisecond)))
				wg.Go(func() {
					<-start
					time.Sleep(delay)
					err := fn()
					assert.NotErrorIs(t, err, apperr.ErrUnavailable)
					mu.Lock()
					defer mu.Unlock()
					if err == nil {
						*count++
					} else {
						refused++
					}
				})
			}
			other := 0
			for range 3 {
				e := newEntry(db, f, f.SaleID, nextFan(t, db), 1, nil)
				run(&entered, func() error { _, err := entries.Create(ctx, e, time.Now()); return err })
				if round%2 == 0 {
					// A held checkout keeps the concert from being removed, so
					// every other round has none.
					continue
				}
				held, err := checkouts.GetOrCreateHeld(ctx, f.ID, firstCome, nextFan(t, db), 1, nil)
				require.NoError(t, err)
				run(&committed, func() error {
					outcome, err := checkouts.Commit(ctx, held.ID)
					if err == nil && outcome != entity.CommitOutcomeCommitted {
						return apperr.ErrFailedPrecondition
					}
					return err
				})
				fan := nextFan(t, db)
				run(&other, func() error { _, err := checkouts.GetOrCreateHeld(ctx, f.ID, firstCome, fan, 1, nil); return err })
			}
			run(&other, func() error { return stocks.Delete(ctx, extra.ID) })
			run(&other, func() error {
				if _, err := series.CancelEvents(ctx, seriesID, []string{f.EventID}, time.Now()); err != nil {
					return err
				}
				return entries.EndEnteredByEvent(ctx, f.EventID)
			})
			run(&removed, func() error { return concerts.Delete(ctx, f.EventID) })
			close(start)
			wg.Wait()

			var left int
			require.NoError(t, db.Pool.QueryRow(ctx, `
				SELECT count(*) FROM lottery_entries le JOIN orders o ON o.id = le.order_id
				JOIN ticket_stocks s ON s.id = o.ticket_stock_id JOIN events e ON e.id = s.event_id
				WHERE e.id = $1 AND e.publish_state = 'CANCELLED' AND le.state = 1`, f.EventID).Scan(&left))
			require.Zero(t, left, "an Entered entry of the CANCELLED event is left")
		}
		t.Logf("%d rounds: %d entered, %d committed, %d refused, %d removed", rounds, entered, committed, refused, removed)
		assert.Positive(t, entered)
		assert.Positive(t, committed)
		assert.Positive(t, removed)
		assert.Positive(t, refused)
	})
}
