package entity

import (
	"context"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// ResaleEntryID is the opaque identifier for a single ResaleEntry.
//
// Mirrors liverty_music.entity.v1.ResaleEntryId.value (a UUID string).
type ResaleEntryID string

// ResaleEntryState is the lifecycle state of a [ResaleEntry]. Values mirror
// the proto enum liverty_music.entity.v1.ResaleEntryState and the stored
// state.
//
//	[*] --> Entered --> Won | Lost | Lapsed | Withdrawn
//	Won --> Lost (the win could not be charged)
type ResaleEntryState int8

const (
	// ResaleEntryStateUnspecified is the zero value and is never persisted.
	ResaleEntryStateUnspecified ResaleEntryState = 0

	// ResaleEntryStateEntered means the entry waits for a draw with its card
	// authorization in place.
	ResaleEntryStateEntered ResaleEntryState = 1

	// ResaleEntryStateWon means a draw allocated listings to the entry. Its
	// card authorization is captured afterwards, so its Order is Pending until
	// it is Paid.
	ResaleEntryStateWon ResaleEntryState = 2

	// ResaleEntryStateLost means the entry ended without tickets for its lost
	// reason. Its Order is Void and its card authorization is released.
	ResaleEntryStateLost ResaleEntryState = 3

	// ResaleEntryStateLapsed means the entry ended at a draw because its card
	// authorization would expire too soon to charge a win. Its Order is Void.
	ResaleEntryStateLapsed ResaleEntryState = 4

	// ResaleEntryStateWithdrawn means the fan withdrew the entry while it was
	// Entered. Its Order is Void.
	ResaleEntryStateWithdrawn ResaleEntryState = 5
)

// String returns the lowercase state name.
func (s ResaleEntryState) String() string {
	switch s {
	case ResaleEntryStateEntered:
		return "entered"
	case ResaleEntryStateWon:
		return "won"
	case ResaleEntryStateLost:
		return "lost"
	case ResaleEntryStateLapsed:
		return "lapsed"
	case ResaleEntryStateWithdrawn:
		return "withdrawn"
	default:
		return "UNSPECIFIED"
	}
}

// ResaleEntryLostReason is why a Lost ResaleEntry lost. The numbers are the
// stored values; an entry that is not Lost has no reason.
type ResaleEntryLostReason int16

const (
	// ResaleEntryLostReasonUnspecified is the zero value: the entry is not
	// Lost. Never persisted.
	ResaleEntryLostReasonUnspecified ResaleEntryLostReason = 0

	// ResaleEntryLostReasonNoTicketLeft means no listing was left for the
	// entry at its event's last draw.
	ResaleEntryLostReasonNoTicketLeft ResaleEntryLostReason = 1

	// ResaleEntryLostReasonConcertCancelled means the concert was cancelled
	// (中止): while the entry was Entered, so the next draw ended it, or after
	// it won but before its card authorization was captured, so nothing was
	// charged.
	ResaleEntryLostReasonConcertCancelled ResaleEntryLostReason = 2

	// ResaleEntryLostReasonCardNotCharged means the entry won but its Order's
	// card authorization could not be captured.
	ResaleEntryLostReasonCardNotCharged ResaleEntryLostReason = 3

	// ResaleEntryLostReasonPaymentNotCompletedBeforeShow means the entry won
	// but its payment could not be completed before its event's start time,
	// so its card authorization was released without a charge.
	ResaleEntryLostReasonPaymentNotCompletedBeforeShow ResaleEntryLostReason = 4

	// ResaleEntryLostReasonListingCancelled means the entry won and its card
	// authorization was captured, but a listing allocated to it was cancelled
	// before its tickets were issued, because the Order of the fan who listed
	// it was refunded; the charge was refunded in full.
	ResaleEntryLostReasonListingCancelled ResaleEntryLostReason = 5
)

// ResaleEntry is one fan account's application, through its Order, for
// official resale (公式リセール) tickets of one sold-out TicketStock: a
// companion group of tickets allocated all-or-nothing by a daily draw, paid by
// the Order's card authorization placed when the fan applies and captured only
// on a win. It belongs to no TicketSale; its supply is the stock's
// ResaleListings. The fan, the TicketStock, the ticket count, the card
// authorization and the referral code are the Order's.
//
// Mirrors liverty_music.entity.v1.ResaleEntry.
type ResaleEntry struct {
	// ID is the surrogate primary key (UUIDv7).
	ID ResaleEntryID
	// OrderID is the Order the entry applies for; one entry per Order.
	OrderID OrderID
	// State is the entry's lifecycle state.
	State ResaleEntryState
	// LostReason is why the entry lost; unspecified unless State is Lost.
	LostReason ResaleEntryLostReason
	// CreateTime is when the fan applied.
	CreateTime time.Time
	// DrawTime is the draw that ended the entry (won, lost or lapsed at); nil
	// while Entered and on a Withdrawn entry.
	DrawTime *time.Time
	// WithdrawTime is when the fan withdrew the entry; nil unless Withdrawn.
	WithdrawTime *time.Time
	// EndedEmailSendTime is when the email telling the fan that the entry
	// lapsed or lost was sent; nil until then.
	EndedEmailSendTime *time.Time
	// CardAuthorizationExpireTime is when the Order's card authorization can no
	// longer be charged; read with the entries a draw takes, nil otherwise.
	CardAuthorizationExpireTime *time.Time
	// Order is the Order the entry applies for, read with every entry.
	Order *Order
}

// BelongsTo reports whether the entry is the user's: its Order is. An entry
// read without its Order belongs to nobody.
func (e *ResaleEntry) BelongsTo(userID UserID) bool {
	return e.Order != nil && e.Order.BelongsTo(userID)
}

// NewResaleEntry returns an Entered entry for order, applied for at now, with
// a generated UUIDv7 id and no draw time, and names it as order's source.
// order is Pending and carries the card authorization the entry is made from.
func NewResaleEntry(order *Order, now time.Time) *ResaleEntry {
	e := &ResaleEntry{
		ID:         ResaleEntryID(NewID()),
		OrderID:    order.ID,
		State:      ResaleEntryStateEntered,
		CreateTime: now,
		Order:      order,
	}
	order.ResaleEntryID = e.ID
	return e
}

// ResaleCreateSnapshot is what a repository reads, under the locks it takes,
// to decide whether a ResaleEntry can be created.
type ResaleCreateSnapshot struct {
	// Stock is the entry's TicketStock with its counts at the entry's time.
	Stock *TicketStock
	// Event is the stock's event with its start time, publish state and
	// per-account limit.
	Event *Event
	// EnteredForEvent is true when the fan already has an Entered resale entry
	// for a stock of the event.
	EnteredForEvent bool
	// Held is what the fan holds for the event at the entry's time.
	Held HeldTickets
}

// CheckCreate decides whether the entry can be created from snapshot, in this
// order:
//
//   - an event without a start time fails with Internal: a TicketSale cannot
//     name an Event without one and an Event fixes its start time once a
//     TicketSale names it, so a fan cannot reach it;
//   - the stock's resale must be open at the entry's time
//     ([TicketStock.IsResaleOpenAt]), or it fails with FailedPrecondition;
//   - one Entered entry per fan per event, or AlreadyExists;
//   - the application must fit the event's per-account limit and the seat type
//     the fan holds ([Event.Fits]), or FailedPrecondition.
//
// An entry whose Order already holds the card authorization is returned by the
// repository before this is asked.
func (e *ResaleEntry) CheckCreate(s ResaleCreateSnapshot) error {
	if _, ok := s.Event.StartInstant(); !ok {
		return apperr.New(codes.Internal, "the event of a resale stock has no start time")
	}
	if !s.Stock.IsResaleOpenAt(e.CreateTime, s.Event) {
		return apperr.New(codes.FailedPrecondition, "the stock's resale is not open")
	}
	if s.EnteredForEvent {
		return apperr.New(codes.AlreadyExists, "the user already has an entered resale entry for the event")
	}
	if !s.Event.Fits(s.Held, s.Stock.SeatTypeID, e.Order.TicketCount) {
		return apperr.New(codes.FailedPrecondition, "the application does not fit the event's per-account limit or seat type")
	}
	return nil
}

// Drawn returns a copy of the entry as a draw at drawTime leaves it in state:
// Won, Lapsed or Lost with its lost reason. A Won entry's Order stays
// Pending; every other state voids it.
func (e *ResaleEntry) Drawn(state ResaleEntryState, reason ResaleEntryLostReason, drawTime time.Time) *ResaleEntry {
	copied := *e
	copied.State = state
	copied.DrawTime = &drawTime
	if state == ResaleEntryStateLost {
		copied.LostReason = reason
	}
	if copied.Order != nil && state != ResaleEntryStateWon {
		order := *copied.Order
		order.Status = OrderStatusVoid
		copied.Order = &order
	}
	return &copied
}

// CheckChargeable reports whether the entry's Order may be charged: the entry
// is Won and its Order Pending. It fails with FailedPrecondition otherwise.
func (e *ResaleEntry) CheckChargeable() error {
	if e.State != ResaleEntryStateWon {
		return apperr.New(codes.FailedPrecondition, "resale entry is not Won; nothing is charged")
	}
	return e.Order.CheckChargeable()
}

// AwaitsDraw reports whether the entry still waits for a draw: it is Entered.
func (e *ResaleEntry) AwaitsDraw() bool {
	return e.State == ResaleEntryStateEntered
}

// NextDrawTime returns the next resale draw of the entry's event, which starts
// at the instant eventStart at a Venue in venueZone, after now: nil unless the
// entry awaits a draw, the event has a start time and its last draw is still
// to come ([NextResaleDrawTime]).
func (e *ResaleEntry) NextDrawTime(now time.Time, eventStart *time.Time, venueZone *time.Location) *time.Time {
	if !e.AwaitsDraw() || eventStart == nil || venueZone == nil {
		return nil
	}
	next, ok := NextResaleDrawTime(now, *eventStart, venueZone)
	if !ok {
		return nil
	}
	return &next
}

// NeedsEndedEmail reports whether the entry's end is told to the fan by an
// ended email: it is Lapsed or Lost. A Won or Withdrawn entry, or one still
// Entered, is not.
func (e *ResaleEntry) NeedsEndedEmail() bool {
	return e.State == ResaleEntryStateLapsed || e.State == ResaleEntryStateLost
}

// EndedEmailDue reports whether the entry's ended email is still to be sent:
// the entry needs one ([ResaleEntry.NeedsEndedEmail]) and none has been sent.
// One email per entry; a failure between sending and recording the send can
// lead to a second email on retry.
func (e *ResaleEntry) EndedEmailDue() bool {
	return e.NeedsEndedEmail() && e.EndedEmailSendTime == nil
}

// IsWithdrawable reports whether the fan may withdraw the entry: only while
// it is Entered.
func (e *ResaleEntry) IsWithdrawable() bool {
	return e.State == ResaleEntryStateEntered
}

// RevertWin makes a Won entry whose Order is Pending Lost with the reason,
// and its Order Void, so the listings allocated to it that are still Listed
// are free for the next draw ([ResaleListing.IsFreeForDrawAt]); a Cancelled
// one never is. An entry already Lost is left as it is. It fails with
// FailedPrecondition for an entry that is not a Won entry with a Pending
// Order.
func (e *ResaleEntry) RevertWin(reason ResaleEntryLostReason) error {
	if e.State == ResaleEntryStateLost {
		return nil
	}
	if e.State != ResaleEntryStateWon || e.Order == nil || e.Order.Status != OrderStatusPending {
		return apperr.New(codes.FailedPrecondition, "only a won resale entry whose order is pending can be made lost")
	}
	e.State, e.LostReason = ResaleEntryStateLost, reason
	e.Order.Status = OrderStatusVoid
	return nil
}

// ResaleChargeGate is whether a Won ResaleEntry's card authorization may be
// charged yet, decided from the event before each try.
type ResaleChargeGate int8

const (
	// ResaleChargeGateOpen means the concert is published and the show has not
	// begun: the card authorization is charged.
	ResaleChargeGateOpen ResaleChargeGate = iota
	// ResaleChargeGateConcertStopped means the event is no longer published:
	// nothing is charged, except that an earlier try may have charged the card
	// authorization with its outcome unknown ([CardAuthorization.CountsAsCharged]).
	ResaleChargeGateConcertStopped
	// ResaleChargeGateShowBegan means the event's start time has come: no
	// charge is tried any more.
	ResaleChargeGateShowBegan
)

// ResaleChargeGateAt decides whether a Won entry's card authorization may be
// charged at now for an event starting at start. A concert no longer
// published stops the charge before the clock does.
func ResaleChargeGateAt(published bool, now, start time.Time) ResaleChargeGate {
	switch {
	case !published:
		return ResaleChargeGateConcertStopped
	case !now.Before(start):
		return ResaleChargeGateShowBegan
	}
	return ResaleChargeGateOpen
}

// ResaleChargeOutcome is how the charge of a Won ResaleEntry ended.
type ResaleChargeOutcome int8

const (
	// ResaleChargeOutcomeCharged means the card authorization was charged: the
	// Order is issued.
	ResaleChargeOutcomeCharged ResaleChargeOutcome = iota
	// ResaleChargeOutcomeConcertCancelled means the concert stopped before any
	// charge.
	ResaleChargeOutcomeConcertCancelled
	// ResaleChargeOutcomeCardNotCharged means the card authorization can no
	// longer be charged.
	ResaleChargeOutcomeCardNotCharged
	// ResaleChargeOutcomeShowBegan means the show began without a successful
	// charge; the entry is Lost only once the payment provider confirms
	// nothing was charged.
	ResaleChargeOutcomeShowBegan
)

// ResaleChargeOutcomeAt returns how the charge ended at gate: charged tells
// whether the card authorization was charged (for a stopped concert, whether
// it counts as charged). A show that began leaves the charge open.
func ResaleChargeOutcomeAt(gate ResaleChargeGate, charged bool) ResaleChargeOutcome {
	switch {
	case gate == ResaleChargeGateShowBegan:
		return ResaleChargeOutcomeShowBegan
	case charged:
		return ResaleChargeOutcomeCharged
	case gate == ResaleChargeGateConcertStopped:
		return ResaleChargeOutcomeConcertCancelled
	}
	return ResaleChargeOutcomeCardNotCharged
}

// LostReason is why the entry becomes Lost for the outcome; unspecified for a
// charged one.
func (o ResaleChargeOutcome) LostReason() ResaleEntryLostReason {
	switch o {
	case ResaleChargeOutcomeConcertCancelled:
		return ResaleEntryLostReasonConcertCancelled
	case ResaleChargeOutcomeCardNotCharged:
		return ResaleEntryLostReasonCardNotCharged
	case ResaleChargeOutcomeShowBegan:
		return ResaleEntryLostReasonPaymentNotCompletedBeforeShow
	}
	return ResaleEntryLostReasonUnspecified
}

// ResaleDrawHour is the hour, in the time zone of the event's Venue, of the
// daily resale draw.
const ResaleDrawHour = 12

// ResaleLapseLead is how long after a draw a card authorization must still be
// chargeable for its entry to take part: a Won entry is charged, with
// retries, within this time.
const ResaleLapseLead = 24 * time.Hour

// ResaleDrawAt reports whether a resale draw of the event starting at the
// instant start at a Venue in venueZone runs at t, and whether it is the
// event's last: 12:00 in venueZone on every day before the event's day, and the
// event's resale deadline on its day, which is the last draw
// ([ResaleDeadlineAt]).
func ResaleDrawAt(t, start time.Time, venueZone *time.Location) (draw, last bool) {
	deadline := ResaleDeadlineAt(start, venueZone)
	if t.Equal(deadline) {
		return true, true
	}
	if !t.Before(deadline) {
		return false, false
	}
	local := t.In(venueZone)
	return local.Hour() == ResaleDrawHour && local.Minute() == 0 && local.Second() == 0 && local.Nanosecond() == 0, false
}

// ResaleLastDrawMissed reports whether t is after the resale deadline of the
// event starting at start. A stock that still has Entered entries then
// missed its last draw (the worker was down at the deadline, and the
// schedule does not backfill): the next run ends them as the last draw
// would have, except that it allocates no listing, since every listing
// expired at the deadline.
func ResaleLastDrawMissed(t, start time.Time, venueZone *time.Location) bool {
	return t.After(ResaleDeadlineAt(start, venueZone))
}

// ResaleDrawDue decides whether a resale draw of the event starting at start
// runs at t: draw is true at a scheduled draw time ([ResaleDrawAt]), last when
// that draw is the event's last, and missed when t is past the deadline, so
// the last draw was missed ([ResaleLastDrawMissed]). due is draw or missed:
// a stock that still has Entered entries past its deadline is drawn now.
func ResaleDrawDue(t, start time.Time, venueZone *time.Location) (due, last, missed bool) {
	draw, last := ResaleDrawAt(t, start, venueZone)
	missed = ResaleLastDrawMissed(t, start, venueZone)
	return draw || missed, last, missed
}

// NextResaleDrawTime returns the first resale draw of the event starting at
// start that runs after now, and false when its last draw has passed.
func NextResaleDrawTime(now, start time.Time, venueZone *time.Location) (time.Time, bool) {
	deadline := ResaleDeadlineAt(start, venueZone)
	if !now.Before(deadline) {
		return time.Time{}, false
	}
	local := now.In(venueZone)
	next := time.Date(local.Year(), local.Month(), local.Day(), ResaleDrawHour, 0, 0, 0, venueZone)
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	if next.Before(deadline) {
		return next, true
	}
	return deadline, true
}

// TakesPartInDrawAt reports whether the entry takes part in a draw at
// drawTime: its card authorization is still chargeable [ResaleLapseLead] after
// the draw. An entry that does not take part lapses at that draw.
func (e *ResaleEntry) TakesPartInDrawAt(drawTime time.Time) bool {
	return e.CardAuthorizationExpireTime != nil && !e.CardAuthorizationExpireTime.Before(drawTime.Add(ResaleLapseLead))
}

// ResaleWin is one entry a draw makes Won with the listings allocated to it.
type ResaleWin struct {
	// Entry is the winning entry.
	Entry *ResaleEntry
	// Listings are the listings allocated to it, as many as its ticket count.
	Listings []ResaleListingID
}

// ResaleDrawOutcome is what one draw of one TicketStock records: the winners
// with their listings, the entries that lapse and the entries that lose, each
// with its lost reason. An entry in none of them stays Entered.
type ResaleDrawOutcome struct {
	// Winners become Won with their listings.
	Winners []ResaleWin
	// Lapsed become Lapsed.
	Lapsed []*ResaleEntry
	// Lost become Lost with LostReason.
	Lost []*ResaleEntry
	// LostReason is the reason of every entry in Lost.
	LostReason ResaleEntryLostReason
}

// DrawResale allocates the free listings of a TicketStock, oldest first, to
// its Entered entries in the given (random) order, all-or-nothing: an entry
// wins exactly as many listings as its Order's ticket count when that many are
// still free at its turn, and gets none otherwise. An entry whose card
// authorization would lapse before a win could be charged lapses. At the last
// draw every entry that did not win or lapse is Lost with no ticket left; at
// any other draw it stays Entered. When the concert is cancelled the draw
// allocates nothing and every entry is Lost with the concert cancelled.
func DrawResale(entries []*ResaleEntry, freeListings []ResaleListingID, drawTime time.Time, last, cancelled bool) ResaleDrawOutcome {
	if cancelled {
		return ResaleDrawOutcome{Lost: entries, LostReason: ResaleEntryLostReasonConcertCancelled}
	}
	var out ResaleDrawOutcome
	if last {
		out.LostReason = ResaleEntryLostReasonNoTicketLeft
	}
	remaining := freeListings
	for _, e := range entries {
		switch {
		case !e.TakesPartInDrawAt(drawTime):
			out.Lapsed = append(out.Lapsed, e)
		case e.Order.TicketCount <= len(remaining):
			out.Winners = append(out.Winners, ResaleWin{Entry: e, Listings: remaining[:e.Order.TicketCount:e.Order.TicketCount]})
			remaining = remaining[e.Order.TicketCount:]
		case last:
			out.Lost = append(out.Lost, e)
		}
	}
	return out
}

// ResaleDrawStock is a TicketStock with Entered resale entries, with its event
// and the event's start time, from which its draw times follow.
type ResaleDrawStock struct {
	// StockID is the TicketStock.
	StockID TicketStockID
	// EventID is its event.
	EventID string
	// StartTime is the instant the event starts, computed from its local date,
	// start time and Venue zone; nil when it has none or its zone is not known.
	StartTime *time.Time
	// VenueZone is the time zone of the event's Venue, in which the draws are
	// scheduled.
	VenueZone *time.Location
}

// ResaleEntryEndedEmail is the finished message telling a fan that their
// entry lapsed or lost, already rendered in the language of its Order's user.
type ResaleEntryEndedEmail struct {
	// Subject is the email subject line.
	Subject string
	// TextBody is the plain-text email body.
	TextBody string
}

// ResaleEntryEndedEmailSender sends an entry's ended email. Whether it is due
// is [ResaleEntry.EndedEmailDue]; the caller records the send
// (ResaleEntryRepository.MarkEndedEmailSent). The implementation lives in
// internal/infrastructure/mail/.
//
// Interfaces are defined where consumed (AGENTS.md rule).
type ResaleEntryEndedEmailSender interface {
	// SendEndedEmail sends msg to the address, tagged with the entry's id.
	//
	// The email carries emailID, the id of its [Email], as the email_id
	// metadata of the message, so [EmailFinder.Find] reports it; an empty one
	// adds none. It returns the id the mail service gave the message, empty
	// when the mail service was not asked (an address it never delivers to).
	//
	// # Possible errors
	//
	//   - InvalidArgument: the address or the message is empty.
	//   - Unavailable: email cannot be sent.
	SendEndedEmail(ctx context.Context, emailID string, id ResaleEntryID, to string, msg ResaleEntryEndedEmail) (messageID string, err error)
}

// ResaleEntryRepository persists [ResaleEntry] records together with their
// Orders. Every read returns the entry with its Order. Implementations live in
// internal/infrastructure/database/rdb/.
//
// Interfaces are defined where consumed (AGENTS.md rule).
type ResaleEntryRepository interface {
	// Create stores the new Entered entry together with its Pending Order
	// (entry.Order, which carries the authorized card authorization) at the
	// entry's create time, and records the card authorization's expiry time
	// (entry.CardAuthorizationExpireTime) for the draws. When an Order
	// already holds the card authorization, it stores nothing and returns
	// that Order's entry. It locks the user's users row first, so checking
	// and storing are one indivisible step with every other creation of an
	// Order by the user.
	//
	// # Possible errors
	//
	//  - InvalidArgument: the entry's Order has no card authorization; nothing
	//    is stored.
	//  - AlreadyExists: the user already has an Entered resale entry for the
	//    stock's event; nothing is stored.
	//  - FailedPrecondition: the stock's resale is not open at the create
	//    time, or the application does not fit the stock's event
	//    ([Event.Fits] with [OrderRepository.GetHeldForEvent]); nothing is
	//    stored.
	//  - NotFound: the TicketStock or the user does not exist; nothing is
	//    stored.
	//  - Unavailable: a lock wait timed out; nothing is stored.
	//  - Internal: database failure.
	Create(ctx context.Context, entry *ResaleEntry) (*ResaleEntry, error)

	// Get returns the entry with the given id, in any state.
	//
	// # Possible errors
	//
	//  - NotFound: no entry has the id.
	//  - Internal: database failure.
	Get(ctx context.Context, id ResaleEntryID) (*ResaleEntry, error)

	// GetByCardAuthorizationID returns the entry whose Order's card
	// authorization has the given id.
	//
	// # Possible errors
	//
	//  - NotFound: there is none.
	//  - Internal: database failure.
	GetByCardAuthorizationID(ctx context.Context, cardAuthorizationID string) (*ResaleEntry, error)

	// ListByUser returns every entry whose Order's user is the user, in every
	// state, newest first. It returns an empty slice when there is none.
	//
	// # Possible errors
	//
	//  - Internal: database failure.
	ListByUser(ctx context.Context, userID UserID) ([]*ResaleEntry, error)

	// ListEnteredByTicketStock returns every Entered entry whose Order is of
	// the stock, each with its card authorization's expiry time, in no
	// particular order. It returns an empty slice when there is none.
	//
	// # Possible errors
	//
	//  - Internal: database failure.
	ListEnteredByTicketStock(ctx context.Context, stockID TicketStockID) ([]*ResaleEntry, error)

	// PersistDrawOutcome records one draw of the stock at drawTime in one
	// transaction under the stock's row lock, which ResaleListing.Withdraw
	// and ResaleEntry.Withdraw also take: every winner becomes Won with the
	// draw time and its listings are allocated to it, every lapsing entry
	// becomes Lapsed and every loser Lost with the outcome's lost reason, both
	// with the draw time and their Orders Void. Every entry must still be
	// Entered and every listing still Listed and allocated to no entry or to
	// a Lost one; otherwise nothing is recorded.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: an entry is no longer Entered or a listing is no
	//     longer free for a draw; nothing is recorded.
	//   - Unavailable: an announcement cannot be recorded; nothing is recorded.
	//   - Internal: database failure.
	//
	// # Announces
	//
	// RESALE_ENTRY.won, RESALE_ENTRY.lapsed or RESALE_ENTRY.lost once per entry
	// it makes Won, Lapsed or Lost, with the entry as it is after the draw,
	// together with the outcome.
	PersistDrawOutcome(ctx context.Context, stockID TicketStockID, drawTime time.Time, outcome ResaleDrawOutcome) error

	// Withdraw makes the Entered entry Withdrawn at the time and its Order
	// Void, in one transaction under the row lock of its Order's TicketStock,
	// the lock a draw takes before it reads the Entered entries (design D8),
	// and returns the entry as it is after the change.
	//
	// # Possible errors
	//
	//   - NotFound: no entry has the id.
	//   - FailedPrecondition: the entry is no longer Entered, also when a draw
	//     running at the same moment recorded it first; nothing changes.
	//   - Unavailable: the announcement cannot be recorded; nothing changes.
	//   - Internal: database failure.
	//
	// # Announces
	//
	// RESALE_ENTRY.withdrawn with the Withdrawn entry, together with the
	// change. Nothing when it fails.
	Withdraw(ctx context.Context, id ResaleEntryID, at time.Time) (*ResaleEntry, error)

	// DrawUnderLock runs one draw of the stock at drawTime in one transaction
	// under the stock's row lock: it reads the stock's Entered entries (as
	// ListEnteredByTicketStock) and its listings free for a draw, oldest
	// first, passes them to decide and records decide's outcome as
	// PersistDrawOutcome does, so nothing it reads changes before it records
	// (design D4). It returns the outcome it recorded.
	//
	// # Possible errors
	//
	//   - Unavailable: an announcement cannot be recorded; nothing is recorded.
	//   - Internal: database failure.
	//
	// # Announces
	//
	// RESALE_ENTRY.won, RESALE_ENTRY.lapsed or RESALE_ENTRY.lost once per entry
	// it makes Won, Lapsed or Lost.
	DrawUnderLock(ctx context.Context, stockID TicketStockID, drawTime time.Time, decide func(entries []*ResaleEntry, freeListings []ResaleListingID) ResaleDrawOutcome) (ResaleDrawOutcome, error)

	// ListDueStocks returns every TicketStock with Entered entries, with its
	// event and the event's start time.
	//
	// # Possible errors
	//
	//   - Internal: database failure.
	ListDueStocks(ctx context.Context) ([]ResaleDrawStock, error)

	// RevertWin makes a Won entry whose Order is Pending Lost with the lost
	// reason (card not charged, payment not completed before the show,
	// concert cancelled, or listing cancelled after the charge was refunded)
	// and its Order Void, in one transaction under the row lock of its Order's
	// TicketStock, so the listings allocated to it that are still Listed are
	// free for the next draw. An entry already Lost is left as it is.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the entry is Entered, Lapsed or Withdrawn, or
	//     its Order is Paid or Refunded; nothing changes.
	//   - NotFound: no entry has the id.
	//   - Unavailable: the announcement cannot be recorded; nothing changes.
	//   - Internal: database failure.
	//
	// # Announces
	//
	// RESALE_ENTRY.lost with the entry as Lost, together with the
	// change. Nothing when the entry was already Lost.
	RevertWin(ctx context.Context, id ResaleEntryID, reason ResaleEntryLostReason) error

	// MarkEndedEmailSent sets the entry's ended email send time when it is
	// unset; an already set time is kept.
	//
	// # Possible errors
	//
	//   - NotFound: no entry has the id.
	//   - Internal: database failure.
	MarkEndedEmailSent(ctx context.Context, id ResaleEntryID, at time.Time) error
}
