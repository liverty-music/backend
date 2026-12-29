// Package main provides the official site refresh CronJob entry point.
package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/liverty-music/backend/cmd/job/internal/jobrun"
	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/pkg/analyticslog"
	"github.com/liverty-music/backend/pkg/shutdown"
	"github.com/liverty-music/backend/pkg/telemetry"
	"github.com/pannpers/go-logging/logging"
)

// fallbackShutdownTimeout is used when DI initialization fails and
// app.ShutdownTimeout is unavailable.
const fallbackShutdownTimeout = 10 * time.Second

func main() {
	jobrun.Main(di.NewBootstrapLogger(), "official site refresh", run)
}

func run(ctx context.Context, bootLogger *logging.Logger) error {
	bootLogger.Info(ctx, "starting official site refresh job")

	// Register shutdown before DI so partially-initialized resources are
	// cleaned up even when initialization fails partway through.
	var app *di.OfficialSiteRefreshJobApp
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
	app, err = di.InitializeOfficialSiteRefreshJobApp(ctx)
	if err != nil {
		return err
	}

	ctx, runSpan := telemetry.StartJobRun(ctx, "official-site-refresh")
	defer runSpan.End()

	summary, err := app.OfficialSiteRefreshUC.RefreshDueOfficialSites(ctx)
	if err != nil {
		return err
	}

	unfinished := jobrun.Unfinished(ctx, summary.CircuitBroken)

	app.Logger.Info(ctx, "official site refresh job complete", analyticslog.Attrs(analyticslog.TopicJobResult,
		slog.Int("followed_artists", summary.Followed),
		slog.Int("batch_size", summary.BatchSize),
		slog.Int("artists_due", summary.Due),
		slog.Int("artists_attempted", summary.Attempted),
		slog.Int("artists_succeeded", summary.Attempted-summary.Failed),
		slog.Int("failures", summary.Failed),
		slog.Bool("circuit_broken", summary.CircuitBroken),
	)...)

	return unfinished
}
