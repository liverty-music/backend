package webpush_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/webpush"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testSubscription returns a PushSubscription whose Endpoint points to the
// given server URL. The P256dh and Auth values are taken from the
// webpush-go library's own test fixtures and represent a valid browser
// subscription for encryption purposes.
func testSubscription(t *testing.T, endpointURL string) *entity.PushSubscription {
	t.Helper()
	return &entity.PushSubscription{
		ID:       "test-id",
		UserID:   "user-1",
		Endpoint: endpointURL,
		P256dh:   "BNNL5ZaTfK81qhXOx23-wewhigUeFb632jN6LvRWCFH1ubQr77FE_9qV1FuojuRmHP42zmf34rXgW80OvUVDgTk",
		Auth:     "zqbxT6JKstKSY9JKibZLSQ",
	}
}

// TestSender_Send tests the Send method of the webpush Sender across the
// relevant HTTP response paths.
func TestSender_Send(t *testing.T) {
	// VAPID test keys: the private key is the same short value used by
	// the upstream webpush-go test suite. It decodes to a valid P-256
	// scalar so VAPID JWT signing succeeds without needing real keys.
	const (
		testVAPIDPublic  = "testPublic"
		testVAPIDPrivate = "testKey"
		testVAPIDContact = "mailto:test@example.com"
	)

	tests := []struct {
		name         string
		statusCode   int
		responseBody string
		wantErr      error
		// check performs additional assertions beyond wantErr matching.
		check func(t *testing.T, err error)
	}{
		{
			// @spec components/entity/push-subscription/send "Accepted"
			name:       "return nil when server returns 201 Created",
			statusCode: http.StatusCreated,
			wantErr:    nil,
		},
		{
			// @spec components/entity/push-subscription/send "Browser unsubscribed"
			name:       "return ErrNotFound when server returns 410 Gone",
			statusCode: http.StatusGone,
			wantErr:    apperr.ErrNotFound,
		},
		{
			name:       "return ErrNotFound when server returns 404 Not Found",
			statusCode: http.StatusNotFound,
			wantErr:    apperr.ErrNotFound,
		},
		{
			// @spec components/entity/push-subscription/send "Push service unavailable"
			name:       "return ErrUnavailable when server returns 500",
			statusCode: http.StatusInternalServerError,
			wantErr:    apperr.ErrUnavailable,
		},
		{
			// @spec components/infrastructure/backend/process/durable-workflows "Push service answers with a server error"
			// @spec components/entity/push-subscription/send "Push service unavailable"
			name:       "return ErrUnavailable when server returns 503",
			statusCode: http.StatusServiceUnavailable,
			wantErr:    apperr.ErrUnavailable,
		},
		{
			// @spec components/entity/push-subscription/send "Push service limits the rate"
			name:       "return ErrUnavailable when server limits the rate",
			statusCode: http.StatusTooManyRequests,
			wantErr:    apperr.ErrUnavailable,
		},
		{
			// @spec components/entity/push-subscription/send "Push service error"
			name:         "return ErrInternal with responseBody attr when server returns 400 with body",
			statusCode:   http.StatusBadRequest,
			responseBody: "invalid subscription endpoint",
			wantErr:      apperr.ErrInternal,
			check: func(t *testing.T, err error) {
				t.Helper()
				var appErr *apperr.AppErr
				if assert.ErrorAs(t, err, &appErr) {
					assert.Contains(t, appErr.Msg, "400", "error message should include status code")
					assert.NotEmpty(t, appErr.Attrs, "responseBody attr should be present for 4xx with body")
				}
			},
		},
		{
			name: "return ErrNotFound without body attrs when server returns 410 Gone",
			// Body is intentionally non-empty to confirm the 410 path returns early
			// before body capture, so Attrs must remain empty.
			statusCode:   http.StatusGone,
			responseBody: "gone",
			wantErr:      apperr.ErrNotFound,
			check: func(t *testing.T, err error) {
				t.Helper()
				var appErr *apperr.AppErr
				if assert.ErrorAs(t, err, &appErr) {
					assert.Empty(t, appErr.Attrs, "410 Gone path should not capture response body")
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.statusCode)
				if tt.responseBody != "" {
					_, _ = w.Write([]byte(tt.responseBody))
				}
			}))
			defer server.Close()

			sender := webpush.NewSender(testVAPIDPublic, testVAPIDPrivate, testVAPIDContact)
			sub := testSubscription(t, server.URL)

			err := sender.Send(context.Background(), []byte("test payload"), "ticket-sale-1", sub)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
			} else {
				assert.NoError(t, err)
			}

			if tt.check != nil {
				tt.check(t, err)
			}
		})
	}
}

// TestSender_Send_DeliveryHeaders asserts the Send request carries a non-zero
// TTL and a high Urgency so the push service stores and prioritizes the message
// for offline devices instead of dropping it (the TTL=0 default).
//
// @spec components/entity/push-subscription/send "Keep time for an offline browser"
func TestSender_Send_DeliveryHeaders(t *testing.T) {
	var gotTTL, gotUrgency string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTTL = r.Header.Get("TTL")
		gotUrgency = r.Header.Get("Urgency")
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	sender := webpush.NewSender("testPublic", "testKey", "mailto:test@example.com")
	sub := testSubscription(t, server.URL)

	err := sender.Send(context.Background(), []byte("test payload"), "ticket-sale-1", sub)
	assert.NoError(t, err)
	assert.Equal(t, "86400", gotTTL, "TTL header must be 24h, not the 0 default")
	assert.Equal(t, "high", gotUrgency, "Urgency header must be high")
}

// TestSender_Send_Topic asserts a send carries the Topic header of its grouping
// tag: the same tag always gives the same topic, a different tag another, and
// the value fits RFC 8030 section 5.4 (at most 32 characters of the URL-safe
// base64 alphabet), so a send made twice replaces the undelivered first.
//
// @spec components/entity/push-subscription/send "Same tag, same topic"
// @spec components/entity/push-subscription/send "Different tags, different topics"
func TestSender_Send_Topic(t *testing.T) {
	sender := webpush.NewSender("testPublic", "testKey", "mailto:test@example.com")
	var got []string
	recorder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("Topic"))
		w.WriteHeader(http.StatusCreated)
	}))
	defer recorder.Close()

	for _, tag := range []string{"ticket-sale-1", "ticket-sale-1", "ticket-sale-2"} {
		require.NoError(t, sender.Send(context.Background(), []byte("p"), tag, testSubscription(t, recorder.URL)))
	}

	require.Len(t, got, 3)
	assert.Equal(t, got[0], got[1], "one tag, one topic")
	assert.NotEqual(t, got[0], got[2], "another tag, another topic")
	for _, topic := range got {
		assert.Regexp(t, `^[A-Za-z0-9_-]{32}$`, topic)
	}
}

// TestSender_Send_VAPIDSubject asserts the subject of the VAPID token is the
// configured contact URI as it is: the library adds "mailto:" to anything that
// is not an https URL, which must not double the one of the contact.
func TestSender_Send_VAPIDSubject(t *testing.T) {
	for _, contact := range []string{"mailto:support@liverty-music.app", "https://liverty-music.app"} {
		t.Run(contact, func(t *testing.T) {
			var authorization string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				authorization = r.Header.Get("Authorization")
				w.WriteHeader(http.StatusCreated)
			}))
			defer server.Close()

			sender := webpush.NewSender("testPublic", "testKey", contact)
			require.NoError(t, sender.Send(context.Background(), []byte("test payload"), "ticket-sale-1", testSubscription(t, server.URL)))

			// "vapid t=<header>.<claims>.<signature>, k=<key>"
			token, _, _ := strings.Cut(strings.TrimPrefix(authorization, "vapid t="), ",")
			parts := strings.Split(token, ".")
			require.Len(t, parts, 3, "authorization %q", authorization)
			raw, err := base64.RawURLEncoding.DecodeString(parts[1])
			require.NoError(t, err)
			var claims struct {
				Subject string `json:"sub"`
			}
			require.NoError(t, json.Unmarshal(raw, &claims))
			assert.Equal(t, contact, claims.Subject)
		})
	}
}

// @spec components/entity/push-subscription/send "Push service unavailable"
func TestSender_Send_Unreachable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	sub := testSubscription(t, server.URL)
	server.Close()

	err := webpush.NewSender("testPublic", "testKey", "mailto:test@example.com").
		Send(context.Background(), []byte("test payload"), "ticket-sale-1", sub)

	assert.ErrorIs(t, err, apperr.ErrUnavailable)
}

// @spec components/entity/push-subscription/send "Push service does not answer in time"
func TestSender_Send_NoAnswerInTime(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer server.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	err := webpush.NewSender("testPublic", "testKey", "mailto:test@example.com").
		Send(ctx, []byte("test payload"), "ticket-sale-1", testSubscription(t, server.URL))

	assert.ErrorIs(t, err, apperr.ErrDeadlineExceeded)
}
