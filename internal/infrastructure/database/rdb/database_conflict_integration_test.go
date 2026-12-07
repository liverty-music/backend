package rdb_test

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Two transactions each write one row and then the other's, in opposite
// order, so PostgreSQL finds a deadlock and rolls one of them back. The
// victim's error, as the repositories pass it through toAppErr, is
// Unavailable, and none of the victim's writes is stored: both rows hold the
// winner's value.
//
// @spec components/infrastructure/backend/process/database-conflicts "RPC loses a deadlock"
func TestToAppErr_DeadlockVictimIsUnavailableAndStoresNothing(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()

	_, err := db.Pool.Exec(ctx, `CREATE TABLE deadlock_rows (id int PRIMARY KEY, writer text NOT NULL)`)
	require.NoError(t, err)
	_, err = db.Pool.Exec(ctx, `INSERT INTO deadlock_rows VALUES (1, 'none'), (2, 'none')`)
	require.NoError(t, err)

	// Each writer locks its first row, waits until the other holds its own,
	// and then asks for the other's.
	var firstLocked sync.WaitGroup
	firstLocked.Add(2)
	write := func(name string, first, second int) error {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		set := func(id int) error {
			_, err := tx.Exec(ctx, `UPDATE deadlock_rows SET writer = $1 WHERE id = $2`, name, id)
			return err
		}
		err = set(first)
		firstLocked.Done()
		if err != nil {
			return err
		}
		firstLocked.Wait()
		if err := set(second); err != nil {
			return rdb.ToAppErr(err, "failed to write")
		}
		return tx.Commit(ctx)
	}

	errs := make(map[string]error, 2)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, w := range []struct {
		name          string
		first, second int
	}{{"a", 1, 2}, {"b", 2, 1}} {
		wg.Go(func() {
			err := write(w.name, w.first, w.second)
			mu.Lock()
			defer mu.Unlock()
			errs[w.name] = err
		})
	}
	wg.Wait()

	var winner, victim string
	switch {
	case errs["a"] == nil && errs["b"] != nil:
		winner, victim = "a", "b"
	case errs["b"] == nil && errs["a"] != nil:
		winner, victim = "b", "a"
	default:
		t.Fatalf("want exactly one deadlock victim, got a=%v b=%v", errs["a"], errs["b"])
	}
	assert.ErrorIs(t, errs[victim], apperr.ErrUnavailable, "the victim fails with Unavailable")
	assert.NotErrorIs(t, errs[victim], apperr.ErrAborted)

	rows, err := db.Pool.Query(ctx, `SELECT writer FROM deadlock_rows ORDER BY id`)
	require.NoError(t, err)
	writers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Equal(t, []string{winner, winner}, writers, "nothing the victim wrote is stored")
}
