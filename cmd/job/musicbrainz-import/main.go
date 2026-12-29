// Package main provides the musicbrainz-import CronJob entry point: once a day
// it brings Liverty Music's copy of the music catalog in line with the newest
// complete MusicBrainz dump, and does nothing when the copy already holds that
// dump applied with the configured markets (OpenSpec change
// mirror-musicbrainz-catalog).
package main

import (
	"context"
	"time"

	"github.com/liverty-music/backend/cmd/job/internal/jobrun"
	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/pkg/shutdown"
	"github.com/liverty-music/backend/pkg/telemetry"
	"github.com/pannpers/go-logging/logging"
)

// fallbackShutdownTimeout is used when DI initialization fails and
// app.ShutdownTimeout is unavailable.
const fallbackShutdownTimeout = 10 * time.Second

func main() {
	jobrun.Main(di.NewBootstrapLogger(), "musicbrainz import", run)
}

func run(ctx context.Context, bootLogger *logging.Logger) error {
	bootLogger.Info(ctx, "starting musicbrainz import job")

	// Register shutdown before DI so partially-initialized resources are
	// cleaned up even when initialization fails partway through.
	var app *di.MusicBrainzImportJobApp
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
	app, err = di.InitializeMusicBrainzImportJobApp(ctx)
	if err != nil {
		return err
	}

	ctx, runSpan := telemetry.StartJobRun(ctx, "musicbrainz-import")
	defer runSpan.End()

	if err := app.ImportUC.Import(ctx); err != nil {
		return err
	}
	app.Logger.Info(ctx, "musicbrainz import job complete")
	return nil
}
