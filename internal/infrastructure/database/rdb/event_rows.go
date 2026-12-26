package rdb

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/entity"
)

// eventRowColumns reads an event as stored, with its EventDraft, for the
// writes and the reads that decide whether two records are one concert. It
// expects events aliased as e.
const eventRowColumns = `
	e.id, e.series_id, e.venue_id, e.listed_venue_name, e.other_listed_venue_names,
	e.local_event_date, e.local_start_time::text, e.local_open_time::text, e.publish_state, e.per_account_limit,
	e.draft_series_id, e.draft_listed_venue_name, e.draft_local_start_time::text, e.draft_local_open_time::text, e.draft_per_account_limit,
	ARRAY(SELECT da.artist_id::text FROM event_draft_artists da WHERE da.event_id = e.id ORDER BY da.artist_id)
`

// eventColumnsWithoutDraftPerformers is eventRowColumns for a reader that
// needs no performers, so that its role needs no right on event_draft_artists.
// It scans with [scanEventRow] all the same.
const eventColumnsWithoutDraftPerformers = `
	e.id, e.series_id, e.venue_id, e.listed_venue_name, e.other_listed_venue_names,
	e.local_event_date, e.local_start_time::text, e.local_open_time::text, e.publish_state, e.per_account_limit,
	e.draft_series_id, e.draft_listed_venue_name, e.draft_local_start_time::text, e.draft_local_open_time::text, e.draft_per_account_limit,
	'{}'::text[]
`

// scanEventRow scans eventRowColumns into the Event as stored: SeriesID empty
// and OutsideCatalog set for an event only its Organizer knows, and Draft set
// for one an Organizer prepares.
func scanEventRow(rowScan func(dest ...any) error, extra ...any) (*entity.Event, error) {
	var (
		e                             entity.Event
		seriesID, listed, state       sql.NullString
		limit, draftLimit             sql.NullInt32
		startText, openText           *string
		draftSeriesID, draftListed    sql.NullString
		draftStartText, draftOpenText *string
		draftArtistIDs                []string
		date                          time.Time
	)
	dests := append([]any{
		&e.ID, &seriesID, &e.VenueID, &listed, &e.OtherListedVenueNames,
		&date, &startText, &openText, &state, &limit,
		&draftSeriesID, &draftListed, &draftStartText, &draftOpenText, &draftLimit,
		&draftArtistIDs,
	}, extra...)
	if err := rowScan(dests...); err != nil {
		return nil, err
	}
	e.LocalDate = date
	e.SeriesID = seriesID.String
	e.OutsideCatalog = !seriesID.Valid
	if listed.Valid {
		e.ListedVenueName = &listed.String
	}
	e.StartTime = timeOfDayFromText(startText)
	e.OpenTime = timeOfDayFromText(openText)
	e.PublishState = nullPublishState(state)
	e.PerAccountLimit = optionalInt(limit)
	if draftSeriesID.Valid {
		e.Draft = &entity.EventDraft{
			SeriesID:        draftSeriesID.String,
			ListedVenueName: draftListed.String,
			StartTime:       timeOfDayFromText(draftStartText),
			OpenTime:        timeOfDayFromText(draftOpenText),
			PerAccountLimit: int(draftLimit.Int32),
			ArtistIDs:       draftArtistIDs,
		}
	}
	return &e, nil
}

// lockEventsByIDQuery locks and reads the events in id order, so two writes
// that share an event cannot deadlock.
const lockEventsByIDQuery = `SELECT ` + eventRowColumns + ` FROM events e WHERE e.id = ANY($1::uuid[]) ORDER BY e.id FOR UPDATE OF e`

// lockEvents locks and reads the events, keyed by id. An id that matches no
// event is left out.
func lockEvents(ctx context.Context, tx pgx.Tx, ids []string) (map[string]*entity.Event, error) {
	return queryEventRows(ctx, tx, lockEventsByIDQuery, "failed to lock events", ids)
}

// queryEventRows runs a query of eventRowColumns and keys its events by id.
func queryEventRows(ctx context.Context, tx pgx.Tx, query, failure string, args ...any) (map[string]*entity.Event, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, toAppErr(err, failure, slog.Any("args", args))
	}
	defer rows.Close()
	events := map[string]*entity.Event{}
	for rows.Next() {
		e, err := scanEventRow(rows.Scan)
		if err != nil {
			return nil, toAppErr(err, failure)
		}
		events[e.ID] = e
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, failure)
	}
	return events, nil
}

// writeEventRowQuery writes every column of an event that the behaviors of a
// concert change, the EventDraft included.
const writeEventRowQuery = `
	UPDATE events SET
		series_id = $2, venue_id = $3, listed_venue_name = $4, other_listed_venue_names = $5,
		local_event_date = $6, local_start_time = $7::text::time, local_open_time = $8::text::time,
		publish_state = $9, per_account_limit = $10,
		draft_series_id = $11, draft_listed_venue_name = $12, draft_local_start_time = $13::text::time,
		draft_local_open_time = $14::text::time, draft_per_account_limit = $15
	WHERE id = $1
`

// writeEventRow stores the event as given. It leaves the EventDraft's
// performers to [setDraftPerformers].
func writeEventRow(ctx context.Context, tx pgx.Tx, e *entity.Event) error {
	var (
		seriesID, state            *string
		draftSeriesID, draftListed *string
		draftStart, draftOpen      *entity.TimeOfDay
		draftLimit                 *int
	)
	if e.SeriesID != "" {
		seriesID = &e.SeriesID
	}
	if e.PublishState != nil {
		s := string(*e.PublishState)
		state = &s
	}
	if d := e.Draft; d != nil {
		draftSeriesID, draftListed, draftLimit = &d.SeriesID, &d.ListedVenueName, &d.PerAccountLimit
		draftStart, draftOpen = d.StartTime, d.OpenTime
	}
	// Never nil: pgx sends a nil slice as NULL, which the column refuses.
	names := append([]string{}, e.OtherListedVenueNames...)
	_, err := tx.Exec(ctx, writeEventRowQuery,
		e.ID, seriesID, e.VenueID, e.ListedVenueName, names,
		e.LocalDate, timeOfDayText(e.StartTime), timeOfDayText(e.OpenTime),
		state, e.PerAccountLimit,
		draftSeriesID, draftListed, timeOfDayText(draftStart), timeOfDayText(draftOpen), draftLimit,
	)
	return err
}

const (
	addDraftPerformersQuery = `
		INSERT INTO event_draft_artists (event_id, artist_id)
		SELECT $1, a FROM unnest($2::uuid[]) AS a
		ON CONFLICT DO NOTHING
	`
	dropOtherDraftPerformersQuery = `DELETE FROM event_draft_artists WHERE event_id = $1 AND artist_id <> ALL($2::uuid[])`
)

// setDraftPerformers makes the given artists the performers of the event's
// EventDraft; none removes them all.
func setDraftPerformers(ctx context.Context, tx pgx.Tx, eventID string, artistIDs []string) error {
	ids := append([]string{}, artistIDs...)
	if _, err := tx.Exec(ctx, dropOtherDraftPerformersQuery, eventID, ids); err != nil {
		return toAppErr(err, "failed to drop draft performers", slog.String("event_id", eventID))
	}
	if _, err := tx.Exec(ctx, addDraftPerformersQuery, eventID, ids); err != nil {
		return toAppErr(err, "failed to add draft performers", slog.String("event_id", eventID))
	}
	return nil
}
