// Package main provides the artist hero mirror CronJob entry point: once a day
// it keeps every artist's hero (the app's own copies of its best background
// image, served from the CDN) in step with the image catalog: it makes a
// missing hero, replaces one whose background changed and removes one whose
// image the catalog no longer lists.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/analyticslog"
	"github.com/liverty-music/backend/pkg/shutdown"
	"github.com/liverty-music/backend/pkg/telemetry"
	"github.com/pannpers/go-logging/logging"
)

// fallbackShutdownTimeout is used when DI initialization fails and
// app.ShutdownTimeout is unavailable.
const fallbackShutdownTimeout = 10 * time.Second

func main() {
	logger := di.NewBootstrapLogger()
	if err := run(logger); err != nil {
		logger.Error(context.Background(), "artist hero mirror job failed", err)
		// Exit non-zero so the Job is recorded as failed. The CronJob's
		// backoffLimit: 0 keeps a systemic failure from being retried.
		os.Exit(1)
	}
}

func run(bootLogger *logging.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	bootLogger.Info(ctx, "starting artist hero mirror job")

	// Register shutdown before DI so partially-initialized resources are
	// cleaned up even when initialization fails partway through.
	var app *di.ArtistHeroMirrorJobApp
	defer func() {
		timeout := fallbackShutdownTimeout
		if app != nil {
			timeout = app.ShutdownTimeout
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		if err := shutdown.Shutdown(ctx); err != nil {
			bootLogger.Error(context.Background(), "error during shutdown", err)
		}
	}()

	var err error
	app, err = di.InitializeArtistHeroMirrorJobApp(ctx)
	if err != nil {
		return err
	}

	ctx, runSpan := telemetry.StartJobRun(ctx, "artist-hero-mirror")
	defer runSpan.End()

	candidates, err := app.ArtistRepo.ListHeroCandidates(ctx)
	if err != nil {
		return err
	}
	app.Logger.Info(ctx, "artists loaded for hero mirroring", slog.Int("count", len(candidates)))

	res := mirrorHeroes(ctx, app.Logger, candidates, app.HeroMirrorUC.MirrorHero)

	if cause := context.Cause(ctx); cause != nil {
		app.Logger.Info(ctx, "job interrupted by signal", slog.String("cause", cause.Error()))
	}

	app.Logger.Info(ctx, "artist hero mirror job complete", analyticslog.Attrs(analyticslog.TopicJobResult,
		slog.Int("artists_attempted", res.attempted),
		slog.Int("heroes_made", res.made),
		slog.Int("heroes_removed", res.removed),
		slog.Int("artists_skipped", res.skipped),
		slog.Int("failures", res.failed),
		slog.Int("artists_waiting", res.waiting),
		slog.Bool("circuit_broken", res.circuitBroken),
	)...)

	return nil
}

// mirrorResult counts what one run of the job did.
type mirrorResult struct {
	// attempted is the number of artists MirrorHero ran for.
	attempted int
	// made, removed, skipped and failed count the artists by outcome.
	made, removed, skipped, failed int
	// waiting is the number of artists that needed work but were left for the
	// next run: past the limit, after the circuit breaker, or after shutdown.
	waiting       int
	circuitBroken bool
}

// mirrorFunc is ArtistHeroMirrorUseCase.MirrorHero.
type mirrorFunc func(ctx context.Context, artist *entity.Artist) (usecase.HeroMirrorResult, error)

// mirrorHeroes runs mirror for the artists whose hero needs work, in the given
// order, for at most entity.ArtistHeroMirrorMaxArtists of them, until the
// context ends or entity.ArtistHeroMirrorMaxConsecutiveFailures artists fail
// in a row (the circuit breaker). An artist given no hero for a reason that
// would repeat (a skip) is neither a failure nor a success: it leaves the
// count of consecutive failures as it was.
func mirrorHeroes(ctx context.Context, logger *logging.Logger, candidates []*entity.Artist, mirror mirrorFunc) mirrorResult {
	var res mirrorResult
	var consecutiveFailures int
	for _, artist := range candidates {
		if !artist.HeroDue() {
			continue
		}
		if ctx.Err() != nil || res.circuitBroken || res.attempted >= entity.ArtistHeroMirrorMaxArtists {
			res.waiting++
			continue
		}
		res.attempted++

		out, err := mirror(ctx, artist)
		if err != nil && ctx.Err() != nil {
			// Asked to stop: not a failure; the artist waits for the next run.
			res.attempted--
			res.waiting++
			continue
		}
		if err != nil {
			res.failed++
			consecutiveFailures++
			logger.Error(ctx, "failed to mirror hero for artist", err,
				slog.String("artist_id", artist.ID),
				slog.String("artist_name", artist.Name),
			)
			if consecutiveFailures >= entity.ArtistHeroMirrorMaxConsecutiveFailures {
				logger.Error(ctx, "circuit breaker activated: stopping after consecutive failures", nil,
					slog.Int("consecutive_failures", consecutiveFailures),
				)
				res.circuitBroken = true
			}
			continue
		}
		res.count(out)
		if out.Skip == entity.ArtistHeroSkipNone {
			// A skip leaves the count as it was: asking again would not change it.
			consecutiveFailures = 0
		}
	}
	return res
}

// count adds one artist's outcome to the tallies.
func (r *mirrorResult) count(out usecase.HeroMirrorResult) {
	if out.Skip != entity.ArtistHeroSkipNone {
		r.skipped++
	}
	if out.Made {
		r.made++
	}
	if out.Removed {
		r.removed++
	}
}
