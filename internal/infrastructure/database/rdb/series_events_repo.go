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

	// lockSeriesEventsQuery reads and locks every event of the series with
	// the fields a lifecycle write decides on, with its Venue's time zone, in
	// which its start is read. Only the event rows are locked.
	lockSeriesEventsQuery = `
		SELECT e.id, e.venue_id, e.local_event_date, e.local_start_time::text, e.local_open_time::text, e.publish_state, e.per_account_limit, v.time_zone
		FROM events e
		JOIN venues v ON v.id = e.venue_id
		WHERE e.series_id = $1
		FOR UPDATE OF e
	`

	insertAuthoredEventQuery = `
		INSERT INTO events (id, series_id, venue_id, listed_venue_name, local_event_date, local_start_time, local_open_time, publish_state, per_account_limit)
		VALUES ($1, $2, $3, $4, $5, $6::text::time, $7::text::time, 'DRAFT', $8)
	`

	insertConcertRowQuery = `
		INSERT INTO concerts (event_id) VALUES ($1)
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

	updateAuthoredSeriesQuery = `
		UPDATE series
		SET title = $2, type = $3, source_url = $4, description = $5, visibility = $6
		WHERE id = $1
	`

	updateDraftEventQuery = `
		UPDATE events
		SET venue_id = $2, listed_venue_name = $3, local_event_date = $4, local_start_time = $5::text::time, local_open_time = $6::text::time,
		    per_account_limit = COALESCE($7, per_account_limit)
		WHERE id = $1 AND publish_state = 'DRAFT'
	`

	updatePublishedEventTimesQuery = `
		UPDATE events
		SET local_start_time = $2::text::time, local_open_time = $3::text::time
		WHERE id = $1 AND publish_state = 'PUBLISHED'
	`

	deleteDraftEventsQuery = `
		DELETE FROM events WHERE id = ANY($1::uuid[]) AND publish_state = 'DRAFT'
	`

	// eventAtSlotQuery finds the event that holds a slot: the one event at
	// the venue, date and start time that is not DRAFT (uq_events_natural_key),
	// other than the event $4 itself, with its series' organizer.
	eventAtSlotQuery = `
		SELECT e.id, e.series_id, e.publish_state, s.organizer_id
		FROM events e
		JOIN series s ON s.id = e.series_id
		WHERE e.venue_id = $1
		  AND e.local_event_date = $2
		  AND e.local_start_time IS NOT DISTINCT FROM $3::text::time
		  AND e.id <> $4
		  AND ` + catalogEventCondition + `
		FOR UPDATE OF e
	`

	// moveTicketJourneysQuery moves the fans tracking event $1 onto event $2;
	// a fan who already tracks $2 keeps that journey.
	moveTicketJourneysQuery = `
		INSERT INTO ticket_journeys (user_id, event_id, status)
		SELECT user_id, $2, status FROM ticket_journeys WHERE event_id = $1
		ON CONFLICT DO NOTHING
	`

	// copyPerformersQuery adds the performers of concert $1 to concert $2.
	copyPerformersQuery = `
		INSERT INTO concert_artists (event_id, artist_id)
		SELECT $2, artist_id FROM concert_artists WHERE event_id = $1
		ON CONFLICT DO NOTHING
	`

	deleteEventByIDQuery = `
		DELETE FROM events WHERE id = $1
	`

	publishEventQuery = `
		UPDATE events SET publish_state = 'PUBLISHED' WHERE id = $1 AND publish_state = 'DRAFT'
	`

	// claimEventQuery moves a discovered event into the series as PUBLISHED.
	// It has no per-account limit, so it takes the draft's ($3).
	claimEventQuery = `
		UPDATE events SET series_id = $2, publish_state = 'PUBLISHED', per_account_limit = COALESCE(per_account_limit, $3)
		WHERE id = $1
	`

	cancelEventsQuery = `
		UPDATE events SET publish_state = 'CANCELLED'
		WHERE id = ANY($1::uuid[]) AND publish_state = 'PUBLISHED'
	`

	deleteEventlessSeriesQuery = `
		DELETE FROM series s
		WHERE s.id = $1 AND NOT EXISTS (SELECT 1 FROM events e WHERE e.series_id = s.id)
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

// lockSeriesEvents reads and locks every event of the series, keyed by id.
func lockSeriesEvents(ctx context.Context, tx pgx.Tx, seriesID string) (map[string]*entity.Event, error) {
	rows, err := tx.Query(ctx, lockSeriesEventsQuery, seriesID)
	if err != nil {
		return nil, toAppErr(err, "failed to lock series events", slog.String("series_id", seriesID))
	}
	defer rows.Close()

	events := make(map[string]*entity.Event)
	for rows.Next() {
		var (
			e         entity.Event
			state     sql.NullString
			limit     sql.NullInt32
			startText *string
			openText  *string
			timeZone  string
		)
		if err := rows.Scan(&e.ID, &e.VenueID, &e.LocalDate, &startText, &openText, &state, &limit, &timeZone); err != nil {
			return nil, toAppErr(err, "failed to scan series event")
		}
		e.StartTime = timeOfDayFromText(startText)
		e.OpenTime = timeOfDayFromText(openText)
		e.Venue = &entity.Venue{ID: e.VenueID, TimeZone: &timeZone}
		e.SeriesID = seriesID
		e.PublishState = nullPublishState(state)
		e.PerAccountLimit = optionalInt(limit)
		events[e.ID] = &e
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "series events iteration ended with error")
	}
	return events, nil
}

// insertDraftEvent stores one new DRAFT event of the series as a concert
// performed by the given artists.
func insertDraftEvent(ctx context.Context, tx pgx.Tx, seriesID string, e *entity.Event, performerIDs []string) error {
	limit := e.Limit()
	if _, err := tx.Exec(ctx, insertAuthoredEventQuery,
		e.ID, seriesID, e.VenueID, e.ListedVenueName, e.LocalDate, timeOfDayText(e.StartTime), timeOfDayText(e.OpenTime), limit,
	); err != nil {
		return toAppErr(err, "failed to insert draft event", slog.String("series_id", seriesID))
	}
	if _, err := tx.Exec(ctx, insertConcertRowQuery, e.ID); err != nil {
		return toAppErr(err, "failed to insert concert of draft event", slog.String("event_id", e.ID))
	}
	if _, err := tx.Exec(ctx, addPerformersQuery, e.ID, performerIDs); err != nil {
		return toAppErr(err, "failed to link performers to draft event", slog.String("event_id", e.ID))
	}
	return nil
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

// checkSlot returns the event that holds the slot, or nil when the slot is
// free. exceptID is the event being placed, which never holds its own slot.
func checkSlot(ctx context.Context, tx pgx.Tx, e *entity.Event, exceptID string) (*entity.SlotHolder, error) {
	var (
		h           entity.SlotHolder
		state       sql.NullString
		organizerID sql.NullString
	)
	err := tx.QueryRow(ctx, eventAtSlotQuery, e.VenueID, e.LocalDate, timeOfDayText(e.StartTime), exceptID).
		Scan(&h.EventID, &h.SeriesID, &state, &organizerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, toAppErr(err, "failed to read the event at the slot")
	}
	h.State = nullPublishState(state)
	if organizerID.Valid {
		h.OrganizerID = &organizerID.String
	}
	return &h, nil
}

// CreateDraft persists a new first-party series and its DRAFT events in a
// single transaction.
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
		if err := insertDraftEvent(ctx, tx, series.ID, e, performerArtistIDs); err != nil {
			return err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit draft creation transaction")
	}
	return nil
}

// Update applies an organizer's edit to a first-party series in a single
// transaction.
func (r *SeriesRepository) Update(ctx context.Context, series *entity.Series, events []*entity.Event, performerArtistIDs []string) error {
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin transaction")
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockFirstPartySeries(ctx, tx, series.ID); err != nil {
		return err
	}
	stored, err := lockSeriesEvents(ctx, tx, series.ID)
	if err != nil {
		return err
	}
	plan, err := entity.PlanSeriesUpdate(stored, events)
	if err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, updateAuthoredSeriesQuery,
		series.ID, series.Title, string(series.Type), nullableString(series.SourceURL),
		series.Description, visibilityString(series.Visibility),
	); err != nil {
		return toAppErr(err, "failed to update series", slog.String("series_id", series.ID))
	}

	for _, edit := range plan.Edits {
		if err := applyEventEdit(ctx, tx, series.ID, edit, performerArtistIDs); err != nil {
			return err
		}
	}

	if len(plan.Removed) > 0 {
		if _, err := tx.Exec(ctx, deleteDraftEventsQuery, plan.Removed); err != nil {
			return toAppErr(err, "failed to remove draft events", slog.String("series_id", series.ID))
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit series update transaction")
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

// applyEventEdit stores one edit of a series update: a new draft, a changed
// draft, or changed times of a PUBLISHED event, with the performers of the
// event it leaves. A CANCELLED event never changes.
func applyEventEdit(ctx context.Context, tx pgx.Tx, seriesID string, edit entity.EventEdit, performerArtistIDs []string) error {
	e := edit.Given
	switch edit.Kind {
	case entity.EventEditAdd:
		added := *e
		added.ID = entity.NewID()
		return insertDraftEvent(ctx, tx, seriesID, &added, performerArtistIDs)
	case entity.EventEditDraft:
		if _, err := tx.Exec(ctx, updateDraftEventQuery,
			e.ID, e.VenueID, e.ListedVenueName, e.LocalDate, timeOfDayText(e.StartTime), timeOfDayText(e.OpenTime), e.PerAccountLimit,
		); err != nil {
			return toAppErr(err, "failed to update draft event", slog.String("event_id", e.ID))
		}
	case entity.EventEditPublishedTimes:
		if edit.MovesSlot {
			moved := *edit.Stored
			moved.StartTime = e.StartTime
			if err := takeNewSlot(ctx, tx, &moved); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, updatePublishedEventTimesQuery, e.ID, timeOfDayText(e.StartTime), timeOfDayText(e.OpenTime)); err != nil {
			return toAppErr(err, "failed to update published event times", slog.String("event_id", e.ID))
		}
	default:
		return nil
	}
	return setPerformers(ctx, tx, e.ID, performerArtistIDs)
}

// publishDraft makes the draft PUBLISHED when its slot is free, and reports
// true. When the slot is held, by a PUBLISHED event of the series or by a
// discovered event the draft claims (keeping the discovered id, design D7), the
// draft is removed and it reports false.
func publishDraft(ctx context.Context, tx pgx.Tx, seriesID string, draft *entity.Event) (bool, error) {
	holder, err := checkSlot(ctx, tx, draft, draft.ID)
	if err != nil {
		return false, err
	}
	claim, err := draft.ClaimSlotPlan(seriesID, holder)
	if err != nil {
		return false, err
	}
	switch claim {
	case entity.SlotClaimPublish:
		if _, err := tx.Exec(ctx, publishEventQuery, draft.ID); err != nil {
			return false, toAppErr(err, "failed to publish event", slog.String("event_id", draft.ID))
		}
		return true, nil
	case entity.SlotClaimDiscovered:
		if _, err := tx.Exec(ctx, claimEventQuery, holder.EventID, seriesID, draft.Limit()); err != nil {
			return false, toAppErr(err, "failed to claim event", slog.String("event_id", holder.EventID))
		}
		if _, err := tx.Exec(ctx, copyPerformersQuery, draft.ID, holder.EventID); err != nil {
			return false, toAppErr(err, "failed to link performers to claimed event", slog.String("event_id", holder.EventID))
		}
	}
	if _, err := tx.Exec(ctx, deleteEventByIDQuery, draft.ID); err != nil {
		return false, toAppErr(err, "failed to remove the draft of a held slot", slog.String("event_id", draft.ID))
	}
	return false, nil
}

// takeNewSlot prepares a PUBLISHED event to take the slot of its new start
// time (design D8): a discovered event there is merged into it, so its fans
// track the PUBLISHED event and its performers join; a first-party event there
// fails with FailedPrecondition.
func takeNewSlot(ctx context.Context, tx pgx.Tx, e *entity.Event) error {
	holder, err := checkSlot(ctx, tx, e, e.ID)
	if err != nil {
		return err
	}
	merge, err := e.SlotMergePlan(holder)
	if err != nil || merge == nil {
		return err
	}
	if _, err := tx.Exec(ctx, moveTicketJourneysQuery, merge.EventID, e.ID); err != nil {
		return toAppErr(err, "failed to move ticket journeys", slog.String("event_id", merge.EventID))
	}
	if _, err := tx.Exec(ctx, copyPerformersQuery, merge.EventID, e.ID); err != nil {
		return toAppErr(err, "failed to copy performers", slog.String("event_id", merge.EventID))
	}
	if _, err := tx.Exec(ctx, deleteEventByIDQuery, merge.EventID); err != nil {
		return toAppErr(err, "failed to remove the merged discovered event", slog.String("event_id", merge.EventID))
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

// PublishEvents publishes the given DRAFT events of a first-party series in a
// single transaction, and stores the share token in it when one is given.
//
// # Announces
//
// CONCERT.created once per performing Artist, carrying the Concerts made
// PUBLISHED in place at which it performs, with the Artist id as ce_subject,
// in the transaction of the publish, when the series is PUBLIC. Nothing for
// claimed events, events published before, an UNLISTED series or a failure.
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
	stored, err := lockSeriesEvents(ctx, tx, seriesID)
	if err != nil {
		return nil, err
	}
	if err := entity.CheckPublishable(stored, eventIDs); err != nil {
		return nil, err
	}

	var published []string
	for _, id := range eventIDs {
		draft := stored[id]
		ok, err := publishDraft(ctx, tx, seriesID, draft)
		if err != nil {
			return nil, err
		}
		if ok {
			published = append(published, draft.ID)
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
	stored, err := lockSeriesEvents(ctx, tx, seriesID)
	if err != nil {
		return nil, err
	}

	plan, err := entity.PlanCancel(stored, eventIDs, now)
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
			e := *stored[id]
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
	if len(removed) > 0 {
		if _, err := tx.Exec(ctx, deleteDraftEventsQuery, removed); err != nil {
			return nil, toAppErr(err, "failed to remove draft events", slog.String("series_id", seriesID))
		}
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
