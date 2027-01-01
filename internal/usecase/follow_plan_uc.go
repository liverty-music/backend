package usecase

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/entity"
)

// FollowPlanUseCase manages a fan's FollowPlan: reading it, paying for a
// bigger tier, changing tier, choosing the artists to keep, the billing page,
// and bringing it in line with the payment provider (Sync).
type FollowPlanUseCase interface {
	// Get returns the fan's FollowPlan, or a new one at LiveHouse, not stored,
	// when the fan has none.
	//
	// # Possible errors
	//
	//   - the read's own code (Unavailable, Internal).
	Get(ctx context.Context, userID string) (*entity.FollowPlan, error)

	// Subscribe starts paying for tier for a fan on LiveHouse and returns the
	// payment confirmation secret. It starts [FollowPlanUseCase.RunStart] and
	// waits for it, then reads the secret from the payment provider, because
	// the result of a workflow is stored. It holds no lock and no database
	// connection while the payment provider answers. The tier changes only
	// when Sync sees the payment.
	//
	// # Possible errors
	//
	//   - InvalidArgument: tier is not Hall or Arena.
	//   - FailedPrecondition: paid tiers are not on sale, the fan already pays
	//     for Hall or Arena, or paid and the payment provider's notice has not
	//     arrived yet, or the fan's email is not verified.
	//   - each step's own code (Unavailable when the payment provider cannot
	//     be reached; NotFound when the fan does not exist).
	//   - Unavailable: RunStart has not ended after 8 seconds; it goes on, and
	//     a repeated Subscribe continues with its subscription.
	Subscribe(ctx context.Context, userID string, tier entity.FollowPlanTier) (string, error)

	// RunStart is the workflow of one Subscribe ([WorkflowStartFollowPlan]).
	// It reads the FollowPlan again, starts the subscription (or finds the one
	// waiting for its first payment), stores the provider customer id when the
	// FollowPlan had none, and then gives the customer record the fan's email.
	// Its result names the subscription and never holds the payment secret.
	//
	// The runs of one fan, and [UserUseCase.RunApplyEmailChange] of that fan,
	// run one after the other ([InOrderOf] the User id), so two Subscribes
	// create one customer and an earlier read of the email does not overwrite
	// a later one. Each step of it is tried once, because a caller waits; an
	// expected failure is its result, not an error.
	//
	// # Possible errors
	//
	//   - each step's own code, other than the refusals in the result.
	RunStart(ctx context.Context, f Flow, in StartFollowPlanRequest) (StartFollowPlanResult, error)

	// PreviewTier quotes what SetTier would charge now to move a paying fan to
	// the bigger tier, and changes nothing.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the fan has no FollowPlan or is on LiveHouse, the
	//     subscription's first payment has not completed, or tier is not bigger
	//     than the fan's.
	//   - each step's own code (NotFound for an ended subscription,
	//     Unavailable).
	PreviewTier(ctx context.Context, userID string, tier entity.FollowPlanTier) (*entity.FollowPlanQuote, error)

	// SetTier moves a paying fan's subscription to tier, from the tier the
	// payment provider holds, runs Sync for it, and returns the stored
	// FollowPlan: it starts [FollowPlanUseCase.RunChange] and waits for it and
	// for the Sync it starts. A Sync that fails for good is logged and not
	// returned, because the change was made and the payment provider's next
	// notice runs Sync again. quoteTime, the time of the quote the fan
	// confirmed, makes an upgrade charge what was quoted; it is ignored for any
	// other change.
	//
	// When the saved card does not pay an upgrade, the plan stays at its tier
	// and SetTier also returns the payment confirmation secret the fan's app
	// completes the payment with; the tier changes when Sync sees the payment.
	// The secret is empty otherwise.
	//
	// # Possible errors
	//
	//   - Aborted: quoteTime of an upgrade is in the future, more than an hour
	//     old, or before the current period began; nothing changes.
	//   - FailedPrecondition: the fan has no FollowPlan or is on LiveHouse, the
	//     subscription's first payment has not completed.
	//   - NotFound: the subscription has ended.
	//   - Unavailable: the change or its Sync has not ended after 8 seconds; it
	//     goes on.
	SetTier(ctx context.Context, userID string, tier entity.FollowPlanTier, quoteTime *time.Time) (*entity.FollowPlan, string, error)

	// RunChange is the workflow of one SetTier ([WorkflowChangeFollowPlan]).
	// Its step reads the tier the payment provider holds and changes it; made
	// again after it succeeded, it finds the new tier and charges nothing. It
	// then starts Sync, which runs after it. A refusal is its result, not an
	// error.
	//
	// # Possible errors
	//
	//   - Errors of the payment provider, unchanged; Unavailable is tried again
	//     until the workflow's deadline.
	RunChange(ctx context.Context, f Flow, in ChangeFollowPlanRequest) (ChangeFollowPlanResult, error)

	// SetKeptArtists stores, among artistIDs, the ones the fan follows as the
	// artists to keep when the limit drops, under the lock on the fan's users
	// row that Sync also takes.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the fan has no FollowPlan or is on LiveHouse.
	//   - each step's own code.
	SetKeptArtists(ctx context.Context, userID string, artistIDs []string) error

	// OpenBillingPage returns a link to the payment provider's billing page
	// for the fan, leading back to the Plan screen.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the fan never started paying.
	//   - each step's own code.
	OpenBillingPage(ctx context.Context, userID string) (string, error)

	// StartSync starts [FollowPlanUseCase.RunSync] for the subscription a
	// notice of the payment provider names, once per notice.
	//
	// # Possible errors
	//
	//   - Unavailable: the workflow could not be started.
	StartSync(ctx context.Context, providerEventID, providerSubscriptionID string) error

	// StopRenewal makes the plan a payment was made for end with its period,
	// after its cardholder disputed the payment or the card issuer warned of
	// fraud: it starts [FollowPlanUseCase.RunChange] to LiveHouse, once per
	// dispute or warning, and logs the line an alert tells an admin by. It does
	// not end the plan at once, which would remove follows for good on a warning
	// that can be wrong. A payment of no plan changes nothing.
	//
	// # Possible errors
	//
	//   - Unavailable: the payment provider cannot be reached, or the workflow
	//     could not be started.
	StopRenewal(ctx context.Context, in StopRenewalRequest) error

	// RunSync is the Sync workflow ([WorkflowSyncFollowPlan]). It brings the
	// FollowPlan of the fan the subscription names in line with the
	// subscription's current state at the payment provider: its step reads the
	// subscription, then stores the FollowPlan and removes the follows beyond a
	// lower limit, in one transaction under the lock on the fan's users row.
	// When the fan no longer exists, it ends every subscription of the customer
	// instead, one still waiting for its first payment or lapsed unpaid
	// included. A subscription that is not a follow plan's changes nothing.
	//
	// The changes and Syncs of one subscription run one after the other
	// ([InOrderOf]), so the state stored last is the latest.
	//
	// # Possible errors
	//
	//   - each step's own code; Unavailable is tried again until the workflow's
	//     deadline.
	RunSync(ctx context.Context, f Flow, in SyncFollowPlanRequest) (struct{}, error)
}

const (
	// WorkflowStartFollowPlan starts paying for a tier.
	WorkflowStartFollowPlan = "start-follow-plan"
	// WorkflowChangeFollowPlan changes the tier of a paid subscription.
	WorkflowChangeFollowPlan = "change-follow-plan"
	// WorkflowSyncFollowPlan brings a FollowPlan in line with its
	// subscription.
	WorkflowSyncFollowPlan = "sync-follow-plan"

	// followPlanWorkflowTimeout is how long one of them is tried, the payment
	// provider being down, before an admin is told.
	followPlanWorkflowTimeout = 24 * time.Hour
)

// StartFollowPlanRequest is the input of [FollowPlanUseCase.RunStart].
type StartFollowPlanRequest struct {
	// UserID is the fan who subscribes.
	UserID string `json:"user_id"`
	// Tier is the paid tier to start.
	Tier entity.FollowPlanTier `json:"tier"`
}

// StartFollowPlanResult is the outcome of [FollowPlanUseCase.RunStart].
type StartFollowPlanResult struct {
	// ProviderSubscriptionID is the subscription that waits for its first
	// payment; empty when Refusal is set.
	ProviderSubscriptionID string `json:"provider_subscription_id,omitempty"`
	// Refusal is why no subscription can be paid; nil when one can.
	Refusal *Refusal `json:"refusal,omitempty"`
}

// ChangeFollowPlanRequest is the input of [FollowPlanUseCase.RunChange]. The
// tags pin the recorded names, which a resumed run reads.
type ChangeFollowPlanRequest struct {
	// ChangeID names the change, for its charge and its Sync.
	ChangeID string `json:"change_id"`
	// UserID is the paying fan; empty when a dispute asked for the change, which
	// names only the payment.
	UserID string `json:"user_id"`
	// ProviderSubscriptionID is the subscription to change.
	ProviderSubscriptionID string `json:"provider_subscription_id"`
	// Tier is the tier to move to.
	Tier entity.FollowPlanTier `json:"tier"`
	// QuoteTime is the time of the quote the fan confirmed; nil for none.
	QuoteTime *time.Time `json:"quote_time,omitempty"`
}

// StopRenewalRequest is the input of [FollowPlanUseCase.StopRenewal].
type StopRenewalRequest struct {
	// ProviderPaymentID is the payment disputed or warned about.
	ProviderPaymentID string
	// CauseID is the payment provider's id of the dispute or the warning.
	CauseID string
	// FraudWarning is true for a warning of the card issuer, false for a
	// dispute.
	FraudWarning bool
}

// ChangeFollowPlanResult is the outcome of [FollowPlanUseCase.RunChange].
type ChangeFollowPlanResult struct {
	// Refusal is why the tier was not changed; nil when it was.
	Refusal *Refusal `json:"refusal,omitempty"`
}

// SyncFollowPlanRequest is the input of [FollowPlanUseCase.RunSync].
type SyncFollowPlanRequest struct {
	// ProviderSubscriptionID is the subscription to sync.
	ProviderSubscriptionID string `json:"provider_subscription_id"`
}

// syncFollowPlanWorkflowID names the Sync that cause asks for: a notice of the
// payment provider, or a change of tier.
func syncFollowPlanWorkflowID(cause string) string { return WorkflowSyncFollowPlan + ":" + cause }

// FollowPlanDeps are the dependencies of [NewFollowPlanUseCase].
type FollowPlanDeps struct {
	Plans         entity.FollowPlanRepository
	Subscriptions entity.FollowPlanSubscriptions
	Follows       entity.FollowRepository
	Users         entity.UserRepository
	Transactor    Transactor
	// Workflows starts the subscriptions, changes and Syncs; the worker,
	// which only runs them, leaves it nil.
	Workflows Workflows
	// ReturnURL is the Plan screen the billing page leads back to; the worker,
	// which opens no billing page, leaves it empty.
	ReturnURL string
	// SellsPaid is whether Subscribe may start a paid tier.
	SellsPaid bool
	// Now is the clock that times a quote.
	Now    func() time.Time
	Logger *logging.Logger
}

type followPlanUseCase struct {
	plans         entity.FollowPlanRepository
	subscriptions entity.FollowPlanSubscriptions
	follows       entity.FollowRepository
	users         entity.UserRepository
	transactor    Transactor
	workflows     Workflows
	returnURL     string
	sellsPaid     bool
	now           func() time.Time
	logger        *logging.Logger
}

var _ FollowPlanUseCase = (*followPlanUseCase)(nil)

// NewFollowPlanUseCase creates the FollowPlan usecase.
func NewFollowPlanUseCase(d FollowPlanDeps) FollowPlanUseCase {
	return &followPlanUseCase{
		plans:         d.Plans,
		subscriptions: d.Subscriptions,
		follows:       d.Follows,
		users:         d.Users,
		transactor:    d.Transactor,
		workflows:     d.Workflows,
		returnURL:     d.ReturnURL,
		sellsPaid:     d.SellsPaid,
		now:           d.Now,
		logger:        d.Logger,
	}
}

// storedOrNew returns the fan's FollowPlan and whether it is stored; a fan
// with none gets a new one.
func (uc *followPlanUseCase) storedOrNew(ctx context.Context, userID string) (*entity.FollowPlan, bool, error) {
	plan, err := uc.plans.GetByUserID(ctx, userID)
	if errors.Is(err, apperr.ErrNotFound) {
		return entity.NewFollowPlan(userID), false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return plan, true, nil
}

// paidPlan returns the fan's stored FollowPlan, failing with
// FailedPrecondition when there is none, or it is on LiveHouse or has no
// subscription.
func (uc *followPlanUseCase) paidPlan(ctx context.Context, userID string) (*entity.FollowPlan, error) {
	plan, stored, err := uc.storedOrNew(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !stored || !plan.Tier.IsPaid() {
		return nil, apperr.New(codes.FailedPrecondition, "the fan does not pay for a follow plan", slog.String("user_id", userID))
	}
	if plan.ProviderSubscriptionID == nil {
		return nil, apperr.New(codes.FailedPrecondition, "the follow plan has no subscription", slog.String("user_id", userID))
	}
	return plan, nil
}

// Get implements FollowPlanUseCase.
func (uc *followPlanUseCase) Get(ctx context.Context, userID string) (*entity.FollowPlan, error) {
	plan, _, err := uc.storedOrNew(ctx, userID)
	return plan, err
}

// Subscribe implements FollowPlanUseCase.
func (uc *followPlanUseCase) Subscribe(ctx context.Context, userID string, tier entity.FollowPlanTier) (string, error) {
	attrs := []slog.Attr{slog.String("user_id", userID), slog.String("tier", string(tier))}
	if !tier.IsPaid() {
		return "", apperr.New(codes.InvalidArgument, "only a paid tier can be subscribed to", attrs...)
	}
	if !uc.sellsPaid {
		return "", apperr.New(codes.FailedPrecondition, "paid follow plans are not on sale", attrs...)
	}
	// The payment provider writes to the fan's email about payments. A
	// verified email stays verified, so the workflow need not check again.
	fan, err := uc.users.Get(ctx, userID)
	if err != nil {
		return "", err
	}
	if err := fan.CheckEmailVerified(); err != nil {
		return "", err
	}
	// RunStart reads the plan again; this read refuses a paying fan without a
	// run.
	if _, err := uc.unpaidPlan(ctx, userID); err != nil {
		return "", err
	}

	// An id per request: a repeated Subscribe goes on with the subscription
	// that waits, which the payment provider finds.
	id := WorkflowStartFollowPlan + ":" + entity.NewID()
	if err := uc.workflows.Start(ctx, WorkflowStartFollowPlan, id, StartFollowPlanRequest{UserID: userID, Tier: tier},
		InOrderOf(userID), WithTimeout(followPlanWorkflowTimeout)); err != nil {
		return "", err
	}
	started, err := awaitForCaller[StartFollowPlanResult](ctx, uc.workflows, id, "the follow plan is still being started")
	if err != nil {
		return "", err
	}
	if err := started.Refusal.err(attrs...); err != nil {
		return "", err
	}
	sub, err := uc.subscriptions.GetSubscription(ctx, started.ProviderSubscriptionID)
	if err != nil {
		return "", err
	}
	if sub.PaymentConfirmationSecret == "" {
		// Paid or lapsed since the run started it.
		return "", apperr.New(codes.FailedPrecondition, "the subscription no longer waits for a payment",
			append(attrs, slog.String("provider_subscription_id", sub.ProviderSubscriptionID))...)
	}
	return sub.PaymentConfirmationSecret, nil
}

// RunStart implements FollowPlanUseCase. The call to the payment provider, the
// store of the customer id and the email are steps of their own, so a run that
// is resumed goes on with the customer it already has.
func (uc *followPlanUseCase) RunStart(ctx context.Context, f Flow, in StartFollowPlanRequest) (StartFollowPlanResult, error) {
	started, err := Step(ctx, f, "start", func(ctx context.Context) (startedFollowPlan, error) {
		started, err := uc.startSubscription(ctx, in)
		started.Refusal, err = startRefusal(err)
		return started, err
	}, WithMaxTries(1))
	if err != nil || started.Refusal != nil {
		return StartFollowPlanResult{Refusal: started.Refusal}, err
	}
	if started.NewCustomer {
		refusal, err := Step(ctx, f, "store-customer", func(ctx context.Context) (*Refusal, error) {
			return startRefusal(uc.storeCustomer(ctx, in.UserID, started.ProviderCustomerID))
		}, WithMaxTries(1))
		if err != nil || refusal != nil {
			return StartFollowPlanResult{Refusal: refusal}, err
		}
	}
	// Only now is the customer id stored for certain. An address on a customer
	// that no FollowPlan names would stay at the payment provider after the
	// fan's account is deleted.
	refusal, err := Step(ctx, f, "set-customer-email", func(ctx context.Context) (*Refusal, error) {
		return startRefusal(uc.setNewCustomerEmail(ctx, in.UserID, started.ProviderCustomerID))
	}, WithMaxTries(1))
	if err != nil || refusal != nil {
		return StartFollowPlanResult{Refusal: refusal}, err
	}
	uc.logger.Info(ctx, "follow plan subscription started",
		slog.String("user_id", in.UserID), slog.String("tier", string(in.Tier)),
		slog.String("provider_subscription_id", started.ProviderSubscriptionID))
	return StartFollowPlanResult{ProviderSubscriptionID: started.ProviderSubscriptionID}, nil
}

// startedFollowPlan is what the step "start" of RunStart did, as it is
// recorded. It has no field for the payment secret.
type startedFollowPlan struct {
	ProviderCustomerID     string `json:"provider_customer_id,omitempty"`
	ProviderSubscriptionID string `json:"provider_subscription_id,omitempty"`
	// NewCustomer is true when the FollowPlan had no customer id, which is then
	// still to be stored.
	NewCustomer bool     `json:"new_customer,omitempty"`
	Refusal     *Refusal `json:"refusal,omitempty"`
}

// startRefusal turns an expected failure of a step of RunStart into its
// refusal, so the caller gets its code and no admin is told; any other error,
// and nil, are returned as they are.
func startRefusal(err error) (*Refusal, error) {
	if errors.Is(err, apperr.ErrFailedPrecondition) || errors.Is(err, apperr.ErrNotFound) ||
		errors.Is(err, apperr.ErrUnavailable) || errors.Is(err, apperr.ErrDeadlineExceeded) {
		return newRefusal(err), nil
	}
	return nil, err
}

// startSubscription makes a subscription of in.Tier wait for the fan's first
// payment.
func (uc *followPlanUseCase) startSubscription(ctx context.Context, in StartFollowPlanRequest) (startedFollowPlan, error) {
	// The run can have waited behind the removal of the fan's account, which
	// leaves nothing to start.
	if _, err := uc.users.Get(ctx, in.UserID); err != nil {
		return startedFollowPlan{}, err
	}
	// The plan can have become active while this run waited for its turn.
	plan, err := uc.unpaidPlan(ctx, in.UserID)
	if err != nil {
		return startedFollowPlan{}, err
	}
	started, err := uc.subscriptions.StartSubscription(ctx, in.UserID, in.Tier, plan.ProviderCustomerID)
	if err != nil {
		return startedFollowPlan{}, err
	}
	return startedFollowPlan{
		ProviderCustomerID:     started.ProviderCustomerID,
		ProviderSubscriptionID: started.ProviderSubscriptionID,
		NewCustomer:            plan.ProviderCustomerID == nil,
	}, nil
}

// setNewCustomerEmail gives the fan's current email to the customer record of
// the subscription RunStart started.
func (uc *followPlanUseCase) setNewCustomerEmail(ctx context.Context, userID, providerCustomerID string) error {
	fan, err := uc.users.Get(ctx, userID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, customerEmailTimeout)
	defer cancel()
	return uc.subscriptions.SetCustomerEmail(ctx, providerCustomerID, fan.Email)
}

// unpaidPlan returns the fan's FollowPlan, failing with FailedPrecondition
// when the fan pays for it.
func (uc *followPlanUseCase) unpaidPlan(ctx context.Context, userID string) (*entity.FollowPlan, error) {
	plan, _, err := uc.storedOrNew(ctx, userID)
	if err != nil {
		return nil, err
	}
	if plan.Tier.IsPaid() {
		return nil, apperr.New(codes.FailedPrecondition, "the fan already pays for a follow plan; change tier instead",
			slog.String("user_id", userID))
	}
	return plan, nil
}

// storeCustomer stores the provider customer id on the fan's FollowPlan, under
// the fan's lock. It reads the plan again, so a change made while the payment
// provider answered is kept.
func (uc *followPlanUseCase) storeCustomer(ctx context.Context, userID, providerCustomerID string) error {
	return uc.transactor.LockUser(ctx, entity.UserID(userID), func(ctx context.Context) error {
		plan, _, err := uc.storedOrNew(ctx, userID)
		if err != nil {
			return err
		}
		if plan.ProviderCustomerID != nil {
			return nil
		}
		plan.ProviderCustomerID = &providerCustomerID
		return uc.plans.Upsert(ctx, plan)
	})
}

// quoteLifetime is how long the time of a quote may be used to charge an
// upgrade. The time decides the amount, and it comes back from the fan's app,
// so it is accepted only from the recent past: a time near the end of the
// period would make the upgrade almost free.
const quoteLifetime = time.Hour

// paidSubscription reads the subscription at the payment provider,
// failing unless it is one that has been paid and not ended.
func (uc *followPlanUseCase) paidSubscription(ctx context.Context, userID, providerSubscriptionID string) (*entity.FollowPlanSubscription, error) {
	attrs := []slog.Attr{slog.String("user_id", userID), slog.String("provider_subscription_id", providerSubscriptionID)}
	sub, err := uc.subscriptions.GetSubscription(ctx, providerSubscriptionID)
	if err != nil {
		return nil, err
	}
	switch sub.State {
	case entity.FollowPlanSubscriptionActive, entity.FollowPlanSubscriptionPaymentFailed:
		return sub, nil
	case entity.FollowPlanSubscriptionEnded:
		return nil, apperr.New(codes.NotFound, "the follow plan subscription has ended", attrs...)
	default:
		return nil, apperr.New(codes.FailedPrecondition, "the follow plan subscription is not paid yet", attrs...)
	}
}

// PreviewTier implements FollowPlanUseCase.
func (uc *followPlanUseCase) PreviewTier(ctx context.Context, userID string, tier entity.FollowPlanTier) (*entity.FollowPlanQuote, error) {
	plan, err := uc.paidPlan(ctx, userID)
	if err != nil {
		return nil, err
	}
	sub, err := uc.paidSubscription(ctx, userID, *plan.ProviderSubscriptionID)
	if err != nil {
		return nil, err
	}
	if !sub.Tier.IsSmallerThan(tier) {
		return nil, apperr.New(codes.FailedPrecondition, "only a move to a bigger tier is charged",
			slog.String("user_id", userID), slog.String("tier", string(tier)))
	}
	// The payment provider prorates to the second.
	return uc.subscriptions.PreviewSubscriptionChange(ctx, sub.ProviderSubscriptionID, tier, uc.now().Truncate(time.Second))
}

// SetTier implements FollowPlanUseCase.
func (uc *followPlanUseCase) SetTier(ctx context.Context, userID string, tier entity.FollowPlanTier, quoteTime *time.Time) (*entity.FollowPlan, string, error) {
	plan, err := uc.paidPlan(ctx, userID)
	if err != nil {
		return nil, "", err
	}
	subscriptionID, changeID := *plan.ProviderSubscriptionID, entity.NewID()
	attrs := []slog.Attr{slog.String("user_id", userID), slog.String("provider_subscription_id", subscriptionID)}

	// An id per request: the fan may ask for the same tier again later.
	id := WorkflowChangeFollowPlan + ":" + changeID
	if err := uc.workflows.Start(ctx, WorkflowChangeFollowPlan, id, ChangeFollowPlanRequest{
		ChangeID: changeID, UserID: userID, ProviderSubscriptionID: subscriptionID, Tier: tier, QuoteTime: quoteTime,
	}, InOrderOf(subscriptionID), WithTimeout(followPlanWorkflowTimeout)); err != nil {
		return nil, "", err
	}
	const stillRunning = "the change of tier is still being completed"
	waitStart := uc.now()
	changed, err := awaitForCaller[ChangeFollowPlanResult](ctx, uc.workflows, id, stillRunning)
	if err != nil {
		return nil, "", err
	}
	if err := changed.Refusal.err(attrs...); err != nil {
		return nil, "", err
	}

	left := max(callerWait-uc.now().Sub(waitStart), time.Millisecond)
	_, err = awaitWithin[struct{}](ctx, uc.workflows, syncFollowPlanWorkflowID(changeID), left, stillRunning)
	if errors.Is(err, ErrWorkflowFailed) {
		uc.logger.Warn(ctx, "follow plan sync after a tier change failed", append(attrs, slog.Any("error", err))...)
	} else if err != nil {
		return nil, "", err
	}
	current, err := uc.Get(ctx, userID)
	if err != nil {
		// Still a success: go on with the plan read before the change.
		current = plan
	}
	if !current.Tier.IsSmallerThan(tier) {
		return current, "", nil
	}
	// An upgrade the plan does not show: the saved card did not pay it, or it
	// did and Sync has not stored it. Only the payment provider knows, and the
	// secret is read here and not returned by the workflow, whose result is
	// stored.
	sub, err := uc.subscriptions.GetSubscription(ctx, subscriptionID)
	if err != nil {
		return nil, "", err
	}
	return current, sub.PaymentConfirmationSecret, nil
}

// RunChange implements FollowPlanUseCase.
func (uc *followPlanUseCase) RunChange(ctx context.Context, f Flow, in ChangeFollowPlanRequest) (ChangeFollowPlanResult, error) {
	refusal, err := Step(ctx, f, "change", func(ctx context.Context) (*Refusal, error) {
		err := uc.change(ctx, in)
		if errors.Is(err, apperr.ErrFailedPrecondition) || errors.Is(err, apperr.ErrNotFound) || errors.Is(err, apperr.ErrAborted) {
			return newRefusal(err), nil
		}
		return nil, err
	})
	if err != nil || refusal != nil {
		return ChangeFollowPlanResult{Refusal: refusal}, err
	}
	// A run of its own, so a Sync that fails is not taken for a change that
	// was not made.
	return ChangeFollowPlanResult{}, f.Start(context.WithoutCancel(ctx), WorkflowSyncFollowPlan, syncFollowPlanWorkflowID(in.ChangeID),
		SyncFollowPlanRequest{ProviderSubscriptionID: in.ProviderSubscriptionID},
		InOrderOf(in.ProviderSubscriptionID), WithTimeout(followPlanWorkflowTimeout))
}

// change moves the subscription to the requested tier from the one the payment
// provider holds: the change before this one may not be in the FollowPlan yet,
// and a repeat of this one must find its own.
func (uc *followPlanUseCase) change(ctx context.Context, in ChangeFollowPlanRequest) error {
	sub, err := uc.paidSubscription(ctx, in.UserID, in.ProviderSubscriptionID)
	if err != nil {
		return err
	}
	var chargeAsOf *time.Time
	if in.QuoteTime != nil && sub.Tier.IsSmallerThan(in.Tier) {
		if age := uc.now().Sub(*in.QuoteTime); age < 0 || age > quoteLifetime {
			return apperr.New(codes.Aborted, "the quote can no longer be used; ask for a new one",
				slog.String("user_id", in.UserID), slog.Time("quote_time", *in.QuoteTime))
		}
		chargeAsOf = in.QuoteTime
	}
	return uc.subscriptions.ChangeSubscription(ctx, in.ChangeID, sub.ProviderSubscriptionID, sub.Tier, in.Tier, chargeAsOf)
}

// SetKeptArtists implements FollowPlanUseCase. It checks the plan and stores
// the picks under the fan's lock, which Sync also holds, so picks never land
// on a plan Sync has just ended and Sync never removes follows by picks it
// did not read.
func (uc *followPlanUseCase) SetKeptArtists(ctx context.Context, userID string, artistIDs []string) error {
	return uc.transactor.LockUser(ctx, entity.UserID(userID), func(ctx context.Context) error {
		if _, err := uc.paidPlan(ctx, userID); err != nil {
			return err
		}
		followed, err := uc.follows.ListByUser(ctx, userID)
		if err != nil {
			return err
		}
		following := make(map[string]bool, len(followed))
		for _, f := range followed {
			following[f.Artist.ID] = true
		}
		kept := make([]string, 0, len(artistIDs))
		seen := make(map[string]bool, len(artistIDs))
		for _, id := range artistIDs {
			if following[id] && !seen[id] {
				kept = append(kept, id)
				seen[id] = true
			}
		}
		return uc.plans.SetKeptArtists(ctx, userID, kept)
	})
}

// OpenBillingPage implements FollowPlanUseCase.
func (uc *followPlanUseCase) OpenBillingPage(ctx context.Context, userID string) (string, error) {
	plan, stored, err := uc.storedOrNew(ctx, userID)
	if err != nil {
		return "", err
	}
	if !stored || !plan.BillingPageAvailable() {
		return "", apperr.New(codes.FailedPrecondition, "the fan never started paying", slog.String("user_id", userID))
	}
	return uc.subscriptions.CreateBillingPageLink(ctx, *plan.ProviderCustomerID, uc.returnURL)
}

// StartSync implements FollowPlanUseCase.
func (uc *followPlanUseCase) StartSync(ctx context.Context, providerEventID, providerSubscriptionID string) error {
	return uc.workflows.Start(ctx, WorkflowSyncFollowPlan, syncFollowPlanWorkflowID(providerEventID),
		SyncFollowPlanRequest{ProviderSubscriptionID: providerSubscriptionID},
		InOrderOf(providerSubscriptionID), WithTimeout(followPlanWorkflowTimeout))
}

// StopRenewal implements FollowPlanUseCase.
func (uc *followPlanUseCase) StopRenewal(ctx context.Context, in StopRenewalRequest) error {
	attrs := []slog.Attr{
		slog.String("provider_payment_id", in.ProviderPaymentID),
		slog.String("cause_id", in.CauseID),
		slog.Bool("fraud_warning", in.FraudWarning),
	}
	subscriptionID, err := uc.subscriptions.GetSubscriptionIDByPayment(ctx, in.ProviderPaymentID)
	if errors.Is(err, apperr.ErrNotFound) {
		uc.logger.Warn(ctx, "a payment of no follow plan was disputed or warned about; manual review required", attrs...)
		return nil
	}
	if err != nil {
		return err
	}
	// The dispute or warning names the change, so that a notice delivered again
	// starts nothing new, not even after the fan chose to continue the plan.
	if err := uc.workflows.Start(ctx, WorkflowChangeFollowPlan, WorkflowChangeFollowPlan+":"+in.CauseID, ChangeFollowPlanRequest{
		ChangeID: in.CauseID, ProviderSubscriptionID: subscriptionID, Tier: entity.FollowPlanTierLiveHouse,
	}, InOrderOf(subscriptionID), WithTimeout(followPlanWorkflowTimeout)); err != nil {
		return err
	}
	// The log line the "Plan Payment Disputed" alert matches; keep its message
	// and keys.
	uc.logger.Warn(ctx, "plan payment disputed", append(attrs, slog.String("provider_subscription_id", subscriptionID))...)
	return nil
}

// storedFollowPlan is what the step "sync" of RunSync did, as it is recorded.
type storedFollowPlan struct {
	// UserID is the fan the subscription names; empty when it is not a follow
	// plan's or its first payment has not completed, and nothing was stored.
	UserID string `json:"user_id,omitempty"`
	// ProviderCustomerID is the fan's customer at the payment provider.
	ProviderCustomerID string `json:"provider_customer_id,omitempty"`
	// FanGone is true when the fan no longer exists; nothing was stored.
	FanGone bool `json:"fan_gone,omitempty"`
	// PaidSubscriptionID is the other subscription the fan already pays for
	// while this one is paid too; nothing was stored.
	PaidSubscriptionID string `json:"paid_subscription_id,omitempty"`
	// RemovedFollows is how many follows the lower limit removed.
	RemovedFollows int `json:"removed_follows,omitempty"`
}

// RunSync implements FollowPlanUseCase.
func (uc *followPlanUseCase) RunSync(ctx context.Context, f Flow, in SyncFollowPlanRequest) (struct{}, error) {
	done := struct{}{}
	// The state read and its store are one step, which a run that an admin
	// resumes days later makes again: a state recorded on its own would then
	// overwrite the newer one. Both are safe to repeat.
	stored, err := Step(ctx, f, "sync", func(ctx context.Context) (storedFollowPlan, error) {
		return uc.syncSubscription(ctx, in.ProviderSubscriptionID)
	})
	attrs := []slog.Attr{slog.String("user_id", stored.UserID), slog.String("provider_subscription_id", in.ProviderSubscriptionID)}
	switch {
	case err != nil:
		return done, err
	case stored.FanGone:
		// A payment made around the deletion must never renew.
		uc.logger.Info(ctx, "follow plan subscription of a deleted fan; ending the customer's subscriptions", attrs...)
		return Step(ctx, f, "end", func(ctx context.Context) (struct{}, error) {
			return struct{}{}, uc.subscriptions.EndSubscriptions(ctx, stored.ProviderCustomerID)
		})
	case stored.PaidSubscriptionID != "":
		uc.logger.Error(ctx, "a second paid follow plan subscription for one fan; cancel and refund it by hand", nil,
			append(attrs, slog.String("stored_provider_subscription_id", stored.PaidSubscriptionID))...)
	case stored.RemovedFollows > 0:
		uc.logger.Info(ctx, "follows removed under a lower follow limit", append(attrs, slog.Int("removed", stored.RemovedFollows))...)
	}
	return done, nil
}

// syncSubscription reads the subscription at the payment provider and stores
// it. It reads outside the fan's lock: only the Syncs and changes of this
// subscription could make the state old meanwhile, and they run before or
// after this one.
func (uc *followPlanUseCase) syncSubscription(ctx context.Context, providerSubscriptionID string) (storedFollowPlan, error) {
	sub, err := uc.subscriptions.GetSubscription(ctx, providerSubscriptionID)
	if errors.Is(err, apperr.ErrNotFound) {
		return storedFollowPlan{}, nil // not a follow plan's subscription
	}
	if err != nil {
		return storedFollowPlan{}, err
	}
	var stored storedFollowPlan
	if sub.State == entity.FollowPlanSubscriptionPending {
		// Nothing to store yet. A fan who deleted the account while subscribing
		// may have left the customer's email address behind.
		_, err = uc.users.Get(ctx, sub.UserID)
		if !errors.Is(err, apperr.ErrNotFound) {
			return storedFollowPlan{}, err
		}
		stored, err = storedFollowPlan{FanGone: true}, nil
	} else {
		stored, err = uc.storeSubscription(ctx, sub)
	}
	stored.UserID, stored.ProviderCustomerID = sub.UserID, sub.ProviderCustomerID
	return stored, err
}

// storeSubscription stores sub on the FollowPlan of its fan under the fan's
// lock, or reports that the fan is gone.
func (uc *followPlanUseCase) storeSubscription(ctx context.Context, sub *entity.FollowPlanSubscription) (storedFollowPlan, error) {
	var stored storedFollowPlan
	_, err := uc.users.Get(ctx, sub.UserID)
	if err == nil {
		err = uc.transactor.LockUser(ctx, entity.UserID(sub.UserID), func(ctx context.Context) error {
			var err error
			stored, err = uc.applySubscription(ctx, sub)
			return err
		})
	}
	if errors.Is(err, apperr.ErrNotFound) {
		// Gone before the read, or between it and the lock.
		if _, getErr := uc.users.Get(ctx, sub.UserID); errors.Is(getErr, apperr.ErrNotFound) {
			return storedFollowPlan{FanGone: true}, nil
		}
	}
	return stored, err
}

// applySubscription stores sub on the fan's FollowPlan and, when the limit
// drops, removes the Follows not kept. It runs under the fan's lock.
func (uc *followPlanUseCase) applySubscription(ctx context.Context, sub *entity.FollowPlanSubscription) (storedFollowPlan, error) {
	var done storedFollowPlan
	stored, isStored, err := uc.storedOrNew(ctx, sub.UserID)
	if err != nil {
		return done, err
	}
	if stored.ProviderSubscriptionID != nil && *stored.ProviderSubscriptionID != sub.ProviderSubscriptionID && stored.Tier.IsPaid() {
		if sub.State != entity.FollowPlanSubscriptionEnded {
			done.PaidSubscriptionID = *stored.ProviderSubscriptionID
		}
		return done, nil
	}
	next := followPlanFrom(sub)
	if next.Tier.FollowLimit() < stored.Tier.FollowLimit() {
		if done.RemovedFollows, err = uc.removeFollowsNotKept(ctx, stored, next.Tier.FollowLimit()); err != nil {
			return done, err
		}
		if isStored {
			if err := uc.plans.SetKeptArtists(ctx, sub.UserID, nil); err != nil {
				return done, err
			}
		}
	}
	return done, uc.plans.Upsert(ctx, next)
}

// removeFollowsNotKept unfollows the fan's Follows that the keep rule does not
// keep under limit, and returns how many.
func (uc *followPlanUseCase) removeFollowsNotKept(ctx context.Context, stored *entity.FollowPlan, limit int) (int, error) {
	followed, err := uc.follows.ListByUser(ctx, stored.UserID)
	if err != nil {
		return 0, err
	}
	_, removed := entity.KeptFollows(followed, stored.KeptArtistIDs, limit)
	for _, f := range removed {
		if err := uc.follows.Unfollow(ctx, stored.UserID, f.Artist.ID); err != nil {
			return 0, err
		}
	}
	return len(removed), nil
}

// followPlanFrom maps a subscription that is not Pending to the FollowPlan to
// store; the kept artist ids are left to the store.
func followPlanFrom(sub *entity.FollowPlanSubscription) *entity.FollowPlan {
	customerID := sub.ProviderCustomerID
	plan := &entity.FollowPlan{UserID: sub.UserID, ProviderCustomerID: &customerID}
	switch sub.State {
	case entity.FollowPlanSubscriptionEnded:
		plan.Tier = entity.FollowPlanTierLiveHouse
		plan.Status = entity.FollowPlanStatusActive
	default:
		subscriptionID := sub.ProviderSubscriptionID
		plan.Tier = sub.Tier
		plan.Status = entity.FollowPlanStatusActive
		if sub.State == entity.FollowPlanSubscriptionPaymentFailed {
			plan.Status = entity.FollowPlanStatusPaymentFailed
		}
		plan.NextTier = sub.NextTier
		plan.PeriodEndTime = sub.PeriodEndTime
		plan.ProviderSubscriptionID = &subscriptionID
	}
	return plan
}
