package rdb_test

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/testutil/dbproxy"
)

// apiLockWait is the limit production gives the API servers
// (internal/di, apiLockWaitLimit).
const apiLockWait = 5 * time.Second

// connectionSettings reads the limits of a connection of db from the server.
func connectionSettings(t *testing.T, db *rdb.Database) (idle, check, lock string) {
	t.Helper()
	require.NoError(t, db.Pool.QueryRow(context.Background(), `SELECT current_setting('idle_in_transaction_session_timeout'),
		current_setting('client_connection_check_interval'), current_setting('lock_timeout')`).Scan(&idle, &check, &lock))
	return idle, check, lock
}

func TestNew_ConnectionLimits(t *testing.T) {
	t.Parallel()
	clone := testutil.NewDatabase(t)

	t.Run("a workflow worker or a job limits what it holds and not how long it waits", func(t *testing.T) {
		t.Parallel()
		idle, check, lock := connectionSettings(t, openTestDB(t, clone, 1))

		assert.Equal(t, []string{"1min", "5s", "0"}, []string{idle, check, lock})
	})

	t.Run("the lock wait limit adds the limit on waiting", func(t *testing.T) {
		t.Parallel()
		idle, check, lock := connectionSettings(t, openTestDB(t, clone, 1, rdb.WithLockWaitLimit(apiLockWait)))

		assert.Equal(t, []string{"1min", "5s", "5s"}, []string{idle, check, lock})
	})

	t.Run("the start-up log line names what the server reports", func(t *testing.T) {
		t.Parallel()
		var logs bytes.Buffer
		logger, err := logging.New(logging.WithWriter(&logs), logging.WithFormat(logging.FormatJSON))
		require.NoError(t, err)

		db, err := rdb.New(context.Background(), testDBConfig(clone, 1), true, logger, rdb.WithConnectionParameter("lock_timeout", "120000"))
		require.NoError(t, err)
		defer func() { assert.NoError(t, db.Close()) }()

		// The configuration says 120000 and 60000ms; the server answers in
		// its own form.
		assert.Contains(t, logs.String(), `"lock_timeout":"2min"`)
		assert.Contains(t, logs.String(), `"idle_in_transaction_session_timeout":"1min"`)
		assert.Contains(t, logs.String(), `"client_connection_check_interval":"5s"`)
	})
}

// lockUserElsewhere locks the user's row in a transaction of a connection of
// its own, as another process does, until release is called or the test ends.
// Another goroutine may call release; the test does not end before it is done.
func lockUserElsewhere(t *testing.T, clone testutil.TestDatabase, userID string) (release func()) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, clone.URL("app"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(ctx) })
	tx, err := conn.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, userID)
	require.NoError(t, err)
	release = sync.OnceFunc(func() { assert.NoError(t, tx.Rollback(ctx)) })
	t.Cleanup(release)
	return release
}

// renameUser changes the user's full name, the column these tests write, under the User's lock.
func renameUser(ctx context.Context, db *rdb.Database, userID, name string) error {
	return rdb.NewTransactor(db).LockUser(ctx, entity.UserID(userID), func(ctx context.Context) error {
		_, err := db.Pool.Exec(ctx, `UPDATE users SET full_name = $2 WHERE id = $1`, userID, name)
		return err
	})
}

func userName(t *testing.T, db *rdb.Database, userID string) string {
	t.Helper()
	var name string
	require.NoError(t, db.Pool.QueryRow(context.Background(), `SELECT full_name FROM users WHERE id = $1`, userID).Scan(&name))
	return name
}

func TestConnectionLimits_StuckProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clone := testutil.NewDatabase(t)
	other := openTestDB(t, clone, 2)
	// Production's 60 seconds, checked by TestNew_ConnectionLimits, shortened.
	const limit = time.Second
	stuck := openTestDB(t, clone, 1, rdb.WithConnectionParameter("idle_in_transaction_session_timeout", limit.String()))

	users := rdb.NewUserRepository(stuck, testAnnouncer)
	userID := seedUser(t, other, "stuck@example.com", "stuck")
	goOn := make(chan struct{})
	locked := make(chan struct{})
	ended := make(chan error, 1)
	go func() {
		ended <- rdb.NewTransactor(stuck).LockUser(ctx, entity.UserID(userID), func(ctx context.Context) error {
			if _, err := stuck.Pool.Exec(ctx, `UPDATE users SET full_name = 'half' WHERE id = $1`, userID); err != nil {
				return err
			}
			close(locked)
			<-goOn
			_, err := users.Get(ctx, userID)
			return err
		})
	}()
	select {
	case <-locked:
	case err := <-ended:
		require.NoError(t, err, "the process gets the lock")
		t.FailNow()
	}

	// @spec components/infrastructure/backend/process/database-waits "Process stuck in the middle of a change"
	waitCtx, cancel := context.WithTimeout(ctx, 10*limit)
	defer cancel()
	err := renameUser(waitCtx, other, userID, "after")
	close(goOn)
	require.NoError(t, err, "the lock is released without the stuck process")

	// @spec components/infrastructure/backend/process/database-waits "Process goes on after the limit"
	require.ErrorIs(t, <-ended, apperr.ErrUnavailable)
	assert.Equal(t, "after", userName(t, other, userID), "nothing of the ended change is stored")
}

// @spec components/infrastructure/backend/process/database-waits "Process killed during a statement"
func TestConnectionLimits_KilledProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clone := testutil.NewDatabase(t)
	other := openTestDB(t, clone, 2)
	userID := seedUser(t, other, "killed@example.com", "killed")

	// The proxy closes the connections without a cancel request, as the end of
	// a killed process does.
	proxy := dbproxy.Start(t, clone.Port)
	through := clone
	through.Port = proxy.Port()
	killed := openTestDB(t, through, 1)
	ended := make(chan error, 1)
	go func() {
		ended <- rdb.NewTransactor(killed).LockUser(ctx, entity.UserID(userID), func(ctx context.Context) error {
			_, err := killed.Pool.Exec(ctx, `SELECT pg_sleep(60)`)
			return err
		})
	}()
	const sleeping = `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND state = 'active' AND query LIKE '%pg_sleep(60)%' AND pid <> pg_backend_pid()`
	running := func() (n int) {
		if err := other.Pool.QueryRow(ctx, sleeping).Scan(&n); err != nil {
			return -1
		}
		return n
	}
	require.Eventually(t, func() bool { return running() == 1 }, 10*time.Second, 20*time.Millisecond, "the statement runs")

	proxy.Stop()
	start := time.Now()
	waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := renameUser(waitCtx, other, userID, "after")

	require.NoError(t, err, "the lock is released")
	assert.Less(t, time.Since(start), 10*time.Second)
	assert.Zero(t, running(), "the statement is stopped")
	assert.Error(t, <-ended)
}

func TestConnectionLimits_LockWait(t *testing.T) {
	t.Parallel()
	// Without its limit a call waits for as long as the lock is held. Each
	// subtest starts the time itself: one that waits for its turn to run in
	// parallel has not begun.
	bounded := func(t *testing.T) context.Context {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		t.Cleanup(cancel)
		return ctx
	}
	clone := testutil.NewDatabase(t)
	api := openTestDB(t, clone, 4, rdb.WithLockWaitLimit(apiLockWait))

	// @spec components/infrastructure/backend/process/database-waits "Record locked for longer than the limit"
	t.Run("a call gives up a lock after 5 seconds", func(t *testing.T) {
		t.Parallel()
		ctx := bounded(t)
		userID := seedUser(t, api, "long@example.com", "long")
		require.NoError(t, renameUser(ctx, api, userID, "before"))
		release := lockUserElsewhere(t, clone, userID)
		start := time.Now()

		callCtx, cancelCall := context.WithTimeout(ctx, 4*apiLockWait)
		defer cancelCall()
		err := renameUser(callCtx, api, userID, "after")
		waited := time.Since(start)

		release()
		require.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.GreaterOrEqual(t, waited, apiLockWait)
		assert.Equal(t, "before", userName(t, api, userID))
	})

	// The creation of an entry limits its statements to 10 seconds; the shorter
	// limit of the connection ends its wait for a lock.
	t.Run("an entry creation gives up a lock after 5 seconds too", func(t *testing.T) {
		t.Parallel()
		ctx := bounded(t)
		tx, err := api.Pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		require.NoError(t, rdb.BoundEntryCreation(ctx, tx, "10s", "failed", nil))

		var lock, statement string
		require.NoError(t, tx.QueryRow(ctx, `SELECT current_setting('lock_timeout'), current_setting('statement_timeout')`).Scan(&lock, &statement))

		assert.Equal(t, []string{"5s", "10s"}, []string{lock, statement})
	})

	// @spec components/infrastructure/backend/process/database-waits "Lock released in time"
	t.Run("a call goes on when the lock is released", func(t *testing.T) {
		t.Parallel()
		ctx := bounded(t)
		userID := seedUser(t, api, "short@example.com", "short")
		release := lockUserElsewhere(t, clone, userID)
		released := time.AfterFunc(time.Second, release)
		defer released.Stop()

		require.NoError(t, renameUser(ctx, api, userID, "after"))

		assert.Equal(t, "after", userName(t, api, userID))
	})

	// @spec components/infrastructure/backend/process/database-waits "Workflow step waits for a lock"
	t.Run("a workflow step waits until the lock is released", func(t *testing.T) {
		t.Parallel()
		ctx := bounded(t)
		// The pool as the workflow worker opens it: without a wait limit.
		worker := openTestDB(t, clone, 1)
		userID := seedUser(t, api, "step@example.com", "step")
		release := lockUserElsewhere(t, clone, userID)
		released := time.AfterFunc(apiLockWait+time.Second, release)
		defer released.Stop()
		start := time.Now()

		require.NoError(t, renameUser(ctx, worker, userID, "after"))

		assert.GreaterOrEqual(t, time.Since(start), apiLockWait+time.Second)
		assert.Equal(t, "after", userName(t, api, userID))
	})
}
