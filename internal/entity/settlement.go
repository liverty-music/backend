package entity

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// SettlementID is the opaque identifier for a single Settlement.
//
// Mirrors liverty_music.entity.v1.SettlementId.value (a UUID string); mapped
// to the proto wrapper at the handler boundary.
type SettlementID string

// SettlementStatus is the lifecycle of a Settlement (an Order's payout).
// Values mirror the proto enum liverty_music.entity.v1.SettlementStatus.
type SettlementStatus int16

const (
	// SettlementStatusUnspecified is the zero value and is never persisted.
	SettlementStatusUnspecified SettlementStatus = 0
	// SettlementStatusHeld means the charge is captured and funds are on the
	// platform balance; the release gate has not yet passed.
	SettlementStatusHeld SettlementStatus = 1
	// SettlementStatusReleased means the release gate passed, the Organizer's
	// net share was transferred, and the platform retained its fee.
	SettlementStatusReleased SettlementStatus = 2
	// SettlementStatusReversed means the Transfer(s) were reversed on a refund
	// or dispute clawback.
	SettlementStatusReversed SettlementStatus = 3
	// SettlementStatusReleasing means a release claimed the Settlement and is
	// paying it out. It becomes Released once every split is paid, or Held
	// again when the payout could not start.
	SettlementStatusReleasing SettlementStatus = 4
)

// String returns the lowercase status name.
func (s SettlementStatus) String() string {
	switch s {
	case SettlementStatusHeld:
		return "held"
	case SettlementStatusReleased:
		return "released"
	case SettlementStatusReversed:
		return "reversed"
	case SettlementStatusReleasing:
		return "releasing"
	default:
		return "UNSPECIFIED"
	}
}

// IsValid reports whether s is a recognized, persistable status.
func (s SettlementStatus) IsValid() bool {
	return s >= SettlementStatusHeld && s <= SettlementStatusReleasing
}

// SettlementSplit is one payee's share of a Settlement.
//
// The payout is modelled as a set of splits so additional payees (venue,
// artist) can be added later without a schema break. The MVP has exactly one
// split — the Organizer — and the platform fee is the retained remainder.
// Each split is realized as its own Stripe Transfer with source_transaction
// = the Settlement's charge, and the sum of all splits never exceeds the
// charge amount. Mirrors liverty_music.entity.v1.SettlementSplit.
type SettlementSplit struct {
	// PayeeOrganizerID is the Organizer that receives this split.
	PayeeOrganizerID string
	// Amount is the payee's net share in the Order's currency smallest unit
	// (whole yen for JPY). Must be positive.
	Amount int64
	// ProviderPayoutID is the payment provider's ID for the payout (e.g. a Stripe "tr_..."
	// id) that paid this split. Empty until the split is released.
	ProviderPayoutID string
	// ProviderPayoutReversalID is the payment provider's ID for the payout reversal (e.g.
	// a Stripe "trr_..." id) when the split was clawed back. Empty unless
	// reversed.
	ProviderPayoutReversalID string
}

// Settlement is the payout record for one Order's captured funds.
//
// ④'s captured charge lands on the PLATFORM balance (separate charges &
// transfers); after the release gate this record's split(s) are transferred to
// the Organizer's payout account (source_transaction = the charge) and the
// platform retains its fee as the un-transferred remainder. It is
// provider-agnostic: it stores only opaque provider tokens and its own status,
// never raw provider status. Mirrors liverty_music.entity.v1.Settlement.
type Settlement struct {
	// ID is the surrogate primary key (UUIDv7).
	ID SettlementID
	// OrderID is the Order this settlement pays out. One Settlement per Order.
	OrderID OrderID
	// OrganizerID is the Organizer that receives the payout. Stored denormalized
	// so the sweeper can look up the Organizer's payout account without
	// joining through the lottery entry/ticket type/event chain.
	OrganizerID string
	// EventID is the event this settlement is for. Stored denormalized so the
	// release-gate check can read the event's start without joining through
	// order → lottery entry or checkout → ticket type.
	EventID string
	// ProviderChargeID is the payment provider's ID for the charge (e.g. a Stripe "ch_..." id)
	// for ④'s captured payment, used as each Transfer's source_transaction.
	// Resolved from the Order's provider payment ID at payout time. Empty until
	// resolved.
	ProviderChargeID string
	// Splits are the payout splits for this settlement. MVP = exactly one
	// (the Organizer); the platform fee is the retained remainder, not a split.
	Splits []SettlementSplit
	// Status is the settlement's own lifecycle status.
	Status SettlementStatus
	// ReleaseClaim names the release that claimed the Settlement: set while
	// Releasing, kept once Released, empty otherwise.
	ReleaseClaim string
	// ReleaseTime is when the payout was released (Transfer(s) created). Zero
	// while held or releasing.
	ReleaseTime time.Time
	// CreateTime is when this settlement row was created (= Order issuance
	// time; inserted atomically by [IssuanceRepository.Issue]).
	CreateTime time.Time
}

// NewHeldSettlement returns a Held Settlement for the Order, paying the
// Organizer the Order's amount minus the platform fee at rateBps. The split is
// fixed here, so a later change to the Organizer's rate never alters it.
func NewHeldSettlement(order *Order, organizerID, eventID string, rateBps int, now time.Time) *Settlement {
	return &Settlement{
		ID:          SettlementID(NewID()),
		OrderID:     order.ID,
		OrganizerID: organizerID,
		EventID:     eventID,
		Status:      SettlementStatusHeld,
		Splits: []SettlementSplit{
			{PayeeOrganizerID: organizerID, Amount: order.Amount - PlatformFee(order.Amount, rateBps)},
		},
		CreateTime: now,
	}
}

// GiveUpResoldShare takes the share of k resold tickets off the Held
// Settlement of an Order that had m Issued Tickets before the resale: each
// split falls by its amount × k ÷ m, rounded down to the yen, so rounding
// favours the Organizer. When k equals m nothing is left to pay out for the
// Order, and the Settlement becomes Reversed instead, keeping its splits. It
// fails with FailedPrecondition, which callers return as it is.
func (s *Settlement) GiveUpResoldShare(k, m int) error {
	if s.Status != SettlementStatusHeld {
		return apperr.New(codes.FailedPrecondition, fmt.Sprintf("only a Held settlement gives up a resold share, not a %s one", s.Status))
	}
	if k < 1 || k > m {
		return apperr.New(codes.FailedPrecondition, fmt.Sprintf("resold tickets must be 1 to %d, not %d", m, k))
	}
	if k == m {
		s.Status = SettlementStatusReversed
		return nil
	}
	for i := range s.Splits {
		s.Splits[i].Amount -= s.Splits[i].Amount * int64(k) / int64(m)
	}
	return nil
}

// IsReversed reports whether the Settlement was given up or clawed back, so
// it has nothing left to pay out or reverse.
func (s *Settlement) IsReversed() bool {
	return s.Status == SettlementStatusReversed
}

// CanBeClaimed reports whether a release may claim the Settlement: only a Held
// one is released.
func (s *Settlement) CanBeClaimed() bool {
	return s.Status == SettlementStatusHeld
}

// CanBeReversed reports whether the Settlement may become Reversed from its
// status: a Releasing one may not until its release has ended.
func (s *Settlement) CanBeReversed() bool {
	return s.Status == SettlementStatusHeld || s.Status == SettlementStatusReleased
}

// DisputeShares is what is left of a Settlement and its Order's claim after the
// settled partial Disputes.
type DisputeShares struct {
	// Splits is what is left of each split, in the order of Settlement.Splits:
	// its amount less the claw-backs made for partial Disputes after the
	// payout. A share given up before the payout already lowered the amount.
	Splits []int64
	// RemainingClaim is what the fan can still claim on the Order.
	RemainingClaim int64
}

// RemainingShare is what is left of the Organizer's splits together.
func (d DisputeShares) RemainingShare() int64 {
	var total int64
	for _, s := range d.Splits {
		total += s
	}
	return total
}

// ShareOf is the Organizer's share of a partial dispute of amount, spread over
// what is left of the splits.
func (d DisputeShares) ShareOf(amount int64) []int64 {
	return SpreadShare(OrganizerShare(amount, d.RemainingShare(), d.RemainingClaim), d.Splits)
}

// SharesAfter returns what the settled partial Disputes of the Order left of
// the Settlement and of the fan's claim. resold is how many of the Order's
// Tickets were Sold through resale, and disputes are the Order's Disputes.
//
// A claw-back after the payout records only its provider payout reversal IDs, so
// its amount is computed again, in the order the Disputes were settled, from
// what was left when it was made.
func (s *Settlement) SharesAfter(order *Order, resold int, disputes []*Dispute) DisputeShares {
	var settled []*Dispute
	for _, d := range disputes {
		if d.IsSettled() {
			settled = append(settled, d)
		}
	}
	slices.SortStableFunc(settled, func(a, b *Dispute) int { return a.SettleTime.Compare(*b.SettleTime) })

	shares := DisputeShares{
		Splits:         make([]int64, len(s.Splits)),
		RemainingClaim: order.UnitPrice() * int64(order.TicketCount-resold),
	}
	for i, split := range s.Splits {
		shares.Splits[i] = split.Amount
	}
	for _, d := range settled {
		if len(d.ProviderPayoutReversalIDs) > 0 {
			for i, part := range shares.ShareOf(d.Amount) {
				shares.Splits[i] -= part
			}
		}
		shares.RemainingClaim = max(shares.RemainingClaim-d.Amount, 0)
	}
	return shares
}

// GiveUpDisputedShare takes the Organizer's share of the partial Dispute off the
// Held Settlement's splits, each in proportion to its amount and rounded down.
// When nothing is left to pay out the Settlement becomes Reversed instead,
// keeping its splits. It fails with FailedPrecondition, which callers return as
// it is.
func (s *Settlement) GiveUpDisputedShare(d *Dispute, shares DisputeShares) error {
	if s.Status != SettlementStatusHeld {
		return apperr.New(codes.FailedPrecondition, fmt.Sprintf("only a Held settlement gives up a disputed share, not a %s one", s.Status))
	}
	if d.Status != DisputeStatusLost && d.Status != DisputeStatusAccepted {
		return apperr.New(codes.FailedPrecondition, fmt.Sprintf("only a lost or accepted dispute takes a share, not a %s one", d.Status))
	}
	if d.CoversWholeOrder(shares.RemainingClaim) {
		// Another dispute settled meanwhile: this one now covers all the fan
		// can claim, and is settled as the whole Order's.
		return apperr.New(codes.FailedPrecondition, "the dispute now covers the whole order")
	}
	parts := shares.ShareOf(d.Amount)
	var left int64
	for i := range s.Splits {
		left += s.Splits[i].Amount - parts[i]
	}
	if left <= 0 {
		s.Status = SettlementStatusReversed
		return nil
	}
	for i := range s.Splits {
		s.Splits[i].Amount -= parts[i]
	}
	return nil
}

// ValidateSplits reports whether the Settlement can be released against the
// Order's captured charge: at least one split, every amount positive, and
// their sum not above chargeAmount. It fails with InvalidArgument.
//
// MVP: exactly one split (the Organizer); the model allows N payees.
func (s *Settlement) ValidateSplits(chargeAmount int64) error {
	if len(s.Splits) == 0 {
		return apperr.New(codes.InvalidArgument, "settlement has no splits; cannot release without a payee")
	}
	var total int64
	for _, split := range s.Splits {
		if split.Amount <= 0 {
			return apperr.New(codes.InvalidArgument, "settlement split amount must be positive")
		}
		total += split.Amount
	}
	if total > chargeAmount {
		return apperr.New(codes.InvalidArgument, "sum of settlement splits exceeds the captured charge amount")
	}
	return nil
}

// ReleasePlan is what releasing a Settlement pays: the splits to transfer, one
// Transfer each.
type ReleasePlan struct {
	// Splits are the payee shares to transfer.
	Splits []SettlementSplit
}

// ReleasePlan validates the Settlement against the Order's captured charge
// and returns the transfers to create for its release.
func (s *Settlement) ReleasePlan(chargeAmount int64) (ReleasePlan, error) {
	if err := s.ValidateSplits(chargeAmount); err != nil {
		return ReleasePlan{}, err
	}
	return ReleasePlan{Splits: s.Splits}, nil
}

// SettlementRepository defines the persistence contract for Settlement records.
// The row is created by [IssuanceRepository.Issue], not by this interface —
// SettlementRepository only reads and updates settlements after issuance.
// Interfaces are defined where consumed (AGENTS.md rule).
type SettlementRepository interface {

	// GetByOrderID returns the Settlement for the given Order, if any.
	//
	// # Possible errors
	//
	//  - NotFound: no Settlement exists for the Order (not yet created).
	//  - Internal: database query failure.
	GetByOrderID(ctx context.Context, orderID OrderID) (*Settlement, error)

	// ListHeld returns all Settlement rows in the Held status whose
	// Organizer account is payout-active. The sweeper uses this to build the
	// work list for each tick.
	//
	// # Possible errors
	//
	//  - Internal: database query failure.
	ListHeld(ctx context.Context) ([]*Settlement, error)

	// Claim makes the Held Settlement Releasing under the release claim, when
	// its Order has no open and no unsettled Dispute.
	//
	// # Possible errors
	//
	//  - FailedPrecondition: the Settlement is not Held, its Order has an open
	//    or unsettled Dispute, or no Settlement has the id; nothing changes.
	//  - Internal: database execution failure.
	Claim(ctx context.Context, id SettlementID, releaseClaim string) error
	// Unclaim makes the Settlement Releasing under the release claim Held
	// again and clears the claim.
	//
	// # Possible errors
	//
	//  - FailedPrecondition: the Settlement is not Releasing under the claim, a
	//    split of it has a provider payout ID, or no Settlement has the id;
	//    nothing changes.
	//  - Internal: database execution failure.
	Unclaim(ctx context.Context, id SettlementID, releaseClaim string) error
	// ListReleasing returns every Releasing Settlement with its release claim
	// and splits, oldest first; an empty list when none is.
	//
	// # Possible errors
	//
	//  - Internal: database query failure.
	ListReleasing(ctx context.Context) ([]*Settlement, error)
	// GiveUpDisputedShare lowers the Held Settlement's splits by the
	// Organizer's share of the lost or accepted partial Dispute of its Order
	// ([Settlement.GiveUpDisputedShare]) and records the Dispute's settle
	// time, together. It takes the Order row for update first. A Dispute that
	// already has a settle time changes nothing.
	//
	// # Possible errors
	//
	//  - FailedPrecondition: the Settlement is not Held, or the Dispute is not
	//    Lost or Accepted; nothing changes.
	//  - NotFound: no Settlement or no Dispute has the id.
	//  - Internal: database transaction or query failure.
	GiveUpDisputedShare(ctx context.Context, id SettlementID, disputeID DisputeID, settleTime time.Time) error
	// MarkReleased sets the Settlement Releasing under the release claim to
	// Released, records the provider charge ID and release time, and stores
	// each split's provider payout ID, together. A Settlement already Released
	// under the claim with the same provider payout IDs stays as it is and the
	// call succeeds.
	//
	// # Possible errors
	//
	//  - FailedPrecondition: otherwise, when the Settlement is not Releasing
	//    under the claim or no Settlement has the id; nothing changes.
	//  - Internal: database execution failure.
	MarkReleased(ctx context.Context, id SettlementID, releaseClaim, providerChargeID string, releasedAt time.Time, splits []SettlementSplit) error

	// CreatePayout creates a Stripe Transfer from the platform balance to
	// the Organizer's payout account (source_transaction = the charge).
	// The transfer carries NO on_behalf_of and NO statement descriptor:
	// the platform is the Stripe settlement merchant; the statement descriptor
	// is platform account configuration owned by cloud-provisioning task 5.1.
	//
	// # Possible errors
	//
	//  - InvalidArgument: amount is zero or negative.
	//  - Unavailable: the payment provider is unreachable or refused the
	//    request unprocessed.
	//  - Internal: the outcome is unknown.
	CreatePayout(ctx context.Context, params PayoutParams) (providerPayoutID string, err error)

	// ReversePayout moves params.Amount of one split's payout back to the
	// platform for the claw-back params names (the Order's refund, or one
	// Dispute) and returns the provider payout reversal ID ("trr_..."). A
	// repeated call for the same Settlement, payout and claw-back reverses only
	// once and returns the same ID, however long after, also when the payout
	// has since been fully reversed.
	//
	// # Possible errors
	//
	//  - InvalidArgument: amount is zero or negative.
	//  - FailedPrecondition: less than the amount is left to reverse.
	//  - Unavailable: the payment provider is unreachable or refused the
	//    request unprocessed.
	//  - Internal: the outcome is unknown.
	ReversePayout(ctx context.Context, params ReversePayoutParams) (providerPayoutReversalID string, err error)
}

// PayoutParams carries the parameters for a single Stripe Transfer in the
// payout flow. All provider-specific concerns (idempotency key derivation,
// API version) are handled by the adapter.
type PayoutParams struct {
	// SettlementID is used to derive a stable idempotency key so a retried
	// sweep never double-transfers the same split.
	SettlementID SettlementID
	// PayeeProviderAccountID is the payout account that receives the transfer
	// (the Organizer's "acct_..." id).
	PayeeProviderAccountID string
	// ProviderChargeID is the captured charge ("ch_..." id) that backs
	// this transfer. Stripe requires source_transaction to come from the
	// platform balance and pins the transfer amount to the charge's settled
	// funds.
	ProviderChargeID string
	// Amount is the transfer amount in the Order currency's smallest unit
	// (whole yen for JPY).
	Amount int64
	// Currency is the ISO 4217 currency code (JPY for the MVP).
	Currency string
}

// RefundParams carries the parameters for a platform-balance Refund. The
// refund is issued against the Charge (ch_) rather than the payment so
// that the settlement's source_transaction reference remains coherent.
//
// A refund has a purpose: the Order's own refund (cancellation), the refund of
// one ResaleListing of the Order, or the refund of one Dispute of the Order (an
// accepted inquiry). Each purpose refunds at most once, and refunds of different
// purposes are separate refunds of parts of the same charge.
type RefundParams struct {
	// OrderID is always present. For the Order's own refund it derives a
	// stable, per-order idempotency key ("order-refund:<orderID>") so retried
	// refunds on the same order never double-charge the platform. Using
	// OrderID (not SettlementID) avoids the "no-settlement" placeholder
	// collision where multiple orders without a settlement row would share
	// the same key.
	OrderID OrderID
	// ResaleListingID names the purpose: empty for the Order's own refund, or
	// the ResaleListing of the Order whose refund amount this refunds, keyed
	// "resale-listing-refund:<listingID>".
	ResaleListingID ResaleListingID
	// DisputeID names the accepted inquiry whose Dispute this refunds, keyed
	// "dispute-refund:<disputeID>"; empty for another purpose.
	DisputeID DisputeID
	// ProviderChargeID is the captured charge reference (ch_...) to refund.
	ProviderChargeID string
	// Amount is the refund amount in the Order currency's smallest unit.
	// For a cancellation this is the full Order amount (face + system fee;
	// processor fee retained). Must be positive.
	Amount int64
}

// ReversePayoutParams carries the parameters for a per-split transfer
// reversal. Each split that was paid out via Transfer must be individually
// reversed when a refund or dispute clawback occurs.
type ReversePayoutParams struct {
	// SettlementID is used to derive a stable idempotency key together with
	// the ProviderPayoutID.
	SettlementID SettlementID
	// DisputeID names the partial Dispute the claw-back is for; empty for the
	// claw-back of the Order's refund.
	DisputeID DisputeID
	// ProviderPayoutID is the provider Transfer reference (tr_...) to reverse.
	ProviderPayoutID string
	// Amount is the reversal amount. For a full refund this equals the split's
	// original transfer amount. Must be positive.
	Amount int64
}

// basisPointsPerUnit is the denominator of a rate in basis points (hundredths
// of a percent).
const basisPointsPerUnit = 10000

// PlatformFee returns the platform's fee retained from an Order's amount at
// the Organizer's rate in basis points, rounded down to the nearest whole yen
// using integer arithmetic (floor(amountJPY * rateBps / 10000)). The
// Organizer's Settlement split is the remainder, so the Organizer absorbs the
// rounding remainder, never the platform.
//
// For very small amounts the fee rounds down to 0 (e.g. 12 yen at 8%); the
// Organizer then receives the full amount as their split, which still
// satisfies the Settlement split invariants as long as amountJPY is positive.
func PlatformFee(amountJPY int64, rateBps int) int64 {
	return amountJPY * int64(rateBps) / basisPointsPerUnit
}

// IsReleaseEligible reports whether a settlement may be released.
//
// The release gate requires all of:
//  1. The event is not CANCELLED.
//  2. The event's current start has passed (counter-performance gate).
//  3. A dispute-safety buffer has elapsed since the event started.
//  4. The Order is not disputed ([IsDisputed]).
//
// The caller reads the event's current publish state and start time from the
// database on every sweep, so a cancellation or a start time filled in after the
// purchase takes effect on a later read. A nil publishState is the state of a
// discovered event, which has none. A zero eventStartTime means the event time
// is not yet published; the settlement is withheld (not failed).
//
// This is a pure function so it can be unit-tested without a database.
func IsReleaseEligible(now time.Time, publishState *PublishState, eventStartTime time.Time, disputeBuffer time.Duration, disputes []*Dispute) bool {
	if IsDisputed(disputes) {
		return false
	}
	if publishState != nil && *publishState == PublishStateCancelled {
		return false
	}
	if eventStartTime.IsZero() {
		// Start not yet published; hold until known.
		return false
	}
	return now.After(eventStartTime.Add(disputeBuffer))
}
