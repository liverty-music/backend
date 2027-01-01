package di

import (
	"context"

	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/server"
	infratelemetry "github.com/liverty-music/backend/internal/infrastructure/telemetry"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/config"
)

// NewBootstrapLoggerTo exposes newBootstrapLogger for testing.
var NewBootstrapLoggerTo = newBootstrapLogger

// ProvideLogger exposes provideLogger for testing.
var ProvideLogger = provideLogger

// NewPasskeyRegistrationLinkSender exposes newPasskeyRegistrationLinkSender for testing.
var NewPasskeyRegistrationLinkSender = newPasskeyRegistrationLinkSender

// ProvideOrganizationRepository exposes provideOrganizationRepository for testing.
var ProvideOrganizationRepository = provideOrganizationRepository

// Receivers returns the table of receivers. The rows are complete, but their
// handlers have no usecase behind them and must not run.
func Receivers() []usecase.Receiver {
	h := &receiverHandlers{ticketJourneyTracking: &event.TicketJourneyTrackingConsumer{}}
	return h.receivers(nil)
}

// ListenersOf is listenersOf.
var ListenersOf = listenersOf

// NewAPIDatabase is newAPIDatabase.
var NewAPIDatabase = newAPIDatabase

// APIWebhookServer builds the webhook server of an API server from cfg and db
// as InitializeApp does.
func APIWebhookServer(ctx context.Context, cfg *config.ServerConfig, db *rdb.Database, logger *logging.Logger) (*server.WebhookServer, error) {
	w, err := newAPIWiring(ctx, cfg, db, logger)
	if err != nil {
		return nil, err
	}
	return w.webhookServer(), nil
}

// APICatalogue builds the use cases of an API server's catalogue from cfg as
// InitializeApp does. close stops what they started.
func APICatalogue(ctx context.Context, cfg *config.ServerConfig, db *rdb.Database, logger *logging.Logger) (artists usecase.ArtistUseCase, concerts usecase.ConcertUseCase, close func() error, err error) {
	w := &apiWiring{ctx: ctx, cfg: cfg, db: db, logger: logger, apiRepos: newAPIRepos(db, cfg, logger)}
	w.businessMetrics = infratelemetry.NewBusinessMetrics()
	w.workflows = workflow.NewProcessClient(db)
	if err := w.buildCatalogue(); err != nil {
		return nil, nil, nil, err
	}
	return w.artistUC, w.concertUC, w.artistCache.Close, nil
}
