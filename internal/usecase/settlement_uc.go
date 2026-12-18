package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/analyticslog"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

// SettlementUseCase pays out held Settlements after their events.
//
// A release is claimed before it pays: the sweep makes an eligible Held
// Settlement Releasing under a release claim and starts one [Release] workflow
// per claim, so a Settlement is paid at most once, no claw-back records it
// Reversed while its payout is under way, and every payout is recorded or left
// for an admin to reconcile.
type SettlementUseCase interface {
	// ReleaseDueSettlements is the sweep, run in the steps of f. It starts the
	// release of every Releasing Settlement (which starts nothing when it
	// already ran), then, for each Held Settlement in a step of its own tried
	// up to 3 times, claims it when it is eligible for release and its
	// Organizer is payout-active, and starts its release. A Settlement of a
	// cancelled event or a disputed Order stays held. A failure of one
	// Settlement does not stop the others; the failures are returned together
	// after them.
	//
	// # Possible errors
	//
	//  - Errors of listing the held or releasing settlements, unchanged.
	//  - Internal: the release of at least one Settlement failed.
	ReleaseDueSettlements(ctx context.Context, f Flow) error
	// ReleaseDueSettlementsInOneStep is the sweep of a run started before
	// ReleaseDueSettlements ran in steps: it starts the releases itself and
	// skips a Settlement that fails.
	//
	// # Possible errors
	//
	//  - Errors of listing the held or releasing settlements, unchanged.
	ReleaseDueSettlementsInOneStep(ctx context.Context) error
	// Release is the workflow that pays out one claimed Settlement: it pays
	// each split, once, and records the release. It ends without paying when
	// the Settlement is no longer Releasing under the claim. A refusal before
	// any payout returns it to Held; an unknown outcome, or a failure after a
	// split was paid, leaves it Releasing.
	//
	// # Possible errors
	//
	//  - Errors of the reads, the payouts and the record, unchanged.
	//    Unavailable is retried until the workflow's deadline.
	Release(ctx context.Context, f Flow, in ReleaseSettlementRequest) (struct{}, error)
}

// WorkflowReleaseSettlement is the stable name of the workflow that pays out
// one claimed Settlement.
const WorkflowReleaseSettlement = "release-settlement"

// releaseDeadline is how long a release retries before it ends and an admin is
// told. It keeps every retry of a payout inside the 24 hours the payment
// provider keeps its idempotency key.
const releaseDeadline = 12 * time.Hour

// ReleaseSettlementRequest is the input of [SettlementUseCase.Release].
type ReleaseSettlementRequest struct {
	OrderID      entity.OrderID `json:"order_id"`
	ReleaseClaim string         `json:"release_claim"`
}

// releaseWorkflowID names the release of one claim.
func releaseWorkflowID(claim string) string {
	return "release:" + claim
}

// SettlementDeps are the dependencies of [NewSettlementUseCase]. All are
// required.
type SettlementDeps struct {
	Settlements     entity.SettlementRepository
	Orders          entity.OrderRepository
	PayoutAccounts  entity.PayoutAccountRepository
	Events          entity.EventRepository
	EventStartTimes EventStartTimeRepository
	Disputes        entity.DisputeRepository
	Workflows       WorkflowStarter
	// DisputeBuffer is the minimum wait after the event's start time before
	// funds are released (e.g. 168h for a 7-day dispute-safety window).
	DisputeBuffer time.Duration
	Clock         Clock
	Logger        *logging.Logger
}

// settlementUseCase implements [SettlementUseCase].
type settlementUseCase struct {
	SettlementDeps
}

// Compile-time interface compliance check.
var _ SettlementUseCase = (*settlementUseCase)(nil)

// NewSettlementUseCase constructs a SettlementUseCase.
func NewSettlementUseCase(d SettlementDeps) SettlementUseCase {
	return &settlementUseCase{d}
}

// claimTries is how many times ReleaseDueSettlements tries to claim one
// Settlement; the next run of the schedule tries it again.
const claimTries = 3

// dueSettlements is the recorded result of reading the sweep's work lists.
type dueSettlements struct {
	// Releasing are the releases claimed and maybe not started.
	Releasing []ReleaseSettlementRequest
	// Held are the Settlements to claim.
	Held []entity.Settlement
	// ReleaseDeadline is the deadline of every release the run starts.
	ReleaseDeadline time.Time
}

// ReleaseDueSettlements implements [SettlementUseCase].
func (uc *settlementUseCase) ReleaseDueSettlements(ctx context.Context, f Flow) error {
	due, err := Step(ctx, f, "list due settlements", uc.listDueSettlements)
	if err != nil {
		return err
	}
	var failures []error
	// stop reports whether err ends the whole run: the run lost its ownership
	// or was cancelled, which the engine must see.
	stop := func(err error) bool {
		return errors.Is(err, apperr.ErrAborted) || errors.Is(err, apperr.ErrCanceled)
	}
	failed := func(orderID entity.OrderID, err error) {
		uc.Logger.Warn(ctx, "payout sweep: failed to release settlement",
			slog.String("order_id", string(orderID)), slog.Any("error", err))
		failures = append(failures, fmt.Errorf("release the settlement of order %s: %w", orderID, err))
	}
	start := func(req ReleaseSettlementRequest) error {
		return f.Start(ctx, WorkflowReleaseSettlement, releaseWorkflowID(req.ReleaseClaim), req,
			WithQueue(PaymentQueue), WithDeadline(due.ReleaseDeadline))
	}
	for _, req := range due.Releasing {
		if err := start(req); err != nil {
			if stop(err) {
				return err
			}
			failed(req.OrderID, err)
		}
	}
	for _, s := range due.Held {
		claim, err := Step(ctx, f, "claim settlement "+string(s.ID), func(ctx context.Context) (string, error) {
			return uc.claimOne(ctx, &s)
		}, WithMaxTries(claimTries))
		if err == nil && claim != "" {
			err = start(ReleaseSettlementRequest{OrderID: s.OrderID, ReleaseClaim: claim})
		}
		if err != nil {
			if stop(err) {
				return err
			}
			failed(s.OrderID, err)
		}
	}
	if len(failures) > 0 {
		return apperr.Wrap(errors.Join(failures...), codes.Internal,
			fmt.Sprintf("%d settlements could not be released", len(failures)))
	}
	return nil
}

func (uc *settlementUseCase) listDueSettlements(ctx context.Context) (dueSettlements, error) {
	releasing, err := uc.Settlements.ListReleasing(ctx)
	if err != nil {
		return dueSettlements{}, err
	}
	held, err := uc.Settlements.ListHeld(ctx)
	if err != nil {
		return dueSettlements{}, err
	}
	due := dueSettlements{ReleaseDeadline: uc.Clock().Add(releaseDeadline)}
	for _, s := range releasing {
		due.Releasing = append(due.Releasing, ReleaseSettlementRequest{OrderID: s.OrderID, ReleaseClaim: s.ReleaseClaim})
	}
	for _, s := range held {
		due.Held = append(due.Held, *s)
	}
	return due, nil
}

// ReleaseDueSettlementsInOneStep implements [SettlementUseCase].
func (uc *settlementUseCase) ReleaseDueSettlementsInOneStep(ctx context.Context) error {
	releasing, err := uc.Settlements.ListReleasing(ctx)
	if err != nil {
		return err
	}
	// A claim whose release never started is started now; starting one that
	// ran starts nothing.
	for _, s := range releasing {
		if err := uc.startRelease(ctx, s.OrderID, s.ReleaseClaim); err != nil {
			uc.logSkipped(ctx, s, err)
		}
	}

	held, err := uc.Settlements.ListHeld(ctx)
	if err != nil {
		return err
	}
	for _, s := range held {
		claim, err := uc.claimOne(ctx, s)
		if err == nil && claim != "" {
			err = uc.startRelease(ctx, s.OrderID, claim)
		}
		if err != nil {
			uc.logSkipped(ctx, s, err)
		}
	}
	return nil
}

func (uc *settlementUseCase) logSkipped(ctx context.Context, s *entity.Settlement, err error) {
	uc.Logger.Warn(ctx, "payout sweep: failed to release settlement; skipping",
		slog.String("settlement_id", string(s.ID)),
		slog.String("order_id", string(s.OrderID)),
		slog.Any("error", err),
	)
}

func (uc *settlementUseCase) startRelease(ctx context.Context, orderID entity.OrderID, claim string) error {
	return uc.Workflows.Start(ctx, WorkflowReleaseSettlement, releaseWorkflowID(claim),
		ReleaseSettlementRequest{OrderID: orderID, ReleaseClaim: claim},
		WithQueue(PaymentQueue), WithDeadline(uc.Clock().Add(releaseDeadline)))
}

// claimOne claims one held settlement when it is eligible and its Organizer
// is payout-active, and returns the claim; "" when it was not claimed.
func (uc *settlementUseCase) claimOne(ctx context.Context, s *entity.Settlement) (string, error) {
	order, err := uc.Orders.Get(ctx, s.OrderID)
	if err != nil {
		return "", err
	}
	passed, err := uc.releaseGatePassed(ctx, s, uc.Clock())
	if err != nil || !passed {
		return "", err
	}
	acct, err := uc.payoutActiveAccount(ctx, s)
	if err != nil || acct == nil {
		return "", err
	}
	if err := s.ValidateSplits(order.Amount); err != nil {
		return "", err
	}
	claim := entity.NewID()
	if err := uc.Settlements.Claim(ctx, s.ID, claim); err != nil {
		if errors.Is(err, apperr.ErrFailedPrecondition) {
			// No longer held, or its order is disputed now.
			uc.Logger.Info(ctx, "payout sweep: settlement not claimed; skipping",
				slog.String("settlement_id", string(s.ID)))
			return "", nil
		}
		return "", err
	}
	return claim, nil
}

// releaseRead is the recorded result of reading what a release pays.
type releaseRead struct {
	// Claimed is false when the Settlement is no longer Releasing under the
	// claim.
	Claimed           bool
	Settlement        entity.Settlement
	ProviderPaymentID string
	Currency          string
	PayeeAccountID    string
}

// Release implements [SettlementUseCase].
func (uc *settlementUseCase) Release(ctx context.Context, f Flow, in ReleaseSettlementRequest) (struct{}, error) {
	read, err := Step(ctx, f, "read the release", func(ctx context.Context) (releaseRead, error) {
		return uc.readRelease(ctx, in)
	})
	if err != nil || !read.Claimed {
		return struct{}{}, err
	}
	s := read.Settlement

	chargeID, err := Step(ctx, f, "resolve the charge", func(ctx context.Context) (string, error) {
		return uc.Orders.GetProviderChargeID(ctx, read.ProviderPaymentID)
	})
	if err != nil {
		return struct{}{}, uc.handBack(ctx, f, s.ID, in.ReleaseClaim, err)
	}

	paid := make([]entity.SettlementSplit, len(s.Splits))
	for i, split := range s.Splits {
		payoutID, err := Step(ctx, f, "create payout "+split.PayeeOrganizerID, func(ctx context.Context) (string, error) {
			return uc.Settlements.CreatePayout(ctx, entity.PayoutParams{
				SettlementID:           s.ID,
				PayeeProviderAccountID: read.PayeeAccountID,
				ProviderChargeID:       chargeID,
				Amount:                 split.Amount,
				Currency:               read.Currency,
			})
		})
		if err != nil {
			if i == 0 {
				return struct{}{}, uc.handBack(ctx, f, s.ID, in.ReleaseClaim, err)
			}
			return struct{}{}, err
		}
		split.ProviderPayoutID = payoutID
		paid[i] = split
	}

	if _, err := Transaction(ctx, f, "mark released", func(ctx context.Context) (struct{}, error) {
		return struct{}{}, uc.Settlements.MarkReleased(ctx, s.ID, in.ReleaseClaim, chargeID, uc.Clock(), paid)
	}); err != nil {
		return struct{}{}, err
	}
	uc.Logger.Info(ctx, "payout sweep: settlement released", analyticslog.Attrs(analyticslog.TopicPayment,
		slog.String("settlement_id", string(s.ID)),
		slog.String("order_id", string(s.OrderID)),
		slog.String("provider_charge_id", chargeID),
		slog.Int("split_count", len(paid)),
	)...)
	return struct{}{}, nil
}

func (uc *settlementUseCase) readRelease(ctx context.Context, in ReleaseSettlementRequest) (releaseRead, error) {
	order, err := uc.Orders.Get(ctx, in.OrderID)
	if err != nil {
		return releaseRead{}, err
	}
	s, err := uc.Settlements.GetByOrderID(ctx, in.OrderID)
	if err != nil {
		return releaseRead{}, err
	}
	if s.Status != entity.SettlementStatusReleasing || s.ReleaseClaim != in.ReleaseClaim {
		return releaseRead{}, nil
	}
	acct, err := uc.PayoutAccounts.GetByOrganizerID(ctx, s.OrganizerID)
	if err != nil {
		return releaseRead{}, err
	}
	return releaseRead{
		Claimed:           true,
		Settlement:        *s,
		ProviderPaymentID: order.Payment.ProviderPaymentID,
		Currency:          order.Currency,
		PayeeAccountID:    acct.ProviderAccountID,
	}, nil
}

// handBack returns the Settlement to Held when err, a failure before any split
// was paid, proves nothing was paid: a refusal. Any other failure leaves it
// Releasing. It returns err, or the failure of the hand-back.
func (uc *settlementUseCase) handBack(ctx context.Context, f Flow, id entity.SettlementID, claim string, err error) error {
	if !errors.Is(err, apperr.ErrFailedPrecondition) &&
		!errors.Is(err, apperr.ErrInvalidArgument) &&
		!errors.Is(err, apperr.ErrPermissionDenied) {
		return err
	}
	if _, unclaimErr := Transaction(ctx, f, "unclaim", func(ctx context.Context) (struct{}, error) {
		return struct{}{}, uc.Settlements.Unclaim(ctx, id, claim)
	}); unclaimErr != nil {
		return errors.Join(err, unclaimErr)
	}
	return err
}

// releaseGatePassed reports whether the settlement's release gate (event not
// cancelled, and event start time + dispute buffer elapsed) has passed at now.
// A nil start time means the event time is not yet published; it withholds (no
// error). Both the publish state and the start time are read fresh each sweep,
// so a cancellation or a start time filled in after the purchase applies. An
// event that no longer exists is skipped with a warning.
//
// A cancellation cannot follow: an event stops being cancellable 6 days before
// its payout is due. A dispute recorded after these reads is caught by the
// claim, or clawed back by its settlement.
func (uc *settlementUseCase) releaseGatePassed(ctx context.Context, s *entity.Settlement, now time.Time) (bool, error) {
	event, err := uc.Events.Get(ctx, s.EventID)
	if err != nil {
		return false, uc.skipMissingEvent(ctx, s, err)
	}
	eventStartTime, err := uc.EventStartTimes.GetEventStartTime(ctx, s.EventID)
	if err != nil {
		return false, uc.skipMissingEvent(ctx, s, err)
	}
	if event.HasPublishState(entity.PublishStateCancelled) {
		uc.Logger.Info(ctx, "payout sweep: event cancelled; payout withheld",
			slog.String("settlement_id", string(s.ID)),
			slog.String("event_id", s.EventID),
		)
	}
	var startTime time.Time
	if instant, ok := eventStartTime.Instant(); ok {
		startTime = instant
	}
	disputes, err := uc.Disputes.ListByOrder(ctx, s.OrderID)
	if err != nil {
		return false, err
	}
	// Gate not yet passed is not an error — the next sweep will retry.
	return entity.IsReleaseEligible(now, event.PublishState, startTime, uc.DisputeBuffer, disputes), nil
}

// skipMissingEvent turns a failed read of the settlement's event into the
// outcome of the release: nil with a warning when the event no longer exists,
// so the settlement is skipped, and err otherwise.
func (uc *settlementUseCase) skipMissingEvent(ctx context.Context, s *entity.Settlement, err error) error {
	if !errors.Is(err, apperr.ErrNotFound) {
		return err
	}
	uc.Logger.Warn(ctx, "payout sweep: event not found for settlement; skipping",
		slog.String("settlement_id", string(s.ID)),
		slog.String("event_id", s.EventID),
	)
	return nil
}

// payoutActiveAccount returns the Organizer's payout account when its
// transfers capability, refreshed from the provider, is active, and nil when
// the payout is withheld: no account yet, or verification not complete. A
// failed refresh is an error.
func (uc *settlementUseCase) payoutActiveAccount(ctx context.Context, s *entity.Settlement) (*entity.PayoutAccount, error) {
	acct, err := uc.PayoutAccounts.GetByOrganizerID(ctx, s.OrganizerID)
	if err != nil {
		if errors.Is(err, apperr.ErrNotFound) {
			// No payout account yet; payout withheld (not failed).
			uc.Logger.Info(ctx, "payout sweep: no payout account for organizer; payout withheld",
				slog.String("settlement_id", string(s.ID)),
				slog.String("organizer_id", s.OrganizerID),
			)
			return nil, nil
		}
		return nil, err
	}

	// Refresh capability status from the provider before deciding.
	freshStatus, err := uc.PayoutAccounts.GetStatus(ctx, acct.ProviderAccountID)
	if err != nil {
		return nil, err
	}

	if !freshStatus.IsPayoutEligible() {
		// payout account verification not complete; payout withheld (not failed).
		uc.Logger.Info(ctx, "payout sweep: organizer account not payout-active; payout withheld",
			slog.String("settlement_id", string(s.ID)),
			slog.String("organizer_id", s.OrganizerID),
			slog.String("account_status", freshStatus.String()),
		)
		return nil, nil
	}
	return acct, nil
}
