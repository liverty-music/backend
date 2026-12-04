package entity

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// OrderID is the opaque identifier for a single Order: one fan's application
// for tickets of one TicketStock and, once paid, its purchase record.
//
// Mirrors liverty_music.entity.v1.OrderId.value (a UUID string); mapped to the
// proto wrapper at the handler boundary.
type OrderID string

// PaymentProvider names which payment provider backs an Order's captured
// payment. The Order is provider-agnostic (it stores only opaque references),
// so switching provider is a config/adapter change. Values mirror the proto
// enum liverty_music.entity.v1.PaymentProvider.
type PaymentProvider int16

const (
	// PaymentProviderUnspecified is the zero value and is never persisted.
	PaymentProviderUnspecified PaymentProvider = 0
	// PaymentProviderStripe is Stripe — the MVP provider. ④'s charge is a plain
	// platform-account charge, so captured funds are platform-held; the post-event
	// Transfer of the Organizer's share is owned by ticket-settlement-and-payout,
	// not by ⑤.
	PaymentProviderStripe PaymentProvider = 1
	// PaymentProviderKOMOJU is the KOMOJU PoC challenger, kept swappable behind
	// the opaque references.
	PaymentProviderKOMOJU PaymentProvider = 2
)

// String returns the lowercase provider name.
func (p PaymentProvider) String() string {
	switch p {
	case PaymentProviderStripe:
		return "stripe"
	case PaymentProviderKOMOJU:
		return "komoju"
	default:
		return "UNSPECIFIED"
	}
}

// IsValid reports whether p is a recognized, persistable provider.
func (p PaymentProvider) IsValid() bool {
	return p == PaymentProviderStripe || p == PaymentProviderKOMOJU
}

// OrderStatus is the lifecycle of an Order. Values mirror the proto enum
// liverty_music.entity.v1.OrderStatus.
//
//	Pending --> Paid --> Refunded
//	Pending --> Void
type OrderStatus int16

const (
	// OrderStatusUnspecified is the zero value and is never persisted.
	OrderStatusUnspecified OrderStatus = 0
	// OrderStatusPaid means the payment was captured (held on the platform
	// balance) and the Order's Tickets are issued.
	OrderStatusPaid OrderStatus = 1
	// OrderStatusRefunded means the captured payment was refunded (event
	// cancellation or dispute). ⑤ owns the refund policy and sets this status;
	// the Refund + transfer_reversal money movement is executed by
	// ticket-settlement-and-payout.
	OrderStatusRefunded OrderStatus = 2
	// OrderStatusPending means the fan applied through a LotteryEntry or a
	// Checkout and the payment is not captured yet. Value 3 was Failed and is
	// unused.
	OrderStatusPending OrderStatus = 4
	// OrderStatusVoid means the Order will never be paid: its lottery entry
	// lost, or its checkout expired or was released. It holds no tickets.
	OrderStatusVoid OrderStatus = 5
)

// OrderStatuses lists every persistable OrderStatus.
var OrderStatuses = []OrderStatus{OrderStatusPaid, OrderStatusRefunded, OrderStatusPending, OrderStatusVoid}

// LeavesWithEvent reports whether an Order in this status is removed together
// with the Event it admits to: only an ended Order, Void or Refunded. A Pending
// or Paid Order keeps its Event from being removed.
func (s OrderStatus) LeavesWithEvent() bool {
	return s == OrderStatusVoid || s == OrderStatusRefunded
}

// String returns the lowercase status name.
func (s OrderStatus) String() string {
	switch s {
	case OrderStatusPaid:
		return "paid"
	case OrderStatusRefunded:
		return "refunded"
	case OrderStatusPending:
		return "pending"
	case OrderStatusVoid:
		return "void"
	default:
		return "UNSPECIFIED"
	}
}

// IsValid reports whether s is a recognized, persistable status.
func (s OrderStatus) IsValid() bool {
	switch s {
	case OrderStatusPaid, OrderStatusRefunded, OrderStatusPending, OrderStatusVoid:
		return true
	default:
		return false
	}
}

// Payment is which provider holds an Order's payment and, once the Order is
// Paid, the opaque reference to the captured payment, plus the display-only
// facets safe to retain. It holds only tokens
// meaningful to the provider and NEVER raw card data (no PAN, CVC, or expiry).
// Mirrors liverty_music.entity.v1.Payment.
type Payment struct {
	// Provider backs the captured payment; drives which adapter interprets the
	// opaque references below.
	Provider PaymentProvider
	// ProviderPaymentID is the payment provider's ID for the captured payment
	// (for Stripe a "pi_..." id); empty until the Order is Paid. Opaque; it is
	// referenced but never charged again.
	ProviderPaymentID string
	// ProviderPaymentMethodID is the payment provider's ID for the payment method
	// (for Stripe a "pm_..." id). Optional, opaque.
	ProviderPaymentMethodID string
	// CardBrand is a display-only card brand facet (e.g. "visa"). Optional.
	CardBrand string
	// CardLast4 is the display-only last four digits of the card. Optional; this
	// is NOT the PAN.
	CardLast4 string
}

// Order is one fan account's application for tickets of one TicketStock and,
// once its payment is captured, the provider- and method-agnostic purchase
// record. It is created Pending when the fan applies through a LotteryEntry
// or a Checkout, its source, which names it; it becomes Paid when the payment
// is captured and its Tickets are issued, or Void when it will never be paid.
// ONE Order covers all tickets of its application.
//
// It NEVER stores a PAN, CVC, or expiry — only opaque provider tokens and safe
// display facets (PCI SAQ A). Mirrors liverty_music.entity.v1.Order.
type Order struct {
	// ID is the surrogate primary key (UUIDv7).
	ID OrderID
	// UserID is the fan account that applied. The issued tickets are bound to
	// this account.
	UserID UserID
	// TicketStockID is the TicketStock the tickets are of.
	TicketStockID TicketStockID
	// TicketCount is the tickets applied for, a companion group: 1 to the
	// per-account limit of the stock's event.
	TicketCount int
	// ReferralCode is the code of the link the fan came from; nil without one.
	// Set at creation and never changed.
	ReferralCode *ReferralCode
	// CardAuthorizationID is the id of the card authorization on the fan's
	// card for the amount; empty until the fan authorizes, then set once.
	CardAuthorizationID string
	// LotteryEntryID is the LotteryEntry that names the Order; empty when its
	// source is a Checkout. Read from the entry, never stored on the Order.
	LotteryEntryID LotteryEntryID
	// CheckoutID is the Checkout that names the Order; empty when its source
	// is another. Read from the checkout, never stored on the Order.
	CheckoutID CheckoutID
	// ResaleEntryID is the ResaleEntry that names the Order; empty when its
	// source is another. Read from the entry, never stored on the Order.
	ResaleEntryID ResaleEntryID
	// Payment is the provider and, once Paid, the opaque reference to the
	// captured payment plus safe display facets. Never raw card data.
	Payment Payment
	// Status is the order's own status — Pending on creation.
	Status OrderStatus
	// Amount is the total to pay in the currency's smallest unit: for JPY (no
	// minor unit) the yen total, the seat type's price × the ticket count.
	// Fixed at creation.
	Amount int64
	// Currency is the ISO 4217 currency code of Amount (JPY for the MVP).
	Currency string
	// PayTime is when the payment was captured and the Order became Paid; nil
	// until Paid.
	PayTime *time.Time
	// Refund is the Order's refund: its reason, amount, provider refund ID
	// and time. Set exactly when the Order is Refunded; nil otherwise.
	Refund *OrderRefund
	// ConfirmationSendTime is when the purchase confirmation email was sent;
	// nil until sent. It keeps the email to one per Order.
	ConfirmationSendTime *time.Time
}

// BelongsTo reports whether the Order is the user's: the user placed it.
func (o *Order) BelongsTo(userID UserID) bool {
	return o.UserID == userID
}

// RefundReason is why an Order was refunded. Values mirror the proto enum
// liverty_music.rpc.admin.order.v1.RefundReason; 2 is retired.
type RefundReason int16

const (
	// RefundReasonUnspecified is the zero value; never stored.
	RefundReasonUnspecified RefundReason = 0
	// RefundReasonCancellation is an event cancellation (中止): the price of
	// the Tickets still Issued is refunded to the fan's card. Allowed while
	// the Order is Paid and its Event is CANCELLED.
	RefundReasonCancellation RefundReason = 1
	// RefundReasonDispute is a chargeback: the card issuer returned the
	// money, so the platform refunds nothing itself and claws back the
	// Organizer's transfer.
	RefundReasonDispute RefundReason = 3
)

// String returns the lowercase reason name.
func (r RefundReason) String() string {
	switch r {
	case RefundReasonCancellation:
		return "cancellation"
	case RefundReasonDispute:
		return "dispute"
	default:
		return "UNSPECIFIED"
	}
}

// IsValid reports whether r is a recognized, storable reason.
func (r RefundReason) IsValid() bool {
	return r == RefundReasonCancellation || r == RefundReasonDispute
}

// OrderRefund is the refund of a Refunded Order: why, how much and when.
type OrderRefund struct {
	// Reason is why the Order was refunded.
	Reason RefundReason
	// Amount is what the platform refunded to the user's card, in the
	// currency's smallest unit: the price of the Tickets still Issued for a
	// Cancellation; 0 for a Dispute or when every Ticket was resold.
	Amount int64
	// ProviderRefundID is the payment provider's ID for the refund
	// ("re_..."); empty when no money moved (a Dispute, or an Amount of 0).
	ProviderRefundID string
	// RefundTime is when the Order was refunded.
	RefundTime time.Time
}

// OrderCurrency is the currency of every Order for the MVP.
const OrderCurrency = "JPY"

// OrderPaymentProvider is the payment provider every new Order is paid
// through: the MVP's provider, which holds every CardAuthorization.
const OrderPaymentProvider = PaymentProviderStripe

// NewPendingOrder returns a Pending Order of the user for count tickets of the
// stock, with a generated UUIDv7 id, the amount of the stock's SeatType for
// the count, the referral code and the payment provider, and no payment yet.
// stock must carry its SeatType, as every TicketStock read does. The
// LotteryEntry or Checkout that is stored with it names it.
func NewPendingOrder(userID UserID, stock *TicketStock, count int, referralCode *ReferralCode, provider PaymentProvider) *Order {
	return &Order{
		ID:            OrderID(NewID()),
		UserID:        userID,
		TicketStockID: stock.ID,
		TicketCount:   count,
		ReferralCode:  referralCode,
		Payment:       Payment{Provider: provider},
		Status:        OrderStatusPending,
		Amount:        stock.SeatType.AmountFor(count),
		Currency:      OrderCurrency,
	}
}

// ValidateTicketCount reports whether count is at least 1 and at most the
// per-account limit of the event. Callers return its error as it is.
//
// # Possible errors
//
//   - InvalidArgument: count is below 1, wrong whatever the event.
//   - FailedPrecondition: count is above the event's per-account limit, which
//     the event's Organizer sets.
func ValidateTicketCount(count int, event *Event) error {
	if count < 1 {
		return apperr.New(codes.InvalidArgument, "ticket count must be at least 1")
	}
	if count > event.Limit() {
		return apperr.New(codes.FailedPrecondition, fmt.Sprintf("ticket count is above the event's per-account limit of %d", event.Limit()))
	}
	return nil
}

// OrderSource is what an Order was applied for through: exactly one of a
// LotteryEntry, a Checkout and a ResaleEntry ([Order.ValidateSource]).
type OrderSource int8

const (
	// OrderSourceUnspecified means the Order names no source.
	OrderSourceUnspecified OrderSource = iota
	// OrderSourceLotteryEntry means the Order belongs to a LotteryEntry.
	OrderSourceLotteryEntry
	// OrderSourceCheckout means the Order belongs to a Checkout.
	OrderSourceCheckout
	// OrderSourceResaleEntry means the Order belongs to a ResaleEntry.
	OrderSourceResaleEntry
)

// String returns the lowercase source name, as analytics events carry it.
func (s OrderSource) String() string {
	switch s {
	case OrderSourceLotteryEntry:
		return "lottery_entry"
	case OrderSourceCheckout:
		return "checkout"
	case OrderSourceResaleEntry:
		return "resale_entry"
	default:
		return "unspecified"
	}
}

// orderSourceOf names the source of an Order from the ids it carries.
func orderSourceOf(lotteryEntryID, checkoutID, resaleEntryID string) OrderSource {
	switch {
	case lotteryEntryID != "":
		return OrderSourceLotteryEntry
	case checkoutID != "":
		return OrderSourceCheckout
	case resaleEntryID != "":
		return OrderSourceResaleEntry
	}
	return OrderSourceUnspecified
}

// Source reports what the Order was applied for through.
func (o *Order) Source() OrderSource {
	return orderSourceOf(string(o.LotteryEntryID), string(o.CheckoutID), string(o.ResaleEntryID))
}

// ValidateSource reports whether the Order is applied for through exactly one
// source: a LotteryEntry, a Checkout or a ResaleEntry.
func (o *Order) ValidateSource() error {
	sources := 0
	for _, named := range []bool{o.LotteryEntryID != "", o.CheckoutID != "", o.ResaleEntryID != ""} {
		if named {
			sources++
		}
	}
	if sources != 1 {
		return apperr.New(codes.InvalidArgument, "an order must come from exactly one of a lottery entry, a checkout and a resale entry")
	}
	return nil
}

// CheckEntryCardAuthorization fails with InvalidArgument when the Order, applied
// for through a LotteryEntry or a ResaleEntry, has no card authorization: the
// entry is paid by it, so the Order holds it from the moment the entry is
// made.
func (o *Order) CheckEntryCardAuthorization() error {
	if o.CardAuthorizationID == "" {
		return apperr.New(codes.InvalidArgument, "an entry is made for an order with its card authorization")
	}
	return nil
}

// CanBePaid reports whether the Order has what a Paid Order needs: its card
// authorization, the provider payment ID and the pay time.
func (o *Order) CanBePaid() bool {
	return o.CardAuthorizationID != "" && o.Payment.ProviderPaymentID != "" && o.PayTime != nil
}

// GetsCancellationNotice reports whether the fan of the Order is told that its
// event was cancelled: only a Paid Order holds tickets to the event. A Pending,
// Void or already Refunded Order gets no notice.
func (o *Order) GetsCancellationNotice() bool {
	return o.Status == OrderStatusPaid
}

// GetsRefundNotice reports whether the fan is told about the Order's refund:
// only a refund for the event's cancellation. A refund for a dispute is told by
// the card issuer. An Order whose tickets were all resold gets no notice either,
// which the notice decides from the Order's resale listings.
func (o *Order) GetsRefundNotice() bool {
	r := o.Refund
	return r != nil && r.Reason == RefundReasonCancellation
}

// ConfirmationEmailDue reports whether the Order's purchase confirmation email
// is still to be sent: the payment was captured (also when the Order was
// refunded since) and none has been sent. One email per Order; a failure
// between sending and recording the send can lead to a second email on retry.
func (o *Order) ConfirmationEmailDue() bool {
	return o.PayTime != nil && o.ConfirmationSendTime == nil
}

// IsPaid reports whether the Order was made Paid, also when it was refunded
// since.
func (o *Order) IsPaid() bool {
	return o.Status == OrderStatusPaid || o.Status == OrderStatusRefunded
}

// MarkPaid makes the Order Paid at now with the captured payment's details.
// The caller stores the Issued Tickets of [NewIssuedTicket] with it.
func (o *Order) MarkPaid(captured *CapturedPayment, now time.Time) {
	o.Payment = Payment{
		Provider:          captured.Provider,
		ProviderPaymentID: captured.ProviderPaymentID,
		CardBrand:         captured.CardBrand,
		CardLast4:         captured.CardLast4,
	}
	o.Status = OrderStatusPaid
	o.PayTime = &now
}

// IssuanceOutcome reports whether the Order can be issued in its status: nil
// for a Pending Order, AlreadyExists for a Paid or Refunded one (the caller
// re-reads it instead of issuing twice) and FailedPrecondition for a Void one.
func (o *Order) IssuanceOutcome() error {
	switch {
	case o.IsPaid():
		return apperr.New(codes.AlreadyExists, "the order is already paid")
	case o.Status == OrderStatusVoid:
		return apperr.New(codes.FailedPrecondition, "the order is void")
	}
	return nil
}

// CheckChargeable reports whether the Order is one whose card authorization
// may be charged: only a Pending Order is. It fails with FailedPrecondition
// for any other status.
func (o *Order) CheckChargeable() error {
	if o.Status != OrderStatusPending {
		return apperr.New(codes.FailedPrecondition, "the entry's Order is not Pending; nothing is charged",
			slog.String("order_status", o.Status.String()))
	}
	return nil
}

// UnitPrice is the price of one Ticket of the Order: its amount divided by
// its ticket count, or the whole amount for an Order without a count.
func (o *Order) UnitPrice() int64 {
	if o.TicketCount <= 0 {
		return o.Amount
	}
	return o.Amount / int64(o.TicketCount)
}

// RefundableAmount is what a cancellation refunds of the Order: the price of
// its Tickets that are still Issued among tickets (the Order's amount divided by
// the number of its Tickets, times the number still Issued) less the amounts of
// its settled partial Disputes, which the fan already got back, and never below
// 0. A Ticket resold or Voided was already refunded or never paid, and a Ticket
// of another Order is ignored.
func (o *Order) RefundableAmount(tickets []*Ticket, disputes []*Dispute) int64 {
	var total, issued int64
	for _, t := range tickets {
		if t.OrderID != o.ID {
			continue
		}
		total++
		if t.Status == TicketStatusIssued {
			issued++
		}
	}
	if issued == 0 {
		return 0
	}
	amount := o.Amount / total * issued
	for _, d := range disputes {
		if d.IsSettled() {
			amount -= d.Amount
		}
	}
	return max(amount, 0)
}

// CheckRefundable reports whether the Order may be refunded for the
// cancellation of its event, which the caller passes (nil when it did not read
// one): it is Paid (a Pending or Void Order has no captured payment), the event
// is CANCELLED, and the payment is a Stripe payment with its provider payment
// ID. It fails with FailedPrecondition otherwise. An Order already Refunded is
// the caller's idempotent replay, not refundable again.
func (o *Order) CheckRefundable(event *Event) error {
	attrs := slog.String("order_id", string(o.ID))
	if o.Status != OrderStatusPaid {
		return apperr.New(codes.FailedPrecondition, "order is not in a refundable state (must be paid)", attrs)
	}
	if event == nil || !event.HasPublishState(PublishStateCancelled) {
		return apperr.New(codes.FailedPrecondition, "a cancellation refund needs the order's event to be cancelled", attrs)
	}
	if o.Payment.Provider != PaymentProviderStripe {
		return apperr.New(codes.FailedPrecondition, "refund via Stripe is only supported for Stripe-backed orders", attrs)
	}
	if o.Payment.ProviderPaymentID == "" {
		return apperr.New(codes.FailedPrecondition, "order has no provider payment ID; cannot resolve charge for refund", attrs)
	}
	return nil
}

// RefundPlan is what refunding an Order changes, each as the transition the
// repository compare-and-sets.
type RefundPlan struct {
	// Order makes the Paid Order Refunded.
	Order Transition[OrderStatus]
	// Tickets voids the Order's Issued Tickets; one already Voided by a resale
	// stays as it is.
	Tickets Transition[TicketStatus]
	// Listings cancels the Listed resale listings of the Order's Tickets; a
	// Sold one stays as it is.
	Listings Transition[ResaleListingStatus]
}

// RefundPlan returns the changes refunding a Paid Order makes.
func (o *Order) RefundPlan() RefundPlan {
	return RefundPlan{
		Order:    Transition[OrderStatus]{From: []OrderStatus{OrderStatusPaid}, To: OrderStatusRefunded},
		Tickets:  Transition[TicketStatus]{From: []TicketStatus{TicketStatusIssued}, To: TicketStatusVoided},
		Listings: Transition[ResaleListingStatus]{From: []ResaleListingStatus{ResaleListingStatusListed}, To: ResaleListingStatusCancelled},
	}
}

// OrderSourceState is the state of the entity an Order was applied for
// through, as the ticket counts read it: the Checkout, the LotteryEntry or the
// ResaleEntry that names the Order; the others are nil.
type OrderSourceState struct {
	Checkout     *Checkout
	LotteryEntry *LotteryEntry
	ResaleEntry  *ResaleEntry
}

// CountsTowardLimitAt reports whether the Order's tickets count against the
// fan's per-account limit of the event at now: a Paid Order (by the Tickets it
// still has Issued), or a Pending one that still holds or may receive tickets,
// which is a Checkout holding at now or Committed, or a LotteryEntry or
// ResaleEntry that is Entered or Won. A Refunded or Void Order counts none.
// The held-tickets query counts exactly the Orders this accepts.
func (o *Order) CountsTowardLimitAt(now time.Time, src OrderSourceState) bool {
	switch o.Status {
	case OrderStatusPaid:
		return true
	case OrderStatusPending:
		c, le, re := src.Checkout, src.LotteryEntry, src.ResaleEntry
		return (c != nil && (c.IsHoldingAt(now) || c.Status == CheckoutStatusCommitted)) ||
			(le != nil && (le.State == LotteryEntryStateEntered || le.State == LotteryEntryStateWon)) ||
			(re != nil && (re.State == ResaleEntryStateEntered || re.State == ResaleEntryStateWon))
	}
	return false
}

// IsSold reports whether the Order's tickets count in its TicketStock's sold
// count: a Paid or Refunded Order bought through a Checkout or a
// LotteryEntry, or a Pending one whose Checkout is Committed or whose
// LotteryEntry is Won. A ResaleEntry's Order takes its tickets from listings,
// not from the stock, and is never sold from it.
func (o *Order) IsSold(src OrderSourceState) bool {
	c, le := src.Checkout, src.LotteryEntry
	switch o.Status {
	case OrderStatusPaid, OrderStatusRefunded:
		return c != nil || le != nil
	case OrderStatusPending:
		return (c != nil && c.Status == CheckoutStatusCommitted) || (le != nil && le.State == LotteryEntryStateWon)
	}
	return false
}

// IsHeldAt reports whether the Order's tickets count in its TicketStock's held
// count at now: a Pending Order whose Checkout is holding.
func (o *Order) IsHeldAt(now time.Time, src OrderSourceState) bool {
	return o.Status == OrderStatusPending && src.Checkout != nil && src.Checkout.IsHoldingAt(now)
}

// OrderVoid is the change of an Order whose source ends without it ever being
// paid: only a Pending Order becomes Void.
var OrderVoid = Transition[OrderStatus]{From: []OrderStatus{OrderStatusPending}, To: OrderStatusVoid}

// RefundCommit bundles all of the DB state that must be persisted atomically
// when an Order is refunded. The refund use case performs the Stripe money
// movement (CreateRefund + ReversePayout) first — those are idempotent — and
// then calls [RefundRepository.CommitRefund] to atomically commit the DB side.
// This ensures the observable invariant: an Order is either fully-Paid (nothing
// applied) or fully-Refunded (all three mutations committed together), never in
// a split state.
type RefundCommit struct {
	// OrderID is the order to flip to Refunded.
	OrderID OrderID
	// Reason is why the Order is refunded; required.
	Reason RefundReason
	// Amount is what was refunded to the user's card: 0 for a Dispute or when
	// nothing was left to refund. Never below 0.
	Amount int64
	// ProviderRefundID is the payment provider's ID for the refund ("re_...") returned by
	// CreateRefund. Empty when no money moved: for a Dispute (the chargeback
	// already moved funds back to the fan) or an Amount of 0.
	ProviderRefundID string
	// RefundTime is when the Order is refunded.
	RefundTime time.Time
	// SettlementID is the settlement to flip to Reversed. Empty means there is
	// none to change; in that case no settlement mutation is performed but the
	// order and tickets still flip.
	SettlementID SettlementID
	// SettlementStatus is the status the caller read the Settlement in: Held,
	// when nothing was clawed back, or Released, when every paid split was.
	// The Settlement becomes Reversed only from it. Required with SettlementID.
	SettlementStatus SettlementStatus
	// DisputeID is the Dispute this refund settles; its settle time is
	// RefundTime. Empty for a Cancellation.
	DisputeID DisputeID
	// ReversedSplits are the settlement splits with their ProviderPayoutReversalID
	// values populated after ReversePayout calls. Ignored when SettlementID
	// is empty. Only splits with a non-empty ProviderPayoutReversalID are updated.
	ReversedSplits []SettlementSplit
}

// Validate fails with InvalidArgument when the refund lacks what recording it
// needs: a reason (Cancellation or Dispute), an amount of at least 0 and, with
// a Settlement, the status it was read in, Held or Released.
func (c RefundCommit) Validate() error {
	if !c.Reason.IsValid() {
		return apperr.New(codes.InvalidArgument, "the refund reason must be given")
	}
	if c.Amount < 0 {
		return apperr.New(codes.InvalidArgument, "the refund amount must not be below 0")
	}
	if c.SettlementID != "" && c.SettlementStatus != SettlementStatusHeld && c.SettlementStatus != SettlementStatusReleased {
		return apperr.New(codes.InvalidArgument, "a settlement is given as Held or Released")
	}
	return nil
}

// RefundOutcome is what recording a refund does to an Order.
type RefundOutcome int

const (
	// RefundApplied means the Paid Order becomes Refunded with this refund
	// ([Order.RefundPlan]).
	RefundApplied RefundOutcome = iota + 1
	// RefundRepeated means the Order is already Refunded and keeps its first
	// refund's reason, amount, provider refund ID and refund time.
	RefundRepeated
)

// OutcomeOn decides what recording the refund does to an Order in status:
//
//   - Paid: the refund is applied, except that a Cancellation without a
//     provider refund ID fails with FailedPrecondition while the Order has an
//     open or unsettled Dispute, which then decides the money. disputed
//     reports that fact and is asked only for such a Cancellation; its error
//     is returned as it is. A refund whose money already moved, or a Dispute
//     refund, is applied whatever the Disputes are.
//   - Refunded: the refund is a repeat.
//   - Pending or Void: FailedPrecondition, since the Order was never paid and a
//     refund recorded against it is an error, not a repeat.
func (c RefundCommit) OutcomeOn(status OrderStatus, disputed func() (bool, error)) (RefundOutcome, error) {
	switch status {
	case OrderStatusPaid:
		if c.Reason == RefundReasonCancellation && c.ProviderRefundID == "" {
			d, err := disputed()
			if err != nil {
				return 0, err
			}
			if d {
				return 0, apperr.New(codes.FailedPrecondition, "the order is disputed; the dispute decides the money")
			}
		}
		return RefundApplied, nil
	case OrderStatusRefunded:
		return RefundRepeated, nil
	default:
		return 0, apperr.New(codes.FailedPrecondition, "the order was never paid; no refund is recorded")
	}
}

// RefundRepository provides the atomic DB commit for the refund path.
//
// Interfaces are defined where consumed (AGENTS.md rule).
type RefundRepository interface {
	// CommitRefund records a completed refund, all together or not at all:
	//
	//  1. The Paid Order becomes Refunded with its refund (reason, amount,
	//     provider refund ID and time).
	//  2. Its Issued Tickets become Voided and their Listed ResaleListings
	//     Cancelled; a Ticket Voided by a resale and its Sold listing stay as
	//     they are.
	//  3. When SettlementID is set, the Settlement becomes Reversed from
	//     SettlementStatus and each given split's provider payout reversal ID
	//     is recorded.
	//  4. When DisputeID is set, that Dispute gets its settle time.
	//
	// It takes the Order row for update first. A Cancellation that returned no
	// money (no ProviderRefundID) is refused for a disputed Order, checked
	// under that lock: the dispute's answer decides the money. One whose money
	// already moved is recorded.
	//
	// The money moves before the call, idempotently, so a crash between the
	// payment provider and the database is recovered by calling again.
	//
	// When the Order is already Refunded, because an earlier call made it
	// so, CommitRefund changes nothing else and keeps the first refund's
	// reason, amount, provider refund ID and time, and still records a given
	// Dispute's settle time. A Settlement no longer in SettlementStatus fails
	// the call with FailedPrecondition. An Order that is Pending or Void was
	// never paid, so a refund recorded against it is an error, not a repeat.
	//
	// # Possible errors
	//
	//   - InvalidArgument: no reason is given, or the amount is below 0.
	//   - FailedPrecondition: the Settlement is no longer in SettlementStatus,
	//     the Order is Pending or Void, or a Cancellation that returned no money
	//     is for a disputed Order; nothing changes.
	//   - NotFound: no Order has the id; nothing changes.
	//   - Unavailable: the announcement cannot be recorded; nothing changes.
	//   - Internal: database transaction or query failure.
	//
	// # Announces
	//
	// ORDER.refunded with the Refunded Order, its refund included, together
	// with the refund. Nothing when the Order was already Refunded or the
	// call fails, as for an Order never paid or an id no Order has.
	CommitRefund(ctx context.Context, commit RefundCommit) error
}

// IssuanceRepository is the atomic write path for issuance: it makes a Pending
// Order Paid and stores its N tickets and the Order's Held Settlement in a
// single transaction, and completes a source Checkout, so a capture never
// yields a Paid Order without its tickets or its payout record (backend#468).
// Implementations live in internal/infrastructure/database/rdb/.
//
// Interfaces are defined where consumed (AGENTS.md rule).
type IssuanceRepository interface {
	// Issue makes the Pending Order Paid with its captured payment (provider
	// payment ID, payment method, card brand, card last four and pay time),
	// stores its N account-bound tickets and the Held settlement (with its
	// split) that pays out the Order's event Organizer, and, when the Order's
	// source is a Checkout, makes that Checkout Completed, or, when it is a
	// Won ResaleEntry, makes each listing allocated to it Sold, Voids each
	// listing's Ticket and has the Settlement of each Order those Tickets came
	// from give up the resold share ([Settlement.GiveUpResoldShare]), all in
	// one transaction.
	//
	// # Possible errors
	//
	//  - InvalidArgument: no card authorization, provider payment ID or pay
	//    time is given; nothing is stored.
	//  - AlreadyExists: the Order is already Paid or Refunded (the caller
	//    re-reads it).
	//  - FailedPrecondition: the Order is Void, its source Checkout is not
	//    Committed with a capture time, or its source ResaleEntry is not Won
	//    or not allocated a listing for every ticket; nothing is stored. When
	//    a listing allocated to the entry is Cancelled, the error has the
	//    reason of [ErrResaleListingCancelled].
	//  - NotFound: no Order has the id.
	//  - Unavailable: an announcement could not be recorded; nothing is
	//    stored.
	//  - Internal: database transaction or query failure.
	//
	// # Announces
	//
	// ORDER.paid with the Order as Paid, and RESALE_LISTING.sold with
	// each listing it makes Sold, together with the issuance. Nothing when
	// Issue fails, including with AlreadyExists.
	Issue(ctx context.Context, order *Order, tickets []*Ticket, settlement *Settlement) error
}

// OrderRepository defines the read/status-update contract for [Order] records.
// A Pending Order is stored by the LotteryEntry or Checkout operation that
// stores its source; [IssuanceRepository.Issue] makes it Paid. Implementations live in
// internal/infrastructure/database/rdb/.
//
// Interfaces are defined where consumed (AGENTS.md rule).
type OrderRepository interface {
	// Get returns the Order with the given id.
	//
	// # Possible errors
	//
	//  - NotFound: no Order with the id exists.
	//  - Internal: database query failure.
	Get(ctx context.Context, id OrderID) (*Order, error)

	// GetByLotteryEntryID returns the Order the given entry names, in any
	// status; a Paid Order tells that the entry has been issued.
	//
	// # Possible errors
	//
	//  - NotFound: no LotteryEntry has the id.
	//  - Internal: database query failure.
	GetByLotteryEntryID(ctx context.Context, lotteryEntryID LotteryEntryID) (*Order, error)

	// GetByCheckoutID returns the Order the given Checkout names, in any
	// status.
	//
	// # Possible errors
	//
	//  - NotFound: no Checkout has the id.
	//  - Internal: database query failure.
	GetByCheckoutID(ctx context.Context, checkoutID CheckoutID) (*Order, error)

	// GetByProviderPaymentID returns the Order whose Payment.ProviderPaymentID
	// matches the given pi_ value. Used by the Stripe webhook service to resolve
	// a dispute's charge → provider payment ID → Order without exposing repo access
	// to the HTTP handler layer.
	//
	// # Possible errors
	//
	//  - NotFound: no Order exists for the given provider payment ID.
	//  - Internal: database query failure.
	GetByProviderPaymentID(ctx context.Context, providerPaymentID string) (*Order, error)

	// ListByUser returns every Paid or Refunded Order whose user is the given
	// User; Pending and Void Orders are not returned. It returns an empty slice
	// when the User bought nothing.
	//
	// # Possible errors
	//
	//  - Internal: database query failure.
	ListByUser(ctx context.Context, userID UserID) ([]*Order, error)

	// ListByEvent returns every Paid or Refunded Order whose TicketStock is of
	// the given Event, oldest pay time first; Pending and Void Orders are not
	// returned. It returns an empty slice when the Event has no such Order or
	// no Event has the id.
	//
	// # Possible errors
	//
	//  - InvalidArgument: no Event is given.
	//  - Internal: database query failure.
	ListByEvent(ctx context.Context, eventID string) ([]*Order, error)

	// ListReferralStatsByEvent counts the Paid Orders whose TicketStock is of
	// the event per referral code, with the Orders without a referral code as
	// one direct group (nil Code); Pending, Void and Refunded Orders are not
	// counted. Only groups with at least one Order are
	// returned, the most Orders first, then by code compared character by
	// character. An event without Paid Orders, or unknown, yields an empty
	// list.
	//
	// # Possible errors
	//
	//  - Internal: database query failure.
	ListReferralStatsByEvent(ctx context.Context, eventID string) ([]ReferralCodeStats, error)

	// GetEventID returns the id of the Event of the Order's TicketStock.
	//
	// # Possible errors
	//
	//  - NotFound: no Order with the id exists.
	//  - Internal: database query failure.
	GetEventID(ctx context.Context, id OrderID) (string, error)

	// MarkConfirmationSent sets the Order's confirmation-sent time when it is
	// unset; an already set time is kept.
	//
	// # Possible errors
	//
	//  - NotFound: no Order with the id exists.
	//  - Internal: database execution failure.
	MarkConfirmationSent(ctx context.Context, id OrderID, at time.Time) error

	// GetHeldForEvent returns what the user holds for the event: the Issued
	// Tickets of the user's Paid Orders for the event plus the ticket counts
	// of the user's Pending Orders for the event that still hold or may still
	// receive tickets (a Checkout holding at `at` or Committed, or a
	// LotteryEntry or ResaleEntry Entered or Won), and, when that count is above 0, the
	// SeatType of the Orders counted. The Order except names, when given, is
	// not counted: it is the Order of the user's own holding Checkout that the
	// new application resumes or replaces. Void and Refunded Orders, Pending
	// Orders whose Checkout's hold has lapsed and Voided Tickets are not
	// counted.
	//
	// # Possible errors
	//
	//  - Internal: database query failure.
	GetHeldForEvent(ctx context.Context, userID UserID, eventID string, except *OrderID, at time.Time) (HeldTickets, error)

	// CreateRefund refunds params.Amount of the captured Charge to the fan for
	// the purpose params names (the Order's own refund, one ResaleListing of
	// the Order, or one Dispute of it), which the refund carries, and returns the payment provider's ID for the refund
	// ("re_..."). A repeated call for the same Order and purpose refunds only
	// once and returns the same ID; refunds for different purposes are
	// separate refunds, each of part of the charge.
	//
	// # Possible errors
	//
	//  - InvalidArgument: amount is zero or negative.
	//  - FailedPrecondition: the charge has already been fully refunded, or
	//    the amount exceeds what is left of it.
	//  - Unavailable: the payment provider is unreachable.
	CreateRefund(ctx context.Context, params RefundParams) (providerRefundID string, err error)

	// GetProviderChargeID retrieves the payment identified by
	// providerPaymentID and returns the charge id ("ch_...") of its captured
	// charge. The charge id is used as source_transaction on the Transfer.
	//
	// # Possible errors
	//
	//  - FailedPrecondition: the payment is not captured.
	//  - NotFound: the payment does not exist.
	//  - Unavailable: the payment provider is unreachable.
	GetProviderChargeID(ctx context.Context, providerPaymentID string) (providerChargeID string, err error)
	// IsCardholderAuthenticated reports whether the cardholder verified the
	// Order's captured payment: the card issuer authenticated them (3D
	// Secure), or a device wallet did. An attempt the issuer only acknowledged
	// does not count.
	//
	// # Possible errors
	//
	//  - FailedPrecondition: the Order has no captured payment.
	//  - NotFound: no Order has the id.
	//  - Unavailable: the payment provider is unreachable.
	IsCardholderAuthenticated(ctx context.Context, id OrderID) (bool, error)
	// GetProviderRefund returns the refund the payment provider made from the
	// Order's captured payment for the purpose, recorded or not, and nil when
	// there is none. Refunds made for other purposes do not count.
	//
	// # Possible errors
	//
	//  - FailedPrecondition: the Order has no captured payment.
	//  - NotFound: no Order has the id.
	//  - Unavailable: the payment provider is unreachable.
	GetProviderRefund(ctx context.Context, id OrderID, purpose RefundPurpose) (*ProviderRefund, error)
}

// RefundPurpose names one refund of an Order's payment: the Order's own refund
// (the zero value), the refund of one Dispute, an accepted inquiry, or one the
// platform did not make.
type RefundPurpose struct {
	// DisputeID is the Dispute refunded; empty otherwise.
	DisputeID DisputeID
	// OutsidePlatform asks for a refund made at the payment provider without
	// the platform, as by an admin in its dashboard.
	OutsidePlatform bool
}

// ProviderRefund is a refund as the payment provider holds it.
type ProviderRefund struct {
	// ProviderRefundID is the payment provider's ID for the refund ("re_...").
	ProviderRefundID string
	// Amount is the amount refunded.
	Amount int64
	// RefundTime is when the provider made it.
	RefundTime time.Time
}

// CapturedPayment is the read-back of ④'s captured winning payment from the
// provider: the authoritative amount/currency actually captured plus the
// display-only card facets. It NEVER carries raw card data (no PAN/CVC/expiry).
// Returned by [CardAuthorizationRepository.Get] for a Captured card
// authorization.
type CapturedPayment struct {
	// Provider backs the captured payment (Stripe for the MVP).
	Provider PaymentProvider
	// ProviderPaymentID is the payment provider's ID for the charged payment
	// (a Stripe "pi_..." id).
	ProviderPaymentID string
	// AmountJPY is the captured amount in whole yen.
	AmountJPY int64
	// Currency is the ISO 4217 code of the captured amount (JPY for the MVP).
	Currency string
	// CardBrand is a display-only brand facet (e.g. "visa"). May be empty.
	CardBrand string
	// CardLast4 is the display-only last four digits. May be empty.
	CardLast4 string
}

// OrderConfirmationEmail is the finished purchase confirmation message for one
// Order, already rendered in the language of the Order's user.
type OrderConfirmationEmail struct {
	// Subject is the email subject line.
	Subject string
	// TextBody is the plain-text email body.
	TextBody string
}

// OrderEmail is a finished email about one Order, already rendered in the
// language of the Order's user.
type OrderEmail struct {
	// Subject is the email subject line.
	Subject string
	// TextBody is the plain-text email body.
	TextBody string
}

// OrderMailer sends the emails about an Order to its user: the purchase
// confirmation, the cancellation notice and the refund notice. The implementation lives in internal/infrastructure/mail/.
//
// Interfaces are defined where consumed (AGENTS.md rule).
type OrderMailer interface {
	// SendConfirmationEmail sends msg, the purchase confirmation of the
	// Order, to the address as given, tagged with the Order's id. Whether
	// the email is due ([Order.ConfirmationEmailDue]) and recording the send
	// ([OrderRepository.MarkConfirmationSent]) are the caller's; it neither
	// reads nor records the Order.
	//
	// # Possible errors
	//
	//   - InvalidArgument: the address or the message is empty; nothing is
	//     sent.
	//   - Unavailable: email cannot be sent.
	SendConfirmationEmail(ctx context.Context, orderID OrderID, to string, msg OrderConfirmationEmail) error

	// SendCancellationEmail sends msg, telling the user that the Order's
	// concert is cancelled and its tickets are refunded, to the address. It
	// records nothing on the Order, so each call sends: a call that fails
	// with Unavailable after the mail service accepted the email, and is
	// retried, can lead to a second email.
	//
	// # Possible errors
	//
	//   - InvalidArgument: the address or the message is empty; nothing is
	//     sent.
	//   - Unavailable: email cannot be sent.
	SendCancellationEmail(ctx context.Context, orderID OrderID, to string, msg OrderEmail) error

	// SendRefundEmail sends msg, telling the user of a Refunded Order how
	// much was refunded and to which card, to the address. It records
	// nothing on the Order, so each call sends: a call that fails with
	// Unavailable after the mail service accepted the email, and is retried,
	// can lead to a second email.
	//
	// # Possible errors
	//
	//   - InvalidArgument: the address or the message is empty; nothing is
	//     sent.
	//   - Unavailable: email cannot be sent.
	SendRefundEmail(ctx context.Context, orderID OrderID, to string, msg OrderEmail) error
}
