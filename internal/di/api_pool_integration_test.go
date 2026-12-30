package di_test

import (
	"context"
	"testing"

	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/pkg/config"
)

// The pool of an API server waits 5 seconds for a lock. The behaviour is
// tested in rdb, with the same limit.
func TestAPIPoolOptions_LockWaitLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := testutil.NewDatabase(t)
	logger, err := logging.New()
	require.NoError(t, err)
	db, err := rdb.New(ctx, config.DatabaseConfig{
		Host: "localhost", Port: database.Port, Name: database.Name, User: "test-user", SSLMode: "disable", Schema: "app",
		MaxOpenConns: 1, MaxIdleConns: 1, ConnMaxLifetime: 1800, MaxConnIdleTime: 600, HealthCheckPeriod: 60,
	}, true, logger, di.APIPoolOptions()...)
	require.NoError(t, err)
	defer func() { assert.NoError(t, db.Close()) }()

	var limit string
	require.NoError(t, db.Pool.QueryRow(ctx, `SELECT current_setting('lock_timeout')`).Scan(&limit))

	assert.Equal(t, "5s", limit)
}
