package di_test

import (
	"context"
	"encoding/base64"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/config"
)

// The reads that calls of an API server share end when SERVER_HANDLER_TIMEOUT
// does, as a call does.
func TestAPICatalogue_SharedReadsEndWithTheCallTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := newAPIPool(t, 2)
	logger, err := logging.New()
	require.NoError(t, err)
	cfg := &config.ServerConfig{}
	cfg.Environment = "local"
	cfg.Server.HandlerTimeout = time.Second
	cfg.EmailVerification.CodeKey = base64.StdEncoding.EncodeToString(make([]byte, 32))
	artists, concerts, closeCatalogue, err := di.APICatalogue(ctx, cfg, db, logger)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, closeCatalogue()) })

	// A read of either table waits as long as this transaction goes on.
	tx, err := db.Pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, tx.Rollback(ctx)) })
	_, err = tx.Exec(ctx, `LOCK TABLE artists, events IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)

	reads := map[string]func(context.Context) error{
		"the top artists": func(ctx context.Context) error {
			_, err := artists.ListTop(ctx, "Japan", "", 10)
			return err
		},
		"a list by artist": func(ctx context.Context) error {
			_, err := concerts.ListByArtist(ctx, entity.NewID())
			return err
		},
	}
	for name, read := range reads {
		// The call's own time, far over the configured one. The API's lock
		// wait limit of 5 seconds is over it too.
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		start := time.Now()

		err := read(ctx)

		cancel()
		assert.ErrorIs(t, err, apperr.ErrUnavailable, name)
		assert.InDelta(t, time.Second, time.Since(start), float64(time.Second), name)
	}
}
