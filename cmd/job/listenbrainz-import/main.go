// Package main provides the listenbrainz-import CronJob entry point: once a day
// it replaces the similar artists with those worked out from the newest
// listening dump ListenBrainz has published, and does nothing when that dump
// is not newer than the applied one (OpenSpec change
// keep-similar-artists-in-own-db).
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
	jobrun.Main(di.NewBootstrapLogger(), "listenbrainz import", run)
}

func run(ctx context.Context, bootLogger *logging.Logger) error {
	bootLogger.Info(ctx, "starting listenbrainz import job")

	// Register shutdown before DI so partially-initialized resources are
	// cleaned up even when initialization fails partway through.
	var app *di.ListenBrainzImportJobApp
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
	app, err = di.InitializeListenBrainzImportJobApp(ctx)
	if err != nil {
		return err
	}

	ctx, runSpan := telemetry.StartJobRun(ctx, "listenbrainz-import")
	defer runSpan.End()

	if err := app.ImportUC.ImportSimilar(ctx); err != nil {
		return err
	}
	app.Logger.Info(ctx, "listenbrainz import job complete")
	return nil
}
