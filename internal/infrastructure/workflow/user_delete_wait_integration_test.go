package workflow_test

import (
	"context"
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
	"github.com/stretchr/testify/require"
)

// afterStart is the API's workflow client whose database changes right after
// it started a run, before the wait for it.
type afterStart struct {
	usecase.Workflows
	then func()
}

func (a afterStart) Start(ctx context.Context, name, id string, input any, opts ...usecase.StartOption) error {
	err := a.Workflows.Start(ctx, name, id, input, opts...)
	if err == nil {
		a.then()
	}
	return err
}

// waitingDeletion is a fan's account deletion through an API server, with its
// pool, its wait limit and its workflow client, and a worker of its own pool.
type waitingDeletion struct {
	dsn        string
	apiPool    *rdb.TracedPool
	identities *failingIdentities
	fan        *entity.User
	// users reads the Users outside the API's pool.
	users entity.UserRepository
	// api is built by start.
	start func(then func()) usecase.UserUseCase
}

func newWaitingDeletion(t *testing.T) *waitingDeletion {
	t.Helper()
	ctx := context.Background()
	dsn := testutil.NewDatabase(t).URL("app")
	logger, _ := newLogger(t)
	announcer := messaging.NewAnnouncer(pb.NewAnnouncementEncoder())

	open := func(maxConns int, opts ...rdb.PoolOption) *rdb.Database {
		parsed, err := pgx.ParseConfig(dsn)
		require.NoError(t, err)
		db, err := rdb.New(ctx, config.DatabaseConfig{
			Host: parsed.Host, Port: int(parsed.Port), Name: parsed.Database, User: parsed.User,
			SSLMode: "disable", Schema: "app", MaxOpenConns: maxConns, MaxIdleConns: 1,
			ConnMaxLifetime: 1800, MaxConnIdleTime: 600, HealthCheckPeriod: 60,
		}, true, logger, opts...)
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	workerDB := open(4)
	users := rdb.NewUserRepository(workerDB, announcer)
	fan, err := users.Create(ctx, storyFan("zitadel-fan-1"))
	require.NoError(t, err)

	apiDB := open(2, rdb.WithConnectionWaitLimit(3*time.Second))
	blockerReads := func(db *rdb.Database) usecase.DeletionBlockerReads {
		return usecase.DeletionBlockerReads{
			Tickets:        rdb.NewTicketRepository(db, announcer),
			Events:         rdb.NewEventRepository(db),
			ResaleListings: rdb.NewResaleListingRepository(db, announcer),
			LotteryEntries: rdb.NewLotteryEntryRepository(db, announcer),
			ResaleEntries:  rdb.NewResaleEntryRepository(db, announcer),
			Checkouts:      rdb.NewCheckoutRepository(db, announcer),
			Orders:         repository.NewOrderRepository(rdb.NewOrderRepository(db), payment.NewNoopOrderPayments(logger)),
			Now:            time.Now,
		}
	}
	identities := &failingIdentities{}
	followPlans := usecase.FollowPlanEnding{Plans: rdb.NewFollowPlanRepository(workerDB), Subscriptions: entitymocks.NewMockFollowPlanSubscriptions(t)}
	worker := usecase.NewUserUseCase(users, nil, blockerReads(workerDB), nil, nil, nil, identities, usecase.PasskeyMailers{}, followPlans, usecase.EmailChangePorts{}, nil, time.Now, logger)
	startWorker(t, dsn, func(rt *workflow.Runtime) {
		workflow.Register(rt, usecase.WorkflowDeleteUser, worker.RunDeleteUser)
		workflow.Register(rt, usecase.WorkflowForgetRemovedIdentity, worker.RunForgetRemovedIdentity)
	})

	return &waitingDeletion{
		dsn: dsn, apiPool: apiDB.Pool, identities: identities, fan: fan, users: users,
		start: func(then func()) usecase.UserUseCase {
			client := afterStart{Workflows: workflow.NewProcessClient(apiDB), then: then}
			return usecase.NewUserUseCase(rdb.NewUserRepository(apiDB, announcer), nil, blockerReads(apiDB), client,
				nil, nil, nil, usecase.PasskeyMailers{}, usecase.FollowPlanEnding{}, usecase.EmailChangePorts{}, nil, time.Now, logger)
		},
	}
}

// @spec components/infrastructure/backend/process/request-time-limits "Waiting for a workflow that is running"
// @spec components/usecase/user/delete "Busy database during the wait"
func TestUserDelete_BusyDatabaseDuringTheWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newWaitingDeletion(t)
	s.identities.failing.Store(true) // the removal is still running when the wait ends

	var held []*rdb.Conn
	release := func() {
		for _, c := range held {
			c.Release()
		}
		held = nil
	}
	t.Cleanup(release)
	api := s.start(func() {
		// Setup: taken without the API's wait limit, which a slow machine can
		// reach while it is still making a connection.
		setup, cancel := usecase.MustFinish(ctx, time.Minute)
		defer cancel()
		for range s.apiPool.Raw().Config().MaxConns {
			conn, err := s.apiPool.Acquire(setup)
			require.NoError(t, err)
			held = append(held, conn)
		}
	})
	start := time.Now()

	err := api.Delete(ctx, s.fan.ID)

	require.NoError(t, err)
	assert.GreaterOrEqual(t, time.Since(start), 5*time.Second, "the call waits for the run as long as for any")

	release()
	s.identities.failing.Store(false)
	require.Eventually(t, s.identities.removed.Load, waitLimit, 100*time.Millisecond, "the removal goes on")
	_, err = s.users.Get(ctx, s.fan.ID)
	assert.ErrorIs(t, err, apperr.ErrNotFound)
}

// @spec components/usecase/user/delete "Unreachable database during the wait"
func TestUserDelete_UnreachableDatabaseDuringTheWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newWaitingDeletion(t)

	// A connection to another database of the server, which can refuse
	// connections to the test's and end the ones the API has.
	cfg, err := pgx.ParseConfig(s.dsn)
	require.NoError(t, err)
	name := cfg.Database
	cfg.Database = "postgres"
	admin, err := pgx.ConnectConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(ctx)) })
	allow := func(allowed bool) {
		value := "false"
		if allowed {
			value = "true"
		}
		_, err := admin.Exec(ctx, "ALTER DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH ALLOW_CONNECTIONS "+value)
		require.NoError(t, err)
	}
	t.Cleanup(func() { allow(true) })
	api := s.start(func() {
		allow(false)
		_, err := admin.Exec(ctx,
			`SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`,
			name)
		require.NoError(t, err)
	})

	err = api.Delete(ctx, s.fan.ID)

	assert.ErrorIs(t, err, apperr.ErrUnavailable)
}
