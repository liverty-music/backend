package rdb_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lockWaiters returns how many backends of the test's database wait for a
// lock.
func lockWaiters(t *testing.T, db *rdb.Database) int {
	t.Helper()
	return queryCount(t, db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`)
}

// waitForLockWaiters waits until n backends of the test's database wait for a
// lock.
func waitForLockWaiters(t *testing.T, db *rdb.Database, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return lockWaiters(t, db) >= n }, 10*time.Second, 5*time.Millisecond,
		"%d backends wait for a lock", n)
}

// holdStockLock takes the stock's row lock in a transaction of its own, as a
// checkout start or commit of the stock holds it, and returns the function
// that ends that transaction.
func holdStockLock(t *testing.T, db *rdb.Database, id entity.TicketStockID) (release func()) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	_, err = tx.Exec(ctx, `SELECT 1 FROM ticket_stocks WHERE id = $1 FOR UPDATE`, string(id))
	require.NoError(t, err)
	return func() { require.NoError(t, tx.Commit(ctx)) }
}

// holdingAtDatabaseNow reports whether the Checkout's hold has not lapsed by
// the database's clock.
func holdingAtDatabaseNow(t *testing.T, db *rdb.Database, id entity.CheckoutID) bool {
	t.Helper()
	var holding bool
	require.NoError(t, db.Pool.QueryRow(context.Background(),
		`SELECT hold_expire_time > clock_timestamp() FROM checkouts WHERE id = $1`, string(id)).Scan(&holding))
	return holding
}

// A fan holds the last 2 tickets until 500 ms from now. Their commit is called
// before that, but waits for the stock's lock, which is held past the expiry
// while another fan's start for the same 2 tickets is queued before the
// commit. The start counts the hold as lapsed and holds the tickets, so the
// commit must report NotHeld.
//
// @spec components/entity/checkout/commit "Hold lapses while another fan starts a checkout"
func TestCheckoutRepository_HoldLapsesWhileAnotherFanStarts(t *testing.T) {
	t.Parallel()
	db := newTestDBWithPool(t, 8)
	repo := rdb.NewCheckoutRepository(db, testAnnouncer)
	ctx := context.Background()

	f := seedStock(t, db, entity.TicketSaleMethodFirstCome, 2, 4)
	first, err := repo.GetOrCreateHeld(ctx, f.ID, f.SaleID, nextFan(t, db), 2, nil)
	require.NoError(t, err)
	second := nextFan(t, db)

	release := holdStockLock(t, db, f.ID)
	var wg sync.WaitGroup
	var started *entity.Checkout
	var startErr, commitErr error
	var outcome entity.CommitOutcome
	wg.Go(func() { started, startErr = repo.GetOrCreateHeld(ctx, f.ID, f.SaleID, second, 2, nil) })
	waitForLockWaiters(t, db, 1)

	// Long enough for the commit to queue for the lock on a loaded machine.
	setHoldExpiry(t, db, first.ID, 500*time.Millisecond)
	wg.Go(func() { outcome, commitErr = repo.Commit(ctx, first.ID) })
	waitForLockWaiters(t, db, 2)
	require.True(t, holdingAtDatabaseNow(t, db, first.ID), "the commit is called before the expiry")

	require.Eventually(t, func() bool { return !holdingAtDatabaseNow(t, db, first.ID) }, 5*time.Second, 10*time.Millisecond)
	release()
	wg.Wait()

	require.NoError(t, startErr)
	require.NoError(t, commitErr)
	assert.Equal(t, entity.CommitOutcomeNotHeld, outcome, "the lapsed hold is not committed")
	got, err := repo.Get(ctx, first.ID)
	require.NoError(t, err)
	assert.Equal(t, entity.CheckoutStatusHeld, got.Status, "nothing changes")
	assert.Nil(t, got.CommitTime)
	assert.Equal(t, entity.CheckoutStatusHeld, started.Status, "the other fan holds the tickets")
	sold, held := stockCountsNow(t, db, f.ID)
	assert.LessOrEqual(t, sold+held, 2, "the stock is never oversold")
}

// A fan's commit of the last 2 tickets and another fan's start for them wait
// for the stock's lock, the commit first, while the hold still runs. The
// start is judged after the commit it waited for, so it counts the 2 tickets
// as sold.
//
// @spec components/entity/checkout/get-or-create-held "Start judged after a commit it waited for"
func TestCheckoutRepository_StartJudgedAfterACommitItWaitedFor(t *testing.T) {
	t.Parallel()
	db := newTestDBWithPool(t, 8)
	repo := rdb.NewCheckoutRepository(db, testAnnouncer)
	ctx := context.Background()

	f := seedStock(t, db, entity.TicketSaleMethodFirstCome, 2, 4)
	first, err := repo.GetOrCreateHeld(ctx, f.ID, f.SaleID, nextFan(t, db), 2, nil)
	require.NoError(t, err)
	setHoldExpiry(t, db, first.ID, 500*time.Millisecond)
	second := nextFan(t, db)

	release := holdStockLock(t, db, f.ID)
	var wg sync.WaitGroup
	var startErr, commitErr error
	var outcome entity.CommitOutcome
	wg.Go(func() { outcome, commitErr = repo.Commit(ctx, first.ID) })
	waitForLockWaiters(t, db, 1)
	wg.Go(func() { _, startErr = repo.GetOrCreateHeld(ctx, f.ID, f.SaleID, second, 2, nil) })
	waitForLockWaiters(t, db, 2)
	release()
	wg.Wait()

	require.NoError(t, commitErr)
	assert.Equal(t, entity.CommitOutcomeCommitted, outcome)
	assert.ErrorIs(t, startErr, apperr.ErrResourceExhausted, "the start counts the committed tickets as sold")

	// Once the hold's expiry has passed, the 2 tickets still count as sold.
	require.Eventually(t, func() bool { return !holdingAtDatabaseNow(t, db, first.ID) }, 5*time.Second, 10*time.Millisecond)
	sold, held := stockCountsNow(t, db, f.ID)
	assert.Equal(t, 2, sold)
	assert.Equal(t, 0, held)
	rows, err := db.Pool.Query(ctx, `SELECT o.user_id FROM orders o WHERE o.ticket_stock_id = $1 AND o.user_id = $2`, string(f.ID), string(second))
	require.NoError(t, err)
	others, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Empty(t, others, "the other fan holds nothing")
}
