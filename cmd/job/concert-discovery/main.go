// Package main provides the concert discovery CronJob entry point.
//
// The -mode flag picks what a run does: search (the default) starts the due
// concert searches; official-page-check reads the official pages of the
// followed artists and logs a digest of each, for the measurement of OpenSpec
// change measure-official-page-change-detection.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/gcp/gemini"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/analyticslog"
	"github.com/liverty-music/backend/pkg/jobrun"
	"github.com/liverty-music/backend/pkg/shutdown"
	"github.com/liverty-music/backend/pkg/telemetry"
	"github.com/pannpers/go-logging/logging"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

const (
	// maxConsecutiveErrors is the threshold for stopping the job due to systemic failures.
	maxConsecutiveErrors = 3
	// fallbackShutdownTimeout is used when DI initialization fails and
	// app.ShutdownTimeout is unavailable.
	fallbackShutdownTimeout = 10 * time.Second
)

// Modes of a run, chosen by the -mode flag.
const (
	modeSearch = "search"
	// modeOfficialPageCheck is temporary.
	//
	// TODO(measure-official-page-change-detection): remove after the
	// measurement.
	modeOfficialPageCheck = "official-page-check"
)

func main() {
	logger := di.NewBootstrapLogger()
	mode, err := parseMode(os.Args[1:])
	if err != nil {
		logger.Error(context.Background(), "concert discovery job failed", err)
		os.Exit(2)
	}
	name, run := "concert discovery", runSearch
	if mode == modeOfficialPageCheck {
		name, run = "official page check", runOfficialPageCheck
	}
	jobrun.Main(logger, name, run)
}

// parseMode returns the mode the command-line arguments choose, modeSearch
// when they name none. Any argument other than the -mode flag is refused.
func parseMode(args []string) (string, error) {
	fs := flag.NewFlagSet("concert-discovery", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mode := fs.String("mode", modeSearch, "what the run does: search or official-page-check")
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	// A bare word such as "official-page-check" would otherwise fall through
	// to the default and run the search.
	if fs.NArg() > 0 {
		return "", fmt.Errorf("unexpected argument %q; choose the mode with -mode", fs.Arg(0))
	}
	switch *mode {
	case modeSearch, modeOfficialPageCheck:
		return *mode, nil
	default:
		return "", fmt.Errorf("unknown -mode %q (allowed: %q, %q)", *mode, modeSearch, modeOfficialPageCheck)
	}
}

// shutdownAfterRun shuts down the registered resources within the timeout
// that timeout returns, fallbackShutdownTimeout when it returns 0 (DI failed
// before the timeout was read).
func shutdownAfterRun(bootLogger *logging.Logger, timeout func() time.Duration) {
	d := timeout()
	if d == 0 {
		d = fallbackShutdownTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	if err := shutdown.Shutdown(ctx); err != nil {
		bootLogger.Error(context.Background(), "error during shutdown", err)
	}
}

func runSearch(ctx context.Context, bootLogger *logging.Logger) error {
	bootLogger.Info(ctx, "starting concert discovery job")

	// Register shutdown before DI so partially-initialized resources are
	// cleaned up even when initialization fails partway through.
	var app *di.JobApp
	defer shutdownAfterRun(bootLogger, func() time.Duration {
		if app == nil {
			return 0
		}
		return app.ShutdownTimeout
	})

	var err error
	app, err = di.InitializeJobApp(ctx)
	if err != nil {
		return err
	}

	ctx, runSpan := telemetry.StartJobRun(ctx, "concert-discovery")
	defer runSpan.End()

	followed, err := app.FollowRepo.ListAll(ctx)
	if err != nil {
		return err
	}

	app.Logger.Info(ctx, "followed artists loaded for processing",
		slog.Int("count", len(followed)),
	)

	due, err := app.ConcertUC.ListSearchDue(ctx, followed)
	if err != nil {
		return err
	}

	// SearchNewConcerts records the search and starts it as a workflow, which
	// the workflow worker runs; the job does not wait for the search.
	result := searchArtists(ctx, app.Logger, due, app.DailySearchLimit, func(ctx context.Context, artist *entity.Artist) (bool, error) {
		return app.ConcertUC.SearchNewConcerts(ctx, artist.ID, usecase.SearchTriggerDaily)
	})

	unfinished := jobrun.Unfinished(ctx, result.CircuitBroken)

	logSummary(ctx, app.Logger, len(followed), result, time.Now())
	return unfinished
}

// runOfficialPageCheck reads the official pages of the followed artists the
// concert search would search and logs a digest of each (see pageChecker).
func runOfficialPageCheck(ctx context.Context, bootLogger *logging.Logger) error {
	bootLogger.Info(ctx, "starting official page check")

	var app *di.OfficialPageCheckApp
	defer shutdownAfterRun(bootLogger, func() time.Duration {
		if app == nil {
			return 0
		}
		return app.ShutdownTimeout
	})

	var err error
	app, err = di.InitializeOfficialPageCheckApp(ctx)
	if err != nil {
		return err
	}

	ctx, runSpan := telemetry.StartJobRun(ctx, "official-page-check")
	defer runSpan.End()

	followed, err := app.FollowRepo.ListAll(ctx)
	if err != nil {
		return err
	}
	artists := make([]*entity.Artist, len(followed))
	for i, f := range followed {
		artists[i] = f.Artist
	}

	checker := &pageChecker{
		artists:    app.ArtistRepo,
		organizers: app.OrganizerRepo,
		check: func(ctx context.Context, siteURL string) []gemini.OfficialPageCheck {
			return gemini.CheckOfficialPages(ctx, app.PageClient, siteURL)
		},
		logger: app.Logger,
	}
	result := checker.run(ctx, artists)
	unfinished := jobrun.Unfinished(ctx, false)

	logPageCheckSummary(ctx, app.Logger, len(artists), result)
	return unfinished
}

// searchResult is how far a run got: the artists it reached, the searches it
// started and those that failed, whether it stopped after consecutive
// failures, and the due artists it left for a later run because it reached the
// limit.
type searchResult struct {
	Attempted     int
	Started       int
	Failed        int
	CircuitBroken bool
	Left          []*usecase.SearchDue
}

// logSummary writes the run's summary line, marked for analytics. Artists the
// run did not reach are not counted as succeeded. artists_left is how many due
// artists the limit left for a later run, and first_left_due_days for how many
// whole days the first of them has been due at now.
func logSummary(ctx context.Context, logger *logging.Logger, followed int, result searchResult, now time.Time) {
	attrs := []slog.Attr{
		slog.Int("followed_artists", followed),
		slog.Int("artists_attempted", result.Attempted),
		slog.Int("artists_succeeded", result.Attempted-result.Failed),
		slog.Int("searches_started", result.Started),
		slog.Int("failures", result.Failed),
		slog.Bool("circuit_broken", result.CircuitBroken),
		slog.Int("artists_left", len(result.Left)),
	}
	if len(result.Left) > 0 {
		attrs = append(attrs, slog.Int("first_left_due_days", int(now.Sub(result.Left[0].DueTime)/(24*time.Hour))))
	}
	logger.Info(ctx, "concert discovery job complete", analyticslog.Attrs(analyticslog.TopicJobResult, attrs...)...)
}

// searchArtists runs search for each due artist, in the given order, until it
// has started limit searches. Each runs in its own trace, linked to the run
// span in ctx, so the search's log lines and the events it publishes carry that
// artist's trace id. It stops on cancellation or after maxConsecutiveErrors
// failures in a row, and returns how far it got.
func searchArtists(ctx context.Context, logger *logging.Logger, due []*usecase.SearchDue, limit int, search func(context.Context, *entity.Artist) (bool, error)) searchResult {
	var result searchResult
	var consecutiveErrors int

	for i, d := range due {
		if result.Started >= limit {
			result.Left = due[i:]
			break
		}
		artist := d.Artist
		// Stop immediately on SIGTERM instead of waiting for the circuit
		// breaker to trip after maxConsecutiveErrors cancelled API calls.
		if ctx.Err() != nil {
			break
		}

		result.Attempted++
		itemCtx, span := telemetry.StartJobItem(ctx, "concert_search.artist",
			attribute.String("artist.id", artist.ID),
		)
		started, err := search(itemCtx, artist)
		if err != nil && ctx.Err() != nil {
			// Asked to stop: no failure of this artist; it is left to the next run.
			span.End()
			result.Attempted--
			break
		}
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "concert search failed")
			logger.Error(itemCtx, "failed to search concerts for artist", err,
				slog.String("artist_id", artist.ID),
				slog.String("artist_name", artist.Name),
			)
		}
		span.End()

		if err != nil {
			result.Failed++
			consecutiveErrors++
			if consecutiveErrors >= maxConsecutiveErrors {
				logger.Error(ctx, "circuit breaker activated: stopping after consecutive failures", nil,
					slog.Int("consecutive_errors", consecutiveErrors),
				)
				result.CircuitBroken = true
				break
			}
			continue
		}

		consecutiveErrors = 0
		if started {
			result.Started++
		}
	}

	return result
}
