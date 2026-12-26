package rdb

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

const (
	// lockCreateTargetsQuery locks and reads every event a Create may store a
	// concert in: the named ones, and those at the Venues and dates of the
	// concerts.
	lockCreateTargetsQuery = `
		SELECT ` + eventRowColumns + ` FROM events e
		WHERE e.id = ANY($1::uuid[])
		   OR (e.venue_id, e.local_event_date) IN (SELECT v, d FROM unnest($2::uuid[], $3::date[]) AS p(v, d))
		ORDER BY e.id
		FOR UPDATE OF e
	`

	insertDiscoveredEventQuery = `
		INSERT INTO events (id, series_id, venue_id, listed_venue_name, local_event_date, local_start_time, local_open_time)
		VALUES ($1, $2, $3, $4, $5, $6::text::time, $7::text::time)
	`

	insertConcertRowsQuery = `
		INSERT INTO concerts (event_id) SELECT a FROM unnest($1::uuid[]) AS a
		ON CONFLICT DO NOTHING
	`

	// insertPerformerLinksQuery links events to performers and returns only
	// the links that are new, which is who followers are told about.
	insertPerformerLinksQuery = `
		INSERT INTO concert_artists (event_id, artist_id)
		SELECT e, a FROM unnest($1::uuid[], $2::uuid[]) AS l(e, a)
		ON CONFLICT DO NOTHING
		RETURNING event_id, artist_id
	`
)

// Create stores one or more concerts, all of them or none (components/entity/
// concert/create).
//
// Caller MUST have already created the parent Series rows via
// [SeriesRepository.Create].
//
// # Announces
//
// CONCERT.created once for each Artist newly linked to events of one Series
// by this call, carrying those Concerts (new events, and existing events the
// Artist was newly added to), with the Artist id as ce_subject, in the
// transaction of the change. Nothing when no link is new.
func (r *ConcertRepository) Create(ctx context.Context, concerts ...*entity.Concert) ([]string, error) {
	if len(concerts) == 0 {
		return nil, nil
	}
	valid, dropped := entity.DedupByNaturalKey(concerts)
	for _, c := range dropped {
		r.db.logger.Warn(ctx, "Create: dropping duplicate concert with identical natural key from same batch",
			slog.String("concert_id", c.ID),
			slog.String("venue_id", c.VenueID),
			slog.String("local_date", c.LocalDate.Format("2006-01-02")),
			slog.String("start_time", entity.StartKey(c.StartTime)),
		)
	}
	if len(valid) == 0 {
		return nil, nil
	}
	if err := checkCreatable(valid); err != nil {
		return nil, err
	}

	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return nil, toAppErr(err, "failed to begin transaction")
	}
	defer func() { _ = tx.Rollback(ctx) }()

	stored, err := storeConcerts(ctx, tx, valid)
	if err != nil {
		return nil, err
	}
	linked, newlyListed, err := linkPerformers(ctx, tx, stored)
	if err != nil {
		return nil, err
	}
	if err := announceNewConcerts(ctx, r.announcer, tx, newlyListed); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		if isIdentityViolation(err) {
			return nil, apperr.Wrap(err, codes.Unavailable, "another event holds the slot")
		}
		return nil, toAppErr(err, "failed to commit transaction")
	}

	// A brand-new event is in both sets, a co-headliner on an existing event
	// only in linked, a pure re-delivery in neither.
	notifiableIDs := entity.NotifiableEventIDs(stored.newInCatalog, linked)
	r.db.logger.Info(ctx, "concerts created",
		slog.String("entityType", "concert"),
		slog.Int("requested", len(valid)),
		slog.Int("inserted", len(stored.newInCatalog)),
		slog.Int("newly_linked", len(linked)),
		slog.Int("notifiable", len(notifiableIDs)),
	)
	return notifiableIDs, nil
}

// checkCreatable fails with InvalidArgument for a concert without an id, a
// Venue, a Series or a performer, or with a performer without an id.
func checkCreatable(concerts []*entity.Concert) error {
	for _, c := range concerts {
		switch {
		case c.ID == "":
			return apperr.New(codes.InvalidArgument, "concert must carry an ID (event UUID) before insert")
		case c.VenueID == "":
			return apperr.New(codes.InvalidArgument, "concert must carry a VenueID before insert")
		case c.SeriesID == "":
			return apperr.New(codes.InvalidArgument, "concert must carry a SeriesID before insert")
		case len(c.Artists) == 0:
			return apperr.New(codes.InvalidArgument, "concert must have at least one performer before insert")
		}
		for _, a := range c.Artists {
			if a == nil || a.ID == "" {
				return apperr.New(codes.InvalidArgument, "performer ID must not be empty")
			}
		}
	}
	return nil
}

// storedConcerts is what storing the concerts of a Create left: the event each
// concert is in, and the ids of the events that are new in the catalog.
type storedConcerts struct {
	concerts     []*entity.Concert
	eventIDs     []string
	newInCatalog []string
}

// storeConcerts stores each concert in the event it names, or else the event
// at its Venue and date with the same identifying start time, or else a new
// event. It fails with Unavailable when a PUBLISHED or CANCELLED event holds
// the slot, a named event is gone, or a new event would break the identity
// rule: the caller looks the events up again and decides anew.
func storeConcerts(ctx context.Context, tx pgx.Tx, concerts []*entity.Concert) (*storedConcerts, error) {
	var (
		namedIDs, venueIDs, seriesIDs []string
		dates                         []time.Time
	)
	for _, c := range concerts {
		if c.NamedEventID != "" {
			namedIDs = append(namedIDs, c.NamedEventID)
		}
		venueIDs = append(venueIDs, c.VenueID)
		dates = append(dates, c.LocalDate)
		seriesIDs = append(seriesIDs, c.SeriesID)
	}
	// The events are locked after the Series: a removal locks the Series first.
	if err := keepSeries(ctx, tx, seriesIDs...); err != nil {
		return nil, err
	}
	events, err := queryEventRows(ctx, tx, lockCreateTargetsQuery, "failed to lock the events of the slots", namedIDs, venueIDs, dates)
	if err != nil {
		return nil, err
	}

	out := &storedConcerts{concerts: concerts}
	for _, c := range concerts {
		eventID, isNew, err := storeConcert(ctx, tx, c, events)
		if err != nil {
			return nil, err
		}
		out.eventIDs = append(out.eventIDs, eventID)
		if isNew {
			out.newInCatalog = append(out.newInCatalog, eventID)
		}
	}
	if _, err := tx.Exec(ctx, insertConcertRowsQuery, out.eventIDs); err != nil {
		return nil, toAppErr(err, "failed to insert concerts", slog.Int("count", len(concerts)))
	}
	return out, nil
}

// storeConcert stores one concert and keeps events, the locked events of the
// slots, in step. It returns the id of the event the concert is in, and
// whether that event is new in the catalog.
func storeConcert(ctx context.Context, tx pgx.Tx, c *entity.Concert, events map[string]*entity.Event) (string, bool, error) {
	target, err := createTarget(c, events)
	if err != nil {
		return "", false, err
	}
	if target == nil {
		if _, err := tx.Exec(ctx, insertDiscoveredEventQuery,
			c.ID, c.SeriesID, c.VenueID, c.ListedVenueName, c.LocalDate, timeOfDayText(c.StartTime), timeOfDayText(c.OpenTime),
		); err != nil {
			return "", false, createError(err, "failed to insert event", c.ID)
		}
		added := c.Event
		events[c.ID] = &added
		return c.ID, true, nil
	}

	next := *target
	if target.OutsideCatalog {
		next.SeriesID, next.ListedVenueName = c.SeriesID, c.ListedVenueName
		next.StartTime, next.OpenTime = c.StartTime, c.OpenTime
		next.OutsideCatalog = false
	} else {
		next.StartTime, next.OpenTime = target.MergeDiscovered(&c.Event)
	}
	if err := writeEventRow(ctx, tx, &next); err != nil {
		return "", false, createError(err, "failed to store the concert", target.ID)
	}
	events[target.ID] = &next
	return target.ID, target.OutsideCatalog, nil
}

// createError maps a failed write of Create: a slot taken meanwhile is
// Unavailable, so the caller decides again.
func createError(err error, msg, eventID string) error {
	if isIdentityViolation(err) {
		return apperr.Wrap(err, codes.Unavailable, "another event holds the slot", slog.String("event_id", eventID))
	}
	return toAppErr(err, msg, slog.String("event_id", eventID))
}

// createTarget returns the event the concert is stored in, or nil for a new
// one.
func createTarget(c *entity.Concert, events map[string]*entity.Event) (*entity.Event, error) {
	var target *entity.Event
	if c.NamedEventID != "" {
		target = events[c.NamedEventID]
		if target == nil || target.VenueID != c.VenueID || !target.LocalDate.Equal(c.LocalDate) {
			return nil, apperr.New(codes.Unavailable, "the named event is not there any more",
				slog.String("event_id", c.NamedEventID))
		}
	} else {
		ids := make([]string, 0, len(events))
		for id := range events {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			e := events[id]
			if e.VenueID == c.VenueID && e.LocalDate.Equal(c.LocalDate) && entity.SameTimeOfDay(e.IdentifyingStartTime(), c.StartTime) {
				target = e
				break
			}
		}
	}
	if target != nil && target.PublishState != nil {
		return nil, apperr.New(codes.Unavailable, "an Organizer's event holds the slot", slog.String("event_id", target.ID))
	}
	return target, nil
}

// linkPerformers adds each concert's performers to the event it is stored in,
// and returns the ids of the events with a new link and, per artist, the events
// it was newly linked to.
func linkPerformers(ctx context.Context, tx pgx.Tx, stored *storedConcerts) ([]string, map[string][]string, error) {
	var eventIDs, artistIDs []string
	for i, c := range stored.concerts {
		for _, a := range c.Artists {
			eventIDs = append(eventIDs, stored.eventIDs[i])
			artistIDs = append(artistIDs, a.ID)
		}
	}
	rows, err := tx.Query(ctx, insertPerformerLinksQuery, eventIDs, artistIDs)
	if err != nil {
		return nil, nil, toAppErr(err, "failed to insert concert_artists", slog.Int("link_count", len(artistIDs)))
	}
	defer rows.Close()
	var linked []string
	newlyListed := map[string][]string{}
	for rows.Next() {
		var eventID, artistID string
		if err := rows.Scan(&eventID, &artistID); err != nil {
			return nil, nil, toAppErr(err, "failed to scan linked event id")
		}
		linked = append(linked, eventID)
		newlyListed[artistID] = append(newlyListed[artistID], eventID)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, toAppErr(err, "failed to insert concert_artists", slog.Int("link_count", len(artistIDs)))
	}
	return linked, newlyListed, nil
}
