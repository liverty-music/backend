package di

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/music/musicbrainzdump"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/liverty-music/backend/pkg/shutdown"
	"github.com/liverty-music/backend/pkg/telemetry"
	"github.com/pannpers/go-logging/logging"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// MusicBrainzImportJobApp is the musicbrainz-import CronJob application.
type MusicBrainzImportJobApp struct {
	ImportUC        usecase.CatalogArtistImporter
	Logger          *logging.Logger
	ShutdownTimeout time.Duration
}

// InitializeMusicBrainzImportJobApp creates a MusicBrainzImportJobApp. The
// markets are required in every environment, and a malformed list stops the
// job here, before it reads anything.
func InitializeMusicBrainzImportJobApp(ctx context.Context) (*MusicBrainzImportJobApp, error) {
	cfg, err := config.Load[config.MusicCatalogImportConfig]()
	if err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	markets, err := entity.ParseMarkets(cfg.Markets)
	if err != nil {
		return nil, fmt.Errorf("invalid MUSIC_CATALOG_MARKETS: %w", err)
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

	// The dump is one response of minutes to an hour: the client has no overall
	// timeout, and the source gives up a download that sends nothing.
	source := musicbrainzdump.NewSource(cfg.DumpBaseURL, &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport)}, logger)
	importUC := usecase.NewCatalogArtistImporter(source, rdb.NewCatalogArtistRepository(db), markets, logger)

	// Register shutdown phases.
	shutdown.Init(logger)
	shutdown.AddObservePhase(telemetryCloser)
	shutdown.AddDatastorePhase(db)

	return &MusicBrainzImportJobApp{
		ImportUC:        importUC,
		Logger:          logger,
		ShutdownTimeout: cfg.ShutdownTimeout,
	}, nil
}
