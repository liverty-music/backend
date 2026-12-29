package server_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// @spec components/infrastructure/backend/process/request-time-limits "The caller's time ends during a query"
func TestConnectServer_AnswersDeadlineExceededWhenTheCallersTimeEnds(t *testing.T) {
	t.Parallel()
	url := testutil.NewDatabase(t).URL("app")

	// Another transaction holds the table the call reads.
	// Setup: it must not fail on a slow machine that takes long to connect.
	setup, cancel := usecase.MustFinish(context.Background(), time.Minute)
	defer cancel()
	blocker, err := newAPIPool(t, url, 1).Begin(setup)
	require.NoError(t, err)
	t.Cleanup(func() { _ = blocker.Rollback(context.Background()) })
	_, err = blocker.Exec(context.Background(), `LOCK TABLE artists IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)

	db := newAPIPool(t, url, 2)
	artists := rdb.NewArtistRepository(&rdb.Database{Pool: db}, nil)
	ts := newFanServer(t, db, func(ctx context.Context, artistID string) ([]*entity.Concert, error) {
		_, err := artists.Get(ctx, artistID)
		return nil, err
	})

	// The request as an app sends it: only the server ends the call, so the
	// answer read here is the one the load balancer records.
	req, err := http.NewRequest(http.MethodPost,
		ts.URL+"/liverty_music.rpc.concert.v1.ConcertService/ListByArtist",
		strings.NewReader(`{"artistId":{"value":"019a0000-0000-7000-8000-0000000000b1"}}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("Connect-Timeout-Ms", "1000")
	client := &http.Client{Timeout: 20 * time.Second}

	res, err := client.Do(req)

	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusGatewayTimeout, res.StatusCode)
	assert.Contains(t, string(body), `"deadline_exceeded"`)
}
