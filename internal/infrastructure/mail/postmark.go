// Package mail sends transactional email through Postmark's HTTP API, on the
// same Postmark account (and sender domain) Zitadel already uses. The server
// API token is provisioned in GCP Secret Manager and injected through ESO as
// POSTMARK_SERVER_TOKEN.
package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

// postmarkAPIURL is Postmark's single-email endpoint.
const postmarkAPIURL = "https://api.postmarkapp.com/email"

// postmarkBlackHoleDomain is Postmark's black hole domain. Postmark drops
// mail sent there, but still counts it toward the monthly sending volume, and
// the free plan allows no overage. The prod E2E test users have their address
// there, so every E2E run would spend that volume. The client skips the
// request instead: the outcome is the same (nobody receives the mail).
// https://postmarkapp.com/support/article/1213-best-practices-for-testing-your-emails-through-postmark
const postmarkBlackHoleDomain = "@blackhole.postmarkapp.com"

// postmarkHTTPTimeout bounds every Postmark call.
const postmarkHTTPTimeout = 15 * time.Second

// orderConfirmationTag tags confirmation emails in Postmark's activity log.
const orderConfirmationTag = "order-confirmation"

// orderCancellationTag tags the cancellation notices in Postmark's activity
// log.
const orderCancellationTag = "order-cancellation"

// orderRefundTag tags the refund notices in Postmark's activity log.
const orderRefundTag = "order-refund"

// postmarkClient posts single emails to Postmark's transactional message
// stream. The senders of this package share it.
type postmarkClient struct {
	httpClient     *http.Client
	apiURL         string
	serverToken    string
	fromAddress    string
	replyToAddress string
	messageStream  string
	logger         *logging.Logger
}

func newPostmarkClient(apiURL string, cfg config.PostmarkConfig, logger *logging.Logger) postmarkClient {
	return postmarkClient{
		httpClient:     &http.Client{Timeout: postmarkHTTPTimeout},
		apiURL:         apiURL,
		serverToken:    cfg.ServerToken,
		fromAddress:    cfg.FromAddress,
		replyToAddress: cfg.ReplyToAddress,
		messageStream:  cfg.MessageStream,
		logger:         logger,
	}
}

// PostmarkOrderMailer implements [entity.OrderMailer] with
// Postmark's transactional message stream.
type PostmarkOrderMailer struct {
	postmarkClient
}

// Compile-time interface compliance check.
var _ entity.OrderMailer = (*PostmarkOrderMailer)(nil)

// NewPostmarkOrderMailer creates a sender with the given Postmark settings.
func NewPostmarkOrderMailer(cfg config.PostmarkConfig, logger *logging.Logger) *PostmarkOrderMailer {
	return newPostmarkOrderMailer(postmarkAPIURL, cfg, logger)
}

func newPostmarkOrderMailer(apiURL string, cfg config.PostmarkConfig, logger *logging.Logger) *PostmarkOrderMailer {
	return &PostmarkOrderMailer{
		postmarkClient: newPostmarkClient(apiURL, cfg, logger),
	}
}

// SendConfirmationEmail implements [entity.OrderMailer].
func (s *PostmarkOrderMailer) SendConfirmationEmail(ctx context.Context, emailID string, orderID entity.OrderID, to string, msg entity.OrderConfirmationEmail) (string, error) {
	return s.sendOrderEmail(ctx, emailID, orderID, to, entity.OrderEmail(msg), orderConfirmationTag)
}

// SendCancellationEmail implements [entity.OrderMailer].
func (s *PostmarkOrderMailer) SendCancellationEmail(ctx context.Context, emailID string, orderID entity.OrderID, to string, msg entity.OrderEmail) (string, error) {
	return s.sendOrderEmail(ctx, emailID, orderID, to, msg, orderCancellationTag)
}

// SendRefundEmail implements [entity.OrderMailer].
func (s *PostmarkOrderMailer) SendRefundEmail(ctx context.Context, emailID string, orderID entity.OrderID, to string, msg entity.OrderEmail) (string, error) {
	return s.sendOrderEmail(ctx, emailID, orderID, to, msg, orderRefundTag)
}

// sendOrderEmail sends msg about the Order to the address, tagged tag, and
// records nothing.
func (s *PostmarkOrderMailer) sendOrderEmail(ctx context.Context, emailID string, orderID entity.OrderID, to string, msg entity.OrderEmail, tag string) (string, error) {
	attrs := slog.String("order_id", string(orderID))
	if to == "" || msg.Subject == "" || msg.TextBody == "" {
		return "", apperr.New(codes.InvalidArgument, "the address and the message must not be empty", attrs)
	}
	return s.post(ctx, emailID, to, msg.Subject, msg.TextBody, tag, map[string]string{"order_id": string(orderID)}, attrs)
}

// postmarkEmail is the request body of Postmark's single-email endpoint.
type postmarkEmail struct {
	From          string            `json:"From"`
	ReplyTo       string            `json:"ReplyTo,omitempty"`
	To            string            `json:"To"`
	Subject       string            `json:"Subject"`
	TextBody      string            `json:"TextBody"`
	Tag           string            `json:"Tag"`
	MessageStream string            `json:"MessageStream"`
	Metadata      map[string]string `json:"Metadata,omitempty"`
}

// postmarkResponse is the response body of Postmark's single-email endpoint.
type postmarkResponse struct {
	ErrorCode int    `json:"ErrorCode"`
	Message   string `json:"Message"`
	MessageID string `json:"MessageID"`
}

// post sends one email to Postmark, tagged tag, with metadata and the log
// attributes attrs, and returns the id Postmark gave the message. A non-empty
// emailID is added to the metadata as email_id, which [PostmarkEmailFinder]
// searches by. A request Postmark refuses on its merits fails with
// InvalidArgument; any other failure with Unavailable (DeadlineExceeded when
// Postmark did not answer in time). An email to Postmark's black hole domain
// is not sent and counts as sent, with no message id (see
// [postmarkBlackHoleDomain]).
func (s *postmarkClient) post(ctx context.Context, emailID, to, subject, textBody, tag string, metadata map[string]string, attrs ...slog.Attr) (string, error) {
	if strings.HasSuffix(strings.ToLower(to), postmarkBlackHoleDomain) {
		s.logger.Info(ctx, "email to the black hole domain skipped", append(attrs, slog.String("tag", tag))...)
		return "", nil
	}
	if emailID != "" {
		metadata = withEmailID(metadata, emailID)
	}
	body, err := json.Marshal(postmarkEmail{
		From:          s.fromAddress,
		ReplyTo:       s.replyToAddress,
		To:            to,
		Subject:       subject,
		TextBody:      textBody,
		Tag:           tag,
		MessageStream: s.messageStream,
		Metadata:      metadata,
	})
	if err != nil {
		return "", apperr.Wrap(err, codes.Internal, "failed to encode the email", attrs...)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.apiURL, bytes.NewReader(body))
	if err != nil {
		return "", apperr.Wrap(err, codes.Internal, "failed to build the Postmark request", attrs...)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Postmark-Server-Token", s.serverToken)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		// Every failed send is logged here or at the rejection below: the
		// "Email Sending Failing" alert counts these two messages, and a
		// caller that retries may log nothing.
		s.logger.Warn(ctx, "email could not reach Postmark", append(attrs,
			slog.String("tag", tag),
			slog.String("cause", err.Error()),
		)...)
		return "", apperr.Wrap(err, requestCode(err), "email cannot be sent", attrs...)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))

	var result postmarkResponse
	_ = json.Unmarshal(raw, &result)
	if resp.StatusCode == http.StatusOK && result.ErrorCode == 0 {
		s.logger.Info(ctx, "email sent", append(attrs,
			slog.String("tag", tag),
			slog.String("postmark_message_id", result.MessageID),
		)...)
		return result.MessageID, nil
	}

	cause := fmt.Errorf("postmark: HTTP %d, error code %d: %s", resp.StatusCode, result.ErrorCode, result.Message)
	s.logger.Warn(ctx, "email rejected by Postmark", append(attrs,
		slog.String("tag", tag),
		slog.Int("http_status", resp.StatusCode),
		slog.Int("postmark_error_code", result.ErrorCode),
	)...)
	// A request Postmark refuses on its merits (422) is not retried into
	// success; anything else (5xx, 429, auth) means mail cannot be sent now.
	if resp.StatusCode == http.StatusUnprocessableEntity {
		return "", apperr.Wrap(cause, codes.InvalidArgument, "Postmark rejected the email", attrs...)
	}
	return "", apperr.Wrap(cause, codes.Unavailable, "email cannot be sent", attrs...)
}

// NoopOrderMailer is used when no Postmark token is configured (local
// development): every call fails with Unavailable.
type NoopOrderMailer struct {
	logger *logging.Logger
}

// Compile-time interface compliance check.
var _ entity.OrderMailer = (*NoopOrderMailer)(nil)

// NewNoopOrderMailer creates a NoopOrderMailer.
func NewNoopOrderMailer(logger *logging.Logger) *NoopOrderMailer {
	return &NoopOrderMailer{logger: logger}
}

// SendConfirmationEmail returns Unavailable because no Postmark token is set.
func (s *NoopOrderMailer) SendConfirmationEmail(ctx context.Context, _ string, orderID entity.OrderID, to string, msg entity.OrderConfirmationEmail) (string, error) {
	s.logger.Warn(ctx, "order confirmation email skipped: POSTMARK_SERVER_TOKEN is not configured",
		slog.String("order_id", string(orderID)))
	return "", apperr.New(codes.Unavailable, "email is not configured")
}

// SendCancellationEmail returns Unavailable because no Postmark token is set.
func (s *NoopOrderMailer) SendCancellationEmail(ctx context.Context, _ string, orderID entity.OrderID, _ string, _ entity.OrderEmail) (string, error) {
	s.logger.Warn(ctx, "order cancellation email skipped: POSTMARK_SERVER_TOKEN is not configured",
		slog.String("order_id", string(orderID)))
	return "", apperr.New(codes.Unavailable, "email is not configured")
}

// SendRefundEmail returns Unavailable because no Postmark token is set.
func (s *NoopOrderMailer) SendRefundEmail(ctx context.Context, _ string, orderID entity.OrderID, _ string, _ entity.OrderEmail) (string, error) {
	s.logger.Warn(ctx, "order refund email skipped: POSTMARK_SERVER_TOKEN is not configured",
		slog.String("order_id", string(orderID)))
	return "", apperr.New(codes.Unavailable, "email is not configured")
}

// withEmailID returns metadata with the email_id of the Email added, leaving
// the given map as it is.
func withEmailID(metadata map[string]string, emailID string) map[string]string {
	out := make(map[string]string, len(metadata)+1)
	maps.Copy(out, metadata)
	out[emailIDMetadataKey] = emailID
	return out
}

// emailIDMetadataKey is the metadata key that carries the id of an Email, which
// the mail service finds a message by.
const emailIDMetadataKey = "email_id"

// requestCode is the code of a request that got no answer: one that timed out
// is DeadlineExceeded, any other cannot be sent for now.
func requestCode(err error) codes.Code {
	if urlErr, ok := errors.AsType[*url.Error](err); ok && urlErr.Timeout() {
		return codes.DeadlineExceeded
	}
	return codes.Unavailable
}

// isTemporary reports whether err says the mail service could not be reached
// for now (Unavailable or DeadlineExceeded).
func isTemporary(err error) bool {
	return errors.Is(err, apperr.ErrUnavailable) || errors.Is(err, apperr.ErrDeadlineExceeded)
}
