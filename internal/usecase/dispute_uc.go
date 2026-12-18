package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/entity"
)

// The stable names of the dispute workflows.
const (
	// WorkflowRespondDispute answers a newly opened or escalated dispute.
	WorkflowRespondDispute = "respond-dispute"
	// WorkflowSubmitDisputeEvidence submits the evidence of a contested
	// dispute at the time Respond chose.
	WorkflowSubmitDisputeEvidence = "submit-dispute-evidence"
	// WorkflowSettleDispute applies the outcome of a closed dispute.
	WorkflowSettleDispute = "settle-dispute"
	// WorkflowReviewDispute pages an admin about a dispute to review: it ends
	// with an error, which is what reports a workflow to an admin.
	WorkflowReviewDispute = "review-dispute"
)

const (
	// disputeRetryFloor is how long a call that cannot reach a service is
	// retried when the evidence due time is absent or nearer.
	disputeRetryFloor = time.Hour
	// disputeEvidenceMargin is how long before the evidence due time the
	// retries of a submission stop, so an admin can still submit it.
	disputeEvidenceMargin = time.Hour
	// disputeSettleDeadline is how long a settlement may take before it ends
	// and an admin is told.
	disputeSettleDeadline = 14 * 24 * time.Hour
	// releaseWaitInterval and releaseWaitAttempts bound the wait of a
	// settlement for a release under way: the release's own deadline.
	releaseWaitInterval = 10 * time.Minute
	releaseWaitAttempts = 72
	// releaseWaitTopic is a signal topic nothing sends to, used as the durable
	// sleep of the wait.
	releaseWaitTopic = "release-wait"
	// settleRereads bounds how often a settlement reads the Settlement again
	// because its status moved between the read and the write.
	settleRereads = 5
)

// DisputeOutcome is the outcome a Settle is started for.
type DisputeOutcome string

const (
	// DisputeOutcomeWon is a dispute closed with the money staying with or
	// returning to the platform, a closed inquiry included.
	DisputeOutcomeWon DisputeOutcome = "won"
	// DisputeOutcomeLost is a dispute closed for the cardholder, one the
	// platform accepted included.
	DisputeOutcomeLost DisputeOutcome = "lost"
)

// RespondDisputeRequest is the input of [DisputeUseCase.Respond].
type RespondDisputeRequest struct {
	OrderID           entity.OrderID `json:"order_id"`
	ProviderDisputeID string         `json:"provider_dispute_id"`
	// Escalation means the run was started by the notice that the provider
	// took the money back.
	Escalation bool `json:"escalation"`
}

// SubmitDisputeEvidenceRequest is the input of [DisputeUseCase.SubmitEvidence].
type SubmitDisputeEvidenceRequest struct {
	OrderID           entity.OrderID `json:"order_id"`
	ProviderDisputeID string         `json:"provider_dispute_id"`
}

// SettleDisputeRequest is the input of [DisputeUseCase.Settle].
type SettleDisputeRequest struct {
	OrderID           entity.OrderID `json:"order_id"`
	ProviderDisputeID string         `json:"provider_dispute_id"`
	Outcome           DisputeOutcome `json:"outcome"`
}

// ReviewDisputeRequest is the input of [DisputeUseCase.PageReview].
type ReviewDisputeRequest struct {
	OrderID           entity.OrderID `json:"order_id"`
	ProviderDisputeID string         `json:"provider_dispute_id"`
}

// respondWorkflowID names the answer of one stage of a dispute: its opening, or
// the escalation of an inquiry.
func respondWorkflowID(providerDisputeID string, escalation bool) string {
	id := "dispute:" + providerDisputeID
	if escalation {
		id += ":escalated"
	}
	return id
}

// settleWorkflowID names the settlement of one outcome of a dispute.
func settleWorkflowID(providerDisputeID string, outcome DisputeOutcome) string {
	return "dispute-settle:" + providerDisputeID + ":" + string(outcome)
}

func evidenceWorkflowID(providerDisputeID string, due time.Time) string {
	return "dispute-evidence:" + providerDisputeID + ":" + due.UTC().Format(time.RFC3339)
}

func reviewWorkflowID(providerDisputeID string, due time.Time) string {
	return "dispute-review:" + providerDisputeID + ":" + due.UTC().Format(time.RFC3339)
}

// DisputeUseCase answers the disputes card issuers open against Orders'
// payments and applies their outcomes. Its methods taking a [Flow] are
// workflows.
type DisputeUseCase interface {
	// StartRespond starts [DisputeUseCase.Respond], once per provider dispute
	// and stage. evidenceDueTime is the due time the notice carries, nil when
	// it carries none; it bounds how long failing calls are retried.
	//
	// # Possible errors
	//
	//  - Errors of starting the workflow, unchanged.
	StartRespond(ctx context.Context, req RespondDisputeRequest, evidenceDueTime *time.Time) error
	// StartSettle starts [DisputeUseCase.Settle], once per provider dispute and
	// outcome.
	//
	// # Possible errors
	//
	//  - Errors of starting the workflow, unchanged.
	StartSettle(ctx context.Context, req SettleDisputeRequest) error

	// Respond records the dispute as the payment provider reports it now and
	// accepts it, asks an admin about it, or contests it, which stops the
	// Order's Tickets from being resold and schedules the evidence.
	//
	// # Possible errors
	//
	//  - Errors of the reads, the refund, the cancellation of listings and the
	//    dispute operations, unchanged. Unavailable is retried until the
	//    workflow's deadline.
	Respond(ctx context.Context, f Flow, req RespondDisputeRequest) (struct{}, error)
	// SubmitEvidence decides the answer again and submits the evidence,
	// schedules itself again for a review, or accepts the dispute.
	//
	// # Possible errors
	//
	//  - Errors of the reads and the dispute operations, unchanged.
	SubmitEvidence(ctx context.Context, f Flow, req SubmitDisputeEvidenceRequest) (struct{}, error)
	// Settle applies the outcome of a closed dispute.
	//
	// # Possible errors
	//
	//  - FailedPrecondition: an admin must act: a late win, a cancellation
	//    refund owed, a fan paid twice, or a release that did not end.
	//  - Errors of the reads and the writes, unchanged.
	Settle(ctx context.Context, f Flow, req SettleDisputeRequest) (struct{}, error)
	// PageReview ends with FailedPrecondition, so an admin is paged about a
	// dispute to review.
	//
	// # Possible errors
	//
	//  - FailedPrecondition: always.
	PageReview(ctx context.Context, f Flow, req ReviewDisputeRequest) (struct{}, error)
}

// DisputeDeps are the dependencies of [NewDisputeUseCase]. All are required,
// except that a process that only starts the workflows needs Workflows, Clock
// and Logger alone.
type DisputeDeps struct {
	Disputes        entity.DisputeRepository
	Orders          entity.OrderRepository
	Refunds         entity.RefundRepository
	Settlements     entity.SettlementRepository
	Events          entity.EventRepository
	EventStartTimes EventStartTimeRepository
	Admissions      entity.AdmissionRepository
	Tickets         entity.TicketRepository
	Listings        entity.ResaleListingRepository
	Users           entity.UserRepository
	Venues          entity.VenueRepository
	Series          entity.SeriesRepository
	Workflows       WorkflowStarter
	Clock           Clock
	Logger          *logging.Logger
}

type disputeUseCase struct {
	DisputeDeps
}

// Compile-time interface compliance check.
var _ DisputeUseCase = (*disputeUseCase)(nil)

// NewDisputeUseCase constructs a DisputeUseCase.
func NewDisputeUseCase(d DisputeDeps) DisputeUseCase {
	return &disputeUseCase{d}
}

// StartRespond implements [DisputeUseCase].
func (uc *disputeUseCase) StartRespond(ctx context.Context, req RespondDisputeRequest, evidenceDueTime *time.Time) error {
	return uc.Workflows.Start(ctx, WorkflowRespondDispute, respondWorkflowID(req.ProviderDisputeID, req.Escalation), req,
		WithQueue(PaymentQueue), WithDeadline(respondDeadline(uc.Clock(), evidenceDueTime)))
}

// StartSettle implements [DisputeUseCase].
func (uc *disputeUseCase) StartSettle(ctx context.Context, req SettleDisputeRequest) error {
	return uc.Workflows.Start(ctx, WorkflowSettleDispute, settleWorkflowID(req.ProviderDisputeID, req.Outcome), req,
		WithDeadline(uc.Clock().Add(disputeSettleDeadline)))
}

// PageReview implements [DisputeUseCase].
func (uc *disputeUseCase) PageReview(ctx context.Context, f Flow, req ReviewDisputeRequest) (struct{}, error) {
	return Step(ctx, f, "page an admin", func(context.Context) (struct{}, error) {
		return struct{}{}, apperr.New(codes.FailedPrecondition,
			"a dispute needs an admin's review: answer it with the payment provider before the evidence is due",
			slog.String("order_id", string(req.OrderID)),
			slog.String("provider_dispute_id", req.ProviderDisputeID))
	})
}

// syncedDispute is the recorded result of a step that synced a dispute.
type syncedDispute struct {
	Dispute   entity.Dispute
	Escalated bool
}

// retryable turns a rate limit into Unavailable, which the workflow engine
// retries.
func retryable(err error) error {
	if errors.Is(err, apperr.ErrResourceExhausted) {
		return apperr.Wrap(err, codes.Unavailable, "the service is rate limiting")
	}
	return err
}

// disputeStep runs fn as the step name, retrying a rate limit too.
func disputeStep[R any](ctx context.Context, f Flow, name string, fn func(context.Context) (R, error)) (R, error) {
	return Step(ctx, f, name, func(ctx context.Context) (R, error) {
		out, err := fn(ctx)
		return out, retryable(err)
	})
}

// disputeTransaction runs fn as the transaction step name, retrying a rate
// limit too.
func disputeTransaction[R any](ctx context.Context, f Flow, name string, fn func(context.Context) (R, error)) (R, error) {
	return Transaction(ctx, f, name, func(ctx context.Context) (R, error) {
		out, err := fn(ctx)
		return out, retryable(err)
	})
}

func (uc *disputeUseCase) sync(ctx context.Context, f Flow, name string, orderID entity.OrderID, providerDisputeID string) (syncedDispute, error) {
	return disputeStep(ctx, f, name, func(ctx context.Context) (syncedDispute, error) {
		d, escalated, err := uc.Disputes.Sync(ctx, orderID, providerDisputeID)
		if err != nil {
			return syncedDispute{}, err
		}
		return syncedDispute{Dispute: *d, Escalated: escalated}, nil
	})
}

// storedInquiry records whether the dispute is stored as an inquiry, before a
// sync: a sync that stored the escalation and stopped before its result was
// recorded reports no escalation when it runs again.
func (uc *disputeUseCase) storedInquiry(ctx context.Context, f Flow, orderID entity.OrderID, providerDisputeID string) (bool, error) {
	return disputeStep(ctx, f, "read the stored dispute", func(ctx context.Context) (bool, error) {
		disputes, err := uc.Disputes.ListByOrder(ctx, orderID)
		if err != nil {
			return false, err
		}
		for _, d := range disputes {
			if d.ProviderDisputeID == providerDisputeID {
				return d.Inquiry, nil
			}
		}
		return false, nil
	})
}

// Respond implements [DisputeUseCase].
func (uc *disputeUseCase) Respond(ctx context.Context, f Flow, req RespondDisputeRequest) (struct{}, error) {
	var wasInquiry bool
	if req.Escalation {
		var err error
		wasInquiry, err = uc.storedInquiry(ctx, f, req.OrderID, req.ProviderDisputeID)
		if err != nil {
			return struct{}{}, err
		}
	}
	synced, err := uc.sync(ctx, f, "sync", req.OrderID, req.ProviderDisputeID)
	if err != nil {
		return struct{}{}, err
	}
	d := synced.Dispute
	if d.Status != entity.DisputeStatusOpen {
		return struct{}{}, nil
	}
	escalated := synced.Escalated || (wasInquiry && !d.Inquiry)
	if req.Escalation && !escalated {
		// A chargeback from the start, or an escalation already seen: the run
		// for its opening answers it.
		return struct{}{}, nil
	}
	return struct{}{}, uc.answer(ctx, f, req.OrderID, d, 1)
}

// disputeDecision is the recorded result of deciding how a dispute is answered.
type disputeDecision struct {
	Response    entity.DisputeResponse
	OrganizerID string
	// CancellationLimit is the Event's cancellation limit; nil when it has
	// none.
	CancellationLimit *time.Time
	Now               time.Time
}

// decide reads what the answer to the dispute depends on, now.
func (uc *disputeUseCase) decide(ctx context.Context, orderID entity.OrderID, d *entity.Dispute) (disputeDecision, error) {
	var out disputeDecision
	order, err := uc.Orders.Get(ctx, orderID)
	if err != nil {
		return out, err
	}
	eventID, err := uc.Orders.GetEventID(ctx, orderID)
	if err != nil {
		return out, err
	}
	event, err := uc.Events.Get(ctx, eventID)
	if err != nil {
		return out, err
	}
	start, err := uc.EventStartTimes.GetEventStartTime(ctx, eventID)
	if err != nil {
		return out, err
	}
	ownRefund, err := uc.Orders.GetProviderRefund(ctx, orderID, entity.RefundPurpose{})
	if err != nil {
		return out, err
	}
	admitted, err := uc.Admissions.CountByEvent(ctx, eventID)
	if err != nil {
		return out, err
	}
	out.Now = uc.Clock()
	facts := entity.DisputeFacts{
		OwnRefundMade:  ownRefund != nil || (order.Refund != nil && order.Refund.Reason == entity.RefundReasonCancellation),
		EventCancelled: event.HasPublishState(entity.PublishStateCancelled),
		AnyoneAdmitted: admitted > 0,
	}
	if limit, ok := start.CancellationLimit(); ok {
		out.CancellationLimit = &limit
		facts.CancellationLimitPassed = !out.Now.Before(limit)
	}
	if d.Reason == entity.DisputeReasonFraud {
		if facts.CardholderVerified, err = uc.Orders.IsCardholderAuthenticated(ctx, orderID); err != nil {
			return out, err
		}
	}
	out.Response = d.Response(facts)
	return out, nil
}

// answer decides how the Open dispute is answered and answers it. round counts
// the answers of this run: an inquiry that escalates while it is accepted is
// answered again.
func (uc *disputeUseCase) answer(ctx context.Context, f Flow, orderID entity.OrderID, d entity.Dispute, round int) error {
	decision, err := disputeStep(ctx, f, fmt.Sprintf("decide %d", round), func(ctx context.Context) (disputeDecision, error) {
		decision, err := uc.decide(ctx, orderID, &d)
		if err != nil {
			return decision, err
		}
		settlement, err := uc.Settlements.GetByOrderID(ctx, orderID)
		if err != nil {
			return decision, err
		}
		decision.OrganizerID = settlement.OrganizerID
		// The log line the "Dispute Opened" alert matches; keep its message
		// and keys.
		uc.Logger.Warn(ctx, "dispute opened",
			slog.String("provider_dispute_id", d.ProviderDisputeID),
			slog.Bool("inquiry", d.Inquiry),
			slog.String("order_id", string(orderID)),
			slog.String("organizer_id", decision.OrganizerID),
			slog.String("reason", d.Reason.String()),
			slog.String("answer", decision.Response.String()),
		)
		return decision, nil
	})
	if err != nil {
		return err
	}

	if decision.Response == entity.DisputeResponseAccept {
		return uc.accept(ctx, f, orderID, d, round)
	}
	if _, err := disputeTransaction(ctx, f, fmt.Sprintf("cancel listings %d", round), func(ctx context.Context) (int, error) {
		return uc.Listings.CancelListedByOrder(ctx, orderID)
	}); err != nil {
		return err
	}
	if decision.Response == entity.DisputeResponseReview {
		if err := uc.startReview(ctx, f, orderID, d); err != nil {
			return err
		}
	}
	// A contest always has an evidence due time: without one it is accepted.
	due := *d.EvidenceDueTime
	submit := due.Add(-entity.DisputeReviewLead)
	if limit := decision.CancellationLimit; limit != nil && limit.Before(submit) {
		submit = *limit
	}
	return uc.scheduleEvidence(ctx, f, orderID, d, evidenceWorkflowID(d.ProviderDisputeID, due), submit, decision.Now)
}

// startReview starts the page of a dispute to review, which ends in error
// while the workflow that started it carries on.
func (uc *disputeUseCase) startReview(ctx context.Context, f Flow, orderID entity.OrderID, d entity.Dispute) error {
	return f.Start(context.WithoutCancel(ctx), WorkflowReviewDispute, reviewWorkflowID(d.ProviderDisputeID, *d.EvidenceDueTime),
		ReviewDisputeRequest{OrderID: orderID, ProviderDisputeID: d.ProviderDisputeID}, WithTimeout(moneyTimeout))
}

// scheduleEvidence starts the evidence submission id to run at submit, or at
// once when that time has passed at now. Its retries stop an hour before the
// evidence due time, and run for at least an hour.
func (uc *disputeUseCase) scheduleEvidence(ctx context.Context, f Flow, orderID entity.OrderID, d entity.Dispute, id string, submit, now time.Time) error {
	delay := max(submit.Sub(now), 0)
	deadline := d.EvidenceDueTime.Add(-disputeEvidenceMargin)
	if floor := now.Add(delay + disputeRetryFloor); deadline.Before(floor) {
		deadline = floor
	}
	return f.Start(context.WithoutCancel(ctx), WorkflowSubmitDisputeEvidence, id,
		SubmitDisputeEvidenceRequest{OrderID: orderID, ProviderDisputeID: d.ProviderDisputeID},
		WithDelay(delay), WithDeadline(deadline))
}

// accept concedes the dispute: for an inquiry it refunds the disputed amount
// first, at most what the fan can still claim, which resolves it. Then it
// starts the settlement.
func (uc *disputeUseCase) accept(ctx context.Context, f Flow, orderID entity.OrderID, d entity.Dispute, round int) error {
	if d.Inquiry {
		_, err := disputeStep(ctx, f, fmt.Sprintf("refund the inquiry %d", round), func(ctx context.Context) (string, error) {
			return uc.refundInquiry(ctx, orderID, &d)
		})
		if errors.Is(err, apperr.ErrFailedPrecondition) {
			return uc.answerAgain(ctx, f, orderID, d, round, err)
		}
		if err != nil {
			return err
		}
	}
	err := uc.recordAccepted(ctx, f, d, round)
	if errors.Is(err, apperr.ErrFailedPrecondition) {
		return uc.answerAgain(ctx, f, orderID, d, round, err)
	}
	if err != nil {
		return err
	}
	req := SettleDisputeRequest{OrderID: orderID, ProviderDisputeID: d.ProviderDisputeID, Outcome: DisputeOutcomeLost}
	deadline, err := disputeStep(ctx, f, fmt.Sprintf("settle deadline %d", round), func(context.Context) (time.Time, error) {
		return uc.Clock().Add(disputeSettleDeadline), nil
	})
	if err != nil {
		return err
	}
	return f.Start(context.WithoutCancel(ctx), WorkflowSettleDispute, settleWorkflowID(d.ProviderDisputeID, req.Outcome), req,
		WithDeadline(deadline))
}

// answerAgain follows a refusal to accept: it syncs the dispute and, when the
// inquiry escalated meanwhile, answers the chargeback. A dispute no longer
// Open needs nothing more; any other refusal is returned.
func (uc *disputeUseCase) answerAgain(ctx context.Context, f Flow, orderID entity.OrderID, d entity.Dispute, round int, refusal error) error {
	synced, err := uc.sync(ctx, f, fmt.Sprintf("sync after refusal %d", round), orderID, d.ProviderDisputeID)
	if err != nil {
		return err
	}
	switch {
	case synced.Dispute.Status != entity.DisputeStatusOpen:
		return nil
	case d.Inquiry && !synced.Dispute.Inquiry:
		return uc.answer(ctx, f, orderID, synced.Dispute, round+1)
	default:
		return refusal
	}
}

// refundInquiry refunds the disputed amount of an accepted inquiry, at most
// what the fan can still claim, and returns the provider refund ID; empty when
// nothing is left to refund.
func (uc *disputeUseCase) refundInquiry(ctx context.Context, orderID entity.OrderID, d *entity.Dispute) (string, error) {
	order, err := uc.Orders.Get(ctx, orderID)
	if err != nil {
		return "", err
	}
	claim, err := uc.remainingClaim(ctx, order)
	if err != nil {
		return "", err
	}
	amount := min(d.Amount, claim)
	if amount <= 0 {
		return "", nil
	}
	chargeID, err := uc.Orders.GetProviderChargeID(ctx, order.Payment.ProviderPaymentID)
	if err != nil {
		return "", err
	}
	return uc.Orders.CreateRefund(ctx, entity.RefundParams{
		OrderID:          orderID,
		DisputeID:        d.ID,
		ProviderChargeID: chargeID,
		Amount:           amount,
	})
}

// remainingClaim is what the fan can still claim on the Order.
func (uc *disputeUseCase) remainingClaim(ctx context.Context, order *entity.Order) (int64, error) {
	resold, err := uc.resoldCount(ctx, order.ID)
	if err != nil {
		return 0, err
	}
	disputes, err := uc.Disputes.ListByOrder(ctx, order.ID)
	if err != nil {
		return 0, err
	}
	return order.RemainingClaim(resold, disputes), nil
}

func (uc *disputeUseCase) resoldCount(ctx context.Context, orderID entity.OrderID) (int, error) {
	listings, err := uc.Listings.ListByOrder(ctx, orderID)
	if err != nil {
		return 0, err
	}
	var resold int
	for _, l := range listings {
		if l.Status == entity.ResaleListingStatusSold {
			resold++
		}
	}
	return resold, nil
}

// syncBeforeSubmit syncs the dispute whose evidence is to be submitted and
// reports whether it escalated: whether this sync recorded it, or the dispute
// was stored as an inquiry before the sync and no longer is (its step run
// again).
func (uc *disputeUseCase) syncBeforeSubmit(ctx context.Context, f Flow, req SubmitDisputeEvidenceRequest) (entity.Dispute, bool, error) {
	patched, err := f.Patched(ctx, "submit-reads-stored-inquiry")
	if err != nil {
		return entity.Dispute{}, false, err
	}
	var wasInquiry bool
	if patched {
		if wasInquiry, err = uc.storedInquiry(ctx, f, req.OrderID, req.ProviderDisputeID); err != nil {
			return entity.Dispute{}, false, err
		}
	}
	synced, err := uc.sync(ctx, f, "sync", req.OrderID, req.ProviderDisputeID)
	if err != nil {
		return entity.Dispute{}, false, err
	}
	return synced.Dispute, synced.Escalated || (wasInquiry && !synced.Dispute.Inquiry), nil
}

// SubmitEvidence implements [DisputeUseCase].
func (uc *disputeUseCase) SubmitEvidence(ctx context.Context, f Flow, req SubmitDisputeEvidenceRequest) (struct{}, error) {
	d, escalated, err := uc.syncBeforeSubmit(ctx, f, req)
	if err != nil {
		return struct{}{}, err
	}
	if d.Status != entity.DisputeStatusOpen {
		return struct{}{}, nil
	}
	if escalated {
		return struct{}{}, uc.startEscalationAnswer(ctx, f, req, d)
	}
	decision, err := disputeStep(ctx, f, "decide", func(ctx context.Context) (disputeDecision, error) {
		return uc.decide(ctx, req.OrderID, &d)
	})
	if err != nil {
		return struct{}{}, err
	}
	if decision.Response == entity.DisputeResponseAccept {
		return struct{}{}, uc.accept(ctx, f, req.OrderID, d, 1)
	}
	if decision.Response == entity.DisputeResponseReview {
		if until := d.EvidenceDueTime.Add(-entity.DisputeReviewLead); decision.Now.Before(until) {
			if err := uc.startReview(ctx, f, req.OrderID, d); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, uc.scheduleEvidence(ctx, f, req.OrderID, d,
				evidenceWorkflowID(d.ProviderDisputeID, *d.EvidenceDueTime)+":review", until, decision.Now)
		}
	}
	err = uc.submit(ctx, f, req.OrderID, d)
	if !errors.Is(err, apperr.ErrFailedPrecondition) {
		return struct{}{}, err
	}
	return struct{}{}, uc.followRefusedEvidence(ctx, f, req, d)
}

// followRefusedEvidence syncs the dispute whose evidence was refused: a closed
// one needs nothing more, an escalated one is answered by its own run, and one
// still open cannot be contested and is accepted.
func (uc *disputeUseCase) followRefusedEvidence(ctx context.Context, f Flow, req SubmitDisputeEvidenceRequest, d entity.Dispute) error {
	after, err := uc.sync(ctx, f, "sync after refusal", req.OrderID, req.ProviderDisputeID)
	if err != nil {
		return err
	}
	if after.Dispute.Status != entity.DisputeStatusOpen {
		return nil
	}
	// The inquiry escalated, whether this sync recorded it or reads it stored
	// (its step run again): have it answered. Starting an answer twice answers
	// once.
	if after.Escalated || (d.Inquiry && !after.Dispute.Inquiry) {
		return uc.startEscalationAnswer(ctx, f, req, after.Dispute)
	}
	return uc.accept(ctx, f, req.OrderID, after.Dispute, 1)
}

// startEscalationAnswer starts the answer of an escalation this submission's
// sync recorded. The run for the notice of the escalation then finds it
// already recorded and leaves it, so only the run that recorded it can have it
// answered.
func (uc *disputeUseCase) startEscalationAnswer(ctx context.Context, f Flow, req SubmitDisputeEvidenceRequest, d entity.Dispute) error {
	deadline, err := disputeStep(ctx, f, "escalation deadline", func(context.Context) (time.Time, error) {
		return respondDeadline(uc.Clock(), d.EvidenceDueTime), nil
	})
	if err != nil {
		return err
	}
	return f.Start(context.WithoutCancel(ctx), WorkflowRespondDispute,
		respondWorkflowID(req.ProviderDisputeID, true)+":submit",
		RespondDisputeRequest{OrderID: req.OrderID, ProviderDisputeID: req.ProviderDisputeID},
		WithQueue(PaymentQueue), WithDeadline(deadline))
}

// respondDeadline is when an answer's retries stop: the evidence due time, or
// an hour from now when that is absent or nearer.
func respondDeadline(now time.Time, evidenceDueTime *time.Time) time.Time {
	deadline := now.Add(disputeRetryFloor)
	if evidenceDueTime != nil && evidenceDueTime.After(deadline) {
		return *evidenceDueTime
	}
	return deadline
}

// evidence gathers what the platform shows the card issuer about the Order.
func (uc *disputeUseCase) evidence(ctx context.Context, orderID entity.OrderID) (*entity.DisputeEvidence, error) {
	order, err := uc.Orders.Get(ctx, orderID)
	if err != nil {
		return nil, err
	}
	eventID, err := uc.Orders.GetEventID(ctx, orderID)
	if err != nil {
		return nil, err
	}
	event, err := uc.Events.Get(ctx, eventID)
	if err != nil {
		return nil, err
	}
	series, err := uc.Series.Get(ctx, event.SeriesID)
	if err != nil {
		return nil, err
	}
	venue, err := uc.Venues.Get(ctx, event.VenueID)
	if err != nil {
		return nil, err
	}
	out := &entity.DisputeEvidence{
		Order:          order,
		EventName:      series.Title,
		EventLocalDate: event.LocalDate,
		VenueName:      venue.Name,
		EventCancelled: event.HasPublishState(entity.PublishStateCancelled),
		RefundTerms:    disputeRefundTerms,
	}
	if out.Tickets, err = uc.evidenceTickets(ctx, orderID); err != nil {
		return nil, err
	}
	if out.Refunds, err = uc.evidenceRefunds(ctx, orderID); err != nil {
		return nil, err
	}
	user, err := uc.Users.Get(ctx, string(order.UserID))
	switch {
	case errors.Is(err, apperr.ErrNotFound):
		// The fan deleted their account: the evidence goes without it.
	case err != nil:
		return nil, err
	default:
		out.Account = &entity.DisputeEvidenceAccount{Name: user.Name, Email: user.Email}
	}
	return out, nil
}

// evidenceTickets are the Order's Tickets with the Admissions of the admitted
// ones.
func (uc *disputeUseCase) evidenceTickets(ctx context.Context, orderID entity.OrderID) ([]entity.DisputeEvidenceTicket, error) {
	tickets, err := uc.Tickets.ListByOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	out := make([]entity.DisputeEvidenceTicket, 0, len(tickets))
	for _, t := range tickets {
		ticket := entity.DisputeEvidenceTicket{ID: t.ID, IssueTime: t.IssueTime}
		if t.AdmitTime != nil {
			admission, err := uc.Admissions.GetByTicket(ctx, t.ID)
			if err != nil {
				return nil, err
			}
			ticket.AdmitTime = &admission.AdmitTime
			ticket.ScannerName = fmt.Sprintf("entrance scanner %d", admission.ScannerNumber)
		}
		out = append(out, ticket)
	}
	return out, nil
}

// evidenceRefunds are the refunds already made from the Order's payment: each
// resale refund and the Order's own.
func (uc *disputeUseCase) evidenceRefunds(ctx context.Context, orderID entity.OrderID) ([]entity.DisputeEvidenceRefund, error) {
	listings, err := uc.Listings.ListByOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	var out []entity.DisputeEvidenceRefund
	for _, l := range listings {
		if l.RefundTime != nil {
			out = append(out, entity.DisputeEvidenceRefund{Resale: true, Amount: l.RefundAmount(), Time: *l.RefundTime})
		}
	}
	ownRefund, err := uc.Orders.GetProviderRefund(ctx, orderID, entity.RefundPurpose{})
	if err != nil {
		return nil, err
	}
	if ownRefund != nil {
		out = append(out, entity.DisputeEvidenceRefund{Amount: ownRefund.Amount, Time: ownRefund.RefundTime})
	}
	return out, nil
}

// disputeSplitPatch guards the split of the accept and submit steps into a
// provider call and a database write.
const disputeSplitPatch = "dispute-provider-and-database-steps"

// recordAccepted concedes the chargeback at the provider and records the
// dispute Accepted, as two steps: a worker stopped after the concession
// repeats only the cheap read of the second. A run started before the split
// has one step.
func (uc *disputeUseCase) recordAccepted(ctx context.Context, f Flow, d entity.Dispute, round int) error {
	patched, err := f.Patched(ctx, disputeSplitPatch)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("accept %d", round)
	if !patched {
		_, err := disputeStep(ctx, f, name, func(ctx context.Context) (struct{}, error) {
			return struct{}{}, uc.Disputes.Accept(ctx, d.ID)
		})
		return err
	}
	if _, err := disputeStep(ctx, f, fmt.Sprintf("concede %d", round), func(ctx context.Context) (struct{}, error) {
		return struct{}{}, uc.Disputes.Concede(ctx, d.ID)
	}); err != nil {
		return err
	}
	_, err = disputeTransaction(ctx, f, name, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, uc.Disputes.RecordAccepted(ctx, d.ID)
	})
	return err
}

// submit sends the evidence to the provider and records the dispute Contested,
// as two steps. A run started before the split has one step.
func (uc *disputeUseCase) submit(ctx context.Context, f Flow, orderID entity.OrderID, d entity.Dispute) error {
	patched, err := f.Patched(ctx, disputeSplitPatch)
	if err != nil {
		return err
	}
	if !patched {
		_, err := disputeStep(ctx, f, "submit", func(ctx context.Context) (struct{}, error) {
			evidence, err := uc.evidence(ctx, orderID)
			if err != nil {
				return struct{}{}, err
			}
			return struct{}{}, uc.Disputes.SubmitEvidence(ctx, d.ID, evidence)
		})
		return err
	}
	if _, err := disputeStep(ctx, f, "send evidence", func(ctx context.Context) (struct{}, error) {
		evidence, err := uc.evidence(ctx, orderID)
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, uc.Disputes.SendEvidence(ctx, d.ID, evidence)
	}); err != nil {
		return err
	}
	_, err = disputeTransaction(ctx, f, "record contested", func(ctx context.Context) (struct{}, error) {
		return struct{}{}, uc.Disputes.RecordContested(ctx, d.ID)
	})
	return err
}
