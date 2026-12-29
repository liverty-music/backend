package rpc_test

// The readiness check over a real pool of 2 connections, as the fan API has in
// production. Each test scales production's times (a wait of 3s for a
// connection, a database check of 10s whose result answers for 5s, a call of
// 30s) down by the factor its comment names.

import (
	"context"
	"sync"
	"testing"
	"time"

	"connectrpc.com/grpchealth/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/liverty-music/backend/internal/adapter/rpc"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/testutil/dbproxy"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// times are production's readiness and connection times, scaled down.
type times struct{ waitLimit, checkTimeout, ttl, call time.Duration }

func scaled(by int) times {
	d := time.Duration(by)
	return times{
		waitLimit:    3 * time.Second / d,
		checkTimeout: 10 * time.Second / d,
		ttl:          5 * time.Second / d,
		call:         30 * time.Second / d,
	}
}

// pingRecorder records how each database check of the handler ended.
type pingRecorder struct {
	db   rpc.DBPinger
	mu   sync.Mutex
	errs []error
}

func (r *pingRecorder) Ping(ctx context.Context) error {
	err := r.db.Ping(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errs = append(r.errs, err)
	return err
}

func (r *pingRecorder) results() []error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]error(nil), r.errs...)
}

// readyServer returns a pool of 2 connections on url and a readiness check
// over it that has reported ready once.
func readyServer(t *testing.T, url string, at times) (*rdb.TracedPool, *rpc.HealthCheckHandler, *pingRecorder) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(url)
	require.NoError(t, err)
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	tp := rdb.NewTracedPool(pool, "test-db", "localhost", rdb.WithConnectionWaitLimit(at.waitLimit))
	logger, err := logging.New()
	require.NoError(t, err)
	recorder := &pingRecorder{db: tp}
	h := rpc.NewHealthCheckHandler(recorder, logger)
	h.SetTimes(at.ttl, at.checkTimeout)
	require.Equal(t, grpchealth.StatusServing, check(t, context.Background(), h, ""))
	return tp, h, recorder
}

// callsArrive sends a call that runs query every interval, each with the time
// of one call, until stop, which cancels them and waits for them.
func callsArrive(t *testing.T, tp *rdb.TracedPool, every, timeout time.Duration, query string) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var calls sync.WaitGroup
	calls.Go(func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			calls.Go(func() {
				call, done := context.WithTimeout(ctx, timeout)
				defer done()
				// A call may fail: the server takes more than it can answer.
				_, _ = tp.Exec(call, query)
			})
			select {
			case <-ticker.C:
			case <-ctx.Done():
				return
			}
		}
	})
	stop = func() {
		cancel()
		calls.Wait()
	}
	t.Cleanup(stop)
	return stop
}

// probe asks for readiness every 100ms for period and returns the answers.
func probe(t *testing.T, h *rpc.HealthCheckHandler, period time.Duration) (answers []grpchealth.Status) {
	t.Helper()
	for start := time.Now(); time.Since(start) < period; time.Sleep(100 * time.Millisecond) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		answers = append(answers, check(t, ctx, h, ""))
		cancel()
	}
	return answers
}

// @spec components/infrastructure/backend/process/health-probes "Every database connection in use"
func TestHealthCheckHandler_ReadyUnderThreeTimesTheLoad(t *testing.T) {
	t.Parallel()
	at := scaled(10)
	// 2 connections answer 40 queries of 50ms a second; 120 arrive.
	tp, h, recorder := readyServer(t, testutil.NewDatabase(t).URL("app"), at)
	callsArrive(t, tp, time.Second/120, at.call, `SELECT pg_sleep(0.05)`)

	answers := probe(t, h, 4*time.Second) // 40s

	assert.NotContains(t, answers, grpchealth.StatusNotServing)
	results := recorder.results()
	assert.Greater(t, len(results), 3, "checks ran during the load")
	for _, err := range results {
		assert.NoError(t, err, "the database answered every check, though calls wait for a connection")
	}
}

// @spec components/infrastructure/backend/process/health-probes "Long queries hold every connection"
func TestHealthCheckHandler_ReadyWhileLongQueriesHoldEveryConnection(t *testing.T) {
	t.Parallel()
	at := scaled(10)
	tp, h, recorder := readyServer(t, testutil.NewDatabase(t).URL("app"), at)
	var queries sync.WaitGroup
	for range 2 {
		queries.Go(func() {
			_, err := tp.Exec(context.Background(), `SELECT pg_sleep(2)`) // 20s
			assert.NoError(t, err)
		})
	}
	require.Eventually(t, func() bool { return tp.Raw().Stat().AcquiredConns() == 2 }, time.Second, time.Millisecond)

	answers := probe(t, h, 2*time.Second)
	queries.Wait()

	assert.NotContains(t, answers, grpchealth.StatusNotServing)
	var refused int
	for _, err := range recorder.results() {
		if err != nil {
			assert.ErrorIs(t, err, usecase.ErrNoFreeConnection)
			refused++
		}
	}
	assert.Positive(t, refused, "a check ended without a connection")
}

// The database stops answering: the connections stay open and nothing comes
// back on them, so the calls that hold them end only with their own time, and
// the pool then takes 15s to close each one.
//
// @spec components/infrastructure/backend/process/health-probes "Database lost while every connection is in use"
func TestHealthCheckHandler_NotReadyWhenTheDatabaseIsLostUnderLoad(t *testing.T) {
	t.Parallel()
	at := scaled(5)
	clone := testutil.NewDatabase(t)
	proxy := dbproxy.Start(t, clone.Port)
	through := clone
	through.Port = proxy.Port()
	tp, h, _ := readyServer(t, through.URL("app"), at)
	// More calls than the 2 connections answer, so that both are held. The query
	// is short, so that the server is not left running it when the test ends.
	stop := callsArrive(t, tp, 100*time.Millisecond, at.call, `SELECT pg_sleep(0.5)`)
	// Before the pool closes, which waits for its connections.
	t.Cleanup(func() { proxy.Stop(); stop() })
	require.Eventually(t, func() bool { return tp.Raw().Stat().AcquiredConns() == 2 }, time.Second, time.Millisecond)

	proxy.Silence()
	lost := time.Now()

	for check(t, context.Background(), h, "") == grpchealth.StatusServing {
		require.Less(t, time.Since(lost), 45*time.Second/5, "still ready")
		time.Sleep(100 * time.Millisecond)
	}
	assert.Less(t, time.Since(lost), 45*time.Second/5)
}
