package mail_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/mail"
	"github.com/liverty-music/backend/internal/testutil/unreachable"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubPostmark answers with a fixed status and counts the emails it got.
type stubPostmark struct {
	mu     sync.Mutex
	status int
	sent   []map[string]any
	tokens []string
	url    string
}

// search answers Postmark's search of outbound messages with the sent
// messages whose metadata carries the searched Email id.
func (s *stubPostmark) search(w http.ResponseWriter, r *http.Request) {
	want := r.URL.Query().Get("metadata_email_id")
	var found []map[string]any
	for _, m := range s.sent {
		if md, ok := m["Metadata"].(map[string]any); ok && md["email_id"] == want {
			found = append(found, map[string]any{"MessageID": "msg-1"})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"TotalCount": len(found), "Messages": found})
}

// serve starts the stub as a Postmark API at the returned server's URL, which
// answers a send (POST) and a search of the sent messages by metadata (GET).
func (s *stubPostmark) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(s.handler))
	t.Cleanup(srv.Close)
	s.url = srv.URL
	return srv
}

// requireFindable asks the Email finder, against the same stub, for the
// Email id and requires it to report the message the stub accepted.
func (s *stubPostmark) requireFindable(t *testing.T, emailID string) {
	t.Helper()
	logger, err := logging.New()
	require.NoError(t, err)

	id, found, err := mail.NewPostmarkEmailFinderForTest(s.url, "server-token", logger).Find(context.Background(), emailID)

	require.NoError(t, err)
	assert.True(t, found, "Email.Find reports the email that was sent")
	assert.Equal(t, "msg-1", id)
}

func (s *stubPostmark) handler(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Method == http.MethodGet {
		s.search(w, r)
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.sent = append(s.sent, body)
	s.tokens = append(s.tokens, r.Header.Get("X-Postmark-Server-Token"))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(s.status)
	if s.status == http.StatusOK {
		_ = json.NewEncoder(w).Encode(map[string]any{"ErrorCode": 0, "Message": "OK", "MessageID": "msg-1"})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ErrorCode": 500, "Message": "unavailable"})
}

var msg = entity.OrderConfirmationEmail{Subject: "ご購入ありがとうございます", TextBody: "本文"}

func newSender(t *testing.T, stub *stubPostmark) *mail.PostmarkOrderMailer {
	t.Helper()
	srv := stub.serve(t)
	logger, err := logging.New()
	require.NoError(t, err)
	return mail.NewPostmarkOrderMailerForTest(srv.URL, "server-token", logger)
}

func TestPostmarkOrderMailer_SendConfirmationEmail(t *testing.T) {
	t.Parallel()

	t.Run("email sent", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/send-confirmation-email "Email sent"
		// @spec components/entity/order/send-confirmation-email "The email carries the Email id"
		stub := &stubPostmark{status: http.StatusOK}
		sender := newSender(t, stub)

		require.NoError(t, errOf(sender.SendConfirmationEmail(context.Background(), "email-1", "order-1", "fan@example.com", msg)))

		require.Len(t, stub.sent, 1)
		assert.Equal(t, "fan@example.com", stub.sent[0]["To"])
		assert.Equal(t, msg.Subject, stub.sent[0]["Subject"])
		assert.Equal(t, msg.TextBody, stub.sent[0]["TextBody"])
		assert.Equal(t, "order-confirmation", stub.sent[0]["Tag"])
		assert.Equal(t, map[string]any{"order_id": "order-1", "email_id": "email-1"}, stub.sent[0]["Metadata"])
		stub.requireFindable(t, "email-1")
		assert.Equal(t, "outbound", stub.sent[0]["MessageStream"])
		assert.Equal(t, "noreply@mail.dev.liverty-music.app", stub.sent[0]["From"])
		assert.Equal(t, "support@liverty-music.app", stub.sent[0]["ReplyTo"], "a reply reaches support")
		assert.Equal(t, "server-token", stub.tokens[0])
	})

	t.Run("mail unavailable", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/send-confirmation-email "Mail unavailable"
		sender := newSender(t, &stubPostmark{status: http.StatusInternalServerError})

		err := errOf(sender.SendConfirmationEmail(context.Background(), "email-1", "order-1", "fan@example.com", msg))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("a send that cannot reach Postmark is logged", func(t *testing.T) {
		t.Parallel()
		var logs bytes.Buffer
		logger, err := logging.New(logging.WithFormat(logging.FormatJSON), logging.WithWriter(&logs))
		require.NoError(t, err)
		sender := mail.NewPostmarkOrderMailerForTest(unreachable.URL(t), "server-token", logger)

		err = errOf(sender.SendConfirmationEmail(context.Background(), "email-1", "order-1", "fan@example.com", msg))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Contains(t, logs.String(), `"msg":"email could not reach Postmark"`)
		assert.NotContains(t, logs.String(), "server-token")
		assert.NotContains(t, logs.String(), "fan@example.com")
	})

	t.Run("black hole address is not sent", func(t *testing.T) {
		t.Parallel()
		stub := &stubPostmark{status: http.StatusOK}
		sender := newSender(t, stub)

		require.NoError(t, errOf(sender.SendConfirmationEmail(context.Background(), "email-1", "order-1", "e2e-test-password@Blackhole.Postmarkapp.com", msg)))

		assert.Empty(t, stub.sent)
	})

	t.Run("empty address", func(t *testing.T) {
		t.Parallel()
		stub := &stubPostmark{status: http.StatusOK}
		sender := newSender(t, stub)

		err := errOf(sender.SendConfirmationEmail(context.Background(), "email-1", "order-1", "", msg))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assert.Empty(t, stub.sent)
	})

	t.Run("empty message", func(t *testing.T) {
		t.Parallel()
		stub := &stubPostmark{status: http.StatusOK}
		sender := newSender(t, stub)

		err := errOf(sender.SendConfirmationEmail(context.Background(), "email-1", "order-1", "fan@example.com", entity.OrderConfirmationEmail{Subject: msg.Subject}))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assert.Empty(t, stub.sent)
	})
}

var notice = entity.OrderEmail{Subject: "公演中止のお知らせ", TextBody: "本文"}

func TestPostmarkOrderMailer_SendCancellationEmail(t *testing.T) {
	t.Parallel()

	t.Run("email sent", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/send-cancellation-email "Email sent"
		// @spec components/entity/order/send-cancellation-email "The email carries the Email id"
		stub := &stubPostmark{status: http.StatusOK}
		sender := newSender(t, stub)

		require.NoError(t, errOf(sender.SendCancellationEmail(context.Background(), "email-1", "order-1", "fan@example.com", notice)))

		require.Len(t, stub.sent, 1)
		assert.Equal(t, "fan@example.com", stub.sent[0]["To"])
		assert.Equal(t, notice.Subject, stub.sent[0]["Subject"])
		assert.Equal(t, notice.TextBody, stub.sent[0]["TextBody"])
		assert.Equal(t, "order-cancellation", stub.sent[0]["Tag"])
		assert.Equal(t, "email-1", stub.sent[0]["Metadata"].(map[string]any)["email_id"], "the email carries the Email id")
		stub.requireFindable(t, "email-1")
	})

	t.Run("address missing", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/send-cancellation-email "Address missing"
		stub := &stubPostmark{status: http.StatusOK}
		sender := newSender(t, stub)

		err := errOf(sender.SendCancellationEmail(context.Background(), "email-1", "order-1", "", notice))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assert.Empty(t, stub.sent)
	})

	t.Run("message missing", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/send-cancellation-email "Message missing"
		stub := &stubPostmark{status: http.StatusOK}
		sender := newSender(t, stub)

		err := errOf(sender.SendCancellationEmail(context.Background(), "email-1", "order-1", "fan@example.com", entity.OrderEmail{}))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assert.Empty(t, stub.sent)
	})

	t.Run("mail unavailable", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/send-cancellation-email "Mail unavailable"
		sender := newSender(t, &stubPostmark{status: http.StatusInternalServerError})

		err := errOf(sender.SendCancellationEmail(context.Background(), "email-1", "order-1", "fan@example.com", notice))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}

func TestPostmarkOrderMailer_SendRefundEmail(t *testing.T) {
	t.Parallel()

	t.Run("email sent", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/send-refund-email "Email sent"
		// @spec components/entity/order/send-refund-email "The email carries the Email id"
		stub := &stubPostmark{status: http.StatusOK}
		sender := newSender(t, stub)

		require.NoError(t, errOf(sender.SendRefundEmail(context.Background(), "email-1", "order-1", "fan@example.com", notice)))

		require.Len(t, stub.sent, 1)
		assert.Equal(t, "fan@example.com", stub.sent[0]["To"])
		assert.Equal(t, notice.TextBody, stub.sent[0]["TextBody"])
		assert.Equal(t, "order-refund", stub.sent[0]["Tag"])
		assert.Equal(t, "email-1", stub.sent[0]["Metadata"].(map[string]any)["email_id"], "the email carries the Email id")
		stub.requireFindable(t, "email-1")
	})

	t.Run("message missing", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/send-refund-email "Message missing"
		stub := &stubPostmark{status: http.StatusOK}
		sender := newSender(t, stub)

		err := errOf(sender.SendRefundEmail(context.Background(), "email-1", "order-1", "fan@example.com", entity.OrderEmail{}))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assert.Empty(t, stub.sent)
	})

	t.Run("address missing", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/send-refund-email "Address missing"
		stub := &stubPostmark{status: http.StatusOK}
		sender := newSender(t, stub)

		err := errOf(sender.SendRefundEmail(context.Background(), "email-1", "order-1", "", notice))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assert.Empty(t, stub.sent)
	})

	t.Run("mail unavailable", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/order/send-refund-email "Mail unavailable"
		sender := newSender(t, &stubPostmark{status: http.StatusInternalServerError})

		err := errOf(sender.SendRefundEmail(context.Background(), "email-1", "order-1", "fan@example.com", notice))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}

// TestPostmarkOrderMailer_TestServerToken sends through the real
// Postmark API with its documented test token, which validates the request
// without delivering it. Opt-in, since it reaches the network:
//
//	POSTMARK_INTEGRATION_TEST=1 go test ./internal/infrastructure/mail/ -run TestServerToken -v
func TestPostmarkOrderMailer_TestServerToken(t *testing.T) {
	if os.Getenv("POSTMARK_INTEGRATION_TEST") != "1" {
		t.Skip("opt-in: set POSTMARK_INTEGRATION_TEST=1 to run against Postmark's test server token")
	}
	logger, err := logging.New()
	require.NoError(t, err)
	sender := mail.NewPostmarkOrderMailer(config.PostmarkConfig{
		ServerToken:    "POSTMARK_API_TEST",
		FromAddress:    "noreply@mail.dev.liverty-music.app",
		ReplyToAddress: "support@liverty-music.app",
		MessageStream:  "outbound",
	}, logger)

	// Not a black hole address: the client skips those without a request.
	// The test token delivers nothing whatever the address.
	require.NoError(t, errOf(sender.SendConfirmationEmail(context.Background(), "email-1", "order-1", "fan@example.com", msg)))
}
