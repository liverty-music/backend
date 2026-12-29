// Package main provides the artist refresh CronJob entry point: once a day it
// reads one thirtieth of all artists again from MusicBrainz (name and whether
// their activity has ended), then verifies the MBID of every artist still
// Unverified against MusicBrainz's artists of the same name. A run stopped on
// the way (the Pod evicted) ends as a failed Job; what it did not reach waits
// for the next run.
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
	jobrun.Main(di.NewBootstrapLogger(), "artist refresh", run)
}

func run(ctx context.Context, bootLogger *logging.Logger) error {
	bootLogger.Info(ctx, "starting artist refresh job")

	// Register shutdown before DI so partially-initialized resources are
	// cleaned up even when initialization fails partway through.
	var app *di.ArtistRefreshJobApp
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
	app, err = di.InitializeArtistRefreshJobApp(ctx)
	if err != nil {
		return err
	}

	ctx, runSpan := telemetry.StartJobRun(ctx, "artist-refresh")
	defer runSpan.End()

	summary, err := app.ArtistUC.RefreshDue(ctx)
	if err != nil {
		return err
	}

	unfinished := jobrun.Unfinished(ctx, summary.CircuitBroken || summary.VerifyCircuitBroken)

	app.Logger.Info(ctx, "artist refresh job complete", analyticslog.Attrs(analyticslog.TopicJobResult,
		slog.Int("unverified_listed", summary.Unverified),
		slog.Int("verify_attempted", summary.VerifyAttempted),
		slog.Int("verified", summary.Verified),
		slog.Int("ambiguous", summary.Ambiguous),
		slog.Int("verify_failures", summary.VerifyFailed),
		slog.Bool("verify_circuit_broken", summary.VerifyCircuitBroken),
		slog.Int("slot", summary.Slot),
		slog.Int("artists_listed", summary.Listed),
		slog.Int("artists_attempted", summary.Attempted),
		slog.Int("artists_succeeded", summary.Attempted-summary.Failed),
		slog.Int("artists_ended", summary.Ended),
		slog.Int("artists_renamed", summary.Renamed),
		slog.Int("failures", summary.Failed),
		slog.Bool("circuit_broken", summary.CircuitBroken),
	)...)

	return unfinished
}
