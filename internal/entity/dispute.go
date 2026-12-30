package entity

import (
	"context"
	"log/slog"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// DisputeID is the opaque identifier for a single Dispute.
type DisputeID string

// DisputeReason is what the cardholder claims.
type DisputeReason int16

const (
	// DisputeReasonUnspecified is the zero value; never stored.
	DisputeReasonUnspecified DisputeReason = 0
	// DisputeReasonFraud means the cardholder did not authorize the payment.
	DisputeReasonFraud DisputeReason = 1
	// DisputeReasonNotReceived means what was bought was not received.
	DisputeReasonNotReceived DisputeReason = 2
	// DisputeReasonUnrecognized means the cardholder does not recognize the
	// payment.
	DisputeReasonUnrecognized DisputeReason = 3
	// DisputeReasonCreditNotProcessed means a refund they expected was not
	// made.
	DisputeReasonCreditNotProcessed DisputeReason = 4
	// DisputeReasonDuplicate means they were charged twice.
	DisputeReasonDuplicate DisputeReason = 5
	// DisputeReasonOther is any other claim.
	DisputeReasonOther DisputeReason = 6
	// DisputeReasonNotAsDescribed means they got something other than what was
	// sold.
	DisputeReasonNotAsDescribed DisputeReason = 7
	// DisputeReasonCompliance means a card-network rule the issuer says was
	// broken.
	DisputeReasonCompliance DisputeReason = 8
)

// String returns the lowercase reason name.
func (r DisputeReason) String() string {
	switch r {
	case DisputeReasonFraud:
		return "fraud"
	case DisputeReasonNotReceived:
		return "not_received"
	case DisputeReasonUnrecognized:
		return "unrecognized"
	case DisputeReasonCreditNotProcessed:
		return "credit_not_processed"
	case DisputeReasonDuplicate:
		return "duplicate"
	case DisputeReasonOther:
		return "other"
	case DisputeReasonNotAsDescribed:
		return "not_as_described"
	case DisputeReasonCompliance:
		return "compliance"
	default:
		return "UNSPECIFIED"
	}
}

// DisputeStatus is the lifecycle of a Dispute.
//
//	Open --> Contested | Accepted | Won | Lost
//	Contested --> Open (an inquiry escalates) | Won | Lost
type DisputeStatus int16

const (
	// DisputeStatusUnspecified is the zero value; never stored.
	DisputeStatusUnspecified DisputeStatus = 0
	// DisputeStatusOpen means the dispute awaits an answer.
	DisputeStatusOpen DisputeStatus = 1
	// DisputeStatusContested means the platform's evidence was submitted.
	DisputeStatusContested DisputeStatus = 2
	// DisputeStatusAccepted means the platform conceded it.
	DisputeStatusAccepted DisputeStatus = 3
	// DisputeStatusWon means the money stays with or returns to the platform.
	DisputeStatusWon DisputeStatus = 4
	// DisputeStatusLost means the card issuer ruled for the cardholder.
	DisputeStatusLost DisputeStatus = 5
)

// String returns the lowercase status name.
func (s DisputeStatus) String() string {
	switch s {
	case DisputeStatusOpen:
		return "open"
	case DisputeStatusContested:
		return "contested"
	case DisputeStatusAccepted:
		return "accepted"
	case DisputeStatusWon:
		return "won"
	case DisputeStatusLost:
		return "lost"
	default:
		return "UNSPECIFIED"
	}
}

// DisputeResponse is how a Dispute is answered.
type DisputeResponse int8

const (
	// DisputeResponseUnspecified is the zero value.
	DisputeResponseUnspecified DisputeResponse = iota
	// DisputeResponseAccept concedes the dispute.
	DisputeResponseAccept
	// DisputeResponseReview asks an admin, and contests it without a decision
	// by [DisputeReviewLead] before the evidence is due.
	DisputeResponseReview
	// DisputeResponseContest submits the platform's evidence.
	DisputeResponseContest
)

// String returns the lowercase answer name, as the "dispute opened" log line
// carries it.
func (r DisputeResponse) String() string {
	switch r {
	case DisputeResponseAccept:
		return "accept"
	case DisputeResponseReview:
		return "review"
	case DisputeResponseContest:
		return "contest"
	default:
		return "UNSPECIFIED"
	}
}

// DisputeReviewLead is how long before the evidence due time a dispute under
// review is contested when no admin decided it.
const DisputeReviewLead = 48 * time.Hour

// maxProviderDisputeIDLength bounds a provider dispute ID.
const maxProviderDisputeIDLength = 255

// Dispute is a cardholder's claim, filed through their card issuer, against the
// captured payment of an Order. It is either an inquiry, on which no money has
// been taken back yet, or a chargeback, on which the disputed money is held by
// the payment provider until the outcome. One payment can carry more than one,
// and each is answered and settled on its own.
type Dispute struct {
	// ID is the surrogate primary key (UUIDv7).
	ID DisputeID
	// OrderID is the Order whose payment is disputed.
	OrderID OrderID
	// ProviderDisputeID is the payment provider's ID for the dispute
	// ("du_..."). Opaque and unique.
	ProviderDisputeID string
	// Inquiry means the issuer has only asked for information. It can only
	// change from true to false, when the inquiry escalates to a chargeback.
	Inquiry bool
	// Reason is what the cardholder claims.
	Reason DisputeReason
	// Amount is the disputed amount in whole yen.
	Amount int64
	// Status is the dispute's lifecycle status.
	Status DisputeStatus
	// EvidenceDueTime is the last moment the payment provider accepts
	// evidence; nil when it accepts none.
	EvidenceDueTime *time.Time
	// OpenTime is when the card issuer opened the dispute.
	OpenTime time.Time
	// SettleTime is when the money outcome of a Lost or Accepted Dispute was
	// applied; nil until then, and always for a Won one.
	SettleTime *time.Time
	// ProviderPayoutReversalIDs are the claw-backs of the Organizer's share
	// made for this Dispute alone, for a partial Dispute after the payout.
	ProviderPayoutReversalIDs []string
}

// Validate reports whether the Dispute's amount and provider dispute ID are
// valid. It fails with InvalidArgument.
func (d *Dispute) Validate() error {
	if d.Amount <= 0 {
		return apperr.New(codes.InvalidArgument, "dispute amount must be positive")
	}
	if d.ProviderDisputeID == "" || len(d.ProviderDisputeID) > maxProviderDisputeIDLength {
		return apperr.New(codes.InvalidArgument, "provider dispute id must be 1 to 255 characters",
			slog.Int("length", len(d.ProviderDisputeID)))
	}
	return nil
}

// IsOpen reports whether the Dispute still awaits its outcome: it is Open or
// Contested.
func (d *Dispute) IsOpen() bool {
	return d.Status == DisputeStatusOpen || d.Status == DisputeStatusContested
}

// IsUnsettled reports whether the cardholder kept or got back money whose
// effect on the Order and its Settlement has not been applied: the Dispute is
// Lost or Accepted and has no settle time.
func (d *Dispute) IsUnsettled() bool {
	return (d.Status == DisputeStatusLost || d.Status == DisputeStatusAccepted) && d.SettleTime == nil
}

// IsSettled reports whether the money outcome of a Lost or Accepted Dispute was
// applied.
func (d *Dispute) IsSettled() bool {
	return (d.Status == DisputeStatusLost || d.Status == DisputeStatusAccepted) && d.SettleTime != nil
}

// CheckAccept decides whether the Dispute may be accepted: an Open Dispute,
// inquiry or chargeback, or a Contested inquiry, whose payment the platform
// can still refund, may (repeat false); an Accepted one needs nothing more
// (repeat true). A Contested chargeback, a Won and a Lost Dispute fail with
// FailedPrecondition.
func (d *Dispute) CheckAccept() (repeat bool, err error) {
	switch {
	case d.Status == DisputeStatusAccepted:
		return true, nil
	case d.Status == DisputeStatusOpen, d.Status == DisputeStatusContested && d.Inquiry:
		return false, nil
	}
	return false, apperr.New(codes.FailedPrecondition, "only an open dispute or a contested inquiry is accepted",
		slog.String("status", d.Status.String()))
}

// CheckSubmitEvidence decides whether the Dispute takes evidence: an Open one
// does (repeat false); a Contested one needs nothing more (repeat true). An
// Accepted, Won or Lost Dispute fails with FailedPrecondition.
func (d *Dispute) CheckSubmitEvidence() (repeat bool, err error) {
	switch d.Status {
	case DisputeStatusContested:
		return true, nil
	case DisputeStatusOpen:
		return false, nil
	}
	return false, apperr.New(codes.FailedPrecondition, "only an open dispute takes evidence",
		slog.String("status", d.Status.String()))
}

// CheckSettleBy decides what a refund recorded on the Order orderID does to
// the Dispute: a Dispute of another Order fails with NotFound; a settled one
// keeps its settle time (repeat true); an unsettled one is settled at the
// refund time (repeat false); an Open, Contested or Won Dispute, which has no
// money outcome to apply, fails with FailedPrecondition.
func (d *Dispute) CheckSettleBy(orderID OrderID) (repeat bool, err error) {
	switch {
	case d.OrderID != orderID:
		return false, apperr.New(codes.NotFound, "the order has no such dispute")
	case d.IsSettled():
		return true, nil
	case d.IsUnsettled():
		return false, nil
	}
	return false, apperr.New(codes.FailedPrecondition, "only a lost or accepted dispute is settled",
		slog.String("status", d.Status.String()))
}

// IsDisputed reports whether an Order with these Disputes is disputed: one of
// them is open or unsettled. A disputed Order's Settlement is not released, its
// Tickets are not listed or allocated for resale, and its cancellation refund
// is not made.
func IsDisputed(disputes []*Dispute) bool {
	for _, d := range disputes {
		if d.IsOpen() || d.IsUnsettled() {
			return true
		}
	}
	return false
}

// DisputeFacts is what the answer to a Dispute depends on besides the Dispute
// itself.
type DisputeFacts struct {
	// OwnRefundMade means the Order's own refund was made: recorded on the
	// Order, or made at the payment provider and not yet recorded.
	OwnRefundMade bool
	// EventCancelled means the Order's Event is CANCELLED.
	EventCancelled bool
	// CancellationLimitPassed means the Event's cancellation limit
	// ([Event.CancellationLimit]) has passed.
	CancellationLimitPassed bool
	// AnyoneAdmitted means some Ticket of the Event was admitted.
	AnyoneAdmitted bool
	// CardholderVerified means the cardholder verified the payment. Only a
	// Fraud claim depends on it.
	CardholderVerified bool
}

// Response returns how the Dispute is answered, by who is entitled to the
// money under the sale. The first rule that applies wins. Whether a Ticket of
// this Order was admitted does not matter: a fan who did not come is not
// entitled to a refund.
func (d *Dispute) Response(f DisputeFacts) DisputeResponse {
	switch {
	case d.EvidenceDueTime == nil:
		// The provider accepts no evidence, so it cannot be contested.
		return DisputeResponseAccept
	case f.OwnRefundMade:
		// The fan already has the money; the refund is the evidence.
		return DisputeResponseContest
	case f.EventCancelled:
		return DisputeResponseAccept
	case f.CancellationLimitPassed && !f.AnyoneAdmitted:
		// The records do not say whether the concert took place.
		return DisputeResponseReview
	case d.Reason == DisputeReasonFraud:
		if f.CardholderVerified {
			return DisputeResponseContest
		}
		return DisputeResponseAccept
	case d.Reason == DisputeReasonDuplicate || d.Reason == DisputeReasonNotAsDescribed || d.Reason == DisputeReasonCompliance:
		return DisputeResponseReview
	default:
		return DisputeResponseContest
	}
}

// CoversWholeOrder reports whether the Dispute claims all the fan can still
// claim on the Order ([Order.RemainingClaim]); otherwise it is partial.
func (d *Dispute) CoversWholeOrder(remainingClaim int64) bool {
	return d.Amount >= remainingClaim
}

// RemainingClaim is what the fan can still claim on the Order: the price of its
// Tickets that were not resold, less the amounts of its settled partial
// Disputes. resold is how many of its Tickets were Sold through resale, and
// disputes are the Order's Disputes. It is never below 0.
func (o *Order) RemainingClaim(resold int, disputes []*Dispute) int64 {
	claim := o.UnitPrice() * int64(o.TicketCount-resold)
	for _, d := range disputes {
		if d.IsSettled() {
			claim -= d.Amount
		}
	}
	return max(claim, 0)
}

// OrganizerShare is the Organizer's share of a partial dispute of amount, when
// remainingShare is left of the Organizer's splits and the fan can still claim
// remainingClaim: amount × remainingShare ÷ remainingClaim, rounded down, so
// rounding favours the Organizer and the platform bears the rest. It is never
// above remainingShare.
func OrganizerShare(amount, remainingShare, remainingClaim int64) int64 {
	if remainingClaim <= 0 {
		return 0
	}
	return min(amount*remainingShare/remainingClaim, remainingShare)
}

// SpreadShare spreads share over the splits in proportion to what is left of
// each, rounded down.
func SpreadShare(share int64, left []int64) []int64 {
	var total int64
	for _, l := range left {
		total += l
	}
	parts := make([]int64, len(left))
	if total <= 0 {
		return parts
	}
	for i, l := range left {
		parts[i] = share * l / total
	}
	return parts
}

// DisputeEvidence is what the platform shows the card issuer when it contests a
// Dispute.
type DisputeEvidence struct {
	// Order is the disputed purchase.
	Order *Order
	// EventName, EventLocalDate and VenueName describe what was bought.
	EventName      string
	EventLocalDate time.Time
	VenueName      string
	// EventCancelled means the Event is CANCELLED.
	EventCancelled bool
	// Account is the account the Tickets are bound to; nil when it no longer
	// exists.
	Account *DisputeEvidenceAccount
	// Tickets are the Tickets the Order issued.
	Tickets []DisputeEvidenceTicket
	// RefundTerms are the refund terms of the sale.
	RefundTerms string
	// Refunds are every refund already made from the Order's payment: the
	// Order's own refund and each resale refund.
	Refunds []DisputeEvidenceRefund
}

// DisputeEvidenceAccount is the account the Tickets of a disputed Order are
// bound to.
type DisputeEvidenceAccount struct {
	// FullName is the account's full name (User.FullName), the customer's
	// name the payment provider asks for; nil when the User has none. The
	// display name, a name chosen for the public, is never evidence.
	FullName *string
	// Email is the account's email address.
	Email string
}

// DisputeEvidenceTicket is one Ticket of a disputed Order.
type DisputeEvidenceTicket struct {
	// ID is the Ticket.
	ID TicketID
	// IssueTime is when it was issued to the account.
	IssueTime time.Time
	// AdmitTime is when it was admitted; nil when it was not.
	AdmitTime *time.Time
	// ScannerName names the Scanner that admitted it; empty when it was not
	// admitted.
	ScannerName string
}

// DisputeEvidenceRefund is a refund already made from a disputed payment.
type DisputeEvidenceRefund struct {
	// Resale is true for the refund of a resold Ticket, false for the Order's
	// own refund.
	Resale bool
	// Amount is the amount refunded.
	Amount int64
	// Time is when it was refunded.
	Time time.Time
}

// DisputeRepository records Disputes and answers them at the payment provider.
type DisputeRepository interface {
	// Sync reads the dispute from the payment provider and stores or updates
	// the Dispute with it, only moving forward: an inquiry becomes a
	// chargeback, never back; an escalation makes a Contested inquiry Open; an
	// outcome closes an Open or Contested Dispute; an Accepted one stays
	// Accepted. It takes the Order row for update while it writes, and reports
	// whether this call recorded the escalation of a stored inquiry.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the provider reports Won for a Dispute recorded
	//     Lost, or Lost for one recorded Won; nothing changes.
	//   - NotFound: no Order has the id, or the provider has no such dispute.
	//   - Unavailable: the payment provider cannot be reached.
	Sync(ctx context.Context, orderID OrderID, providerDisputeID string) (dispute *Dispute, escalated bool, err error)
	// Get returns the Dispute with the id.
	//
	// # Possible errors
	//
	//   - NotFound: no Dispute has the id.
	Get(ctx context.Context, id DisputeID) (*Dispute, error)
	// ListByOrder returns every Dispute of the Order, oldest open time first,
	// in any status; an empty list when it has none.
	//
	// # Possible errors
	//
	//   - Internal: database failure.
	ListByOrder(ctx context.Context, orderID OrderID) ([]*Dispute, error)
	// Accept concedes the Open Dispute, or a Contested inquiry, and records it
	// Accepted. A chargeback is first conceded to the
	// payment provider; an inquiry is conceded by the refund already made. A
	// Dispute already Accepted, or already conceded at the provider, is
	// recorded Accepted without conceding again.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the Dispute is a Contested chargeback, Won or
	//     Lost, or the provider reports it closed with another outcome or
	//     escalated.
	//   - NotFound: no Dispute has the id.
	//   - Unavailable: the payment provider cannot be reached; nothing is
	//     recorded.
	Accept(ctx context.Context, id DisputeID) error
	// SubmitEvidence submits the evidence of the Open Dispute to the payment
	// provider as final and records it Contested. A
	// Dispute already Contested, or whose evidence the provider already took,
	// is recorded Contested without submitting again.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the Dispute is Accepted, Won or Lost, or the
	//     provider reports it closed or escalated, or refuses evidence.
	//   - NotFound: no Dispute has the id.
	//   - Unavailable: the payment provider cannot be reached; nothing is
	//     recorded.
	SubmitEvidence(ctx context.Context, id DisputeID, evidence *DisputeEvidence) error
	// Concede concedes the chargeback of the Dispute to the payment provider
	// and records nothing. A Dispute already Accepted, an inquiry (which the
	// platform resolves with a refund, not a concession) and a chargeback
	// already conceded at the provider concede nothing.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the Dispute is a Contested chargeback, Won or
	//     Lost, or the provider reports it closed with another outcome or
	//     escalated.
	//   - NotFound: no Dispute has the id.
	//   - Unavailable: the payment provider cannot be reached.
	Concede(ctx context.Context, id DisputeID) error
	// RecordAccepted records the Dispute Accepted and calls no provider. A
	// Dispute already Accepted stays as it is.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the Dispute is a Contested chargeback, Won or
	//     Lost.
	//   - NotFound: no Dispute has the id.
	RecordAccepted(ctx context.Context, id DisputeID) error
	// SendEvidence submits the evidence of the Open Dispute to the payment
	// provider as final and records nothing. It returns whether the Dispute was
	// an inquiry when the evidence went, which RecordContested takes. A Dispute
	// already Contested, or whose evidence the provider already took, submits
	// nothing.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the Dispute is Accepted, Won or Lost, or the
	//     provider reports it closed or escalated, or refuses evidence.
	//   - NotFound: no Dispute has the id.
	//   - Unavailable: the payment provider cannot be reached.
	SendEvidence(ctx context.Context, id DisputeID, evidence *DisputeEvidence) (inquiry bool, err error)
	// RecordContested records the Dispute Contested and calls no provider, when
	// it is still the inquiry (or the chargeback) the evidence was sent for: an
	// escalation recorded meanwhile stays Open for its own answer. A Dispute
	// already Contested stays as it is.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the Dispute is Accepted, Won or Lost.
	//   - NotFound: no Dispute has the id.
	RecordContested(ctx context.Context, id DisputeID, inquiry bool) error
	// MarkSettled records that the money outcome of a Lost or Accepted Dispute
	// was applied, with the claw-backs made for it alone. A Dispute that has a
	// settle time stays as it is.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the Dispute is Open, Contested or Won.
	//   - NotFound: no Dispute has the id.
	MarkSettled(ctx context.Context, id DisputeID, settleTime time.Time, providerPayoutReversalIDs []string) error
}

// ProviderDisputeState is where a dispute stands at the payment provider.
type ProviderDisputeState int8

const (
	// ProviderDisputeStateUnspecified is the zero value.
	ProviderDisputeStateUnspecified ProviderDisputeState = iota
	// ProviderDisputeStateAwaitingResponse means the provider awaits the
	// platform's answer.
	ProviderDisputeStateAwaitingResponse
	// ProviderDisputeStateUnderReview means the provider took evidence and the
	// issuer is ruling.
	ProviderDisputeStateUnderReview
	// ProviderDisputeStateWon means it closed with the money staying with or
	// returning to the platform (a closed inquiry included).
	ProviderDisputeStateWon
	// ProviderDisputeStateLost means it closed for the cardholder.
	ProviderDisputeStateLost
)

// Status is the Dispute status the provider state records.
func (s ProviderDisputeState) Status() DisputeStatus {
	switch s {
	case ProviderDisputeStateAwaitingResponse:
		return DisputeStatusOpen
	case ProviderDisputeStateUnderReview:
		return DisputeStatusContested
	case ProviderDisputeStateWon:
		return DisputeStatusWon
	case ProviderDisputeStateLost:
		return DisputeStatusLost
	default:
		return DisputeStatusUnspecified
	}
}

// ProviderDispute is a dispute as the payment provider reports it now.
type ProviderDispute struct {
	// Inquiry means no money has been taken back.
	Inquiry bool
	// Reason is what the cardholder claims.
	Reason DisputeReason
	// Amount is the disputed amount.
	Amount int64
	// State is where it stands.
	State ProviderDisputeState
	// EvidenceDueTime is the last moment evidence is accepted; nil when none
	// is.
	EvidenceDueTime *time.Time
	// OpenTime is when it was opened.
	OpenTime time.Time
}

// SyncWith moves the stored Dispute forward to what the provider reports at
// now, and reports whether it recorded the escalation of a stored inquiry and
// whether anything changed. An Accepted Dispute stays as it is, an inquiry
// never comes back, and a closed Dispute stays closed. It fails with
// FailedPrecondition, which callers return as it is, when the provider reports
// the other outcome than the one recorded.
func (d *Dispute) SyncWith(p *ProviderDispute) (escalated, changed bool, err error) {
	reported := p.State.Status()
	if !d.IsOpen() {
		return false, false, d.checkClosedAs(reported)
	}
	if p.Inquiry && !d.Inquiry {
		// A late read of the inquiry a chargeback grew out of.
		return false, false, nil
	}
	before := *d
	escalated = d.Inquiry && !p.Inquiry
	d.Inquiry, d.Reason, d.Amount, d.EvidenceDueTime = p.Inquiry, p.Reason, p.Amount, p.EvidenceDueTime
	switch {
	case isOutcome(reported), escalated:
		d.Status = reported
	case d.Status == DisputeStatusOpen:
		d.Status = reported
	}
	changed = escalated || d.Status != before.Status || d.Reason != before.Reason || d.Amount != before.Amount ||
		!sameInstant(d.EvidenceDueTime, before.EvidenceDueTime)
	return escalated, changed, nil
}

// checkClosedAs fails with FailedPrecondition when the provider reports the
// other outcome than the one a Won or Lost Dispute recorded. An Accepted one
// stays Accepted whatever it reports.
func (d *Dispute) checkClosedAs(reported DisputeStatus) error {
	if d.Status == DisputeStatusAccepted || !isOutcome(reported) || reported == d.Status {
		return nil
	}
	return apperr.New(codes.FailedPrecondition, "the provider reports the other outcome than the one recorded",
		slog.String("provider_dispute_id", d.ProviderDisputeID),
		slog.String("recorded", d.Status.String()), slog.String("reported", reported.String()))
}

// isOutcome reports whether the status is a provider outcome: Won or Lost.
func isOutcome(s DisputeStatus) bool {
	return s == DisputeStatusWon || s == DisputeStatusLost
}

// NewDispute returns the Dispute of the Order that records the provider
// dispute, in the provider's state, with a generated UUIDv7 id.
func NewDispute(orderID OrderID, providerDisputeID string, p *ProviderDispute) *Dispute {
	d := &Dispute{
		ID:                DisputeID(NewID()),
		OrderID:           orderID,
		ProviderDisputeID: providerDisputeID,
		Inquiry:           p.Inquiry,
		Reason:            p.Reason,
		Amount:            p.Amount,
		Status:            p.State.Status(),
		EvidenceDueTime:   p.EvidenceDueTime,
		OpenTime:          p.OpenTime,
	}
	return d
}

func sameInstant(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
