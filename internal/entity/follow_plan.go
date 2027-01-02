package entity

import (
	"cmp"
	"context"
	"slices"
	"time"
)

// FollowPlanTier is the plan a fan holds, which sets how many artists the fan
// may follow. Tiers are named after the size of a live venue.
type FollowPlanTier string

const (
	// FollowPlanTierLiveHouse is free, with a limit of 30 artists. Every fan
	// starts here.
	FollowPlanTierLiveHouse FollowPlanTier = "live_house"
	// FollowPlanTierHall is 300 JPY a month including tax, with a limit of 50.
	FollowPlanTierHall FollowPlanTier = "hall"
	// FollowPlanTierArena is 700 JPY a month including tax, with a limit of 100.
	FollowPlanTierArena FollowPlanTier = "arena"
)

// followPlanTierTable is the tier table of the spec: the follow limit and the
// monthly price in JPY, tax included. There is no tier without a limit.
var followPlanTierTable = map[FollowPlanTier]struct {
	rank         int
	followLimit  int
	monthlyPrice int64
}{
	FollowPlanTierLiveHouse: {rank: 1, followLimit: 30, monthlyPrice: 0},
	FollowPlanTierHall:      {rank: 2, followLimit: 50, monthlyPrice: 300},
	FollowPlanTierArena:     {rank: 3, followLimit: 100, monthlyPrice: 700},
}

// PaidFollowPlanTiers lists the tiers that are a monthly subscription.
var PaidFollowPlanTiers = []FollowPlanTier{FollowPlanTierHall, FollowPlanTierArena}

// IsValid reports whether t is a defined tier.
func (t FollowPlanTier) IsValid() bool {
	_, ok := followPlanTierTable[t]
	return ok
}

// FollowLimit is how many artists a fan on the tier may follow. An undefined
// tier allows none.
func (t FollowPlanTier) FollowLimit() int {
	return followPlanTierTable[t].followLimit
}

// MonthlyPrice is the tier's monthly price in JPY, consumption tax included.
func (t FollowPlanTier) MonthlyPrice() int64 {
	return followPlanTierTable[t].monthlyPrice
}

// IsPaid reports whether the tier is a monthly subscription (Hall or Arena).
func (t FollowPlanTier) IsPaid() bool {
	return t.IsValid() && t != FollowPlanTierLiveHouse
}

// IsSmallerThan reports whether t comes before other in the order LiveHouse <
// Hall < Arena.
func (t FollowPlanTier) IsSmallerThan(other FollowPlanTier) bool {
	return followPlanTierTable[t].rank < followPlanTierTable[other].rank
}

// FollowPlanStatus says whether the payment provider collected the latest
// charge.
type FollowPlanStatus string

const (
	// FollowPlanStatusActive is a plan that is paid up, or free.
	FollowPlanStatusActive FollowPlanStatus = "active"
	// FollowPlanStatusPaymentFailed is a plan whose renewal charge failed while
	// the payment provider retries it.
	FollowPlanStatusPaymentFailed FollowPlanStatus = "payment_failed"
)

// FollowPlan is the plan a fan holds. Each fan has at most one; a fan with
// none is on LiveHouse ([NewFollowPlan]). The paid tiers are a monthly
// subscription with the payment provider, which the FollowPlan mirrors.
type FollowPlan struct {
	// UserID is the fan who holds the plan.
	UserID string
	// Tier is the plan in effect now.
	Tier FollowPlanTier
	// Status says whether the latest charge was collected.
	Status FollowPlanStatus
	// NextTier is the smaller tier the plan moves to when the current period
	// ends; nil when no change is scheduled.
	NextTier *FollowPlanTier
	// PeriodEndTime is when the current paid period ends; nil at LiveHouse.
	PeriodEndTime *time.Time
	// KeptArtistIDs are the artists the fan chose to keep when the limit
	// drops, at most 100.
	KeptArtistIDs []string
	// ProviderCustomerID is the payment provider's record of the fan as a
	// paying customer; nil until the fan first starts paying.
	ProviderCustomerID *string
	// ProviderSubscriptionID is the payment provider's subscription for a paid
	// tier; nil at LiveHouse.
	ProviderSubscriptionID *string
}

// BillingPageAvailable reports whether the fan can open the payment provider's
// billing page. It needs only the provider's customer, so the page stays
// available after the paid plan ends, for the receipts of the paid months.
func (p *FollowPlan) BillingPageAvailable() bool {
	return p.ProviderCustomerID != nil
}

// MaxKeptArtists is the most artists a fan may pick to keep.
const MaxKeptArtists = 100

// NewFollowPlan returns the FollowPlan of a fan who has none stored: LiveHouse,
// Active, nothing scheduled, no period and no picks.
func NewFollowPlan(userID string) *FollowPlan {
	return &FollowPlan{
		UserID:        userID,
		Tier:          FollowPlanTierLiveHouse,
		Status:        FollowPlanStatusActive,
		KeptArtistIDs: []string{},
	}
}

// ChangedFrom reports whether p is a changed plan compared with before: another
// tier, status or next tier. The period end time, the picks and the payment
// provider's ids do not count, so a renewal is no change.
func (p *FollowPlan) ChangedFrom(before *FollowPlan) bool {
	sameNext := p.NextTier == before.NextTier ||
		(p.NextTier != nil && before.NextTier != nil && *p.NextTier == *before.NextTier)
	return p.Tier != before.Tier || p.Status != before.Status || !sameNext
}

// MayFollowOneMore reports whether a fan on tier who follows followCount
// artists may follow one more: only below the tier's limit. A fan above the
// limit keeps their follows; only new ones are refused.
func (t FollowPlanTier) MayFollowOneMore(followCount int) bool {
	return followCount < t.FollowLimit()
}

// KeptFollows chooses, from a fan's Follows, the ones kept under limit: first
// the Follows of kept artists, then the others; within each group from the
// most enthusiastic hype level (Away, Nearby, Home, Watch), then the earliest
// create time, then the artist id. When the fan follows no more artists than
// limit, every Follow is kept. It returns the Follows kept and the ones to
// remove, each in that order.
func KeptFollows(follows []*FollowedArtist, keptArtistIDs []string, limit int) (kept, removed []*FollowedArtist) {
	picked := make(map[string]bool, len(keptArtistIDs))
	for _, id := range keptArtistIDs {
		picked[id] = true
	}
	ordered := slices.Clone(follows)
	slices.SortStableFunc(ordered, func(a, b *FollowedArtist) int {
		ap, bp := picked[a.Artist.ID], picked[b.Artist.ID]
		if ap != bp {
			if ap {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(hypeRank[b.Hype], hypeRank[a.Hype]); c != 0 {
			return c
		}
		if c := a.CreateTime.Compare(b.CreateTime); c != 0 {
			return c
		}
		return cmp.Compare(a.Artist.ID, b.Artist.ID)
	})
	limit = max(limit, 0)
	if len(ordered) <= limit {
		return ordered, nil
	}
	return ordered[:limit], ordered[limit:]
}

// FollowPlanRepository stores fans' FollowPlans.
type FollowPlanRepository interface {
	// GetByUserID returns the fan's stored FollowPlan.
	//
	// # Possible errors
	//
	//   - NotFound: the fan has no FollowPlan.
	//   - Unavailable: the store cannot be reached.
	//   - Internal: database failure.
	GetByUserID(ctx context.Context, userID string) (*FollowPlan, error)

	// Upsert stores the plan's tier, status, next tier, period end time,
	// provider customer id and provider subscription id for plan.UserID,
	// creating the FollowPlan with no kept artists when the fan has none, and
	// leaving the kept artist ids of an existing one unchanged. It locks the
	// fan's users row, and joins the caller's transaction when ctx carries one.
	//
	// # Announces
	//
	// [SubjectFollowPlanChanged] with the FollowPlan as stored, about the fan,
	// when the tier, the status or the next tier differs from the stored
	// FollowPlan, or from [NewFollowPlan] when the fan has none. Nothing when
	// none of the three differs, as for a renewal.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the fan does not exist; nothing is stored.
	//   - AlreadyExists: the provider subscription id is stored for another
	//     fan; nothing is stored.
	//   - Unavailable: the store cannot be reached, a deadlock or serialization
	//     failure rolled the transaction back, or the announcement could not be
	//     recorded; nothing is stored, try again.
	//   - Internal: database failure.
	Upsert(ctx context.Context, plan *FollowPlan) error

	// SetKeptArtists replaces the fan's kept artist ids with artistIDs (zero to
	// [MaxKeptArtists]) and changes nothing else. It joins the caller's
	// transaction when ctx carries one.
	//
	// # Possible errors
	//
	//   - InvalidArgument: more than [MaxKeptArtists] ids; nothing changes.
	//   - NotFound: the fan has no FollowPlan.
	//   - Unavailable: the store cannot be reached, or a deadlock or
	//     serialization failure rolled the transaction back; try again.
	//   - Internal: database failure.
	SetKeptArtists(ctx context.Context, userID string, artistIDs []string) error
}

// FollowPlanSubscriptionState is a subscription's state at the payment
// provider, in FollowPlan terms.
type FollowPlanSubscriptionState string

const (
	// FollowPlanSubscriptionPending has not been paid yet, or lapsed unpaid.
	FollowPlanSubscriptionPending FollowPlanSubscriptionState = "pending"
	// FollowPlanSubscriptionActive is paid.
	FollowPlanSubscriptionActive FollowPlanSubscriptionState = "active"
	// FollowPlanSubscriptionPaymentFailed is paid until a renewal failed, which
	// the payment provider retries.
	FollowPlanSubscriptionPaymentFailed FollowPlanSubscriptionState = "payment_failed"
	// FollowPlanSubscriptionEnded has ended.
	FollowPlanSubscriptionEnded FollowPlanSubscriptionState = "ended"
)

// FollowPlanSubscription is a paid tier's subscription as the payment provider
// reports it.
type FollowPlanSubscription struct {
	// ProviderSubscriptionID is the payment provider's id of the subscription.
	ProviderSubscriptionID string
	// ProviderCustomerID is the paying customer the subscription belongs to.
	ProviderCustomerID string
	// UserID is the fan the subscription names.
	UserID string
	// State is the subscription's state.
	State FollowPlanSubscriptionState
	// Tier is the paid tier; set while Active or PaymentFailed.
	Tier FollowPlanTier
	// NextTier is LiveHouse when the subscription is scheduled to end, the
	// smaller tier when it is scheduled to move to one, and nil otherwise.
	NextTier *FollowPlanTier
	// PeriodEndTime is when the current period ends; set while Active or
	// PaymentFailed.
	PeriodEndTime *time.Time
	// PaymentConfirmationSecret is what the fan's app completes a charge with
	// while that charge waits for the fan: the first payment of a Pending
	// subscription that can still be made, or the charge of an upgrade; empty
	// otherwise. It is never stored.
	PaymentConfirmationSecret string
}

// StartedFollowPlanSubscription is a subscription StartSubscription opened.
type StartedFollowPlanSubscription struct {
	// ProviderCustomerID is the paying customer, created or given.
	ProviderCustomerID string
	// ProviderSubscriptionID is the new pending subscription.
	ProviderSubscriptionID string
	// PaymentConfirmationSecret is what the fan's app confirms the first
	// payment with. It is never stored.
	PaymentConfirmationSecret string
}

// FollowPlanQuote is what moving to a bigger tier costs at one moment. It is
// computed on request and never stored. Amounts are in JPY, tax included.
type FollowPlanQuote struct {
	// ChargeAmount is what the upgrade charges the saved card at once; 0 when
	// the difference is below the payment provider's minimum charge.
	ChargeAmount int64
	// NextChargeAmount is what the renewal at the end of the current period
	// charges: the bigger tier's monthly price, plus the difference when it
	// was too small to charge at once.
	NextChargeAmount int64
	// NextChargeTime is when that renewal happens: the end of the period
	// current at QuoteTime, as the payment provider holds it. A stored
	// FollowPlan's PeriodEndTime lags a renewal until Sync has run.
	NextChargeTime time.Time
	// QuoteTime is the moment the amounts are computed for. The upgrade made
	// as of this time charges exactly these amounts.
	QuoteTime time.Time
}

// FollowPlanSubscriptions is the payment provider side of FollowPlan: the
// monthly subscriptions of the paid tiers.
type FollowPlanSubscriptions interface {
	// StartSubscription creates the fan's customer record when
	// providerCustomerID is nil, and a subscription to tier's monthly price
	// that waits for the first payment, carries userID and lapses unpaid after
	// 23 hours. For a given customer it first looks at the customer's
	// subscriptions: a pending one at tier is returned instead of a new one,
	// and a pending one at another tier is ended first.
	//
	// # Possible errors
	//
	//   - InvalidArgument: tier is not a paid tier; nothing is created.
	//   - FailedPrecondition: the customer has a subscription that is paid or
	//     being paid; nothing is created.
	//   - Unavailable: the payment provider cannot be reached.
	StartSubscription(ctx context.Context, userID string, tier FollowPlanTier, providerCustomerID *string) (*StartedFollowPlanSubscription, error)

	// SetCustomerEmail stores the fan's email address on the customer record,
	// replacing an older one: the payment provider sends its emails about
	// payments (a receipt, a failed renewal) there. Call it only for a customer
	// already stored on a FollowPlan, because the address of any other customer
	// would stay at the payment provider after the fan's account is deleted.
	//
	// # Possible errors
	//
	//   - NotFound: unknown customer.
	//   - Unavailable: the payment provider cannot be reached.
	SetCustomerEmail(ctx context.Context, providerCustomerID, email string) error

	// PreviewSubscriptionChange quotes moving the subscription to the bigger
	// tier to as of quoteTime, and changes nothing.
	//
	// # Possible errors
	//
	//   - NotFound: the subscription does not exist or has ended.
	//   - Aborted: quoteTime is before the current period began.
	//   - Unavailable: the payment provider cannot be reached.
	PreviewSubscriptionChange(ctx context.Context, providerSubscriptionID string, to FollowPlanTier, quoteTime time.Time) (*FollowPlanQuote, error)

	// ChangeSubscription moves the subscription from tier from to tier to,
	// replacing any scheduled change: a bigger tier once the prorated
	// difference is paid, which also withdraws a scheduled change; a smaller
	// paid tier at the end of the period; LiveHouse by ending
	// with the period; the current tier by withdrawing any scheduled change.
	// A quoteTime, used only for a bigger tier, computes the difference as of
	// that time, so the charge is what [PreviewSubscriptionChange] quoted for
	// it; nil computes it as of now. changeID names the change: the charge of
	// one changeID is made once, however often the call is repeated.
	//
	// When the saved card does not pay a bigger tier (declined, or its issuer
	// asks the fan to authenticate), the call succeeds, the subscription
	// stays as it is, and the charge waits for the fan: GetSubscription returns
	// the secret to complete it with. It lapses after 23 hours, and a later
	// change of the subscription voids it.
	//
	// # Possible errors
	//
	//   - Aborted: quoteTime is before the current period began; nothing
	//     changes.
	//   - NotFound: the subscription does not exist or has ended.
	//   - Unavailable: the payment provider cannot be reached.
	ChangeSubscription(ctx context.Context, changeID, providerSubscriptionID string, from, to FollowPlanTier, quoteTime *time.Time) error

	// EndSubscriptions ends at once, with no refund, every subscription of
	// the customer that has not ended, then removes the email address from the
	// customer record: it is called when the fan's account goes away. A customer
	// with none left succeeds.
	//
	// # Possible errors
	//
	//   - Unavailable: the payment provider cannot be reached.
	EndSubscriptions(ctx context.Context, providerCustomerID string) error

	// GetSubscription reads the subscription's current state.
	//
	// # Possible errors
	//
	//   - NotFound: unknown subscription, or a subscription that is not a
	//     follow plan subscription (it names no fan, or while paid its price
	//     is not a paid tier's).
	//   - Unavailable: the payment provider cannot be reached.
	GetSubscription(ctx context.Context, providerSubscriptionID string) (*FollowPlanSubscription, error)

	// GetSubscriptionIDByPayment returns the provider subscription id of the
	// follow plan subscription the payment was made for: its first month, a
	// renewal or the difference of an upgrade.
	//
	// # Possible errors
	//
	//   - NotFound: unknown payment, or one made for no follow plan
	//     subscription.
	//   - Unavailable: the payment provider cannot be reached.
	GetSubscriptionIDByPayment(ctx context.Context, providerPaymentID string) (string, error)

	// CreateBillingPageLink returns a short-lived link to the payment
	// provider's billing page for the customer, where the fan updates the card
	// and reads receipts but cannot change or end the plan, leading back to
	// returnURL.
	//
	// # Possible errors
	//
	//   - NotFound: unknown customer.
	//   - Unavailable: the payment provider cannot be reached.
	CreateBillingPageLink(ctx context.Context, providerCustomerID, returnURL string) (string, error)
}
