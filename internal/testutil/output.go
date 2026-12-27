package testutil

import (
	"bytes"
	"io"
	"os"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// CaptureStderr runs fn with os.Stderr replaced and returns what was written
// to it, as by a library that logs on its own. A test that calls it does not
// run in parallel.
func CaptureStderr(t *testing.T, fn func()) string {
	t.Helper()
	read, write, err := os.Pipe()
	require.NoError(t, err)
	original := os.Stderr
	os.Stderr = write
	defer func() { os.Stderr = original }()
	out := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(read)
		out <- string(b)
	}()
	func() {
		defer func() { _ = write.Close() }()
		fn()
	}()
	return <-out
}

// SyncBuffer is a bytes.Buffer safe for concurrent writers.
type SyncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// NewSyncBuffer returns an empty SyncBuffer.
func NewSyncBuffer() *SyncBuffer { return &SyncBuffer{} }

// Write implements [io.Writer].
func (b *SyncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String returns what was written.
func (b *SyncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
