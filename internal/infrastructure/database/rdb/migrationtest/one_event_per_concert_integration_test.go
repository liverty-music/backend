package migrationtest

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// oneEventPrevious is the last migration before
	// 20261227100000_one_event_per_concert.sql.
	oneEventPrevious = "20261227090000"
	// oneEventVersion is 20261227100000_one_event_per_concert.sql.
	oneEventVersion = "20261227100000"
	// twoVenuePrevious is the last migration before
	// 20261227110000_merge_two_venue_duplicates.sql, which is twoVenueVersion.
	twoVenuePrevious = "20261227100000"
	twoVenueVersion  = "20261227110000"
)

// Ids the migration lists: a pair with an unknown start time and one with two
// known start times. The migration's other ids are absent here, which also
// checks that it skips rows that no longer exist.
const (
	unknownSource = "01a05c5e-1856-77fb-8953-1b32fc8501e5"
	unknownTarget = "01a06bac-1096-781c-b238-f39d077e653c"
	wrongSource   = "01a10f44-5a42-7f3e-bab5-9035cbc3005f"
	wrongTarget   = "01a05c68-0b87-7e4d-81ad-369b1eed3d93"
	// Here only the source knows the start time.
	timedSource = "01a05c43-82b6-76a3-9ccb-8f4eaae927b2"
	timedTarget = "01a06bac-1370-7f02-861d-7a9a7563d778"
)

// TestMigration_OneEventPerConcert loads two duplicate pairs with fans' ticket
// journeys, applies 20261227100000_one_event_per_concert.sql, and checks one
// event per concert with both performers and every journey, and that the
// database refuses a second event for one performance.
func TestMigration_OneEventPerConcert(t *testing.T) {
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx, oneEventPrevious)

	var (
		venue = id(1)
		hall  = id(2)
		host  = id(3)
		guest = id(4)
		both  = id(5) // tracks both events of the first pair
		one   = id(6) // tracks only its source
	)
	mustExec := func(sql string, args ...any) {
		t.Helper()
		_, err := conn.Exec(ctx, sql, args...)
		require.NoError(t, err, sql)
	}
	// The venues' areas are reference data a scratch database does not hold.
	mustExec(`SET session_replication_role = replica`)
	mustExec(`INSERT INTO venues (id, name, admin_area, admin_area_first_level, time_zone)
		VALUES ($1, 'Zepp', 'JP-01', TRUE, 'Asia/Tokyo'), ($2, 'Ecopa', 'JP-22', TRUE, 'Asia/Tokyo')`, venue, hall)
	for n, a := range []string{host, guest} {
		mustExec(`INSERT INTO artists (id, name, mbid) VALUES ($1, 'Band', $2)`, a, id(100+n))
	}
	for n, u := range []string{both, one} {
		mustExec(`INSERT INTO users (id, provider_user_id, email, name, preferred_language)
			VALUES ($1, $2, $3, 'Fan', 'ja')`, u, id(200+n), u+"@example.com")
	}
	seriesCount := 0
	event := func(eventID, venueID, date string, start *string, listed, artistID string) {
		t.Helper()
		seriesCount++
		series := id(1000 + seriesCount)
		mustExec(`INSERT INTO series (id, title, type) VALUES ($1, 'Tour', 'TOUR')`, series)
		mustExec(`INSERT INTO events (id, series_id, venue_id, listed_venue_name, local_event_date, local_start_time)
			VALUES ($1, $2, $3, $4, $5, $6::time)`, eventID, series, venueID, listed, date, start)
		mustExec(`INSERT INTO concerts (event_id) VALUES ($1)`, eventID)
		mustExec(`INSERT INTO concert_artists (event_id, artist_id) VALUES ($1, $2)`, eventID, artistID)
	}
	at17, at18, at19 := "17:00", "18:00", "19:00"
	event(unknownSource, venue, "2026-10-16", nil, "Zepp Sapporo", guest)
	event(unknownTarget, venue, "2026-10-16", &at19, "Zepp Sapporo", host)
	event(wrongSource, hall, "2027-06-26", &at17, "Ecopa Arena", host)
	event(wrongTarget, hall, "2027-06-26", &at18, "静岡エコパアリーナ", host)
	event(timedSource, venue, "2026-11-12", &at19, "LOTS", guest)
	event(timedTarget, venue, "2026-11-12", nil, "LOTS", host)

	journey := func(userID, eventID string, status int) {
		t.Helper()
		mustExec(`INSERT INTO ticket_journeys (user_id, event_id, status) VALUES ($1, $2, $3)`, userID, eventID, status)
	}
	journey(both, unknownSource, 1)
	journey(both, unknownTarget, 2)
	journey(one, unknownSource, 3)

	mustExec(`SET session_replication_role = origin`)
	apply(oneEventVersion)

	count := func(sql string, args ...any) (n int) {
		t.Helper()
		require.NoError(t, conn.QueryRow(ctx, sql, args...).Scan(&n), sql)
		return n
	}
	assert.Equal(t, 3, count(`SELECT count(*) FROM events`))
	assert.Equal(t, 1, count(`SELECT count(*) FROM events WHERE id = $1 AND local_start_time = '19:00'`, timedTarget),
		"the target takes the start time only the source knows")
	assert.Equal(t, 2, count(`SELECT count(*) FROM concert_artists WHERE event_id = $1`, unknownTarget), "both performers")
	assert.Equal(t, 2, count(`SELECT count(*) FROM ticket_journeys WHERE event_id = $1`, unknownTarget), "every fan's journey")
	assert.Equal(t, 1, count(`SELECT count(*) FROM ticket_journeys WHERE user_id = $1 AND status = 2`, both), "the target's journey wins")
	assert.Equal(t, 1, count(`SELECT count(*) FROM ticket_journeys WHERE user_id = $1 AND status = 3`, one))
	assert.Equal(t, 1, count(`SELECT count(*) FROM events WHERE id = $1 AND local_start_time = '18:00'
		AND other_listed_venue_names = ARRAY['Ecopa Arena']`, wrongTarget), "the target keeps its time and takes the name")

	refused := func(start *string) string {
		t.Helper()
		_, err := conn.Exec(ctx, `INSERT INTO events (id, series_id, venue_id, local_event_date, local_start_time)
			SELECT $1, series_id, venue_id, local_event_date, $2::time FROM events WHERE id = $3`, id(900), start, unknownTarget)
		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr)
		return pgErr.ConstraintName
	}
	assert.Equal(t, "ex_events_identity", refused(&at19), "the same start time")
	assert.Equal(t, "ex_events_identity", refused(nil), "an unknown start time")
}

// TestMigration_OneEventPerConcert_KeepsASalesLastEvent runs the migration on
// a pair whose source is the only event of a discovered series with a ticket
// sale, which Concert.Merge refuses, and checks that nothing changes.
func TestMigration_OneEventPerConcert_KeepsASalesLastEvent(t *testing.T) {
	ctx := context.Background()
	conn, _ := setupScratchDatabase(t, ctx, oneEventPrevious)
	migration, err := os.ReadFile("../../../../../k8s/atlas/base/migrations/" + oneEventVersion + "_one_event_per_concert.sql")
	require.NoError(t, err)
	mustExec := func(sql string, args ...any) {
		t.Helper()
		_, err := conn.Exec(ctx, sql, args...)
		require.NoError(t, err, sql)
	}
	// The venue's area is reference data a scratch database does not hold.
	mustExec(`SET session_replication_role = replica`)
	mustExec(`INSERT INTO venues (id, name, admin_area, admin_area_first_level, time_zone)
		VALUES ($1, 'Zepp', 'JP-01', TRUE, 'Asia/Tokyo')`, id(1))
	for n, eventID := range []string{unknownSource, unknownTarget} {
		mustExec(`INSERT INTO series (id, title, type) VALUES ($1, 'Tour', 'TOUR')`, id(1000+n))
		mustExec(`INSERT INTO events (id, series_id, venue_id, local_event_date, local_start_time)
			VALUES ($1, $2, $3, '2026-10-16', $4::time)`, eventID, id(1000+n), id(1), []*string{nil, new("19:00")}[n])
	}
	mustExec(`INSERT INTO ticket_sales (id, series_id, name, method, time_zone, local_start_time, local_end_time, find_time)
		VALUES ($1, $2, 'FC', 2, 'Asia/Tokyo', '2026-09-01 12:00', '2026-09-05 23:59', now())`, id(2000), id(1000))
	mustExec(`SET session_replication_role = origin`)

	_, err = conn.Exec(ctx, string(migration))

	require.ErrorContains(t, err, "merge it by hand")
	var events int
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM events`).Scan(&events))
	assert.Equal(t, 2, events)
}

// TestMigration_OneEventPerConcert_WaitsForAJourneyBeingWritten runs the
// migration while a fan's ticket journey for a source is being written, and
// checks that the journey ends up on the target instead of going with the
// source.
func TestMigration_OneEventPerConcert_WaitsForAJourneyBeingWritten(t *testing.T) {
	ctx := context.Background()
	conn, _ := setupScratchDatabase(t, ctx, oneEventPrevious)
	migration, err := os.ReadFile("../../../../../k8s/atlas/base/migrations/" + oneEventVersion + "_one_event_per_concert.sql")
	require.NoError(t, err)
	mustExec := func(sql string, args ...any) {
		t.Helper()
		_, err := conn.Exec(ctx, sql, args...)
		require.NoError(t, err, sql)
	}
	// The venue's area is reference data a scratch database does not hold.
	mustExec(`SET session_replication_role = replica`)
	mustExec(`INSERT INTO venues (id, name, admin_area, admin_area_first_level, time_zone)
		VALUES ($1, 'Zepp', 'JP-01', TRUE, 'Asia/Tokyo')`, id(1))
	mustExec(`INSERT INTO users (id, provider_user_id, email, name, preferred_language)
		VALUES ($1, 'fan', 'fan@example.com', 'Fan', 'ja')`, id(5))
	for n, eventID := range []string{unknownSource, unknownTarget} {
		mustExec(`INSERT INTO series (id, title, type) VALUES ($1, 'Tour', 'TOUR')`, id(1000+n))
		mustExec(`INSERT INTO events (id, series_id, venue_id, local_event_date, local_start_time)
			VALUES ($1, $2, $3, '2026-10-16', $4::time)`, eventID, id(1000+n), id(1), []*string{nil, new("19:00")}[n])
	}
	mustExec(`SET session_replication_role = origin`)

	connect := func() *pgx.Conn {
		t.Helper()
		c, err := pgx.ConnectConfig(ctx, conn.Config().Copy())
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, c.Close(context.Background())) })
		return c
	}
	fan, watcher := connect(), connect()
	writing, err := fan.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = writing.Rollback(ctx) }()
	_, err = writing.Exec(ctx, `INSERT INTO ticket_journeys (user_id, event_id, status) VALUES ($1, $2, 1)`, id(5), unknownSource)
	require.NoError(t, err)

	migrated := make(chan error, 1)
	go func() {
		_, err := conn.Exec(ctx, string(migration))
		migrated <- err
	}()
	require.Eventually(t, func() bool {
		var waiting int
		err := watcher.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting)
		return err == nil && waiting == 1
	}, 4*time.Second, 20*time.Millisecond, "the migration waits for the journey")
	require.NoError(t, writing.Commit(ctx))
	require.NoError(t, <-migrated)

	var journeys int
	require.NoError(t, watcher.QueryRow(ctx, `SELECT count(*) FROM ticket_journeys WHERE event_id = $1`, unknownTarget).Scan(&journeys))
	assert.Equal(t, 1, journeys)
}

// TestMigration_MergeTwoVenueDuplicates runs the migration that merges one
// concert stored at two Venues on one of its pairs, and checks that the Event
// at the Venue the official page names takes the other's start time, ticket
// journey and venue name.
func TestMigration_MergeTwoVenueDuplicates(t *testing.T) {
	const (
		source = "01a1966b-30e3-71cd-bb99-7b64530e4b2a"
		target = "01a05c4c-c3c2-72c7-bdef-fefb7bea16d3"
	)
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx, twoVenuePrevious)
	mustExec := func(sql string, args ...any) {
		t.Helper()
		_, err := conn.Exec(ctx, sql, args...)
		require.NoError(t, err, sql)
	}
	// The Venues' areas are reference data a scratch database does not hold.
	mustExec(`SET session_replication_role = replica`)
	mustExec(`INSERT INTO users (id, provider_user_id, email, name, preferred_language)
		VALUES ($1, $2, 'fan@example.com', 'Fan', 'ja')`, id(5), id(8))
	mustExec(`INSERT INTO artists (id, name, mbid) VALUES ($1, 'Band', $2)`, id(6), id(7))
	for n, e := range []struct {
		event, listed, area string
		start               *string
	}{{source, "CLUB QUATTRO", "JP-13", new("18:00")}, {target, "Hiroshima CLUB QUATTRO", "JP-34", nil}} {
		mustExec(`INSERT INTO venues (id, name, admin_area, admin_area_first_level, time_zone)
			VALUES ($1, $2, $3, TRUE, 'Asia/Tokyo')`, id(1+n), e.listed, e.area)
		mustExec(`INSERT INTO series (id, title, type) VALUES ($1, 'Tour', 'TOUR')`, id(1000+n))
		mustExec(`INSERT INTO events (id, series_id, venue_id, local_event_date, local_start_time, listed_venue_name)
			VALUES ($1, $2, $3, '2027-03-06', $4::time, $5)`, e.event, id(1000+n), id(1+n), e.start, e.listed)
		mustExec(`INSERT INTO concerts (event_id) VALUES ($1)`, e.event)
		mustExec(`INSERT INTO concert_artists (event_id, artist_id) VALUES ($1, $2)`, e.event, id(6))
	}
	mustExec(`INSERT INTO ticket_journeys (user_id, event_id, status) VALUES ($1, $2, 1)`, id(5), source)
	mustExec(`SET session_replication_role = origin`)

	apply(twoVenueVersion)

	var events, journeys, merged int
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM events`).Scan(&events))
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM ticket_journeys WHERE event_id = $1`, target).Scan(&journeys))
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM events
		WHERE id = $1 AND local_start_time = '18:00' AND 'CLUB QUATTRO' = ANY (other_listed_venue_names)`, target).Scan(&merged))
	assert.Equal(t, 1, events)
	assert.Equal(t, 1, journeys)
	assert.Equal(t, 1, merged, "the target takes the start time and the venue name")
}
