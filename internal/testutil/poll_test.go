package testutil_test

import (
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/liverty-music/backend/internal/testutil"
)

// recordingT records a failure instead of failing the test that uses it.
type recordingT struct {
	testing.TB
	failed bool
}

func (r *recordingT) Helper()               {}
func (r *recordingT) Errorf(string, ...any) { r.failed = true }
func (r *recordingT) FailNow() {
	r.failed = true
	runtime.Goexit()
}

// run calls f as the testing package calls a test, in a goroutine that FailNow
// ends, and reports whether f returned and how long it took.
func run(f func()) (returned bool, took time.Duration) {
	start := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
		returned = true
	}()
	<-done
	return returned, time.Since(start)
}

func TestEventually(t *testing.T) {
	t.Parallel()
	const limit, tick = time.Minute, time.Second

	tests := []struct {
		name string
		// condition gets the number of the check, from 1.
		condition    func(rec *recordingT, check int) bool
		wantReturned bool
		wantTook     time.Duration
	}{
		{"holds at the third check", func(_ *recordingT, check int) bool { return check == 3 }, true, 2 * tick},
		{"never holds", func(*recordingT, int) bool { return false }, false, limit},
		{"a condition that fails the test ends it at once", func(rec *recordingT, _ int) bool {
			rec.FailNow()
			return false
		}, false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rec := &recordingT{TB: t}
				check := 0
				returned, took := run(func() {
					testutil.Eventually(rec, func() bool {
						check++
						return tt.condition(rec, check)
					}, limit, tick)
				})
				assert.Equal(t, tt.wantReturned, returned)
				assert.Equal(t, !tt.wantReturned, rec.failed)
				assert.Equal(t, tt.wantTook, took)
			})
		})
	}
}

func TestNever(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		holdsAt  int
		want     bool
		wantTook time.Duration
	}{
		"does not hold in the period": {0, true, time.Minute},
		"holds once":                  {3, false, 2 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rec := &recordingT{TB: t}
				check := 0
				var got bool
				_, took := run(func() {
					got = testutil.Never(rec, func() bool { check++; return check == tt.holdsAt }, time.Minute, time.Second)
				})
				assert.Equal(t, tt.want, got)
				assert.Equal(t, !tt.want, rec.failed)
				assert.Equal(t, tt.wantTook, took)
			})
		})
	}
}
