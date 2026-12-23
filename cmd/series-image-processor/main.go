// Package main provides the entry point of the series image process: the only
// backend process that decodes an image a person uploaded. libvips, a C
// library, does the decoding, so the process holds no credential and reaches no
// other process: the workflow worker sends it an image and gets a variant back.
//
// It serves the workflow worker on one listener and the gRPC health check on
// another. Build it with libvips; a build without it does not start:
//
//	CGO_ENABLED=1 go build -tags vips ./cmd/series-image-processor
package main

import (
	"context"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/internal/infrastructure/server"
	"github.com/liverty-music/backend/pkg/shutdown"
	"github.com/pannpers/go-logging/logging"
)

// fallbackShutdownTimeout is used when DI initialization fails and
// app.ShutdownTimeout is unavailable.
const fallbackShutdownTimeout = 10 * time.Second

func main() {
	logger := di.NewBootstrapLogger()
	ctx, stop := signal.NotifyContext(context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
		syscall.SIGQUIT,
	)
	err := run(ctx, logger)
	stop()
	if err != nil {
		logger.Error(context.Background(), "series image process failed", err)
		os.Exit(1)
	}
}

// run serves until ctx ends or a listener fails, then shuts down gracefully.
func run(ctx context.Context, bootLogger *logging.Logger) error {
	bootLogger.Info(ctx, "starting series image process")

	var app *di.SeriesImageProcessorApp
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
	app, err = di.InitializeSeriesImageProcessorApp(ctx)
	if err != nil {
		return err
	}

	// Bind both listeners before reporting ready, so readiness means the
	// worker's requests are accepted.
	servers := []*server.ConnectServer{app.HealthServer, app.WorkflowWorkerServer}
	errChan := make(chan error, len(servers))
	for _, srv := range servers {
		ln, err := net.Listen("tcp", srv.Address())
		if err != nil {
			return err
		}
		go func() {
			if err := srv.Serve(ln); err != nil {
				errChan <- err
			}
		}()
	}
	app.Health.SetReady()
	app.Logger.Info(ctx, "series image process ready")

	select {
	case <-ctx.Done():
		app.Logger.Info(ctx, "received shutdown signal, stopping series image process gracefully",
			slog.String("cause", context.Cause(ctx).Error()),
		)
		return nil
	case err := <-errChan:
		app.Logger.Error(ctx, "series image process listener failed", err)
		return err
	}
}
