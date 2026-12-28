package usecase

import (
	"slices"
	"time"

	"github.com/liverty-music/backend/internal/entity"
)

// sameConcertOutcome is what decideFoundEvent concludes about a found event.
type sameConcertOutcome int

const (
	// outcomeNothing: the Artist already has the event (decision.event);
	// nothing is stored.
	outcomeNothing sameConcertOutcome = iota
	// outcomeFill: the found times are filled onto the Artist's event
	// (decision.event), whose start time fans do not know.
	outcomeFill
	// outcomeName: the found event is the concert an Organizer prepares
	// (decision.event) and is stored in it.
	outcomeName
	// outcomeAddPerformer: the Artist is added as a performer of another
	// Artist's event at the found slot (decision.event).
	outcomeAddPerformer
	// outcomeStage: there is another event (decision.event) the search did
	// not list, and an admin decides.
	outcomeStage
	// outcomePublish: the found event is a new event.
	outcomePublish
)

// String names the outcome for logs.
func (o sameConcertOutcome) String() string {
	return [...]string{"nothing", "fill", "name", "add_performer", "stage", "publish"}[o]
}

// foundEvent is an event discovery found, once its Venue is known.
type foundEvent struct {
	artistID        string
	listedVenueName string
	venueID         string
	localDate       time.Time
	startTime       *entity.TimeOfDay
	// listed is the found event as the search listed it, and listing every
	// event that search listed for the Artist.
	listed  *entity.DiscoveredEvent
	listing []*entity.DiscoveredEvent
}

// sameConcertDecision is the outcome of decideFoundEvent and the events it
// names.
type sameConcertDecision struct {
	outcome sameConcertOutcome
	// event is the stored event the outcome is about: the event the Artist
	// already has (Nothing), the event to fill (Fill), the prepared event to
	// store into (Name), the event to add the Artist to (AddPerformer) or the
	// other event the search did not list (Stage). Nil for Publish.
	event *entity.Concert
}

// decideFoundEvent decides what a found event is (CreateFromDiscovered), in
// three questions:
//
//  1. Is it the same concert as an Event here? Then it is stored there, or
//     nothing is stored.
//  2. Is there another Event here, or of the Artist on this date? Then it is
//     published only when the same search listed that Event too, and staged
//     otherwise.
//  3. Otherwise it is published.
//
// artistEvents are the Artist's events on the series' dates (at any Venue),
// venueEvents the events at the found Venue and date (of any Artist), and
// claimed the unknown-start events this batch already filled or matched, with
// the start time each took. A found start time is compared with an Event's own
// start time and its EventDraft's.
func decideFoundEvent(found foundEvent, artistEvents, venueEvents []*entity.Concert, claimed map[string]*entity.TimeOfDay) sameConcertDecision {
	// A listing without a start time beside a show fans already see the Artist
	// at is about that show: it must not publish what an Organizer prepares.
	vague := found.startTime == nil && slices.ContainsFunc(venueEvents, func(e *entity.Concert) bool {
		return e.IsInCatalog() && e.HasPerformer(found.artistID)
	})
	if e := firstOf(venueEvents, found.isPrepared); e != nil && !vague {
		return sameConcertDecision{outcome: outcomeName, event: e}
	}
	var own, others []*entity.Concert
	for _, e := range venueEvents {
		// An event only an Organizer prepares is nothing the Artist has.
		if e.HasPerformer(found.artistID) && e.IsInCatalog() {
			own = append(own, e)
		} else {
			others = append(others, e)
		}
	}
	if d, ok := decideAgainstOwn(found, own); ok {
		return d
	}
	if d, ok := decideFill(found, artistEvents, own, others, claimed); ok {
		return d
	}
	return decideAgainstOthers(found, artistEvents, venueEvents, others)
}

// isPrepared reports whether the found event is the same concert as e, an
// Event an Organizer prepares that fans do not see the Artist at: one that is
// not in the catalog, or one at which only the EventDraft names the Artist.
// It is when the EventDraft names the Artist and the start times are equal or
// either is unknown, or, for an Event only its Organizer knows of another
// Artist, when the start times are equal and known and the listed venue names
// the same.
func (f foundEvent) isPrepared(e *entity.Concert) bool {
	drafted := e.Draft != nil && slices.Contains(e.Draft.ArtistIDs, f.artistID)
	if e.IsInCatalog() && (!drafted || e.HasPerformer(f.artistID)) {
		return false
	}
	if drafted || e.HasPerformer(f.artistID) {
		return f.startTime == nil || e.StartTime == nil || e.HasStartTime(f.startTime)
	}
	return f.startTime != nil && e.HasStartTime(f.startTime) && e.ListedUnder(f.listedVenueName)
}

// decideAgainstOwn decides against the Artist's events at the Venue that have
// the found start time, or a start time where the found event has none; ok is
// false when there is none.
func decideAgainstOwn(found foundEvent, own []*entity.Concert) (sameConcertDecision, bool) {
	sameOrTimed := func(e *entity.Concert) bool {
		return e.HasStartTime(found.startTime) || (found.startTime == nil && e.StartTime != nil)
	}
	if e := firstOf(own, func(e *entity.Concert) bool { return sameOrTimed(e) && e.ListedUnder(found.listedVenueName) }); e != nil {
		// Fans do not see a start time only the EventDraft knows yet.
		if found.startTime != nil && e.OwnStartTime == nil {
			return sameConcertDecision{outcome: outcomeFill, event: e}, true
		}
		return sameConcertDecision{outcome: outcomeNothing, event: e}, true
	}
	if e := firstOf(own, sameOrTimed); e != nil {
		return sameConcertDecision{outcome: outcomeStage, event: e}, true
	}
	return sameConcertDecision{}, false
}

// decideFill decides about a found start time for the Artist's event at the
// Venue that fans see no start time of; ok is false when there is none to take
// it.
func decideFill(found foundEvent, artistEvents, own, others []*entity.Concert, claimed map[string]*entity.TimeOfDay) (sameConcertDecision, bool) {
	if found.startTime == nil {
		return sameConcertDecision{}, false
	}
	if d, ok := decideTakenAgain(found, own, claimed); ok {
		return d, true
	}
	unknown := firstOf(own, func(e *entity.Concert) bool { return e.OwnStartTime == nil && claimed[e.ID] == nil })
	if unknown == nil {
		return sameConcertDecision{}, false
	}
	if e := found.unlisted(elsewhere(found, artistEvents)); e != nil {
		return sameConcertDecision{outcome: outcomeStage, event: e}, true
	}
	// A start time another Event here has cannot be filled: the listing is
	// kept for an admin.
	if e := firstOf(others, func(e *entity.Concert) bool { return e.HasStartTime(found.startTime) }); e != nil && unknown.PublishState == nil {
		return sameConcertDecision{outcome: outcomeStage, event: e}, true
	}
	switch {
	case unknown.PublishState == nil:
		return sameConcertDecision{outcome: outcomeFill, event: unknown}, true
	case unknown.ListedUnder(found.listedVenueName):
		// An Organizer's event is never filled by discovery; once it is listed
		// under the found name (an admin kept it), the found event is that
		// event and nothing is staged again.
		return sameConcertDecision{outcome: outcomeNothing, event: unknown}, true
	default:
		return sameConcertDecision{outcome: outcomeStage, event: unknown}, true
	}
}

// decideTakenAgain decides about a start time an unknown-start event of the
// Artist already took in this batch: listed again, in another series, it is
// the show that event stands for, not a new one; ok is false when no event
// took it.
func decideTakenAgain(found foundEvent, own []*entity.Concert, claimed map[string]*entity.TimeOfDay) (sameConcertDecision, bool) {
	e := firstOf(own, func(e *entity.Concert) bool {
		return e.OwnStartTime == nil && claimed[e.ID] != nil && entity.SameTimeOfDay(claimed[e.ID], found.startTime)
	})
	switch {
	case e == nil:
		return sameConcertDecision{}, false
	case e.ListedUnder(found.listedVenueName):
		return sameConcertDecision{outcome: outcomeNothing, event: e}, true
	default:
		return sameConcertDecision{outcome: outcomeStage, event: e}, true
	}
}

// decideAgainstOthers decides about an event the Artist does not have yet: a
// shared bill, another event that needs an admin, or a new one.
func decideAgainstOthers(found foundEvent, artistEvents, venueEvents, others []*entity.Concert) sameConcertDecision {
	if found.startTime != nil {
		if e := firstOf(others, func(e *entity.Concert) bool {
			return e.PublishState == nil && e.HasStartTime(found.startTime) && e.ListedUnder(found.listedVenueName)
		}); e != nil {
			return sameConcertDecision{outcome: outcomeAddPerformer, event: e}
		}
	}
	// One Venue, date and start time is one performance, and an unknown start
	// time may be any.
	if e := firstOf(others, func(e *entity.Concert) bool {
		return found.startTime == nil || e.StartTime == nil || e.HasStartTime(found.startTime)
	}); e != nil {
		return sameConcertDecision{outcome: outcomeStage, event: e}
	}
	if e := found.unlisted(append(slices.Clone(venueEvents), elsewhere(found, artistEvents)...)); e != nil {
		return sameConcertDecision{outcome: outcomeStage, event: e}
	}
	return sameConcertDecision{outcome: outcomePublish}
}

// elsewhere returns the Artist's events on the found date at other Venues.
func elsewhere(found foundEvent, artistEvents []*entity.Concert) []*entity.Concert {
	var out []*entity.Concert
	for _, e := range artistEvents {
		if e.VenueID != found.venueID && e.LocalDate.Equal(found.localDate) {
			out = append(out, e)
		}
	}
	return out
}

// unlisted returns the first of the other events that is not evidenced as a
// second concert: the same search did not list it with its start time under a
// name it is listed under, one of the two has no start time, or both have the
// same one, at which an Artist plays only once.
func (f foundEvent) unlisted(others []*entity.Concert) *entity.Concert {
	return firstOf(others, func(o *entity.Concert) bool {
		if f.startTime == nil || o.StartTime == nil || o.HasStartTime(f.startTime) {
			return true
		}
		return !slices.ContainsFunc(f.listing, func(ev *entity.DiscoveredEvent) bool {
			return ev != f.listed && ev.LocalDate.Equal(o.LocalDate) && o.HasStartTime(ev.StartTime) && o.ListedUnder(ev.ListedVenueName)
		})
	})
}

// firstOf returns the first event that matches, or nil.
func firstOf(events []*entity.Concert, match func(*entity.Concert) bool) *entity.Concert {
	for _, e := range events {
		if match(e) {
			return e
		}
	}
	return nil
}
