package rdb

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// Merge is the only way two Events become one (components/entity/concert/merge).
// A table that refers to events is either moved here or keeps only rows of
// PUBLISHED events, which are never a source; a test reads every foreign key to
// events and fails on one that is neither.

const (
	// mergedSeriesQuery reads the Series of the two events, the catalog's and
	// the EventDraft's.
	mergedSeriesQuery = `
		SELECT DISTINCT s FROM events e, unnest(ARRAY[e.series_id, e.draft_series_id]) AS s
		WHERE e.id = ANY($1::uuid[]) AND s IS NOT NULL
	`
	// lockMergedSeriesQuery locks the Series of a merge's events. It never
	// waits: a Concert.Create holding a Series may be waiting for one of the
	// events, and waiting here would deadlock the two.
	lockMergedSeriesQuery = `SELECT 1 FROM series WHERE id = ANY($1::uuid[]) ORDER BY id FOR UPDATE NOWAIT`
	lockMergedStocksQuery = `SELECT 1 FROM ticket_stocks WHERE event_id = ANY($1::uuid[]) ORDER BY id FOR UPDATE`
	// mergeSourceSellsAloneQuery reports whether the source ($1) is the last
	// event of its discovered Series ($2) and that Series has a TicketSale:
	// removing the source would leave the sales on a Series without events,
	// where no fan can find them. A ConcertCandidate of the Series does not
	// count: the one being approved is removed right after.
	mergeSourceSellsAloneQuery = `
		SELECT EXISTS (SELECT 1 FROM series s WHERE s.id = $2 AND s.organizer_id IS NULL)
			AND EXISTS (SELECT 1 FROM ticket_sales ts WHERE ts.series_id = $2)
			AND NOT EXISTS (SELECT 1 FROM events e WHERE e.series_id = $2 AND e.id <> $1)
	`
	// mergePerformersQuery adds the source's performers to the target.
	mergePerformersQuery = `
		INSERT INTO concert_artists (event_id, artist_id)
		SELECT $2, ca.artist_id FROM concert_artists ca WHERE ca.event_id = $1
		ON CONFLICT DO NOTHING
	`
	// mergeTicketJourneysQuery moves the fans' ticket journeys of the source
	// to the target; a fan's journey for the target wins.
	mergeTicketJourneysQuery = `
		INSERT INTO ticket_journeys (user_id, event_id, status, status_set_by)
		SELECT tj.user_id, $2, tj.status, tj.status_set_by FROM ticket_journeys tj WHERE tj.event_id = $1
		ON CONFLICT (user_id, event_id) DO NOTHING
	`
	// mergeTicketSaleLinksQuery moves the source's links to ticket sales to
	// the target, except a discovered sale's link when the target belongs to
	// another Series ($3) than the sale's: that link is dropped with the
	// source, and a sale left naming no event is for no event (it is not made
	// series-wide).
	mergeTicketSaleLinksQuery = `
		INSERT INTO ticket_sale_events (ticket_sale_id, event_id)
		SELECT tse.ticket_sale_id, $2 FROM ticket_sale_events tse
		JOIN ticket_sales ts ON ts.id = tse.ticket_sale_id
		WHERE tse.event_id = $1 AND (ts.find_time IS NULL OR ts.series_id = $3::uuid)
		ON CONFLICT DO NOTHING
	`
	moveTicketStocksQuery = `UPDATE ticket_stocks SET event_id = $2 WHERE event_id = $1`
	moveScannersQuery     = `UPDATE scanners SET event_id = $2 WHERE event_id = $1`
	insertConcertRowQuery = `INSERT INTO concerts (event_id) VALUES ($1) ON CONFLICT DO NOTHING`
	// deleteMergedEventQuery removes the source; its remaining performers,
	// concert row, ticket journeys and sale links cascade with it. Its Series
	// stays.
	deleteMergedEventQuery = `DELETE FROM events WHERE id = $1`
	// startTimeTakenQuery reports whether an event other than $3 at the Venue
	// $1 on the date $2 has the start time $4, as its own or its EventDraft's.
	startTimeTakenQuery = `
		SELECT EXISTS (SELECT 1 FROM events
		WHERE venue_id = $1 AND local_event_date = $2 AND id <> $3
		  AND $4::text::time IN (local_start_time, draft_local_start_time))
	`
)

// Merge implements entity.ConcertRepository in one transaction.
func (r *ConcertRepository) Merge(ctx context.Context, sourceID, targetID string) error {
	attrs := []slog.Attr{slog.String("source_event_id", sourceID), slog.String("target_event_id", targetID)}
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin merge transaction", attrs...)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := mergeEvents(ctx, tx, sourceID, targetID, nil); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit merge", attrs...)
	}
	return nil
}

// mergeEvents merges the source event into the target within tx. It locks the
// Series of both without waiting, then their TicketStocks, then the two events
// in id order. A ticket journey or sale link written for the source after the
// lock waits for it, as its foreign key check takes a key share lock on the
// source row, and then fails instead of being removed. adjust, when not nil,
// changes the source as it is judged and merged: a save that moves a date while
// naming the discovered event it is.
func mergeEvents(ctx context.Context, tx pgx.Tx, sourceID, targetID string, adjust func(*entity.Event)) error {
	attrs := []slog.Attr{slog.String("source_event_id", sourceID), slog.String("target_event_id", targetID)}
	ids := []string{sourceID, targetID}

	seriesIDs, err := collectIDs(ctx, tx, mergedSeriesQuery, ids)
	if err != nil {
		return toAppErr(err, "failed to read the merged events' series", attrs...)
	}
	if _, err := tx.Exec(ctx, lockMergedSeriesQuery, seriesIDs); err != nil {
		return toAppErr(err, "failed to lock the merged events' series", attrs...)
	}
	if _, err := tx.Exec(ctx, lockMergedStocksQuery, ids); err != nil {
		return toAppErr(err, "failed to lock the merged events' ticket stocks", attrs...)
	}
	events, err := lockEvents(ctx, tx, ids)
	if err != nil {
		return err
	}
	source, target := events[sourceID], events[targetID]
	if source == nil || target == nil {
		return apperr.New(codes.NotFound, "merged event not found", attrs...)
	}
	if adjust != nil {
		adjust(source)
	}
	if err := source.CheckMergeInto(target, func() (bool, error) {
		if source.SeriesID == "" {
			return false, nil
		}
		var sellsAlone bool
		if err := tx.QueryRow(ctx, mergeSourceSellsAloneQuery, source.ID, source.SeriesID).Scan(&sellsAlone); err != nil {
			return false, toAppErr(err, "failed to check the merged event's series", attrs...)
		}
		return sellsAlone, nil
	}); err != nil {
		return err
	}

	return moveIntoTarget(ctx, tx, source, target)
}

// moveIntoTarget moves everything that refers to the source to the target,
// removes the source and stores the target as the merge leaves it.
func moveIntoTarget(ctx context.Context, tx pgx.Tx, source, target *entity.Event) error {
	sourceID, targetID := source.ID, target.ID
	attrs := []slog.Attr{slog.String("source_event_id", sourceID), slog.String("target_event_id", targetID)}
	next := mergedTarget(source, target)
	exec := func(failure, query string, args ...any) error {
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			return toAppErr(err, failure, attrs...)
		}
		return nil
	}
	if err := exec("failed to add the concert row", insertConcertRowQuery, targetID); err != nil {
		return err
	}
	if !target.HasPublishState(entity.PublishStateCancelled) {
		if err := exec("failed to merge performers", mergePerformersQuery, sourceID, targetID); err != nil {
			return err
		}
	}
	if source.Draft != nil {
		if err := setDraftPerformers(ctx, tx, targetID, source.Draft.ArtistIDs); err != nil {
			return err
		}
	}
	if err := exec("failed to merge ticket journeys", mergeTicketJourneysQuery, sourceID, targetID); err != nil {
		return err
	}
	var targetSeries *string
	if next.SeriesID != "" {
		targetSeries = &next.SeriesID
	}
	if err := exec("failed to merge ticket sale links", mergeTicketSaleLinksQuery, sourceID, targetID, targetSeries); err != nil {
		return err
	}
	if err := exec("failed to move ticket stocks", moveTicketStocksQuery, sourceID, targetID); err != nil {
		return err
	}
	if err := exec("failed to move scanners", moveScannersQuery, sourceID, targetID); err != nil {
		return err
	}
	// The source goes before the target takes its details, so the two never
	// hold one slot at once.
	if err := exec("failed to delete merged event", deleteMergedEventQuery, sourceID); err != nil {
		return err
	}
	return writeMergedTarget(ctx, tx, target, &next, attrs)
}

// writeMergedTarget stores the target as the merge leaves it. A start time it
// would take from the source stays unknown when a third event at its Venue on
// that date has it.
func writeMergedTarget(ctx context.Context, tx pgx.Tx, target, next *entity.Event, attrs []slog.Attr) error {
	if next.StartTime != nil && target.StartTime == nil {
		var taken bool
		if err := tx.QueryRow(ctx, startTimeTakenQuery, target.VenueID, target.LocalDate, target.ID, next.StartTime.String()).Scan(&taken); err != nil {
			return toAppErr(err, "failed to check the merged event's start time", attrs...)
		}
		if taken {
			next.StartTime = nil
		}
	}
	if err := writeEventRow(ctx, tx, next); err != nil {
		if isIdentityViolation(err) {
			return apperr.Wrap(err, codes.FailedPrecondition, "another event holds the merged event's slot", attrs...)
		}
		return toAppErr(err, "failed to store the merged event", attrs...)
	}
	return nil
}

// mergedTarget returns the target as the merge of source leaves it.
func mergedTarget(source, target *entity.Event) entity.Event {
	next := *target
	if source.Draft != nil {
		next.Draft = source.Draft
	}
	switch {
	case source.OutsideCatalog:
	case target.OutsideCatalog:
		next.SeriesID, next.ListedVenueName = source.SeriesID, source.ListedVenueName
		next.StartTime, next.OpenTime = source.StartTime, source.OpenTime
		next.OutsideCatalog = false
	case target.PublishState == nil:
		next.StartTime, next.OpenTime = target.MergeDiscovered(source)
	}
	// Added to the names the merged event now has, so that a listed name it
	// takes from the source is not kept as another name too.
	next.OtherListedVenueNames = append(append([]string{}, target.OtherListedVenueNames...), next.VenueNamesAddedByMerge(source)...)
	return next
}
