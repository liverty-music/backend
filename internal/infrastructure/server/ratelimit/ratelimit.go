// Package ratelimit provides a Connect-RPC interceptor that enforces per-key
// token bucket rate limiting. Authenticated requests are keyed by JWT subject
// claim; unauthenticated requests are keyed by client IP address.
//
// The buckets live in the memory of one process. With several instances, each
// limits only the requests it serves, so a user or an address can send up to
// the configured rate to every instance. The total per client address is
// bounded in front of the instances, by the load balancer's edge limit.
package ratelimit

import (
	"context"
	"net"
	"strings"
	"sync"
	"time"

	"connectrpc.com/authn"
	"connectrpc.com/connect/v2"
	"golang.org/x/time/rate"
)

// Config holds rate limiting parameters.
type Config struct {
	// AuthRPS is the sustained request rate for authenticated users.
	AuthRPS float64
	// AuthBurst is the maximum burst size for authenticated users.
	AuthBurst int
	// AnonRPS is the sustained request rate for unauthenticated clients.
	AnonRPS float64
	// AnonBurst is the maximum burst size for unauthenticated clients.
	AnonBurst int
}

// entry tracks a limiter and its last access time for eviction.
type entry struct {
	limiter    *rate.Limiter
	lastAccess time.Time
}

// Limiter manages per-key rate limiters with background eviction. Its buckets
// are its own: they are not shared with the Limiter of another instance.
type Limiter struct {
	mu      sync.Mutex
	entries map[string]*entry
	cfg     Config
	now     func() time.Time
	done    chan struct{}
}

// NewLimiter creates a Limiter that evicts idle entries every evictInterval.
// now is the clock the token buckets refill by (time.Now in production).
func NewLimiter(cfg Config, evictInterval time.Duration, now func() time.Time) *Limiter {
	l := &Limiter{
		entries: make(map[string]*entry),
		cfg:     cfg,
		now:     now,
		done:    make(chan struct{}),
	}
	go l.evictLoop(evictInterval)
	return l
}

const idleTimeout = 10 * time.Minute

func (l *Limiter) evictLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-l.done:
			return
		case now := <-ticker.C:
			l.mu.Lock()
			for key, e := range l.entries {
				if now.Sub(e.lastAccess) > idleTimeout {
					delete(l.entries, key)
				}
			}
			l.mu.Unlock()
		}
	}
}

// Close stops the background eviction goroutine.
// It implements io.Closer for graceful shutdown integration.
func (l *Limiter) Close() error {
	close(l.done)
	return nil
}

// Allow checks whether the given key is within its rate limit.
// authenticated controls which rate parameters are applied.
func (l *Limiter) Allow(key string, authenticated bool) bool {
	l.mu.Lock()
	e, ok := l.entries[key]
	if !ok {
		var lim *rate.Limiter
		if authenticated {
			lim = rate.NewLimiter(rate.Limit(l.cfg.AuthRPS), l.cfg.AuthBurst)
		} else {
			lim = rate.NewLimiter(rate.Limit(l.cfg.AnonRPS), l.cfg.AnonBurst)
		}
		e = &entry{limiter: lim}
		l.entries[key] = e
	}
	now := l.now()
	e.lastAccess = now
	l.mu.Unlock()

	return e.limiter.AllowN(now, 1)
}

// NewInterceptor returns a Connect-RPC server interceptor that rate-limits
// unary requests. Authenticated callers are keyed by JWT subject;
// unauthenticated callers are keyed by client IP.
//
// A rejected call fails with CodeResourceExhausted and a "Retry-After: 1"
// response header.
//
// It applies to unary RPCs only and passes streaming RPCs through unchanged,
// as the v1 unary interceptor did (a v1 UnaryInterceptorFunc does not wrap
// streaming handlers).
func NewInterceptor(limiter *Limiter) connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			if spec.StreamType != connect.StreamTypeUnary {
				return next(ctx, spec, stream)
			}
			key, authenticated := extractKey(ctx, requestHeader(ctx))
			if !limiter.Allow(key, authenticated) {
				if info, ok := connect.CallInfoForServerContext(ctx); ok {
					info.ResponseHeader().Set("Retry-After", "1")
				}
				return connect.NewError(connect.CodeResourceExhausted, "")
			}
			return next(ctx, spec, stream)
		}
	}
}

// HeaderGetter reads a header value by key. Both [http.Header] and
// [*connect.Header] satisfy it.
type HeaderGetter interface {
	Get(key string) string
}

// requestHeader returns the request headers of the RPC served with ctx, or an
// empty header when ctx carries no server call info.
func requestHeader(ctx context.Context) HeaderGetter {
	if info, ok := connect.CallInfoForServerContext(ctx); ok {
		return info.RequestHeader()
	}
	return &connect.Header{}
}

// SubjectProvider is satisfied by any claims type that has a Sub field accessor.
// This avoids a direct import of the auth package from the ratelimit package.
type SubjectProvider interface {
	Subject() string
}

// extractKey determines the rate limit key and whether the request is authenticated.
// For authenticated requests, the key is "user:<sub>". For unauthenticated
// requests, the key is "ip:<client_ip>".
//
// IP extraction relies on X-Forwarded-For / X-Real-Ip headers. In GKE, the
// GCP load balancer always injects X-Forwarded-For, so RemoteAddr fallback is
// not needed in production. In local development without a proxy, unauthenticated
// requests will be keyed as "ip:" (empty suffix) and share a single bucket.
func extractKey(ctx context.Context, headers HeaderGetter) (string, bool) {
	if info := authn.GetInfo(ctx); info != nil {
		if sp, ok := info.(SubjectProvider); ok {
			if sub := sp.Subject(); sub != "" {
				return "user:" + sub, true
			}
		}
		// Treat any non-nil info as authenticated even without SubjectProvider.
		return "user:unknown", true
	}

	ip := ClientIP(headers)
	return "ip:" + ip, false
}

// ClientIP extracts the client IP address from request headers.
// It uses the rightmost entry of X-Forwarded-For, which is the address
// appended by the GCP external load balancer and cannot be spoofed by the
// client. Falls back to X-Real-Ip, then an empty string.
func ClientIP(headers HeaderGetter) string {
	if xff := headers.Get("X-Forwarded-For"); xff != "" {
		// Rightmost entry is appended by the trusted GCP LB; all entries to
		// the left are client-supplied and must not be trusted for rate limiting.
		entries := strings.Split(xff, ",")
		return strings.TrimSpace(entries[len(entries)-1])
	}
	if xri := headers.Get("X-Real-Ip"); xri != "" {
		return strings.TrimSpace(xri)
	}
	return ""
}

// ClientIPFromAddr extracts IP from a net.Addr-style "host:port" string.
func ClientIPFromAddr(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return host
}
