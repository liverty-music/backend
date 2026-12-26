package rdb

import (
	"context"
	"log/slog"

	"github.com/liverty-music/backend/internal/entity"
)

// EventRepository implements [entity.EventRepository] for PostgreSQL: a
// read-only view of one event's current date, times and publish state.
type EventRepository struct {
	db *Database
}

// Compile-time interface compliance check.
var _ entity.EventRepository = (*EventRepository)(nil)

// NewEventRepository creates a new EventRepository.
func NewEventRepository(db *Database) *EventRepository {
	return &EventRepository{db: db}
}

const getEventQuery = `
	SELECT ` + eventColumnsWithoutDraftPerformers + `, v.time_zone
	FROM events e JOIN venues v ON v.id = e.venue_id WHERE e.id = $1
`

// Get implements [entity.EventRepository]. An event an Organizer prepares is
// returned as the Organizer sees it ([entity.Event.AsPrepared]), so it reads
// as DRAFT wherever tickets are sold.
func (r *EventRepository) Get(ctx context.Context, id string) (*entity.Event, error) {
	var zone string
	stored, err := scanEventRow(r.db.Pool.QueryRow(ctx, getEventQuery, id).Scan, &zone)
	if err != nil {
		return nil, toAppErr(err, "failed to get event", slog.String("event_id", id))
	}
	e := stored.AsPrepared()
	// Only the Venue's time zone is read: the one thing an instant needs.
	e.Venue = &entity.Venue{ID: e.VenueID, TimeZone: &zone}
	return &e, nil
}
