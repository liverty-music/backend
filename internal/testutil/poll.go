package testutil

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Eventually checks condition every tick until it holds, and ends the test
// when it does not within limit.
//
// Use it instead of [require.Eventually] when the condition itself can fail
// the test, for example through a helper that reads a row with require. This
// one runs the condition in the test's goroutine, where that ends the test at
// once. require.Eventually runs it in a goroutine of its own: there the
// failure ends only that goroutine and the wait goes on to its limit, and a
// condition that fails after the test has ended panics the whole package.
func Eventually(t testing.TB, condition func() bool, limit, tick time.Duration, msgAndArgs ...any) {
	t.Helper()
	if !holdsWithin(condition, limit, tick) {
		require.Fail(t, "Condition never satisfied", msgAndArgs...)
	}
}

// Never checks condition every tick for the whole period and fails the test
// when it holds once. It is to [assert.Never] what [Eventually] is to
// require.Eventually.
func Never(t testing.TB, condition func() bool, period, tick time.Duration, msgAndArgs ...any) bool {
	t.Helper()
	if holdsWithin(condition, period, tick) {
		return assert.Fail(t, "Condition satisfied", msgAndArgs...)
	}
	return true
}

// holdsWithin reports whether condition holds at one of the checks made every
// tick until limit has passed.
func holdsWithin(condition func() bool, limit, tick time.Duration) bool {
	for deadline := time.Now().Add(limit); ; time.Sleep(tick) {
		if condition() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
	}
}
