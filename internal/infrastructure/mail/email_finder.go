package mail

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/config"
)

// postmarkSearchURL is Postmark's search of the sent messages of a server.
const postmarkSearchURL = "https://api.postmarkapp.com/messages/outbound"

// PostmarkEmailFinder implements [entity.EmailFinder] with Postmark's search
// of outbound messages by the email_id metadata the senders add.
type PostmarkEmailFinder struct {
	postmarkClient
}

// Compile-time interface compliance check.
var _ entity.EmailFinder = (*PostmarkEmailFinder)(nil)

// NewPostmarkEmailFinder creates a finder with the given Postmark settings.
func NewPostmarkEmailFinder(cfg config.PostmarkConfig, logger *logging.Logger) *PostmarkEmailFinder {
	return newPostmarkEmailFinder(postmarkSearchURL, cfg, logger)
}

func newPostmarkEmailFinder(searchURL string, cfg config.PostmarkConfig, logger *logging.Logger) *PostmarkEmailFinder {
	return &PostmarkEmailFinder{postmarkClient: newPostmarkClient(searchURL, cfg, logger)}
}

// postmarkSearchResponse is the part of Postmark's search answer that Find reads.
type postmarkSearchResponse struct {
	TotalCount int `json:"TotalCount"`
	Messages   []struct {
		MessageID string `json:"MessageID"`
	} `json:"Messages"`
}

// Find implements [entity.EmailFinder].
func (f *PostmarkEmailFinder) Find(ctx context.Context, id string) (string, bool, error) {
	attrs := slog.String("email_id", id)
	if id == "" {
		return "", false, apperr.New(codes.Internal, "the email id must not be empty", attrs)
	}
	query := url.Values{}
	query.Set("count", "1")
	query.Set("offset", "0")
	query.Set("metadata_"+emailIDMetadataKey, id)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.apiURL+"?"+query.Encode(), nil)
	if err != nil {
		return "", false, apperr.Wrap(err, codes.Internal, "failed to build the Postmark search", attrs)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Postmark-Server-Token", f.serverToken)

	resp, err := f.httpClient.Do(req)
	if err != nil {
		return "", false, apperr.Wrap(err, requestCode(err), "Postmark cannot be asked", attrs)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		cause := fmt.Errorf("postmark search: HTTP %d", resp.StatusCode)
		return "", false, apperr.Wrap(cause, codes.Unavailable, "Postmark cannot be asked", attrs)
	}
	var result postmarkSearchResponse
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", false, apperr.Wrap(err, codes.Internal, "failed to read the Postmark search answer", attrs)
	}
	if len(result.Messages) == 0 {
		return "", false, nil
	}
	return result.Messages[0].MessageID, true, nil
}

// NoopEmailFinder is used when no Postmark token is configured (local
// development): every call fails with Unavailable.
type NoopEmailFinder struct {
	logger *logging.Logger
}

// Compile-time interface compliance check.
var _ entity.EmailFinder = (*NoopEmailFinder)(nil)

// NewNoopEmailFinder creates a NoopEmailFinder.
func NewNoopEmailFinder(logger *logging.Logger) *NoopEmailFinder {
	return &NoopEmailFinder{logger: logger}
}

// Find returns Unavailable because no Postmark token is set.
func (f *NoopEmailFinder) Find(ctx context.Context, id string) (string, bool, error) {
	f.logger.Warn(ctx, "email search skipped: POSTMARK_SERVER_TOKEN is not configured", slog.String("email_id", id))
	return "", false, apperr.New(codes.Unavailable, "email is not configured")
}
