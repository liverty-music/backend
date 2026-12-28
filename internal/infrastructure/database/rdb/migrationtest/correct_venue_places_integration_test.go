package migrationtest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// correctPlacesPrevious is the last migration before
	// 20261228091947_correct_venue_places.sql.
	correctPlacesPrevious = "20261228064749"
	// correctPlacesVersion is 20261228091947_correct_venue_places.sql.
	correctPlacesVersion = "20261228091947"
)

// Rows the migration lists, with the place ids it compares and writes. The
// migration's other rows are absent here, which also checks that it skips rows
// that do not exist.
const (
	// Replaced.
	koriyama      = "01a2697b-810a-759f-b5b3-0b8794e60ee8"
	koriyamaWrong = "EjZGdWt1c2hpbWEgUHJlZmVjdHVyYWwgUmQgOSwgS29yaXlhbWEsIEZ1a3VzaGltYSwgSmFwYW4iLiosChQKEgkz-wplugcgYBEmtSntzyq98RIUChIJk6rAHJkNIGARyzbbcxSRTrI"
	koriyamaRight = "ChIJH-nQ-YZsIGARI5Q9COSqzYI"
	// Skipped: another Venue took its right place meanwhile.
	eastern      = "01a21dce-7589-7d46-99af-0256f12100eb"
	easternWrong = "ChIJV4FfHcU28YgR5xBP7BC8hGY"
	easternRight = "ChIJxfws_-sD9YgRrGnn8JpQUx8"
	// Removed.
	vienna      = "01a12522-26d2-7413-b2ec-a7dfdbe7060c"
	viennaWrong = "ChIJn8o2UZ4HbUcRRluiUYrlwv0"
	// Skipped: its place changed meanwhile.
	sofia = "01a12522-2358-7fe1-b19f-28ff7b7ecec0"
	// Merged without a shared concert.
	nagoyaHall      = "01a05c45-d4a4-7df0-a14d-21db926dcdb6"
	nagoyaHallWrong = "ChIJkWJj_Yp7A2ARDCbVxIL-Xg4"
	nagoyaKept      = "019e3432-a719-7003-b98c-769452aeed4c"
	// Merged with a shared concert.
	terminal5      = "01a10f24-d4d4-70f2-9f97-5e98f76e7d56"
	terminal5Wrong = "ChIJnxdugVhmwokR2jclWTQno-w"
	terminal5Kept  = "01a05c3a-8f08-7302-87e1-ba8c64955e54"
	terminal5Drop  = "01a10f24-d4da-753e-9f4a-87be0c61828c"
	terminal5Keep  = "01a05c3a-8f0d-76c2-b1d7-f06b62dd9995"
	// A merge with a ConcertCandidate.
	windCreek          = "01a27e18-3825-7d00-bb13-f2112c093c6c"
	windCreekWrong     = "ChIJsa80DDo-xIkRRFk7fKkYQT4"
	windCreekKept      = "01a19677-20b7-7526-b1de-ea0ee682e983"
	windCreekCandidate = "01a27e18-385a-7e4a-9358-1abea2049df3"
	// The Event that moves.
	houstonHouse = "01a21dce-733c-7456-8099-bac034cc826c"
	dallasHouse  = "01a05c5c-6c94-7394-9e44-412650e79b7c"
	dallasEvent  = "01a21dce-8134-75d7-8cc2-9375cf51b612"
)

// TestMigration_CorrectVenuePlaces loads Venues, Events and a ConcertCandidate
// as production holds them, applies 20261228091947_correct_venue_places.sql,
// and checks the places replaced and removed, the Venues merged, the Event
// moved, the ConcertCandidate corrected, the rows skipped and the backup.
func TestMigration_CorrectVenuePlaces(t *testing.T) {
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx, correctPlacesPrevious)

	mustExec := func(sql string, args ...any) {
		t.Helper()
		_, err := conn.Exec(ctx, sql, args...)
		require.NoError(t, err, sql)
	}
	var (
		artist, guest = id(1), id(2)
		fan           = id(3)
		series        = id(4)
		taken         = id(5) // holds The Eastern's right place
	)
	// The venues' areas are reference data a scratch database does not hold.
	mustExec(`SET session_replication_role = replica`)
	venue := func(venueID, listed, area string, place any) {
		t.Helper()
		mustExec(`INSERT INTO venues (id, name, listed_venue_name, admin_area, time_zone, google_place_id, latitude, longitude, coordinates_fetch_time)
			VALUES ($1, $2, $2, $3, 'Asia/Tokyo', $4, 1.5, 2.5, NOW())`, venueID, listed, area, place)
	}
	venue(koriyama, "郡山#9", "JP-07", koriyamaWrong)
	venue(eastern, "The Eastern", "US-GA", easternWrong)
	venue(taken, "Eastern Atlanta", "US-GA", easternRight)
	venue(vienna, "Vienna, Austria", "AT-9", viennaWrong)
	venue(sofia, "Sofia, Bulgaria", "BG-22", "place-sofia-arena")
	venue(nagoyaHall, "クロコくんホール(旧日本ガイシホール)", "JP-23", nagoyaHallWrong)
	venue(nagoyaKept, "日本ガイシホール", "JP-23", "place-gaishi-hall")
	venue(terminal5, "Terminal 5", "US-NY", terminal5Wrong)
	venue(terminal5Kept, "Terminal 5 (+ SPECIAL GUEST) New York, NY", "US-NY", "place-terminal-5")
	venue(windCreek, "Wind Creek Bethlehem", "US-PA", windCreekWrong)
	venue(windCreekKept, "Wind Creek Event Center", "US-PA", "place-wind-creek")
	venue(houstonHouse, "House of Blues", "US-TX", "place-houston")
	venue(dallasHouse, "The Cambridge Room at House Of Blues", "US-TX", "place-dallas")

	for n, a := range []string{artist, guest} {
		mustExec(`INSERT INTO artists (id, name, mbid) VALUES ($1, 'Band', $2)`, a, id(100+n))
	}
	mustExec(`INSERT INTO users (id, provider_user_id, email, name, preferred_language) VALUES ($1, 'fan', 'fan@example.com', 'Fan', 'ja')`, fan)
	mustExec(`INSERT INTO series (id, title, type) VALUES ($1, 'Tour', 'TOUR')`, series)
	event := func(eventID, venueID, date, listed, artistID string) {
		t.Helper()
		mustExec(`INSERT INTO events (id, series_id, venue_id, listed_venue_name, local_event_date) VALUES ($1, $2, $3, $4, $5)`,
			eventID, series, venueID, listed, date)
		mustExec(`INSERT INTO concerts (event_id) VALUES ($1)`, eventID)
		mustExec(`INSERT INTO concert_artists (event_id, artist_id) VALUES ($1, $2)`, eventID, artistID)
	}
	nagoyaEvent, otherNagoyaEvent := id(10), id(11)
	event(nagoyaEvent, nagoyaHall, "2027-02-01", "クロコくんホール", artist)
	event(otherNagoyaEvent, nagoyaKept, "2027-02-02", "日本ガイシホール", artist)
	// One concert at both Terminal 5 Venues; a fan tracks the newer Event.
	event(terminal5Keep, terminal5Kept, "2026-10-17", "Terminal 5 (+ SPECIAL GUEST) New York, NY", artist)
	event(terminal5Drop, terminal5, "2026-10-17", "Terminal 5", guest)
	mustExec(`INSERT INTO ticket_journeys (user_id, event_id, status) VALUES ($1, $2, 2)`, fan, terminal5Drop)
	event(dallasEvent, houstonHouse, "2027-03-24", "House of Blues", artist)
	mustExec(`INSERT INTO concert_candidates (id, artist_id, series_id, title, local_date, listed_venue_name, admin_area, resolved_place_id, time_zone)
		VALUES ($1, $2, $3, 'Tour', '2027-01-16', 'Wind Creek Bethlehem', 'US-PA', $4, 'America/New_York')`,
		windCreekCandidate, artist, series, windCreekWrong)

	mustExec(`SET session_replication_role = origin`)
	apply(correctPlacesVersion)

	type place struct {
		id          *string
		coordinates bool
	}
	placeOf := func(venueID string) place {
		t.Helper()
		var p place
		require.NoError(t, conn.QueryRow(ctx, `SELECT google_place_id, latitude IS NOT NULL OR longitude IS NOT NULL OR coordinates_fetch_time IS NOT NULL FROM venues WHERE id = $1`, venueID).
			Scan(&p.id, &p.coordinates))
		return p
	}
	str := func(s string) *string { return &s }
	assert.Equal(t, place{id: str(koriyamaRight)}, placeOf(koriyama), "the place is replaced and its coordinates removed")
	assert.Equal(t, place{}, placeOf(vienna), "the place and the coordinates are removed")
	assert.Equal(t, place{id: str(easternWrong), coordinates: true}, placeOf(eastern), "skipped: another Venue holds the right place")
	assert.Equal(t, place{id: str("place-sofia-arena"), coordinates: true}, placeOf(sofia), "skipped: its place changed since")
	assert.Equal(t, place{id: str("place-gaishi-hall"), coordinates: true}, placeOf(nagoyaKept), "a surviving Venue keeps its place")

	venueOf := func(eventID string) string {
		t.Helper()
		var v string
		require.NoError(t, conn.QueryRow(ctx, `SELECT venue_id::text FROM events WHERE id = $1`, eventID).Scan(&v))
		return v
	}
	var deletedLeft int
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM venues WHERE id IN ($1, $2, $3)`, nagoyaHall, terminal5, windCreek).Scan(&deletedLeft))
	assert.Zero(t, deletedLeft, "the merged Venues are deleted")
	assert.Equal(t, nagoyaKept, venueOf(nagoyaEvent))
	assert.Equal(t, nagoyaKept, venueOf(otherNagoyaEvent))
	others := func(venueID string) []string {
		t.Helper()
		var names []string
		require.NoError(t, conn.QueryRow(ctx, `SELECT other_listed_venue_names FROM venues WHERE id = $1`, venueID).Scan(&names))
		return names
	}
	assert.Equal(t, []string{"クロコくんホール(旧日本ガイシホール)"}, others(nagoyaKept))
	assert.Equal(t, []string{"Terminal 5"}, others(terminal5Kept))

	// The shared concert is one Event: the older one, with both performers and
	// the fan's journey.
	var events, performers, journeys int
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM events WHERE venue_id = $1`, terminal5Kept).Scan(&events))
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM concert_artists WHERE event_id = $1`, terminal5Keep).Scan(&performers))
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM ticket_journeys WHERE user_id = $1 AND event_id = $2`, fan, terminal5Keep).Scan(&journeys))
	assert.Equal(t, 1, events)
	assert.Equal(t, 2, performers)
	assert.Equal(t, 1, journeys)
	var listed []string
	require.NoError(t, conn.QueryRow(ctx, `SELECT other_listed_venue_names FROM events WHERE id = $1`, terminal5Keep).Scan(&listed))
	assert.Equal(t, []string{"Terminal 5"}, listed)

	assert.Equal(t, dallasHouse, venueOf(dallasEvent))
	assert.Equal(t, place{id: str("place-houston"), coordinates: true}, placeOf(houstonHouse))

	var candidatePlace string
	require.NoError(t, conn.QueryRow(ctx, `SELECT resolved_place_id FROM concert_candidates WHERE id = $1`, windCreekCandidate).Scan(&candidatePlace))
	assert.Equal(t, "place-wind-creek", candidatePlace)

	// The backup holds every changed or deleted row, and no coordinates.
	rows, err := conn.Query(ctx, `SELECT entity, count(*) FROM _correct_venue_places_backup GROUP BY entity`)
	require.NoError(t, err)
	backup := map[string]int{}
	for rows.Next() {
		var (
			entity string
			n      int
		)
		require.NoError(t, rows.Scan(&entity, &n))
		backup[entity] = n
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, map[string]int{
		// 郡山#9, Vienna and the three surviving Venues.
		"venues changed":             5,
		"venues deleted":             3,
		"events changed":             1,
		"events deleted":             1,
		"events moved":               2, // the Nagoya Event and the Dallas Event
		"concert_artists changed":    1,
		"concert_artists deleted":    1,
		"ticket_journeys deleted":    1,
		"concert_candidates changed": 1,
	}, backup)
	var withCoordinates int
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM _correct_venue_places_backup
		WHERE row_data ?| ARRAY['latitude', 'longitude', 'coordinates_fetch_time']`).Scan(&withCoordinates))
	assert.Zero(t, withCoordinates)

	var sharedNames int
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM (
		SELECT v.admin_area, n FROM venues v, unnest(v.listed_venue_name || v.other_listed_venue_names) AS n
		GROUP BY v.admin_area, n HAVING count(DISTINCT v.id) > 1
	) AS shared`).Scan(&sharedNames))
	assert.Zero(t, sharedNames, "no listed name belongs to two Venues of one admin area")
}

// TestMigration_CorrectVenuePlacesConcurrentWriter applies the migration while
// a transaction is under way that locks a ConcertCandidate and then its Series,
// as an approval does, and then stores an Event of a concert the surviving
// Venue already has at a Venue about to be merged, with a fan's ticket journey
// for it. The migration lets the transaction finish without deadlocking it, and
// the journey moves to the kept Event.
func TestMigration_CorrectVenuePlacesConcurrentWriter(t *testing.T) {
	ctx := context.Background()
	conn, _ := setupScratchDatabase(t, ctx, correctPlacesPrevious)

	mustExec := func(sql string, args ...any) {
		t.Helper()
		_, err := conn.Exec(ctx, sql, args...)
		require.NoError(t, err, sql)
	}
	series, fan, kept, late := id(1), id(2), id(10), id(11)
	artist, candidate := id(3), id(4)
	mustExec(`SET session_replication_role = replica`)
	mustExec(`INSERT INTO venues (id, name, listed_venue_name, admin_area, time_zone, google_place_id)
		VALUES ($1, 'Hall', 'Hall', 'JP-23', 'Asia/Tokyo', $2), ($3, 'Kept', 'Kept', 'JP-23', 'Asia/Tokyo', 'place-kept')`,
		nagoyaHall, nagoyaHallWrong, nagoyaKept)
	mustExec(`INSERT INTO users (id, provider_user_id, email, name, preferred_language) VALUES ($1, 'fan', 'fan@example.com', 'Fan', 'ja')`, fan)
	mustExec(`INSERT INTO series (id, title, type) VALUES ($1, 'Tour', 'TOUR')`, series)
	mustExec(`INSERT INTO events (id, series_id, venue_id, local_event_date) VALUES ($1, $2, $3, '2027-02-01')`, kept, series, nagoyaKept)
	mustExec(`INSERT INTO artists (id, name, mbid) VALUES ($1, 'Band', $2)`, artist, id(100))
	mustExec(`INSERT INTO concert_candidates (id, artist_id, series_id, title, local_date, listed_venue_name)
		VALUES ($1, $2, $3, 'Tour', '2027-03-01', 'Somewhere')`, candidate, artist, series)
	mustExec(`SET session_replication_role = origin`)

	writer, err := pgx.ConnectConfig(ctx, conn.Config().Copy())
	require.NoError(t, err)
	defer func() { assert.NoError(t, writer.Close(ctx)) }()
	tx, err := writer.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `SELECT 1 FROM concert_candidates WHERE id = $1 FOR UPDATE`, candidate)
	require.NoError(t, err)

	applied := startMigration(t, ctx, conn, correctPlacesVersion)
	waitForWaitingSession(t, ctx, conn, applied)

	_, err = tx.Exec(ctx, `SELECT 1 FROM series WHERE id = $1 FOR UPDATE`, series)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `INSERT INTO events (id, series_id, venue_id, local_event_date) VALUES ($1, $2, $3, '2027-02-01')`, late, series, nagoyaHall)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `INSERT INTO ticket_journeys (user_id, event_id, status) VALUES ($1, $2, 1)`, fan, late)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	require.NoError(t, <-applied)

	var events, journeys int
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM events WHERE venue_id = $1`, nagoyaKept).Scan(&events))
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM ticket_journeys WHERE user_id = $1 AND event_id = $2`, fan, kept).Scan(&journeys))
	assert.Equal(t, 1, events, "the two are one concert")
	assert.Equal(t, 1, journeys)
}

// TestMigration_CorrectVenuePlacesWaitsForWriters applies the migration while
// a transaction holds a row of one table that the migration does not change,
// for each table it locks: the migration waits for the transaction.
func TestMigration_CorrectVenuePlacesWaitsForWriters(t *testing.T) {
	ctx := context.Background()
	artist, series, venueID, event, fan, candidate := id(1), id(2), id(3), id(4), id(5), id(6)

	for table, lock := range map[string]struct{ query, id string }{
		"series":             {`SELECT 1 FROM series WHERE id = $1 FOR UPDATE`, series},
		"ticket_journeys":    {`SELECT 1 FROM ticket_journeys WHERE user_id = $1 FOR UPDATE`, fan},
		"events":             {`SELECT 1 FROM events WHERE id = $1 FOR UPDATE`, event},
		"venues":             {`SELECT 1 FROM venues WHERE id = $1 FOR UPDATE`, venueID},
		"concert_candidates": {`SELECT 1 FROM concert_candidates WHERE id = $1 FOR UPDATE`, candidate},
	} {
		t.Run(table, func(t *testing.T) {
			conn, _ := setupScratchDatabase(t, ctx, correctPlacesPrevious)
			mustExec := func(sql string, args ...any) {
				t.Helper()
				_, err := conn.Exec(ctx, sql, args...)
				require.NoError(t, err, sql)
			}
			mustExec(`SET session_replication_role = replica`)
			mustExec(`INSERT INTO artists (id, name, mbid) VALUES ($1, 'Band', $2)`, artist, id(100))
			mustExec(`INSERT INTO users (id, provider_user_id, email, name, preferred_language) VALUES ($1, 'fan', 'fan@example.com', 'Fan', 'ja')`, fan)
			mustExec(`INSERT INTO series (id, title, type) VALUES ($1, 'Tour', 'TOUR')`, series)
			mustExec(`INSERT INTO venues (id, name, admin_area, time_zone) VALUES ($1, 'Hall', 'JP-13', 'Asia/Tokyo')`, venueID)
			mustExec(`INSERT INTO events (id, series_id, venue_id, local_event_date) VALUES ($1, $2, $3, '2027-02-01')`, event, series, venueID)
			mustExec(`INSERT INTO ticket_journeys (user_id, event_id, status) VALUES ($1, $2, 1)`, fan, event)
			mustExec(`INSERT INTO concert_candidates (id, artist_id, series_id, title, local_date, listed_venue_name)
				VALUES ($1, $2, $3, 'Tour', '2027-03-01', 'Somewhere')`, candidate, artist, series)
			mustExec(`SET session_replication_role = origin`)

			writer, err := pgx.ConnectConfig(ctx, conn.Config().Copy())
			require.NoError(t, err)
			defer func() { assert.NoError(t, writer.Close(ctx)) }()
			tx, err := writer.Begin(ctx)
			require.NoError(t, err)
			_, err = tx.Exec(ctx, lock.query, lock.id)
			require.NoError(t, err)

			applied := startMigration(t, ctx, conn, correctPlacesVersion)
			waitForWaitingSession(t, ctx, conn, applied)
			select {
			case err := <-applied:
				require.Fail(t, "the migration did not wait for the writer", "it ended with: %v", err)
			case <-time.After(time.Second):
			}
			require.NoError(t, tx.Commit(ctx))
			require.NoError(t, <-applied)
		})
	}
}

// waitForWaitingSession returns once a session of conn's database waits for a
// lock, or sleeps before it tries its locks again. It fails the test when the
// migration whose result applied receives ends before that. It has no time
// limit of its own: atlas and the migration give up on a lock by themselves.
func waitForWaitingSession(t *testing.T, ctx context.Context, conn *pgx.Conn, applied <-chan error) {
	t.Helper()
	for {
		var n int
		require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND (wait_event_type = 'Lock' OR wait_event = 'PgSleep')`).Scan(&n))
		if n > 0 {
			return
		}
		select {
		case err := <-applied:
			require.Fail(t, "the migration ended without waiting", "it ended with: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
}
