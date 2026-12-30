package server_test

import (
	"context"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	concertv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/concert/v1/concertv1connect"
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	concertv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/concert/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/grpchealth/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/liverty-music/backend/internal/adapter/rpc"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/auth"
	authmocks "github.com/liverty-music/backend/internal/infrastructure/auth/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/gcp/storage"
	"github.com/liverty-music/backend/internal/infrastructure/server"
	"github.com/liverty-music/backend/internal/testutil"
	usecasemocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// newBusyServer builds a fan Connect server over a pool of 2 connections whose
// concert list spends 0.2s on a connection: it can answer 10 calls a second.
func newBusyServer(t *testing.T) *httptest.Server {
	t.Helper()
	db := newAPIPool(t, testutil.NewDatabase(t).URL("app"), 2)
	return newFanServer(t, db, func(ctx context.Context, _ string) ([]*entity.Concert, error) {
		_, err := db.Exec(ctx, `SELECT pg_sleep(0.2)`)
		return nil, err
	})
}

// newAPIPool returns a pool of maxConns connections to url with the API's wait
// of 3s for one.
func newAPIPool(t *testing.T, url string, maxConns int32) *rdb.TracedPool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(url)
	require.NoError(t, err)
	cfg.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return rdb.NewTracedPool(pool, "test-db", "localhost", rdb.WithConnectionWaitLimit(3*time.Second))
}

// newFanServer builds a fan Connect server as di.InitializeApp does, over db,
// whose concert list runs listByArtist.
func newFanServer(t *testing.T, db *rdb.TracedPool,
	listByArtist func(context.Context, string) ([]*entity.Concert, error),
) *httptest.Server {
	t.Helper()
	logger, err := logging.New(logging.WithLevel(12))
	require.NoError(t, err)

	concertUC := usecasemocks.NewMockConcertUseCase(t)
	concertUC.EXPECT().ListByArtist(mock.Anything, mock.Anything).RunAndReturn(listByArtist)

	health := rpc.NewHealthCheckHandler(db, logger)
	serverCfg := config.ServerSettings{
		Host:              "127.0.0.1",
		HandlerTimeout:    30 * time.Second,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	srv := server.NewConnectServer(serverCfg, logger,
		auth.NewAuthFunc(authmocks.NewMockTokenValidator(t), auth.FanPublicProcedures()),
		newTestRateLimiter(t),
		func(s *connect.Server) { grpchealth.Register(s, health) },
		nil, nil,
		func(s *connect.Server) {
			concertv1connect.RegisterConcertServiceHandler(s, rpc.NewConcertHandler(
				concertUC, usecasemocks.NewMockUserUseCase(t), storage.NewSeriesImageURLBuilder(""), nil, logger))
		},
	)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

// sentCall is one call: when it was sent, how long its answer took and how it
// ended.
type sentCall struct {
	sent, took time.Duration
	err        error
}

// @spec components/infrastructure/backend/process/health-probes "Three times the load, then a normal load"
func TestConnectServer_RecoversFromOverload(t *testing.T) {
	t.Parallel()
	const (
		// The queue is full after 3s, so 10s of overload stand for 40s.
		overload = 10 * time.Second
		settle   = 10 * time.Second
		measured = 10 * time.Second
	)
	ts := newBusyServer(t)
	transport := connecthttp.NewTransport(ts.Client(), ts.URL)
	concerts := concertv1connect.NewConcertServiceClient(connect.NewClient(transport))
	probes := grpchealth.NewClient(connect.NewClient(transport))

	var (
		mu       sync.Mutex
		calls    []sentCall
		inFlight sync.WaitGroup
	)
	list := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		_, err := concerts.ListByArtist(ctx, &concertv1.ListByArtistRequest{
			ArtistId: &entityv1.ArtistId{Value: "019a0000-0000-7000-8000-0000000000b1"},
		})
		return err
	}
	// Two calls at once open both connections first. On a busy test server that
	// takes seconds, which are not part of the overload.
	var opening sync.WaitGroup
	for range 2 {
		opening.Go(func() { assert.NoError(t, list()) })
	}
	opening.Wait()

	start := time.Now()
	call := func() {
		sent := time.Since(start)
		err := list()
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, sentCall{sent: sent, took: time.Since(start) - sent, err: err})
	}
	sendUntil := func(end time.Duration, perSecond int) {
		ticker := time.NewTicker(time.Second / time.Duration(perSecond))
		defer ticker.Stop()
		for time.Since(start) < end {
			inFlight.Go(call)
			<-ticker.C
		}
	}

	stopProbes := make(chan struct{})
	var probing sync.WaitGroup
	probing.Go(func() {
		for {
			for _, service := range []string{rpc.LivenessService, ""} {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				res, err := probes.Check(ctx, &grpchealth.CheckRequest{Service: service})
				cancel()
				if assert.NoError(t, err, "probe %q after %s", service, time.Since(start)) {
					assert.Equal(t, grpchealth.StatusServing, res.Status, "probe %q after %s", service, time.Since(start))
				}
			}
			select {
			case <-stopProbes:
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	})

	sendUntil(overload, 30)                // 3 times what the server can answer
	sendUntil(overload+settle+measured, 5) // half of it
	inFlight.Wait()
	close(stopProbes)
	probing.Wait()

	var answeredUnderLoad, failedAfter int
	var after []time.Duration
	answeredIn := map[int]bool{} // the 2s spans of the overload with an answer
	for _, c := range calls {
		if done := c.sent + c.took; c.err == nil && done < overload {
			answeredUnderLoad++
			answeredIn[int(done/(2*time.Second))] = true
		}
		if c.sent >= overload+settle {
			after = append(after, c.took)
			if c.err != nil {
				failedAfter++
			}
		}
	}
	assert.Greater(t, answeredUnderLoad, 70, "of the 100 the connections can answer in the overload")
	assert.Len(t, answeredIn, int(overload/(2*time.Second)), "answered throughout the overload")
	require.NotEmpty(t, after)
	assert.Less(t, failedAfter*100, len(after), "fewer than 1%% of %d calls fail", len(after))
	slices.Sort(after)
	p95 := after[(len(after)*95+99)/100-1]
	assert.LessOrEqual(t, p95, time.Second, "95%% of the calls are answered within 1s")
	t.Logf("answered under load %d; after it %d calls, %d failed, p95 %s", answeredUnderLoad, len(after), failedAfter, p95)
}
