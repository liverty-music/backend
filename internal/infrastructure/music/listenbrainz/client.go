// Package listenbrainz provides a client for ListenBrainz Labs' similar-artists
// dataset (https://labs.api.listenbrainz.org), which lists the artists
// listeners play in the same sessions as a given artist, keyed by MusicBrainz
// artist MBIDs.
//
// Labs publishes no terms, rate limit or stability promise, and its host has
// answered with a browser-check HTML page instead of JSON. The client
// throttles itself to one request per second, sends the same identifying
// User-Agent as the MusicBrainz client, and treats any answer that is not a
// JSON array as Unavailable.
package listenbrainz

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/cenkalti/backoff/v7"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/httpx"
	"github.com/liverty-music/backend/pkg/throttle"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

const (
	baseURL = "https://labs.api.listenbrainz.org/similar-artists/json"
	// algorithm names the similar-artists dataset Labs serves: sessions of
	// the last 7500 days, at most 100 artists per seed. Checked on 2026-12-01
	// to answer 85 to 100 artists for Japanese artists.
	algorithm = "session_based_days_7500_session_300_contribution_5_threshold_10_limit_100_filter_True_skip_30"
	userAgent = "LivertyMusic/1.0.0 ( contact: support@liverty-music.app )"
	// rateLimitInterval keeps the client at one request per second, as the
	// MusicBrainz web service asks; Labs states no limit of its own.
	rateLimitInterval = 1 * time.Second
	// requestTimeout bounds one lookup, its retry included.
	requestTimeout = 10 * time.Second
	// maxBodyBytes bounds the answer read; 100 artists are about 25 KB.
	maxBodyBytes = 1 << 20
)

// similarArtist is one entry of the similar-artists answer.
type similarArtist struct {
	ArtistMBID string `json:"artist_mbid"`
	Name       string `json:"name"`
}

// client implements entity.SimilarArtistLister.
type client struct {
	httpClient *http.Client
	baseURL    string
	throttler  *throttle.Throttler
	logger     *logging.Logger
}

var _ entity.SimilarArtistLister = (*client)(nil)

// NewClient creates a ListenBrainz Labs client. A nil httpClient uses
// http.DefaultClient.
func NewClient(httpClient *http.Client, logger *logging.Logger) *client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &client{
		httpClient: httpClient,
		baseURL:    baseURL,
		throttler:  throttle.New(rateLimitInterval, 100),
		logger:     logger.With(slog.String("component", "listenbrainz")),
	}
}

// ListSimilar returns the artists Labs lists as similar to the artist, looked
// up by its MBID, in Labs' order (score, highest first): the first limit of
// them when limit is greater than 0, otherwise all of them. An MBID Labs does
// not know (an empty list or a 404) gives an empty result. A 429 or 5xx is
// retried once.
func (c *client) ListSimilar(ctx context.Context, artist *entity.Artist, limit int32) ([]*entity.Artist, error) {
	c.logger.Info(ctx, "listing similar artists", slog.String("mbid", artist.MBID))

	callerCtx := ctx
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	params := url.Values{}
	params.Set("artist_mbids", artist.MBID)
	params.Set("algorithm", algorithm)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"?"+params.Encode(), nil)
	if err != nil {
		return nil, apperr.Wrap(err, codes.Internal, "failed to create listenbrainz request")
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := c.doWithRetry(ctx, req)
	if err != nil {
		return nil, requestError(callerCtx, err, artist.MBID)
	}
	defer func() { _ = resp.Body.Close() }()

	entries, err := c.decode(ctx, resp, artist.MBID)
	if err != nil {
		return nil, err
	}
	if limit > 0 && int(limit) < len(entries) {
		entries = entries[:limit]
	}
	artists := make([]*entity.Artist, 0, len(entries))
	for _, e := range entries {
		artists = append(artists, entity.NewArtist(e.Name, e.ArtistMBID))
	}
	return artists, nil
}

// requestError maps a failure to get an answer: the caller's own end keeps
// its code; this client's timeout and every other failure is Unavailable.
func requestError(callerCtx context.Context, err error, mbid string) error {
	switch {
	case errors.Is(callerCtx.Err(), context.Canceled):
		return apperr.Wrap(err, codes.Canceled, "listenbrainz request canceled")
	case errors.Is(callerCtx.Err(), context.DeadlineExceeded):
		return apperr.Wrap(err, codes.DeadlineExceeded, "listenbrainz request ran out of time")
	}
	return apperr.Wrap(err, codes.Unavailable, "listenbrainz request failed", slog.String("mbid", mbid))
}

// decode reads the similar-artist entries of an answer: none for a 404 (an
// MBID Labs does not know), Unavailable for any other error status and for a
// body that is not a JSON array.
func (c *client) decode(ctx context.Context, resp *http.Response, mbid string) ([]similarArtist, error) {
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, nil
	case resp.StatusCode != http.StatusOK:
		err := apperr.New(codes.Unavailable, "listenbrainz returned an error status",
			slog.String("mbid", mbid), slog.Int("statusCode", resp.StatusCode))
		c.logger.Error(ctx, "listenbrainz request failed", err)
		return nil, err
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return nil, apperr.Wrap(err, codes.Unavailable, "failed to read listenbrainz response", slog.String("mbid", mbid))
	}
	var entries []similarArtist
	if err := json.Unmarshal(body, &entries); err != nil {
		// A browser-check page arrives as a 200 with HTML.
		err = apperr.Wrap(err, codes.Unavailable, "listenbrainz answered with something other than similar-artist data",
			slog.String("mbid", mbid), slog.String("contentType", resp.Header.Get("Content-Type")))
		c.logger.Error(ctx, "listenbrainz answer is not data", err)
		return nil, err
	}
	return entries, nil
}

// doWithRetry sends the request through the throttler and retries once on a
// retryable status (429, 503, 504) or a 500-class answer.
func (c *client) doWithRetry(ctx context.Context, req *http.Request) (*http.Response, error) {
	return backoff.Retry(ctx, func() (*http.Response, error) {
		var resp *http.Response
		tErr := c.throttler.Do(ctx, func() error {
			var err error
			resp, err = c.httpClient.Do(req)
			return err
		})
		if tErr != nil {
			return nil, tErr
		}
		if httpx.IsRetryableStatus(resp.StatusCode) || resp.StatusCode >= http.StatusInternalServerError {
			c.logger.Warn(ctx, "listenbrainz returned retryable status", slog.Int("statusCode", resp.StatusCode))
			_ = resp.Body.Close()
			return nil, httpx.RetryAfterFromResponse(resp)
		}
		return resp, nil
	},
		backoff.WithBackOff(backoff.NewConstantBackOff(time.Second)),
		backoff.WithMaxTries(2),
		backoff.WithMaxElapsedTime(0),
	)
}

// SetBaseURL points the client at another server; tests use it for an
// httptest server.
func (c *client) SetBaseURL(u string) {
	c.baseURL = u
}

// Close stops the throttler.
func (c *client) Close() error {
	c.throttler.Close()
	return nil
}
