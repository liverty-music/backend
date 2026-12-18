package mail_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/liverty-music/backend/internal/infrastructure/mail"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// errOf is the error of a send, whose message id a test does not read.
func errOf(_ string, err error) error { return err }

// stubSearch answers Postmark's search of outbound messages.
type stubSearch struct {
	mu       sync.Mutex
	status   int
	body     string
	requests []*http.Request
}

func (s *stubSearch) handler(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, r)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(s.status)
	_, _ = w.Write([]byte(s.body))
}

func newFinder(t *testing.T, stub *stubSearch) *mail.PostmarkEmailFinder {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(stub.handler))
	t.Cleanup(srv.Close)
	logger, err := logging.New()
	require.NoError(t, err)
	return mail.NewPostmarkEmailFinderForTest(srv.URL, "server-token", logger)
}

func TestPostmarkEmailFinder_Find(t *testing.T) {
	t.Parallel()

	// @spec components/entity/email/find "Accepted email"
	t.Run("reports the message that carries the Email id", func(t *testing.T) {
		t.Parallel()
		stub := &stubSearch{status: http.StatusOK, body: `{"TotalCount":1,"Messages":[{"MessageID":"msg-1"}]}`}

		id, found, err := newFinder(t, stub).Find(context.Background(), "email-1")

		require.NoError(t, err)
		assert.True(t, found)
		assert.Equal(t, "msg-1", id)
		require.Len(t, stub.requests, 1)
		assert.Equal(t, http.MethodGet, stub.requests[0].Method)
		assert.Equal(t, "email-1", stub.requests[0].URL.Query().Get("metadata_email_id"))
		assert.Equal(t, "server-token", stub.requests[0].Header.Get("X-Postmark-Server-Token"))
	})

	// @spec components/entity/email/find "No email"
	t.Run("reports none when no message carries it", func(t *testing.T) {
		t.Parallel()
		stub := &stubSearch{status: http.StatusOK, body: `{"TotalCount":0,"Messages":[]}`}

		id, found, err := newFinder(t, stub).Find(context.Background(), "email-1")

		require.NoError(t, err)
		assert.False(t, found)
		assert.Empty(t, id)
	})

	// @spec components/entity/email/find "Mail service cannot be asked"
	t.Run("fails with Unavailable when Postmark answers with an error", func(t *testing.T) {
		t.Parallel()
		stub := &stubSearch{status: http.StatusInternalServerError, body: `{"ErrorCode":500,"Message":"unavailable"}`}

		_, found, err := newFinder(t, stub).Find(context.Background(), "email-1")

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.False(t, found, "an error is not an answer that there is no message")
	})

	t.Run("fails with Internal when the answer cannot be read", func(t *testing.T) {
		t.Parallel()
		stub := &stubSearch{status: http.StatusOK, body: `not json`}

		_, _, err := newFinder(t, stub).Find(context.Background(), "email-1")

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})

	t.Run("an empty id is not searched", func(t *testing.T) {
		t.Parallel()
		stub := &stubSearch{status: http.StatusOK, body: `{}`}

		_, _, err := newFinder(t, stub).Find(context.Background(), "")

		assert.ErrorIs(t, err, apperr.ErrInternal)
		assert.Empty(t, stub.requests, "a search for every message would find another email's")
	})
}
