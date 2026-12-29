// Package main provides the artist image sync CronJob entry point.
package main

import (
	"context"
	"github.com/liverty-music/backend/internal/entity"
	"log/slog"
	"time"

	"github.com/liverty-music/backend/cmd/job/internal/jobrun"
	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/pkg/analyticslog"
	"github.com/liverty-music/backend/pkg/shutdown"
	"github.com/liverty-music/backend/pkg/telemetry"
	"github.com/pannpers/go-logging/logging"
)

const (
	// maxConsecutiveErrors is the threshold for stopping the job due to systemic failures.
	maxConsecutiveErrors = 3
	// batchLimit caps the number of artists processed per run.
	batchLimit = 500
	// fallbackShutdownTimeout is used when DI initialization fails and
	// app.ShutdownTimeout is unavailable.
	fallbackShutdownTimeout = 10 * time.Second
)

func main() {
	jobrun.Main(di.NewBootstrapLogger(), "artist image sync", run)
}

func run(ctx context.Context, bootLogger *logging.Logger) error {
	bootLogger.Info(ctx, "starting artist image sync job")

	// Register shutdown before DI so partially-initialized resources are
	// cleaned up even when initialization fails partway through.
	var app *di.ImageSyncJobApp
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
	app, err = di.InitializeImageSyncJobApp(ctx)
	if err != nil {
		return err
	}

	ctx, runSpan := telemetry.StartJobRun(ctx, "artist-image-sync")
	defer runSpan.End()

	artists, err := app.ArtistRepo.ListStaleOrMissingFanart(ctx, time.Now(), entity.FanartStaleAge, batchLimit)
	if err != nil {
		return err
	}

	app.Logger.Info(ctx, "artists loaded for image sync",
		slog.Int("count", len(artists)),
	)

	sync := syncImages(ctx, app, artists)

	unfinished := jobrun.Unfinished(ctx, sync.circuitBroken)

	app.Logger.Info(ctx, "artist image sync job complete", analyticslog.Attrs(analyticslog.TopicJobResult,
		slog.Int("artists_attempted", sync.attempted),
		slog.Int("artists_succeeded", sync.attempted-sync.failed),
		slog.Int("failures", sync.failed),
		slog.Bool("circuit_broken", sync.circuitBroken),
	)...)

	return unfinished
}

// syncResult counts what one run of the job did.
type syncResult struct {
	attempted     int
	failed        int
	circuitBroken bool
}

// syncImages syncs the image of each artist until the context ends or
// maxConsecutiveErrors syncs in a row fail (the circuit breaker).
func syncImages(ctx context.Context, app *di.ImageSyncJobApp, artists []*entity.Artist) syncResult {
	var res syncResult
	var consecutiveErrors int
	for _, artist := range artists {
		if ctx.Err() != nil {
			break
		}
		res.attempted++

		if err := app.ImageSyncUC.SyncArtistImage(ctx, artist.ID, artist.MBID); err != nil {
			if ctx.Err() != nil {
				// Asked to stop: no failure of this artist; the next run syncs it.
				res.attempted--
				break
			}
			res.failed++
			consecutiveErrors++
			app.Logger.Error(ctx, "failed to sync image for artist", err,
				slog.String("artist_id", artist.ID),
				slog.String("artist_name", artist.Name),
			)
			if consecutiveErrors >= maxConsecutiveErrors {
				app.Logger.Error(ctx, "circuit breaker activated: stopping after consecutive failures", nil,
					slog.Int("consecutive_errors", consecutiveErrors),
				)
				res.circuitBroken = true
				break
			}
			continue
		}
		consecutiveErrors = 0
	}
	return res
}
