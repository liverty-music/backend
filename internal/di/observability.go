package di

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/liverty-music/backend/internal/infrastructure/server"
	infratelemetry "github.com/liverty-music/backend/internal/infrastructure/telemetry"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/liverty-music/backend/pkg/shutdown"
	"github.com/pannpers/go-logging/logging"
)

// startGoroutineLeakDetection starts the goroutine leak detection of a
// long-running process: an internal-only pprof listener (for on-demand full
// profiles) and a periodic sampler that publishes the
// backend_goroutine_leak_count gauge (for alerting).
//
// Every process that serves until it is stopped calls it, in every environment:
// no setting turns it off, because a process that does not sample looks the same
// as one without leaks. Jobs, which end by themselves, do not call it.
//
// The debug listener is registered with the shutdown Drain phase; the sampler
// stops when ctx is canceled.
func startGoroutineLeakDetection(ctx context.Context, cfg config.GoroutineLeakConfig, workload string, logger *logging.Logger) {
	debugSrv := server.NewDebugServer(cfg, logger)
	go func() {
		if err := debugSrv.Start(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error(ctx, "debug (pprof) server failed", err)
		}
	}()
	shutdown.AddDrainPhase(debugSrv)

	infratelemetry.NewGoroutineLeakMonitor(workload, cfg.SampleInterval, logger).Start(ctx)

	logger.Info(ctx, "goroutine leak detection started",
		slog.Int("debug_port", cfg.Port),
		slog.Duration("sample_interval", cfg.SampleInterval),
	)
}
