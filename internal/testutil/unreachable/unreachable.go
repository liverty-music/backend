// Package unreachable provides an address that refuses every connection, for
// tests of a service that is down.
//
// A closed httptest.Server does not do: its port is free again, and a server
// that another test starts at the same time can take it. The client under test
// then talks to that server, and both tests can fail. A fixed port that nothing
// serves does not do either: under WSL a connection to port 1 is not refused
// but times out.
package unreachable

import (
	"fmt"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// Host returns a loopback host and port that refuses every connection until
// the test ends. A socket holds the port without listening on it, so the system
// gives the port to nobody else.
func Host(t testing.TB) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Close(fd) })
	require.NoError(t, syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}))
	addr, err := syscall.Getsockname(fd)
	require.NoError(t, err)
	inet, ok := addr.(*syscall.SockaddrInet4)
	require.True(t, ok, "an IPv4 socket has an IPv4 address: %T", addr)
	return fmt.Sprintf("127.0.0.1:%d", inet.Port)
}

// URL returns the http URL of a Host, without a trailing slash.
func URL(t testing.TB) string {
	t.Helper()
	return "http://" + Host(t)
}
