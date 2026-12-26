package rdb

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// The lifecycle of a first-party series' events: create, edit, publish and
// cancel (OpenSpec change restructure-event-publishing, design D5). Each
// operation runs in one transaction and is the only writer of
// events.publish_state.
const (
	// lockFirstPartySeriesQuery locks the series row so concurrent edits of
	// one series run one after another, and reads its organizer.
	lockFirstPartySeriesQuery = `
		SELECT organizer_id FROM series WHERE id = $1 FOR UPDATE
	`

	// keepSeriesQuery keeps the Series from being removed until the
	// transaction ends. Inserting a row of a Series takes the same lock for
	// its foreign key, but only after the locks taken before the insert.
	keepSeriesQuery = `SELECT 1 FROM series WHERE id = ANY($1::uuid[]) ORDER BY id FOR KEY SHARE`

	// seriesShareStateQuery reads what decides whether a series may be given
	// a share token. Run after lockFirstPartySeriesQuery, so neither value
	// can change before the transaction ends.
	seriesShareStateQuery = `
		SELECT visibility::text, unlisted_token FROM series WHERE id = $1
	`

	// lockSeriesStocksQuery locks the TicketStocks of every event of the
	// series: a save that moves a PUBLISHED event onto a discovered one takes
	// the published stocks, which must be locked before the events.
	lockSeriesStocksQuery = `
		SELECT 1 FROM ticket_stocks s JOIN events e ON e.id = s.event_id
		WHERE e.draft_series_id = $1 OR e.series_id = $1 ORDER BY s.id FOR UPDATE OF s
	`

	// lockSeriesEventsQuery reads and locks every event of the series, those
	// it prepares included, with its Venue's time zone, in which its start is
	// read. Only the event rows are locked.
	lockSeriesEventsQuery = `
		SELECT ` + eventRowColumns + `, v.time_zone
		FROM events e
		JOIN venues v ON v.id = e.venue_id
		WHERE e.draft_series_id = $1 OR e.series_id = $1
		ORDER BY e.id
		FOR UPDATE OF e
	`

	// insertPreparedEventQuery stores an event only its Organizer knows.
	insertPreparedEventQuery = `
		INSERT INTO events (id, venue_id, local_event_date,
			draft_series_id, draft_listed_venue_name, draft_local_start_time, draft_local_open_time, draft_per_account_limit)
		VALUES ($1, $2, $3, $4, $5, $6::text::time, $7::text::time, $8)
	`

	// addPerformersQuery attaches the given artists to one concert.
	addPerformersQuery = `
		INSERT INTO concert_artists (event_id, artist_id)
		SELECT $1, a FROM unnest($2::uuid[]) AS a
		ON CONFLICT DO NOTHING
	`

	// dropOtherPerformersQuery removes the concert's performers that are not
	// among the given artists.
	dropOtherPerformersQuery = `
		DELETE FROM concert_artists WHERE event_id = $1 AND artist_id <> ALL($2::uuid[])
	`

	// deferEventIdentityQuery makes the identity rule judged on what the whole
	// edit leaves, so dates may trade places within one save.
	deferEventIdentityQuery = `SET CONSTRAINTS ALL DEFERRED`

	updateAuthoredSeriesQuery = `
		UPDATE series
		SET title = $2, type = $3, source_url = $4, description = $5, visibility = $6
		WHERE id = $1
	`

	updatePublishedEventTimesQuery = `
		UPDATE events
		SET local_start_time = $2::text::time, local_open_time = $3::text::time
		WHERE id = $1 AND publish_state = 'PUBLISHED'
	`

	deletePreparedEventQuery = `
		DELETE FROM events WHERE id = $1 AND series_id IS NULL
	`

	// deleteStocksOfEventQuery removes the event's TicketStocks through
	// TicketStock.Delete, which refuses one a live Order names.
	deleteStocksOfEventQuery = `
		SELECT delete_ticket_stock(id) FROM ticket_stocks WHERE event_id = $1
	`

	eventsAtVenueAndDateQuery = `
		SELECT ` + eventRowColumns + ` FROM events e WHERE e.venue_id = $1 AND e.local_event_date = $2
	`

	cancelEventsQuery = `
		UPDATE events SET publish_state = 'CANCELLED'
		WHERE id = ANY($1::uuid[]) AND publish_state = 'PUBLISHED'
	`

	deleteEventlessSeriesQuery = `
		DELETE FROM series s
		WHERE s.id = $1 AND NOT EXISTS (SELECT 1 FROM events e WHERE e.series_id = s.id OR e.draft_series_id = s.id)
	`
)

// keepSeries keeps the Series from being removed until tx ends. A transaction
// that locks an event and inserts a row of a Series calls it first: a removal
// locks the Series before its events. A Series that does not exist is left to
// the insert to refuse.
func keepSeries(ctx context.Context, tx pgx.Tx, seriesIDs ...string) error {
	if _, err := tx.Exec(ctx, keepSeriesQuery, seriesIDs); err != nil {
		return toAppErr(err, "failed to lock the series against removal", slog.Any("series_ids", seriesIDs))
	}
	return nil
}

// lockSeriesForWrite locks a series and returns its organizer, or NotFound
// when no series has the id. A discovered series returns a nil organizer.
func lockSeriesForWrite(ctx context.Context, tx pgx.Tx, seriesID string) (*string, error) {
	var organizerID sql.NullString
	if err := tx.QueryRow(ctx, lockFirstPartySeriesQuery, seriesID).Scan(&organizerID); err != nil {
		return nil, toAppErr(err, "failed to lock series", slog.String("series_id", seriesID))
	}
	if !organizerID.Valid {
		return nil, nil
	}
	return &organizerID.String, nil
}

// seriesEvents is the locked events of a series: as stored, and as its
// Organizer sees them ([entity.Event.AsPrepared]), both keyed by id.
type seriesEvents struct {
	stored map[string]*entity.Event
	views  map[string]*entity.Event
}

// lockSeriesEvents reads and locks every event of the series.
func lockSeriesEvents(ctx context.Context, tx pgx.Tx, seriesID string) (seriesEvents, error) {
	out := seriesEvents{stored: map[string]*entity.Event{}, views: map[string]*entity.Event{}}
	rows, err := tx.Query(ctx, lockSeriesEventsQuery, seriesID)
	if err != nil {
		return out, toAppErr(err, "failed to lock series events", slog.String("series_id", seriesID))
	}
	defer rows.Close()

	for rows.Next() {
		var timeZone string
		e, err := scanEventRow(rows.Scan, &timeZone)
		if err != nil {
			return out, toAppErr(err, "failed to scan series event")
		}
		e.Venue = &entity.Venue{ID: e.VenueID, TimeZone: &timeZone}
		view := e.AsPrepared()
		out.stored[e.ID], out.views[e.ID] = e, &view
	}
	if err := rows.Err(); err != nil {
		return out, toAppErr(err, "series events iteration ended with error")
	}
	return out, nil
}

// draftOf returns the EventDraft the given date describes.
func draftOf(seriesID string, date *entity.Event, performerIDs []string) *entity.EventDraft {
	var name string
	if date.ListedVenueName != nil {
		name = *date.ListedVenueName
	}
	return &entity.EventDraft{
		SeriesID:        seriesID,
		ListedVenueName: name,
		StartTime:       date.StartTime,
		OpenTime:        date.OpenTime,
		PerAccountLimit: date.Limit(),
		ArtistIDs:       performerIDs,
	}
}

// identityError returns the failure of a write that would add a second event
// for one performance. It does not say who holds the other one.
func identityError(err error, msg string, attrs ...slog.Attr) error {
	if isIdentityViolation(err) {
		return apperr.Wrap(err, codes.FailedPrecondition, "another event is in the way of the date", attrs...)
	}
	return toAppErr(err, msg, attrs...)
}

// saveDraft stores the date as an EventDraft of the series: in the discovered
// event it names, or else in a new event only the Organizer knows.
func saveDraft(ctx context.Context, tx pgx.Tx, seriesID string, date *entity.Event, performerIDs []string) error {
	draft := draftOf(seriesID, date, performerIDs)
	if date.NamedEventID != "" {
		named, err := lockNamedEvent(ctx, tx, date)
		if err != nil {
			return err
		}
		named.Draft = draft
		return saveEventDraft(ctx, tx, named)
	}

	id := date.ID
	if id == "" {
		id = entity.NewID()
	}
	if _, err := tx.Exec(ctx, insertPreparedEventQuery,
		id, date.VenueID, date.LocalDate, draft.SeriesID, draft.ListedVenueName,
		timeOfDayText(draft.StartTime), timeOfDayText(draft.OpenTime), draft.PerAccountLimit,
	); err != nil {
		return identityError(err, "failed to insert draft event", slog.String("series_id", seriesID))
	}
	if _, err := tx.Exec(ctx, insertConcertRowQuery, id); err != nil {
		return toAppErr(err, "failed to insert concert of draft event", slog.String("event_id", id))
	}
	return setDraftPerformers(ctx, tx, id, performerIDs)
}

// saveEventDraft writes the event with its EventDraft and the draft's
// performers.
func saveEventDraft(ctx context.Context, tx pgx.Tx, e *entity.Event) error {
	if err := writeEventRow(ctx, tx, e); err != nil {
		return identityError(err, "failed to save the event draft", slog.String("event_id", e.ID))
	}
	return setDraftPerformers(ctx, tx, e.ID, e.Draft.ArtistIDs)
}

// lockNamedEvent locks the discovered event a date says it is, and checks that
// it can be prepared. Its Series is locked first and without waiting: a
// removal or a merge locks the Series before the event.
func lockNamedEvent(ctx context.Context, tx pgx.Tx, date *entity.Event) (*entity.Event, error) {
	attr := slog.String("event_id", date.NamedEventID)
	ids := []string{date.NamedEventID}
	seriesIDs, err := collectIDs(ctx, tx, mergedSeriesQuery, ids)
	if err != nil {
		return nil, toAppErr(err, "failed to read the named event's series", attr)
	}
	if _, err := tx.Exec(ctx, lockMergedSeriesQuery, seriesIDs); err != nil {
		return nil, toAppErr(err, "failed to lock the named event's series", attr)
	}
	events, err := lockEvents(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	named := events[date.NamedEventID]
	if named == nil {
		return nil, apperr.New(codes.FailedPrecondition, "the named event does not exist", attr)
	}
	if err := named.CheckNamedByDraft(date); err != nil {
		return nil, err
	}
	return named, nil
}

// setPerformers makes the given artists the performers of one concert.
func setPerformers(ctx context.Context, tx pgx.Tx, eventID string, performerIDs []string) error {
	if _, err := tx.Exec(ctx, dropOtherPerformersQuery, eventID, performerIDs); err != nil {
		return toAppErr(err, "failed to drop performers", slog.String("event_id", eventID))
	}
	if _, err := tx.Exec(ctx, addPerformersQuery, eventID, performerIDs); err != nil {
		return toAppErr(err, "failed to add performers", slog.String("event_id", eventID))
	}
	return nil
}

// eventsOf returns the events of byID that ids name.
func eventsOf(byID map[string]*entity.Event, ids []string) []*entity.Event {
	events := make([]*entity.Event, 0, len(ids))
	for _, id := range ids {
		events = append(events, byID[id])
	}
	return events
}

// discardDrafts discards the EventDrafts of events. Those only their Organizer
// knows go first: discarding one removes it, and a discovered event is judged
// on the events the whole change leaves (entity.Event.Discarded). Judged
// beside one that is about to go, it would take its EventDraft's start time and
// show fans what was never published.
func discardDrafts(ctx context.Context, tx pgx.Tx, events []*entity.Event) error {
	for _, outsideCatalog := range []bool{true, false} {
		for _, e := range events {
			if e.OutsideCatalog != outsideCatalog {
				continue
			}
			if err := discardDraft(ctx, tx, e); err != nil {
				return err
			}
		}
	}
	return nil
}

// discardDraft discards the event's EventDraft (components/entity/event-draft
// "Discarding keeps what discovery found"), judged on the other events at its
// Venue and date as tx has left them. No Scanner is removed: only a PUBLISHED
// event can have one, and a PUBLISHED event has no EventDraft.
func discardDraft(ctx context.Context, tx pgx.Tx, e *entity.Event) error {
	attr := slog.String("event_id", e.ID)
	if e.OutsideCatalog {
		if _, err := tx.Exec(ctx, deletePreparedEventQuery, e.ID); err != nil {
			return toAppErr(err, "failed to remove draft event", attr)
		}
		return nil
	}
	others, err := queryEventRows(ctx, tx, eventsAtVenueAndDateQuery, "failed to read the events beside a discarded draft", e.VenueID, e.LocalDate)
	if err != nil {
		return err
	}
	list := make([]*entity.Event, 0, len(others))
	for _, o := range others {
		list = append(list, o)
	}
	kept, _ := e.Discarded(list)
	if _, err := tx.Exec(ctx, deleteStocksOfEventQuery, e.ID); err != nil {
		return toAppErr(err, "failed to remove the ticket stocks of a discarded draft", attr)
	}
	if err := writeEventRow(ctx, tx, &kept); err != nil {
		return identityError(err, "failed to discard the event draft", attr)
	}
	return setDraftPerformers(ctx, tx, e.ID, nil)
}

// CreateDraft persists a new first-party series and its EventDrafts in a
// single transaction.
//
// # Possible errors
//
//   - FailedPrecondition: a referenced row does not exist, a date names an
//     event that is not a free discovered event at its Venue and date, or
//     another event is in the way of a date.
//   - AlreadyExists: a series with the id exists.
//   - Unavailable: another change holds the named event's records.
func (r *SeriesRepository) CreateDraft(ctx context.Context, series *entity.Series, events []*entity.Event, performerArtistIDs []string) error {
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin transaction")
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, insertFirstPartySeriesQuery,
		series.ID, series.Title, string(series.Type), nullableString(series.SourceURL),
		series.Description, series.OrganizerID, visibilityString(series.Visibility),
	); err != nil {
		return toAppErr(err, "failed to insert first-party series", slog.String("series_id", series.ID))
	}
	for _, e := range events {
		if err := saveDraft(ctx, tx, series.ID, e, performerArtistIDs); err != nil {
			return err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return identityError(err, "failed to commit draft creation transaction")
	}
	return nil
}

// Update applies an organizer's edit to a first-party series in a single
// transaction. The identity rule is judged on what the whole edit leaves.
//
// # Possible errors
//
//   - InvalidArgument: a per-account limit breaks the Event rules.
//   - FailedPrecondition: the series is not first-party, a given id is not one
//     of its events, the Venue or date of a date fans already see changes, a
//     date names an event it cannot take, or another event is in the way.
//   - Unavailable: another change holds the named event's records.
func (r *SeriesRepository) Update(ctx context.Context, series *entity.Series, events []*entity.Event, performerArtistIDs []string) error {
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin transaction")
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockFirstPartySeries(ctx, tx, series.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, lockSeriesStocksQuery, series.ID); err != nil {
		return toAppErr(err, "failed to lock the draft ticket stocks", slog.String("series_id", series.ID))
	}
	locked, err := lockSeriesEvents(ctx, tx, series.ID)
	if err != nil {
		return err
	}
	plan, err := entity.PlanSeriesUpdate(locked.views, events)
	if err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, deferEventIdentityQuery); err != nil {
		return toAppErr(err, "failed to defer the event identity rule")
	}
	if _, err := tx.Exec(ctx, updateAuthoredSeriesQuery,
		series.ID, series.Title, string(series.Type), nullableString(series.SourceURL),
		series.Description, visibilityString(series.Visibility),
	); err != nil {
		return toAppErr(err, "failed to update series", slog.String("series_id", series.ID))
	}

	for _, edit := range plan.Edits {
		if err := applyEventEdit(ctx, tx, series.ID, edit, locked.stored, performerArtistIDs); err != nil {
			return err
		}
	}
	// Discards come last: whether an event can lose its EventDraft depends on
	// where the other events now are.
	if err := discardDrafts(ctx, tx, eventsOf(locked.stored, plan.Removed)); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return identityError(err, "failed to commit series update transaction")
	}
	return nil
}

// lockFirstPartySeries locks the series row for a write. It fails with
// FailedPrecondition when no first-party series has the id.
func lockFirstPartySeries(ctx context.Context, tx pgx.Tx, seriesID string) error {
	organizerID, err := lockSeriesForWrite(ctx, tx, seriesID)
	if errors.Is(err, apperr.ErrNotFound) || (err == nil && organizerID == nil) {
		return apperr.New(codes.FailedPrecondition, "no first-party series has the id", slog.String("series_id", seriesID))
	}
	return err
}

// applyEventEdit stores one edit of a series update: a new date, a changed
// EventDraft, or changed times of a PUBLISHED event, with the performers of
// the event it leaves. A CANCELLED event never changes.
func applyEventEdit(ctx context.Context, tx pgx.Tx, seriesID string, edit entity.EventEdit, stored map[string]*entity.Event, performerArtistIDs []string) error {
	given := edit.Given
	switch edit.Kind {
	case entity.EventEditAdd:
		added := *given
		added.ID = ""
		return saveDraft(ctx, tx, seriesID, &added, performerArtistIDs)
	case entity.EventEditDraft:
		return editDraft(ctx, tx, seriesID, given, stored[given.ID], performerArtistIDs)
	case entity.EventEditPublishedTimes:
		return editPublishedTimes(ctx, tx, given, stored[given.ID], performerArtistIDs)
	}
	return nil
}

// editDraft stores a changed DRAFT date. A date that names a discovered event
// becomes that event, which keeps the date's ticket stocks.
func editDraft(ctx context.Context, tx pgx.Tx, seriesID string, given, stored *entity.Event, performerArtistIDs []string) error {
	draft := draftOf(seriesID, given, performerArtistIDs)
	if given.PerAccountLimit == nil {
		draft.PerAccountLimit = stored.Draft.PerAccountLimit
	}
	if given.NamedEventID == "" || given.NamedEventID == given.ID {
		current := *stored
		// An event only the Organizer knows moves freely; one fans see was
		// checked not to.
		current.VenueID, current.LocalDate = given.VenueID, given.LocalDate
		current.Draft = draft
		return saveEventDraft(ctx, tx, &current)
	}
	if _, err := lockNamedEvent(ctx, tx, given); err != nil {
		return err
	}
	if err := mergeEvents(ctx, tx, given.ID, given.NamedEventID, func(source *entity.Event) {
		source.VenueID, source.LocalDate = given.VenueID, given.LocalDate
	}); err != nil {
		return err
	}
	events, err := lockEvents(ctx, tx, []string{given.NamedEventID})
	if err != nil {
		return err
	}
	named := events[given.NamedEventID]
	named.Draft = draft
	return saveEventDraft(ctx, tx, named)
}

// editPublishedTimes stores the performers and times of a PUBLISHED event. A
// discovered event it names is the same concert, and is merged into it first.
func editPublishedTimes(ctx context.Context, tx pgx.Tx, given, stored *entity.Event, performerArtistIDs []string) error {
	if err := setPerformers(ctx, tx, given.ID, performerArtistIDs); err != nil {
		return err
	}
	if given.NamedEventID != "" && given.NamedEventID != given.ID {
		at := *stored
		at.NamedEventID = given.NamedEventID
		if _, err := lockNamedEvent(ctx, tx, &at); err != nil {
			return err
		}
		if err := mergeEvents(ctx, tx, given.NamedEventID, given.ID, nil); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, updatePublishedEventTimesQuery, given.ID, timeOfDayText(given.StartTime), timeOfDayText(given.OpenTime)); err != nil {
		return identityError(err, "failed to update published event times", slog.String("event_id", given.ID))
	}
	return nil
}

// GetAuthored retrieves the full authored concert for one series: one
// Concert per event, each with its own performers.
func (r *SeriesRepository) GetAuthored(ctx context.Context, seriesID string) (*entity.Series, []*entity.Concert, error) {
	s, err := scanSeries(r.db.Pool.QueryRow(ctx, getSeriesQuery, seriesID).Scan)
	if err != nil {
		return nil, nil, toAppErr(err, "failed to get authored series", slog.String("series_id", seriesID))
	}

	events, err := r.queryAuthoredEvents(ctx, r.db.Pool, seriesID)
	if err != nil {
		return nil, nil, err
	}
	concerts := make([]*entity.Concert, len(events))
	byEvent := make(map[string]*entity.Concert, len(events))
	for i, e := range events {
		concerts[i] = &entity.Concert{Event: *e, Series: s}
		byEvent[e.ID] = concerts[i]
	}

	perfRows, err := r.db.Pool.Query(ctx, getAuthoredSeriesPerformersQuery, seriesID)
	if err != nil {
		return nil, nil, toAppErr(err, "failed to load authored performers", slog.String("series_id", seriesID))
	}
	defer perfRows.Close()

	for perfRows.Next() {
		var (
			eventID string
			a       entity.Artist
		)
		if err := perfRows.Scan(&eventID, &a.ID, &a.Name, &a.MBID); err != nil {
			return nil, nil, toAppErr(err, "failed to scan authored performer")
		}
		if c := byEvent[eventID]; c != nil {
			c.Artists = append(c.Artists, &a)
		}
	}
	if err := perfRows.Err(); err != nil {
		return nil, nil, toAppErr(err, "performers iteration ended with error")
	}
	return s, concerts, nil
}

// publishEvent applies the event's EventDraft to the event itself
// (components/entity/event-draft "Publishing applies the EventDraft"): no
// event is added, merged or removed.
func publishEvent(ctx context.Context, tx pgx.Tx, e *entity.Event) error {
	attr := slog.String("event_id", e.ID)
	next := e.PublishedFromDraft()
	if err := writeEventRow(ctx, tx, &next); err != nil {
		return identityError(err, "failed to publish event", attr)
	}
	if _, err := tx.Exec(ctx, insertConcertRowsQuery, []string{e.ID}); err != nil {
		return toAppErr(err, "failed to insert the concert of a published event", attr)
	}
	if _, err := tx.Exec(ctx, addPerformersQuery, e.ID, e.Draft.ArtistIDs); err != nil {
		return toAppErr(err, "failed to link performers to a published event", attr)
	}
	return setDraftPerformers(ctx, tx, e.ID, nil)
}

// PublishEvents publishes the given DRAFT events of a first-party series in a
// single transaction, and stores the share token in it when one is given.
//
// # Announces
//
// CONCERT.created once per performing Artist, carrying the Concerts made
// PUBLISHED in place at which it performs, with the Artist id as ce_subject,
// in the transaction of the publish, when the series is PUBLIC. Nothing for
// events discovery had already found, events published before, an UNLISTED
// series or a failure.
func (r *SeriesRepository) PublishEvents(ctx context.Context, seriesID string, eventIDs []string, token *string) ([]string, error) {
	if len(eventIDs) == 0 {
		return nil, apperr.New(codes.InvalidArgument, "at least one event must be given to publish")
	}

	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return nil, toAppErr(err, "failed to begin publish transaction")
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := lockSeriesForWrite(ctx, tx, seriesID); err != nil {
		return nil, err
	}
	if token != nil {
		if err := setFirstShareToken(ctx, tx, seriesID, *token); err != nil {
			return nil, err
		}
	}
	locked, err := lockSeriesEvents(ctx, tx, seriesID)
	if err != nil {
		return nil, err
	}
	if err := entity.CheckPublishable(locked.views, eventIDs); err != nil {
		return nil, err
	}

	var published []string
	for _, id := range eventIDs {
		prepared := locked.stored[id]
		if err := publishEvent(ctx, tx, prepared); err != nil {
			return nil, err
		}
		if prepared.OutsideCatalog {
			published = append(published, id)
		}
	}

	if _, err := tx.Exec(ctx, dropConcertCandidatesBySeriesQuery, seriesID); err != nil {
		return nil, toAppErr(err, "failed to drop concert candidates for series")
	}
	if err := r.announcePublished(ctx, tx, seriesID, published); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, toAppErr(err, "failed to commit publish transaction")
	}
	return published, nil
}

// setFirstShareToken gives a series its first share token inside the publish
// transaction. The caller holds the series row lock, which Update (a
// visibility change) and SetUnlistedToken (a rotation) also take, so the
// state checked here is the state the token is stored against.
// FailedPrecondition when the series is not UNLISTED or already has a token;
// AlreadyExists when another series holds the token.
func setFirstShareToken(ctx context.Context, tx pgx.Tx, seriesID, token string) error {
	attr := slog.String("series_id", seriesID)
	var visibility, current *string
	if err := tx.QueryRow(ctx, seriesShareStateQuery, seriesID).Scan(&visibility, &current); err != nil {
		return toAppErr(err, "failed to read the series share state", attr)
	}
	series := entity.Series{ID: seriesID, UnlistedToken: current}
	if visibility != nil {
		series.Visibility = new(entity.SeriesVisibility(*visibility))
	}
	if err := series.CheckFirstShareToken(); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, setUnlistedTokenQuery, seriesID, token); err != nil {
		return toAppErr(err, "failed to store the share token", attr)
	}
	return nil
}

// announcePublished records CONCERT.created, once per performing Artist, for
// the events made PUBLISHED in place, when the series is PUBLIC.
func (r *SeriesRepository) announcePublished(ctx context.Context, tx pgx.Tx, seriesID string, published []string) error {
	if len(published) == 0 {
		return nil
	}
	var visibility *string
	if err := tx.QueryRow(ctx, seriesVisibilityQuery, seriesID).Scan(&visibility); err != nil {
		return toAppErr(err, "failed to read the series visibility", slog.String("series_id", seriesID))
	}
	if visibility == nil || entity.SeriesVisibility(*visibility) != entity.SeriesVisibilityPublic {
		return nil
	}
	rows, err := tx.Query(ctx, performersOfEventsQuery, published)
	if err != nil {
		return toAppErr(err, "failed to read the performers of the published events", slog.String("series_id", seriesID))
	}
	byArtist := map[string][]string{}
	for rows.Next() {
		var artistID, eventID string
		if err := rows.Scan(&artistID, &eventID); err != nil {
			rows.Close()
			return toAppErr(err, "failed to scan a performer of a published event")
		}
		byArtist[artistID] = append(byArtist[artistID], eventID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return toAppErr(err, "failed to read the performers of the published events")
	}
	return announceNewConcerts(ctx, r.announcer, tx, byArtist)
}

// CancelEvents cancels the given events of a first-party series in a single
// transaction, and records EVENT.cancelled for each event it makes
// CANCELLED in it.
func (r *SeriesRepository) CancelEvents(ctx context.Context, seriesID string, eventIDs []string, now time.Time) ([]string, error) {
	if len(eventIDs) == 0 {
		return nil, apperr.New(codes.InvalidArgument, "at least one event must be given to cancel")
	}

	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return nil, toAppErr(err, "failed to begin cancel transaction")
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := lockSeriesForWrite(ctx, tx, seriesID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, lockSeriesStocksQuery, seriesID); err != nil {
		return nil, toAppErr(err, "failed to lock the draft ticket stocks", slog.String("series_id", seriesID))
	}
	locked, err := lockSeriesEvents(ctx, tx, seriesID)
	if err != nil {
		return nil, err
	}

	plan, err := entity.PlanCancel(locked.views, eventIDs, now)
	if err != nil {
		return nil, err
	}
	cancelled, removed := plan.Cancel, plan.Remove

	if len(cancelled) > 0 {
		if _, err := tx.Exec(ctx, cancelEventsQuery, cancelled); err != nil {
			return nil, toAppErr(err, "failed to cancel events", slog.String("series_id", seriesID))
		}
		announcements := make([]*entity.Event, 0, len(cancelled))
		for _, id := range cancelled {
			e := *locked.views[id]
			state := entity.PublishStateCancelled
			e.PublishState = &state
			// Venue was read only for its time zone; an announced Event
			// carries the venue's id alone.
			e.Venue = nil
			announcements = append(announcements, &e)
		}
		if err := announceAll(ctx, r.announcer, tx, entity.SubjectEventCancelled, announcements); err != nil {
			return nil, err
		}
	}
	if err := discardDrafts(ctx, tx, eventsOf(locked.stored, removed)); err != nil {
		return nil, err
	}
	// The cover image link cascades; the SeriesImage row and its objects stay,
	// as for any hard-deleted series (design D5).
	if _, err := tx.Exec(ctx, deleteEventlessSeriesQuery, seriesID); err != nil {
		return nil, toAppErr(err, "failed to remove the series left with no event", slog.String("series_id", seriesID))
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, toAppErr(err, "failed to commit cancel transaction")
	}
	return cancelled, nil
}

// nullableString maps an empty string to NULL.
func nullableString(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// visibilityString maps a series visibility to its column value.
func visibilityString(v *entity.SeriesVisibility) *string {
	if v == nil {
		return nil
	}
	s := string(*v)
	return &s
}
