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
	// payment confirmation secret, under the lock on the fan's users row.
	// When the fan had no provider customer id, the FollowPlan is stored at
	// LiveHouse with the new one before Subscribe answers. The tier changes
	// only when Sync sees the payment.
	//
	// # Possible errors
	//
	//   - InvalidArgument: tier is not Hall or Arena.
	//   - FailedPrecondition: paid tiers are not on sale, the fan already pays
	//     for Hall or Arena, or paid and the payment provider's notice has not
	//     arrived yet.
	//   - each step's own code (Unavailable when the payment provider cannot
	//     be reached).
	Subscribe(ctx context.Context, userID string, tier entity.FollowPlanTier) (string, error)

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

	// SetTier moves a paying fan's subscription to tier under the lock on the
	// fan's users row, from the tier the payment provider holds, runs Sync for
	// it, and returns the stored FollowPlan. A failure after the change (ending
	// the lock's transaction, or Sync) is logged and not returned, because the
	// change was made and the payment provider's notice runs Sync again.
	// quoteTime, the time of the quote the fan confirmed, makes an upgrade
	// charge what was quoted; it is ignored for any other change.
	//
	// # Possible errors
	//
	//   - Aborted: quoteTime of an upgrade is in the future, more than an hour
	//     old, or before the current period began; nothing changes.
	//   - FailedPrecondition: the fan has no FollowPlan or is on LiveHouse, the
	//     subscription's first payment has not completed, or the charge for a
	//     bigger tier was declined or needs confirming.
	//   - each step's own code (NotFound for an ended subscription,
	//     Unavailable).
	SetTier(ctx context.Context, userID string, tier entity.FollowPlanTier, quoteTime *time.Time) (*entity.FollowPlan, error)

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

	// Sync brings the FollowPlan of the fan the subscription names in line
	// with the subscription's current state at the payment provider, and
	// removes the follows beyond a lower limit, all in one transaction under
	// the lock on the fan's users row. When the fan no longer exists, it ends
	// every subscription of the customer instead.
	//
	// # Possible errors
	//
	//   - each step's own code, so the notice is delivered again.
	Sync(ctx context.Context, providerSubscriptionID string) error
}

type followPlanUseCase struct {
	plans         entity.FollowPlanRepository
	subscriptions entity.FollowPlanSubscriptions
	follows       entity.FollowRepository
	users         entity.UserRepository
	transactor    Transactor
	returnURL     string
	sellsPaid     bool
	now           func() time.Time
	logger        *logging.Logger
}

var _ FollowPlanUseCase = (*followPlanUseCase)(nil)

// NewFollowPlanUseCase creates the FollowPlan usecase. returnURL is the Plan
// screen the billing page leads back to; sellsPaid is whether Subscribe may
// start a paid tier; now is the clock that times a quote.
func NewFollowPlanUseCase(
	plans entity.FollowPlanRepository,
	subscriptions entity.FollowPlanSubscriptions,
	follows entity.FollowRepository,
	users entity.UserRepository,
	transactor Transactor,
	returnURL string,
	sellsPaid bool,
	now func() time.Time,
	logger *logging.Logger,
) FollowPlanUseCase {
	return &followPlanUseCase{
		plans:         plans,
		subscriptions: subscriptions,
		follows:       follows,
		users:         users,
		transactor:    transactor,
		returnURL:     returnURL,
		sellsPaid:     sellsPaid,
		now:           now,
		logger:        logger,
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
// FailedPrecondition when there is none or it is on LiveHouse.
func (uc *followPlanUseCase) paidPlan(ctx context.Context, userID string) (*entity.FollowPlan, error) {
	plan, stored, err := uc.storedOrNew(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !stored || !plan.Tier.IsPaid() {
		return nil, apperr.New(codes.FailedPrecondition, "the fan does not pay for a follow plan", slog.String("user_id", userID))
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
	// The whole call runs under the fan's lock, so a second Subscribe of the
	// fan (a repeated tap) starts with the customer the first one stored, and
	// the payment provider, which sees that customer's subscriptions, refuses
	// a second payment.
	var started *entity.StartedFollowPlanSubscription
	err := uc.transactor.Run(ctx, LockUser(entity.UserID(userID)), func(ctx context.Context) error {
		plan, _, err := uc.storedOrNew(ctx, userID)
		if err != nil {
			return err
		}
		if plan.Tier.IsPaid() {
			return apperr.New(codes.FailedPrecondition, "the fan already pays for a follow plan; change tier instead", attrs...)
		}
		started, err = uc.subscriptions.StartSubscription(ctx, userID, tier, plan.ProviderCustomerID)
		if err != nil {
			return err
		}
		if plan.ProviderCustomerID != nil {
			return nil
		}
		plan.ProviderCustomerID = &started.ProviderCustomerID
		return uc.plans.Upsert(ctx, plan)
	})
	if err != nil {
		return "", err
	}
	uc.logger.Info(ctx, "follow plan subscription started", append(attrs,
		slog.String("provider_subscription_id", started.ProviderSubscriptionID))...)
	return started.PaymentConfirmationSecret, nil
}

// quoteLifetime is how long the time of a quote may be used to charge an
// upgrade. The time decides the amount, and it comes back from the fan's app,
// so it is accepted only from the recent past: a time near the end of the
// period would make the upgrade almost free.
const quoteLifetime = time.Hour

// paidSubscription reads the fan's subscription at the payment provider,
// failing unless it is one that has been paid and not ended.
func (uc *followPlanUseCase) paidSubscription(ctx context.Context, plan *entity.FollowPlan) (*entity.FollowPlanSubscription, error) {
	if plan.ProviderSubscriptionID == nil {
		return nil, apperr.New(codes.FailedPrecondition, "the follow plan has no subscription", slog.String("user_id", plan.UserID))
	}
	attrs := []slog.Attr{slog.String("user_id", plan.UserID), slog.String("provider_subscription_id", *plan.ProviderSubscriptionID)}
	sub, err := uc.subscriptions.GetSubscription(ctx, *plan.ProviderSubscriptionID)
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
	sub, err := uc.paidSubscription(ctx, plan)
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
func (uc *followPlanUseCase) SetTier(ctx context.Context, userID string, tier entity.FollowPlanTier, quoteTime *time.Time) (*entity.FollowPlan, error) {
	// The change runs under the fan's lock, so two changes of one
	// subscription never overlap at the payment provider (a change may take
	// two calls and put the first back when the second fails) and none
	// overlaps a Sync. The tier it changes from is the payment provider's,
	// read under the lock: a change that waited for the lock must start from
	// the previous change's result, which the stored plan may not hold yet.
	var plan *entity.FollowPlan
	var subscriptionID string
	changed := false
	err := uc.transactor.Run(ctx, LockUser(entity.UserID(userID)), func(ctx context.Context) error {
		var err error
		plan, err = uc.paidPlan(ctx, userID)
		if err != nil {
			return err
		}
		sub, err := uc.paidSubscription(ctx, plan)
		if err != nil {
			return err
		}
		subscriptionID = sub.ProviderSubscriptionID
		var chargeAsOf *time.Time
		if quoteTime != nil && sub.Tier.IsSmallerThan(tier) {
			if age := uc.now().Sub(*quoteTime); age < 0 || age > quoteLifetime {
				return apperr.New(codes.Aborted, "the quote can no longer be used; ask for a new one",
					slog.String("user_id", userID), slog.Time("quote_time", *quoteTime))
			}
			chargeAsOf = quoteTime
		}
		if err := uc.subscriptions.ChangeSubscription(ctx, subscriptionID, sub.Tier, tier, chargeAsOf); err != nil {
			return err
		}
		changed = true
		return nil
	})
	switch {
	case err != nil && !changed:
		return nil, err
	case err != nil:
		// The change was made at the payment provider; only ending the
		// transaction, which wrote nothing, failed.
		uc.logger.Warn(ctx, "follow plan lock release after a tier change failed",
			slog.String("user_id", userID), slog.String("provider_subscription_id", subscriptionID), slog.Any("error", err))
	}
	if err := uc.Sync(ctx, subscriptionID); err != nil {
		// The change was made; the payment provider's notice runs Sync again.
		uc.logger.Warn(ctx, "follow plan sync after a tier change failed",
			slog.String("user_id", userID), slog.String("provider_subscription_id", subscriptionID), slog.Any("error", err))
	}
	current, err := uc.Get(ctx, userID)
	if err != nil {
		// Still a success: return the plan read before the change.
		return plan, nil //nolint:nilerr // the change succeeded; the read only shows it
	}
	return current, nil
}

// SetKeptArtists implements FollowPlanUseCase. It checks the plan and stores
// the picks under the fan's lock, which Sync also holds, so picks never land
// on a plan Sync has just ended and Sync never removes follows by picks it
// did not read.
func (uc *followPlanUseCase) SetKeptArtists(ctx context.Context, userID string, artistIDs []string) error {
	return uc.transactor.Run(ctx, LockUser(entity.UserID(userID)), func(ctx context.Context) error {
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
	if !stored || plan.ProviderCustomerID == nil {
		return "", apperr.New(codes.FailedPrecondition, "the fan never started paying", slog.String("user_id", userID))
	}
	return uc.subscriptions.CreateBillingPageLink(ctx, *plan.ProviderCustomerID, uc.returnURL)
}

// Sync implements FollowPlanUseCase.
func (uc *followPlanUseCase) Sync(ctx context.Context, providerSubscriptionID string) error {
	sub, err := uc.subscriptions.GetSubscription(ctx, providerSubscriptionID)
	if err != nil {
		return err
	}
	if sub.State == entity.FollowPlanSubscriptionPending {
		return nil
	}
	if _, err := uc.users.Get(ctx, sub.UserID); err != nil {
		if errors.Is(err, apperr.ErrNotFound) {
			return uc.endForDeletedFan(ctx, sub)
		}
		return err
	}
	err = uc.transactor.Run(ctx, LockUser(entity.UserID(sub.UserID)), func(ctx context.Context) error {
		// Read again under the lock: the Sync that commits last stores the
		// payment provider's latest state.
		sub, err := uc.subscriptions.GetSubscription(ctx, providerSubscriptionID)
		if err != nil {
			return err
		}
		if sub.State == entity.FollowPlanSubscriptionPending {
			return nil
		}
		return uc.applySubscription(ctx, sub)
	})
	if errors.Is(err, apperr.ErrNotFound) {
		// The fan was deleted after the read above.
		if _, getErr := uc.users.Get(ctx, sub.UserID); errors.Is(getErr, apperr.ErrNotFound) {
			return uc.endForDeletedFan(ctx, sub)
		}
	}
	return err
}

// endForDeletedFan ends every subscription of the customer of a fan who no
// longer exists, so a payment made around the deletion never renews.
func (uc *followPlanUseCase) endForDeletedFan(ctx context.Context, sub *entity.FollowPlanSubscription) error {
	uc.logger.Info(ctx, "follow plan subscription of a deleted fan; ending the customer's subscriptions",
		slog.String("user_id", sub.UserID), slog.String("provider_subscription_id", sub.ProviderSubscriptionID))
	return uc.subscriptions.EndSubscriptions(ctx, sub.ProviderCustomerID)
}

// applySubscription stores sub on the fan's FollowPlan and, when the limit
// drops, removes the Follows not kept. It runs under the fan's lock.
func (uc *followPlanUseCase) applySubscription(ctx context.Context, sub *entity.FollowPlanSubscription) error {
	stored, isStored, err := uc.storedOrNew(ctx, sub.UserID)
	if err != nil {
		return err
	}
	if stored.ProviderSubscriptionID != nil && *stored.ProviderSubscriptionID != sub.ProviderSubscriptionID && stored.Tier.IsPaid() {
		if sub.State != entity.FollowPlanSubscriptionEnded {
			uc.logger.Error(ctx, "a second paid follow plan subscription for one fan; cancel and refund it by hand", nil,
				slog.String("user_id", sub.UserID),
				slog.String("stored_provider_subscription_id", *stored.ProviderSubscriptionID),
				slog.String("provider_subscription_id", sub.ProviderSubscriptionID))
		}
		return nil
	}
	next := followPlanFrom(sub)
	if next.Tier.FollowLimit() < stored.Tier.FollowLimit() {
		if err := uc.removeFollowsNotKept(ctx, stored, next.Tier.FollowLimit()); err != nil {
			return err
		}
		if isStored {
			if err := uc.plans.SetKeptArtists(ctx, sub.UserID, nil); err != nil {
				return err
			}
		}
	}
	return uc.plans.Upsert(ctx, next)
}

// removeFollowsNotKept unfollows the fan's Follows that the keep rule does not
// keep under limit.
func (uc *followPlanUseCase) removeFollowsNotKept(ctx context.Context, stored *entity.FollowPlan, limit int) error {
	followed, err := uc.follows.ListByUser(ctx, stored.UserID)
	if err != nil {
		return err
	}
	_, removed := entity.KeptFollows(followed, stored.KeptArtistIDs, limit)
	for _, f := range removed {
		if err := uc.follows.Unfollow(ctx, stored.UserID, f.Artist.ID); err != nil {
			return err
		}
	}
	if len(removed) > 0 {
		uc.logger.Info(ctx, "follows removed under a lower follow limit",
			slog.String("user_id", stored.UserID), slog.Int("removed", len(removed)), slog.Int("limit", limit))
	}
	return nil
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
