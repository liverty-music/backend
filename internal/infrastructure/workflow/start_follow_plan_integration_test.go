package workflow_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/messaging"
	"github.com/liverty-music/backend/internal/infrastructure/payment"
	"github.com/liverty-music/backend/internal/infrastructure/repository"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// providerDelay is how long the slow payment provider takes to answer.
const providerDelay = 20 * time.Second

// subscribingFans is the fan API with a pool of the production size and wait
// limits, the worker that runs what it starts, and a payment provider.
type subscribingFans struct {
	subscriptions *entitymocks.MockFollowPlanSubscriptions
	identities    *entitymocks.MockIdentityEmailSetter
	plans         usecase.FollowPlanUseCase
	users         usecase.UserUseCase
	// accounts deletes accounts through the fan API.
	accounts usecase.UserUseCase
	remover  *entitymocks.MockIdentityRemover
	// fans and verifications read and write outside the API's pool.
	fans          entity.UserRepository
	verifications entity.EmailVerificationRepository
	stored        entity.FollowPlanRepository
}

func newSubscribingFans(t *testing.T) *subscribingFans {
	t.Helper()
	ctx := context.Background()
	dsn := testutil.NewDatabase(t).URL("app")
	logger, _ := newLogger(t)
	announcer := messaging.NewAnnouncer(pb.NewAnnouncementEncoder())

	// The default of DATABASE_MAX_OPEN_CONNS.
	const poolSize = 10
	open := func(opts ...rdb.PoolOption) *rdb.Database {
		parsed, err := pgx.ParseConfig(dsn)
		require.NoError(t, err)
		db, err := rdb.New(ctx, config.DatabaseConfig{
			Host: parsed.Host, Port: int(parsed.Port), Name: parsed.Database, User: parsed.User,
			SSLMode: "disable", Schema: "app", MaxOpenConns: poolSize, MaxIdleConns: 1,
			ConnMaxLifetime: 1800, MaxConnIdleTime: 600, HealthCheckPeriod: 60,
		}, true, logger, opts...)
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	workerDB := open()
	// The wait limits of an API server (internal/di).
	apiDB := open(rdb.WithConnectionWaitLimit(3*time.Second), rdb.WithLockWaitLimit(5*time.Second))

	s := &subscribingFans{
		subscriptions: entitymocks.NewMockFollowPlanSubscriptions(t),
		identities:    entitymocks.NewMockIdentityEmailSetter(t),
		remover:       entitymocks.NewMockIdentityRemover(t),
		fans:          rdb.NewUserRepository(workerDB, announcer),
		verifications: rdb.NewEmailVerificationRepository(workerDB, announcer),
		stored:        rdb.NewFollowPlanRepository(workerDB, announcer),
	}
	deps := func(db *rdb.Database) usecase.FollowPlanDeps {
		return usecase.FollowPlanDeps{
			Plans: rdb.NewFollowPlanRepository(db, announcer), Subscriptions: s.subscriptions,
			Follows: rdb.NewFollowRepository(db, announcer), Users: rdb.NewUserRepository(db, announcer),
			Transactor: rdb.NewTransactor(db), SellsPaid: true, Now: time.Now, Logger: logger,
		}
	}
	user := func(db *rdb.Database, workflows usecase.Workflows) usecase.UserUseCase {
		return usecase.NewUserUseCase(rdb.NewUserRepository(db, announcer), nil, usecase.DeletionBlockerReads{
			Tickets:        rdb.NewTicketRepository(db, announcer),
			Events:         rdb.NewEventRepository(db),
			ResaleListings: rdb.NewResaleListingRepository(db, announcer),
			LotteryEntries: rdb.NewLotteryEntryRepository(db, announcer),
			ResaleEntries:  rdb.NewResaleEntryRepository(db, announcer),
			Checkouts:      rdb.NewCheckoutRepository(db, announcer),
			Orders:         repository.NewOrderRepository(rdb.NewOrderRepository(db), payment.NewNoopOrderPayments(logger)),
			Now:            time.Now,
		}, workflows, s.remover, usecase.PasskeyMailers{},
			usecase.FollowPlanEnding{Plans: rdb.NewFollowPlanRepository(db, announcer), Subscriptions: s.subscriptions},
			usecase.EmailChangePorts{Identities: s.identities, Plans: rdb.NewFollowPlanRepository(db, announcer), Customers: s.subscriptions},
			rdb.NewTransactor(db), time.Now, logger)
	}
	worker, workerUsers := usecase.NewFollowPlanUseCase(deps(workerDB)), user(workerDB, nil)
	startWorker(t, dsn, func(rt *workflow.Runtime) {
		workflow.Register(rt, usecase.WorkflowStartFollowPlan, worker.RunStart)
		workflow.Register(rt, usecase.WorkflowApplyEmailChange, workerUsers.RunApplyEmailChange)
		workflow.Register(rt, usecase.WorkflowDeleteUser, workerUsers.RunDeleteUser)
		workflow.Register(rt, usecase.WorkflowForgetRemovedIdentity, workerUsers.RunForgetRemovedIdentity)
		workflow.Register(rt, usecase.WorkflowForgetRemovedCustomer, workerUsers.RunForgetRemovedCustomer)
	})

	client := workflow.NewProcessClient(apiDB)
	apiDeps := deps(apiDB)
	apiDeps.Workflows = client
	s.plans = usecase.NewFollowPlanUseCase(apiDeps)
	// The change of an email is announced to a consumer, which starts it with
	// the engine's client.
	consumer, err := workflow.NewClient(ctx, newPool(t, dsn), logger)
	require.NoError(t, err)
	s.users = user(workerDB, consumer)
	s.accounts = user(apiDB, client)
	return s
}

// fan creates a fan with a verified email.
func (s *subscribingFans) fan(t *testing.T, name string) *entity.User {
	t.Helper()
	ctx := context.Background()
	created, err := s.fans.Create(ctx, &entity.NewUser{
		ProviderUserID: "zitadel-" + name, Email: name + "@example.com",
		PreferredLanguage: "ja", TimeZone: "Asia/Tokyo",
	})
	require.NoError(t, err)
	s.verify(t, created.ID, created.Email)
	return created
}

// verify confirms email for the fan, which makes it the fan's email.
func (s *subscribingFans) verify(t *testing.T, userID, email string) {
	t.Helper()
	ctx := context.Background()
	v, err := s.verifications.Create(ctx, userID, email)
	require.NoError(t, err)
	_, err = s.verifications.Confirm(ctx, v.ID)
	require.NoError(t, err)
}

// slowProvider is a payment provider that takes providerDelay to start a
// subscription, until answer is called: then it answers at once.
type slowProvider struct {
	answer func()
	// starts counts the subscriptions asked for, customers the provider
	// customers created for them.
	starts, customers atomic.Int32
}

func (s *subscribingFans) slowProvider(t *testing.T) *slowProvider {
	t.Helper()
	released := make(chan struct{})
	p := &slowProvider{answer: sync.OnceFunc(func() { close(released) })}
	// Registered after the worker's, so it runs first and no step is left
	// waiting when the worker closes.
	t.Cleanup(p.answer)
	s.subscriptions.EXPECT().StartSubscription(mock.Anything, mock.Anything, entity.FollowPlanTierHall, mock.Anything).
		RunAndReturn(func(ctx context.Context, userID string, _ entity.FollowPlanTier, customerID *string) (*entity.StartedFollowPlanSubscription, error) {
			p.starts.Add(1)
			select {
			case <-time.After(providerDelay):
			case <-released:
			}
			id := "cus_" + userID
			if customerID == nil {
				p.customers.Add(1)
			} else {
				id = *customerID
			}
			return &entity.StartedFollowPlanSubscription{
				ProviderCustomerID: id, ProviderSubscriptionID: "sub_" + userID, PaymentConfirmationSecret: "secret",
			}, nil
		})
	s.subscriptions.EXPECT().SetCustomerEmail(mock.Anything, mock.Anything, mock.Anything).Return(nil).Maybe()
	return p
}

// otherCalls reads the fan's plan through the API again and again until done
// is closed, and returns the calls made, the failed ones and the slowest.
func (s *subscribingFans) otherCalls(userID string, done <-chan struct{}) (calls int, failed []error, slowest time.Duration) {
	for {
		start := time.Now()
		_, err := s.plans.Get(context.Background(), userID)
		slowest = max(slowest, time.Since(start))
		calls++
		if err != nil {
			failed = append(failed, err)
		}
		select {
		case <-done:
			return calls, failed, slowest
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// subscribeAtOnce sends one Subscribe to Hall for each id at the same time.
// It returns their errors, and closes done when all have answered.
func (s *subscribingFans) subscribeAtOnce(userIDs []string) (errs []error, done <-chan struct{}) {
	errs = make([]error, len(userIDs))
	var wg sync.WaitGroup
	for i, id := range userIDs {
		wg.Go(func() {
			_, errs[i] = s.plans.Subscribe(context.Background(), id, entity.FollowPlanTierHall)
		})
	}
	all := make(chan struct{})
	go func() {
		wg.Wait()
		close(all)
	}()
	return errs, all
}

// servedOrStillRunning asserts that each Subscribe ended with the secret or
// because its run had not ended, and none for lack of a connection or a lock.
func servedOrStillRunning(t *testing.T, errs []error) {
	t.Helper()
	for _, err := range errs {
		if err == nil {
			continue
		}
		assert.NotErrorIs(t, err, usecase.ErrNoFreeConnection)
		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.ErrorContains(t, err, "the follow plan is still being started")
	}
}

// @spec components/infrastructure/backend/process/database-waits "Slow payment provider"
func TestStartFollowPlan_SlowPaymentProvider(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newSubscribingFans(t)
	s.slowProvider(t)
	ids := make([]string, 30)
	for i := range ids {
		ids[i] = s.fan(t, fmt.Sprintf("fan-%02d", i)).ID
	}
	other := s.fan(t, "other")

	errs, done := s.subscribeAtOnce(ids)
	calls, failed, slowest := s.otherCalls(other.ID, done)

	servedOrStillRunning(t, errs)
	assert.Empty(t, failed, "the other fan's calls")
	assert.Less(t, slowest, time.Second, "the other fan's calls do not wait for the payment provider")
	t.Logf("30 Subscribes against a provider that takes %s: %d calls of another fan meanwhile, slowest %s", providerDelay, calls, slowest)
	// Every run goes on after its caller left and stores its customer.
	require.Eventually(t, func() bool {
		for _, id := range ids {
			plan, err := s.stored.GetByUserID(ctx, id)
			if err != nil || plan.ProviderCustomerID == nil {
				return false
			}
		}
		return true
	}, time.Minute, 200*time.Millisecond)
}

// @spec components/infrastructure/backend/process/database-waits "One fan repeats a call"
// @spec components/usecase/follow-plan/subscribe "Subscribe twice at once"
// @spec components/usecase/follow-plan/subscribe "Payment provider answers late"
func TestStartFollowPlan_OneFanRepeatsACall(t *testing.T) {
	t.Parallel()
	s := newSubscribingFans(t)
	provider := s.slowProvider(t)
	fan, other := s.fan(t, "fan"), s.fan(t, "other")
	ids := make([]string, 20)
	for i := range ids {
		ids[i] = fan.ID
	}
	s.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_"+fan.ID).Return(&entity.FollowPlanSubscription{
		State: entity.FollowPlanSubscriptionPending, PaymentConfirmationSecret: "secret",
	}, nil).Maybe()

	errs, done := s.subscribeAtOnce(ids)
	calls, failed, slowest := s.otherCalls(other.ID, done)

	servedOrStillRunning(t, errs)
	assert.Empty(t, failed, "the other fan's calls")
	assert.Less(t, slowest, time.Second, "the other fan's calls do not wait for the payment provider")
	t.Logf("20 Subscribes of one fan: %d calls of another fan meanwhile, slowest %s", calls, slowest)
	assert.Equal(t, int32(1), provider.starts.Load(), "the fan's runs wait for each other")

	provider.answer()
	require.Eventually(t, func() bool { return provider.starts.Load() == 20 }, time.Minute, 200*time.Millisecond)
	assert.Equal(t, int32(1), provider.customers.Load(), "the later runs start with the customer the first stored")

	assert.ErrorContains(t, errors.Join(errs...), "the follow plan is still being started")
	secret, err := s.plans.Subscribe(t.Context(), fan.ID, entity.FollowPlanTierHall)
	require.NoError(t, err)
	assert.Equal(t, "secret", secret, "a Subscribe after the provider answered goes on with the subscription")
}

// The fan confirms a new address while Subscribe is writing the old one to the
// customer record. The change is applied after Subscribe's run, so the latest
// address is written last.
//
// @spec components/usecase/follow-plan/subscribe "Email changed while Subscribe runs"
// @spec components/infrastructure/backend/process/database-waits "Two changes of one fan"
func TestStartFollowPlan_EmailChangedMeanwhile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newSubscribingFans(t)
	fan := s.fan(t, "fan")
	const changed = "new-fan@example.com"

	var mu sync.Mutex
	var record []string
	write := func(email string) {
		mu.Lock()
		defer mu.Unlock()
		record = append(record, email)
	}
	written := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), record...)
	}
	s.subscriptions.EXPECT().StartSubscription(mock.Anything, fan.ID, entity.FollowPlanTierHall, (*string)(nil)).
		Return(&entity.StartedFollowPlanSubscription{
			ProviderCustomerID: "cus_1", ProviderSubscriptionID: "sub_1", PaymentConfirmationSecret: "secret",
		}, nil).Once()
	s.subscriptions.EXPECT().GetSubscription(mock.Anything, "sub_1").Return(&entity.FollowPlanSubscription{
		State: entity.FollowPlanSubscriptionPending, PaymentConfirmationSecret: "secret",
	}, nil).Once()
	s.identities.EXPECT().SetIdentityEmail(mock.Anything, fan.ProviderUserID, changed).Return(nil).Once()
	// Subscribe's write of the old address: the change is announced meanwhile.
	s.subscriptions.EXPECT().SetCustomerEmail(mock.Anything, "cus_1", fan.Email).
		RunAndReturn(func(_ context.Context, _, email string) error {
			s.verify(t, fan.ID, changed)
			assert.NoError(t, s.users.StartApplyEmailChange(ctx, "announcement-1", fan.ID))
			// Out of order, the change would be applied within this time and
			// then overwritten.
			time.Sleep(2 * time.Second)
			write(email)
			return nil
		}).Once()
	s.subscriptions.EXPECT().SetCustomerEmail(mock.Anything, "cus_1", changed).
		RunAndReturn(func(_ context.Context, _, email string) error {
			write(email)
			return nil
		}).Once()

	secret, err := s.plans.Subscribe(ctx, fan.ID, entity.FollowPlanTierHall)

	require.NoError(t, err)
	assert.Equal(t, "secret", secret)
	require.Eventually(t, func() bool { return len(written()) == 2 }, time.Minute, 100*time.Millisecond)
	assert.Equal(t, []string{fan.Email, changed}, written(), "the customer record ends with the latest email")
}
