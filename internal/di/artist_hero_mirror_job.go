package di

import (
	"context"
	"net/http"
	"time"

	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	gcsstorage "github.com/liverty-music/backend/internal/infrastructure/gcp/storage"
	"github.com/liverty-music/backend/internal/infrastructure/music/fanarttv"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/liverty-music/backend/pkg/shutdown"
	"github.com/liverty-music/backend/pkg/telemetry"
	"github.com/pannpers/go-logging/logging"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// ArtistHeroMirrorJobApp is the artist-hero-mirror CronJob application.
type ArtistHeroMirrorJobApp struct {
	ArtistRepo      entity.ArtistRepository
	HeroMirrorUC    usecase.ArtistHeroMirrorUseCase
	Logger          *logging.Logger
	ShutdownTimeout time.Duration
}

// InitializeArtistHeroMirrorJobApp creates an ArtistHeroMirrorJobApp. The job
// writes to the served bucket in every environment: there is no local stand-in,
// so a missing bucket or credential fails here, not on the first artist.
func InitializeArtistHeroMirrorJobApp(ctx context.Context) (*ArtistHeroMirrorJobApp, error) {
	cfg, err := config.Load[config.ArtistHeroMirrorConfig]()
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

	storer, err := gcsstorage.NewGCSStorer(ctx, logger)
	if err != nil {
		return nil, err
	}

	artistRepo := rdb.NewArtistRepository(db, newAnnouncer())
	heroMirrorUC := usecase.NewArtistHeroMirrorUseCase(
		artistRepo,
		fanarttv.NewHeroSource(otelhttp.NewTransport(http.DefaultTransport)),
		event.NewArtistHeroRenderer(logger),
		gcsstorage.NewArtistHeroStore(storer, cfg.StorageBucket),
		logger,
	)

	// Register shutdown phases.
	shutdown.Init(logger)
	shutdown.AddExternalPhase(storer)
	shutdown.AddObservePhase(telemetryCloser)
	shutdown.AddDatastorePhase(db)

	return &ArtistHeroMirrorJobApp{
		ArtistRepo:      artistRepo,
		HeroMirrorUC:    heroMirrorUC,
		Logger:          logger,
		ShutdownTimeout: cfg.ShutdownTimeout,
	}, nil
}
