package rdb_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
)

// customerRecord is the email address of the customer record at the payment
// provider. A write lands when its call ends.
type customerRecord struct {
	mu    sync.Mutex
	email string
}

func (r *customerRecord) set(email string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.email = email
}

func (r *customerRecord) get() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.email
}

// The fan confirms a new address and the change is applied while Subscribe is
// writing the old one to the customer record. The fan's lock makes the change
// wait, so the latest address is written last.
func TestFollowPlanSubscribe_EmailChangedMeanwhile(t *testing.T) {
	t.Parallel()
	// @spec components/usecase/follow-plan/subscribe "Email changed while Subscribe runs"
	db := newTestDB(t)
	ctx := context.Background()
	logger, err := logging.New()
	require.NoError(t, err)

	users := rdb.NewUserRepository(db, testAnnouncer)
	verifications := rdb.NewEmailVerificationRepository(db, testAnnouncer)
	plans := rdb.NewFollowPlanRepository(db)
	fan := newVerificationFan(t, users, "")
	own, err := verifications.Create(ctx, fan.ID, fan.Email)
	require.NoError(t, err)
	_, err = verifications.Confirm(ctx, own.ID)
	require.NoError(t, err)
	changed := "new-" + fan.Email
	next, err := verifications.Create(ctx, fan.ID, changed)
	require.NoError(t, err)

	subscriptions := entitymocks.NewMockFollowPlanSubscriptions(t)
	identities := entitymocks.NewMockIdentityEmailSetter(t)
	identities.EXPECT().SetIdentityEmail(mock.Anything, fan.ProviderUserID, changed).Return(nil)
	userUC := usecase.NewUserUseCase(users, nil, usecase.DeletionBlockerReads{}, nil, nil, nil, nil,
		usecase.PasskeyMailers{}, usecase.FollowPlanEnding{},
		usecase.EmailChangePorts{Identities: identities, Plans: plans, Customers: subscriptions},
		rdb.NewTransactor(db), time.Now, logger)

	record := &customerRecord{}
	applied := make(chan error, 1)
	subscriptions.EXPECT().StartSubscription(mock.Anything, fan.ID, entity.FollowPlanTierHall, (*string)(nil)).
		Return(&entity.StartedFollowPlanSubscription{
			ProviderCustomerID: "cus_1", ProviderSubscriptionID: "sub_1", PaymentConfirmationSecret: "secret",
		}, nil)
	// Subscribe's write of the old address: the change runs meanwhile.
	subscriptions.EXPECT().SetCustomerEmail(mock.Anything, "cus_1", fan.Email).RunAndReturn(
		func(_ context.Context, _, email string) error {
			done := make(chan struct{})
			go func() {
				defer close(done)
				if _, err := verifications.Confirm(ctx, next.ID); err != nil {
					applied <- err
					return
				}
				_, err := userUC.RunApplyEmailChange(ctx, inlineFlow{}, usecase.UserRequest{UserID: fan.ID})
				applied <- err
			}()
			// Without the lock the change finishes here and is then
			// overwritten; with it, it waits for Subscribe.
			select {
			case <-done:
			case <-time.After(time.Second):
			}
			record.set(email)
			return nil
		}).Once()
	subscriptions.EXPECT().SetCustomerEmail(mock.Anything, "cus_1", changed).RunAndReturn(
		func(_ context.Context, _, email string) error {
			record.set(email)
			return nil
		}).Once()

	followPlans := usecase.NewFollowPlanUseCase(usecase.FollowPlanDeps{
		Plans: plans, Subscriptions: subscriptions, Users: users, Transactor: rdb.NewTransactor(db),
		SellsPaid: true, Now: time.Now, Logger: logger,
	})

	_, err = followPlans.Subscribe(ctx, fan.ID, entity.FollowPlanTierHall)

	require.NoError(t, err)
	require.NoError(t, <-applied)
	assert.Equal(t, changed, record.get(), "the customer record ends with the latest email")
}
