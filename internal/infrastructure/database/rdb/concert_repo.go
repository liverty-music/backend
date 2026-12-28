package rdb

import (
	"context"
	"database/sql"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// ConcertRepository implements entity.ConcertRepository interface for PostgreSQL.
type ConcertRepository struct {
	db        *Database
	announcer Announcer
}

const (
	// findEventsByVenueDateQuery returns existing events at any of the given
	// (venue_id, local_event_date) pairs, zipped element-wise from the two
	// array params, with their EventDrafts and performers. The pairs are
	// deduplicated first so an event is returned once. Events outside the
	// catalog are included.
	findEventsByVenueDateQuery = `
		SELECT ` + eventRowColumns + `, ` + eventPerformerIDsColumn + `
		FROM events e
		WHERE (e.venue_id, e.local_event_date) IN (
			SELECT pairs.venue_id, pairs.local_event_date
			FROM unnest($1::uuid[], $2::date[]) AS pairs(venue_id, local_event_date)
		)
	`

	// findEventsByArtistDateQuery returns existing events on any of the given
	// dates at which the artist performs, according to the catalog or the
	// EventDraft, with the columns of findEventsByVenueDateQuery.
	findEventsByArtistDateQuery = `
		SELECT ` + eventRowColumns + `, ` + eventPerformerIDsColumn + `
		FROM events e
		WHERE (EXISTS (SELECT 1 FROM concert_artists ep WHERE ep.event_id = e.id AND ep.artist_id = $1)
				OR EXISTS (SELECT 1 FROM event_draft_artists da WHERE da.event_id = e.id AND da.artist_id = $1))
			AND e.local_event_date = ANY($2::date[])
	`

	// eventPerformerIDsColumn is the ids of the artists performing at the
	// event e, ordered by id.
	eventPerformerIDsColumn = `ARRAY(SELECT ca.artist_id::text FROM concert_artists ca WHERE ca.event_id = e.id ORDER BY ca.artist_id)`

	// listEventsBySeriesQuery returns every event of a series, ordered by
	// local_event_date ascending and, for equal dates, by local_start_time
	// ascending with a NULL local_start_time last (NULLS LAST). Projects only the physical-identity
	// fields a series-level notification link needs.
	listEventsBySeriesQuery = `
		SELECT e.id, e.series_id, e.local_event_date, e.local_start_time::text, e.publish_state
		FROM events e
		WHERE e.series_id = $1
		  AND ` + catalogEventCondition + `
		ORDER BY e.local_event_date ASC, e.local_start_time ASC NULLS LAST
	`

	// fillEventStartTimesQuery sets local_start_time / local_open_time on events
	// by id, only where currently NULL (COALESCE never overwrites a known time).
	// A start time that another event at the Venue on that date has, as its own
	// or its EventDraft's, is not filled. The three arrays are zipped
	// element-wise.
	fillEventStartTimesQuery = `
		UPDATE events e
		SET local_start_time = COALESCE(e.local_start_time, CASE WHEN NOT EXISTS (
		        SELECT 1 FROM events o
		        WHERE o.venue_id = e.venue_id AND o.local_event_date = e.local_event_date AND o.id <> e.id
		          AND u.start_time::time IN (o.local_start_time, o.draft_local_start_time)
		    ) THEN u.start_time::time END),
		    local_open_time  = COALESCE(e.local_open_time, u.open_time::time)
		FROM unnest($1::uuid[], $2::text[], $3::text[]) AS u(id, start_time, open_time)
		WHERE e.id = u.id
		  AND ` + discoveredEventCondition + `
	`

	// fanVisibilityGuard leaves out every concert that is not visible to fans.
	// A concert is visible exactly when its event is discovered, or PUBLISHED
	// in a PUBLIC first-party series (components/entity/concert "Fan visibility
	// follows the event").
	fanVisibilityGuard = `
		AND ` + catalogEventCondition + `
		AND ` + fanVisibleCondition + `
	`

	// listConcertsByArtistQuery returns concerts where the given artist appears
	// in concert_artists. The Series parent and the venue are joined; performer
	// hydration happens in a follow-up query (listPerformersByEventIDsQuery).
	// The fanVisibilityGuard excludes DRAFT, CANCELLED and UNLISTED first-party
	// events from this fan-facing surface.
	listConcertsByArtistQuery = `
		SELECT e.id, e.series_id, e.venue_id, e.listed_venue_name, e.local_event_date, e.local_start_time::text, e.local_open_time::text, e.publish_state,
		       s.title, s.type, s.source_url,
		       s.organizer_id, s.description, s.visibility, ` + seriesPublishStateColumn + `,
		       m.id, m.organizer_id,
		       v.id, v.name, v.admin_area, v.time_zone
		FROM events e
		JOIN series s ON e.series_id = s.id
		JOIN venues v ON e.venue_id = v.id
		LEFT JOIN series_cover_images sm ON sm.series_id = s.id
		LEFT JOIN series_images m ON m.id = sm.series_image_id
		WHERE EXISTS (
			SELECT 1 FROM concert_artists ep WHERE ep.event_id = e.id AND ep.artist_id = $1
		)` + fanVisibilityGuard + `
		ORDER BY e.local_event_date ASC
	`

	// listUpcomingConcertsByArtistQuery is listConcertsByArtistQuery from the
	// current date at each event's Venue onward: the day of the instant $2 in
	// the Venue's time zone ([entity.CurrentDateAtVenue]), never the
	// database's own date, whose day is the server's.
	listUpcomingConcertsByArtistQuery = `
		SELECT e.id, e.series_id, e.venue_id, e.listed_venue_name, e.local_event_date, e.local_start_time::text, e.local_open_time::text, e.publish_state,
		       s.title, s.type, s.source_url,
		       s.organizer_id, s.description, s.visibility, ` + seriesPublishStateColumn + `,
		       m.id, m.organizer_id,
		       v.id, v.name, v.admin_area, v.time_zone
		FROM events e
		JOIN series s ON e.series_id = s.id
		JOIN venues v ON e.venue_id = v.id
		LEFT JOIN series_cover_images sm ON sm.series_id = s.id
		LEFT JOIN series_images m ON m.id = sm.series_image_id
		WHERE EXISTS (
			SELECT 1 FROM concert_artists ep WHERE ep.event_id = e.id AND ep.artist_id = $1
		)
		AND e.local_event_date >= (($2::timestamptz) AT TIME ZONE v.time_zone)::date - 1` + fanVisibilityGuard + `
		ORDER BY e.local_event_date ASC
	`

	// listConcertsByArtistsQuery includes venue lat/lng for proximity classification.
	// The fanVisibilityGuard excludes DRAFT, CANCELLED and UNLISTED first-party events.
	listConcertsByArtistsQuery = `
		SELECT e.id, e.series_id, e.venue_id, e.listed_venue_name, e.local_event_date, e.local_start_time::text, e.local_open_time::text, e.publish_state,
		       s.title, s.type, s.source_url,
		       s.organizer_id, s.description, s.visibility, ` + seriesPublishStateColumn + `,
		       m.id, m.organizer_id,
		       v.id, v.name, v.admin_area, v.time_zone, v.latitude, v.longitude
		FROM events e
		JOIN series s ON e.series_id = s.id
		JOIN venues v ON e.venue_id = v.id
		LEFT JOIN series_cover_images sm ON sm.series_id = s.id
		LEFT JOIN series_images m ON m.id = sm.series_image_id
		WHERE EXISTS (
			SELECT 1 FROM concert_artists ep WHERE ep.event_id = e.id AND ep.artist_id = ANY($1)
		)` + fanVisibilityGuard + `
		ORDER BY e.local_event_date ASC
	`

	// listConcertsByLocationQuery returns candidate concerts in a date range whose
	// venue is a coarse spatial match for a reference point. The bounding box on
	// v.latitude / v.longitude is a cheap pre-filter that avoids a full-table scan;
	// the OR on v.admin_area guarantees HOME-tier venues are never missed even when
	// their coordinates fall outside the box (or are NULL). The precise Haversine
	// 200 km cut and HOME/NEARBY classification happen in the use-case layer.
	// Venue lat/lng are included (withCoords) so that classification can run.
	// Params: $1 from, $2 to, $3 latMin, $4 latMax, $5 lngMin, $6 lngMax,
	// $7 lngMin2, $8 lngMax2 (a second longitude range for a box across
	// ±180°, else the first one again), $9 admin_area. The box parameters are
	// NULL when the reference has no point.
	// The fanVisibilityGuard excludes DRAFT, CANCELLED and UNLISTED first-party events.
	listConcertsByLocationQuery = `
		SELECT e.id, e.series_id, e.venue_id, e.listed_venue_name, e.local_event_date, e.local_start_time::text, e.local_open_time::text, e.publish_state,
		       s.title, s.type, s.source_url,
		       s.organizer_id, s.description, s.visibility, ` + seriesPublishStateColumn + `,
		       m.id, m.organizer_id,
		       v.id, v.name, v.admin_area, v.time_zone, v.latitude, v.longitude
		FROM events e
		JOIN series s ON e.series_id = s.id
		JOIN venues v ON e.venue_id = v.id
		LEFT JOIN series_cover_images sm ON sm.series_id = s.id
		LEFT JOIN series_images m ON m.id = sm.series_image_id
		WHERE e.local_event_date BETWEEN $1 AND $2
		  AND (
		    ($3::float8 IS NOT NULL AND v.latitude BETWEEN $3 AND $4
		     AND (v.longitude BETWEEN $5 AND $6 OR v.longitude BETWEEN $7 AND $8))
		    OR v.admin_area = $9
		  )` + fanVisibilityGuard + `
		ORDER BY e.local_event_date ASC
	`

	// catalogConcertsSelect is the projection and joins of the admin catalog
	// reads, scanned by scanConcertRow with coordinates.
	catalogConcertsSelect = `
		SELECT e.id, e.series_id, e.venue_id, e.listed_venue_name, e.local_event_date, e.local_start_time::text, e.local_open_time::text, e.publish_state,
		       s.title, s.type, s.source_url,
		       s.organizer_id, s.description, s.visibility, ` + seriesPublishStateColumn + `,
		       m.id, m.organizer_id,
		       v.id, v.name, v.admin_area, v.time_zone, v.latitude, v.longitude
		FROM events e
		JOIN series s ON e.series_id = s.id
		JOIN venues v ON e.venue_id = v.id
		LEFT JOIN series_cover_images sm ON sm.series_id = s.id
		LEFT JOIN series_images m ON m.id = sm.series_image_id
	`

	// listAllConcertsQuery returns every published concert with no audience
	// filter, for the admin console's catalog management. Venue lat/lng are
	// included (withCoords) so the shared scanConcertRow path is reused.
	// Admin queries intentionally omit the visibility guard so admins can
	// see all series states.
	listAllConcertsQuery = catalogConcertsSelect + `
		WHERE ` + catalogEventCondition + `
		ORDER BY e.local_event_date ASC
	`

	// listCatalogByArtistQuery is listAllConcertsQuery narrowed to the
	// concerts the artist bound to $1 performs in.
	listCatalogByArtistQuery = catalogConcertsSelect + `
		WHERE ` + catalogEventCondition + `
		  AND EXISTS (SELECT 1 FROM concert_artists ca WHERE ca.event_id = e.id AND ca.artist_id = $1)
		ORDER BY e.local_event_date ASC
	`

	// listConcertsByIDsQuery includes venue lat/lng because NotifyNewConcerts
	// feeds the result into HypeNearby.MatchingConcerts, which calls ProximityTo
	// on Venue.Coordinates. Without the coordinates, ProximityTo returns
	// ProximityAway for every concert and HypeNearby followers are silently
	// excluded from every new-concert push notification.
	listConcertsByIDsQuery = `
		SELECT e.id, e.series_id, e.venue_id, e.listed_venue_name, e.local_event_date, e.local_start_time::text, e.local_open_time::text, e.publish_state,
		       s.title, s.type, s.source_url,
		       s.organizer_id, s.description, s.visibility, ` + seriesPublishStateColumn + `,
		       m.id, m.organizer_id,
		       v.id, v.name, v.admin_area, v.time_zone, v.latitude, v.longitude
		FROM events e
		JOIN series s ON e.series_id = s.id
		JOIN venues v ON e.venue_id = v.id
		LEFT JOIN series_cover_images sm ON sm.series_id = s.id
		LEFT JOIN series_images m ON m.id = sm.series_image_id
		WHERE e.id = ANY($1)
		  AND ` + catalogEventCondition + `
		ORDER BY e.local_event_date ASC
	`

	// listConcertsByFollowerQuery joins followed_artists via concert_artists.
	// Distinct is required because an event could have multiple performers that
	// are all followed by the same user; we want one row per event.
	//
	// $2 is the lower bound of the local date: the caller's from, which may be
	// a past date; when it is NULL the lower bound is the current date at each
	// event's Venue, the day of the instant $3 in the Venue's time zone
	// ([entity.CurrentDateAtVenue]), never the database's own date, whose day
	// is the server's.
	//
	// The fanVisibilityGuard excludes DRAFT, CANCELLED and UNLISTED first-party
	// events from this fan-facing surface.
	listConcertsByFollowerQuery = `
		SELECT DISTINCT e.id, e.series_id, e.venue_id, e.listed_venue_name, e.local_event_date, e.local_start_time::text, e.local_open_time::text, e.publish_state,
		       s.title, s.type, s.source_url,
		       s.organizer_id, s.description, s.visibility, ` + seriesPublishStateColumn + `,
		       m.id, m.organizer_id,
		       v.id, v.name, v.admin_area, v.time_zone, v.latitude, v.longitude
		FROM events e
		JOIN series s ON e.series_id = s.id
		JOIN venues v ON e.venue_id = v.id
		LEFT JOIN series_cover_images sm ON sm.series_id = s.id
		LEFT JOIN series_images m ON m.id = sm.series_image_id
		JOIN concert_artists ep ON ep.event_id = e.id
		JOIN followed_artists fa ON fa.artist_id = ep.artist_id
		WHERE fa.user_id = $1
		  AND e.local_event_date >= COALESCE($2::date, (($3::timestamptz) AT TIME ZONE v.time_zone)::date - 1)` + fanVisibilityGuard + `
		ORDER BY e.local_event_date ASC
	`

	// listOrganizersByIDsQuery hydrates the Organizer of each first-party
	// Series, with the columns scanOrganizer reads.
	listOrganizersByIDsQuery = `
		SELECT id, name, short_name, owner_email, provider_organizer_id, status,
			legal_name, representative_name, business_address, business_phone_number, contact_email,
			platform_fee_rate_bps FROM organizers WHERE id = ANY($1)
	`

	// listPerformersByEventIDsQuery hydrates the Performers slice on each Concert.
	// One row per (event_id, artist) pair so callers can group in Go.
	// ORDER BY a.id keeps the per-event performer order stable across queries so
	// callers that assert on order (handler tests, UI snapshots) don't flake on
	// PostgreSQL plan changes. The artist id is deterministic at insert time,
	// which produces a consistent — if not semantically "billed" — ordering;
	// promoting a billing/role column when needed is tracked separately.
	listPerformersByEventIDsQuery = `
		SELECT ep.event_id, a.id, a.name, a.mbid, a.hero_fanart_image_id
		FROM concert_artists ep
		JOIN artists a ON a.id = ep.artist_id
		WHERE ep.event_id = ANY($1)
		ORDER BY ep.event_id, a.id
	`
)

// NewConcertRepository creates a new concert repository instance.
func NewConcertRepository(db *Database, announcer Announcer) *ConcertRepository {
	return &ConcertRepository{db: db, announcer: announcer}
}

// scanConcertRow scans a row from the standard JOIN (events + series + cover
// image + venue) into a Concert without populating Artists. Pass
// withCoords=true when the query selects venue lat/lng (used by ListByArtists /
// ListByFollower).
//
// The Series carries its first-party attributes (organizer, description,
// visibility, publish state) and its cover image's identity, so every read
// returns the same Series shape as the concert page. The share token is never
// read here.
func scanConcertRow(rowScan func(dest ...any) error, withCoords bool) (*entity.Concert, error) {
	var (
		c             entity.Concert
		series        entity.Series
		venue         entity.Venue
		seriesT       string
		sourceURL     *string
		eventState    sql.NullString
		organizerID   sql.NullString
		description   sql.NullString
		visibility    sql.NullString
		publishState  sql.NullString
		seriesImageID sql.NullString
		imageOrgID    sql.NullString
		lat, lng      *float64
		startText     *string
		openText      *string
	)
	dests := []any{
		&c.ID, &c.SeriesID, &c.VenueID, &c.ListedVenueName, &c.LocalDate, &startText, &openText, &eventState,
		&series.Title, &seriesT, &sourceURL,
		&organizerID, &description, &visibility, &publishState,
		&seriesImageID, &imageOrgID,
		&venue.ID, &venue.Name, &venue.AdminArea, &venue.TimeZone,
	}
	if withCoords {
		dests = append(dests, &lat, &lng)
	}
	if err := rowScan(dests...); err != nil {
		return nil, toAppErr(err, "failed to scan concert row")
	}
	c.StartTime = timeOfDayFromText(startText)
	c.OpenTime = timeOfDayFromText(openText)
	series.ID = c.SeriesID
	// Validate the DB-side series_type against the Go-side allowlist. Without
	// this check, an enum value added to the Postgres `series_type` type
	// before the Go binary is updated (e.g. a future `RESIDENCY`) would
	// silently cast to entity.SeriesType("RESIDENCY"), then collapse to
	// SERIES_TYPE_UNSPECIFIED at the proto mapper's default branch. The
	// Connect server only validates inbound requests, so the bad value would
	// reach the client as a structurally-valid-but-typeless concert. Failing
	// fast here surfaces the version skew before the response is built.
	switch {
	case entity.SeriesType(seriesT).IsValid():
		series.Type = entity.SeriesType(seriesT)
	default:
		return nil, apperr.New(codes.Internal,
			"unknown series_type from DB — Go binary may be behind a Postgres enum extension",
			slog.String("series_id", c.SeriesID),
			slog.String("series_type", seriesT),
		)
	}
	applySeriesColumns(&series, sourceURL, organizerID, description, visibility)
	c.PublishState = nullPublishState(eventState)
	series.PublishState = nullPublishState(publishState)
	if seriesImageID.Valid {
		series.CoverImage = &entity.SeriesImage{
			ID:          seriesImageID.String,
			OrganizerID: imageOrgID.String,
		}
	}
	if lat != nil && lng != nil {
		venue.Coordinates = &entity.Coordinates{Latitude: *lat, Longitude: *lng}
	}
	c.Series = &series
	c.Venue = &venue
	return &c, nil
}

// applySeriesColumns sets the Series attributes that are NULL in the database:
// a NULL column leaves the field unset.
func applySeriesColumns(series *entity.Series, sourceURL *string, organizerID, description, visibility sql.NullString) {
	if sourceURL != nil {
		series.SourceURL = *sourceURL
	}
	if organizerID.Valid {
		v := organizerID.String
		series.OrganizerID = &v
	}
	if description.Valid {
		v := description.String
		series.Description = &v
	}
	if visibility.Valid {
		v := entity.SeriesVisibility(visibility.String)
		series.Visibility = &v
	}
}

// hydrate fills each Concert's Performers and its first-party Series'
// Organizer.
func (r *ConcertRepository) hydrate(ctx context.Context, concerts []*entity.Concert) error {
	if err := r.hydratePerformers(ctx, concerts); err != nil {
		return err
	}
	return r.hydrateOrganizers(ctx, concerts)
}

// hydrateOrganizers reads the Organizers of the concerts' first-party Series in
// one query and sets each Series' Organizer.
func (r *ConcertRepository) hydrateOrganizers(ctx context.Context, concerts []*entity.Concert) error {
	var ids []string
	seen := make(map[string]bool)
	for _, c := range concerts {
		if c.Series == nil || c.Series.OrganizerID == nil || seen[*c.Series.OrganizerID] {
			continue
		}
		seen[*c.Series.OrganizerID] = true
		ids = append(ids, *c.Series.OrganizerID)
	}
	if len(ids) == 0 {
		return nil
	}

	rows, err := r.db.Pool.Query(ctx, listOrganizersByIDsQuery, ids)
	if err != nil {
		return toAppErr(err, "failed to list organizers of series", slog.Int("count", len(ids)))
	}
	defer rows.Close()

	byID := make(map[string]*entity.Organizer, len(ids))
	for rows.Next() {
		o, err := scanOrganizer(rows.Scan)
		if err != nil {
			return toAppErr(err, "failed to scan organizer")
		}
		byID[o.ID] = o
	}
	if err := rows.Err(); err != nil {
		return toAppErr(err, "organizer iteration ended with error")
	}
	for _, c := range concerts {
		if c.Series != nil && c.Series.OrganizerID != nil {
			c.Series.Organizer = byID[*c.Series.OrganizerID]
		}
	}
	return nil
}

// hydratePerformers fetches concert_artists + artists for the given concerts
// and assigns each Concert.Artists slice. Concerts with no performers are
// left with a nil slice; callers downstream are expected to treat that as a
// data anomaly because every Event MUST have at least one performer.
func (r *ConcertRepository) hydratePerformers(ctx context.Context, concerts []*entity.Concert) error {
	if len(concerts) == 0 {
		return nil
	}

	ids := make([]string, len(concerts))
	byID := make(map[string]*entity.Concert, len(concerts))
	for i, c := range concerts {
		ids[i] = c.ID
		byID[c.ID] = c
	}

	rows, err := r.db.Pool.Query(ctx, listPerformersByEventIDsQuery, ids)
	if err != nil {
		return toAppErr(err, "failed to list performers for events", slog.Int("count", len(ids)))
	}
	defer rows.Close()

	for rows.Next() {
		var (
			eventID string
			artist  entity.Artist
			heroID  sql.NullString
		)
		if err := rows.Scan(&eventID, &artist.ID, &artist.Name, &artist.MBID, &heroID); err != nil {
			return toAppErr(err, "failed to scan performer")
		}
		if heroID.Valid {
			artist.HeroFanartImageID = &heroID.String
		}
		c, ok := byID[eventID]
		if !ok {
			continue
		}
		a := artist
		c.Artists = append(c.Artists, &a)
	}
	if err := rows.Err(); err != nil {
		return toAppErr(err, "performer iteration ended with error")
	}
	return nil
}

// ListByArtist retrieves the fan-visible concerts of every date at which the
// given artist is one of the performers.
func (r *ConcertRepository) ListByArtist(ctx context.Context, artistID string) ([]*entity.Concert, error) {
	return r.listByArtist(ctx, artistID, listConcertsByArtistQuery, artistID)
}

// ListUpcomingByArtist retrieves the fan-visible concerts at which the given
// artist is one of the performers, from the current date at their Venue at
// now onward.
func (r *ConcertRepository) ListUpcomingByArtist(ctx context.Context, artistID string, now time.Time) ([]*entity.Concert, error) {
	concerts, err := r.listByArtist(ctx, artistID, listUpcomingConcertsByArtistQuery, artistID, now)
	if err != nil {
		return nil, err
	}
	return upcomingAt(concerts, now), nil
}

// upcomingAt keeps the concerts whose date has not passed at their Venue at
// now. The queries select from one day earlier, so a row is not lost while
// PostgreSQL's time zone data and the binary's differ; this applies the exact
// rule.
func upcomingAt(concerts []*entity.Concert, now time.Time) []*entity.Concert {
	return slices.DeleteFunc(concerts, func(c *entity.Concert) bool {
		return !c.UpcomingAt(now)
	})
}

// listByArtist runs one of the by-artist concert queries and hydrates its
// rows.
func (r *ConcertRepository) listByArtist(ctx context.Context, artistID, query string, args ...any) ([]*entity.Concert, error) {
	if artistID == "" {
		return nil, apperr.New(codes.InvalidArgument, "artist id must not be empty")
	}

	rows, err := r.db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, toAppErr(err, "failed to list concerts by artist", slog.String("artist_id", artistID))
	}
	defer rows.Close()

	var concerts []*entity.Concert
	for rows.Next() {
		c, err := scanConcertRow(rows.Scan, false)
		if err != nil {
			// scanConcertRow already returns a classified error
			// (toAppErr-wrapped pgx errors or apperr.New for the
			// SeriesType allowlist failure); don't re-wrap here or the
			// outer fmt.Errorf would bury the structured slog attrs
			// and the codes.Internal designation downstream callers
			// rely on.
			return nil, err
		}
		concerts = append(concerts, c)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "concert row iteration ended with error")
	}

	if err := r.hydrate(ctx, concerts); err != nil {
		return nil, err
	}
	return concerts, nil
}

// ListByIDs retrieves concerts by their event IDs. Series, Venue, and Performers
// are all populated.
func (r *ConcertRepository) ListByIDs(ctx context.Context, ids []string) ([]*entity.Concert, error) {
	if len(ids) == 0 {
		return nil, apperr.New(codes.InvalidArgument, "concert IDs must not be empty")
	}

	rows, err := r.db.Pool.Query(ctx, listConcertsByIDsQuery, ids)
	if err != nil {
		return nil, toAppErr(err, "failed to list concerts by IDs")
	}
	defer rows.Close()

	var concerts []*entity.Concert
	for rows.Next() {
		// withCoords=true matches the lat/lng columns selected by
		// listConcertsByIDsQuery — required so NotifyNewConcerts can
		// evaluate HypeNearby followers via Venue.Coordinates.
		c, err := scanConcertRow(rows.Scan, true)
		if err != nil {
			return nil, err
		}
		concerts = append(concerts, c)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "concert row iteration ended with error")
	}

	if err := r.hydrate(ctx, concerts); err != nil {
		return nil, err
	}
	return concerts, nil
}

// ListByFollower retrieves all concerts featuring artists the user follows whose
// local event date is on or after from. A nil from defaults to the current
// date at the Venue (today onward). Venue lat/lng are included for proximity
// classification.
func (r *ConcertRepository) ListByFollower(ctx context.Context, userID string, from *time.Time) ([]*entity.Concert, error) {
	now := time.Now()
	rows, err := r.db.Pool.Query(ctx, listConcertsByFollowerQuery, userID, from, now)
	if err != nil {
		return nil, toAppErr(err, "failed to list concerts by follower", slog.String("user_id", userID))
	}
	defer rows.Close()

	var concerts []*entity.Concert
	for rows.Next() {
		c, err := scanConcertRow(rows.Scan, true)
		if err != nil {
			return nil, err
		}
		concerts = append(concerts, c)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "concert row iteration ended with error")
	}

	if from == nil {
		concerts = upcomingAt(concerts, now)
	}

	if err := r.hydrate(ctx, concerts); err != nil {
		return nil, err
	}
	return concerts, nil
}

// ListByArtists retrieves concerts where any of the given artists is a performer.
// Venue lat/lng are included for proximity classification.
func (r *ConcertRepository) ListByArtists(ctx context.Context, artistIDs []string) ([]*entity.Concert, error) {
	rows, err := r.db.Pool.Query(ctx, listConcertsByArtistsQuery, artistIDs)
	if err != nil {
		return nil, toAppErr(err, "failed to list concerts by artists")
	}
	defer rows.Close()

	var concerts []*entity.Concert
	for rows.Next() {
		c, err := scanConcertRow(rows.Scan, true)
		if err != nil {
			return nil, err
		}
		concerts = append(concerts, c)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "concert row iteration ended with error")
	}

	if err := r.hydrate(ctx, concerts); err != nil {
		return nil, err
	}
	return concerts, nil
}

// ListByLocation retrieves the concerts in [from, to] whose venue
// GeoLocation.MayBeNear admits: inside location.Box() (one or two longitude
// ranges) or in its admin area.
// Venue lat/lng are included so the use-case layer can apply the precise
// Haversine 200 km cut and HOME/NEARBY classification.
func (r *ConcertRepository) ListByLocation(ctx context.Context, location *entity.GeoLocation, from, to time.Time) ([]*entity.Concert, error) {
	var boxArgs [6]*float64
	if box, ok := location.Box(); ok {
		second := box.Lng[len(box.Lng)-1]
		boxArgs = [6]*float64{&box.LatMin, &box.LatMax, &box.Lng[0][0], &box.Lng[0][1], &second[0], &second[1]}
	}
	rows, err := r.db.Pool.Query(ctx, listConcertsByLocationQuery,
		from, to, boxArgs[0], boxArgs[1], boxArgs[2], boxArgs[3], boxArgs[4], boxArgs[5], location.AdminArea,
	)
	if err != nil {
		return nil, toAppErr(err, "failed to list concerts by location",
			slog.String("admin_area", location.AdminArea),
		)
	}
	defer rows.Close()

	var concerts []*entity.Concert
	for rows.Next() {
		c, err := scanConcertRow(rows.Scan, true)
		if err != nil {
			return nil, err
		}
		concerts = append(concerts, c)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "concert row iteration ended with error")
	}

	if err := r.hydrate(ctx, concerts); err != nil {
		return nil, err
	}
	return concerts, nil
}

// List retrieves every published concert with no audience filter. Venue lat/lng
// are included for parity with the other proximity-aware list methods.
func (r *ConcertRepository) List(ctx context.Context) ([]*entity.Concert, error) {
	return r.listCatalog(ctx, "failed to list all concerts", listAllConcertsQuery)
}

// ListCatalogByArtist retrieves every published concert the artist performs
// in, with no audience filter. An artist without concerts, or an unknown id,
// yields an empty list.
func (r *ConcertRepository) ListCatalogByArtist(ctx context.Context, artistID string) ([]*entity.Concert, error) {
	if artistID == "" {
		return nil, apperr.New(codes.InvalidArgument, "artist id must not be empty")
	}
	return r.listCatalog(ctx, "failed to list the artist's concerts", listCatalogByArtistQuery, artistID)
}

// listCatalog runs a catalog query and returns its concerts hydrated with their
// performers.
func (r *ConcertRepository) listCatalog(ctx context.Context, failure, query string, args ...any) ([]*entity.Concert, error) {
	rows, err := r.db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, toAppErr(err, failure)
	}
	defer rows.Close()

	var concerts []*entity.Concert
	for rows.Next() {
		c, err := scanConcertRow(rows.Scan, true)
		if err != nil {
			return nil, err
		}
		concerts = append(concerts, c)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "concert row iteration ended with error")
	}

	if err := r.hydrate(ctx, concerts); err != nil {
		return nil, err
	}
	return concerts, nil
}

// FindEventsByVenueAndDate implements entity.ConcertRepository. It returns
// the events at any of the supplied (venue_id, local_event_date) pairs with
// their names, times, publish state and performer ids.
func (r *ConcertRepository) FindEventsByVenueAndDate(ctx context.Context, venueIDs []string, dates []time.Time) ([]*entity.Concert, error) {
	if len(venueIDs) == 0 || len(dates) == 0 {
		return nil, nil
	}
	return r.findEvents(ctx, "venue and date", findEventsByVenueDateQuery, venueIDs, dates)
}

// FindEventsByArtistAndDate implements entity.ConcertRepository. It returns
// the events on any of the supplied local dates at which the artist
// performs, with the columns of [ConcertRepository.FindEventsByVenueAndDate].
func (r *ConcertRepository) FindEventsByArtistAndDate(ctx context.Context, artistID string, dates []time.Time) ([]*entity.Concert, error) {
	if artistID == "" || len(dates) == 0 {
		return nil, nil
	}
	return r.findEvents(ctx, "artist and date", findEventsByArtistDateQuery, artistID, dates)
}

// findEvents runs one of the find-events queries and scans its rows into
// Concerts whose Artists carry only their ids. The start time is the
// identifying one, beside the event's own start time; an event outside the catalog is returned with its
// EventDraft's details and performers.
func (r *ConcertRepository) findEvents(ctx context.Context, by, query string, args ...any) ([]*entity.Concert, error) {
	rows, err := r.db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, toAppErr(err, "failed to find events by "+by)
	}
	defer rows.Close()

	var concerts []*entity.Concert
	for rows.Next() {
		var performerIDs []string
		e, err := scanEventRow(rows.Scan, &performerIDs)
		if err != nil {
			return nil, toAppErr(err, "failed to scan event by "+by)
		}
		found := *e
		if e.OutsideCatalog {
			found = e.AsPrepared()
			performerIDs = e.Draft.ArtistIDs
		} else {
			found.StartTime = e.IdentifyingStartTime()
			found.OwnStartTime = e.StartTime
		}
		c := &entity.Concert{Event: found}
		for _, id := range performerIDs {
			c.Artists = append(c.Artists, &entity.Artist{ID: id})
		}
		concerts = append(concerts, c)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "events by "+by+" iteration ended with error")
	}
	return concerts, nil
}

// ListEventsBySeries implements entity.ConcertRepository. It returns every
// event of the given series that is not DRAFT, with its publish state, ordered by local_event_date then start_time
// (NULLS LAST), projected to the fields series-level notification link
// resolution needs.
func (r *ConcertRepository) ListEventsBySeries(ctx context.Context, seriesID string) ([]*entity.Event, error) {
	rows, err := r.db.Pool.Query(ctx, listEventsBySeriesQuery, seriesID)
	if err != nil {
		return nil, toAppErr(err, "failed to list events by series", slog.String("series_id", seriesID))
	}
	defer rows.Close()

	var events []*entity.Event
	for rows.Next() {
		var (
			e       entity.Event
			startAt *string
			state   sql.NullString
		)
		if err := rows.Scan(&e.ID, &e.SeriesID, &e.LocalDate, &startAt, &state); err != nil {
			return nil, toAppErr(err, "failed to scan event by series")
		}
		e.StartTime = timeOfDayFromText(startAt)
		e.PublishState = nullPublishState(state)
		events = append(events, &e)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "events by series iteration ended with error")
	}
	return events, nil
}

// FillEventStartTimes implements entity.ConcertRepository. It fills local_start_time /
// local_open_time on existing events by id, using COALESCE so a known time is never
// overwritten, and only on discovered events.
func (r *ConcertRepository) FillEventStartTimes(ctx context.Context, eventIDs []string, startTimes, openTimes []*entity.TimeOfDay) error {
	if len(eventIDs) == 0 {
		return nil
	}
	if _, err := r.db.Pool.Exec(ctx, fillEventStartTimesQuery, eventIDs, timeOfDayTexts(startTimes), timeOfDayTexts(openTimes)); err != nil {
		return toAppErr(err, "failed to fill event start times", slog.Int("count", len(eventIDs)))
	}
	return nil
}

// updateEventListedVenueNameQuery sets the event's listed venue name and keeps
// the name it replaces among its other listed venue names, unless that name is
// already there. The SET expressions read the row before the update. Giving
// the name the event already lists matches no row.
const updateEventListedVenueNameQuery = `
	UPDATE events e
	SET listed_venue_name = $2,
	    other_listed_venue_names = CASE
	        WHEN e.listed_venue_name IS NULL OR e.listed_venue_name = ANY(e.other_listed_venue_names)
	            THEN e.other_listed_venue_names
	        ELSE array_append(e.other_listed_venue_names, e.listed_venue_name)
	    END
	WHERE e.id = $1
	  AND e.listed_venue_name IS DISTINCT FROM $2
	  AND ` + discoveredEventCondition

// UpdateEventListedVenueName implements entity.ConcertRepository. It replaces
// the listed_venue_name display field of an existing event, keeping the
// replaced name among its other listed venue names, and leaves venue_id and
// google_place_id untouched. A missing id or an Organizer's event updates
// zero rows and is a no-op.
func (r *ConcertRepository) UpdateEventListedVenueName(ctx context.Context, eventID string, listedVenueName string) error {
	if _, err := r.db.Pool.Exec(ctx, updateEventListedVenueNameQuery, eventID, listedVenueName); err != nil {
		return toAppErr(err, "failed to update event listed venue name", slog.String("event_id", eventID))
	}
	return nil
}

const (
	// lockEventNamesQuery reads and locks the names of an event that is not
	// DRAFT.
	lockEventNamesQuery = `
		SELECT e.listed_venue_name, e.other_listed_venue_names
		FROM events e
		WHERE e.id = $1 AND ` + catalogEventCondition + `
		FOR UPDATE
	`
	// setOtherListedVenueNamesQuery replaces the other listed venue names of
	// an event.
	setOtherListedVenueNamesQuery = `UPDATE events SET other_listed_venue_names = $2 WHERE id = $1`
)

// AddOtherListedVenueName implements entity.ConcertRepository. It reads the
// event under a row lock, asks [entity.Event.ListedUnder] whether the name is
// known, and appends it only when it is not, in one transaction: a plain
// array_append guarded in SQL would compare exact strings, not listed venues.
func (r *ConcertRepository) AddOtherListedVenueName(ctx context.Context, eventID, listedVenueName string) error {
	name := entity.NormalizeVenueName(listedVenueName)
	if name == "" {
		return apperr.New(codes.InvalidArgument, "listed venue name must name a venue", slog.String("event_id", eventID))
	}
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin add other listed venue name transaction", slog.String("event_id", eventID))
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var e entity.Event
	if err := tx.QueryRow(ctx, lockEventNamesQuery, eventID).Scan(&e.ListedVenueName, &e.OtherListedVenueNames); err != nil {
		return toAppErr(err, "failed to read event names", slog.String("event_id", eventID))
	}
	if e.ListedUnder(name) {
		return nil
	}
	if _, err := tx.Exec(ctx, setOtherListedVenueNamesQuery, eventID, append(e.OtherListedVenueNames, name)); err != nil {
		return toAppErr(err, "failed to add other listed venue name", slog.String("event_id", eventID))
	}
	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit other listed venue name", slog.String("event_id", eventID))
	}
	return nil
}

const (
	// deleteCatalogDetailsQueries take an event an Organizer prepares out of
	// the catalog: what fans saw and tracked goes, the EventDraft with its
	// TicketStocks and Scanners stays.
	deletePerformersOfEventQuery = `DELETE FROM concert_artists WHERE event_id = $1`
	deleteJourneysOfEventQuery   = `DELETE FROM ticket_journeys WHERE event_id = $1`
	deleteSaleLinksOfEventQuery  = `DELETE FROM ticket_sale_events WHERE event_id = $1`
)

// Delete removes an event from the catalog, in one transaction
// (components/entity/concert/delete). The event's purchase records are locked
// and checked first (lockAndCheckEventRemoval). An event without an EventDraft
// is removed with everything that depends only on it (see removeEvents); one
// an Organizer prepares leaves the catalog and keeps the EventDraft. An id that
// is gone or outside the catalog is a no-op. Nothing is recorded about the
// event's slot.
//
// # Possible errors
//
//   - FailedPrecondition: the event has a Paid Order, a Settlement that is
//     not Reversed, or a purchase in progress.
func (r *ConcertRepository) Delete(ctx context.Context, eventID string) error {
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin concert delete transaction", slog.String("event_id", eventID))
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(ctx) }()

	eventIDs := []string{eventID}
	if err := lockAndCheckEventRemoval(ctx, tx, eventIDs); err != nil {
		return err
	}
	events, err := lockEvents(ctx, tx, eventIDs)
	if err != nil {
		return err
	}
	e := events[eventID]
	if e == nil || e.OutsideCatalog {
		return nil
	}
	if e.Draft == nil {
		if err := removeEvents(ctx, tx, eventIDs); err != nil {
			return err
		}
	} else if err := takeOutOfCatalog(ctx, tx, e); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit concert delete", slog.String("event_id", eventID))
	}
	return nil
}

// takeOutOfCatalog removes what fans see of an event that has an EventDraft.
// The EventDraft without a start time takes the one the event had, so the event
// stays the same performance.
func takeOutOfCatalog(ctx context.Context, tx pgx.Tx, e *entity.Event) error {
	for _, q := range []string{deletePerformersOfEventQuery, deleteJourneysOfEventQuery, deleteSaleLinksOfEventQuery} {
		if _, err := tx.Exec(ctx, q, e.ID); err != nil {
			return toAppErr(err, "failed to take the event out of the catalog", slog.String("event_id", e.ID))
		}
	}
	draft := *e.Draft
	if draft.StartTime == nil {
		draft.StartTime = e.StartTime
	}
	next := *e
	next.Draft = &draft
	next.SeriesID = ""
	next.ListedVenueName = nil
	next.OtherListedVenueNames = nil
	next.StartTime, next.OpenTime = nil, nil
	next.PerAccountLimit = nil
	next.OutsideCatalog = true
	if err := writeEventRow(ctx, tx, &next); err != nil {
		return toAppErr(err, "failed to take the event out of the catalog", slog.String("event_id", e.ID))
	}
	return nil
}

// SetEventVenueAndTimes corrects the Venue and times of a discovered event
// (components/entity/concert/set-event-venue-and-times).
//
// # Possible errors
//
//   - NotFound: no event of the catalog has the id.
//   - FailedPrecondition: the event is PUBLISHED or CANCELLED, its Venue
//     changes while it has an EventDraft, or the change would give it the slot
//     of another event.
func (r *ConcertRepository) SetEventVenueAndTimes(ctx context.Context, eventID, venueID string, startTime, openTime *entity.TimeOfDay) error {
	attr := slog.String("event_id", eventID)
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin set event venue transaction", attr)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	events, err := lockEvents(ctx, tx, []string{eventID})
	if err != nil {
		return err
	}
	e := events[eventID]
	if e == nil || e.OutsideCatalog {
		return apperr.New(codes.NotFound, "no event of the catalog has the id", attr)
	}
	if err := e.CheckCorrectable(venueID); err != nil {
		return err
	}
	next := *e
	next.VenueID = venueID
	if startTime != nil {
		next.StartTime = startTime
	}
	if openTime != nil {
		next.OpenTime = openTime
	}
	if err := writeEventRow(ctx, tx, &next); err != nil {
		if isIdentityViolation(err) {
			return apperr.Wrap(err, codes.FailedPrecondition, "another event holds the slot", attr)
		}
		return toAppErr(err, "failed to set the event venue and times", attr)
	}
	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit set event venue", attr)
	}
	return nil
}
