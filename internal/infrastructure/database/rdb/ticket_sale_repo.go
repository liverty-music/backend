package rdb

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// TicketSaleRepository implements entity.TicketSaleRepository for PostgreSQL.
// A sale is read in two statements: its ticket_sales row, then the events it
// names in ticket_sale_events.
type TicketSaleRepository struct {
	db        *Database
	announcer Announcer
}

// Compile-time interface compliance check.
var _ entity.TicketSaleRepository = (*TicketSaleRepository)(nil)

// rowQuerier is what reading a sale needs from a pool or a transaction.
type rowQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ticketSaleColumns selects a ticket_sales row (aliased ts). The window is
// stored as wall-clock times in the sale's time zone and read back as such;
// the instants are computed in Go.
const ticketSaleColumns = `
	ts.id, ts.series_id, ts.name, ts.method, ts.time_zone, ts.local_start_time, ts.local_end_time,
	ts.verification_requirement, ts.find_time, ts.result_date, ts.series_wide
`

// saleStartInstant and saleEndInstant are the instants of a sale's window as
// PostgreSQL computes them. A wall-clock time that occurs twice, because the
// clocks go back, means the earlier instant, as in
// [entity.LocalDateTimeInstant]; AT TIME ZONE alone takes the later one. The
// earlier reading uses the offset of the day before, and counts only when it
// shows the same wall-clock time in the zone, whatever size the clock change
// has.
const (
	saleStartInstant = `(CASE WHEN (((ts.local_start_time - interval '24 hours') AT TIME ZONE ts.time_zone) + interval '24 hours') AT TIME ZONE ts.time_zone = ts.local_start_time
		THEN LEAST((((ts.local_start_time - interval '24 hours') AT TIME ZONE ts.time_zone) + interval '24 hours'), (ts.local_start_time AT TIME ZONE ts.time_zone))
		ELSE (ts.local_start_time AT TIME ZONE ts.time_zone) END)`
	saleEndInstant = `(CASE WHEN (((ts.local_end_time - interval '24 hours') AT TIME ZONE ts.time_zone) + interval '24 hours') AT TIME ZONE ts.time_zone = ts.local_end_time
		THEN LEAST((((ts.local_end_time - interval '24 hours') AT TIME ZONE ts.time_zone) + interval '24 hours'), (ts.local_end_time AT TIME ZONE ts.time_zone))
		ELSE (ts.local_end_time AT TIME ZONE ts.time_zone) END)`
)

const (
	ticketSaleInsertQuery = `
		INSERT INTO ticket_sales (
			id, series_id, name, method, time_zone, local_start_time, local_end_time, verification_requirement
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
	`
	// ticketSaleEventInsertQuery names the event only when it is an event of
	// the sale's Series ($3); another event inserts no row.
	ticketSaleEventInsertQuery = `
		INSERT INTO ticket_sale_events (ticket_sale_id, event_id)
		SELECT $1, e.id FROM events e WHERE e.id = $2 AND COALESCE(e.draft_series_id, e.series_id) = $3
	`
	// ticketSaleEventsLockQuery reads the events in $1 that still exist with
	// their series, and locks them so none is deleted before the sale commits.
	// The order is by id, as Concert.Merge locks its events, so lockers cannot deadlock.
	ticketSaleEventsLockQuery  = `SELECT id, COALESCE(draft_series_id, series_id) FROM events WHERE id = ANY($1::uuid[]) ORDER BY id FOR SHARE`
	ticketSaleEventExistsQuery = `SELECT EXISTS (SELECT 1 FROM events WHERE id = $1)`
	ticketSaleGetQuery         = `SELECT ` + ticketSaleColumns + ` FROM ticket_sales ts WHERE ts.id = $1`
	// ticketSaleListByEventQuery returns each sale naming the event once,
	// ordered by start time.
	ticketSaleListByEventQuery = `
		SELECT ` + ticketSaleColumns + ` FROM ticket_sales ts
		JOIN ticket_sale_events tse ON tse.ticket_sale_id = ts.id
		WHERE tse.event_id = $1
		ORDER BY ` + saleStartInstant + `, ts.id
	`
	// ticketSaleListDueForDrawQuery returns the Organizer's Lottery sales
	// that ended at or before $1, the instant entity.LotteryDrawDelay before
	// now, and still have an Entered entry. A discovered sale has no entry.
	// This bound is not widened: lotteryEntryInsertQuery accepts entries until
	// this same SQL end, so a sale is drawn only once the database refuses
	// entries and, filtered again by the repository, the application's
	// instant has passed too.
	ticketSaleListDueForDrawQuery = `
		SELECT ` + ticketSaleColumns + ` FROM ticket_sales ts
		WHERE ts.method = 2 AND ` + saleEndInstant + ` <= $1 AND ts.find_time IS NULL
		  AND EXISTS (SELECT 1 FROM lottery_entries le WHERE le.ticket_sale_id = ts.id AND le.state = 1)
		ORDER BY ` + saleEndInstant + `, ts.id
	`
	ticketSaleListBySeriesQuery = `
		SELECT ` + ticketSaleColumns + ` FROM ticket_sales ts
		WHERE ts.series_id = $1
		ORDER BY ` + saleStartInstant + `, ts.id
	`
	// ticketSaleListWithPendingMilestonesQuery returns the sales that open
	// within the lookahead ($1 seconds) and whose end is no further back than
	// the lookback ($2 seconds), both widened by a day (the repository applies
	// the exact bounds). An Organizer's sale is returned only while its Series is Published, that
	// is while one of its events is PUBLISHED.
	ticketSaleListWithPendingMilestonesQuery = `
		SELECT ` + ticketSaleColumns + ` FROM ticket_sales ts
		WHERE ` + saleStartInstant + ` <= NOW() + make_interval(days => 1, secs => $1)
		  AND ` + saleEndInstant + ` >= NOW() - make_interval(days => 1, secs => $2)
		  AND (ts.find_time IS NOT NULL OR EXISTS (
		        SELECT 1 FROM events e WHERE e.series_id = ts.series_id AND e.publish_state = 'PUBLISHED'))
		ORDER BY ` + saleStartInstant + `, ts.id
	`
	// ticketSaleUpsertDiscoveredQuery stores a discovered sale in one
	// statement. The SELECT from series yields no row when the series does
	// not exist or has an Organizer, so nothing is written and no row is
	// returned. A known discovered sale with the same series, method and start
	// date in the sale's time zone (uq_ticket_sales_discovered_convergence)
	// gets the new name, time zone and times and keeps its id, series, method
	// find_time, series_wide and, through the events it names, its events
	// (ticketSaleTakeDiscoveredQuery decides when it takes the found ones). It takes the new result date when there is one; otherwise
	// it keeps the stored one while it is no earlier than the local day of the
	// new end time, and clears it once a later end time makes it impossible.
	// xmax = 0 is true only for a freshly inserted row.
	ticketSaleUpsertDiscoveredQuery = `
		INSERT INTO ticket_sales (
			id, series_id, name, method, time_zone, local_start_time, local_end_time,
			verification_requirement, find_time, result_date, series_wide
		)
		SELECT $1, s.id, $3, $4, $5, $6, $7, 0, NOW(), $8::date, $9
		FROM series s WHERE s.id = $2 AND s.organizer_id IS NULL
		ON CONFLICT (series_id, method, sale_start_local_date) WHERE find_time IS NOT NULL DO UPDATE
		SET name             = EXCLUDED.name,
		    time_zone        = EXCLUDED.time_zone,
		    local_start_time = EXCLUDED.local_start_time,
		    local_end_time   = EXCLUDED.local_end_time,
		    result_date      = CASE
		        WHEN EXCLUDED.result_date IS NOT NULL THEN EXCLUDED.result_date
		        WHEN ticket_sales.result_date >= EXCLUDED.local_end_time::date THEN ticket_sales.result_date
		    END
		RETURNING id, (xmax = 0) AS inserted
	`
	// ticketSaleTakeDiscoveredQuery makes the known discovered sale $1, when it
	// is for no event (not series-wide and naming no event), take the
	// series-wide attribute $2 of the sale found again, and returns its id
	// only then. The caller stores the events the found sale names.
	ticketSaleTakeDiscoveredQuery = `
		UPDATE ticket_sales ts SET series_wide = $2
		WHERE ts.id = $1 AND NOT ts.series_wide
		  AND NOT EXISTS (SELECT 1 FROM ticket_sale_events tse WHERE tse.ticket_sale_id = ts.id)
		RETURNING ts.id
	`
	// ticketSaleEventsOfSalesQuery returns the events the sales in $1 name.
	ticketSaleEventsOfSalesQuery = `
		SELECT ticket_sale_id, event_id FROM ticket_sale_events
		WHERE ticket_sale_id = ANY($1::uuid[])
		ORDER BY ticket_sale_id, event_id
	`
	ticketSaleSetWindowQuery = `
		UPDATE ticket_sales SET time_zone = $2, local_start_time = $3, local_end_time = $4 WHERE id = $1
	`
	// ticketSaleSetVerificationRequirementQuery changes the sale only before
	// its start time by the database clock, read when the statement runs.
	ticketSaleSetVerificationRequirementQuery = `
		UPDATE ticket_sales ts SET verification_requirement = $2
		WHERE ts.id = $1 AND clock_timestamp() < ` + saleStartInstant + `
	`
)

// NewTicketSaleRepository creates a new ticket sale repository instance.
func NewTicketSaleRepository(db *Database, announcer Announcer) *TicketSaleRepository {
	return &TicketSaleRepository{db: db, announcer: announcer}
}

// Create stores the Organizer's sale and the events it names in one
// transaction.
func (r *TicketSaleRepository) Create(ctx context.Context, sale *entity.TicketSale) (*entity.TicketSale, error) {
	if sale == nil {
		return nil, apperr.New(codes.InvalidArgument, "ticket sale must not be nil")
	}
	if err := sale.Validate(); err != nil {
		return nil, err
	}
	attrs := []slog.Attr{slog.String("ticket_sale_id", string(sale.ID)), slog.String("series_id", sale.SeriesID)}

	if sale.IsDiscovered() {
		return nil, apperr.New(codes.InvalidArgument, "a discovered sale is stored with UpsertDiscovered", attrs...)
	}

	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return nil, toAppErr(err, "failed to begin ticket sale create", attrs...)
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, ticketSaleInsertQuery,
		string(sale.ID), sale.SeriesID, sale.Name, int16(sale.Method), sale.TimeZone,
		entity.CivilTime(sale.SaleStartTime, sale.Location()), entity.CivilTime(sale.SaleEndTime, sale.Location()),
		int16(sale.VerificationRequirement),
	); err != nil {
		return nil, toAppErr(err, "failed to insert ticket sale", attrs...)
	}
	for _, eventID := range sale.EventIDs {
		eventAttrs := append(attrs, slog.String("event_id", eventID))
		tag, err := tx.Exec(ctx, ticketSaleEventInsertQuery, string(sale.ID), eventID, sale.SeriesID)
		if err != nil {
			return nil, toAppErr(err, "failed to insert the sale's event", eventAttrs...)
		}
		if tag.RowsAffected() == 0 {
			var exists bool
			if err := tx.QueryRow(ctx, ticketSaleEventExistsQuery, eventID).Scan(&exists); err != nil {
				return nil, toAppErr(err, "failed to read the sale's event", eventAttrs...)
			}
			if !exists {
				return nil, apperr.New(codes.FailedPrecondition, "a named event does not exist", eventAttrs...)
			}
			return nil, apperr.New(codes.InvalidArgument, "a named event is not an event of the sale's series", eventAttrs...)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, toAppErr(err, "failed to commit ticket sale create", attrs...)
	}

	r.db.logger.Info(ctx, "ticket sale created",
		slog.String("entityType", "ticket_sale"),
		slog.String("ticket_sale_id", string(sale.ID)),
		slog.Int("event_count", len(sale.EventIDs)),
	)
	return r.Get(ctx, sale.ID)
}

// Get returns the sale with the events it names.
func (r *TicketSaleRepository) Get(ctx context.Context, id entity.TicketSaleID) (*entity.TicketSale, error) {
	sale, err := getTicketSale(ctx, r.db.Pool, id)
	if err != nil {
		return nil, toAppErr(err, "failed to get ticket sale", slog.String("ticket_sale_id", string(id)))
	}
	return sale, nil
}

// ListByEvent returns every sale naming the event, ordered by start time.
func (r *TicketSaleRepository) ListByEvent(ctx context.Context, eventID string) ([]*entity.TicketSale, error) {
	sales, err := listTicketSales(ctx, r.db.Pool, ticketSaleListByEventQuery, eventID)
	if err != nil {
		return nil, toAppErr(err, "failed to list ticket sales by event", slog.String("event_id", eventID))
	}
	return sales, nil
}

// ListDueForDraw returns every Organizer's Lottery sale that ended at least
// entity.LotteryDrawDelay before now and still has an Entered entry.
func (r *TicketSaleRepository) ListDueForDraw(ctx context.Context, now time.Time) ([]*entity.TicketSale, error) {
	endedBy := now.Add(-entity.LotteryDrawDelay)
	sales, err := listTicketSales(ctx, r.db.Pool, ticketSaleListDueForDrawQuery, endedBy)
	if err != nil {
		return nil, toAppErr(err, "failed to list ticket sales due for draw")
	}
	return slices.DeleteFunc(sales, func(s *entity.TicketSale) bool { return !s.DrawDueAt(now) }), nil
}

// UpsertDiscovered stores a discovered sale, converging on the known
// discovered sale with the same series, method and start date in the sale's
// time zone. A new sale names the events the found sale names, or is
// series-wide as it is; a known sale keeps the events it names and whether it
// is series-wide, except that a sale that is for no event takes the found
// sale's.
//
// # Announces
//
// TICKET_SALE.discovered with the TicketSale, in the transaction of the
// insert, when it creates the sale (Inserted). Nothing when it updates or
// skips one.
func (r *TicketSaleRepository) UpsertDiscovered(ctx context.Context, found *entity.DiscoveredTicketSale, now time.Time) (entity.TicketSaleID, entity.UpsertOutcome, error) {
	attrs := []slog.Attr{}
	if found != nil {
		attrs = append(attrs, slog.String("series_id", found.SeriesID))
	}
	if skip, err := r.checkDiscovered(ctx, found, now, attrs); skip || err != nil {
		return "", entity.UpsertOutcomeSkipped, err
	}

	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return "", entity.UpsertOutcomeSkipped, toAppErr(err, "failed to begin discovered sale upsert", attrs...)
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(ctx) }()

	// The Series is locked first, then the events, then the sale's row: the
	// order of an event's removal, so a re-discovery and a removal cannot wait
	// on each other. A named event of another series
	// fails the call whether the sale is new or known; an event that is gone
	// is left out.
	if err := keepSeries(ctx, tx, found.SeriesID); err != nil {
		return "", entity.UpsertOutcomeSkipped, err
	}
	ownEvents, err := lockDiscoveredEvents(ctx, tx, found, attrs)
	if err != nil {
		return "", entity.UpsertOutcomeSkipped, err
	}

	var (
		id       string
		inserted bool
	)
	err = tx.QueryRow(ctx, ticketSaleUpsertDiscoveredQuery,
		entity.NewID(),
		found.SeriesID,
		found.Name,
		int16(found.Method),
		found.TimeZone,
		entity.CivilTime(found.SaleStartTime, found.Location()),
		entity.CivilTime(found.SaleEndTime, found.Location()),
		found.ResultDate,
		found.SeriesWide,
	).Scan(&id, &inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", entity.UpsertOutcomeSkipped, apperr.New(codes.FailedPrecondition,
			"series does not exist or has an Organizer", attrs...)
	}
	if err != nil {
		return "", entity.UpsertOutcomeSkipped, toAppErr(err, "failed to upsert discovered ticket sale", attrs...)
	}
	outcome, err := r.storeEvents(ctx, tx, id, inserted, found, ownEvents, attrs)
	if err != nil || outcome == entity.UpsertOutcomeSkipped {
		return "", entity.UpsertOutcomeSkipped, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", entity.UpsertOutcomeSkipped, toAppErr(err, "failed to commit discovered sale upsert", attrs...)
	}
	return entity.TicketSaleID(id), outcome, nil
}

// storeEvents stores what the found sale says the sale id is for, in the
// transaction of the upsert, and returns the outcome: Inserted after it stores
// and announces a new sale, Skipped when every event a new sale named is gone
// (the insert is rolled back), and Updated for a known sale, which takes the
// found sale's events and attribute only when it is for no event.
func (r *TicketSaleRepository) storeEvents(ctx context.Context, tx pgx.Tx, id string, inserted bool, found *entity.DiscoveredTicketSale, ownEvents []string, attrs []slog.Attr) (entity.UpsertOutcome, error) {
	if !inserted {
		if found.SeriesWide || len(ownEvents) > 0 {
			if err := takeDiscovered(ctx, tx, id, found, ownEvents, attrs); err != nil {
				return entity.UpsertOutcomeSkipped, err
			}
		}
		return entity.UpsertOutcomeUpdated, nil
	}
	if len(found.EventIDs) > 0 && len(ownEvents) == 0 {
		r.db.logger.Info(ctx, "ticket_sale_repo: skipping discovered sale whose named events no longer exist", attrs...)
		return entity.UpsertOutcomeSkipped, nil
	}
	if err := r.storeAndAnnounceNew(ctx, tx, id, found.SeriesID, ownEvents, attrs); err != nil {
		return entity.UpsertOutcomeSkipped, err
	}
	return entity.UpsertOutcomeInserted, nil
}

// checkDiscovered validates the found sale before anything is read or written.
// It reports skip for a sale whose start or end the pages do not give, which is
// not stored.
func (r *TicketSaleRepository) checkDiscovered(ctx context.Context, found *entity.DiscoveredTicketSale, now time.Time, attrs []slog.Attr) (skip bool, err error) {
	if found == nil {
		return false, apperr.New(codes.InvalidArgument, "discovered sale must not be nil")
	}
	if found.SeriesID == "" {
		return false, apperr.New(codes.InvalidArgument, "discovered sale must name a series")
	}
	if !found.IsStorable() {
		r.db.logger.Info(ctx, "ticket_sale_repo: skipping discovered sale without a start or end time", attrs...)
		return true, nil
	}
	return false, found.Validate(now)
}

// takeDiscovered gives the known discovered sale id what the found sale says
// it is for when the known sale is for no event, which deleting or merging away
// every event it named leaves: it becomes series-wide when the found sale is,
// or names the events the found sale names, which are the ones that still
// exist. A sale that names events or is series-wide keeps them.
func takeDiscovered(ctx context.Context, tx pgx.Tx, id string, found *entity.DiscoveredTicketSale, ownEvents []string, attrs []slog.Attr) error {
	var taken string
	err := tx.QueryRow(ctx, ticketSaleTakeDiscoveredQuery, id, found.SeriesWide).Scan(&taken)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return toAppErr(err, "failed to give a discovered sale the events it is for", attrs...)
	}
	for _, eventID := range ownEvents {
		if _, err := tx.Exec(ctx, ticketSaleEventInsertQuery, id, eventID, found.SeriesID); err != nil {
			return toAppErr(err, "failed to insert the discovered sale's event", append(attrs, slog.String("event_id", eventID))...)
		}
	}
	return nil
}

// storeAndAnnounceNew stores the events of the newly inserted discovered sale
// id and announces the sale, in the transaction of the insert.
func (r *TicketSaleRepository) storeAndAnnounceNew(ctx context.Context, tx pgx.Tx, id, seriesID string, eventIDs []string, attrs []slog.Attr) error {
	for _, eventID := range eventIDs {
		if _, err := tx.Exec(ctx, ticketSaleEventInsertQuery, id, eventID, seriesID); err != nil {
			return toAppErr(err, "failed to insert the discovered sale's event", append(attrs, slog.String("event_id", eventID))...)
		}
	}
	sale, err := getTicketSale(ctx, tx, entity.TicketSaleID(id))
	if err != nil {
		return toAppErr(err, "failed to read the discovered sale", attrs...)
	}
	return announce(ctx, r.announcer, tx, entity.SubjectTicketSaleDiscovered, sale)
}

// lockDiscoveredEvents returns the events the found sale names that still
// exist, and locks them until tx ends so none is deleted before the sale
// commits. The search takes about a minute, so an event it was given may have
// been merged or deleted since: such an event is left out of the result.
//
// # Possible errors
//
//   - FailedPrecondition: a named event is an event of another series.
func lockDiscoveredEvents(ctx context.Context, tx pgx.Tx, found *entity.DiscoveredTicketSale, attrs []slog.Attr) ([]string, error) {
	if len(found.EventIDs) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, ticketSaleEventsLockQuery, found.EventIDs)
	if err != nil {
		return nil, toAppErr(err, "failed to read the events of the discovered sale", attrs...)
	}
	type eventSeries struct{ id, seriesID string }
	existing, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (eventSeries, error) {
		var e eventSeries
		return e, row.Scan(&e.id, &e.seriesID)
	})
	if err != nil {
		return nil, toAppErr(err, "failed to read the events of the discovered sale", attrs...)
	}
	own := make([]string, 0, len(existing))
	for _, e := range existing {
		if e.seriesID != found.SeriesID {
			return nil, apperr.New(codes.FailedPrecondition, "a named event is not an event of the sale's series",
				append(attrs, slog.String("event_id", e.id))...)
		}
		own = append(own, e.id)
	}
	return own, nil
}

// ListBySeries returns every sale of the series, earliest start first.
func (r *TicketSaleRepository) ListBySeries(ctx context.Context, seriesID string) ([]*entity.TicketSale, error) {
	if seriesID == "" {
		return nil, apperr.New(codes.InvalidArgument, "series ID must not be empty")
	}
	sales, err := listTicketSales(ctx, r.db.Pool, ticketSaleListBySeriesQuery, seriesID)
	if err != nil {
		return nil, toAppErr(err, "failed to list ticket sales by series", slog.String("series_id", seriesID))
	}
	return sales, nil
}

// ListWithPendingMilestones returns the sales with a reminder milestone
// still pending or just past.
func (r *TicketSaleRepository) ListWithPendingMilestones(ctx context.Context, now time.Time, lookahead, lookback time.Duration) ([]*entity.TicketSale, error) {
	if lookahead <= 0 {
		return nil, apperr.New(codes.InvalidArgument, "lookahead must be positive")
	}
	if lookback < 0 {
		return nil, apperr.New(codes.InvalidArgument, "lookback must not be negative")
	}
	sales, err := listTicketSales(ctx, r.db.Pool, ticketSaleListWithPendingMilestonesQuery,
		lookahead.Seconds(), lookback.Seconds())
	if err != nil {
		return nil, toAppErr(err, "failed to list ticket sales with pending milestones",
			slog.Float64("lookahead_secs", lookahead.Seconds()),
			slog.Float64("lookback_secs", lookback.Seconds()),
		)
	}
	return slices.DeleteFunc(sales, func(s *entity.TicketSale) bool {
		return !s.HasPendingMilestoneAt(now, lookahead, lookback)
	}), nil
}

// SetWindow stores the sale's new window after checking it against the
// sale's method.
func (r *TicketSaleRepository) SetWindow(ctx context.Context, id entity.TicketSaleID, timeZone string, saleStart, saleEnd time.Time) (*entity.TicketSale, error) {
	attrs := []slog.Attr{slog.String("ticket_sale_id", string(id))}
	current, err := r.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	moved := *current
	moved.TimeZone, moved.SaleStartTime, moved.SaleEndTime = timeZone, saleStart, saleEnd
	if err := moved.Validate(); err != nil {
		return nil, err
	}
	loc := moved.Location()
	tag, err := r.db.Pool.Exec(ctx, ticketSaleSetWindowQuery, string(id), timeZone, entity.CivilTime(saleStart, loc), entity.CivilTime(saleEnd, loc))
	if err != nil {
		return nil, toAppErr(err, "failed to set ticket sale window", attrs...)
	}
	if tag.RowsAffected() == 0 {
		return nil, apperr.New(codes.NotFound, "ticket sale not found", attrs...)
	}
	return r.Get(ctx, id)
}

// SetVerificationRequirement sets the sale's verification requirement while
// the sale has not opened by the database clock.
func (r *TicketSaleRepository) SetVerificationRequirement(ctx context.Context, id entity.TicketSaleID, req entity.VerificationRequirement) (*entity.TicketSale, error) {
	if id == "" {
		return nil, apperr.New(codes.InvalidArgument, "ticket sale ID must not be empty")
	}
	attrs := []slog.Attr{slog.String("ticket_sale_id", string(id))}
	tag, err := r.db.Pool.Exec(ctx, ticketSaleSetVerificationRequirementQuery, string(id), int16(req))
	if err != nil {
		return nil, toAppErr(err, "failed to update ticket sale verification requirement", attrs...)
	}
	if tag.RowsAffected() == 0 {
		if _, err := r.Get(ctx, id); err != nil {
			return nil, err
		}
		return nil, apperr.New(codes.FailedPrecondition, "the verification requirement cannot change once the sale has opened", attrs...)
	}
	r.db.logger.Info(ctx, "ticket sale verification requirement updated",
		slog.String("ticket_sale_id", string(id)),
		slog.Int("verification_requirement", int(req)),
	)
	return r.Get(ctx, id)
}

// getTicketSale reads one sale with its events.
func getTicketSale(ctx context.Context, q rowQuerier, id entity.TicketSaleID) (*entity.TicketSale, error) {
	sales, err := listTicketSales(ctx, q, ticketSaleGetQuery, string(id))
	if err != nil {
		return nil, err
	}
	if len(sales) == 0 {
		return nil, pgx.ErrNoRows
	}
	return sales[0], nil
}

// listTicketSales runs a query selecting ticketSaleColumns, then reads the
// events every returned sale names and attaches them. It returns an empty
// slice when the query returns no sale.
func listTicketSales(ctx context.Context, q rowQuerier, query string, args ...any) ([]*entity.TicketSale, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	sales, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*entity.TicketSale, error) {
		return scanTicketSale(row)
	})
	if err != nil {
		return nil, err
	}
	if len(sales) == 0 {
		return []*entity.TicketSale{}, nil
	}

	ids := make([]string, len(sales))
	byID := make(map[entity.TicketSaleID]*entity.TicketSale, len(sales))
	for i, s := range sales {
		ids[i] = string(s.ID)
		byID[s.ID] = s
	}
	eventRows, err := q.Query(ctx, ticketSaleEventsOfSalesQuery, ids)
	if err != nil {
		return nil, err
	}
	var saleID, eventID string
	if _, err := pgx.ForEachRow(eventRows, []any{&saleID, &eventID}, func() error {
		if s, ok := byID[entity.TicketSaleID(saleID)]; ok {
			s.EventIDs = append(s.EventIDs, eventID)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return sales, nil
}

// scanTicketSale maps one row selected with ticketSaleColumns, without its
// events.
func scanTicketSale(row pgx.Row) (*entity.TicketSale, error) {
	var (
		s            entity.TicketSale
		id           string
		method       int16
		verifReq     int16
		discoveredAt sql.NullTime
		resultDate   sql.NullTime
		localStart   time.Time
		localEnd     time.Time
	)
	if err := row.Scan(
		&id, &s.SeriesID, &s.Name, &method, &s.TimeZone, &localStart, &localEnd,
		&verifReq, &discoveredAt, &resultDate, &s.SeriesWide,
	); err != nil {
		return nil, err
	}
	loc, err := entity.LoadZone(s.TimeZone)
	if err != nil {
		return nil, err
	}
	s.SaleStartTime = saleInstant(localStart, loc)
	s.SaleEndTime = saleInstant(localEnd, loc)
	s.ID = entity.TicketSaleID(id)
	s.Method = entity.TicketSaleMethod(method)
	s.VerificationRequirement = entity.VerificationRequirement(verifReq)
	s.FindTime = optionalTime(discoveredAt)
	s.ResultDate = optionalTime(resultDate)
	return &s, nil
}
