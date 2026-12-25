// Package wikidata provides a client for the Wikidata Query Service, the
// knowledge base that tells which of a name's namesakes in the music catalog
// is well known (components/entity/artist/describe-namesakes).
//
// Usage conditions, read on 2026-11-30:
//
//  1. Licence. Wikidata's structured data is CC0
//     (https://www.wikidata.org/wiki/Wikidata:Licensing): it may be stored and
//     shown without attribution.
//
//  2. User-Agent. Automated clients must send a User-Agent that names the
//     application and a way to contact its operator
//     (https://foundation.wikimedia.org/wiki/Policy:Wikimedia_Foundation_User-Agent_Policy).
//
//  3. Limits. The query service allows each client 60 seconds of query time
//     per minute and 5 parallel queries, and answers more with HTTP 429, which
//     the client reports as Unavailable
//     (https://www.mediawiki.org/wiki/Wikidata_Query_Service/User_Manual#Query_limits).
//     A query of 50 MBIDs answered in 1.6 s on 2026-11-30, and the MBID check
//     sends one at a time.
package wikidata

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/api"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

const (
	endpoint = "https://query.wikidata.org/sparql"
	// userAgent names the application and its contact URL, as the
	// Wikimedia User-Agent policy asks of automated clients.
	userAgent = "LivertyMusic/1.0.0 ( https://liverty-music.app )"
	// batchSize is the most MBIDs one query asks about.
	batchSize = 50
	// queryTimeout is how long one query may take before it fails with
	// DeadlineExceeded; the service itself stops a query after 60 seconds.
	queryTimeout = 30 * time.Second
)

// mbidPattern is the form of an MBID: a UUID in lower case. Only MBIDs of this
// form are written into a query, so no given string can change it.
var mbidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Client implements entity.NamesakeDescriber with the Wikidata Query Service.
type Client struct {
	httpClient *http.Client
	endpoint   string
	logger     *logging.Logger
}

var _ entity.NamesakeDescriber = (*Client)(nil)

// NewClient creates a Wikidata client that sends its queries with httpClient.
func NewClient(httpClient *http.Client, logger *logging.Logger) *Client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &Client{
		httpClient: httpClient,
		endpoint:   endpoint,
		logger:     logger.With(slog.String("component", "wikidata")),
	}
}

// SetEndpoint points the client at another query endpoint. It is meant for
// tests that serve recorded responses.
func (c *Client) SetEndpoint(u string) {
	c.endpoint = u
}

// sparqlResponse is the SPARQL 1.1 JSON result of describeQuery.
type sparqlResponse struct {
	Results struct {
		Bindings []struct {
			MBID        sparqlValue  `json:"mbid"`
			Label       *sparqlValue `json:"label"`
			Description *sparqlValue `json:"description"`
		} `json:"bindings"`
	} `json:"results"`
}

type sparqlValue struct {
	Value string `json:"value"`
}

// DescribeNamesakes implements [entity.NamesakeDescriber]. It finds the items
// whose MusicBrainz artist ID (property P434) is one of the MBIDs, with their
// Japanese label and description, asking about at most 50 MBIDs per query.
// An MBID that is not a UUID in lower case cannot be linked to an item and is
// left out without asking.
func (c *Client) DescribeNamesakes(ctx context.Context, mbids []string) ([]*entity.NamesakeDescription, error) {
	valid := make([]string, 0, len(mbids))
	seen := make(map[string]bool, len(mbids))
	for _, m := range mbids {
		if mbidPattern.MatchString(m) && !seen[m] {
			seen[m] = true
			valid = append(valid, m)
		}
	}

	descriptions := newDescriptions(seen)
	for start := 0; start < len(valid); start += batchSize {
		batch := valid[start:min(start+batchSize, len(valid))]
		resp, err := c.query(ctx, describeQuery(batch))
		if err != nil {
			return nil, err
		}
		for _, b := range resp.Results.Bindings {
			descriptions.add(b.MBID.Value, b.Label, b.Description)
		}
	}
	return descriptions.list, nil
}

// descriptions collects one description per asked MBID from query results.
type descriptions struct {
	asked  map[string]bool
	byMBID map[string]*entity.NamesakeDescription
	list   []*entity.NamesakeDescription
}

func newDescriptions(asked map[string]bool) *descriptions {
	return &descriptions{asked: asked, byMBID: make(map[string]*entity.NamesakeDescription, len(asked)), list: []*entity.NamesakeDescription{}}
}

// add records one result row. An MBID that was not asked is ignored, and an
// MBID linked to several items takes the first text found.
func (ds *descriptions) add(mbid string, label, description *sparqlValue) {
	if !ds.asked[mbid] {
		return
	}
	d, ok := ds.byMBID[mbid]
	if !ok {
		d = &entity.NamesakeDescription{MBID: mbid}
		ds.byMBID[mbid] = d
		ds.list = append(ds.list, d)
	}
	if d.LocalName == nil && label != nil && label.Value != "" {
		d.LocalName = &label.Value
	}
	if d.Description == nil && description != nil && description.Value != "" {
		d.Description = &description.Value
	}
}

// describeQuery returns the SPARQL query for the items linked to mbids, which
// must match mbidPattern, with their Japanese label and description.
func describeQuery(mbids []string) string {
	values := make([]string, len(mbids))
	for i, m := range mbids {
		values[i] = `"` + m + `"`
	}
	return fmt.Sprintf(`SELECT ?mbid ?label ?description WHERE {
  VALUES ?mbid { %s }
  ?item wdt:P434 ?mbid .
  OPTIONAL { ?item rdfs:label ?label FILTER(LANG(?label) = "ja") }
  OPTIONAL { ?item schema:description ?description FILTER(LANG(?description) = "ja") }
}`, strings.Join(values, " "))
}

// query sends one SPARQL query and decodes its result.
func (c *Client) query(ctx context.Context, sparql string) (*sparqlResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	form := url.Values{"query": {sparql}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, apperr.Wrap(err, codes.Internal, "failed to create wikidata query request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/sparql-results+json")
	req.Header.Set("User-Agent", userAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, api.FromHTTP(err, nil, "wikidata query failed")
	}
	defer func() { _ = resp.Body.Close() }()

	if err := statusError(resp); err != nil {
		api.LogFailure(ctx, c.logger, "wikidata query failed", err, slog.Int("statusCode", resp.StatusCode))
		return nil, err
	}

	// A response for 50 MBIDs is a few kilobytes; the limit only guards
	// against an unexpected body.
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, api.FromHTTP(err, nil, "failed to read wikidata query response")
	}
	var data sparqlResponse
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, apperr.Wrap(err, codes.Internal, "failed to decode wikidata query response")
	}
	return &data, nil
}

// statusError returns the error of a response that is not a success, within
// the codes [entity.NamesakeDescriber] documents: a gateway timeout is
// DeadlineExceeded; every other server error and a throttled query (429, over
// the query service's limits) are Unavailable, since asking again later
// answers; any other status is a query the client should not have sent, which
// is Internal.
func statusError(resp *http.Response) error {
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusGatewayTimeout:
		return apperr.New(codes.DeadlineExceeded, "wikidata query timed out", slog.Int("statusCode", resp.StatusCode))
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
		return apperr.New(codes.Unavailable, "wikidata query service is unavailable", slog.Int("statusCode", resp.StatusCode))
	default:
		return apperr.New(codes.Internal, "wikidata query was refused", slog.Int("statusCode", resp.StatusCode))
	}
}
