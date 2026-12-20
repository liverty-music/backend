// Package webpush provides a PushNotificationSender backed by the webpush-go library.
package webpush

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	wpush "github.com/SherClockHolmes/webpush-go"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/httpx"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// pushTTLSeconds is the Time-To-Live (in seconds) sent to the push service.
// A non-zero TTL is essential: with TTL=0 (the webpush-go zero value) the push
// service only delivers if the user agent is connected at that instant and
// silently drops the message otherwise — yet still returns 201, so the failure
// is invisible. 24h lets the push service store-and-forward across an offline
// device (e.g. overnight) so a ticket sale announcement is not missed.
const pushTTLSeconds = 24 * 60 * 60

// Sender implements entity.PushNotificationSender using the webpush-go library.
type Sender struct {
	httpClient     *http.Client
	vapidPublicKey string
	vapidPrivate   string
	vapidContact   string
}

// Compile-time interface compliance check.
var _ entity.PushNotificationSender = (*Sender)(nil)

// NewSender creates a new webpush Sender with VAPID credentials.
// vapidContact must be a mailto: or https: URI (e.g.,
// "mailto:admin@example.com"); it is the subject of the VAPID token.
func NewSender(vapidPublicKey, vapidPrivateKey, vapidContact string) *Sender {
	return &Sender{
		httpClient:     &http.Client{Timeout: 10 * time.Second},
		vapidPublicKey: vapidPublicKey,
		vapidPrivate:   vapidPrivateKey,
		vapidContact:   vapidContact,
	}
}

// Send delivers the payload to the given push subscription endpoint. The
// request ends with ctx, so a workflow that stops or whose step times out does
// not wait for the push service.
func (s *Sender) Send(ctx context.Context, payload []byte, tag string, sub *entity.PushSubscription) error {
	resp, err := wpush.SendNotificationWithContext(ctx, payload, &wpush.Subscription{
		Endpoint: sub.Endpoint,
		Keys: wpush.Keys{
			P256dh: sub.P256dh,
			Auth:   sub.Auth,
		},
	}, &wpush.Options{
		HTTPClient:      s.httpClient,
		VAPIDPublicKey:  s.vapidPublicKey,
		VAPIDPrivateKey: s.vapidPrivate,
		// The library adds "mailto:" to a subscriber that is not an https:
		// URL, so an address is passed without it.
		Subscriber: strings.TrimPrefix(s.vapidContact, "mailto:"),
		TTL:        pushTTLSeconds,
		Topic:      topicOf(tag),
		Urgency:    wpush.UrgencyHigh,
	})

	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
		// 404 and 410 both say the subscription is gone (RFC 8030 section 7.2;
		// FCM answers 404 for an unregistered one).
		if resp.StatusCode == http.StatusGone || resp.StatusCode == http.StatusNotFound {
			return apperr.New(codes.NotFound, "push subscription is no longer valid")
		}
		if resp.StatusCode >= http.StatusBadRequest {
			var attrs []slog.Attr
			if body := httpx.CaptureResponseBody(resp.Body); body != "" {
				attrs = append(attrs, slog.String("responseBody", body))
			}
			return apperr.New(statusCode(resp.StatusCode), fmt.Sprintf("push service returned status %d", resp.StatusCode), attrs...)
		}
	}

	if err != nil {
		return apperr.Wrap(err, sendCode(err), "send push notification")
	}
	return nil
}

// topicOf returns the Topic header value of a grouping tag. The header takes
// at most 32 characters of the URL-safe base64 alphabet (RFC 8030 section
// 5.4), and a tag is longer and holds other characters, so the topic is the
// first 24 bytes of the tag's SHA-256 digest, encoded without padding: 32
// characters. An empty tag has no topic.
func topicOf(tag string) string {
	if tag == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(tag))
	return base64.RawURLEncoding.EncodeToString(sum[:24])
}

// statusCode maps a push service's error status: a rate limit or a server
// error is temporary.
func statusCode(status int) codes.Code {
	if status == http.StatusTooManyRequests || status >= http.StatusInternalServerError {
		return codes.Unavailable
	}
	return codes.Internal
}

// sendCode maps a send that got no answer: a request that could not be sent
// or was not answered in time is temporary; anything else, such as a
// subscription with unusable keys, is not.
func sendCode(err error) codes.Code {
	urlErr, ok := errors.AsType[*url.Error](err)
	switch {
	case !ok:
		return codes.Internal
	case urlErr.Timeout():
		return codes.DeadlineExceeded
	default:
		return codes.Unavailable
	}
}
