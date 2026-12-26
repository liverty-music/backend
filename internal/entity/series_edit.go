package entity

import (
	"log/slog"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// EventEditKind is what an organizer's edit does to one event of a Series.
type EventEditKind int8

const (
	// EventEditAdd adds the given event as a new DRAFT.
	EventEditAdd EventEditKind = iota + 1
	// EventEditDraft rewrites a DRAFT event: venue, date, times and limit.
	EventEditDraft
	// EventEditPublishedTimes changes the start and open time of a PUBLISHED
	// event, and nothing else.
	EventEditPublishedTimes
	// EventEditNone leaves a CANCELLED event, its performers included, as it is.
	EventEditNone
)

// EventEdit is one step of a Series update.
type EventEdit struct {
	// Kind is what the step does.
	Kind EventEditKind
	// Given is the event as the organizer gave it.
	Given *Event
	// Stored is the event as stored; nil for an added one.
	Stored *Event
	// MovesSlot is true when a PUBLISHED event's start time changes.
	MovesSlot bool
}

// SeriesUpdatePlan is the steps of a Series update, in the order the events
// were given, and the DRAFT events the organizer left out, which are removed.
type SeriesUpdatePlan struct {
	// Edits are the steps, one per given event.
	Edits []EventEdit
	// Removed are the ids of the stored DRAFT events that were not given.
	Removed []string
}

// PlanSeriesUpdate decides, from the Series' stored events by id and the events
// the organizer gave, what an update does: a given event without an id is
// added, one with an id is edited by its state, and a stored DRAFT event that
// was not given is removed, its EventDraft discarded. It fails with
// FailedPrecondition when a given id is not an event of the Series, or when the
// Venue or date of a DRAFT event that is in the catalog changes: fans see it
// there.
func PlanSeriesUpdate(stored map[string]*Event, given []*Event) (SeriesUpdatePlan, error) {
	var plan SeriesUpdatePlan
	for _, e := range given {
		if e.ID != "" && stored[e.ID] == nil {
			return SeriesUpdatePlan{}, apperr.New(codes.FailedPrecondition, "a given event is not an event of the series",
				slog.String("event_id", e.ID))
		}
	}
	seen := make(map[string]bool, len(given))
	for _, e := range given {
		if e.ID == "" {
			plan.Edits = append(plan.Edits, EventEdit{Kind: EventEditAdd, Given: e})
			continue
		}
		seen[e.ID] = true
		current := stored[e.ID]
		edit := EventEdit{Given: e, Stored: current}
		switch {
		case current.HasPublishState(PublishStateDraft):
			if !current.OutsideCatalog && (current.VenueID != e.VenueID || !current.LocalDate.Equal(e.LocalDate)) {
				return SeriesUpdatePlan{}, apperr.New(codes.FailedPrecondition, "the venue and date of an event fans already see cannot change",
					slog.String("event_id", e.ID))
			}
			edit.Kind = EventEditDraft
		case current.HasPublishState(PublishStatePublished):
			edit.Kind = EventEditPublishedTimes
			edit.MovesSlot = !SameTimeOfDay(current.StartTime, e.StartTime)
		default:
			edit.Kind = EventEditNone
		}
		plan.Edits = append(plan.Edits, edit)
	}
	for id, e := range stored {
		if !seen[id] && e.HasPublishState(PublishStateDraft) {
			plan.Removed = append(plan.Removed, id)
		}
	}
	return plan, nil
}

// CheckPublishable fails with FailedPrecondition unless every id names a DRAFT
// event among the Series' stored events.
func CheckPublishable(stored map[string]*Event, ids []string) error {
	for _, id := range ids {
		if e := stored[id]; e == nil || !e.HasPublishState(PublishStateDraft) {
			return apperr.New(codes.FailedPrecondition, "a given event is not a DRAFT event of the series",
				slog.String("event_id", id))
		}
	}
	return nil
}

// CancelPlan is what cancelling events of a Series does.
type CancelPlan struct {
	// Cancel are the PUBLISHED events that become CANCELLED.
	Cancel []string
	// Remove are the DRAFT events, which are removed instead: a draft that
	// will not happen is never cancelled.
	Remove []string
}

// PlanCancel decides, from the Series' stored events by id, what cancelling the
// given ids at now does: a PUBLISHED event still cancellable then
// ([Event.IsCancellableAt]) is cancelled and a DRAFT one removed. An id that is
// not an event of the Series, one already cancelled, or a PUBLISHED one past its
// cancellation limit fails with FailedPrecondition. The stored events carry
// their Venue's time zone, which the limit is computed in.
func PlanCancel(stored map[string]*Event, ids []string, now time.Time) (CancelPlan, error) {
	var plan CancelPlan
	for _, id := range ids {
		e := stored[id]
		switch {
		case e == nil:
			return CancelPlan{}, apperr.New(codes.FailedPrecondition, "a given event is not an event of the series",
				slog.String("event_id", id))
		case e.IsCancellableAt(now):
			plan.Cancel = append(plan.Cancel, id)
		case e.HasPublishState(PublishStateDraft):
			plan.Remove = append(plan.Remove, id)
		case e.HasPublishState(PublishStatePublished):
			return CancelPlan{}, apperr.New(codes.FailedPrecondition, "a given event started 24 hours or more ago and can no longer be cancelled",
				slog.String("event_id", id))
		default:
			return CancelPlan{}, apperr.New(codes.FailedPrecondition, "a given event is already cancelled",
				slog.String("event_id", id))
		}
	}
	return plan, nil
}
