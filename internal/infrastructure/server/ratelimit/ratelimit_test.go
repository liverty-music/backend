package ratelimit_test

import (
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/liverty-music/backend/internal/infrastructure/server/ratelimit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeClock is a clock that moves only when the test advances it, so no token
// refills while a test runs, however slow the machine is.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// newTestLimiter returns a Limiter on a fake clock that never moves.
func newTestLimiter() *ratelimit.Limiter {
	return newTestLimiterWithClock(newFakeClock())
}

func newTestLimiterWithClock(clock *fakeClock) *ratelimit.Limiter {
	return ratelimit.NewLimiter(ratelimit.Config{
		AuthRPS:   10,
		AuthBurst: 2,
		AnonRPS:   5,
		AnonBurst: 1,
	}, time.Hour, clock.Now) // long eviction interval: no eviction during a test
}

func TestLimiter_RefillsByItsClock(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	l := newTestLimiterWithClock(clock)
	defer func() { _ = l.Close() }()

	// The anon burst is 1 at 5 requests per second.
	require.True(t, l.Allow("ip:203.0.113.1", false))
	require.False(t, l.Allow("ip:203.0.113.1", false), "the burst is used")

	clock.Advance(199 * time.Millisecond)
	assert.False(t, l.Allow("ip:203.0.113.1", false), "no token before 200ms")

	clock.Advance(time.Millisecond)
	assert.True(t, l.Allow("ip:203.0.113.1", false), "one token after 200ms")
}

func TestLimiter_Allow(t *testing.T) {
	t.Parallel()

	// @spec components/infrastructure/fan/api/server/rate-limiting "Authenticated user within rate limit"
	t.Run("authenticated user within burst", func(t *testing.T) {
		t.Parallel()
		l := newTestLimiter()
		defer func() { _ = l.Close() }()

		assert.True(t, l.Allow("user:alice", true))
		assert.True(t, l.Allow("user:alice", true))
	})

	t.Run("authenticated user exceeds burst", func(t *testing.T) {
		t.Parallel()
		l := newTestLimiter()
		defer func() { _ = l.Close() }()

		// Consume the burst (2).
		l.Allow("user:bob", true)
		l.Allow("user:bob", true)

		// Third request should be rejected (no time for token refill).
		assert.False(t, l.Allow("user:bob", true))
	})

	// @spec components/infrastructure/fan/api/server/rate-limiting "Anonymous client within rate limit"
	t.Run("unauthenticated client within burst", func(t *testing.T) {
		t.Parallel()
		l := newTestLimiter()
		defer func() { _ = l.Close() }()

		assert.True(t, l.Allow("ip:1.2.3.4", false))
	})

	t.Run("unauthenticated client exceeds burst", func(t *testing.T) {
		t.Parallel()
		l := newTestLimiter()
		defer func() { _ = l.Close() }()

		// Consume the burst (1).
		l.Allow("ip:5.6.7.8", false)

		// Second request rejected.
		assert.False(t, l.Allow("ip:5.6.7.8", false))
	})

	// @spec components/infrastructure/fan/api/server/rate-limiting "Different users have independent rate limits"
	t.Run("different users have independent limits", func(t *testing.T) {
		t.Parallel()
		l := newTestLimiter()
		defer func() { _ = l.Close() }()

		// Exhaust alice's burst.
		l.Allow("user:alice", true)
		l.Allow("user:alice", true)
		assert.False(t, l.Allow("user:alice", true))

		// Bob is unaffected.
		assert.True(t, l.Allow("user:bob", true))
	})
}

// A fan who signs up has their guest data sent in one go, under the limit of
// production: 10 requests a second with a burst of 100.
// @spec components/infrastructure/fan/api/server/rate-limiting "Guest data merged at sign-up"
func TestLimiter_ServesAGuestsDataAtSignUp(t *testing.T) {
	t.Parallel()
	l := ratelimit.NewLimiter(ratelimit.Config{AuthRPS: 10, AuthBurst: 100, AnonRPS: 30, AnonBurst: 60}, time.Hour, newFakeClock().Now)
	defer func() { _ = l.Close() }()

	for i := range 80 {
		require.True(t, l.Allow("user:new-fan", true), "call %d", i+1)
	}
}

func TestLimiter_NewKeyGetsFullBurst(t *testing.T) {
	t.Parallel()

	l := newTestLimiter()
	defer func() { _ = l.Close() }()

	// Exhaust burst for one key.
	l.Allow("user:alice", true)
	l.Allow("user:alice", true)
	assert.False(t, l.Allow("user:alice", true))

	// A completely new key still gets full burst.
	assert.True(t, l.Allow("user:fresh", true))
	assert.True(t, l.Allow("user:fresh", true))
	assert.False(t, l.Allow("user:fresh", true))
}

func TestInterceptor(t *testing.T) {
	t.Parallel()

	// @spec components/infrastructure/fan/api/server/rate-limiting "Anonymous client within rate limit"
	t.Run("process every request of an anonymous client within the default rate and burst", func(t *testing.T) {
		t.Parallel()
		clock := newFakeClock()
		l := ratelimit.NewLimiter(ratelimit.Config{AuthRPS: 100, AuthBurst: 200, AnonRPS: 30, AnonBurst: 60}, time.Hour, clock.Now)
		defer func() { _ = l.Close() }()
		srv := newTestRPCServer(t, nil, ratelimit.NewInterceptor(l, testLogger(t)))
		opts := callOptions{address: "203.0.113.1"}

		for i := range 60 {
			_, err := srv.callUnary(t, opts)
			require.NoError(t, err, "call %d of the burst", i+1)
		}
		for second := range 2 {
			clock.Advance(time.Second)
			for i := range 30 {
				_, err := srv.callUnary(t, opts)
				require.NoError(t, err, "call %d of second %d", i+1, second+1)
			}
		}
	})

	// @spec components/infrastructure/fan/api/server/rate-limiting "Another guest exceeds the rate limit"
	t.Run("process every request of a second client while another is over the limit", func(t *testing.T) {
		t.Parallel()
		clock := newFakeClock()
		l := newTestLimiterWithClock(clock)
		defer func() { _ = l.Close() }()
		srv := newTestRPCServer(t, nil, ratelimit.NewInterceptor(l, testLogger(t)))
		greedy := callOptions{address: "203.0.113.1"}
		other := callOptions{address: "203.0.113.2"}

		for second := range 3 {
			_, err := srv.callUnary(t, greedy)
			require.NoError(t, err, "second %d", second+1)
			_, err = srv.callUnary(t, greedy)
			require.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err), "second %d", second+1)

			_, err = srv.callUnary(t, other)
			assert.NoError(t, err, "the other client, second %d", second+1)
			clock.Advance(time.Second)
		}
	})

	// @spec components/infrastructure/fan/api/server/rate-limiting "IP extraction from X-Forwarded-For"
	t.Run("count a request by X-Client-Address, whatever X-Forwarded-For holds", func(t *testing.T) {
		t.Parallel()
		l := newTestLimiter()
		defer func() { _ = l.Close() }()
		srv := newTestRPCServer(t, nil, ratelimit.NewInterceptor(l, testLogger(t)))

		// The anon burst is 1. A first entry the caller writes does not give
		// the same address a new bucket.
		_, err := srv.callUnary(t, callOptions{address: "203.0.113.1", forwardedFor: "192.0.2.1"})
		require.NoError(t, err)
		_, err = srv.callUnary(t, callOptions{address: "203.0.113.1", forwardedFor: "192.0.2.2"})
		assert.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err))

		// The load balancer's address, the last entry of both, does not put
		// another address into that bucket.
		_, err = srv.callUnary(t, callOptions{address: "203.0.113.2", forwardedFor: "192.0.2.1"})
		assert.NoError(t, err)
	})

	// @spec components/infrastructure/fan/api/server/rate-limiting "Anonymous client exceeds rate limit"
	t.Run("reject an anonymous unary call over the burst with ResourceExhausted and Retry-After", func(t *testing.T) {
		t.Parallel()
		l := newTestLimiter()
		defer func() { _ = l.Close() }()
		srv := newTestRPCServer(t, nil, ratelimit.NewInterceptor(l, testLogger(t)))
		opts := callOptions{address: "203.0.113.1"}

		// The anon burst is 1: the first call passes, the second is refused.
		_, err := srv.callUnary(t, opts)
		require.NoError(t, err)

		header, err := srv.callUnary(t, opts)
		assert.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err))
		assert.Equal(t, "1", header.Get("Retry-After"))
	})

	t.Run("key anonymous callers by client IP", func(t *testing.T) {
		t.Parallel()
		l := newTestLimiter()
		defer func() { _ = l.Close() }()
		srv := newTestRPCServer(t, nil, ratelimit.NewInterceptor(l, testLogger(t)))

		_, err := srv.callUnary(t, callOptions{address: "203.0.113.1"})
		require.NoError(t, err)
		_, err = srv.callUnary(t, callOptions{address: "203.0.113.2"})
		assert.NoError(t, err, "another IP has its own bucket")
	})

	// @spec components/infrastructure/fan/api/server/rate-limiting "Authenticated user exceeds rate limit"
	t.Run("key authenticated callers by subject with the authenticated burst", func(t *testing.T) {
		t.Parallel()
		l := newTestLimiter()
		defer func() { _ = l.Close() }()
		srv := newTestRPCServer(t, nil, ratelimit.NewInterceptor(l, testLogger(t)))
		opts := callOptions{address: "203.0.113.1", subject: "user-1"}

		// The auth burst is 2.
		for i := range 2 {
			_, err := srv.callUnary(t, opts)
			require.NoError(t, err, "call %d", i+1)
		}
		header, err := srv.callUnary(t, opts)
		assert.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err))
		assert.Equal(t, "1", header.Get("Retry-After"))

		_, err = srv.callUnary(t, callOptions{address: "203.0.113.1", subject: "user-2"})
		assert.NoError(t, err, "another subject has its own bucket")
	})

	t.Run("pass streaming calls through without counting them, as the v1 unary interceptor did", func(t *testing.T) {
		t.Parallel()
		l := newTestLimiter()
		defer func() { _ = l.Close() }()
		srv := newTestRPCServer(t, nil, ratelimit.NewInterceptor(l, testLogger(t)))
		opts := callOptions{address: "203.0.113.1"}

		for i := range 3 {
			require.NoError(t, srv.callServerStream(t, opts), "stream %d", i+1)
		}
		_, err := srv.callUnary(t, opts)
		assert.NoError(t, err, "streams did not use the unary burst")
	})
}

// Each instance of the fan API has a Limiter of its own.
func TestInterceptor_TwoInstances(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		opts  callOptions
		burst int
	}{
		// @spec components/infrastructure/fan/api/server/rate-limiting "Requests spread over two instances"
		{name: "one user", opts: callOptions{address: "203.0.113.1", subject: "user-1"}, burst: 2},
		// @spec components/infrastructure/fan/api/server/rate-limiting "Anonymous requests spread over two instances"
		{name: "one anonymous address", opts: callOptions{address: "203.0.113.1"}, burst: 1},
	}

	for _, tt := range tests {
		t.Run("limit "+tt.name+" separately on each instance", func(t *testing.T) {
			t.Parallel()
			var instances []*testRPCServer
			for range 2 {
				l := newTestLimiter()
				t.Cleanup(func() { _ = l.Close() })
				instances = append(instances, newTestRPCServer(t, nil, ratelimit.NewInterceptor(l, testLogger(t))))
			}

			// Alternating between the instances, the caller gets a whole
			// burst from each before either refuses.
			for i := range tt.burst {
				for n, srv := range instances {
					_, err := srv.callUnary(t, tt.opts)
					require.NoError(t, err, "call %d to instance %d", i+1, n+1)
				}
			}
			for n, srv := range instances {
				_, err := srv.callUnary(t, tt.opts)
				assert.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err), "instance %d", n+1)
			}
		})
	}
}
