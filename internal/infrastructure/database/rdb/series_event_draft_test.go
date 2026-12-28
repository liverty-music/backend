package rdb_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"uuid"
)

// draftStart reads the EventDraft's start time and the event's own, HH:MM or
// "" when unknown.
func (f *authoredFixture) starts(eventID string) (draft, own string) {
	f.t.Helper()
	require.NoError(f.t, f.db.Pool.QueryRow(f.ctx, `
		SELECT COALESCE(to_char(draft_local_start_time, 'HH24:MI'), ''), COALESCE(to_char(local_start_time, 'HH24:MI'), '')
		FROM events WHERE id = $1`, eventID).Scan(&draft, &own))
	return draft, own
}

func (f *authoredFixture) eventCount() int {
	f.t.Helper()
	var n int
	require.NoError(f.t, f.db.Pool.QueryRow(f.ctx, `SELECT count(*) FROM events`).Scan(&n))
	return n
}

// saveDate saves one new date through CreateDraft or, for an existing series,
// Update, so both are held to the same rules.
type saveDate func(f *authoredFixture, date func(seriesID string) *entity.Event) error

var dateSaves = map[string]saveDate{
	"create-draft": func(f *authoredFixture, date func(string) *entity.Event) error {
		s := f.newSeries()
		return f.repo.CreateDraft(f.ctx, s, []*entity.Event{date(s.ID)}, []string{f.artistID})
	},
	"update": func(f *authoredFixture, date func(string) *entity.Event) error {
		own := f.newSeries()
		require.NoError(f.t, f.repo.CreateDraft(f.ctx, own, []*entity.Event{f.date(own.ID, authoredFirstDate.AddDate(0, 1, 0), nil, "")}, []string{f.artistID}))
		s, events := f.edit(own.ID)
		added := date(own.ID)
		added.ID = ""
		return f.repo.Update(f.ctx, s, append(events, added), []string{f.artistID})
	},
}

func TestSeriesRepository_DatesAndDiscoveredEvents(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	for behavior, save := range dateSaves {
		t.Run(behavior, func(t *testing.T) {
			t.Run("prepare the discovered event a date names", func(t *testing.T) {
				// @spec components/entity/series/create-draft "Discovered event prepared"
				// @spec components/entity/series/update "Discovered event prepared"
				// @spec components/entity/series "Discovered event being prepared"
				f := newAuthoredFixture(t, db)
				discovered, _ := f.discovered(authoredFirstDate, nil)

				require.NoError(t, save(f, func(id string) *entity.Event {
					return f.date(id, authoredFirstDate, hourAt(18), discovered)
				}))

				draft, own := f.starts(discovered)
				assert.Equal(t, "18:00", draft)
				assert.Empty(t, own, "fans' start time stays unknown")
				state, _ := f.state(discovered)
				assert.Equal(t, "DRAFT", state)
				assert.Equal(t, []string{f.artistID}, f.performers(discovered))
			})

			refused := []struct {
				name  string
				setup func(f *authoredFixture) func(string) *entity.Event
			}{
				{
					// @spec components/entity/series/create-draft "Event another Organizer prepares"
					// @spec components/entity/series/update "Event another Organizer prepares"
					name: "the named event is already prepared",
					setup: func(f *authoredFixture) func(string) *entity.Event {
						discovered, _ := f.discovered(authoredFirstDate, nil)
						f.prepare(discovered, authoredFirstDate, hourAt(18))
						return func(id string) *entity.Event { return f.date(id, authoredFirstDate, hourAt(13), discovered) }
					},
				},
				{
					// @spec components/entity/series/create-draft "Event of another day"
					// @spec components/entity/series/update "Event of another day"
					name: "the named event is on another day",
					setup: func(f *authoredFixture) func(string) *entity.Event {
						discovered, _ := f.discovered(authoredFirstDate.AddDate(0, 0, 3), nil)
						return func(id string) *entity.Event { return f.date(id, authoredFirstDate, hourAt(18), discovered) }
					},
				},
				{
					// @spec components/entity/series/create-draft "Discovered event not named"
					// @spec components/entity/series/update "Discovered event not named"
					name: "a discovered event in the way is not named",
					setup: func(f *authoredFixture) func(string) *entity.Event {
						f.discovered(authoredFirstDate, nil)
						return func(id string) *entity.Event { return f.date(id, authoredFirstDate, hourAt(18), "") }
					},
				},
				{
					// @spec components/entity/series/create-draft "Another Organizer prepares it"
					// @spec components/entity/series/update "Another Organizer prepares it"
					name: "another Organizer prepares the slot",
					setup: func(f *authoredFixture) func(string) *entity.Event {
						require.NoError(f.t, dateSaves["create-draft"](f, func(id string) *entity.Event {
							return f.date(id, authoredFirstDate, hourAt(18), "")
						}))
						return func(id string) *entity.Event { return f.date(id, authoredFirstDate, hourAt(18), "") }
					},
				},
			}
			for _, tt := range refused {
				t.Run("fail with FAILED_PRECONDITION and add nothing when "+tt.name, func(t *testing.T) {
					f := newAuthoredFixture(t, db)
					date := tt.setup(f)
					before := f.eventCount()
					var seriesBefore int
					require.NoError(t, db.Pool.QueryRow(f.ctx, `SELECT count(*) FROM series`).Scan(&seriesBefore))

					err := save(f, date)

					assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
					want := before
					if behavior == "update" {
						want++ // the series the update was made on
					}
					assert.Equal(t, want, f.eventCount())
				})
			}

			t.Run("store another show of the day beside a discovered event", func(t *testing.T) {
				// @spec components/entity/series/create-draft "Another show of the day"
				// @spec components/entity/series/update "Another show of the day"
				f := newAuthoredFixture(t, db)
				discovered, _ := f.discovered(authoredFirstDate, hourAt(13))

				require.NoError(t, save(f, func(id string) *entity.Event {
					return f.date(id, authoredFirstDate, hourAt(18), "")
				}))

				_, own := f.starts(discovered)
				assert.Equal(t, "13:00", own)
			})
		})
	}
}

func TestSeriesRepository_EventsBeingPrepared(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	t.Run("a date with ticket stocks turns out to be a discovered event", func(t *testing.T) {
		// @spec components/entity/series/update "Date with ticket stocks turns out to be a discovered event"
		f := newAuthoredFixture(t, db)
		own := f.newSeries()
		require.NoError(t, f.repo.CreateDraft(f.ctx, own, []*entity.Event{f.date(own.ID, authoredFirstDate, hourAt(13), "")}, []string{f.artistID}))
		seriesID := own.ID
		s, events := f.edit(seriesID)
		former := events[0].ID
		stock := seedStockForDraft(t, db, former)
		discovered, _ := f.discovered(authoredFirstDate, hourAt(18))
		events[0].NamedEventID = discovered
		events[0].StartTime = hourAt(18)

		require.NoError(t, f.repo.Update(f.ctx, s, events, []string{f.artistID}))

		_, after := f.edit(seriesID)
		require.Len(t, after, 1)
		assert.Equal(t, discovered, after[0].ID)
		var stockEvent string
		require.NoError(t, db.Pool.QueryRow(f.ctx, `SELECT event_id FROM ticket_stocks WHERE id = $1`, stock).Scan(&stockEvent))
		assert.Equal(t, discovered, stockEvent)
		_, ok := f.state(former)
		assert.False(t, ok, "the former event is gone")
	})

	t.Run("read a discovered event being prepared as DRAFT", func(t *testing.T) {
		// @spec components/entity/series/get-authored "Discovered event being prepared"
		f := newAuthoredFixture(t, db)
		discovered, _ := f.discovered(authoredFirstDate, nil)
		seriesID := f.prepare(discovered, authoredFirstDate, hourAt(18))

		_, concerts, err := f.repo.GetAuthored(f.ctx, seriesID)

		require.NoError(t, err)
		require.Len(t, concerts, 1)
		assert.True(t, concerts[0].HasPublishState(entity.PublishStateDraft))
		assert.Equal(t, *hourAt(18), *concerts[0].StartTime)
		assert.True(t, concerts[0].IsInCatalog())
		assert.Equal(t, []string{f.artistID}, concerts[0].ArtistIDs())
	})

	for name, drop := range map[string]func(f *authoredFixture, seriesID, eventID string){
		// @spec components/entity/series/update "Discovered event dropped from the series"
		"update without it": func(f *authoredFixture, seriesID, _ string) {
			s, _ := f.edit(seriesID)
			require.NoError(f.t, f.repo.Update(f.ctx, s, nil, []string{f.artistID}))
		},
		// @spec components/entity/series/cancel-events "Discovered event no longer prepared"
		"cancel it": func(f *authoredFixture, seriesID, eventID string) {
			got, err := f.repo.CancelEvents(f.ctx, seriesID, []string{eventID}, cancelAt)
			require.NoError(f.t, err)
			assert.Empty(f.t, got)
		},
	} {
		t.Run("keep what discovery found on "+name, func(t *testing.T) {
			f := newAuthoredFixture(t, db)
			discovered, fanID := f.discovered(authoredFirstDate, nil)
			seriesID := f.prepare(discovered, authoredFirstDate, hourAt(18))
			stock := seedStockForDraft(t, db, discovered)

			drop(f, seriesID, discovered)

			state, ok := f.state(discovered)
			require.True(t, ok, "fans still see it")
			assert.Empty(t, state)
			draft, own := f.starts(discovered)
			assert.Empty(t, draft)
			assert.Empty(t, own)
			var journeys, stocks int
			require.NoError(t, db.Pool.QueryRow(f.ctx, `SELECT count(*) FROM ticket_journeys WHERE user_id = $1 AND event_id = $2`, fanID, discovered).Scan(&journeys))
			require.NoError(t, db.Pool.QueryRow(f.ctx, `SELECT count(*) FROM ticket_stocks WHERE id = $1`, stock).Scan(&stocks))
			assert.Equal(t, 1, journeys)
			assert.Zero(t, stocks, "the ticket stock goes with the EventDraft")
		})
	}

	t.Run("fail with FAILED_PRECONDITION when the venue of a catalog draft changes", func(t *testing.T) {
		// @spec components/entity/series/update "Venue of a discovered event being prepared"
		// @spec components/entity/event "Venue of a discovered event being prepared"
		f := newAuthoredFixture(t, db)
		discovered, _ := f.discovered(authoredFirstDate, nil)
		seriesID := f.prepare(discovered, authoredFirstDate, hourAt(18))
		s, events := f.edit(seriesID)
		events[0].VenueID = seedVenue(t, db, "Elsewhere")

		err := f.repo.Update(f.ctx, s, events, []string{f.artistID})

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		_, after := f.edit(seriesID)
		assert.Equal(t, f.venueID, after[0].VenueID)
	})

	t.Run("move an event only the Organizer knows", func(t *testing.T) {
		// @spec components/entity/event "Venue of an event only the Organizer knows"
		f := newAuthoredFixture(t, db)
		seriesID, _ := f.series(entity.PublishStateDraft)
		s, events := f.edit(seriesID)
		elsewhere := seedVenue(t, db, "Elsewhere")
		events[0].VenueID = elsewhere
		events[0].LocalDate = authoredFirstDate.AddDate(0, 0, 3)

		require.NoError(t, f.repo.Update(f.ctx, s, events, []string{f.artistID}))

		_, after := f.edit(seriesID)
		assert.Equal(t, elsewhere, after[0].VenueID)
		assert.True(t, after[0].LocalDate.Equal(authoredFirstDate.AddDate(0, 0, 3)))
	})

	t.Run("let two dates of one day trade their start times", func(t *testing.T) {
		f := newAuthoredFixture(t, db)
		s := f.newSeries()
		require.NoError(t, f.repo.CreateDraft(f.ctx, s, []*entity.Event{
			f.date(s.ID, authoredFirstDate, hourAt(13), ""),
			f.date(s.ID, authoredFirstDate, hourAt(18), ""),
		}, []string{f.artistID}))
		s, events := f.edit(s.ID)
		events[0].StartTime, events[1].StartTime = hourAt(18), hourAt(13)

		require.NoError(t, f.repo.Update(f.ctx, s, events, []string{f.artistID}))

		first, _ := f.starts(events[0].ID)
		assert.Equal(t, "18:00", first)
	})

	t.Run("publish keeps the co-performer discovery found and drops the candidates", func(t *testing.T) {
		// @spec components/entity/event-draft "Co-performer found by discovery"
		// @spec components/entity/series/publish-events "Concert candidates of the series"
		f := newAuthoredFixture(t, db)
		discovered, _ := f.discovered(authoredFirstDate, nil)
		guest := seedArtist(t, db, "Found Act", uuid.NewV4().String())
		f.exec(`INSERT INTO concert_artists (event_id, artist_id) VALUES ($1, $2)`, discovered, guest)
		seriesID := f.prepare(discovered, authoredFirstDate, hourAt(18))

		_, err := f.repo.PublishEvents(f.ctx, seriesID, []string{discovered}, nil)

		require.NoError(t, err)
		assert.ElementsMatch(t, []string{f.artistID, guest}, f.performers(discovered))
		_, own := f.starts(discovered)
		assert.Equal(t, "18:00", own)
		var candidates int
		require.NoError(t, db.Pool.QueryRow(f.ctx, `SELECT count(*) FROM concert_candidates WHERE series_id = $1`, seriesID).Scan(&candidates))
		assert.Zero(t, candidates)
	})

	t.Run("publish an event only the Organizer knew and return its id", func(t *testing.T) {
		// @spec components/entity/series/publish-events "Event only the Organizer knew"
		f := newAuthoredFixture(t, db)
		seriesID, ids := f.series(entity.PublishStateDraft)

		got, err := f.repo.PublishEvents(f.ctx, seriesID, ids, nil)

		require.NoError(t, err)
		assert.Equal(t, ids, got)
		assert.Equal(t, []string{f.artistID}, f.performers(ids[0]))
	})

	// The organizer console runs these writes under its own database role.
	t.Run("an organizer-console-api role can prepare, merge, publish and discard", func(t *testing.T) {
		f := newAuthoredFixture(t, db)
		found, _ := f.discovered(authoredFirstDate, nil)
		other, _ := f.discovered(authoredFirstDate.AddDate(0, 0, 1), nil)
		repo := rdb.NewSeriesRepository(connectAsOrganizerRole(t, db), testAnnouncer)
		s := f.newSeries()

		require.NoError(t, repo.CreateDraft(f.ctx, s, []*entity.Event{
			f.date(s.ID, authoredFirstDate, hourAt(18), found),
			f.date(s.ID, authoredFirstDate.AddDate(0, 0, 5), hourAt(18), ""),
		}, []string{f.artistID}))
		s, concerts, err := repo.GetAuthored(f.ctx, s.ID)
		require.NoError(t, err)
		events := entity.EventsOf(concerts)
		seedStockForDraft(t, db, events[1].ID)
		events[1].LocalDate = authoredFirstDate.AddDate(0, 0, 1)
		events[1].NamedEventID = other
		require.NoError(t, repo.Update(f.ctx, s, events, []string{f.artistID}))
		_, err = repo.PublishEvents(f.ctx, s.ID, []string{found}, nil)
		require.NoError(t, err)
		_, err = repo.CancelEvents(f.ctx, s.ID, []string{found, other}, cancelAt)
		require.NoError(t, err)
	})
}

// seedStockForDraft stocks an event being prepared with a seat type of the
// EventDraft's series, and returns the stock's id.
func seedStockForDraft(t *testing.T, db *rdb.Database, eventID string) string {
	t.Helper()
	ctx := context.Background()
	var seriesID string
	require.NoError(t, db.Pool.QueryRow(ctx, `SELECT draft_series_id FROM events WHERE id = $1`, eventID).Scan(&seriesID))
	seatType := entity.NewSeatType(seriesID, "S席 "+entity.NewID(), 3000)
	_, err := db.Pool.Exec(ctx, `INSERT INTO seat_types (id, series_id, name, price) VALUES ($1, $2, $3, $4)`,
		string(seatType.ID), seriesID, seatType.Name, seatType.Price)
	require.NoError(t, err)
	stockID := entity.NewID()
	_, err = db.Pool.Exec(ctx, `INSERT INTO ticket_stocks (id, event_id, seat_type_id, quantity) VALUES ($1, $2, $3, 100)`,
		stockID, eventID, string(seatType.ID))
	require.NoError(t, err)
	return stockID
}

// connectAsOrganizerRole returns a connection to the test database as a new
// user that is a member of organizer_console_api, the role organizer-console-api
// runs as.
func connectAsOrganizerRole(t *testing.T, db *rdb.Database) *rdb.Database {
	t.Helper()
	ctx := context.Background()
	name := "organizer-console-api@draft-test-" + uuid.NewV7().String()[24:] + ".iam"
	role := pgx.Identifier{name}.Sanitize()
	testutil.LockMigrations(t)
	exec := func(query string) {
		t.Helper()
		_, err := db.Pool.Exec(ctx, query)
		require.NoError(t, err, query)
	}
	exec("CREATE ROLE " + role + " LOGIN IN ROLE organizer_console_api")
	t.Cleanup(func() { exec("DROP ROLE " + role) })

	logger, err := logging.New()
	require.NoError(t, err)
	roleDB, err := rdb.New(ctx, config.DatabaseConfig{
		Host: "localhost", Port: testutil.DatabasePort(), Name: databaseOf(t, db).Name, User: name,
		SSLMode: "disable", Schema: "app", MaxOpenConns: 4, MaxIdleConns: 1,
		ConnMaxLifetime: 1800, MaxConnIdleTime: 600, HealthCheckPeriod: 60,
	}, true, logger)
	require.NoError(t, err)
	// Closed before the role is dropped: cleanups run last first.
	t.Cleanup(func() { _ = roleDB.Close() })
	return roleDB
}

// A purchase locks a TicketStock and then its Event. A save that moves a
// PUBLISHED event onto a discovered one takes them in the same order, so the
// two never deadlock.
func TestSeriesRepository_Update_WaitsForAPurchaseWithoutADeadlock(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	f := newAuthoredFixture(t, db)
	seriesID, ids := f.series(entity.PublishStatePublished)
	f.exec(`UPDATE events SET local_start_time = '13:00' WHERE series_id = $1`, seriesID)
	stock := seedStockForEvent(t, db, ids[0], entity.TicketSaleMethodFirstCome, 10, 4)
	discovered, _ := f.discovered(authoredFirstDate, hourAt(18))
	s, events := f.edit(seriesID)
	events[0].StartTime = hourAt(18)
	events[0].NamedEventID = discovered

	purchase, err := db.Pool.Begin(f.ctx)
	require.NoError(t, err)
	defer func() { _ = purchase.Rollback(f.ctx) }()
	var pid int32
	require.NoError(t, purchase.QueryRow(f.ctx, `SELECT pg_backend_pid()`).Scan(&pid))
	_, err = purchase.Exec(f.ctx, `SELECT 1 FROM ticket_stocks WHERE id = $1 FOR UPDATE`, string(stock.ID))
	require.NoError(t, err)

	saved := make(chan error, 1)
	go func() { saved <- f.repo.Update(f.ctx, s, events, []string{f.artistID}) }()
	testutil.Eventually(t, backendBlocking(t, db, uint32(pid)), 10*time.Second, 20*time.Millisecond, "the save waits for the purchase")

	_, err = purchase.Exec(f.ctx, `SELECT 1 FROM events WHERE id = $1 FOR SHARE`, ids[0])
	require.NoError(t, err, "the purchase reads its event")
	require.NoError(t, purchase.Commit(f.ctx))
	require.NoError(t, <-saved)
}

// Two Organizers who confirm the same discovered concert at the same time:
// one gets it, and the other is told that the date cannot be saved.
func TestSeriesRepository_CreateDraft_NamesOneEventAtOnce(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	f := newAuthoredFixture(t, db)

	for range 5 {
		discovered, _ := f.discovered(authoredFirstDate, nil)
		errs := make(chan error, 2)
		for range 2 {
			s := f.newSeries()
			date := f.date(s.ID, authoredFirstDate, hourAt(18), discovered)
			go func() {
				errs <- f.repo.CreateDraft(f.ctx, s, []*entity.Event{date}, []string{f.artistID})
			}()
		}
		first, second := <-errs, <-errs
		if first != nil {
			first, second = second, first
		}
		require.NoError(t, first)
		require.Error(t, second)
		assert.True(t, errors.Is(second, apperr.ErrFailedPrecondition) || errors.Is(second, apperr.ErrUnavailable), second.Error())
		f.exec(`DELETE FROM concert_artists WHERE event_id = $1`, discovered)
		f.exec(`DELETE FROM event_draft_artists WHERE event_id = $1`, discovered)
		f.exec(`DELETE FROM ticket_journeys WHERE event_id = $1`, discovered)
		f.exec(`DELETE FROM concerts WHERE event_id = $1`, discovered)
		f.exec(`DELETE FROM events WHERE id = $1`, discovered)
	}
}
