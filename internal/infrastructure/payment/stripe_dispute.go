package payment

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	stripe "github.com/stripe/stripe-go/v87"

	"github.com/liverty-music/backend/internal/entity"
)

// maxEvidenceCharacters is Stripe's limit on all evidence text together.
const maxEvidenceCharacters = 150000

// StripeDisputes is the Stripe side of the Dispute's operations.
type StripeDisputes struct{ stripeConnect }

// NewStripeDisputes creates the Stripe side of the Dispute's operations.
func NewStripeDisputes(secretKey string, logger *logging.Logger) *StripeDisputes {
	return &StripeDisputes{newStripeConnect(secretKey, logger)}
}

// Retrieve reads the dispute as Stripe reports it now.
//
// # Possible errors
//
//   - NotFound: Stripe has no dispute with the id.
//   - Unavailable: Stripe cannot be reached.
//   - DeadlineExceeded: Stripe did not answer in time.
//   - Internal: a status this code does not know.
func (p *StripeDisputes) Retrieve(ctx context.Context, providerDisputeID string) (*entity.ProviderDispute, error) {
	d, err := p.retrieve(ctx, providerDisputeID)
	if err != nil {
		return nil, err
	}
	state, err := disputeState(d.Status)
	if err != nil {
		return nil, err
	}
	out := &entity.ProviderDispute{
		Inquiry:  isInquiry(d.Status),
		Reason:   disputeReason(d.Reason),
		Amount:   d.Amount,
		State:    state,
		OpenTime: time.Unix(d.Created, 0).UTC(),
	}
	if d.EvidenceDetails != nil && d.EvidenceDetails.DueBy > 0 {
		out.EvidenceDueTime = new(time.Unix(d.EvidenceDetails.DueBy, 0).UTC())
	}
	return out, nil
}

// Concede closes the chargeback, which concedes it. A lost one was already
// conceded and succeeds.
//
// # Possible errors
//
//   - FailedPrecondition: the dispute closed with another outcome, is an
//     inquiry, or Stripe refuses to close it.
//   - Unavailable: Stripe cannot be reached.
//   - Internal: the outcome is unknown.
func (p *StripeDisputes) Concede(ctx context.Context, providerDisputeID string) error {
	d, err := p.retrieve(ctx, providerDisputeID)
	if err != nil {
		return err
	}
	switch d.Status {
	case stripe.DisputeStatusLost:
		return nil
	case stripe.DisputeStatusNeedsResponse, stripe.DisputeStatusUnderReview:
	default:
		return apperr.New(codes.FailedPrecondition, "the dispute cannot be conceded in its status",
			slog.String("provider_dispute_id", providerDisputeID), slog.String("status", string(d.Status)))
	}
	if _, err := p.client.V1Disputes.Close(ctx, providerDisputeID, &stripe.DisputeCloseParams{}); err != nil {
		return p.refusal(ctx, err, "failed to close the dispute")
	}
	p.logger.Info(ctx, "Stripe dispute closed", slog.String("provider_dispute_id", providerDisputeID))
	return nil
}

// SubmitEvidence retrieves the dispute and, while it awaits a response,
// submits the text evidence as final. Evidence Stripe already took succeeds
// without submitting again. No file is sent: the refund policy field takes a
// file upload, so the policy goes in the text fields.
//
// # Possible errors
//
//   - FailedPrecondition: the dispute closed, an inquiry escalated, or Stripe
//     refuses evidence.
//   - Unavailable: Stripe cannot be reached.
//   - Internal: the outcome is unknown, or the evidence is over Stripe's limit.
func (p *StripeDisputes) SubmitEvidence(ctx context.Context, providerDisputeID string, inquiry bool, evidence *entity.DisputeEvidence) error {
	d, err := p.retrieve(ctx, providerDisputeID)
	if err != nil {
		return err
	}
	attrs := []slog.Attr{slog.String("provider_dispute_id", providerDisputeID), slog.String("status", string(d.Status))}
	if inquiry && !isInquiry(d.Status) {
		return apperr.New(codes.FailedPrecondition, "the inquiry escalated to a chargeback", attrs...)
	}
	switch d.Status {
	case stripe.DisputeStatusUnderReview, stripe.DisputeStatusWarningUnderReview:
		// Taken already: a lost response, or an admin answered in the
		// Dashboard.
		return nil
	case stripe.DisputeStatusNeedsResponse, stripe.DisputeStatusWarningNeedsResponse:
	default:
		return apperr.New(codes.FailedPrecondition, "the dispute takes no evidence in its status", attrs...)
	}

	text := disputeEvidenceParams(evidence)
	if n := evidenceLength(text); n > maxEvidenceCharacters {
		return apperr.New(codes.Internal, "the evidence is over the provider's limit",
			slog.String("provider_dispute_id", providerDisputeID), slog.Int("characters", n))
	}
	if _, err := p.client.V1Disputes.Update(ctx, providerDisputeID, &stripe.DisputeUpdateParams{
		Evidence: text,
		Submit:   new(true),
	}); err != nil {
		return p.refusal(ctx, err, "failed to submit the dispute evidence")
	}
	p.logger.Info(ctx, "Stripe dispute evidence submitted", slog.String("provider_dispute_id", providerDisputeID))
	return nil
}

func (p *StripeDisputes) retrieve(ctx context.Context, providerDisputeID string) (*stripe.Dispute, error) {
	d, err := p.client.V1Disputes.Retrieve(ctx, providerDisputeID, &stripe.DisputeRetrieveParams{})
	if err != nil {
		return nil, toRetriedReadAppErr(ctx, err, "failed to retrieve the dispute", p.logger)
	}
	return d, nil
}

// refusal maps a failed change of a dispute: a request Stripe rejects as
// invalid is its refusal of the change in the dispute's state
// (FailedPrecondition).
func (p *StripeDisputes) refusal(ctx context.Context, err error, msg string) error {
	if stripeErr, ok := errors.AsType[*stripe.Error](err); ok &&
		stripeErr.Type == stripe.ErrorTypeInvalidRequest && stripeErr.HTTPStatusCode == 400 {
		p.logger.Warn(ctx, msg, slog.String("stripe_message", stripeErr.Msg))
		return apperr.Wrap(err, codes.FailedPrecondition, msg)
	}
	return toMoneyAppErr(ctx, err, msg, p.logger)
}

// isInquiry reports whether the status is an inquiry's ("warning_*").
func isInquiry(status stripe.DisputeStatus) bool {
	return strings.HasPrefix(string(status), "warning_")
}

func disputeState(status stripe.DisputeStatus) (entity.ProviderDisputeState, error) {
	switch status {
	case stripe.DisputeStatusNeedsResponse, stripe.DisputeStatusWarningNeedsResponse, stripe.DisputeStatusAppealNeedsResponse:
		return entity.ProviderDisputeStateAwaitingResponse, nil
	case stripe.DisputeStatusUnderReview, stripe.DisputeStatusWarningUnderReview, stripe.DisputeStatusAppealUnderReview:
		return entity.ProviderDisputeStateUnderReview, nil
	case stripe.DisputeStatusWon, stripe.DisputeStatusWarningClosed:
		return entity.ProviderDisputeStateWon, nil
	case stripe.DisputeStatusLost, stripe.DisputeStatusPrevented:
		return entity.ProviderDisputeStateLost, nil
	default:
		return 0, apperr.New(codes.Internal, "unknown dispute status", slog.String("status", string(status)))
	}
}

// disputeReason maps Stripe's reasons (design Decision 9).
func disputeReason(reason stripe.DisputeReason) entity.DisputeReason {
	switch string(reason) {
	case "fraudulent", "debit_not_authorized":
		return entity.DisputeReasonFraud
	case "noncompliant":
		return entity.DisputeReasonCompliance
	case "product_not_received":
		return entity.DisputeReasonNotReceived
	case "unrecognized":
		return entity.DisputeReasonUnrecognized
	case "credit_not_processed", "subscription_canceled":
		return entity.DisputeReasonCreditNotProcessed
	case "duplicate":
		return entity.DisputeReasonDuplicate
	case "product_unacceptable":
		return entity.DisputeReasonNotAsDescribed
	default:
		return entity.DisputeReasonOther
	}
}

// disputeEvidenceParams writes the evidence into Stripe's text fields.
// Stripe adds the 3D Secure data itself.
func disputeEvidenceParams(e *entity.DisputeEvidence) *stripe.DisputeUpdateEvidenceParams {
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	order := e.Order
	date := e.EventLocalDate.Format(time.DateOnly)

	var paid string
	if order.PayTime != nil {
		paid = stamp(*order.PayTime)
	}
	out := &stripe.DisputeUpdateEvidenceParams{
		ProductDescription: stripe.String(fmt.Sprintf(
			"Admission tickets to a live event, sold on Liverty Music and delivered to the buyer's account in the app.\nOrder %s, paid %s, JPY %d for %d ticket(s).\nEvent: %s\nDate: %s\nVenue: %s",
			order.ID, paid, order.Amount, order.TicketCount, e.EventName, date, e.VenueName)),
		ServiceDate:              stripe.String(date),
		RefundPolicyDisclosure:   stripe.String(e.RefundTerms),
		RefundRefusalExplanation: stripe.String("The sale allows no cancellation or refund after purchase unless the event is cancelled (see the refund policy disclosure)." + refundLines(e.Refunds, stamp)),
	}
	if a := e.Account; a != nil {
		out.CustomerEmailAddress = stripe.String(a.Email)
		if a.FullName != nil {
			out.CustomerName = stripe.String(*a.FullName)
		}
	}

	var tickets, access strings.Builder
	tickets.WriteString("Tickets issued to the buyer's account:\n")
	for _, t := range e.Tickets {
		fmt.Fprintf(&tickets, "- ticket %s, issued %s\n", t.ID, stamp(t.IssueTime))
		if t.AdmitTime != nil {
			fmt.Fprintf(&access, "- ticket %s was admitted at the venue entrance at %s by %s\n", t.ID, stamp(*t.AdmitTime), t.ScannerName)
		}
	}
	tickets.WriteString(refundLines(e.Refunds, stamp))
	out.UncategorizedText = stripe.String(tickets.String())
	if access.Len() > 0 {
		out.AccessActivityLog = stripe.String("Admissions recorded at the venue:\n" + access.String())
	}
	if e.EventCancelled || order.Refund != nil {
		var rebuttal strings.Builder
		if e.EventCancelled {
			rebuttal.WriteString("The event was cancelled. ")
		}
		if r := order.Refund; r != nil {
			fmt.Fprintf(&rebuttal, "The order was refunded at %s (JPY %d).", stamp(r.RefundTime), r.Amount)
		}
		rebuttal.WriteString(refundLines(e.Refunds, stamp))
		out.CancellationRebuttal = stripe.String(rebuttal.String())
	}
	return out
}

func refundLines(refunds []entity.DisputeEvidenceRefund, stamp func(time.Time) string) string {
	if len(refunds) == 0 {
		return "\nNo refund has been made from this payment."
	}
	var b strings.Builder
	b.WriteString("\nRefunds already made from this payment:\n")
	for _, r := range refunds {
		what := "refund of the order"
		if r.Resale {
			what = "refund of a ticket the buyer resold through official resale"
		}
		fmt.Fprintf(&b, "- JPY %d on %s: %s\n", r.Amount, stamp(r.Time), what)
	}
	return b.String()
}

// evidenceLength counts the characters of all text fields set.
func evidenceLength(e *stripe.DisputeUpdateEvidenceParams) int {
	var n int
	for _, s := range []*string{
		e.ProductDescription, e.ServiceDate, e.CustomerEmailAddress, e.CustomerName, e.UncategorizedText,
		e.AccessActivityLog, e.RefundPolicyDisclosure, e.RefundRefusalExplanation, e.CancellationRebuttal,
	} {
		if s != nil {
			n += utf8.RuneCountInString(*s)
		}
	}
	return n
}
