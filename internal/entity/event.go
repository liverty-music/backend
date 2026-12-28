package entity

import (
	"context"
	"strings"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// Event represents a single occurrence on a specific date at a specific venue.
//
// Every Event in the catalog belongs to a parent [Series] that owns metadata shared across multiple
// events of the same engagement (tour title, source URL, classification). Series-level
// fields are intentionally absent from Event to avoid duplication when one series owns
// several events. Event is generic: a kind of event embeds it and adds its own data,
// as [Concert] adds the performing artists (stored in concert_artists).
//
// See [EventProto] for the wire representation.
//
// [EventProto]: https://github.com/liverty-music/specification/blob/main/proto/liverty_music/entity/v1/event.proto
type Event struct {
	// ID is the unique identifier for the event (UUIDv7).
	ID string
	// SeriesID is the id of the parent [Series]; empty for an Event that is not
	// in the catalog and is read without its EventDraft applied.
	SeriesID string
	// VenueID is the ID of the venue where the event takes place.
	VenueID string
	// Venue is the resolved venue entity. Populated by the server on read operations.
	Venue *Venue
	// ListedVenueName is the raw venue name as listed in the source data.
	// It preserves the original scraped text separately from the normalized Venue.Name.
	// Nullable: legacy rows inserted before this field was added will have NULL.
	ListedVenueName *string
	// OtherListedVenueNames are the other venue names, normalized
	// ([NormalizeVenueName]), the event is also listed under: a name an admin
	// did not choose when resolving a duplicate, a name another one replaced,
	// and the names of an event merged into this one. See [Event.ListedUnder].
	OtherListedVenueNames []string
	// LocalDate represents the calendar date of the event in the local timezone.
	//
	// Specifications:
	//
	//   - Location MUST be set to time.UTC.
	//   - Time components (Hour, Minute, Second, Nanosecond) MUST be zero (00:00:00).
	//
	// This ensures that the date remains consistent when saved to a Postgres DATE type.
	// It avoids "date shifting" issues during timezone conversions.
	LocalDate time.Time
	// StartTime is the wall-clock time the event starts at its Venue (optional):
	// a time of day on LocalDate, read in the Venue's time zone. The instant is
	// computed with [Event.StartInstant].
	StartTime *TimeOfDay
	// OpenTime is the wall-clock time the doors open (optional), read like
	// StartTime.
	OpenTime *TimeOfDay
	// PublishState is where the event is in the organizer publish lifecycle.
	// Set for an Event of a first-party series; nil for an Event of a
	// discovered series.
	PublishState *PublishState
	// PerAccountLimit is the most tickets one account may hold for the event,
	// across every TicketSale, SeatType and official resale of it: 1 to 10.
	// Set for an Event of a first-party series; nil for an Event of a
	// discovered series.
	PerAccountLimit *int
	// Draft is what an Organizer has prepared for the Event and no fan sees
	// yet; nil when nobody prepares it.
	Draft *EventDraft
	// OutsideCatalog is true for an Event that fans do not see at all: one
	// that only its Organizer knows. An Event of a discovered series and a
	// PUBLISHED or CANCELLED one is in the catalog.
	OutsideCatalog bool
	// OwnStartTime is the start time fans see. Set only by the reads that
	// decide whether two records are one concert, where StartTime is the
	// identifying one ([Event.IdentifyingStartTime]); nil when fans see none.
	OwnStartTime *TimeOfDay
	// NamedEventID is the id of the stored Event this one says it is: the
	// discovered Event a date being saved names, or the Event a Concert being
	// created is to be stored in. Empty when none is named.
	NamedEventID string
}

const (
	// EventDefaultPerAccountLimit is the per-account limit of an Event created
	// without one.
	EventDefaultPerAccountLimit = 4
	// EventMaxPerAccountLimit is the highest per-account limit: one
	// AdmissionCode presents at most 10 tickets, and a companion group enters
	// together with one code.
	EventMaxPerAccountLimit = 10
	// eventCancellationWindow is how long after its start an Event can still
	// be cancelled: a concert stopped midway late at night can be cancelled the
	// next day, and from then on it is a concert that took place.
	eventCancellationWindow = 24 * time.Hour
)

// HeldTickets is what one account holds for one event: the issued Tickets of
// its Paid Orders plus the ticket counts of its Pending Orders, and the
// SeatType they are all of. SeatTypeID is nil exactly when Count is 0.
type HeldTickets struct {
	// Count is the number of tickets held.
	Count int
	// SeatTypeID is the SeatType of every ticket held; nil when none is held.
	SeatTypeID *SeatTypeID
}

// NewAuthoredEvent returns a new Event of a first-party series as its
// Organizer sees it. It starts DRAFT: it is not in the catalog, so not a
// [Concert], until it is published. A nil
// perAccountLimit means none was given, and the limit is
// [EventDefaultPerAccountLimit].
func NewAuthoredEvent(seriesID, venueID string, listedVenueName *string, localDate time.Time, startTime, openTime *TimeOfDay, perAccountLimit *int) *Event {
	state := PublishStateDraft
	limit := EventDefaultPerAccountLimit
	if perAccountLimit != nil {
		limit = *perAccountLimit
	}
	return &Event{
		ID:              NewID(),
		SeriesID:        seriesID,
		VenueID:         venueID,
		ListedVenueName: listedVenueName,
		LocalDate:       localDate,
		StartTime:       startTime,
		OpenTime:        openTime,
		PublishState:    &state,
		PerAccountLimit: &limit,
		OutsideCatalog:  true,
	}
}

// ValidatePerAccountLimit reports whether the per-account limit, when set, is
// 1 to 10. It fails with InvalidArgument, which callers return as it is.
func (e *Event) ValidatePerAccountLimit() error {
	if e.PerAccountLimit != nil && (*e.PerAccountLimit < 1 || *e.PerAccountLimit > EventMaxPerAccountLimit) {
		return apperr.New(codes.InvalidArgument, "per-account limit must be 1 to 10")
	}
	return nil
}

// Limit returns the per-account limit, or [EventDefaultPerAccountLimit] for
// an Event that has none.
func (e *Event) Limit() int {
	if e.PerAccountLimit == nil {
		return EventDefaultPerAccountLimit
	}
	return *e.PerAccountLimit
}

// Fits reports whether an application by an account for count tickets of the
// seat type fits the event, given what the account holds for it: the held
// tickets plus count are at most the per-account limit, and every held ticket
// is of that seat type. An account that holds no ticket for the event may
// apply for any seat type.
func (e *Event) Fits(held HeldTickets, seatTypeID SeatTypeID, count int) bool {
	if held.SeatTypeID != nil && *held.SeatTypeID != seatTypeID {
		return false
	}
	return held.Count+count <= e.Limit()
}

// CanBeStocked reports whether the event can be given a TicketStock: a
// cancelled event cannot. It fails with FailedPrecondition.
func (e *Event) CanBeStocked() error {
	if e.HasPublishState(PublishStateCancelled) {
		return apperr.New(codes.FailedPrecondition, "a cancelled event cannot be stocked")
	}
	return nil
}

// CheckScannerAllowed reports whether a Scanner can be created for the event:
// it is PUBLISHED and has a start time, which the admission window is counted
// from. It fails with FailedPrecondition.
func (e *Event) CheckScannerAllowed() error {
	if !e.HasPublishState(PublishStatePublished) {
		return apperr.New(codes.FailedPrecondition, "a scanner can be created only for a published event")
	}
	if e.StartTime == nil {
		return apperr.New(codes.FailedPrecondition, "a scanner can be created only for an event with a start time")
	}
	return nil
}

// HasPublishState reports whether the event is in the given publish state. An
// Event of a discovered series has no publish state, so it is in none.
func (e *Event) HasPublishState(state PublishState) bool {
	return e.PublishState != nil && *e.PublishState == state
}

// CancellationLimit returns the instant from which the event can no longer be
// cancelled, 24 hours after its current start, computed as
// [Event.StartInstant] computes the start. It reports false when the start is
// unknown: such an event has no limit.
func (e *Event) CancellationLimit() (time.Time, bool) {
	return cancellationLimitOf(e.StartInstant())
}

// IsCancellableAt reports whether the event can become CANCELLED at t: it is
// PUBLISHED and t is before its [Event.CancellationLimit], or it has none.
func (e *Event) IsCancellableAt(t time.Time) bool {
	limit, ok := e.CancellationLimit()
	return e.CanTransitionTo(PublishStateCancelled) && (!ok || t.Before(limit))
}

func cancellationLimitOf(start time.Time, known bool) (time.Time, bool) {
	if !known {
		return time.Time{}, false
	}
	return start.Add(eventCancellationWindow), true
}

// CanTransitionTo reports whether the event may move to next. The only
// transitions are DRAFT to PUBLISHED and PUBLISHED to CANCELLED: a draft that
// will not happen is removed, never cancelled, and CANCELLED is terminal. An
// Event of a discovered series has no transitions. PUBLISHED to CANCELLED is
// further limited in time ([Event.IsCancellableAt]).
func (e *Event) CanTransitionTo(next PublishState) bool {
	switch {
	case e.HasPublishState(PublishStateDraft):
		return next == PublishStatePublished
	case e.HasPublishState(PublishStatePublished):
		return next == PublishStateCancelled
	default:
		return false
	}
}

// MergeDiscovered returns the start and open time an existing event keeps when
// a discovery stores incoming, an event of the same natural key (the same
// Venue, local date and start time): the existing row is preserved and only an
// unknown start or open time is filled from incoming. A known time is never
// replaced. The repository names the existing event by the natural key.
func (e *Event) MergeDiscovered(incoming *Event) (start, open *TimeOfDay) {
	start, open = e.StartTime, e.OpenTime
	if start == nil {
		start = incoming.StartTime
	}
	if open == nil {
		open = incoming.OpenTime
	}
	return start, open
}

// IsInCatalog reports whether the event is a concert of the catalog: it
// belongs to a discovered series, or it is PUBLISHED or CANCELLED. An event
// outside the catalog is not a concert: no operation that lists or reads the
// catalog returns it.
func (e *Event) IsInCatalog() bool {
	return !e.OutsideCatalog
}

// IsPubliclyVisible reports whether the event appears on fan-facing public and
// follower surfaces. An Event of a discovered series always does. An Event of a
// first-party series does only when it is PUBLISHED and the series is PUBLIC.
func (e *Event) IsPubliclyVisible(series *Series) bool {
	if e.OutsideCatalog {
		return false
	}
	if !series.IsFirstParty() {
		return true
	}
	return e.HasPublishState(PublishStatePublished) && series.IsPublic()
}

// HasEventPage reports whether the event has a public concert page
// (/concerts/:id): its series is first-party and PUBLIC, and the event is
// PUBLISHED or CANCELLED. Unlike [Event.IsPubliclyVisible], a CANCELLED event
// keeps its page so a shared link can still explain the cancellation.
func (e *Event) HasEventPage(series *Series) bool {
	if !series.IsFirstParty() || !series.IsPublic() {
		return false
	}
	return e.HasPublishState(PublishStatePublished) || e.HasPublishState(PublishStateCancelled)
}

// NamesVenue reports whether an edit that names the Venue by venueName, and by
// placeID when it has one, names the event's stored Venue. The venue counts as
// unchanged when the entered name equals the event's listed venue name and
// the place id, when given and when the Venue has one, equals the Venue's; a
// date published before venues were picked (no place id) is therefore
// corrected without one.
func (e *Event) NamesVenue(venueName string, placeID *string) bool {
	if e.ListedVenueName == nil || strings.TrimSpace(*e.ListedVenueName) != strings.TrimSpace(venueName) {
		return false
	}
	if placeID == nil || e.Venue == nil || e.Venue.GooglePlaceID == nil {
		return true
	}
	return *placeID == *e.Venue.GooglePlaceID
}

// ListedUnder reports whether the event is listed under the venue name: its
// listed venue name or one of its other listed venue names is the same listed
// venue as name ([SameListedVenue]). A name that is missing (an empty
// [ListedVenueKey]) is never one the event is listed under.
func (e *Event) ListedUnder(name string) bool {
	if ListedVenueKey(name) == "" {
		return false
	}
	if e.ListedVenueName != nil && SameListedVenue(*e.ListedVenueName, name) {
		return true
	}
	for _, other := range e.OtherListedVenueNames {
		if SameListedVenue(other, name) {
			return true
		}
	}
	return false
}

// CheckMergeInto returns why the event (the source) may not be merged into
// target, or nil when it may. The checks run in this order and the first
// that fails decides:
//
//  1. the two are the same Event: InvalidArgument;
//  2. they are on different local dates: InvalidArgument;
//  3. the source is PUBLISHED or CANCELLED: FailedPrecondition;
//  4. the source has an EventDraft and the target has one too, is PUBLISHED or
//     CANCELLED, or is at another Venue: FailedPrecondition;
//  5. the target is a discovered Event (in the catalog with no publish state)
//     and the source is the last Event of a discovered Series that has a
//     TicketSale, whose sales would be left on a Series without Events:
//     FailedPrecondition. A PUBLISHED or CANCELLED target keeps such a sale
//     where it is (the Organizer's own sales are the ones fans need there), and
//     a target outside the catalog joins the source's Series.
//
// lastOfSeriesWithSale reports the fact of check 5, which only the store
// knows; it is called only once the checks before it pass, so a caller that
// must lock to answer it locks only for a merge that may go ahead. Its error
// is returned as it is. Venues and start times play no other part: one
// concert may be listed at two Venues.
func (e *Event) CheckMergeInto(target *Event, lastOfSeriesWithSale func() (bool, error)) error {
	if e.ID == target.ID {
		return apperr.New(codes.InvalidArgument, "an event cannot be merged into itself")
	}
	if !e.LocalDate.Equal(target.LocalDate) {
		return apperr.New(codes.InvalidArgument, "merged events must be on the same date")
	}
	if e.PublishState != nil {
		return apperr.New(codes.FailedPrecondition, "a published or cancelled event is never merged into another")
	}
	if e.Draft != nil && (target.Draft != nil || target.PublishState != nil || e.VenueID != target.VenueID) {
		return apperr.New(codes.FailedPrecondition, "the prepared details of the merged event cannot move to the target")
	}
	if target.PublishState != nil || target.OutsideCatalog {
		return nil
	}
	last, err := lastOfSeriesWithSale()
	if err != nil {
		return err
	}
	if last {
		return apperr.New(codes.FailedPrecondition, "the merged event is the last of a series with ticket sales")
	}
	return nil
}

// VenueNamesAddedByMerge returns the names a merge of source into the event
// adds to the event's other listed venue names: the source's listed venue
// name, when it has one, then its other listed venue names, each only when
// the event, together with the names already added, is not yet listed under
// it ([Event.ListedUnder]). The event itself is not changed.
func (e *Event) VenueNamesAddedByMerge(source *Event) []string {
	var names []string
	if source.ListedVenueName != nil && *source.ListedVenueName != "" {
		names = append(names, *source.ListedVenueName)
	}
	names = append(names, source.OtherListedVenueNames...)

	listed := *e
	listed.OtherListedVenueNames = append([]string{}, e.OtherListedVenueNames...)
	var added []string
	for _, n := range names {
		if !listed.ListedUnder(n) {
			added = append(added, n)
			listed.OtherListedVenueNames = append(listed.OtherListedVenueNames, n)
		}
	}
	return added
}

// UpcomingAt reports whether the event is upcoming at now: its local date is
// not before the current date at its Venue at now ([CurrentDateAtVenue]), so
// the whole day of the event counts in the Venue's own time zone.
func (e *Event) UpcomingAt(now time.Time) bool {
	return !e.LocalDate.Before(CurrentDateAtVenue(now, e.Venue))
}

// HasStartTime reports whether the event's start time, or the own start time
// a find returned beside it ([Event.OwnStartTime]), is t. An unknown t equals
// only an unknown start time.
func (e *Event) HasStartTime(t *TimeOfDay) bool {
	return SameTimeOfDay(e.StartTime, t) || (t != nil && SameTimeOfDay(e.OwnStartTime, t))
}

// CheckChange returns FailedPrecondition when next would change what the
// event's publish state fixes. A DRAFT event may change freely. A PUBLISHED
// event keeps its Venue, local date and per-account limit; its open time may
// change, and its start time may change only while no ticket sale names it
// (onSale false). A CANCELLED event may not change at all.
func (e *Event) CheckChange(next *Event, onSale bool) error {
	switch {
	case e.HasPublishState(PublishStateCancelled):
		if next.VenueID != e.VenueID || !next.LocalDate.Equal(e.LocalDate) ||
			!SameTimeOfDay(next.StartTime, e.StartTime) || !SameTimeOfDay(next.OpenTime, e.OpenTime) ||
			next.Limit() != e.Limit() {
			return apperr.New(codes.FailedPrecondition, "a cancelled event cannot change")
		}
	case e.HasPublishState(PublishStatePublished):
		if next.VenueID != e.VenueID || !next.LocalDate.Equal(e.LocalDate) {
			return apperr.New(codes.FailedPrecondition, "the venue and date of a published event cannot change; cancel it and add a new date")
		}
		if next.Limit() != e.Limit() {
			return apperr.New(codes.FailedPrecondition, "the per-account limit of a published event cannot change")
		}
		if onSale && !SameTimeOfDay(next.StartTime, e.StartTime) {
			return apperr.New(codes.FailedPrecondition, "the start time of an event on sale cannot change")
		}
	}
	return nil
}

// Location returns the time zone of the event's Venue; nil when the Venue is
// not resolved or has none.
func (e *Event) Location() *time.Location {
	if e.Venue == nil {
		return nil
	}
	return e.Venue.Location()
}

// StartInstant returns the instant the event starts, computed from its local
// date, start time and the time zone of its Venue. It reports false when the
// start is unknown, the Venue's zone is unknown, or the wall-clock time does
// not exist in the zone.
func (e *Event) StartInstant() (time.Time, bool) {
	return e.instantOf(e.StartTime)
}

// OpenInstant returns the instant the doors open, like [Event.StartInstant].
func (e *Event) OpenInstant() (time.Time, bool) {
	return e.instantOf(e.OpenTime)
}

func (e *Event) instantOf(t *TimeOfDay) (time.Time, bool) {
	loc := e.Location()
	if t == nil || loc == nil {
		return time.Time{}, false
	}
	instant, err := LocalInstant(e.LocalDate, *t, loc)
	return instant, err == nil
}

// HasPassedAt reports whether the event's local date is before the current
// date at its Venue at t ([CurrentDateAtVenue]): the whole event day still
// counts as upcoming. A Venue whose zone is not known counts the date in
// UTC-12, so the event is never dropped early.
func (e *Event) HasPassedAt(t time.Time) bool {
	return e.LocalDate.Before(CurrentDateAtVenue(t, e.Venue))
}

// EventStart is an event's current local date and start time with the time
// zone of its Venue, from which the start's instant follows.
type EventStart struct {
	// LocalDate is the event's current local date.
	LocalDate time.Time
	// StartTime is the wall-clock start time; nil when it is not announced.
	StartTime *TimeOfDay
	// TimeZone is the IANA time zone of the event's Venue.
	TimeZone string
}

// Instant returns the instant the event starts, and false when the start is
// not announced, the zone is unknown, or the wall-clock time does not exist in
// the zone.
func (s EventStart) Instant() (time.Time, bool) {
	loc, err := LoadZone(s.TimeZone)
	if s.StartTime == nil || err != nil {
		return time.Time{}, false
	}
	instant, err := LocalInstant(s.LocalDate, *s.StartTime, loc)
	return instant, err == nil
}

// CancellationLimit returns the event's [Event.CancellationLimit] from its
// current start, and false when [EventStart.Instant] has none.
func (s EventStart) CancellationLimit() (time.Time, bool) {
	return cancellationLimitOf(s.Instant())
}

// EventRepository reads one [Event]'s current date, times and publish state.
// Implementations live in internal/infrastructure/database/rdb/.
type EventRepository interface {
	// Get returns the event's id, series, venue, current local date, open
	// time, start time and publish state, read afresh; an unknown time is nil,
	// and the publish state is nil for an event of a discovered series. Venue
	// is not resolved.
	//
	// # Possible errors
	//
	//  - NotFound: no event has the id.
	//  - Internal: database failure.
	Get(ctx context.Context, id string) (*Event, error)
}
