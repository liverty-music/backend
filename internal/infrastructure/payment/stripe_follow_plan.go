package payment

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	stripe "github.com/stripe/stripe-go/v87"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/api"
)

var _ entity.FollowPlanSubscriptions = (*StripeFollowPlanSubscriptions)(nil)

// FollowPlanPriceIDs are the payment provider's Prices of the paid follow plan
// tiers (STRIPE_FOLLOW_PLAN_HALL_PRICE_ID, STRIPE_FOLLOW_PLAN_ARENA_PRICE_ID).
type FollowPlanPriceIDs struct {
	// Hall is the Price of the Hall tier.
	Hall string
	// Arena is the Price of the Arena tier.
	Arena string
}

// byTier returns the Price ids keyed by tier.
func (p FollowPlanPriceIDs) byTier() map[entity.FollowPlanTier]string {
	return map[entity.FollowPlanTier]string{
		entity.FollowPlanTierHall:  p.Hall,
		entity.FollowPlanTierArena: p.Arena,
	}
}

// StripeFollowPlanSubscriptions implements [entity.FollowPlanSubscriptions]
// with Stripe Customers, Subscriptions, Subscription Schedules and Billing
// Portal sessions. A paid tier is a Subscription to the tier's monthly Price;
// a scheduled move to a smaller tier is a Subscription Schedule whose next
// phase has the smaller Price; a scheduled end is cancel_at_period_end.
type StripeFollowPlanSubscriptions struct {
	client                       *stripe.Client
	logger                       *logging.Logger
	priceByTier                  map[entity.FollowPlanTier]string
	tierByPrice                  map[string]entity.FollowPlanTier
	billingPortalConfigurationID string

	// pricesChecked turns true once both Prices were read and match the tier
	// table. Until then each charging call reads them itself, with its own
	// context; the reads are idempotent, so concurrent checks are harmless.
	pricesChecked atomic.Bool
}

// NewStripeFollowPlanSubscriptions creates the Stripe side of FollowPlan and
// checks the configured Prices against the tier table first: it fails when an
// id is missing, Stripe does not know a Price or refuses to show it to the key,
// or a Price's amount, currency,
// interval or tax behavior differs from [entity.FollowPlanTier.MonthlyPrice],
// so the charged amount always equals the shown price. The caller refuses to
// start on the error.
//
// When Stripe cannot be reached (a network failure, a rate limit or a 5xx),
// the check is only logged, so an outage of Stripe never keeps the API
// servers from starting; StartSubscription and ChangeSubscription then run
// the check before they charge anything, and fail until it passes.
func NewStripeFollowPlanSubscriptions(ctx context.Context, secretKey string, prices FollowPlanPriceIDs, billingPortalConfigurationID string, logger *logging.Logger) (*StripeFollowPlanSubscriptions, error) {
	return newStripeFollowPlanSubscriptions(ctx, secretKey, "", prices, billingPortalConfigurationID, logger)
}

func newStripeFollowPlanSubscriptions(ctx context.Context, secretKey, apiURL string, prices FollowPlanPriceIDs, billingPortalConfigurationID string, logger *logging.Logger) (*StripeFollowPlanSubscriptions, error) {
	if billingPortalConfigurationID == "" {
		return nil, errors.New("follow plan: the billing portal configuration id is missing")
	}
	s := &StripeFollowPlanSubscriptions{
		client:                       newStripeClient(secretKey, apiURL, logger),
		logger:                       logger,
		priceByTier:                  prices.byTier(),
		tierByPrice:                  map[string]entity.FollowPlanTier{},
		billingPortalConfigurationID: billingPortalConfigurationID,
	}
	for _, tier := range entity.PaidFollowPlanTiers {
		id := s.priceByTier[tier]
		if id == "" {
			return nil, fmt.Errorf("follow plan: the Price id of tier %s is missing", tier)
		}
		s.tierByPrice[id] = tier
	}
	if err := s.checkPrices(ctx); err != nil {
		if !errors.Is(err, errStripeUnreachable) {
			return nil, err
		}
		logger.Warn(ctx, "follow plan Prices not checked at startup: Stripe is unreachable; checked again before the first charge",
			slog.String("error", err.Error()))
	}
	return s, nil
}

// ensurePricesChecked runs the Price check unless it has passed, so no tier
// is charged or scheduled on a Price that differs from the tier table. It
// fails with Unavailable while Stripe cannot be reached and with Internal when
// a Price differs or Stripe refuses to show it to the key.
func (s *StripeFollowPlanSubscriptions) ensurePricesChecked(ctx context.Context) error {
	if s.pricesChecked.Load() {
		return nil
	}
	if err := s.checkPrices(ctx); err != nil {
		if errors.Is(err, errStripeUnreachable) {
			return apperr.Wrap(err, codes.Unavailable, "the follow plan Prices could not be checked")
		}
		s.logger.Error(ctx, "the follow plan Prices failed the check", err)
		return apperr.Wrap(err, codes.Internal, "the follow plan Prices failed the check")
	}
	return nil
}

// checkPrices checks both paid tiers' Prices and records the pass.
func (s *StripeFollowPlanSubscriptions) checkPrices(ctx context.Context) error {
	for _, tier := range entity.PaidFollowPlanTiers {
		if err := s.checkPrice(ctx, tier, s.priceByTier[tier]); err != nil {
			return err
		}
	}
	s.pricesChecked.Store(true)
	return nil
}

// errStripeUnreachable marks a Price check that Stripe did not answer.
var errStripeUnreachable = errors.New("stripe is unreachable")

// stripeUnreachable reports whether err is Stripe not answering: a network
// failure, a rate limit or a server error, as opposed to an answer about the
// request itself.
func stripeUnreachable(err error) bool {
	stripeErr, ok := errors.AsType[*stripe.Error](err)
	if !ok {
		return true
	}
	return stripeErr.HTTPStatusCode == http.StatusTooManyRequests || stripeErr.HTTPStatusCode >= http.StatusInternalServerError
}

// checkPrice fails unless the Price charges the tier's monthly price in JPY,
// monthly, tax included.
func (s *StripeFollowPlanSubscriptions) checkPrice(ctx context.Context, tier entity.FollowPlanTier, id string) error {
	price, err := s.client.V1Prices.Retrieve(ctx, id, &stripe.PriceRetrieveParams{})
	if err != nil {
		if stripeUnreachable(err) {
			return fmt.Errorf("follow plan: read the Price %s of tier %s: %w: %w", id, tier, errStripeUnreachable, err)
		}
		return fmt.Errorf("follow plan: read the Price %s of tier %s: %w", id, tier, err)
	}
	var problems []string
	if price.UnitAmount != tier.MonthlyPrice() {
		problems = append(problems, fmt.Sprintf("unit_amount %d, want %d", price.UnitAmount, tier.MonthlyPrice()))
	}
	if price.Currency != stripe.CurrencyJPY {
		problems = append(problems, fmt.Sprintf("currency %q, want jpy", price.Currency))
	}
	if price.Recurring == nil || price.Recurring.Interval != stripe.PriceRecurringIntervalMonth || price.Recurring.IntervalCount > 1 {
		problems = append(problems, "the interval is not one month")
	}
	if price.TaxBehavior != stripe.PriceTaxBehaviorInclusive {
		problems = append(problems, fmt.Sprintf("tax_behavior %q, want inclusive", price.TaxBehavior))
	}
	if len(problems) > 0 {
		return fmt.Errorf("follow plan: the Price %s of tier %s differs from the tier table: %v", id, tier, problems)
	}
	return nil
}

// Metadata key that names the fan on a Customer and a Subscription.
const followPlanMetadataUserID = "user_id"

// StartSubscription implements [entity.FollowPlanSubscriptions].
func (s *StripeFollowPlanSubscriptions) StartSubscription(ctx context.Context, userID string, tier entity.FollowPlanTier, providerCustomerID *string) (*entity.StartedFollowPlanSubscription, error) {
	priceID, ok := s.priceByTier[tier]
	if !ok {
		return nil, apperr.New(codes.InvalidArgument, "only a paid tier can be subscribed to", slog.String("tier", string(tier)))
	}
	if err := s.ensurePricesChecked(ctx); err != nil {
		return nil, err
	}
	attrs := []slog.Attr{slog.String("user_id", userID), slog.String("tier", string(tier))}

	customerID := ""
	if providerCustomerID != nil {
		customerID = *providerCustomerID
		reused, err := s.reusePending(ctx, userID, customerID, priceID)
		if err != nil || reused != nil {
			return reused, err
		}
	} else {
		params := &stripe.CustomerCreateParams{}
		params.AddMetadata(followPlanMetadataUserID, userID)
		customer, err := s.client.V1Customers.Create(ctx, params)
		if err != nil {
			return nil, s.appErr(ctx, err, "failed to create the Customer")
		}
		customerID = customer.ID
		s.logger.Info(ctx, "Stripe Customer created", append(attrs, slog.String("customer_id", customerID))...)
	}

	params := &stripe.SubscriptionCreateParams{
		Customer: stripe.String(customerID),
		Items:    []*stripe.SubscriptionCreateItemParams{{Price: stripe.String(priceID)}},
		// The Subscription waits, incomplete, for the fan to confirm the first
		// invoice's payment in the app; Stripe expires it after 23 hours unpaid.
		PaymentBehavior: stripe.String("default_incomplete"),
		PaymentSettings: &stripe.SubscriptionCreatePaymentSettingsParams{
			SaveDefaultPaymentMethod: stripe.String("on_subscription"),
		},
	}
	params.AddMetadata(followPlanMetadataUserID, userID)
	params.AddExpand("latest_invoice.confirmation_secret")
	sub, err := s.client.V1Subscriptions.Create(ctx, params)
	if err != nil {
		return nil, s.appErr(ctx, err, "failed to create the Subscription")
	}
	if sub.LatestInvoice == nil || sub.LatestInvoice.ConfirmationSecret == nil || sub.LatestInvoice.ConfirmationSecret.ClientSecret == "" {
		return nil, apperr.New(codes.Internal, "the Subscription has no payment confirmation secret", slog.String("subscription_id", sub.ID))
	}
	s.logger.Info(ctx, "Stripe Subscription started", append(attrs, slog.String("subscription_id", sub.ID))...)
	return &entity.StartedFollowPlanSubscription{
		ProviderCustomerID:        customerID,
		ProviderSubscriptionID:    sub.ID,
		PaymentConfirmationSecret: sub.LatestInvoice.ConfirmationSecret.ClientSecret,
	}, nil
}

// SetCustomerEmail implements [entity.FollowPlanSubscriptions]. Stripe unsets
// the address for an empty email.
func (s *StripeFollowPlanSubscriptions) SetCustomerEmail(ctx context.Context, providerCustomerID, email string) error {
	if _, err := s.client.V1Customers.Update(ctx, providerCustomerID, &stripe.CustomerUpdateParams{Email: stripe.String(email)}); err != nil {
		return s.repeatableAppErr(ctx, err, "failed to set the email address of the Customer")
	}
	return nil
}

// reusePending looks at the customer's follow plan subscriptions before a new
// one is started, so one fan never pays twice: one that is paid or being paid
// fails with FailedPrecondition (the fan paid and the notice has not arrived);
// a pending one at priceID is returned with its payment secret; a pending one
// at another Price, and an unpaid one (ended for the fan, but revived by
// Stripe if its open invoice were paid), are ended. It returns nil when a new
// subscription should be created.
func (s *StripeFollowPlanSubscriptions) reusePending(ctx context.Context, userID, customerID, priceID string) (*entity.StartedFollowPlanSubscription, error) {
	attrs := []slog.Attr{slog.String("user_id", userID), slog.String("customer_id", customerID)}
	params := &stripe.SubscriptionListParams{Customer: stripe.String(customerID)}
	params.AddExpand("data.latest_invoice.confirmation_secret")
	for sub, err := range s.client.V1Subscriptions.List(ctx, params).All(ctx) {
		if err != nil {
			return nil, s.appErr(ctx, err, "failed to list the Customer's subscriptions")
		}
		if sub.Metadata[followPlanMetadataUserID] != userID {
			continue
		}
		switch sub.Status {
		case stripe.SubscriptionStatusActive, stripe.SubscriptionStatusTrialing, stripe.SubscriptionStatusPastDue:
			return nil, apperr.New(codes.FailedPrecondition, "the fan already pays for a follow plan subscription",
				append(attrs, slog.String("subscription_id", sub.ID))...)
		case stripe.SubscriptionStatusIncomplete:
			item := firstItem(sub)
			if item != nil && item.Price != nil && item.Price.ID == priceID &&
				sub.LatestInvoice != nil && sub.LatestInvoice.ConfirmationSecret != nil && sub.LatestInvoice.ConfirmationSecret.ClientSecret != "" {
				s.logger.Info(ctx, "Stripe Subscription waiting for payment reused", append(attrs, slog.String("subscription_id", sub.ID))...)
				return &entity.StartedFollowPlanSubscription{
					ProviderCustomerID:        customerID,
					ProviderSubscriptionID:    sub.ID,
					PaymentConfirmationSecret: sub.LatestInvoice.ConfirmationSecret.ClientSecret,
				}, nil
			}
			if _, err := s.client.V1Subscriptions.Cancel(ctx, sub.ID, &stripe.SubscriptionCancelParams{}); err != nil {
				return nil, s.appErr(ctx, err, "failed to end a subscription waiting for payment")
			}
			s.logger.Info(ctx, "Stripe Subscription waiting for payment at another tier ended", append(attrs, slog.String("subscription_id", sub.ID))...)
		case stripe.SubscriptionStatusUnpaid:
			// Ended for the fan (Sync stores LiveHouse), but Stripe would make it
			// active again if its open invoice were paid later; end it for good
			// so it can never bill next to the new one.
			if _, err := s.client.V1Subscriptions.Cancel(ctx, sub.ID, &stripe.SubscriptionCancelParams{}); err != nil {
				return nil, s.appErr(ctx, err, "failed to end an unpaid subscription")
			}
			s.logger.Info(ctx, "unpaid Stripe Subscription ended before a new one", append(attrs, slog.String("subscription_id", sub.ID))...)
		}
	}
	return nil, nil
}

// ChangeSubscription implements [entity.FollowPlanSubscriptions]. It replaces
// any scheduled change, so a Schedule and a pending cancel never coexist:
//
//   - a bigger tier is charged with the prorated difference invoiced at once
//     to the saved card (pending_if_incomplete); a scheduled cancel is
//     withdrawn in the same update. When the card does not pay, Stripe applies none of
//     the update until the fan pays its invoice, so the tier and the scheduled
//     end stay as they were;
//   - a smaller paid tier clears a pending cancel, then replaces the attached
//     Schedule's next phase or creates a Schedule whose next phase has it;
//   - LiveHouse releases an attached Schedule, then sets cancel_at_period_end;
//   - the current tier voids an upgrade that waits for the fan's payment,
//     releases an attached Schedule and clears a pending cancel.
func (s *StripeFollowPlanSubscriptions) ChangeSubscription(ctx context.Context, changeID, providerSubscriptionID string, from, to entity.FollowPlanTier, quoteTime *time.Time) error {
	if !to.IsValid() {
		return apperr.New(codes.InvalidArgument, "unknown tier", slog.String("tier", string(to)))
	}
	// A move to a paid tier charges its Price, now or at renewal; a move to
	// LiveHouse or back to the current tier charges nothing new, so a fan can
	// stop paying even while the Prices cannot be checked.
	if to.IsPaid() && to != from {
		if err := s.ensurePricesChecked(ctx); err != nil {
			return err
		}
	}
	sub, err := s.retrieveSubscription(ctx, providerSubscriptionID)
	if err != nil {
		return err
	}
	if subscriptionEnded(sub.Status) {
		return apperr.New(codes.NotFound, "the subscription has ended", slog.String("subscription_id", sub.ID))
	}
	schedule := attachedSchedule(sub)

	switch {
	case from.IsSmallerThan(to):
		return s.upgrade(ctx, changeID, sub, schedule, to, quoteTime)
	case to == entity.FollowPlanTierLiveHouse:
		return s.scheduleEnd(ctx, sub, schedule)
	case to.IsSmallerThan(from):
		return s.scheduleSmallerTier(ctx, sub, schedule, s.priceByTier[to])
	default: // the current tier
		return s.withdrawChange(ctx, sub, schedule)
	}
}

// withdrawChange returns the Subscription to its current tier: it withdraws a
// scheduled move or end and voids the charge of an upgrade the fan has not paid.
func (s *StripeFollowPlanSubscriptions) withdrawChange(ctx context.Context, sub *stripe.Subscription, schedule *stripe.SubscriptionSchedule) error {
	if err := s.releaseSchedule(ctx, schedule); err != nil {
		return err
	}
	if sub.PendingUpdate == nil {
		if sub.CancelAtPeriodEnd {
			return s.setCancelAtPeriodEnd(ctx, sub.ID, false)
		}
		return nil
	}
	item := firstItem(sub)
	if item == nil {
		return apperr.New(codes.Internal, "the subscription has no item", slog.String("subscription_id", sub.ID))
	}
	// Any update of the item voids the waiting charge; cancel_at_period_end
	// alone does not when it stays false. The quantity is always 1, so when the
	// fan pays at the same moment, the update leaves the bigger tier in place;
	// writing the Price back would undo it.
	if _, err := s.client.V1Subscriptions.Update(ctx, sub.ID, &stripe.SubscriptionUpdateParams{
		Items:             []*stripe.SubscriptionUpdateItemParams{{ID: stripe.String(item.ID), Quantity: new(int64(1))}},
		ProrationBehavior: stripe.String("none"),
		CancelAtPeriodEnd: new(false),
	}); err != nil {
		return s.appErr(ctx, err, "failed to withdraw an upgrade that waits for payment")
	}
	return nil
}

// stripeMinimumChargeJPY is the smallest amount Stripe charges in JPY. An
// invoice below it is closed unpaid and its amount is added to the Customer's
// next invoice (https://docs.stripe.com/currencies#minimum-and-maximum-charge-amounts).
const stripeMinimumChargeJPY = 50

// PreviewSubscriptionChange implements [entity.FollowPlanSubscriptions] with
// Stripe's invoice preview of the same change [ChangeSubscription] makes.
func (s *StripeFollowPlanSubscriptions) PreviewSubscriptionChange(ctx context.Context, providerSubscriptionID string, to entity.FollowPlanTier, quoteTime time.Time) (*entity.FollowPlanQuote, error) {
	if err := s.ensurePricesChecked(ctx); err != nil {
		return nil, err
	}
	sub, err := s.retrieveSubscription(ctx, providerSubscriptionID)
	if err != nil {
		return nil, err
	}
	if subscriptionEnded(sub.Status) {
		return nil, apperr.New(codes.NotFound, "the subscription has ended", slog.String("subscription_id", sub.ID))
	}
	item := firstItem(sub)
	if item == nil {
		return nil, apperr.New(codes.Internal, "the subscription has no item", slog.String("subscription_id", sub.ID))
	}
	if err := checkProrationTime(sub, item, quoteTime); err != nil {
		return nil, err
	}
	details := &stripe.InvoiceCreatePreviewSubscriptionDetailsParams{
		Items:             []*stripe.InvoiceCreatePreviewSubscriptionDetailsItemParams{{ID: stripe.String(item.ID), Price: stripe.String(s.priceByTier[to])}},
		ProrationBehavior: stripe.String("always_invoice"),
		ProrationDate:     new(quoteTime.Unix()),
	}
	if sub.CancelAtPeriodEnd {
		details.CancelAtPeriodEnd = new(false)
	}
	invoice, err := s.client.V1Invoices.CreatePreview(ctx, &stripe.InvoiceCreatePreviewParams{
		Subscription:        stripe.String(sub.ID),
		SubscriptionDetails: details,
	})
	if err != nil {
		return nil, s.appErr(ctx, err, "failed to preview the move to a bigger tier")
	}
	quote := &entity.FollowPlanQuote{
		ChargeAmount:     invoice.AmountDue,
		NextChargeAmount: to.MonthlyPrice(),
		NextChargeTime:   time.Unix(item.CurrentPeriodEnd, 0).UTC(),
		QuoteTime:        quoteTime,
	}
	if invoice.AmountDue < stripeMinimumChargeJPY {
		quote.ChargeAmount = 0
		quote.NextChargeAmount += invoice.AmountDue
	}
	return quote, nil
}

// checkProrationTime fails with Aborted when t is before the item's current
// period, which Stripe cannot prorate from: the Subscription has renewed since
// t was quoted.
func checkProrationTime(sub *stripe.Subscription, item *stripe.SubscriptionItem, t time.Time) error {
	if t.Unix() < item.CurrentPeriodStart {
		return apperr.New(codes.Aborted, "the subscription has renewed since the quote", slog.String("subscription_id", sub.ID))
	}
	return nil
}

// logRestoreFailure logs restoreErr, the failure to undo a change that failed
// with changeErr. When the workflow step makes the whole change again after
// changeErr, it is a warning; otherwise the Subscription stays as it is
// and an admin has to look at it.
func (s *StripeFollowPlanSubscriptions) logRestoreFailure(ctx context.Context, changeErr error, msg string, restoreErr error, attrs ...slog.Attr) {
	if api.IsRetried(changeErr) {
		s.logger.Warn(ctx, msg, append(attrs, slog.Any("error", restoreErr))...)
		return
	}
	s.logger.Error(ctx, msg, restoreErr, attrs...)
}

// scheduleEnd makes the Subscription end with its period. A scheduled move to
// a smaller tier is released first, since Stripe refuses a cancel on a
// Subscription a Schedule governs; when the cancel then fails, the move is
// scheduled again, so the fan keeps one of the two.
func (s *StripeFollowPlanSubscriptions) scheduleEnd(ctx context.Context, sub *stripe.Subscription, schedule *stripe.SubscriptionSchedule) error {
	scheduledPrice := ""
	if schedule != nil {
		scheduledPrice = nextPhasePriceID(schedule)
		if err := s.releaseSchedule(ctx, schedule); err != nil {
			return err
		}
	}
	err := s.setCancelAtPeriodEnd(ctx, sub.ID, true)
	if err != nil && scheduledPrice != "" {
		restoreCtx, cancel := restoreContext(ctx)
		defer cancel()
		if restoreErr := s.scheduleNextPhase(restoreCtx, sub, nil, scheduledPrice); restoreErr != nil {
			s.logRestoreFailure(ctx, err, "failed to put back the scheduled smaller tier after a failed end", restoreErr,
				slog.String("subscription_id", sub.ID), slog.String("price_id", scheduledPrice))
		}
	}
	return err
}

// scheduleSmallerTier makes the Subscription move to priceID with its period.
// A scheduled end is withdrawn first, since Stripe refuses a Schedule for a
// Subscription that is set to cancel; when the Schedule then fails, the end is
// set again, so the fan keeps one of the two.
func (s *StripeFollowPlanSubscriptions) scheduleSmallerTier(ctx context.Context, sub *stripe.Subscription, schedule *stripe.SubscriptionSchedule, priceID string) error {
	if sub.CancelAtPeriodEnd {
		if err := s.setCancelAtPeriodEnd(ctx, sub.ID, false); err != nil {
			return err
		}
	}
	err := s.scheduleNextPhase(ctx, sub, schedule, priceID)
	if err == nil || !sub.CancelAtPeriodEnd {
		return err
	}
	restoreCtx, cancel := restoreContext(ctx)
	defer cancel()
	scheduled, restoreErr := s.putBackEnd(restoreCtx, sub.ID, priceID)
	if restoreErr != nil {
		s.logRestoreFailure(ctx, err, "failed to put back the scheduled end after a failed move to a smaller tier", restoreErr,
			slog.String("subscription_id", sub.ID))
	}
	if scheduled {
		return nil
	}
	return err
}

// putBackEnd sets the scheduled end again after a failed move to priceID. It
// first tries the cancel alone. When Stripe refuses it, a Schedule governs the
// Subscription: one whose next phase is priceID means the move is in place
// after all (an answer was lost, or a concurrent request made it), reported
// as scheduled; any other is the unfilled Schedule of a lost create answer,
// released before the cancel is tried again.
func (s *StripeFollowPlanSubscriptions) putBackEnd(ctx context.Context, id, priceID string) (scheduled bool, err error) {
	if err := s.setCancelAtPeriodEnd(ctx, id, true); err == nil {
		return false, nil
	}
	sub, err := s.retrieveSubscription(ctx, id)
	if err != nil {
		return false, err
	}
	schedule := attachedSchedule(sub)
	if schedule == nil {
		return false, s.setCancelAtPeriodEnd(ctx, id, true)
	}
	if nextPhasePriceID(schedule) == priceID {
		return true, nil
	}
	if err := s.releaseSchedule(ctx, schedule); err != nil {
		return false, err
	}
	return false, s.setCancelAtPeriodEnd(ctx, id, true)
}

// restoreContext is the context of the calls that put back an earlier
// scheduled change: it survives the end of the request's context, which may be
// why the call before it failed, and is bounded by the timeout of the up to
// four Stripe calls a put-back makes.
func restoreContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 4*stripeHTTPTimeout)
}

// upgrade charges the prorated difference to the saved card and moves the
// Subscription to the bigger tier once it is paid. When the card does not pay,
// the update stays pending (https://docs.stripe.com/billing/subscriptions/pending-updates)
// until the fan pays its invoice, it expires after 23 hours, or a later update
// voids it.
//
// A Schedule can be attached only in its last phase (a scheduled move to a
// smaller tier has happened and the Schedule releases with the period), since
// a move is only ever scheduled to a tier smaller than the current one and
// nothing is smaller than Hall but LiveHouse, which is a cancel, not a
// Schedule. Releasing it changes nothing the fan sees, so it is released before
// the charge; an unpaid charge then leaves the Subscription as it was. A
// Schedule that still has a next phase would be lost by an unpaid charge, so
// it fails loudly instead of being released.
func (s *StripeFollowPlanSubscriptions) upgrade(ctx context.Context, changeID string, sub *stripe.Subscription, schedule *stripe.SubscriptionSchedule, to entity.FollowPlanTier, quoteTime *time.Time) error {
	item := firstItem(sub)
	if item == nil {
		return apperr.New(codes.Internal, "the subscription has no item", slog.String("subscription_id", sub.ID))
	}
	if quoteTime != nil {
		if err := checkProrationTime(sub, item, *quoteTime); err != nil {
			return err
		}
	}
	if schedule != nil {
		if price := nextPhasePriceID(schedule); price != "" {
			return apperr.New(codes.Internal, "an upgrade while a move to a smaller tier is scheduled is not supported",
				slog.String("subscription_id", sub.ID), slog.String("schedule_id", schedule.ID), slog.String("price_id", price))
		}
		if err := s.releaseSchedule(ctx, schedule); err != nil {
			return err
		}
	}
	params := &stripe.SubscriptionUpdateParams{
		Items:             []*stripe.SubscriptionUpdateItemParams{{ID: stripe.String(item.ID), Price: stripe.String(s.priceByTier[to])}},
		ProrationBehavior: stripe.String("always_invoice"),
		// A charge the card refuses or the fan must authenticate leaves the
		// Subscription at its tier and waits for the fan.
		PaymentBehavior: stripe.String("pending_if_incomplete"),
		// Withdrawn in the same update, so a scheduled end is withdrawn exactly
		// when the difference is paid. Sent without a scheduled end too: Stripe
		// voids a waiting charge only when a later update conflicts with it, and
		// this makes scheduling the end conflict.
		CancelAtPeriodEnd: new(false),
	}
	params.SetIdempotencyKey("follow-plan-change:" + changeID)
	if quoteTime != nil {
		params.ProrationDate = new(quoteTime.Unix())
	}
	updated, err := s.client.V1Subscriptions.Update(ctx, sub.ID, params)
	if err != nil {
		return s.appErr(ctx, err, "failed to move the subscription to a bigger tier")
	}
	if updated.PendingUpdate != nil {
		s.logger.Info(ctx, "Stripe Subscription waits for the fan to pay a bigger tier", slog.String("subscription_id", sub.ID), slog.String("tier", string(to)))
		return nil
	}
	s.logger.Info(ctx, "Stripe Subscription moved to a bigger tier", slog.String("subscription_id", sub.ID), slog.String("tier", string(to)))
	return nil
}

// scheduleNextPhase makes the Subscription move to priceID when its current
// period ends: it replaces the attached Schedule's phases, or creates a
// Schedule from the Subscription first. A Schedule it created and could not
// fill is released again, since it would only block a later cancel.
func (s *StripeFollowPlanSubscriptions) scheduleNextPhase(ctx context.Context, sub *stripe.Subscription, schedule *stripe.SubscriptionSchedule, priceID string) error {
	if schedule != nil {
		return s.fillSchedule(ctx, sub, schedule, priceID)
	}
	created, err := s.client.V1SubscriptionSchedules.Create(ctx, &stripe.SubscriptionScheduleCreateParams{
		FromSubscription: stripe.String(sub.ID),
	})
	if err != nil {
		return s.appErr(ctx, err, "failed to create the Subscription Schedule")
	}
	if err := s.fillSchedule(ctx, sub, created, priceID); err != nil {
		releaseCtx, cancel := restoreContext(ctx)
		defer cancel()
		if releaseErr := s.releaseSchedule(releaseCtx, created); releaseErr != nil {
			s.logRestoreFailure(ctx, err, "failed to release an unfilled Subscription Schedule", releaseErr,
				slog.String("subscription_id", sub.ID), slog.String("schedule_id", created.ID))
		}
		return err
	}
	return nil
}

// fillSchedule sets the Schedule's phases: the current Price until the period
// ends, then priceID, after which the Schedule releases the Subscription.
func (s *StripeFollowPlanSubscriptions) fillSchedule(ctx context.Context, sub *stripe.Subscription, schedule *stripe.SubscriptionSchedule, priceID string) error {
	if schedule.CurrentPhase == nil {
		return apperr.New(codes.Internal, "the Subscription Schedule has no current phase", slog.String("schedule_id", schedule.ID))
	}
	currentPrice := ""
	if item := firstItem(sub); item != nil && item.Price != nil {
		currentPrice = item.Price.ID
	}
	params := &stripe.SubscriptionScheduleUpdateParams{
		EndBehavior: stripe.String(string(stripe.SubscriptionScheduleEndBehaviorRelease)),
		Phases: []*stripe.SubscriptionScheduleUpdatePhaseParams{
			{
				Items:     []*stripe.SubscriptionScheduleUpdatePhaseItemParams{{Price: stripe.String(currentPrice)}},
				StartDate: new(schedule.CurrentPhase.StartDate),
				EndDate:   new(schedule.CurrentPhase.EndDate),
			},
			{
				Items:    []*stripe.SubscriptionScheduleUpdatePhaseItemParams{{Price: stripe.String(priceID)}},
				Duration: &stripe.SubscriptionScheduleUpdatePhaseDurationParams{Interval: stripe.String("month"), IntervalCount: stripe.Int64(1)},
			},
		},
	}
	if _, err := s.client.V1SubscriptionSchedules.Update(ctx, schedule.ID, params); err != nil {
		return s.appErr(ctx, err, "failed to schedule the smaller tier")
	}
	s.logger.Info(ctx, "Stripe Subscription scheduled to a smaller tier",
		slog.String("subscription_id", sub.ID), slog.String("schedule_id", schedule.ID), slog.String("price_id", priceID))
	return nil
}

// releaseSchedule detaches an active Schedule from its Subscription, leaving
// the Subscription as it is now; nil does nothing.
func (s *StripeFollowPlanSubscriptions) releaseSchedule(ctx context.Context, schedule *stripe.SubscriptionSchedule) error {
	if schedule == nil {
		return nil
	}
	if _, err := s.client.V1SubscriptionSchedules.Release(ctx, schedule.ID, &stripe.SubscriptionScheduleReleaseParams{}); err != nil {
		return s.appErr(ctx, err, "failed to release the Subscription Schedule")
	}
	return nil
}

// setCancelAtPeriodEnd schedules or withdraws the end of the Subscription with
// its current period.
func (s *StripeFollowPlanSubscriptions) setCancelAtPeriodEnd(ctx context.Context, id string, cancel bool) error {
	if _, err := s.client.V1Subscriptions.Update(ctx, id, &stripe.SubscriptionUpdateParams{CancelAtPeriodEnd: new(cancel)}); err != nil {
		return s.appErr(ctx, err, "failed to set cancel_at_period_end")
	}
	return nil
}

// EndSubscriptions implements [entity.FollowPlanSubscriptions]: it lists every
// Subscription of the Customer and cancels each one that has not ended, at
// once, without proration (no refund) and without a final invoice.
func (s *StripeFollowPlanSubscriptions) EndSubscriptions(ctx context.Context, providerCustomerID string) error {
	params := &stripe.SubscriptionListParams{Customer: stripe.String(providerCustomerID), Status: stripe.String("all")}
	for sub, err := range s.client.V1Subscriptions.List(ctx, params).All(ctx) {
		if err != nil {
			return s.repeatableAppErr(ctx, err, "failed to list the Customer's subscriptions")
		}
		if subscriptionEnded(sub.Status) {
			continue
		}
		_, err := s.client.V1Subscriptions.Cancel(ctx, sub.ID, &stripe.SubscriptionCancelParams{
			Prorate:    new(false),
			InvoiceNow: new(false),
		})
		if err != nil {
			// A Subscription that ended meanwhile counts as done.
			if current, getErr := s.retrieveSubscription(ctx, sub.ID); getErr == nil && subscriptionEnded(current.Status) {
				continue
			}
			return s.repeatableAppErr(ctx, err, "failed to end a subscription")
		}
		s.logger.Info(ctx, "Stripe Subscription ended", slog.String("subscription_id", sub.ID), slog.String("customer_id", providerCustomerID))
	}
	// Stripe keeps the Customer for the payment history; an empty value unsets
	// the address. A Customer deleted in the Dashboard has none left to remove.
	if err := s.SetCustomerEmail(ctx, providerCustomerID, ""); err != nil && !errors.Is(err, apperr.ErrNotFound) {
		return err
	}
	return nil
}

// GetSubscription implements [entity.FollowPlanSubscriptions]. A Subscription
// that is not a follow plan subscription (no user_id metadata, or a paid one
// whose Price is not a tier's) is NotFound, like one Stripe does not know, so
// a notice about it is acknowledged without effect.
func (s *StripeFollowPlanSubscriptions) GetSubscription(ctx context.Context, providerSubscriptionID string) (*entity.FollowPlanSubscription, error) {
	sub, err := s.retrieveSubscription(ctx, providerSubscriptionID)
	if err != nil {
		return nil, err
	}
	if sub.Metadata[followPlanMetadataUserID] == "" {
		return nil, apperr.New(codes.NotFound, "the subscription is not a follow plan subscription: it names no fan",
			slog.String("subscription_id", sub.ID))
	}
	out := &entity.FollowPlanSubscription{
		ProviderSubscriptionID: sub.ID,
		UserID:                 sub.Metadata[followPlanMetadataUserID],
		State:                  subscriptionState(sub.Status),
	}
	if sub.Customer != nil {
		out.ProviderCustomerID = sub.Customer.ID
	}
	out.PaymentConfirmationSecret = waitingPaymentSecret(sub, out.State)
	if out.State != entity.FollowPlanSubscriptionActive && out.State != entity.FollowPlanSubscriptionPaymentFailed {
		return out, nil
	}
	item := firstItem(sub)
	if item == nil || item.Price == nil {
		return nil, apperr.New(codes.NotFound, "the subscription is not a follow plan subscription: it has no Price",
			slog.String("subscription_id", sub.ID))
	}
	tier, ok := s.tierOfPrice(item.Price)
	if !ok {
		// It names a fan but its Price is neither configured nor tagged with
		// a tier; logged as an error so the ignored notices are seen.
		s.logger.Error(ctx, "a paid subscription that names a fan is on a Price that is no tier's; its notices are ignored",
			errors.New("unknown follow plan Price"),
			slog.String("subscription_id", sub.ID), slog.String("price_id", item.Price.ID))
		return nil, apperr.New(codes.NotFound, "the subscription is not a follow plan subscription: its Price is no tier's",
			slog.String("subscription_id", sub.ID), slog.String("price_id", item.Price.ID))
	}
	out.Tier = tier
	if item.CurrentPeriodEnd > 0 {
		end := time.Unix(item.CurrentPeriodEnd, 0).UTC()
		out.PeriodEndTime = &end
	}
	out.NextTier = s.nextTier(sub, tier)
	return out, nil
}

// waitingPaymentSecret is what the fan's app completes a charge of sub with
// while that charge waits for the fan, and "" otherwise. A first payment can be
// made while Stripe keeps the Subscription incomplete; unpaid, it becomes
// incomplete_expired after 23 hours. An upgrade waits while the Subscription
// has a pending update.
func waitingPaymentSecret(sub *stripe.Subscription, state entity.FollowPlanSubscriptionState) string {
	if sub.LatestInvoice == nil || sub.LatestInvoice.ConfirmationSecret == nil {
		return ""
	}
	paid := state == entity.FollowPlanSubscriptionActive || state == entity.FollowPlanSubscriptionPaymentFailed
	if sub.Status == stripe.SubscriptionStatusIncomplete || (paid && sub.PendingUpdate != nil) {
		return sub.LatestInvoice.ConfirmationSecret.ClientSecret
	}
	return ""
}

// GetSubscriptionIDByPayment implements [entity.FollowPlanSubscriptions]: a
// PaymentIntent leads to its Subscription through the invoice it paid.
func (s *StripeFollowPlanSubscriptions) GetSubscriptionIDByPayment(ctx context.Context, providerPaymentID string) (string, error) {
	params := &stripe.InvoicePaymentListParams{
		Payment: &stripe.InvoicePaymentListPaymentParams{
			Type:          stripe.String(string(stripe.InvoicePaymentPaymentTypePaymentIntent)),
			PaymentIntent: stripe.String(providerPaymentID),
		},
	}
	params.AddExpand("data.invoice")
	for paid, err := range s.client.V1InvoicePayments.List(ctx, params).All(ctx) {
		if err != nil {
			return "", s.repeatableAppErr(ctx, err, "failed to find the invoice of a payment")
		}
		if paid.Invoice == nil || paid.Invoice.Parent == nil || paid.Invoice.Parent.SubscriptionDetails == nil {
			continue
		}
		details := paid.Invoice.Parent.SubscriptionDetails
		if details.Subscription != nil && details.Metadata[followPlanMetadataUserID] != "" {
			return details.Subscription.ID, nil
		}
	}
	return "", apperr.New(codes.NotFound, "the payment was made for no follow plan subscription",
		slog.String("provider_payment_id", providerPaymentID))
}

// followPlanPriceMetadataTier is the Price metadata key cloud-provisioning
// sets on every follow plan Price to the tier it charges for.
const followPlanPriceMetadataTier = "follow_plan_tier"

// tierOfPrice is the paid tier price charges for: the configured tier of its
// id, otherwise the tier its follow_plan_tier metadata names, which keeps a
// subscriber on a Price that a price change replaced at their tier.
func (s *StripeFollowPlanSubscriptions) tierOfPrice(price *stripe.Price) (entity.FollowPlanTier, bool) {
	if tier, ok := s.tierByPrice[price.ID]; ok {
		return tier, true
	}
	tier := entity.FollowPlanTier(price.Metadata[followPlanPriceMetadataTier])
	return tier, tier.IsValid() && tier.IsPaid()
}

// nextTier is LiveHouse when the Subscription ends with its period, the
// smaller tier an attached Schedule moves to next, and nil otherwise.
func (s *StripeFollowPlanSubscriptions) nextTier(sub *stripe.Subscription, tier entity.FollowPlanTier) *entity.FollowPlanTier {
	liveHouse := entity.FollowPlanTierLiveHouse
	if sub.CancelAtPeriodEnd || sub.CancelAt > 0 {
		return &liveHouse
	}
	schedule := attachedSchedule(sub)
	if schedule == nil {
		return nil
	}
	if price := nextPhasePrice(schedule); price != nil {
		if next, ok := s.tierOfPrice(price); ok && next.IsSmallerThan(tier) {
			return &next
		}
		return nil
	}
	if schedule.EndBehavior == stripe.SubscriptionScheduleEndBehaviorCancel {
		return &liveHouse
	}
	return nil
}

// CreateBillingPageLink implements [entity.FollowPlanSubscriptions] with a
// Billing Portal session under the configuration that allows only updating
// the payment method and reading invoices.
func (s *StripeFollowPlanSubscriptions) CreateBillingPageLink(ctx context.Context, providerCustomerID, returnURL string) (string, error) {
	session, err := s.client.V1BillingPortalSessions.Create(ctx, &stripe.BillingPortalSessionCreateParams{
		Customer:      stripe.String(providerCustomerID),
		Configuration: stripe.String(s.billingPortalConfigurationID),
		ReturnURL:     stripe.String(returnURL),
	})
	if err != nil {
		return "", s.appErr(ctx, err, "failed to create the billing page session")
	}
	return session.URL, nil
}

// retrieveSubscription reads the Subscription with its Schedule and the
// Prices of the Schedule's phases expanded, so a scheduled move to a Price
// that a price change replaced is read by its follow_plan_tier metadata, and
// the payment secret of its latest invoice, which a pending update waits for.
func (s *StripeFollowPlanSubscriptions) retrieveSubscription(ctx context.Context, id string) (*stripe.Subscription, error) {
	params := &stripe.SubscriptionRetrieveParams{}
	params.AddExpand("schedule")
	params.AddExpand("schedule.phases.items.price")
	params.AddExpand("latest_invoice.confirmation_secret")
	sub, err := s.client.V1Subscriptions.Retrieve(ctx, id, params)
	if err != nil {
		return nil, s.repeatableAppErr(ctx, err, "failed to retrieve the subscription")
	}
	return sub, nil
}

// appErr maps a Stripe failure of a follow plan call: an unknown object
// (resource_missing, which Stripe answers with 400 or 404) is NotFound, a rate
// limit or an unreachable provider is Unavailable, and everything else maps as
// [toMoneyAppErr] does. No call here fails for the card: a charge it does not
// pay waits for the fan.
func (s *StripeFollowPlanSubscriptions) appErr(ctx context.Context, err error, msg string) error {
	if stripeErr, ok := errors.AsType[*stripe.Error](err); ok {
		if stripeErr.Code == stripe.ErrorCodeResourceMissing || stripeErr.HTTPStatusCode == http.StatusNotFound {
			return toPaymentAppErrCode(ctx, err, codes.NotFound, msg, s.logger)
		}
	}
	return toMoneyAppErr(ctx, err, msg, s.logger)
}

// repeatableAppErr maps a failure of a request that is safe to repeat, unlike a
// charge: a read, or an ending (ended subscriptions are skipped, and a cancel
// that fails on one that ended meanwhile counts as done). Any answer that is
// not about the request itself, a 5xx included, is Unavailable and the caller
// retries.
func (s *StripeFollowPlanSubscriptions) repeatableAppErr(ctx context.Context, err error, msg string) error {
	if stripeUnreachable(err) {
		return toPaymentAppErrCode(ctx, err, codes.Unavailable, msg, s.logger)
	}
	return s.appErr(ctx, err, msg)
}

// toPaymentAppErrCode logs a Stripe error and wraps it with code.
func toPaymentAppErrCode(ctx context.Context, err error, code codes.Code, msg string, logger *logging.Logger) error {
	if stripeErr, ok := errors.AsType[*stripe.Error](err); ok {
		logger.Warn(ctx, msg,
			slog.String("stripe_error_type", string(stripeErr.Type)),
			slog.String("stripe_error_code", string(stripeErr.Code)),
			slog.Int("stripe_http_status", stripeErr.HTTPStatusCode),
			slog.String("stripe_message", stripeErr.Msg),
		)
	}
	return apperr.Wrap(err, code, msg)
}

// subscriptionState maps a Subscription status to FollowPlan terms: active and
// trialing are Active, past_due PaymentFailed, canceled and unpaid Ended, and
// incomplete, incomplete_expired (and anything else) Pending, which Sync does
// not store.
func subscriptionState(status stripe.SubscriptionStatus) entity.FollowPlanSubscriptionState {
	switch status {
	case stripe.SubscriptionStatusActive, stripe.SubscriptionStatusTrialing:
		return entity.FollowPlanSubscriptionActive
	case stripe.SubscriptionStatusPastDue:
		return entity.FollowPlanSubscriptionPaymentFailed
	case stripe.SubscriptionStatusCanceled, stripe.SubscriptionStatusUnpaid:
		return entity.FollowPlanSubscriptionEnded
	default:
		return entity.FollowPlanSubscriptionPending
	}
}

// subscriptionEnded reports whether a Subscription can no longer be charged or
// changed.
func subscriptionEnded(status stripe.SubscriptionStatus) bool {
	return status == stripe.SubscriptionStatusCanceled || status == stripe.SubscriptionStatusIncompleteExpired
}

// firstItem returns the Subscription's one item, or nil.
func firstItem(sub *stripe.Subscription) *stripe.SubscriptionItem {
	if sub.Items == nil || len(sub.Items.Data) == 0 {
		return nil
	}
	return sub.Items.Data[0]
}

// attachedSchedule returns the Subscription's Schedule while it still governs
// the Subscription, or nil.
func attachedSchedule(sub *stripe.Subscription) *stripe.SubscriptionSchedule {
	schedule := sub.Schedule
	if schedule == nil || schedule.ID == "" {
		return nil
	}
	if schedule.Status != "" && schedule.Status != stripe.SubscriptionScheduleStatusActive && schedule.Status != stripe.SubscriptionScheduleStatusNotStarted {
		return nil
	}
	return schedule
}

// nextPhasePrice returns the Price of the Schedule's first phase that starts
// after the current one, or nil.
func nextPhasePrice(schedule *stripe.SubscriptionSchedule) *stripe.Price {
	if schedule.CurrentPhase == nil {
		return nil
	}
	for _, phase := range schedule.Phases {
		if phase.StartDate < schedule.CurrentPhase.EndDate || len(phase.Items) == 0 || phase.Items[0].Price == nil {
			continue
		}
		return phase.Items[0].Price
	}
	return nil
}

// nextPhasePriceID returns the id of [nextPhasePrice], or "".
func nextPhasePriceID(schedule *stripe.SubscriptionSchedule) string {
	if price := nextPhasePrice(schedule); price != nil {
		return price.ID
	}
	return ""
}
