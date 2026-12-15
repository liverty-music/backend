//go:build integration

package gemini

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-logging/logging"
)

// Event-linking accuracy gate (OpenSpec change widen-ticket-sale-discovery,
// design Decision 5). It runs the production TicketSaleSearcher on
// testdata/ticket_sale_events_fixture.json, series of production with the
// sales their official pages announce that had not closed on the day the
// pages were read, each labelled with the events its page says it is for, and
// scores the event_ids the searcher returns. Every call is a billed grounded
// call, so it runs only when GEMINI_SP_EVENTS_EVAL=1.
//
// The fixture is valid on the day it was read (its read_date): a sale closes
// and pages change. Run the evaluation on that day.
//
// Env:
//
//	GEMINI_SP_EVENTS_EVAL=1      enable
//	GCP_GEMINI_SEARCH_API_KEY    Gemini API key (Pulumi ESC liverty-music/dev, pulumiConfig.geminiSearchApiKey)
//	GEMINI_SP_EVAL_MODEL         model (default gemini-4-hydrogen)
//	GEMINI_SP_EVAL_THINKING      thinking level (default low)
//	GEMINI_SP_EVAL_CASES         comma list of series ids (default: all)
//	GEMINI_SP_EVAL_REPS          repetitions per series (default 3)
//	GEMINI_SP_EVENTS_NOW         the day of the run as YYYY-MM-DD, 12:00 Japan time
//	                             (default: the current time)
//
//	GEMINI_SP_EVENTS_EVAL=1 GCP_GEMINI_SEARCH_API_KEY=<key> \
//	  go test -tags=integration -count=1 -timeout=2h -v \
//	  -run TestTicketSaleEventsEval ./internal/infrastructure/gcp/gemini/

type eventsFixture struct {
	ReadDate string               `json:"read_date"`
	Series   []eventsFixtureSerie `json:"series"`
}

type eventsFixtureSerie struct {
	Artist          string               `json:"artist"`
	OfficialSiteURL string               `json:"official_site_url"`
	SeriesID        string               `json:"series_id"`
	Title           string               `json:"title"`
	TimeZone        string               `json:"time_zone"`
	Events          []eventsFixtureEvent `json:"events"`
	Sales           []eventsFixtureSale  `json:"sales"`
}

type eventsFixtureEvent struct {
	ID        string `json:"id"`
	Date      string `json:"date"`
	VenueName string `json:"venue"`
	AdminArea string `json:"admin_area"`
}

type eventsFixtureSale struct {
	Name       string `json:"name"`
	Method     string `json:"method"`
	ApplyStart string `json:"apply_start"`
	ApplyEnd   string `json:"apply_end"`
	SourceURL  string `json:"source_url"`
	ReadDate   string `json:"read_date"`
	// EventsStated is false when the page does not say which events the sale
	// is for; the right answer is then no event.
	EventsStated bool     `json:"events_stated"`
	EventIDs     []string `json:"event_ids"`
	// Partial is true when the sale is for only some events of its series.
	Partial bool `json:"partial"`
	// EventsMissing is true when the pages name events that are not in the
	// database yet; the right answer is then no event, and a wrong inclusion
	// is reported apart from the sales whose events exist.
	EventsMissing bool   `json:"events_missing"`
	Covers        string `json:"covers"`
}

// eventsSaleRun is one search's answer for one labelled sale.
type eventsSaleRun struct {
	Rep   int      `json:"rep"`
	Found bool     `json:"found"`
	IDs   []string `json:"ids"`
	// Exact: the answer equals the labelled events.
	Exact bool `json:"exact"`
	// Wrong are the events the answer names that the page does not.
	Wrong []string `json:"wrong"`
	// Missed are the labelled events the answer leaves out.
	Missed []string `json:"missed"`
	// Unread: the sale was returned naming no event.
	Unread bool `json:"unread"`
	// FoundOpen: the sale was returned although it had already opened.
	FoundOpen bool `json:"found_open"`
}

type eventsSaleResult struct {
	SeriesID string            `json:"series_id"`
	Artist   string            `json:"artist"`
	Title    string            `json:"title"`
	Sale     eventsFixtureSale `json:"sale"`
	Runs     []eventsSaleRun   `json:"runs"`
	// Differs: the answers of the runs that found the sale are not all the same.
	Differs bool `json:"differs"`
}

type eventsEvalReport struct {
	Model    string             `json:"model"`
	Thinking string             `json:"thinking"`
	Now      time.Time          `json:"now"`
	Reps     int                `json:"reps"`
	Sales    []eventsSaleResult `json:"sales"`
	// Extra describes each returned sale that matches no labelled sale.
	Extra   []string `json:"extra"`
	Failed  []string `json:"failed"`
	CostUSD float64  `json:"cost_usd_2027"`
}

func eventsFixtureRef(s eventsFixtureSerie) *entity.SalesSeriesRef {
	ref := &entity.SalesSeriesRef{SeriesID: s.SeriesID, Title: s.Title, TimeZone: s.TimeZone}
	for _, e := range s.Events {
		d, err := time.Parse(time.DateOnly, e.Date)
		if err != nil {
			panic(err)
		}
		ref.EventDates = append(ref.EventDates, d)
		ref.Events = append(ref.Events, &entity.SalesEventRef{
			ID: e.ID, Date: d, VenueName: e.VenueName, AdminArea: e.AdminArea,
		})
	}
	return ref
}

// eventsMethodMatches reports whether method is the sale's method; a fixture
// sale whose page names none ("any") matches either.
func eventsMethodMatches(fixture string, method entity.TicketSaleMethod) bool {
	switch fixture {
	case "first_come":
		return method == entity.TicketSaleMethodFirstCome
	case "lottery":
		return method == entity.TicketSaleMethodLottery
	}
	return true
}

// TestTicketSaleEventsEval measures how well the searcher names the events a
// sale is for. It fails only when the fixture is unusable; the owner reads
// the report.
func TestTicketSaleEventsEval(t *testing.T) {
	if os.Getenv("GEMINI_SP_EVENTS_EVAL") != "1" {
		t.Skip("set GEMINI_SP_EVENTS_EVAL=1 to run")
	}
	apiKey := os.Getenv("GCP_GEMINI_SEARCH_API_KEY")
	if apiKey == "" {
		t.Fatal("GCP_GEMINI_SEARCH_API_KEY is required")
	}
	model := envOr("GEMINI_SP_EVAL_MODEL", "gemini-4-hydrogen")
	thinking := envOr("GEMINI_SP_EVAL_THINKING", "low")
	reps := 3
	if v := os.Getenv("GEMINI_SP_EVAL_REPS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("GEMINI_SP_EVAL_REPS must be a positive integer, got %q", v)
		}
		reps = n
	}
	only := map[string]bool{}
	if v := os.Getenv("GEMINI_SP_EVAL_CASES"); v != "" {
		for id := range strings.SplitSeq(v, ",") {
			only[id] = true
		}
	}
	raw, err := os.ReadFile("testdata/ticket_sale_events_fixture.json")
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	var fx eventsFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("fixture: %v", err)
	}

	ctx := context.Background()
	logger, err := logging.New()
	if err != nil {
		t.Fatalf("logger: %v", err)
	}
	reporter := &spEvalReporter{}
	s, err := NewTicketSaleSearcher(ctx, TicketSaleSearcherConfig{
		APIKey: apiKey, Model: model, Thinking: thinking, Reporter: reporter,
	}, http.DefaultClient, logger)
	if err != nil {
		t.Fatalf("searcher: %v", err)
	}
	now := time.Now()
	if v := os.Getenv("GEMINI_SP_EVENTS_NOW"); v != "" {
		d, err := time.ParseInLocation(time.DateOnly, v, jst)
		if err != nil {
			t.Fatalf("GEMINI_SP_EVENTS_NOW: %v", err)
		}
		now = d.Add(12 * time.Hour)
	}
	s.now = func() time.Time { return now }

	report := &eventsEvalReport{Model: model, Thinking: thinking, Now: now, Reps: reps}
	index := map[string]int{} // series id + sale name -> report.Sales index
	for _, se := range fx.Series {
		for _, sale := range se.Sales {
			index[se.SeriesID+"|"+sale.Name] = len(report.Sales)
			report.Sales = append(report.Sales, eventsSaleResult{
				SeriesID: se.SeriesID, Artist: se.Artist, Title: se.Title, Sale: sale,
			})
		}
	}

	base := filepath.Join("testdata/ab_results", "ticket_sale_events_"+time.Now().UTC().Format("20060102T150405Z"))
	t.Logf("writing %s.json", base)
	save := func() {
		b, _ := json.MarshalIndent(report, "", "  ")
		if err := os.WriteFile(base+".json", b, 0o644); err != nil {
			t.Errorf("write results: %v", err)
		}
	}
	defer save()

	for rep := 1; rep <= reps; rep++ {
		for _, se := range fx.Series {
			if len(only) > 0 && !only[se.SeriesID] {
				continue
			}
			// The laptop's network and the service drop calls now and then, and
			// production retries a failed search at the next run, so the
			// evaluation retries a failed call up to 3 times in all.
			var got []*entity.DiscoveredTicketSale
			for attempt := 1; ; attempt++ {
				reporter.gens = nil
				got, err = s.SearchPublishedSales(ctx, &entity.PublishedSaleSearchInput{
					ArtistID: "eval", ArtistName: se.Artist, OfficialSiteURL: se.OfficialSiteURL,
					Series: []*entity.SalesSeriesRef{eventsFixtureRef(se)},
				})
				c := &spEvalCall{Model: model}
				reporter.fill(c)
				report.CostUSD += c.CostUSD2027
				if err == nil || attempt == 3 {
					break
				}
				t.Logf("%s rep %d attempt %d: %v", se.Title, rep, attempt, err)
				time.Sleep(30 * time.Second)
			}
			if err != nil {
				report.Failed = append(report.Failed, fmt.Sprintf("%s rep %d: %v", se.Title, rep, err))
				t.Logf("%s rep %d: %v", se.Title, rep, err)
				continue
			}
			scoreEventsSearch(report, index, se, rep, got, now)
			save()
			t.Logf("%s rep %d: returned %d", se.Title, rep, len(got))
		}
	}
	for i := range report.Sales {
		r := &report.Sales[i]
		var seen []string
		for _, run := range r.Runs {
			if run.Found {
				ids := slices.Clone(run.IDs)
				slices.Sort(ids)
				seen = append(seen, strings.Join(ids, ","))
			}
		}
		slices.Sort(seen)
		r.Differs = len(slices.Compact(seen)) > 1
	}
}

// scoreEventsSearch adds one search's answers to the report: a returned sale
// is the labelled sale of the same method and Japan-time start day.
func scoreEventsSearch(
	report *eventsEvalReport,
	index map[string]int,
	se eventsFixtureSerie,
	rep int,
	got []*entity.DiscoveredTicketSale,
	now time.Time,
) {
	used := make([]bool, len(got))
	for _, sale := range se.Sales {
		wantStart, _ := time.Parse(time.RFC3339, sale.ApplyStart)
		run := eventsSaleRun{Rep: rep, IDs: []string{}, Wrong: []string{}, Missed: []string{}}
		for i, c := range got {
			if c.SeriesID != se.SeriesID || !eventsMethodMatches(sale.Method, c.Method) ||
				spEvalStartDay(c.SaleStartTime) != spEvalStartDay(wantStart) {
				continue
			}
			used[i] = true
			run.Found = true
			run.FoundOpen = !c.SaleStartTime.After(now)
			run.IDs = append(run.IDs, c.EventIDs...)
		}
		if run.Found {
			want := sale.EventIDs
			if !sale.EventsStated {
				want = nil
			}
			for _, id := range run.IDs {
				if !slices.Contains(want, id) {
					run.Wrong = append(run.Wrong, id)
				}
			}
			for _, id := range want {
				if !slices.Contains(run.IDs, id) {
					run.Missed = append(run.Missed, id)
				}
			}
			run.Unread = len(run.IDs) == 0
			run.Exact = len(run.Wrong) == 0 && len(run.Missed) == 0
		}
		i := index[se.SeriesID+"|"+sale.Name]
		report.Sales[i].Runs = append(report.Sales[i].Runs, run)
	}
	for i, u := range used {
		if !u {
			report.Extra = append(report.Extra, fmt.Sprintf("%s: %s", se.Title, spEvalDescribe(got[i])))
		}
	}
}
