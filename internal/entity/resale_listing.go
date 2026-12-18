package entity

import (
	"context"
	"log/slog"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// ErrResaleListingCancelled is the FailedPrecondition, with the reason
// RESALE_LISTING_CANCELLED, that [IssuanceRepository.Issue] returns when a
// listing allocated to the Won ResaleEntry it issues was cancelled, because
// the Order of the fan who listed it was refunded after the draw. Callers
// tell it from the Issue's other FailedPreconditions with errors.Is.
var ErrResaleListingCancelled = apperr.New(codes.FailedPrecondition,
	"a resale listing allocated to the entry was cancelled", apperr.WithReason("RESALE_LISTING_CANCELLED"))

// ResaleListingID is the opaque identifier for a single ResaleListing.
// Server-generated (UUIDv7).
//
// Mirrors liverty_music.entity.v1.ResaleListingId.value.
type ResaleListingID string

// ResaleListingStatus is the lifecycle of a ResaleListing. Values mirror the
// proto enum liverty_music.entity.v1.ResaleListingStatus.
//
//	Listed --> Sold | Withdrawn | Cancelled
//	Listed --> Expired   (derived when read, never stored)
type ResaleListingStatus int16

const (
	// ResaleListingStatusUnspecified is the zero value and is never persisted.
	ResaleListingStatusUnspecified ResaleListingStatus = 0
	// ResaleListingStatusListed is offered for resale.
	ResaleListingStatusListed ResaleListingStatus = 1
	// ResaleListingStatusSold means another fan's Order bought it.
	ResaleListingStatusSold ResaleListingStatus = 2
	// ResaleListingStatusWithdrawn means the fan withdrew it.
	ResaleListingStatusWithdrawn ResaleListingStatus = 3
	// ResaleListingStatusCancelled means it ended because its Ticket's Order
	// was refunded.
	ResaleListingStatusCancelled ResaleListingStatus = 4
	// ResaleListingStatusExpired is a Listed listing at or after its close time.
	// It is derived by [ResaleListing.StatusAt] and never stored.
	ResaleListingStatusExpired ResaleListingStatus = 5
)

// ResaleFeePercent is the resale fee as a percentage of a listing's price. It
// is stated in the Terms of Service and on the listing screen, so changing it
// is a spec change.
const ResaleFeePercent = 10

// ResaleDeadlineLead is how long before its event's start time a listing's
// deadline falls at the latest. It equals the admission window's lead, so
// resale is closed when admission opens.
const ResaleDeadlineLead = admissionWindowLead

// ResaleDeadlineAt returns the resale deadline of an event starting at the
// instant start at a Venue in venueZone, which is also its last resale draw:
// 12:00 on the event's day in venueZone, or 3 hours before the start time,
// when admission opens, if that is earlier.
// It is on a whole minute, rounded down from a start time with seconds: the
// draw schedule runs on whole minutes, and a deadline between two of them
// would never be drawn.
func ResaleDeadlineAt(start time.Time, venueZone *time.Location) time.Time {
	local := start.In(venueZone)
	noon := time.Date(local.Year(), local.Month(), local.Day(), ResaleDrawHour, 0, 0, 0, venueZone)
	if beforeAdmission := start.Add(-ResaleDeadlineLead).Truncate(time.Minute); beforeAdmission.Before(noon) {
		return beforeAdmission
	}
	return noon
}

// ResaleDeadlineOf returns the resale deadline of the event
// ([ResaleDeadlineAt] of its current start time in its Venue's zone). ok is
// false when the event has no start time or its Venue's zone is not known.
func ResaleDeadlineOf(event *Event) (deadline time.Time, ok bool) {
	if event == nil {
		return time.Time{}, false
	}
	start, ok := event.StartInstant()
	if !ok {
		return time.Time{}, false
	}
	return ResaleDeadlineAt(start, event.Location()), true
}

// ResaleFee returns the resale fee of a listing priced price in yen: 10% of
// the price, rounded down to the yen.
func ResaleFee(price int64) int64 {
	return price * ResaleFeePercent / 100
}

// ResaleListing is a fan's offer of one of their Tickets for official resale
// (公式リセール) at face value, after the Ticket's TicketStock sold out,
// whether the Ticket was bought first come or won in a lottery. When another
// fan buys it, the listing's Ticket is Voided, the other fan receives a new
// Ticket, and the listing's user is refunded the price minus the resale fee.
// Until buying listed tickets ships (resell-tickets-by-lottery), listings are
// made but not bought.
//
// Mirrors liverty_music.entity.v1.ResaleListing.
type ResaleListing struct {
	// ID is the surrogate primary key (UUIDv7).
	ID ResaleListingID
	// TicketID is the Ticket offered.
	TicketID TicketID
	// OrderID is the Order that issued the Ticket, whose charge the user is
	// refunded from.
	OrderID OrderID
	// UserID is the fan offering it: the Ticket's user.
	UserID UserID
	// EventID is the event the Ticket admits to, whose start time sets the
	// listing's close time.
	EventID string
	// TicketStockID is the TicketStock the Ticket is of.
	TicketStockID TicketStockID
	// Price is the Ticket's face value (券面価格) in yen, tax-inclusive: the
	// price of the stock's SeatType.
	Price int64
	// Status is the stored lifecycle status; never Expired.
	Status ResaleListingStatus
	// CreateTime is when the fan listed the Ticket.
	CreateTime time.Time
	// SellTime is when another fan's Order bought it; nil unless Sold.
	SellTime *time.Time
	// WithdrawTime is when the fan withdrew it; nil unless Withdrawn.
	WithdrawTime *time.Time
	// ProviderRefundID is the payment provider's ID for the refund to the
	// user; empty until refunded, then set once.
	ProviderRefundID string
	// RefundTime is when the user was refunded; nil until refunded, then set
	// once.
	RefundTime *time.Time
	// SoldEmailSendTime is when the email telling the user the Ticket sold
	// was sent; nil until sent, then set once.
	SoldEmailSendTime *time.Time
	// ResaleEntryID is the ResaleEntry a draw allocated the listing to; empty
	// until allocated.
	ResaleEntryID ResaleEntryID
	// ResaleEntryState is the state of that entry, read with the listing;
	// unspecified when it has none.
	ResaleEntryState ResaleEntryState
}

// BelongsTo reports whether the listing is the user's: the user listed the
// Ticket.
func (l *ResaleListing) BelongsTo(userID UserID) bool {
	return l.UserID == userID
}

// NewResaleListing returns a Listed ResaleListing with a generated UUIDv7 id
// for the ticket of the stock, priced at the seat type's price, created at
// now.
func NewResaleListing(ticket *Ticket, stockID TicketStockID, seatType *SeatType, now time.Time) *ResaleListing {
	return &ResaleListing{
		ID:            ResaleListingID(NewID()),
		TicketID:      ticket.ID,
		OrderID:       ticket.OrderID,
		UserID:        ticket.UserID,
		EventID:       ticket.EventID,
		TicketStockID: stockID,
		Price:         seatType.Price,
		Status:        ResaleListingStatusListed,
		CreateTime:    now,
	}
}

// SoldEmailDue reports whether the listing's sold email is still to be sent:
// the listing is Sold and none has been sent. One email per listing; a
// failure between sending and recording the send can lead to a second email
// on retry.
func (l *ResaleListing) SoldEmailDue() bool {
	return l.Status == ResaleListingStatusSold && l.SoldEmailSendTime == nil
}

// Fee returns the listing's resale fee: 10% of its price, rounded down to the
// yen.
func (l *ResaleListing) Fee() int64 {
	return ResaleFee(l.Price)
}

// RefundAmount returns what the listing's user is refunded when it sells: its
// price minus its resale fee.
func (l *ResaleListing) RefundAmount() int64 {
	return l.Price - l.Fee()
}

// IsOpenAt reports whether the listing is Listed and t is before its
// deadline.
func (l *ResaleListing) IsOpenAt(t, deadline time.Time) bool {
	return l.Status == ResaleListingStatusListed && t.Before(deadline)
}

// StatusAt returns the listing's status as of t: a Listed listing at or after
// its close time is Expired; any other status is returned as stored.
func (l *ResaleListing) StatusAt(t, deadline time.Time) ResaleListingStatus {
	if l.Status == ResaleListingStatusListed && !l.IsOpenAt(t, deadline) {
		return ResaleListingStatusExpired
	}
	return l.Status
}

// NeedsRefund reports whether the refund of a Sold listing is still to be
// made: it is Sold and has no refund recorded. A listing that is not Sold
// has nothing to refund and fails with FailedPrecondition.
func (l *ResaleListing) NeedsRefund() (bool, error) {
	if l.Status != ResaleListingStatusSold {
		return false, apperr.New(codes.FailedPrecondition, "only a Sold listing is refunded",
			slog.String("resale_listing_id", string(l.ID)), slog.String("order_id", string(l.OrderID)))
	}
	return l.RefundTime == nil, nil
}

// IsFreeForDrawAt reports whether a draw at t may allocate the listing: it is
// Listed, t is not after its close time (the last draw runs at the deadline),
// and no ResaleEntry is allocated to it, or the entry allocated to it is Lost.
func (l *ResaleListing) IsFreeForDrawAt(t, deadline time.Time) bool {
	return l.Status == ResaleListingStatusListed && !t.After(deadline) &&
		(l.ResaleEntryID == "" || l.ResaleEntryState == ResaleEntryStateLost)
}

// IsWithdrawableAt reports whether the fan can withdraw the listing at t: it
// is open at t and free for a draw, so a listing allocated to an entry being
// charged cannot be withdrawn.
func (l *ResaleListing) IsWithdrawableAt(t, deadline time.Time) bool {
	return l.IsOpenAt(t, deadline) && l.IsFreeForDrawAt(t, deadline)
}

// ResaleListingSoldEmail is the finished "your ticket sold" message for one
// listing, already rendered in the language of the listing's user.
type ResaleListingSoldEmail struct {
	// Subject is the email subject line.
	Subject string
	// TextBody is the plain-text email body.
	TextBody string
}

// ResaleListingRepository persists ResaleListings. Implementations live in
// internal/infrastructure/database/rdb/.
//
// Interfaces are defined where consumed (AGENTS.md rule).
type ResaleListingRepository interface {
	// Create stores the Listed listing and returns it. Checking and storing
	// are one indivisible step: the Ticket must be Issued without an admit
	// time, its Order must not be disputed ([IsDisputed]), and it must have no
	// Listed listing at that moment. A Ticket whose earlier
	// listing was Withdrawn, Cancelled or expired can be listed again. It
	// takes the listing's TicketStock row lock right after the user's and
	// before the Order and the Ticket, as every purchase path does, so it
	// waits for a concurrent checkout, draw, issuance or listing cancellation
	// of the same stock instead of deadlocking with it.
	//
	// # Possible errors
	//
	//  - AlreadyExists: the Ticket already has a Listed listing.
	//  - FailedPrecondition: the Ticket is not Issued or has an admit time, or
	//    its Order has an open or unsettled Dispute.
	//  - NotFound: no Ticket has the id, or the listing's user does not
	//    exist, also when it was deleted while the call waited.
	//  - Internal: database failure.
	Create(ctx context.Context, listing *ResaleListing) (*ResaleListing, error)

	// Get returns the listing with the given id.
	//
	// # Possible errors
	//
	//  - NotFound: no listing has the id.
	//  - Internal: database failure.
	Get(ctx context.Context, id ResaleListingID) (*ResaleListing, error)

	// Withdraw makes a listing that is open at now Withdrawn with that
	// withdraw time; the close time is read from its Ticket's event. A Withdrawn
	// listing is left unchanged.
	//
	// # Possible errors
	//
	//  - FailedPrecondition: the listing is Sold, Cancelled or expired.
	//  - NotFound: no listing has the id.
	//  - Internal: database failure.
	Withdraw(ctx context.Context, id ResaleListingID, now time.Time) error

	// ListByUser returns every listing of the user, in every status, newest
	// create time first; an empty slice when there are none.
	//
	// # Possible errors
	//
	//  - Internal: database failure.
	ListByUser(ctx context.Context, userID UserID) ([]*ResaleListing, error)

	// RecordRefund sets the provider refund ID and refund time of a Sold
	// listing that has no refund time. A listing with a refund time is left
	// unchanged.
	//
	// # Possible errors
	//
	//  - FailedPrecondition: the listing is not Sold.
	//  - NotFound: no listing has the id.
	//  - Unavailable: the announcement could not be recorded; nothing
	//    changes.
	//  - Internal: database failure.
	//
	// # Announces
	//
	// RESALE_LISTING.refunded with the refunded ResaleListing, together with
	// the refund, when it sets it. Nothing when it already had a refund time.
	RecordRefund(ctx context.Context, id ResaleListingID, providerRefundID string, at time.Time) error

	// ListByOrder returns every listing of the Order's Tickets, in every
	// status, oldest create time first; an empty slice when there is none or no
	// Order has the id.
	//
	// # Possible errors
	//
	//  - Internal: database failure.
	ListByOrder(ctx context.Context, orderID OrderID) ([]*ResaleListing, error)

	// CancelListedByOrder makes every Listed listing of the Order's Tickets
	// that is not allocated to a Won ResaleEntry Cancelled, together, and
	// returns how many; 0 when there is nothing to cancel or no Order has the
	// id.
	//
	// # Possible errors
	//
	//  - Internal: database failure.
	CancelListedByOrder(ctx context.Context, orderID OrderID) (int, error)

	// MarkSoldEmailSent sets the listing's sold email send time when it is
	// unset; an already set time is kept.
	//
	// # Possible errors
	//
	//   - NotFound: no listing has the id.
	MarkSoldEmailSent(ctx context.Context, id ResaleListingID, at time.Time) error
}

// ResaleListingSoldEmailSender sends a listing's "your ticket sold" email.
// Whether it is due is [ResaleListing.SoldEmailDue]; the caller records the
// send. The implementation lives in internal/infrastructure/mail/.
//
// Interfaces are defined where consumed (AGENTS.md rule).
type ResaleListingSoldEmailSender interface {
	// SendSoldEmail sends msg to the address, tagged with the listing's id.
	//
	// The email carries emailID, the id of its [Email], as the email_id
	// metadata of the message, so [EmailFinder.Find] reports it; an empty one
	// adds none. It returns the id the mail service gave the message, empty
	// when the mail service was not asked (an address it never delivers to).
	//
	// # Possible errors
	//
	//  - InvalidArgument: the address or the message is empty.
	//  - Unavailable: email cannot be sent.
	SendSoldEmail(ctx context.Context, emailID string, id ResaleListingID, to string, msg ResaleListingSoldEmail) (messageID string, err error)
}
