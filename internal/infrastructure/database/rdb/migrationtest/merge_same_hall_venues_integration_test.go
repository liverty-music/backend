package migrationtest

import (
	"context"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// mergeSameHallPrevious is the last migration before
	// 20261229042503_merge_same_hall_venues.sql.
	mergeSameHallPrevious = "20261228132300"
	// mergeSameHallVersion is 20261229042503_merge_same_hall_venues.sql.
	mergeSameHallVersion = "20261229042503"
)

// Rows the migration lists, with the place ids it compares. The migration's
// other pairs are absent here, which also checks that it skips rows that do not
// exist.
const (
	// A pair with two place ids.
	ariake          = "019e3432-cad4-7f31-8f53-8239ca4def13"
	ariakePlace     = "ChIJWcR0LACJGGARROKMuBq9V1A"
	ariakeJA        = "019e7d45-7871-7e86-b31a-e6be29943af2"
	ariakeJAPlace   = "ChIJ_4bHIQCJGGARx84HZPBrK9Q"
	niterra         = "019e3432-ca0c-7481-989a-625eb9cfbc23"
	niterraPlace    = "ChIJs5HosIx3A2ARdnz-dMuu9Mo"
	niterraRad      = "01a10f32-313c-70bc-853d-603c29c5b490"
	niterraRadPlace = "ChIJs1wJR013A2AR4JKEBgLg9VI"
	// A pair without a place, with a concert both Venues hold.
	blueShell      = "01a05c5c-6e60-764d-b1a2-8fa0cc3c7252"
	blueShellMixed = "01a1251d-e9ed-7bad-8782-0eaca65e2807"
	// A pair skipped because a place id changed.
	image     = "01a16b68-0179-78fa-a773-33bb7447648c"
	imageLive = "01a287b5-a333-754e-9442-1680ebfb53a8"

	niterraName = "Niterra日本特殊陶業市民会館 フォレストホール"
	// niterraRadName holds the radical U+2EA0.
	niterraRadName = "Niterra日本特殊陶業市\u2ea0会館 フォレストホール"
)

// TestMigration_MergeSameHallVenues loads Venues, Events, ConcertCandidates and
// a RejectedConcert as production holds them, applies
// 20261229042503_merge_same_hall_venues.sql, and checks the pairs merged and
// skipped, the CJK radicals replaced and the backup.
func TestMigration_MergeSameHallVenues(t *testing.T) {
	ctx := context.Background()
	conn, apply := setupScratchDatabase(t, ctx, mergeSameHallPrevious)

	mustExec := func(sql string, args ...any) {
		t.Helper()
		_, err := conn.Exec(ctx, sql, args...)
		require.NoError(t, err, sql)
	}
	artist, series, fan := id(1), id(2), id(3)
	cityHall := id(4) // holds radicals and is in no pair
	// The venues' areas are reference data a scratch database does not hold.
	mustExec(`SET session_replication_role = replica`)
	// The migration updates Niterra's Venue twice in one transaction, which
	// checks its area again.
	mustExec(`INSERT INTO country_time_zones (country_code, time_zone) VALUES ('JP', 'Asia/Tokyo') ON CONFLICT DO NOTHING`)
	mustExec(`INSERT INTO areas (code, kind, country_code, name_en) VALUES ('JP-23', 'subdivision', 'JP', 'Aichi') ON CONFLICT DO NOTHING`)
	venue := func(venueID, listed, area string, place any) {
		t.Helper()
		mustExec(`INSERT INTO venues (id, name, listed_venue_name, admin_area, time_zone, google_place_id, latitude, longitude, coordinates_fetch_time)
			VALUES ($1, $2, $2, $3, 'Asia/Tokyo', $4, 1.5, 2.5, NOW())`, venueID, listed, area, place)
	}
	venue(ariake, "SGC HALL ARIAKE", "JP-13", ariakePlace)
	venue(ariakeJA, "SGCホール有明", "JP-13", ariakeJAPlace)
	venue(niterra, niterraName, "JP-23", niterraPlace)
	venue(niterraRad, niterraRadName, "JP-23", niterraRadPlace)
	venue(blueShell, "BLUE SHELL", "DE-NW", nil)
	venue(blueShellMixed, "Blue Shell", "DE-NW", nil)
	venue(image, "岡山 IMAGE", "JP-33", "ChIJeUPZTzEGVDURD6EownIs0bA")
	venue(imageLive, "livehouse IMAGE", "JP-33", "place-changed-since")
	venue(cityHall, "福岡市\u2ea0ホール 大ホール", "JP-40", "place-city-hall")

	mustExec(`INSERT INTO artists (id, name, mbid) VALUES ($1, 'Band', $2)`, artist, id(100))
	mustExec(`INSERT INTO users (id, provider_user_id, email, name, preferred_language) VALUES ($1, 'fan', 'fan@example.com', 'Fan', 'ja')`, fan)
	mustExec(`INSERT INTO series (id, title, type) VALUES ($1, 'Tour', 'TOUR')`, series)
	event := func(eventID, venueID, date string, start, open any, listed string, others []string) {
		t.Helper()
		mustExec(`INSERT INTO events (id, series_id, venue_id, local_event_date, local_start_time, local_open_time, listed_venue_name, other_listed_venue_names)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, eventID, series, venueID, date, start, open, listed, others)
		mustExec(`INSERT INTO concerts (event_id) VALUES ($1)`, eventID)
		mustExec(`INSERT INTO concert_artists (event_id, artist_id) VALUES ($1, $2)`, eventID, artist)
	}
	ariakeEvent, niterraEvent := id(10), id(11)
	shellKept, shellDropped, cityEvent := id(12), id(13), id(14)
	event(ariakeEvent, ariake, "2026-10-11", "18:00", "17:00", "SGCホール有明", []string{})
	event(niterraEvent, niterra, "2026-12-02", "19:00", "18:00", niterraName, []string{niterraRadName})
	// One concert at both Cologne Venues; only the newer Event knows its times.
	event(shellKept, blueShell, "2026-12-02", nil, nil, "BLUE SHELL", []string{})
	event(shellDropped, blueShellMixed, "2026-12-02", "21:00", "20:00", "Blue Shell", []string{})
	mustExec(`INSERT INTO ticket_journeys (user_id, event_id, status) VALUES ($1, $2, 2)`, fan, shellDropped)
	event(cityEvent, cityHall, "2027-02-01", nil, nil, "福岡市\u2ea0ホール 大ホール",
		[]string{"福岡市民ホール 大ホール", "市\u2ea0ホール", "市民ホール"})

	// An EventDraft whose listed venue name holds a radical.
	draftEvent := id(15)
	mustExec(`INSERT INTO events (id, venue_id, local_event_date, draft_series_id, draft_listed_venue_name, draft_per_account_limit)
		VALUES ($1, $2, '2027-03-01', $3, $4, 2)`, draftEvent, cityHall, series, "福岡市\u2ea0ホール")

	radicalOnly, radicalTwin, laterTwin := id(20), id(21), id(22)
	candidate := func(candidateID, date, listed string) {
		t.Helper()
		mustExec(`INSERT INTO concert_candidates (id, artist_id, series_id, title, local_date, listed_venue_name)
			VALUES ($1, $2, $3, 'Tour', $4, $5)`, candidateID, artist, series, date, listed)
	}
	candidate(radicalOnly, "2027-04-03", "\u2ed8森Quarter")
	candidate(radicalTwin, "2027-05-03", "\u2ed8森Quarter")
	candidate(laterTwin, "2027-05-03", "青森Quarter")
	rejected := id(30)
	mustExec(`INSERT INTO rejected_concerts (id, artist_id, artist_name, title, local_date, listed_venue_name, reason)
		VALUES ($1, $2, 'Band', 'Tour', '2027-02-01', $3, 'wrong')`, rejected, artist, "福岡市\u2ea0ホール 大ホール")

	mustExec(`SET session_replication_role = origin`)
	apply(mergeSameHallVersion)

	type venueRow struct {
		Name, Listed string
		Others       []string
	}
	venues := map[string]venueRow{}
	rows, err := conn.Query(ctx, `SELECT id::text, admin_area, name, listed_venue_name, other_listed_venue_names FROM venues`)
	require.NoError(t, err)
	holders := map[string]map[string]bool{}
	for rows.Next() {
		var (
			venueID, area string
			v             venueRow
		)
		require.NoError(t, rows.Scan(&venueID, &area, &v.Name, &v.Listed, &v.Others))
		venues[venueID] = v
		for _, n := range append([]string{v.Listed}, v.Others...) {
			key := area + "|" + entity.ListedVenueKey(n)
			if holders[key] == nil {
				holders[key] = map[string]bool{}
			}
			holders[key][venueID] = true
		}
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, map[string]venueRow{
		ariake:    {Name: "SGC HALL ARIAKE", Listed: "SGC HALL ARIAKE", Others: []string{"SGCホール有明"}},
		niterra:   {Name: niterraName, Listed: niterraName, Others: []string{}},
		blueShell: {Name: "BLUE SHELL", Listed: "BLUE SHELL", Others: []string{"Blue Shell"}},
		image:     {Name: "岡山 IMAGE", Listed: "岡山 IMAGE", Others: []string{}},
		imageLive: {Name: "livehouse IMAGE", Listed: "livehouse IMAGE", Others: []string{}},
		cityHall:  {Name: "福岡市民ホール 大ホール", Listed: "福岡市民ホール 大ホール", Others: []string{}},
	}, venues, "the pairs are merged, the changed pair is skipped and the radicals replaced")
	for key, ids := range holders {
		assert.Len(t, ids, 1, "one Venue of an admin area has the listed venue key %s", key)
	}

	type eventRow struct {
		Venue, Start, Open, Listed string
		Others                     []string
	}
	eventOf := func(eventID string) eventRow {
		t.Helper()
		var e eventRow
		require.NoError(t, conn.QueryRow(ctx, `SELECT venue_id::text, COALESCE(local_start_time::text, ''), COALESCE(local_open_time::text, ''),
			listed_venue_name, other_listed_venue_names FROM events WHERE id = $1`, eventID).
			Scan(&e.Venue, &e.Start, &e.Open, &e.Listed, &e.Others))
		return e
	}
	assert.Equal(t, eventRow{Venue: blueShell, Start: "21:00:00", Open: "20:00:00", Listed: "BLUE SHELL", Others: []string{"Blue Shell"}},
		eventOf(shellKept), "the older Event is kept and takes the times only the other knows")
	assert.Equal(t, eventRow{Venue: niterra, Start: "19:00:00", Open: "18:00:00", Listed: niterraName, Others: []string{}}, eventOf(niterraEvent))
	assert.Equal(t, eventRow{Venue: cityHall, Listed: "福岡市民ホール 大ホール", Others: []string{"市民ホール"}}, eventOf(cityEvent))
	assert.Equal(t, ariake, eventOf(ariakeEvent).Venue)

	var draftName string
	require.NoError(t, conn.QueryRow(ctx, `SELECT draft_listed_venue_name FROM events WHERE id = $1`, draftEvent).Scan(&draftName))
	assert.Equal(t, "福岡市民ホール", draftName)

	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		require.NoError(t, conn.QueryRow(ctx, sql, args...).Scan(&n))
		return n
	}
	assert.Zero(t, count(`SELECT count(*) FROM events WHERE id = $1`, shellDropped))
	assert.Equal(t, 1, count(`SELECT count(*) FROM ticket_journeys WHERE user_id = $1 AND event_id = $2`, fan, shellKept))

	candidates := map[string]string{}
	rows, err = conn.Query(ctx, `SELECT id::text, listed_venue_name FROM concert_candidates`)
	require.NoError(t, err)
	for rows.Next() {
		var candidateID, listed string
		require.NoError(t, rows.Scan(&candidateID, &listed))
		candidates[candidateID] = listed
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, map[string]string{radicalOnly: "青森Quarter", laterTwin: "青森Quarter"}, candidates,
		"the older of two candidates that would hold one name is deleted")

	var rejectedName string
	require.NoError(t, conn.QueryRow(ctx, `SELECT listed_venue_name FROM rejected_concerts WHERE id = $1`, rejected).Scan(&rejectedName))
	assert.Equal(t, "福岡市\u2ea0ホール 大ホール", rejectedName, "a RejectedConcert is never changed")

	backup := map[string]int{}
	rows, err = conn.Query(ctx, `SELECT entity, count(*) FROM _correct_venue_places_backup GROUP BY entity`)
	require.NoError(t, err)
	for rows.Next() {
		var (
			name string
			n    int
		)
		require.NoError(t, rows.Scan(&name, &n))
		backup[name] = n
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, map[string]int{
		// The three surviving Venues of the merges, then the two that held
		// a radical after them: Niterra took the other's name, and 福岡市民ホール.
		"venues changed":             5,
		"venues deleted":             3,
		"events changed":             4, // the kept Cologne Event and the three that held a radical
		"events deleted":             1,
		"concert_artists changed":    1,
		"concert_artists deleted":    1,
		"ticket_journeys deleted":    1,
		"concert_candidates changed": 1,
		"concert_candidates deleted": 1,
	}, backup)
	assert.Zero(t, count(`SELECT count(*) FROM _correct_venue_places_backup
		WHERE row_data ?| ARRAY['latitude', 'longitude', 'coordinates_fetch_time']`))
}
