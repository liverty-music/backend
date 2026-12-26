package rdb_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
)

// Discovery, the Organizer's save and publish, an admin's merge, TicketStock
// changes, a cancellation and a removal all reach the same Events at once. None
// of them may deadlock with another or leave a second Event for one
// performance; an operation that loses is refused or asked to try again.
func TestEventWriters_AtOnce(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	f := newAuthoredFixture(t, db)
	concerts := rdb.NewConcertRepository(db, testAnnouncer)
	organizers := rdb.NewOrganizerRepository(db, testAnnouncer)
	stocks := rdb.NewTicketStockRepository(db)
	seatTypes := rdb.NewSeatTypeRepository(db)

	var mu sync.Mutex
	succeeded := map[string]int{}
	const rounds = 72
	for round := range rounds {
		date := authoredFirstDate.AddDate(0, 0, round)
		f.orgID = seedOrganizer(t, db)
		discovered, _ := f.discovered(date, hourAt(18))
		other, _ := f.discovered(date, hourAt(13))
		own := f.newSeries()
		require.NoError(t, f.repo.CreateDraft(f.ctx, own, []*entity.Event{f.date(own.ID, date, hourAt(15), "")}, []string{f.artistID}))
		series, events := f.edit(own.ID)
		former := events[0].ID
		events[0].NamedEventID = discovered
		events[0].StartTime = hourAt(18)
		seatType, err := seatTypes.Create(f.ctx, entity.NewSeatType(own.ID, "S", 3000))
		require.NoError(t, err)
		foundSeries := entity.NewID()
		f.exec(`INSERT INTO series (id, title, type) VALUES ($1, 'Found Again', 'TOUR')`, foundSeries)

		// Half the rounds start with the discovered event already named, and
		// some of those with it published, so that each operation also meets
		// the states the others would have to reach first.
		former, named := former, discovered
		if round%2 == 0 {
			require.NoError(t, f.repo.Update(f.ctx, series, events, []string{f.artistID}))
			series, events = f.edit(own.ID)
			former = discovered
			if round%4 == 0 {
				_, err := f.repo.PublishEvents(f.ctx, own.ID, []string{discovered}, nil)
				require.NoError(t, err)
				series, events = f.edit(own.ID)
			}
		}

		ops := map[string]func() error{
			"discovery": func() error {
				_, err := concerts.Create(f.ctx, concertAt(foundSeries, f.venueID, hourAt(18), f.artistID))
				return err
			},
			"save": func() error { return f.repo.Update(f.ctx, series, events, []string{f.artistID}) },
			"publish": func() error {
				_, err := f.repo.PublishEvents(f.ctx, own.ID, []string{named}, nil)
				return err
			},
			"merge": func() error { return concerts.Merge(f.ctx, other, discovered) },
			"stock": func() error {
				stock := &entity.TicketStock{ID: entity.TicketStockID(entity.NewID()), EventID: former, SeatTypeID: seatType.ID, Quantity: 10}
				if _, err := stocks.Create(f.ctx, stock); err != nil {
					return err
				}
				return stocks.Delete(f.ctx, stock.ID)
			},
		}
		// Each round ends the Event in another way.
		switch round % 3 {
		case 0:
			ops["cancel"] = func() error {
				_, err := f.repo.CancelEvents(f.ctx, own.ID, []string{discovered}, time.Now())
				return err
			}
		case 1:
			ops["delete"] = func() error { return concerts.Delete(f.ctx, discovered) }
		case 2:
			f.exec(`UPDATE organizers SET status = $2 WHERE id = $1`, f.orgID, int16(entity.OrganizerStatusDeactivated))
			orgID := f.orgID
			ops["remove series"] = func() error { return organizers.RemoveSeries(f.ctx, orgID) }
		}

		var wg sync.WaitGroup
		start := make(chan struct{})
		for name, op := range ops {
			wg.Go(func() {
				<-start
				// Spread the starts, so that each operation also finds the
				// others half way.
				time.Sleep(time.Duration(round%7) * time.Duration(len(name)%5) * 100 * time.Microsecond)
				err := op()
				mu.Lock()
				defer mu.Unlock()
				if err == nil {
					succeeded[name]++
					return
				}
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) {
					assert.NotEqual(t, "40P01", pgErr.Code, "round %d, %s deadlocked: %v", round, name, err)
				}
				var appErr *apperr.AppErr
				if assert.ErrorAs(t, err, &appErr, "round %d, %s", round, name) {
					assert.NotContains(t, []codes.Code{codes.Internal, codes.Unknown}, appErr.Code, "round %d, %s: %v", round, name, err)
				}
			})
		}
		close(start)
		wg.Wait()

		var twice int
		require.NoError(t, db.Pool.QueryRow(f.ctx, `
			SELECT count(*) FROM (
				SELECT COALESCE(local_start_time, draft_local_start_time) FROM events
				WHERE venue_id = $1 AND local_event_date = $2
				GROUP BY 1 HAVING count(*) > 1) AS doubled`, f.venueID, date).Scan(&twice))
		require.Zero(t, twice, "round %d: two events of one performance", round)
	}
	t.Logf("succeeded of %d rounds: %v", rounds, succeeded)
	for _, name := range []string{"save", "publish", "merge", "stock", "cancel", "delete", "remove series"} {
		assert.NotZero(t, succeeded[name], "%s never got through", name)
	}
}
