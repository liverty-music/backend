package di_test

import (
	"context"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/pkg/config"
)

// newAPIPool returns a pool of conns connections with an API server's limits.
func newAPIPool(t *testing.T, conns int) *rdb.Database {
	t.Helper()
	database := testutil.NewDatabase(t)
	logger, err := logging.New()
	require.NoError(t, err)
	db, err := rdb.New(context.Background(), config.DatabaseConfig{
		Host: "localhost", Port: database.Port, Name: database.Name, User: "test-user", SSLMode: "disable", Schema: "app",
		MaxOpenConns: conns, MaxIdleConns: conns, ConnMaxLifetime: 1800, MaxConnIdleTime: 600, HealthCheckPeriod: 60,
	}, true, logger, di.APIPoolOptions()...)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	return db
}

// The pool of an API server waits 3 seconds for a connection. The other
// behaviours of the wait are tested in rdb.
func TestAPIPoolOptions_ConnectionWaitLimit(t *testing.T) {
	t.Parallel()
	// @spec components/infrastructure/backend/process/request-time-limits "No connection becomes free"
	db := newAPIPool(t, 1)
	// The call's own time, far over the limit on the wait.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	held, err := db.Pool.Acquire(ctx)
	require.NoError(t, err)
	defer held.Release()
	start := time.Now()

	var one int
	err = db.Pool.QueryRow(ctx, `SELECT 1`).Scan(&one)

	assert.ErrorIs(t, err, apperr.ErrUnavailable)
	assert.InDelta(t, 3*time.Second, time.Since(start), float64(1500*time.Millisecond))
}

// The pool of an API server waits 5 seconds for a lock. The behaviour is
// tested in rdb, with the same limit.
func TestAPIPoolOptions_LockWaitLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := newAPIPool(t, 1)

	var limit string
	require.NoError(t, db.Pool.QueryRow(ctx, `SELECT current_setting('lock_timeout')`).Scan(&limit))

	assert.Equal(t, "5s", limit)
}
