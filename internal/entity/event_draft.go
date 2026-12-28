package entity

import (
	"log/slog"
	"slices"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// EventDraft is what an Organizer has prepared for an [Event] and no fan sees
// yet: the Series it will be published in and the times, listed venue name,
// performers and per-account limit it will be published with. It belongs to
// the Event itself, so a concert that discovery has found and an Organizer is
// preparing is one Event. An Event has at most one.
type EventDraft struct {
	// SeriesID is the first-party Series the Event will be published in.
	SeriesID string
	// ListedVenueName is the venue name as the member saw it, 1 to 255
	// characters.
	ListedVenueName string
	// StartTime is the performance start, a time of day on the Event's local
	// date in its Venue's time zone; nil when unknown.
	StartTime *TimeOfDay
	// OpenTime is when the doors open, read like StartTime; nil when unknown.
	OpenTime *TimeOfDay
	// PerAccountLimit is the most tickets one account may hold for the Event
	// once published, 1 to 10.
	PerAccountLimit int
	// ArtistIDs are the Artists who will perform. Publishing requires at
	// least one.
	ArtistIDs []string
}

// IdentifyingStartTime returns the start time that counts for the Event's
// identity: its EventDraft's when it has an EventDraft with one, and its own
// otherwise.
func (e *Event) IdentifyingStartTime() *TimeOfDay {
	if e.Draft != nil && e.Draft.StartTime != nil {
		return e.Draft.StartTime
	}
	return e.StartTime
}

// startTimes returns the known start times of a stored Event: its own and its
// EventDraft's.
func (e *Event) startTimes() []TimeOfDay {
	var times []TimeOfDay
	if e.StartTime != nil {
		times = append(times, *e.StartTime)
	}
	if e.Draft != nil && e.Draft.StartTime != nil {
		times = append(times, *e.Draft.StartTime)
	}
	return times
}

// OccupiesStartTime reports whether the stored Event has t as its own start
// time or its EventDraft's. An unknown t matches only an Event with neither.
func (e *Event) OccupiesStartTime(t *TimeOfDay) bool {
	times := e.startTimes()
	if t == nil {
		return len(times) == 0
	}
	return slices.Contains(times, *t)
}

// MayBeSamePerformanceAs reports whether the two stored Events break the
// identity rule beside each other: the same Venue and local date, unless both
// have a start time and share none, counting for each its own and its
// EventDraft's. A start time that is unknown may be any time of the day. Two
// such Events cannot both exist. Series, performers and listed venue name play
// no part.
func (e *Event) MayBeSamePerformanceAs(other *Event) bool {
	if e.VenueID != other.VenueID || !e.LocalDate.Equal(other.LocalDate) {
		return false
	}
	times, others := e.startTimes(), other.startTimes()
	return len(times) == 0 || len(others) == 0 ||
		slices.ContainsFunc(times, func(t TimeOfDay) bool { return slices.Contains(others, t) })
}

// CheckCanPrepare reports whether the Event can get an EventDraft of the
// first-party Series: it is neither PUBLISHED nor CANCELLED and has no
// EventDraft of another Series. It fails with FailedPrecondition and does not
// say who prepares the Event.
func (e *Event) CheckCanPrepare(seriesID string) error {
	if e.HasPublishState(PublishStatePublished) || e.HasPublishState(PublishStateCancelled) {
		return apperr.New(codes.FailedPrecondition, "a published or cancelled event cannot be prepared again",
			slog.String("event_id", e.ID))
	}
	if e.Draft != nil && e.Draft.SeriesID != seriesID {
		return apperr.New(codes.FailedPrecondition, "the event is already being prepared",
			slog.String("event_id", e.ID))
	}
	return nil
}

// CheckNamedByDraft reports whether a date at the Venue and local date may say
// that it is this Event: a discovered Event without an EventDraft there. It
// fails with FailedPrecondition.
func (e *Event) CheckNamedByDraft(date *Event) error {
	if e.OutsideCatalog || e.PublishState != nil || e.Draft != nil {
		return apperr.New(codes.FailedPrecondition, "the named event is not a discovered event that is free to prepare",
			slog.String("event_id", e.ID))
	}
	if e.VenueID != date.VenueID || !e.LocalDate.Equal(date.LocalDate) {
		return apperr.New(codes.FailedPrecondition, "the named event is at another venue or on another date",
			slog.String("event_id", e.ID))
	}
	return nil
}

// AsPrepared returns the Event as the Organizer who prepares it sees it: a
// DRAFT Event of the EventDraft's Series, with the EventDraft's times, listed
// venue name and per-account limit. An Event without an EventDraft is returned
// as it is. The result keeps whether the Event is in the catalog.
func (e *Event) AsPrepared() Event {
	view := *e
	if e.Draft == nil {
		return view
	}
	d := e.Draft
	state := PublishStateDraft
	limit := d.PerAccountLimit
	name := d.ListedVenueName
	view.SeriesID = d.SeriesID
	view.ListedVenueName = &name
	view.StartTime = d.StartTime
	view.OpenTime = d.OpenTime
	view.PublishState = &state
	view.PerAccountLimit = &limit
	return view
}

// PublishedFromDraft returns the Event as publishing its EventDraft leaves it:
// PUBLISHED in the EventDraft's Series with its listed venue name and
// per-account limit, its start and open time where the EventDraft has them,
// the former listed venue name kept among the other listed venue names, and in
// the catalog. It keeps its id, and the EventDraft is gone. The performers are
// added by the store: the former ones stay. It returns the Event unchanged
// when it has no EventDraft.
func (e *Event) PublishedFromDraft() Event {
	next := *e
	d := e.Draft
	if d == nil {
		return next
	}
	name := d.ListedVenueName
	state := PublishStatePublished
	limit := d.PerAccountLimit
	next.OtherListedVenueNames = append([]string{}, e.OtherListedVenueNames...)
	next.SeriesID = d.SeriesID
	next.ListedVenueName = &name
	if e.ListedVenueName != nil && *e.ListedVenueName != "" && !next.ListedUnder(*e.ListedVenueName) {
		next.OtherListedVenueNames = append(next.OtherListedVenueNames, NormalizeVenueName(*e.ListedVenueName))
	}
	if d.StartTime != nil {
		next.StartTime = d.StartTime
	}
	if d.OpenTime != nil {
		next.OpenTime = d.OpenTime
	}
	next.PublishState = &state
	next.PerAccountLimit = &limit
	next.OutsideCatalog = false
	next.Draft = nil
	return next
}

// Discarded returns what discarding the Event's EventDraft leaves. removed is
// true when the Event is not in the catalog, so nothing is left of it.
// Otherwise the Event stays with its own details, and takes the EventDraft's
// start time when, without it, the Event would break the identity rule beside
// one of others (every other Event at its Venue and date, as the same change
// leaves them), so that discarding never fails.
func (e *Event) Discarded(others []*Event) (kept Event, removed bool) {
	if e.OutsideCatalog {
		return Event{}, true
	}
	next := *e
	next.Draft = nil
	if e.Draft == nil || e.Draft.StartTime == nil {
		return next, false
	}
	for _, other := range others {
		if other.ID != e.ID && next.MayBeSamePerformanceAs(other) {
			next.StartTime = e.Draft.StartTime
			break
		}
	}
	return next, false
}

// CheckCorrectable reports whether the Venue and times of the Event can be
// corrected from a later listing, to the Venue venueID: it is a discovered
// Event, and its Venue does not change while an Organizer prepares it. It
// fails with FailedPrecondition.
func (e *Event) CheckCorrectable(venueID string) error {
	if e.PublishState != nil {
		return apperr.New(codes.FailedPrecondition, "an Organizer's event is not corrected from a listing",
			slog.String("event_id", e.ID))
	}
	if e.Draft != nil && e.VenueID != venueID {
		return apperr.New(codes.FailedPrecondition, "the venue of an event being prepared cannot change",
			slog.String("event_id", e.ID))
	}
	return nil
}
