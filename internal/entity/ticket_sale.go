package entity

import (
	"context"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// LotteryDrawDelay is how long after a Lottery sale's end time its draw
// starts. A lottery entry is stored only before the end time by the database
// clock, in one transaction whose waits are bounded to 10 seconds, so a draw
// that starts this long after the end time reads every entry made in time.
const LotteryDrawDelay = time.Minute

// TicketSaleID is the opaque identifier for a single TicketSale.
//
// Mirrors liverty_music.entity.v1.TicketSaleId.value (a UUID string).
type TicketSaleID string

// TicketSaleMethod is how a TicketSale allocates its tickets. Values mirror
// the proto enum liverty_music.entity.v1.TicketSaleMethod.
type TicketSaleMethod int16

const (
	// TicketSaleMethodUnspecified is the zero value and is never persisted.
	TicketSaleMethodUnspecified TicketSaleMethod = 0
	// TicketSaleMethodFirstCome is first come, first served: a fan who starts a
	// checkout while tickets remain holds them and buys them by completing it.
	TicketSaleMethodFirstCome TicketSaleMethod = 1
	// TicketSaleMethodLottery is a ballot: fans enter during the window, and a
	// random draw after it closes decides the winners.
	TicketSaleMethodLottery TicketSaleMethod = 2
)

// IsValid reports whether m is FirstCome or Lottery.
func (m TicketSaleMethod) IsValid() bool {
	return m == TicketSaleMethodFirstCome || m == TicketSaleMethodLottery
}

// VerificationRequirement states whether and how a TicketSale requires a fan
// to hold an Active [IdentityVerification]. Values mirror the proto enum
// liverty_music.entity.v1.VerificationRequirement.
//
// MVP is JPKI-only: no driver's-licence fallback ships in this iteration, so
// both [VerificationRequirementVerifiedAny] and [VerificationRequirementJPKIOnly]
// behave identically — they require an Active [IdentityVerification] established via JPKI. The
// distinction is preserved for when the licence fallback is introduced.
type VerificationRequirement int8

const (
	// VerificationRequirementNone means the sale has no verification
	// requirement. Any signed-in fan may take part.
	VerificationRequirementNone VerificationRequirement = 0

	// VerificationRequirementVerifiedAny means the fan must hold an Active IdentityVerification
	// (JPKI or, in the future, the driver's-licence fallback).
	VerificationRequirementVerifiedAny VerificationRequirement = 1

	// VerificationRequirementJPKIOnly means the fan must hold an Active
	// JPKI-backed [IdentityVerification]. No licence fallback is offered.
	VerificationRequirementJPKIOnly VerificationRequirement = 2
)

// RequiresVerification reports whether the requirement demands an Active
// [IdentityVerification]: every value except None does.
func (r VerificationRequirement) RequiresVerification() bool {
	return r != VerificationRequirementNone
}

const (
	// TicketSaleNameMaxLen is the longest sale name accepted, in characters.
	TicketSaleNameMaxLen = 100
	// LotteryMinWindow is the shortest window of a Lottery sale.
	LotteryMinWindow = 24 * time.Hour
	// LotteryMaxWindow is the longest window of a Lottery sale.
	LotteryMaxWindow = 14 * 24 * time.Hour
)

// TicketSale (受付) is one sale opportunity of a Series: its name, method and
// window. It is of one of two kinds, told apart by the Series' Organizer and
// mirrored on the sale by FindTime:
//
//   - An Organizer's sale (Series with an Organizer, FindTime nil) is
//     sold on the platform. It has a verification requirement and names the
//     events it sells; it sells every [TicketStock] of those events.
//   - A discovered sale (Series without an Organizer, FindTime set) was
//     found on the artist's official pages and is only reported to fans. It
//     names the events of its Series its pages say it is for, or, when they
//     do not say, is series-wide: for every event of its Series ([TicketSale.SeriesWide]).
//
// Mirrors liverty_music.entity.v1.TicketSale, which carries an Organizer's
// sale only.
type TicketSale struct {
	// ID is the surrogate primary key (UUIDv7).
	ID TicketSaleID
	// SeriesID is the Series whose events the sale covers.
	SeriesID string
	// Name is the label fans and members see (e.g. "ファンクラブ先行"), 1 to 100
	// characters, on every sale.
	Name string
	// Method is how tickets are allocated (FirstCome or Lottery).
	Method TicketSaleMethod
	// TimeZone is the IANA time zone the window's wall-clock times are read in:
	// on an Organizer's sale one of the time zones of its events' Venues, on a
	// discovered sale the zone its page states or its series' Venues share.
	TimeZone string
	// SaleStartTime is the instant the window opens: the sale's announced
	// wall-clock start, read in TimeZone and in whole minutes.
	SaleStartTime time.Time
	// SaleEndTime is the instant the window closes: after SaleStartTime, and on
	// an Organizer's sale no later than the start of every event the sale
	// covers (checked by the usecase, which reads the events).
	SaleEndTime time.Time
	// VerificationRequirement says whether a fan must hold an Active
	// IdentityVerification. Always None on a discovered sale.
	VerificationRequirement VerificationRequirement
	// FindTime is when discovery first stored a discovered sale; nil on
	// an Organizer's sale. It never changes once set.
	FindTime *time.Time
	// EventIDs are the events the sale is for, each an event of its Series and
	// each named once. An Organizer's sale names at least one: the events it
	// sells. A discovered sale names the events its pages say it is for, or is
	// [TicketSale.SeriesWide]; it never does both. A discovered sale that names
	// none and is not series-wide is for no event: it is what deleting or
	// merging away all the events it named leaves (see [TicketSale.IsFor]).
	EventIDs []string
	// SeriesWide is true on a discovered sale whose pages do not say which
	// events it is for, so it is for every event of its Series, one added
	// later too. It names no event, and an Organizer's sale is never
	// series-wide. Deleting or merging an event never changes it.
	SeriesWide bool
	// ResultDate is the calendar day on which a discovered lottery's results
	// are announced, a date without a zone: its year, month and day, at
	// midnight UTC. It is no earlier than the local date of SaleEndTime in
	// TimeZone. Nil when the pages do not state it, and always nil on a first-come sale and on an
	// Organizer's sale.
	ResultDate *time.Time
}

// NewTicketSale returns an Organizer's sale of the events with a generated
// UUIDv7 id and the verification requirement None.
func NewTicketSale(seriesID, name string, method TicketSaleMethod, timeZone string, saleStart, saleEnd time.Time, eventIDs ...string) *TicketSale {
	return &TicketSale{
		ID:            TicketSaleID(NewID()),
		SeriesID:      seriesID,
		Name:          name,
		Method:        method,
		TimeZone:      timeZone,
		SaleStartTime: saleStart,
		SaleEndTime:   saleEnd,
		EventIDs:      eventIDs,
	}
}

// IsDiscovered reports whether the sale is a discovered sale rather than an
// Organizer's sale.
func (s *TicketSale) IsDiscovered() bool {
	return s.FindTime != nil
}

// IsFor reports whether the sale is for the event of the given id in the given
// Series: it names the event, or it is series-wide and the event belongs to the
// sale's Series. A discovered sale that names no event and is not series-wide
// is for no event.
func (s *TicketSale) IsFor(eventID, seriesID string) bool {
	if slices.Contains(s.EventIDs, eventID) {
		return true
	}
	return s.SeriesWide && s.SeriesID == seriesID
}

// Validate reports whether the sale follows the TicketSale rules for its kind:
// a name, a method, a window with an end, no event named twice, and for an
// Organizer's sale at least one event, or for a discovered sale the
// verification requirement None. That every named event is one of the Series'
// events is checked with [TicketSale.CheckEventsOfSeries]. It fails with
// InvalidArgument, which callers return as it is.
func (s *TicketSale) Validate() error {
	if !s.Method.IsValid() {
		return apperr.New(codes.InvalidArgument, "sale method must be FirstCome or Lottery")
	}
	if s.SaleStartTime.IsZero() {
		return apperr.New(codes.InvalidArgument, "sale start time is required")
	}
	if _, err := LoadZone(s.TimeZone); err != nil {
		return err
	}
	if err := s.ValidateWindow(s.SaleStartTime, s.SaleEndTime); err != nil {
		return err
	}
	if s.SaleStartTime.Second() != 0 || s.SaleStartTime.Nanosecond() != 0 || s.SaleEndTime.Second() != 0 || s.SaleEndTime.Nanosecond() != 0 {
		return apperr.New(codes.InvalidArgument, "sale times must be in whole minutes")
	}
	if n := utf8.RuneCountInString(s.Name); n < 1 || n > TicketSaleNameMaxLen {
		return apperr.New(codes.InvalidArgument, "sale name must be 1 to 100 characters")
	}
	if err := s.validateEventsNamedOnce(); err != nil {
		return err
	}
	if s.IsDiscovered() {
		return s.validateDiscovered()
	}
	return s.validateOrganizers()
}

// validateEventsNamedOnce checks that no event is named twice.
func (s *TicketSale) validateEventsNamedOnce() error {
	events := make(map[string]struct{}, len(s.EventIDs))
	for _, id := range s.EventIDs {
		if _, dup := events[id]; dup {
			return apperr.New(codes.InvalidArgument, "a sale names each event at most once")
		}
		events[id] = struct{}{}
	}
	return nil
}

// validateDiscovered checks what only a discovered sale must hold: no
// verification requirement, and a result date only on a lottery, no earlier
// than the day of the sale end.
func (s *TicketSale) validateDiscovered() error {
	if s.VerificationRequirement != VerificationRequirementNone {
		return apperr.New(codes.InvalidArgument, "a discovered sale has no verification requirement")
	}
	if s.SeriesWide && len(s.EventIDs) > 0 {
		return apperr.New(codes.InvalidArgument, "a series-wide sale names no event")
	}
	if s.ResultDate == nil {
		return nil
	}
	if s.Method != TicketSaleMethodLottery {
		return apperr.New(codes.InvalidArgument, "only a lottery has a result date")
	}
	if !IsResultDateOnOrAfterEnd(*s.ResultDate, s.SaleEndTime, s.Location()) {
		return apperr.New(codes.InvalidArgument, "a result date is no earlier than the day of the sale end")
	}
	return nil
}

// validateOrganizers checks what only an Organizer's sale must hold: no
// result date, and at least one event.
func (s *TicketSale) validateOrganizers() error {
	if s.SeriesWide {
		return apperr.New(codes.InvalidArgument, "an Organizer's sale is never series-wide")
	}
	if s.ResultDate != nil {
		return apperr.New(codes.InvalidArgument, "an Organizer's sale has no result date")
	}
	if len(s.EventIDs) == 0 {
		return apperr.New(codes.InvalidArgument, "an Organizer's sale names at least one event")
	}
	return nil
}

// Location returns the sale's time zone; nil when it is not a known IANA name.
func (s *TicketSale) Location() *time.Location {
	loc, err := LoadZone(s.TimeZone)
	if err != nil {
		return nil
	}
	return loc
}

// DrawDueAt reports whether the Lottery sale's draw is due at now: its end
// time is at least [LotteryDrawDelay] before now. Whether entries are left to
// draw is not part of it.
func (s *TicketSale) DrawDueAt(now time.Time) bool {
	return !s.SaleEndTime.After(now.Add(-LotteryDrawDelay))
}

// HasPendingMilestoneAt reports whether the sale has a pending milestone at now
// within lookahead and lookback: its start time is no later than now plus
// lookahead and its end time is no earlier than now minus lookback.
func (s *TicketSale) HasPendingMilestoneAt(now time.Time, lookahead, lookback time.Duration) bool {
	return !s.SaleStartTime.After(now.Add(lookahead)) && !s.SaleEndTime.Before(now.Add(-lookback))
}

// IsResultDateOnOrAfterEnd reports whether the result date (a calendar day, see
// [TicketSale.ResultDate]) is no earlier than the day of end in loc, the sale's
// time zone.
func IsResultDateOnOrAfterEnd(resultDate, end time.Time, loc *time.Location) bool {
	y, m, d := resultDate.Date()
	return !time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Before(LocalDateIn(end, loc))
}

// CheckEventsOfSeries reports whether every event the sale names is among
// events and belongs to the sale's Series. It fails with InvalidArgument,
// which callers return as it is.
func (s *TicketSale) CheckEventsOfSeries(events []*Event) error {
	series := make(map[string]string, len(events))
	for _, e := range events {
		series[e.ID] = e.SeriesID
	}
	for _, id := range s.EventIDs {
		if got, ok := series[id]; !ok || got != s.SeriesID {
			return apperr.New(codes.InvalidArgument, "every event of a sale must be an event of its Series")
		}
	}
	return nil
}

// ValidateWindow reports whether start and end form a valid window for the
// sale's method and kind: the end is set and after the start, and an
// Organizer's Lottery window lasts 1 to 14 days. It does not read the sale's
// stored window, so a usecase can check a new window before storing it.
func (s *TicketSale) ValidateWindow(start, end time.Time) error {
	if end.IsZero() {
		return apperr.New(codes.InvalidArgument, "a sale needs an end time")
	}
	if !end.After(start) {
		return apperr.New(codes.InvalidArgument, "sale end must be after the sale start")
	}
	if s.Method == TicketSaleMethodLottery && !s.IsDiscovered() {
		// Counted on the local date-times, so a window across a daylight
		// saving change still lasts its calendar days.
		loc := s.Location()
		if loc == nil {
			return apperr.New(codes.InvalidArgument, "a sale needs a time zone")
		}
		if d := CivilTime(end, loc).Sub(CivilTime(start, loc)); d < LotteryMinWindow || d > LotteryMaxWindow {
			return apperr.New(codes.InvalidArgument, "a lottery window must last 1 to 14 days")
		}
	}
	return nil
}

// IsNotYetOverAt reports whether the sale is not yet over at t: t is before
// its end time.
func (s *TicketSale) IsNotYetOverAt(t time.Time) bool {
	return t.Before(s.SaleEndTime)
}

// IsLotteryClosedAt reports whether the sale is an Organizer's Lottery whose
// window has closed at t (a discovered sale has no entries). Its Entered entries then wait for the draw, which takes the
// winners' tickets from their stocks.
func (s *TicketSale) IsLotteryClosedAt(t time.Time) bool {
	return s.Method == TicketSaleMethodLottery && !s.IsDiscovered() && !s.IsNotYetOverAt(t)
}

// CheckDrawnFor reports whether the draw of a closed Lottery sale has taken
// its winners' tickets from one stock: it has when entered, the number of the
// sale's entries for that stock that are still Entered, is 0. It fails with
// FailedPrecondition otherwise. A first-come checkout of the stock waits for
// it, but not one of another stock of the event, whose entries are not
// counted.
func (s *TicketSale) CheckDrawnFor(entered int) error {
	if entered > 0 {
		return apperr.New(codes.FailedPrecondition, "a closed lottery of the event is not drawn yet")
	}
	return nil
}

// CheckEndsBeforeStarts checks the sale's end time against the start times of
// the events it names. A Lottery sale must end before every start, and a
// FirstCome sale no later than every start. It fails with FailedPrecondition.
func (s *TicketSale) CheckEndsBeforeStarts(starts []time.Time) error {
	for _, start := range starts {
		if s.Method == TicketSaleMethodLottery && !s.SaleEndTime.Before(start) {
			return apperr.New(codes.FailedPrecondition, "a lottery sale must end before every event starts")
		}
		if s.Method == TicketSaleMethodFirstCome && s.SaleEndTime.After(start) {
			return apperr.New(codes.FailedPrecondition, "a first-come sale must end no later than every event's start")
		}
	}
	return nil
}

// CheckTimeZoneOfEvents reports whether the sale's time zone is the time zone
// of the Venue of one of the events it names, among events. It fails with
// InvalidArgument, which callers return as it is.
func (s *TicketSale) CheckTimeZoneOfEvents(events []*Event) error {
	named := make(map[string]bool, len(s.EventIDs))
	for _, id := range s.EventIDs {
		named[id] = true
	}
	for _, e := range events {
		if named[e.ID] && e.Venue != nil && e.Venue.TimeZone != nil && *e.Venue.TimeZone == s.TimeZone {
			return nil
		}
	}
	return apperr.New(codes.InvalidArgument, "a sale's time zone must be the time zone of one of its events' venues")
}

// IsOpenFirstComeAt reports whether the sale is a FirstCome sale whose window
// is open at t. Sales of one event never overlap, so at most one is. A
// discovered sale sells no TicketStock, so it is never one to buy from.
func (s *TicketSale) IsOpenFirstComeAt(t time.Time) bool {
	return s.Method == TicketSaleMethodFirstCome && !s.IsDiscovered() && s.IsOpenAt(t)
}

// TicketSaleEventFacts is what a TicketSale's creation reads about one event
// the sale names.
type TicketSaleEventFacts struct {
	// Published is true when the event is PUBLISHED.
	Published bool
	// StartTime is the event's start time; nil when unknown.
	StartTime *time.Time
	// HasStock is true when the event has at least one TicketStock.
	HasStock bool
}

// TicketSaleCreateSnapshot is what is read to decide whether a TicketSale can
// be created.
type TicketSaleCreateSnapshot struct {
	// SeriesEvents are the events of the Organizer's Series.
	SeriesEvents []*Event
	// EventFacts are the facts about each event the sale names, by id.
	EventFacts map[string]TicketSaleEventFacts
	// OrganizerHasBusinessDetails is true when the Organizer's business
	// details are complete.
	OrganizerHasBusinessDetails bool
	// OtherSales are the stored sales of the events the sale names; the
	// sale's own stored window is not compared.
	OtherSales []*TicketSale
}

// CheckCreate decides, in this order, whether the sale can be created from
// snapshot: every event is an event of its Series (InvalidArgument), then,
// failing with FailedPrecondition: every event is published, every event has a
// start time, every event has a ticket stock, the end time fits the starts
// ([TicketSale.CheckEndsBeforeStarts]), the Organizer's business details are
// complete, and the window overlaps no other sale of an event.
func (s *TicketSale) CheckCreate(snapshot TicketSaleCreateSnapshot) error {
	if err := s.CheckEventsOfSeries(snapshot.SeriesEvents); err != nil {
		return err
	}
	for _, id := range s.EventIDs {
		if !snapshot.EventFacts[id].Published {
			return apperr.New(codes.FailedPrecondition, "an event of the sale is not published")
		}
	}
	known := make([]*time.Time, len(s.EventIDs))
	for i, id := range s.EventIDs {
		known[i] = snapshot.EventFacts[id].StartTime
	}
	starts, err := RequireStartTimes(known)
	if err != nil {
		return err
	}
	for _, id := range s.EventIDs {
		if !snapshot.EventFacts[id].HasStock {
			return apperr.New(codes.FailedPrecondition, "an event of the sale has no ticket stock")
		}
	}
	if err := s.CheckEndsBeforeStarts(starts); err != nil {
		return err
	}
	if !snapshot.OrganizerHasBusinessDetails {
		return apperr.New(codes.FailedPrecondition, "the organizer has no complete business details")
	}
	return s.CheckNoOverlap(snapshot.OtherSales)
}

// RequireStartTimes returns the start times of the events a sale names, each
// of which must be known. It fails with FailedPrecondition when one is not.
func RequireStartTimes(starts []*time.Time) ([]time.Time, error) {
	out := make([]time.Time, 0, len(starts))
	for _, start := range starts {
		if start == nil {
			return nil, apperr.New(codes.FailedPrecondition, "an event of the sale has no start time")
		}
		out = append(out, *start)
	}
	return out, nil
}

// CheckNoOverlap fails with FailedPrecondition when the sale's window overlaps
// the window of any of others, the other sales of its events. The sale's own
// stored window is not compared, and neither is a discovered sale's: it only
// reports what the pages say and sells nothing, so it never keeps a sale of
// the Organizer from opening.
func (s *TicketSale) CheckNoOverlap(others []*TicketSale) error {
	for _, other := range others {
		if other.ID != s.ID && !other.IsDiscovered() && s.Overlaps(other) {
			return apperr.New(codes.FailedPrecondition, "the window overlaps another sale of an event")
		}
	}
	return nil
}

// IsSameDiscoveredSale reports whether the discovered sale d is the stored
// discovered sale s found again: the same Series and method, and a start on the
// same day in the sale's time zone. A later discovery of the same sale (the
// page's times corrected) is matched to it by this identity, not by id.
func (s *TicketSale) IsSameDiscoveredSale(d *DiscoveredTicketSale) bool {
	loc := s.Location()
	return s.IsDiscovered() && loc != nil && s.SeriesID == d.SeriesID && s.Method == d.Method &&
		LocalDateIn(s.SaleStartTime, loc).Equal(LocalDateIn(d.SaleStartTime, loc))
}

// MergeDiscovered returns the sale as it is stored after the discovered sale d
// of the same identity ([TicketSale.IsSameDiscoveredSale]) is merged into it:
// it keeps its id, Series, method and discovered time and takes the new name
// and times. It takes the new result date when there is one; otherwise it
// keeps the stored one while it is no earlier than the day of the new end
// time in the sale's zone, and clears it once a later end time makes it impossible.
func (s *TicketSale) MergeDiscovered(d *DiscoveredTicketSale) *TicketSale {
	merged := *s
	merged.Name = d.Name
	merged.TimeZone = d.TimeZone
	merged.SaleStartTime = d.SaleStartTime
	merged.SaleEndTime = d.SaleEndTime
	switch {
	case d.ResultDate != nil:
		merged.ResultDate = d.ResultDate
	case s.ResultDate != nil && IsResultDateOnOrAfterEnd(*s.ResultDate, d.SaleEndTime, d.Location()):
		merged.ResultDate = s.ResultDate
	default:
		merged.ResultDate = nil
	}
	return &merged
}

// IsOpenAt reports whether the window is open at t: at or after the start
// and before the end.
func (s *TicketSale) IsOpenAt(t time.Time) bool {
	return !t.Before(s.SaleStartTime) && t.Before(s.SaleEndTime)
}

// Overlaps reports whether the two sales' windows overlap: each starts
// before the other ends. Back-to-back windows do not overlap.
func (s *TicketSale) Overlaps(other *TicketSale) bool {
	return s.SaleStartTime.Before(other.SaleEndTime) && other.SaleStartTime.Before(s.SaleEndTime)
}

// IsDrawnAt reports whether an Organizer's Lottery sale counts as drawn at t,
// given how many of its LotteryEntries are Entered: t is at or after its end
// time and none is Entered. A closed sale with no entries counts as drawn; a
// discovered sale is never drawn.
func (s *TicketSale) IsDrawnAt(t time.Time, enteredEntries int) bool {
	return s.Method == TicketSaleMethodLottery && !s.IsDiscovered() && !t.Before(s.SaleEndTime) && enteredEntries == 0
}

// OrganizersSales returns the sales of sales that sell TicketStocks, in their
// order: every sale that is not a discovered one. TicketSaleRepository.ListByEvent
// returns both kinds, since a discovered sale names the events its pages say
// it is for; a reader that sells, lists to fans or counts an event's sales
// uses this.
func OrganizersSales(sales []*TicketSale) []*TicketSale {
	out := make([]*TicketSale, 0, len(sales))
	for _, sale := range sales {
		if !sale.IsDiscovered() {
			out = append(out, sale)
		}
	}
	return out
}

// NamesEvent reports whether the sale names the event.
func (s *TicketSale) NamesEvent(eventID string) bool {
	return slices.Contains(s.EventIDs, eventID)
}

// TicketSaleRepository persists TicketSales and the events they name.
// Implementations live in internal/infrastructure/database/rdb/.
//
// Every read that returns a sale returns the events it names: an Organizer's
// sale names at least one, a discovered sale names the events its pages say it
// is for, or none (a series-wide sale, or one left for no event). The
// series-wide attribute is read with the sale.
//
// Interfaces are defined where consumed (AGENTS.md rule).
type TicketSaleRepository interface {
	// Create stores the sale together with the events it names, or nothing,
	// and returns the sale with its events.
	//
	// # Possible errors
	//
	//  - InvalidArgument: the sale breaks the TicketSale rules or names the
	//    same event twice.
	//  - FailedPrecondition: the Series or a named event does not exist.
	//  - Internal: database failure.
	Create(ctx context.Context, sale *TicketSale) (*TicketSale, error)

	// Get returns the TicketSale with the given id with the events it names.
	//
	// # Possible errors
	//
	//  - NotFound: no TicketSale has the id.
	//  - Internal: database failure.
	Get(ctx context.Context, id TicketSaleID) (*TicketSale, error)

	// ListByEvent returns every sale that names the event, each with the
	// events it names, ordered by start time. It returns an empty slice when
	// no sale names the event. The event's stocks are read with
	// [TicketStockRepository.ListByEvent].
	//
	// # Possible errors
	//
	//  - Internal: database failure.
	ListByEvent(ctx context.Context, eventID string) ([]*TicketSale, error)

	// ListDueForDraw returns every Organizer's Lottery sale whose end time is
	// at least [LotteryDrawDelay] before now and that still has an Entered
	// LotteryEntry, each with its events. A discovered sale is never returned:
	// the platform takes no entries for it. It returns an empty slice when
	// none is due.
	//
	// # Possible errors
	//
	//  - Internal: database failure.
	ListDueForDraw(ctx context.Context, now time.Time) ([]*TicketSale, error)

	// UpsertDiscovered stores a discovered sale. The known discovered sale with
	// the same series and method and a start time on the same calendar day, each
	// read in its sale's time zone, is the same sale: its name, time zone, start
	// and end times are replaced with the discovered ones, its result date is
	// replaced only when the discovered sale has one (a stored result date
	// before the day of the new end time is cleared), its id, series, method
	// and discovered time are kept, and UpsertOutcomeUpdated is returned with
	// its id, and the events the known sale names are kept as they are.
	// Otherwise a new discovered sale, naming the events the discovered sale
	// names, with the discovered result date when there is one, a new id and
	// the current time as discovered time, is created, and
	// UpsertOutcomeInserted is returned with the new id. A named event that no
	// longer exists (merged or deleted while the search ran) is left out of the
	// new sale; when the sale named events and none exists, it is skipped.
	//
	// A discovered sale with a zero start or end time is skipped: ("",
	// UpsertOutcomeSkipped, nil), nothing written. It never removes a sale.
	//
	// # Possible errors
	//
	//  - InvalidArgument: the sale names no series, has no name or breaks the
	//    TicketSale rules for a discovered sale at now.
	//  - FailedPrecondition: the series does not exist or has an Organizer, or
	//    an event the sale names is an event of another series.
	//  - Unavailable: the announcement could not be recorded; nothing is
	//    stored.
	//  - Internal: database failure.
	//
	// # Announces
	//
	// TICKET_SALE.discovered with the TicketSale, together with the insert, when it
	// creates the sale. Nothing when it updates or skips one.
	UpsertDiscovered(ctx context.Context, sale *DiscoveredTicketSale, now time.Time) (TicketSaleID, UpsertOutcome, error)

	// ListBySeries returns every sale of the series, of either kind, each with
	// its events, ordered by start time, earliest first. A series with no
	// sale, or one that does not exist, returns an empty slice.
	//
	// # Possible errors
	//
	//  - InvalidArgument: seriesID is empty.
	//  - Internal: database failure.
	ListBySeries(ctx context.Context, seriesID string) ([]*TicketSale, error)

	// ListWithPendingMilestones returns every sale, discovered or an
	// Organizer's, whose start time is no later than now plus lookahead and
	// whose end time is no earlier than now minus lookback, ordered by start
	// time, each with its events. An Organizer's sale is returned only while
	// its Series is Published (at least one of its events is PUBLISHED).
	//
	// # Possible errors
	//
	//  - InvalidArgument: lookahead is not positive or lookback is negative.
	//  - Internal: database failure.
	ListWithPendingMilestones(ctx context.Context, now time.Time, lookahead, lookback time.Duration) ([]*TicketSale, error)

	// SetWindow stores saleStart and saleEnd as the sale's window, read in
	// timeZone, leaves its other attributes and its events unchanged, and
	// returns the updated sale with its events.
	//
	// # Possible errors
	//
	//  - InvalidArgument: the window breaks the TicketSale rules.
	//  - NotFound: no TicketSale has the id.
	//  - Internal: database failure.
	SetWindow(ctx context.Context, id TicketSaleID, timeZone string, saleStart, saleEnd time.Time) (*TicketSale, error)

	// SetVerificationRequirement sets the sale's verification requirement,
	// leaves its other attributes and its events unchanged, and returns the
	// updated sale.
	//
	// # Possible errors
	//
	//  - InvalidArgument: id is empty.
	//  - NotFound: no TicketSale has the id.
	//  - Internal: database failure.
	SetVerificationRequirement(ctx context.Context, id TicketSaleID, req VerificationRequirement) (*TicketSale, error)
}
