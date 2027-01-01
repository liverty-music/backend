package workflow_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// paymentCustomer is the customer record of one fan at the payment provider: a
// write of the email lands when its call ends.
type paymentCustomer struct {
	mu     sync.Mutex
	email  string
	writes []string
}

func (c *paymentCustomer) set(email string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.email = email
	c.writes = append(c.writes, email)
}

func (c *paymentCustomer) state() (email string, writes int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.email, len(c.writes)
}

// deletedMeanwhile makes the payment provider hold the next write of email to
// the customer cus_1 until the fan's account is deleted, as a write that is
// under way while the fan deletes the account. Ending the customer's
// subscriptions unsets the email address, as the payment provider adapter does.
func (s *subscribingFans) deletedMeanwhile(t *testing.T, fan *entity.User, email string) *paymentCustomer {
	t.Helper()
	customer := &paymentCustomer{}
	s.subscriptions.EXPECT().EndSubscriptions(mock.Anything, "cus_1").
		RunAndReturn(func(context.Context, string) error {
			customer.set("")
			return nil
		})
	s.remover.EXPECT().DeleteIdentity(mock.Anything, fan.ProviderUserID).Return(nil).Once()
	s.subscriptions.EXPECT().SetCustomerEmail(mock.Anything, "cus_1", email).
		RunAndReturn(func(_ context.Context, _, email string) error {
			ctx := context.Background()
			assert.NoError(t, s.accounts.Delete(ctx, fan.ID))
			_, err := s.fans.Get(ctx, fan.ID)
			assert.ErrorIs(t, err, apperr.ErrNotFound, "the account is deleted while the write is under way")
			// Out of order with the deletion, whatever it does to the customer
			// record is done by now.
			time.Sleep(time.Second)
			customer.set(email)
			return nil
		}).Once()
	return customer
}

// assertNoEmailLeft asserts that the customer record ends without an email
// address, after the write that was under way.
func assertNoEmailLeft(t *testing.T, customer *paymentCustomer) {
	t.Helper()
	// The deletion unsets the address before the write lands, and again after.
	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		email, writes := customer.state()
		assert.GreaterOrEqual(c, writes, 2)
		assert.Empty(c, email, "no email address stays at the payment provider")
	}, 20*time.Second, 100*time.Millisecond)
}

// @spec components/usecase/user/delete "Email change applied during the deletion"
func TestUserDelete_EmailChangeAppliedMeanwhile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newSubscribingFans(t)
	fan := s.fan(t, "fan")
	customerID := "cus_1"
	require.NoError(t, s.stored.Upsert(ctx, &entity.FollowPlan{
		UserID: fan.ID, Tier: entity.FollowPlanTierLiveHouse, Status: entity.FollowPlanStatusActive,
		KeptArtistIDs: []string{}, ProviderCustomerID: &customerID,
	}))
	s.identities.EXPECT().SetIdentityEmail(mock.Anything, fan.ProviderUserID, fan.Email).Return(nil).Once()
	customer := s.deletedMeanwhile(t, fan, fan.Email)

	require.NoError(t, s.users.StartApplyEmailChange(ctx, "announcement-1", fan.ID))

	assertNoEmailLeft(t, customer)
}

// @spec components/usecase/user/delete "Subscribe during the deletion"
func TestUserDelete_SubscribeMeanwhile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newSubscribingFans(t)
	fan := s.fan(t, "fan")
	s.subscriptions.EXPECT().StartSubscription(mock.Anything, fan.ID, entity.FollowPlanTierHall, (*string)(nil)).
		Return(&entity.StartedFollowPlanSubscription{
			ProviderCustomerID: "cus_1", ProviderSubscriptionID: "sub_1", PaymentConfirmationSecret: "secret",
		}, nil).Once()
	s.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").Return(&entity.FollowPlanSubscription{
		State: entity.FollowPlanSubscriptionPending, PaymentConfirmationSecret: "secret",
	}, nil).Maybe()
	customer := s.deletedMeanwhile(t, fan, fan.Email)

	// The fan's app gets an answer or not; either way the account is gone.
	_, _ = s.plans.Subscribe(ctx, fan.ID, entity.FollowPlanTierHall)

	assertNoEmailLeft(t, customer)
}
