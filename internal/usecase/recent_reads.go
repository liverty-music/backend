package usecase

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

// sharedReadTimeout bounds a read that callers share: the time an API gives a
// call, so that the read does not end before the calls that wait for it.
const sharedReadTimeout = 30 * time.Second

// recentReads keeps what a read returned for each key, and answers from it
// until it is age old, counted from when the read was sent. Calls for a key
// whose read is under way share it. A failed read is not kept. What it returns
// is shared between callers, which must not write to it.
type recentReads[V any] struct {
	age time.Duration
	// limit bounds the sum of the weights of the values kept; the oldest are
	// dropped first.
	limit  int
	weight func(V) int
	logger *logging.Logger

	mu      sync.Mutex
	kept    map[string]*list.Element // of *keptRead[V]
	order   list.List                // of *keptRead[V], the oldest first
	total   int                      // the sum of the weights kept
	pending map[string]*pendingRead[V]
}

// keptRead is the value of one key and when its read was sent.
type keptRead[V any] struct {
	key      string
	value    V
	weight   int
	sendTime time.Time
}

// pendingRead is one read under way. values and err are set before done is
// closed.
type pendingRead[V any] struct {
	done   chan struct{}
	values map[string]V
	err    error
}

func newRecentReads[V any](age time.Duration, limit int, weight func(V) int, logger *logging.Logger) *recentReads[V] {
	return &recentReads[V]{
		age:     age,
		limit:   limit,
		weight:  weight,
		logger:  logger,
		kept:    make(map[string]*list.Element),
		pending: make(map[string]*pendingRead[V]),
	}
}

// of returns the value of each key from a read of it sent less than age ago.
// The keys that have none, and no read under way, it reads together with one
// call of read; a key read leaves out has the zero value. The read does not end
// with the call that started it, and a call whose own time ends stops waiting.
//
// # Possible errors
//
//   - DeadlineExceeded: ctx's time ended while a read went on.
//   - Unavailable: the read ran over [sharedReadTimeout].
//   - Internal: read panicked.
//   - Any other error of read.
func (r *recentReads[V]) of(ctx context.Context, keys []string, now Clock, read func(context.Context, []string) (map[string]V, error)) (map[string]V, error) {
	values := make(map[string]V, len(keys))
	own := &pendingRead[V]{done: make(chan struct{})}
	var missing []string
	waits := make(map[*pendingRead[V]][]string)

	r.mu.Lock()
	at := now()
	for _, key := range keys {
		if element, ok := r.kept[key]; ok {
			if kept := element.Value.(*keptRead[V]); at.Sub(kept.sendTime) < r.age {
				values[key] = kept.value
				continue
			}
		}
		pending, ok := r.pending[key]
		if !ok {
			pending = own
			r.pending[key] = own
			missing = append(missing, key)
		}
		waits[pending] = append(waits[pending], key)
	}
	r.mu.Unlock()

	if len(missing) > 0 {
		go r.run(ctx, own, missing, now, read)
	}

	for pending, waited := range waits {
		select {
		case <-pending.done:
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, apperr.Wrap(ctx.Err(), codes.DeadlineExceeded, "the call's time ended while the read went on")
			}
			// The RPC interceptor answers a caller that left (cf. rdb toAppErr).
			return nil, ctx.Err()
		}
		if pending.err != nil {
			return nil, pending.err
		}
		for _, key := range waited {
			values[key] = pending.values[key]
		}
	}
	return values, nil
}

// run reads the keys for every call waiting on pending.
func (r *recentReads[V]) run(ctx context.Context, pending *pendingRead[V], keys []string, now Clock, read func(context.Context, []string) (map[string]V, error)) {
	// One caller's end must not fail the others sharing the read.
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sharedReadTimeout)
	defer cancel()
	sendTime := now()

	// Deferred, so that no waiter is left waiting when read ends the goroutine
	// instead of returning (a test's mock does), or panics. This goroutine is
	// outside the RPC's recovery, so a panic not recovered here ends the
	// process.
	pending.err = apperr.New(codes.Internal, "the shared read did not return")
	defer func() {
		if p := recover(); p != nil {
			r.logger.Error(readCtx, "Panic recovered in a shared read", fmt.Errorf("panic: %v", p),
				slog.String("stack", string(debug.Stack())),
			)
		}
		r.mu.Lock()
		for _, key := range keys {
			delete(r.pending, key)
			if pending.err == nil {
				r.keep(key, pending.values[key], sendTime)
			}
		}
		r.mu.Unlock()
		close(pending.done)
	}()

	values, err := read(readCtx, keys)
	// The read's own time ended, not the time of the calls that wait for it.
	if err != nil && errors.Is(readCtx.Err(), context.DeadlineExceeded) {
		err = apperr.Wrap(err, codes.Unavailable, "the shared read ran over its time")
	}
	pending.values, pending.err = values, err
}

// keep stores the value of the key, then drops the oldest values while they are
// too old to be used or the values weigh more than the limit. r.mu is held.
func (r *recentReads[V]) keep(key string, value V, sendTime time.Time) {
	if element, ok := r.kept[key]; ok {
		r.drop(element)
	}
	kept := &keptRead[V]{key: key, value: value, weight: r.weight(value), sendTime: sendTime}
	r.kept[key] = r.order.PushBack(kept)
	r.total += kept.weight

	for element := r.order.Front(); element != nil; element = r.order.Front() {
		if r.total <= r.limit && sendTime.Sub(element.Value.(*keptRead[V]).sendTime) < r.age {
			return
		}
		r.drop(element)
	}
}

// drop forgets one kept value. r.mu is held.
func (r *recentReads[V]) drop(element *list.Element) {
	kept := element.Value.(*keptRead[V])
	r.order.Remove(element)
	delete(r.kept, kept.key)
	r.total -= kept.weight
}
