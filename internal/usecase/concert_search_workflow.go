package usecase

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"

	"github.com/liverty-music/backend/internal/entity"
)

// WorkflowSearchConcerts is the registered name of ConcertUseCase.RunSearch.
const WorkflowSearchConcerts = "search-concerts"

// ConcertSearchQueue is the queue every search-concerts run waits on. Its rate
// limiter lets at most ConcertSearchQueueStarts runs start in each
// ConcertSearchQueuePeriod across the platform. The limit is on starts, not on
// running runs, so a run waiting to retry its search delays no later one for
// longer than a period.
const (
	ConcertSearchQueue       = "concert-search"
	ConcertSearchQueueStarts = 8
	ConcertSearchQueuePeriod = time.Minute
)

// searchRetryTries is more tries of the search step than the window allows
// (the 20 hours hold fewer than 30), so the window ends the retries.
const searchRetryTries = 40

const (
	// searchWindow is how long after its search time a search may keep trying.
	// No attempt calls the external search later than that. It is shorter than
	// a day, so a search that gives up frees the Artist before the next daily
	// run at the same hour.
	searchWindow = 20 * time.Hour

	// searchRetryDelay is the wait before the first retry of a busy search;
	// it doubles with each further retry up to searchMaxRetryDelay.
	searchRetryDelay    = time.Minute
	searchMaxRetryDelay = time.Hour
)

// ConcertSearchAttempt is the input of one search-concerts run: one attempt of
// the search of an Artist.
type ConcertSearchAttempt struct {
	ArtistID string `json:"artist_id"`
	// SearchTime is the search time of the Artist's ConcertSearch the search
	// belongs to.
	SearchTime time.Time     `json:"search_time"`
	Trigger    SearchTrigger `json:"trigger"`
	// Attempt counts the search's attempts from 1.
	Attempt int `json:"attempt"`
	// LastErrorKind is the error kind of the previous attempt's call, empty on
	// the first attempt. An attempt too late to call the search ends it with
	// this kind.
	LastErrorKind string `json:"last_error_kind,omitempty"`
}

// searchAttemptID names one attempt of a search, so each attempt runs once.
func searchAttemptID(artistID string, searchTime time.Time, attempt int) string {
	return WorkflowSearchConcerts + ":" + artistID + ":" +
		strconv.FormatInt(searchTime.UnixMicro(), 10) + ":" + strconv.Itoa(attempt)
}

// retryDelay is the wait between the end of the attempt number attempt and the
// start of the next one.
func retryDelay(attempt int) time.Duration {
	d := searchRetryDelay
	for i := 1; i < attempt && d < searchMaxRetryDelay; i++ {
		d *= 2
	}
	return min(d, searchMaxRetryDelay)
}

// searchCheck is what an attempt finds before it searches.
type searchCheck struct {
	// Replaced is true when the ConcertSearch is no longer pending with the
	// attempt's search time.
	Replaced bool `json:"replaced"`
	// Barred is true when the Artist may no longer be searched: its activity
	// has ended, or an active Organizer represents it.
	Barred bool `json:"barred"`
}

// searchCall is the result of the search step. A busy or failed search is a
// result, not an error, so the step is never retried for it.
type searchCall struct {
	// Called is true when this attempt called the external search.
	Called bool `json:"called"`
	// Busy is true when the search is to be tried again: the external search
	// failed with Unavailable or DeadlineExceeded, or it was too late to call
	// it.
	Busy bool `json:"busy"`
	// ErrorKind is the error kind of a busy or failed search; empty for one
	// that succeeded.
	ErrorKind string `json:"error_kind,omitempty"`
	// EndTime is when the step ended, from which the next attempt's start is
	// counted.
	EndTime time.Time `json:"end_time"`
	// ArtistName and Series are the new concerts of a search that succeeded.
	ArtistName string                     `json:"artist_name,omitempty"`
	Series     []*entity.DiscoveredSeries `json:"series,omitempty"`
}

// searchEnd is how a search ended.
type searchEnd struct {
	// Failed ends the ConcertSearch as failed, otherwise completed.
	Failed    bool
	ErrorKind string
	// SeriesCount and EventCount are what the search handed on.
	SeriesCount int
	EventCount  int
	// Called is true when some attempt of the search called the external
	// search; only such a search reports its outcome.
	Called bool
}

// RunSearch is the search-concerts workflow: one attempt of an Artist's
// concert search. It checks that the search is still current and the Artist
// may still be searched, calls the external search once, and then either
// starts the next attempt (the search was busy and there is time left), hands
// the new concerts on to create-from-discovered, or records how the search
// ended. A search that ends as failed ends the run with that failure, which an
// admin is told about.
func (uc *concertUseCase) RunSearch(ctx context.Context, f Flow, in ConcertSearchAttempt) (struct{}, error) {
	check, err := Step(ctx, f, "check", func(ctx context.Context) (searchCheck, error) {
		return uc.checkSearch(ctx, in)
	})
	if err != nil || check.Replaced {
		return struct{}{}, err
	}
	// An attempt after the first follows one that called the external search.
	calledBefore := in.Attempt > 1
	if check.Barred {
		return uc.endSearch(ctx, f, in, searchEnd{Called: calledBefore})
	}

	patched, err := f.Patched(ctx, "search-step-retry")
	if err != nil {
		return struct{}{}, err
	}
	var call searchCall
	if patched {
		call, err = uc.searchWithRetries(ctx, f, in)
	} else {
		call, err = Step(ctx, f, "search", func(ctx context.Context) (searchCall, error) {
			return uc.searchOnce(ctx, in)
		})
	}
	if err != nil {
		return struct{}{}, err
	}
	called := calledBefore || call.Called

	// A run started before the step retried hands a busy search to its next
	// attempt.
	if call.Busy && !patched {
		delay := retryDelay(in.Attempt)
		if call.EndTime.Add(delay).Before(in.SearchTime.Add(searchWindow)) {
			next := in
			next.Attempt++
			next.LastErrorKind = call.ErrorKind
			return struct{}{}, f.Start(ctx, WorkflowSearchConcerts,
				searchAttemptID(in.ArtistID, in.SearchTime, next.Attempt), next,
				WithQueue(ConcertSearchQueue), WithDelay(delay), WithTimeout(messageTimeout))
		}
	}
	if call.ErrorKind != "" || call.Busy {
		return uc.endSearch(ctx, f, in, searchEnd{Failed: true, ErrorKind: call.ErrorKind, Called: called})
	}
	return uc.handOn(ctx, f, in, call, called)
}

// checkSearch reads the Artist's ConcertSearch and the Artist again, because
// an attempt can run hours after the search was requested. A failure to check
// the Artist's representation is the step's error, so nothing is searched
// without knowing.
func (uc *concertUseCase) checkSearch(ctx context.Context, in ConcertSearchAttempt) (searchCheck, error) {
	search, err := uc.concertSearchRepo.GetByArtistID(ctx, in.ArtistID)
	if errors.Is(err, apperr.ErrNotFound) {
		return searchCheck{Replaced: true}, nil
	}
	if err != nil {
		return searchCheck{}, fmt.Errorf("failed to get concert search: %w", err)
	}
	if search.Status != entity.ConcertSearchStatusPending || search.SearchTime.UnixMicro() != in.SearchTime.UnixMicro() {
		return searchCheck{Replaced: true}, nil
	}
	artist, err := uc.artistRepo.Get(ctx, in.ArtistID)
	if err != nil {
		return searchCheck{}, fmt.Errorf("failed to get artist: %w", err)
	}
	if !artist.IsActive() {
		return searchCheck{Barred: true}, nil
	}
	represented, err := uc.isRepresented(ctx, in.ArtistID)
	if err != nil {
		return searchCheck{}, err
	}
	return searchCheck{Barred: represented}, nil
}

// searchOnce reads what the search needs, calls the external search once and
// returns the series left after leaving out the events already published or
// pending review. It does not call the search once the search window has
// passed. A read that fails with Unavailable or DeadlineExceeded is returned
// as an error, so the step is tried again before anything was called; every
// other failure is part of the result.
//
// Deduplication uses `(local_event_date, listed_venue_name)` matching via
// `entity.FilterNewSeries`, aligned with the DB-level natural key
// `UNIQUE (series_id, local_event_date, venue_id)` enforced by the events
// table. It avoids unnecessary hand-over/UPSERT round-trips for re-scrapes;
// the DB natural key is the source of truth and uses the resolved `venue_id`
// instead of the raw listed name, so the application key is a best-effort
// upstream filter.
func (uc *concertUseCase) searchOnce(ctx context.Context, in ConcertSearchAttempt) (searchCall, error) {
	artist, err := uc.artistRepo.Get(ctx, in.ArtistID)
	if err != nil {
		return uc.readFailed(ctx, in, fmt.Errorf("failed to get artist: %w", err))
	}
	// A missing official site is not an error; the search runs without one.
	site, err := uc.artistRepo.GetOfficialSite(ctx, in.ArtistID)
	if errors.Is(err, apperr.ErrNotFound) {
		site, err = nil, nil
	}
	if err != nil {
		return uc.readFailed(ctx, in, fmt.Errorf("failed to get official site: %w", err))
	}

	// One instant for the whole attempt: the search leaves out events dated
	// before the current date at their Venue at now, and the concerts it is
	// compared against are the upcoming ones at the same instant.
	now := uc.clock()

	existing, err := uc.concertRepo.ListUpcomingByArtist(ctx, in.ArtistID, now)
	if err != nil {
		return uc.readFailed(ctx, in, fmt.Errorf("failed to list existing concerts: %w", err))
	}
	// Pending concert candidates are left out so they are not staged again.
	pendingKeys, err := uc.concertCandidateRepo.ListPendingDedupKeysByArtist(ctx, in.ArtistID)
	if err != nil {
		return uc.readFailed(ctx, in, fmt.Errorf("failed to list pending concert candidate keys: %w", err))
	}
	// A listing an admin settled (rejected, or kept as a duplicate) is left
	// out while it is found unchanged; a corrected listing is staged again.
	rejected, err := uc.rejectedConcertRepo.ListByArtist(ctx, in.ArtistID)
	if err != nil {
		return uc.readFailed(ctx, in, fmt.Errorf("failed to list rejected concerts: %w", err))
	}

	if !uc.clock().Before(in.SearchTime.Add(searchWindow)) {
		return searchCall{Busy: true, ErrorKind: in.LastErrorKind, EndTime: uc.clock()}, nil
	}

	scraped, err := uc.concertSearcher.Search(ctx, artist, site, now)
	if err != nil {
		// The run itself was cancelled: not an outcome of the search, so the
		// engine gets the error and a resumed run searches again.
		if ctx.Err() != nil {
			return searchCall{}, err
		}
		uc.logSearchFailure(ctx, in, err)
		return searchCall{
			Called:    true,
			Busy:      isTransient(err),
			ErrorKind: errorCode(err),
			EndTime:   uc.clock(),
		}, nil
	}
	return searchCall{
		Called:     true,
		EndTime:    uc.clock(),
		ArtistName: artist.Name,
		Series:     uc.filterNewSeries(ctx, in.ArtistID, scraped, existing, pendingKeys, rejected),
	}, nil
}

// logSearchFailure records a failed call of the external search. A transient
// failure is expected while the service is busy, so it is information, also on
// the attempt after which the search gives up: it raises no alert, and the
// count of failed outcomes shows how often it stayed busy for the whole window. Any other failure fails the
// search and is an error, which alerts: a refused account or a broken request
// needs an admin.
func (uc *concertUseCase) logSearchFailure(ctx context.Context, in ConcertSearchAttempt, err error) {
	attrs := []slog.Attr{
		slog.String("artist_id", in.ArtistID),
		slog.Int("attempt", in.Attempt),
	}
	if isTransient(err) {
		uc.logger.Info(ctx, "concert search attempt failed", append(attrs, slog.Any("error", err))...)
		return
	}
	uc.logger.Error(ctx, "concert search failed", err, attrs...)
}

// readFailed turns the failure of a read before the external search into the
// search step's outcome: a transient one, and any failure of a cancelled run,
// is the step's error; any other fails the search.
func (uc *concertUseCase) readFailed(ctx context.Context, in ConcertSearchAttempt, err error) (searchCall, error) {
	if isTransient(err) || ctx.Err() != nil {
		return searchCall{}, err
	}
	uc.logger.Error(ctx, "concert search could not read what it needs", err,
		slog.String("artist_id", in.ArtistID),
	)
	return searchCall{ErrorKind: errorCode(err), EndTime: uc.clock()}, nil
}

// filterNewSeries leaves out of scraped the events already published
// (existing), pending review (pendingKeys) or settled by an admin with the
// same listing (rejected), and the series that empties.
func (uc *concertUseCase) filterNewSeries(
	ctx context.Context,
	artistID string,
	scraped []*entity.DiscoveredSeries,
	existing []*entity.Concert,
	pendingKeys []entity.ConcertCandidateDedupKey,
	rejected []*entity.RejectedConcert,
) []*entity.DiscoveredSeries {
	scrapedEvents := entity.SumSeriesEvents(scraped)

	// Deduplicate against published concerts, per event while preserving grouping.
	_, filterSpan := otel.Tracer("usecase/concert").Start(ctx, "FilterNewConcerts")
	newSeries := entity.FilterNewSeries(scraped, existing)
	filterSpan.SetAttributes(
		attribute.Int("filter.scraped_count", scrapedEvents),
		attribute.Int("filter.new_count", entity.SumSeriesEvents(newSeries)),
	)
	filterSpan.End()

	// Further deduplicate against pending concert candidates: events pending
	// review are dropped and a series emptied by that is removed entirely.
	newSeries = entity.DropPending(newSeries, pendingKeys)
	newSeries = entity.DropRejected(artistID, newSeries, rejected)

	if filtered := scrapedEvents - entity.SumSeriesEvents(newSeries); filtered > 0 {
		uc.logger.Debug(ctx, "filtered existing/duplicate events (same date)",
			slog.String("artist_id", artistID),
			slog.Int("filtered_count", filtered),
		)
	}
	return newSeries
}

// handOn starts create-from-discovered with the new concerts of a successful
// search, once per search, records the discovery and ends the search. With no
// new concert it starts nothing.
func (uc *concertUseCase) handOn(ctx context.Context, f Flow, in ConcertSearchAttempt, call searchCall, called bool) (struct{}, error) {
	events := entity.SumSeriesEvents(call.Series)
	if events == 0 {
		uc.logger.Debug(ctx, "no new concerts after deduplication",
			slog.String("artist_id", in.ArtistID),
		)
		return uc.endSearch(ctx, f, in, searchEnd{Called: called})
	}

	// A run started before the discovery queue replays without its deadline
	// step and starts the batch as it did then, on the default queue.
	patched, err := f.Patched(ctx, "discovery-queue")
	if err != nil {
		return struct{}{}, err
	}
	// The default queue and a timeout of a day: Start refuses a workflow with
	// no deadline, and a timeout adds no step to the replay.
	opts := []StartOption{WithTimeout(messageTimeout)}
	if patched {
		if opts, err = discoveryQueueStart(ctx, f, uc.clock); err != nil {
			return struct{}{}, err
		}
	}
	err = f.Start(ctx, WorkflowCreateFromDiscovered, discoveryWorkflowID(in.ArtistID, in.SearchTime),
		entity.ConcertDiscoveredData{ArtistID: in.ArtistID, ArtistName: call.ArtistName, Series: call.Series}, opts...)
	if err != nil {
		// A conflict or a cancellation of this run is the engine's to handle.
		if errors.Is(err, apperr.ErrAborted) || errors.Is(err, apperr.ErrCanceled) {
			return struct{}{}, err
		}
		uc.logger.Error(ctx, "failed to start create-from-discovered", err,
			slog.String("artist_id", in.ArtistID),
			slog.Int("concert_count", events),
		)
		return uc.endSearch(ctx, f, in, searchEnd{Failed: true, ErrorKind: errorCode(err), Called: called})
	}
	uc.logger.Info(ctx, "started create-from-discovered",
		slog.String("artist_id", in.ArtistID),
		slog.String("artist_name", call.ArtistName),
		slog.Int("series_count", len(call.Series)),
		slog.Int("concert_count", events),
	)

	// Record the discovery so the discoveryWindow skip suppresses redundant
	// re-searches until the next announcement cycle is likely.
	_, markErr := Step(ctx, f, "hand-on", func(ctx context.Context) (struct{}, error) {
		return struct{}{}, uc.markSearchFound(ctx, in.ArtistID)
	})
	if errors.Is(markErr, apperr.ErrAborted) || errors.Is(markErr, apperr.ErrCanceled) {
		return struct{}{}, markErr
	}
	// The concerts are handed on, so the search is completed even when its
	// discovery could not be recorded: left pending, it would keep the Artist
	// from being searched.
	if _, err := uc.endSearch(ctx, f, in, searchEnd{SeriesCount: len(call.Series), EventCount: events, Called: called}); err != nil {
		return struct{}{}, err
	}
	return struct{}{}, markErr
}

// endSearch records the end of a search in one step: the ConcertSearch's
// status, then the search metric and, for a search that called the external
// search, its concert.search.completed signal. The status of a later search
// that has replaced this one is left alone (ConcertSearch.UpdateStatus). A
// search that neither called the external search nor failed records no metric.
//
// A failure to write the status is the step's error: a transient one is tried
// again, since a ConcertSearch left pending would keep the Artist from being
// searched for the whole search window. Nothing else is recorded until then.
// A search that ended as failed ends the run with an error.
func (uc *concertUseCase) endSearch(ctx context.Context, f Flow, in ConcertSearchAttempt, end searchEnd) (struct{}, error) {
	patched, err := f.Patched(ctx, "search-end-steps")
	if err != nil {
		return struct{}{}, err
	}
	if patched {
		err = uc.recordEnd(ctx, f, in, end)
	} else {
		_, err = Step(ctx, f, "record-end", func(ctx context.Context) (struct{}, error) {
			return struct{}{}, uc.updateSearchStatus(ctx, in, end, true)
		})
	}
	if err != nil || !end.Failed {
		return struct{}{}, err
	}
	return struct{}{}, apperr.New(codes.Internal, "the concert search failed",
		slog.String("artist_id", in.ArtistID), slog.String("error_kind", end.ErrorKind))
}

// signalMark is the id and the time of the signal of a search, recorded before
// the signal is sent so that a repeated send is the same event: the analytics
// service keeps one event for an id.
type signalMark struct {
	ID   string    `json:"id"`
	Time time.Time `json:"time"`
}

// recordEnd stores the status of the ended search in a transaction step and,
// when the search called the searcher, sends its signal in a step of its own,
// under an id recorded before.
func (uc *concertUseCase) recordEnd(ctx context.Context, f Flow, in ConcertSearchAttempt, end searchEnd) error {
	if _, err := Transaction(ctx, f, "record-end", func(ctx context.Context) (struct{}, error) {
		return struct{}{}, uc.updateSearchStatus(ctx, in, end, false)
	}); err != nil {
		return err
	}
	// The counter moves outside the transaction: a retried transaction step
	// would count the search again.
	if _, err := Step(ctx, f, "count the search", func(ctx context.Context) (struct{}, error) {
		uc.countSearch(ctx, end)
		return struct{}{}, nil
	}); err != nil || !end.Called {
		return err
	}
	mark, err := Step(ctx, f, "mark the signal", func(context.Context) (signalMark, error) {
		return signalMark{ID: entity.NewID(), Time: uc.clock()}, nil
	})
	if err != nil {
		return err
	}
	_, err = Step(ctx, f, "report the outcome", func(ctx context.Context) (struct{}, error) {
		uc.reportSearchOutcome(ctx, in, end, &mark)
		return struct{}{}, nil
	})
	return err
}

// updateSearchStatus stores the status the search ended with and counts the
// search. With signal true it also sends the signal of a search that called the
// searcher, as the one step a run started before the split took.
func (uc *concertUseCase) updateSearchStatus(ctx context.Context, in ConcertSearchAttempt, end searchEnd, signal bool) error {
	status := entity.ConcertSearchStatusCompleted
	if end.Failed {
		status = entity.ConcertSearchStatusFailed
	}
	if err := uc.concertSearchRepo.UpdateStatus(ctx, in.ArtistID, in.SearchTime, status); err != nil {
		return fmt.Errorf("update the concert search status to %s: %w", status, err)
	}
	if signal {
		uc.countSearch(ctx, end)
		if end.Called {
			uc.reportSearchOutcome(ctx, in, end, nil)
		}
	}
	return nil
}

// countSearch counts the search that ended as end says, when it called the
// searcher or failed.
func (uc *concertUseCase) countSearch(ctx context.Context, end searchEnd) {
	if !end.Called && !end.Failed {
		return
	}
	metric := "success"
	switch {
	case end.Failed:
		metric = "error"
	case end.EventCount == 0:
		metric = "zero_results"
	}
	uc.metrics.RecordConcertSearch(ctx, metric)
}

// isTransient reports whether err is a failure that may pass: Unavailable or
// DeadlineExceeded.
func isTransient(err error) bool {
	return errors.Is(err, apperr.ErrUnavailable) || errors.Is(err, apperr.ErrDeadlineExceeded)
}

// reportSearchOutcome sends the concert.search.completed signal of a search
// that ended as end says, under the id and the time of mark; a nil mark is a
// new event now.
func (uc *concertUseCase) reportSearchOutcome(ctx context.Context, in ConcertSearchAttempt, end searchEnd, mark *signalMark) {
	outcome := concertSearchOutcomeFound
	switch {
	case end.Failed:
		outcome = concertSearchOutcomeFailed
	case end.EventCount == 0:
		outcome = concertSearchOutcomeNothingNew
	}
	props := AnalyticsProperties{
		"artist_id":    in.ArtistID,
		"trigger":      string(in.Trigger),
		"outcome":      outcome,
		"series_count": end.SeriesCount,
		"event_count":  end.EventCount,
	}
	if end.Failed {
		kind := end.ErrorKind
		if kind == "" {
			kind = codes.Unknown.String()
		}
		props["error_code"] = kind
	}
	if mark == nil {
		sendSystemSignal(ctx, uc.analytics, uc.logger, EventConcertSearchCompleted, uc.clock(), props)
		return
	}
	sendSystemSignalAs(ctx, uc.analytics, uc.logger, EventConcertSearchCompleted, mark.ID, mark.Time, props)
}

// searchWithRetries is the search step of a run that retries it itself: a call
// that fails with Unavailable or DeadlineExceeded fails the step, which is
// tried again after 1 minute, doubling up to 1 hour, until the search window
// has passed. The step then returns a busy result that ends the search as
// failed, with the kind of the last failure. A try that ends the run with no
// call (replaced, or too late) returns at once.
func (uc *concertUseCase) searchWithRetries(ctx context.Context, f Flow, in ConcertSearchAttempt) (searchCall, error) {
	// What the tries before saw, kept in memory: a restarted worker tries again
	// from the first interval and may call once more.
	var lastKind string
	var called bool
	call, err := Step(ctx, f, "search", func(ctx context.Context) (searchCall, error) {
		c, err := uc.searchOnce(ctx, in)
		if err != nil {
			return c, err
		}
		called = called || c.Called
		if c.Busy && c.Called {
			lastKind = c.ErrorKind
			return searchCall{}, apperr.New(codes.Unavailable, "the concert search is busy: "+c.ErrorKind)
		}
		if c.Busy {
			// Too late to call again: the search ends as failed with what the
			// last call said.
			c.ErrorKind = cmp.Or(lastKind, in.LastErrorKind)
		}
		c.Called = c.Called || called
		return c, nil
	}, WithRetryInterval(searchRetryDelay), WithMaxTries(searchRetryTries))
	return call, err
}
