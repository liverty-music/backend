package di

import (
	"context"
	"net/http"
	"time"

	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/music/listenbrainzdump"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/liverty-music/backend/pkg/shutdown"
	"github.com/liverty-music/backend/pkg/telemetry"
	"github.com/pannpers/go-logging/logging"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// ListenBrainzImportJobApp is the listenbrainz-import CronJob application.
type ListenBrainzImportJobApp struct {
	ImportUC        usecase.SimilarArtistImporter
	Logger          *logging.Logger
	ShutdownTimeout time.Duration
}

// InitializeListenBrainzImportJobApp creates a ListenBrainzImportJobApp.
func InitializeListenBrainzImportJobApp(ctx context.Context) (*ListenBrainzImportJobApp, error) {
	cfg, err := config.Load[config.ListeningImportConfig]()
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

	db, err := rdb.New(ctx, cfg.Database, cfg.IsLocal(), logger)
	if err != nil {
		return nil, err
	}

	telemetryCloser, err := telemetry.SetupTelemetry(ctx, cfg.Telemetry, cfg.Environment, cfg.ShutdownTimeout, logger)
	if err != nil {
		return nil, err
	}

	// The dump is one response of minutes: the client has no overall timeout,
	// and the source gives up a download that sends nothing.
	source := listenbrainzdump.NewSource(cfg.DumpBaseURL, &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport)}, logger)
	importUC := usecase.NewSimilarArtistImporter(source, rdb.NewSimilarArtistRepository(db), logger)

	// Register shutdown phases.
	shutdown.Init(logger)
	shutdown.AddObservePhase(telemetryCloser)
	shutdown.AddDatastorePhase(db)

	return &ListenBrainzImportJobApp{
		ImportUC:        importUC,
		Logger:          logger,
		ShutdownTimeout: cfg.ShutdownTimeout,
	}, nil
}
