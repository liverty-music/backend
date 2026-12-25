package testutil

import (
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// SetDebugPort points the pprof listener of the process a test is about to start
// at a free local port, and returns the port.
func SetDebugPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	t.Setenv("DEBUG_PORT", strconv.Itoa(port))
	return port
}

// RequireNoGoroutineLeak waits until the process a test started serves its
// goroutine leak profile on port, and requires the profile to be empty.
func RequireNoGoroutineLeak(t *testing.T, port int) {
	t.Helper()
	url := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) + "/debug/pprof/goroutineleak?debug=1"
	client := &http.Client{Timeout: 5 * time.Second}
	var profile string
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		resp, err := client.Get(url)
		require.NoError(c, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(c, err)
		require.Equal(c, http.StatusOK, resp.StatusCode)
		profile = string(body)
	}, 15*time.Second, 100*time.Millisecond, "the process serves its goroutine leak profile")
	require.Contains(t, profile, "goroutineleak profile: total 0\n")
}
