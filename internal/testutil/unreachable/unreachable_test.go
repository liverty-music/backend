package unreachable_test

import (
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/liverty-music/backend/internal/testutil/unreachable"
)

func TestHost(t *testing.T) {
	t.Parallel()
	host := unreachable.Host(t)

	_, err := net.DialTimeout("tcp", host, 5*time.Second)
	assert.ErrorIs(t, err, syscall.ECONNREFUSED)

	_, err = net.Listen("tcp", host)
	assert.ErrorIs(t, err, syscall.EADDRINUSE, "no other server gets the port")
}
