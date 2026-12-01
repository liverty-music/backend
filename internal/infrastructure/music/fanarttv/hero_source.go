package fanarttv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

const (
	// imageHost is the only host an original is fetched from: fanart.tv's own
	// image host. A background's address comes from an external API and goes
	// into a request, so any other host is refused.
	imageHost = "assets.fanart.tv"
	// heroFetchTimeout bounds one download, connection and body included.
	heroFetchTimeout = 30 * time.Second
	// maxOriginalBytes is the size limit of an original: 10 MB.
	maxOriginalBytes = 10 << 20
)

// HeroSource implements entity.ArtistHeroSource over fanart.tv's image host.
type HeroSource struct {
	httpClient *http.Client
	host       string
	timeout    time.Duration
}

var _ entity.ArtistHeroSource = (*HeroSource)(nil)

// NewHeroSource returns a source that downloads originals through transport
// (nil means [http.DefaultTransport]). It never follows a redirect: the
// answer is handed back and treated as a permanent skip.
func NewHeroSource(transport http.RoundTripper) *HeroSource {
	return newHeroSource(transport, imageHost)
}

func newHeroSource(transport http.RoundTripper, host string) *HeroSource {
	return &HeroSource{
		httpClient: &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		host:    host,
		timeout: heroFetchTimeout,
	}
}

// FetchOriginal downloads the image at imageURL: only over HTTPS from the
// image host, within 30 seconds, following no redirect, reading at most 10 MB.
// A 3xx answer, 404, 410 and a body over 10 MB give no data and a skip reason;
// any other non-2xx status and any network failure are Unavailable.
func (s *HeroSource) FetchOriginal(ctx context.Context, imageURL string) ([]byte, entity.ArtistHeroSkip, error) {
	u, err := url.Parse(imageURL)
	if err != nil || u.Scheme != "https" || u.Host != s.host {
		return nil, entity.ArtistHeroSkipOtherHost, nil
	}

	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, entity.ArtistHeroSkipOtherHost, nil
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, "", apperr.Wrap(err, codes.Unavailable, "fetch artist background original")
	}
	defer func() { _ = resp.Body.Close() }()

	if skip, err := statusOutcome(resp); skip != entity.ArtistHeroSkipNone || err != nil {
		return nil, skip, err
	}
	return readOriginal(ctx, resp.Body)
}

// statusOutcome maps the answer's status to a skip (3xx, 404, 410, or a
// declared length over the limit) or an Unavailable error (any other non-2xx
// status); it returns neither for a 2xx answer that may be read.
func statusOutcome(resp *http.Response) (entity.ArtistHeroSkip, error) {
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return entity.ArtistHeroSkipRedirect, nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return entity.ArtistHeroSkipGone, nil
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return entity.ArtistHeroSkipNone, apperr.New(codes.Unavailable, fmt.Sprintf("image host answered status %d", resp.StatusCode))
	case resp.ContentLength > maxOriginalBytes:
		return entity.ArtistHeroSkipTooLarge, nil
	}
	return entity.ArtistHeroSkipNone, nil
}

// readOriginal reads the body up to the size limit. One byte over the limit
// tells a too-large body from one of exactly 10 MB.
func readOriginal(ctx context.Context, body io.Reader) ([]byte, entity.ArtistHeroSkip, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxOriginalBytes+1))
	if err != nil {
		// The caller's own cancellation (a shutdown) is not the host's failure.
		if errors.Is(err, context.Canceled) && ctx.Err() == nil {
			return nil, "", err
		}
		return nil, "", apperr.Wrap(err, codes.Unavailable, "read artist background original")
	}
	if len(data) > maxOriginalBytes {
		return nil, entity.ArtistHeroSkipTooLarge, nil
	}
	return data, entity.ArtistHeroSkipNone, nil
}
