package di

import (
	"context"
	"log/slog"
	"time"

	backendseriesimagev1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/backend/series_image/v1/series_imagev1connect"
	"connectrpc.com/connect/v2"
	"connectrpc.com/grpchealth/v2"

	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/adapter/rpc"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/server"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/liverty-music/backend/pkg/shutdown"
	"github.com/liverty-music/backend/pkg/telemetry"
	"github.com/pannpers/go-logging/logging"
)

// SeriesImageProcessorReadMaxBytes is the greatest RenderVariantRequest the
// series image process reads: an original of 10 MiB, the greatest the schema
// allows, and 64 KiB for the message around it.
const SeriesImageProcessorReadMaxBytes = 10<<20 + 64<<10

// SeriesImageProcessorApp is the series image process: the only backend
// process that decodes an image a person uploaded. It has no database, no
// storage and no credential; it receives an image and returns a variant.
type SeriesImageProcessorApp struct {
	// WorkflowWorkerServer serves SeriesImageService to the workflow worker.
	WorkflowWorkerServer *server.ConnectServer
	// HealthServer serves the gRPC health check for the kubelet probes.
	HealthServer *server.ConnectServer
	// Health reports readiness; the entry point sets it ready once both
	// listeners are bound.
	Health          *rpc.ProcessHealthCheckHandler
	Logger          *logging.Logger
	ShutdownTimeout time.Duration
}

// InitializeSeriesImageProcessorApp creates the series image process with
// libvips. It fails in a build without libvips.
func InitializeSeriesImageProcessorApp(ctx context.Context) (*SeriesImageProcessorApp, error) {
	cfg, err := config.Load[config.SeriesImageProcessorConfig]()
	if err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	logger, err := provideLogger(cfg.Logging)
	if err != nil {
		return nil, err
	}
	slog.SetDefault(logger.Slog())
	shutdown.Init(logger)

	renderer, err := event.NewSeriesImageRenderer(logger)
	if err != nil {
		return nil, err
	}
	telemetryCloser, err := telemetry.SetupTelemetry(ctx, cfg.Telemetry, cfg.Environment, cfg.ShutdownTimeout)
	if err != nil {
		return nil, err
	}

	app := NewSeriesImageProcessorApp(cfg, renderer, logger)
	shutdown.AddDrainPhase(app.Health, app.WorkflowWorkerServer, app.HealthServer)
	shutdown.AddObservePhase(telemetryCloser)
	startGoroutineLeakDetection(ctx, cfg.GoroutineLeak, cfg.Telemetry.ServiceName, logger)
	return app, nil
}

// NewSeriesImageProcessorApp builds the two servers of the series image
// process around renderer.
func NewSeriesImageProcessorApp(cfg *config.SeriesImageProcessorConfig, renderer entity.SeriesImageRenderer, logger *logging.Logger) *SeriesImageProcessorApp {
	settings := server.BackendServerSettings{Host: cfg.Listeners.Host, HandlerTimeout: cfg.Listeners.HandlerTimeout}

	workerSettings := settings
	workerSettings.Port = cfg.Listeners.WorkflowWorkerPort
	workerSettings.ReadMaxBytes = SeriesImageProcessorReadMaxBytes
	workerSrv := server.NewBackendServer(workerSettings, logger,
		[]string{backendseriesimagev1connect.SeriesImageServiceRenderVariantProcedure},
		func(s *connect.Server) {
			backendseriesimagev1connect.RegisterSeriesImageServiceHandler(s, rpc.NewBackendSeriesImageHandler(usecase.NewSeriesImageVariantUseCase(renderer)))
		},
	)

	health := rpc.NewProcessHealthCheckHandler()
	healthSettings := settings
	healthSettings.Port = cfg.Listeners.HealthPort
	healthSrv := server.NewHealthCheckServer(healthSettings, logger, func(s *connect.Server) {
		grpchealth.Register(s, health)
	})

	return &SeriesImageProcessorApp{
		WorkflowWorkerServer: workerSrv,
		HealthServer:         healthSrv,
		Health:               health,
		Logger:               logger,
		ShutdownTimeout:      cfg.ShutdownTimeout,
	}
}
