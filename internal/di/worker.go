package di

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/analytics/posthog"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	gcsstorage "github.com/liverty-music/backend/internal/infrastructure/gcp/storage"
	"github.com/liverty-music/backend/internal/infrastructure/identity"
	"github.com/liverty-music/backend/internal/infrastructure/mail"
	infrapayment "github.com/liverty-music/backend/internal/infrastructure/payment"
	"github.com/liverty-music/backend/internal/infrastructure/repository"
	"github.com/liverty-music/backend/internal/infrastructure/seriesimage"
	infratelemetry "github.com/liverty-music/backend/internal/infrastructure/telemetry"
	infrawebpush "github.com/liverty-music/backend/internal/infrastructure/webpush"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	infrazitadel "github.com/liverty-music/backend/internal/infrastructure/zitadel"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/liverty-music/backend/pkg/shutdown"
	"github.com/liverty-music/backend/pkg/telemetry"
	"github.com/pannpers/go-logging/logging"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// WorkerApp is the workflow worker: the only process that runs workflows,
// their queues and their schedules (OpenSpec change introduce-durable-workflows).
type WorkerApp struct {
	Runtime         *workflow.Runtime
	Logger          *logging.Logger
	ShutdownTimeout time.Duration
}

// InitializeWorkerApp connects to the database, waiting for it as every
// workload does, builds the workflow runtime and registers its workflows. The
// caller calls Runtime.Launch; the worker is ready once it returns.
//
// Besides the runtime's own schedules, the worker registers the usecase
// workflows of registerWorkflows.
func InitializeWorkerApp(ctx context.Context) (*WorkerApp, error) {
	cfg, err := config.Load[config.WorkerConfig]()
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
	shutdown.Init(logger)

	telemetryCloser, err := telemetry.SetupTelemetry(ctx, cfg.Telemetry, cfg.Environment, logger)
	if err != nil {
		return nil, err
	}
	shutdown.AddObservePhase(telemetryCloser)
	// Before the wait for the database, so a worker stuck at start is seen too.
	startGoroutineLeakDetection(ctx, cfg.GoroutineLeak, cfg.Telemetry.ServiceName, logger)

	db, err := rdb.New(ctx, cfg.Database, cfg.IsLocal(), logger)
	if err != nil {
		return nil, err
	}

	runtime, err := workflow.NewRuntime(ctx, db.Pool.Raw(), logger)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	// Closers of one phase run at once, so the runtime stops its workflows in
	// the drain phase, while the database is still open. It also closes the
	// shared pool (DBOS closes the pool it is given); the database closes it
	// again, harmlessly, with the Cloud SQL dialer.
	shutdown.AddDrainPhase(runtime)
	shutdown.AddDatastorePhase(db)

	if err := registerWorkflows(ctx, runtime, cfg, db, logger); err != nil {
		return nil, err
	}

	return &WorkerApp{
		Runtime:         runtime,
		Logger:          logger,
		ShutdownTimeout: cfg.ShutdownTimeout,
	}, nil
}

// registerWorkflows builds the usecases whose workflows the worker runs and
// registers each workflow by its stable name.
func registerWorkflows(ctx context.Context, rt *workflow.Runtime, cfg *config.WorkerConfig, db *rdb.Database, logger *logging.Logger) error {
	announcer := newAnnouncer()
	japanTime, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		return fmt.Errorf("load Asia/Tokyo time zone: %w", err)
	}
	if err := registerNotificationWorkflows(ctx, rt, cfg, db, announcer, japanTime, logger); err != nil {
		return err
	}
	followPlans, err := newFollowPlanSubscriptions(ctx, cfg.StripeSecretKey, cfg.StripeFollowPlan, logger)
	if err != nil {
		return err
	}
	registerFollowPlanWorkflows(rt, followPlans, db, announcer, logger)
	if err := registerAccountWorkflows(ctx, rt, cfg, db, announcer, japanTime, followPlans, logger); err != nil {
		return err
	}
	if err := registerLotteryWorkflows(ctx, rt, cfg, db, announcer, logger); err != nil {
		return err
	}
	registerSettlementWorkflows(rt, cfg, db, announcer, logger)
	analyticsClient, err := provideAnalyticsClient(cfg.PostHog, cfg.Telemetry, logger)
	if err != nil {
		return err
	}
	if err := registerConcertWorkflows(ctx, rt, cfg, db, announcer, analyticsClient, logger); err != nil {
		return err
	}
	return registerDeliveries(ctx, rt, cfg, db, analyticsClient, logger)
}

// registerDeliveries registers the delivery of announcements: the workflow
// deliver-announcement, one workflow for each row of the table of receivers, and
// their queues. A queue is stored when it is registered, and every worker of
// this application then reads it.
func registerDeliveries(ctx context.Context, rt *workflow.Runtime, cfg *config.WorkerConfig, db *rdb.Database, analyticsClient usecase.AnalyticsClient, logger *logging.Logger) error {
	workflows, err := provideWorkflows(ctx, db, logger)
	if err != nil {
		return err
	}
	b := newReceiverBuilder(ctx, receiverSettings{
		local: cfg.IsLocal(), fanartTVAPIKey: cfg.FanartTVAPIKey, vapid: cfg.VAPID, gcp: cfg.GCP,
		internalEmailDomains:   cfg.AnalyticsInternalEmailDomains,
		firstFollowSearchLimit: cfg.FirstFollowSearchLimit,
	}, db, workflows, analyticsClient, logger)
	handlers, externals, err := b.handlers()
	if err != nil {
		return err
	}
	shutdown.AddExternalPhase(externals...)
	images, err := newSeriesImageReceiver(ctx, cfg, db, logger)
	if err != nil {
		return err
	}
	if handlers.ticketSaleDiscover != nil {
		workflow.Register(rt, usecase.WorkflowDiscoverTicketSales, handlers.ticketSaleDiscover.RunDiscover)
	}
	return RegisterReceivers(rt, handlers.receivers(images))
}

// RegisterReceivers registers deliver-announcement for the table receivers, the
// workflow of each of them, and the queues they run on.
func RegisterReceivers(rt *workflow.Runtime, receivers []usecase.Receiver) error {
	for _, q := range []struct {
		name   string
		starts int
		period time.Duration
	}{
		{usecase.AnnouncementQueue, usecase.AnnouncementQueueStarts, usecase.DeliveryQueuePeriod},
		{usecase.DeliveryQueue, usecase.DeliveryQueueStarts, usecase.DeliveryQueuePeriod},
		{usecase.AnalyticsQueue, usecase.AnalyticsQueueStarts, time.Second},
		{usecase.ArtistLookupQueue, usecase.ArtistLookupQueueStarts, time.Second},
		{usecase.TicketSaleSearchQueue, usecase.TicketSaleSearchQueueStarts, usecase.TicketSaleSearchQueuePeriod},
		{usecase.SeriesImageQueue, usecase.SeriesImageQueueStarts, time.Minute},
	} {
		if err := rt.RegisterRateLimitedQueue(q.name, q.starts, q.period); err != nil {
			return err
		}
	}
	for _, r := range receivers {
		workflow.Register(rt, r.WorkflowName(), r.Run)
	}
	workflow.Register(rt, usecase.WorkflowDeliverAnnouncement, usecase.NewAnnouncementDelivery(receivers).RunDeliver)
	return nil
}

// newSeriesImageReceiver builds the receiver of uploaded series images. The
// variants are made by the series image process. A local worker has no image
// storage, and its runs fail with Internal.
func newSeriesImageReceiver(ctx context.Context, cfg *config.WorkerConfig, db *rdb.Database, logger *logging.Logger) (*event.SeriesImageReceiver, error) {
	storer, err := provideImageStorer(ctx, cfg.IsLocal(), logger)
	if err != nil {
		return nil, err
	}
	var images usecase.ImageStorer
	if storer != nil {
		images = storer
	}
	return event.NewSeriesImageReceiver(usecase.NewSeriesImageProcessingUseCase(
		rdb.NewSeriesImageRepository(db, newAnnouncer()), images, seriesimage.NewRenderer(cfg.SeriesImageServiceURL),
		usecase.StorageBuckets{Internal: cfg.StorageInternalBucket, Served: cfg.StorageBucket}, logger)), nil
}

// registerFollowPlanWorkflows registers the start of a paid plan, the change of
// a fan's tier and the Sync of a FollowPlan with its subscription. The worker's
// use case only runs them:
// it starts none, sells no tier and opens no billing page.
func registerFollowPlanWorkflows(rt *workflow.Runtime, subscriptions entity.FollowPlanSubscriptions, db *rdb.Database, announcer rdb.Announcer, logger *logging.Logger) {
	plans := usecase.NewFollowPlanUseCase(usecase.FollowPlanDeps{
		Plans:         rdb.NewFollowPlanRepository(db, announcer),
		Subscriptions: subscriptions,
		Follows:       rdb.NewFollowRepository(db, announcer),
		Users:         rdb.NewUserRepository(db, announcer),
		Transactor:    rdb.NewTransactor(db),
		Now:           time.Now,
		Logger:        logger,
	})
	workflow.Register(rt, usecase.WorkflowStartFollowPlan, plans.RunStart)
	workflow.Register(rt, usecase.WorkflowChangeFollowPlan, plans.RunChange)
	workflow.Register(rt, usecase.WorkflowSyncFollowPlan, plans.RunSync)
}

// registerConcertWorkflows registers the concert search and the processing of
// what it finds. Both report to product analytics when PostHog is configured.
func registerConcertWorkflows(ctx context.Context, rt *workflow.Runtime, cfg *config.WorkerConfig, db *rdb.Database, announcer rdb.Announcer, analyticsClient usecase.AnalyticsClient, logger *logging.Logger) error {
	if err := registerSearchConcerts(ctx, rt, cfg, db, announcer, analyticsClient, logger); err != nil {
		return err
	}
	return registerCreateFromDiscovered(ctx, rt, cfg, db, announcer, analyticsClient, logger)
}

// registerSearchConcerts registers the search-concerts workflow and its queue,
// with the Gemini concert searcher it calls. A local worker without the Gemini
// key leaves the started searches waiting.
func registerSearchConcerts(ctx context.Context, rt *workflow.Runtime, cfg *config.WorkerConfig, db *rdb.Database, announcer rdb.Announcer, analyticsClient usecase.AnalyticsClient, logger *logging.Logger) error {
	areas := rdb.NewAreaRepository(db)
	searcher, err := provideConcertSearcher(ctx, cfg.GCP, posthog.NewGenerationReporter(analyticsClient, logger),
		&http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport)}, areas, logger)
	if err != nil {
		return fmt.Errorf("create gemini concert searcher: %w", err)
	}
	if searcher == nil {
		logger.Warn(ctx, "GCP_GEMINI_SEARCH_API_KEY is not set; search-concerts is not run")
		return nil
	}
	workflows, err := provideWorkflows(ctx, db, logger)
	if err != nil {
		return err
	}
	concerts := usecase.NewConcertUseCase(
		rdb.NewArtistRepository(db, announcer),
		rdb.NewConcertRepository(db, announcer),
		rdb.NewVenueRepository(db),
		rdb.NewSeriesRepository(db, announcer),
		rdb.NewOrganizerRepository(db, announcer),
		rdb.NewConcertSearchRepository(db),
		rdb.NewConcertCandidateRepository(db),
		rdb.NewRejectedConcertRepository(db),
		searcher,
		areas,
		workflows,
		infratelemetry.NewBusinessMetrics(),
		analyticsClient,
		searchFreshness(&cfg.GCP), servesNoCalls, noFirstFollowSearches, time.Now,
		logger,
	)
	if err := rt.RegisterRateLimitedQueue(usecase.ConcertSearchQueue, usecase.ConcertSearchQueueStarts, usecase.ConcertSearchQueuePeriod); err != nil {
		return err
	}
	workflow.Register(rt, usecase.WorkflowSearchConcerts, concerts.RunSearch)
	return nil
}

// registerSettlementWorkflows registers the schedule that claims the held
// Settlements whose release gate has passed (OpenSpec change
// add-prod-preview-release, design D10), the release of one claim, and the
// workflows that answer and settle disputes (OpenSpec change
// contest-disputes-and-serialize-payouts). Without a Stripe key (a local
// worker) the payment adapters are the no-ops that fail with Unavailable, so a
// sweep pays nothing. The releases and dispute answers run on the payment
// queue, which registerLotteryWorkflows registers.
func registerSettlementWorkflows(rt *workflow.Runtime, cfg *config.WorkerConfig, db *rdb.Database, announcer rdb.Announcer, logger *logging.Logger) {
	payments := newPaymentProviders(cfg.StripeSecretKey, logger)
	settlements := repository.NewSettlementRepository(rdb.NewSettlementRepository(db), payments.settlements)
	orders := repository.NewOrderRepository(rdb.NewOrderRepository(db), payments.orders)
	disputes := rdb.NewDisputeRepository(db, payments.disputes)
	events := rdb.NewEventRepository(db)
	eventStartTimes := rdb.NewEventStartTimeRepository(db)

	uc := usecase.NewSettlementUseCase(usecase.SettlementDeps{
		Settlements:     settlements,
		Orders:          orders,
		PayoutAccounts:  repository.NewPayoutAccountRepository(rdb.NewPayoutAccountRepository(db), payments.payoutAccounts),
		Events:          events,
		EventStartTimes: eventStartTimes,
		Disputes:        disputes,
		Workflows:       rt,
		DisputeBuffer:   time.Duration(cfg.SettlementDisputeBufferDays) * 24 * time.Hour,
		Clock:           time.Now,
		Logger:          logger,
	})
	workflow.RegisterSchedule(rt, usecase.WorkflowReleaseDueSettlements, usecase.ReleaseDueSettlementsSchedule, usecase.ScheduleTimeoutHourly, usecase.ReleaseDueSettlementsWorkflow(uc))
	workflow.Register(rt, usecase.WorkflowReleaseSettlement, uc.Release)

	disputeUC := usecase.NewDisputeUseCase(usecase.DisputeDeps{
		Disputes:        disputes,
		Orders:          orders,
		Refunds:         rdb.NewRefundRepository(db, announcer),
		Settlements:     settlements,
		Events:          events,
		EventStartTimes: eventStartTimes,
		Admissions:      rdb.NewAdmissionRepository(db),
		Tickets:         rdb.NewTicketRepository(db, announcer),
		Listings:        rdb.NewResaleListingRepository(db, announcer),
		Users:           rdb.NewUserRepository(db, announcer),
		Venues:          rdb.NewVenueRepository(db),
		Series:          rdb.NewSeriesRepository(db, announcer),
		Workflows:       rt,
		Clock:           time.Now,
		Logger:          logger,
	})
	workflow.Register(rt, usecase.WorkflowRespondDispute, disputeUC.Respond)
	workflow.Register(rt, usecase.WorkflowSubmitDisputeEvidence, disputeUC.SubmitEvidence)
	workflow.Register(rt, usecase.WorkflowSettleDispute, disputeUC.Settle)
	workflow.Register(rt, usecase.WorkflowReviewDispute, disputeUC.PageReview)
}

// workerNotificationDeps are what the email workflows of the worker read and
// send with: the records of the Orders, entries and listings, the senders
// (Postmark, or a no-op sender reporting Unavailable without a token) and the
// Email store with the mail service's search.
func workerNotificationDeps(cfg *config.WorkerConfig, db *rdb.Database, announcer rdb.Announcer, japanTime *time.Location,
	logger *logging.Logger, orders entity.OrderRepository, subjects usecase.SubjectDeps) usecase.OrderConfirmationDeps {
	mailers := provideNotificationMailers(cfg.Postmark, logger)
	return usecase.OrderConfirmationDeps{
		Now:               time.Now,
		Orders:            orders,
		Users:             subjects.Users,
		Concerts:          subjects.Concerts,
		EventOrganizer:    rdb.NewEventOrganizerRepository(db),
		Organizers:        rdb.NewOrganizerRepository(db, announcer),
		Mailer:            mailers.confirmation,
		Email:             newEmailUseCase(db, cfg.Postmark, logger),
		ResaleListings:    rdb.NewResaleListingRepository(db, announcer),
		ResaleMailer:      mailers.resaleSold,
		Entries:           subjects.Entries,
		Stocks:            rdb.NewTicketStockRepository(db),
		LossMailer:        mailers.lotteryLoss,
		ResaleEntries:     subjects.ResaleEntries,
		ResaleEntryMailer: mailers.resaleEntryEnded,
		Tickets:           rdb.NewTicketRepository(db, announcer),
		TimeZone:          japanTime,
	}
}

// registerNotificationWorkflows registers the delivery of a notification and
// of a sales reminder, and the cancellation and refund notices of an Order:
// read, email through Postmark (a no-op sender reporting Unavailable without
// a token), then a deliver-notification run. The worker refunds nothing, so
// the Order's payment provider part is the no-op.
func registerNotificationWorkflows(ctx context.Context, rt *workflow.Runtime, cfg *config.WorkerConfig, db *rdb.Database, announcer rdb.Announcer, japanTime *time.Location, logger *logging.Logger) error {
	workflows, err := provideWorkflows(ctx, db, logger)
	if err != nil {
		return err
	}
	orderRepo := repository.NewOrderRepository(rdb.NewOrderRepository(db), infrapayment.NewNoopOrderPayments(logger))
	subjects := usecase.SubjectDeps{
		Now:           time.Now,
		Users:         rdb.NewUserRepository(db, announcer),
		Follows:       rdb.NewFollowRepository(db, announcer),
		Artists:       rdb.NewArtistRepository(db, announcer),
		Concerts:      rdb.NewConcertRepository(db, announcer),
		Orders:        orderRepo,
		TicketSales:   rdb.NewTicketSaleRepository(db, announcer),
		Entries:       rdb.NewLotteryEntryRepository(db, announcer),
		ResaleEntries: rdb.NewResaleEntryRepository(db, announcer),
	}
	notifications := usecase.NewNotificationUseCase(
		rdb.NewNotificationRepository(db),
		rdb.NewPushSubscriptionRepository(db, announcer, storesNoSubscriptions),
		infrawebpush.NewSender(cfg.VAPID.PublicKey, cfg.VAPID.PrivateKey, cfg.VAPID.Contact),
		workflows, infratelemetry.NewBusinessMetrics(), logger,
		workerNotificationDeps(cfg, db, announcer, japanTime, logger, orderRepo, subjects),
		usecase.NewConcertsDeps{}, subjects,
	)
	workflow.Register(rt, usecase.WorkflowDeliverNotification, notifications.RunDeliver)
	workflow.Register(rt, usecase.WorkflowSendPush, notifications.RunSendPush)
	workflow.Register(rt, usecase.WorkflowNotifyEventCancelled, notifications.RunNotifyEventCancelled)
	workflow.Register(rt, usecase.WorkflowNotifyOrderRefunded, notifications.RunNotifyOrderRefunded)
	workflow.Register(rt, usecase.WorkflowSendOrderConfirmation, notifications.RunSendOrderConfirmation)
	workflow.Register(rt, usecase.WorkflowSendLotteryLoss, notifications.RunSendLotteryLoss)
	workflow.Register(rt, usecase.WorkflowSendResaleEntryEnded, notifications.RunSendResaleEntryEnded)
	workflow.Register(rt, usecase.WorkflowSendResaleSold, notifications.RunSendResaleSold)

	reminders := usecase.NewTicketSaleReminderDeliveryUseCase(
		rdb.NewTicketSaleReminderRepository(db),
		rdb.NewNotificationRepository(db),
		rdb.NewPushSubscriptionRepository(db, announcer, storesNoSubscriptions),
		subjects, workflows,
		infratelemetry.NewBusinessMetrics(), logger,
	)
	workflow.Register(rt, usecase.WorkflowDeliverReminder, reminders.RunDeliverReminder)
	return nil
}

// registerAccountWorkflows registers the workflows of a fan's account. The
// worker's UserUseCase sends the passkey recovery links the fan API requests
// and the change email of each announced Passkey, and removes the accounts
// whose deletion the APIs accepted; it starts nothing. The passkey use case records each passkey notice, whose
// removal waits for the run of the same passkey's addition.
func registerAccountWorkflows(ctx context.Context, rt *workflow.Runtime, cfg *config.WorkerConfig, db *rdb.Database, announcer rdb.Announcer, japanTime *time.Location,
	followPlans entity.FollowPlanSubscriptions, logger *logging.Logger) error {
	changeEmails, err := newPasskeyChangeEmailSender(&cfg.AccountEmailConfig, japanTime, logger)
	if err != nil {
		return err
	}
	emailChangeNotices, err := newEmailChangeNoticeSender(&cfg.AccountEmailConfig, japanTime, logger)
	if err != nil {
		return err
	}
	codeKey, err := cfg.EmailVerification.Key()
	if err != nil {
		return err
	}
	deletionReads := usecase.DeletionBlockerReads{
		Tickets:        rdb.NewTicketRepository(db, announcer),
		Events:         rdb.NewEventRepository(db),
		ResaleListings: rdb.NewResaleListingRepository(db, announcer),
		LotteryEntries: rdb.NewLotteryEntryRepository(db, announcer),
		ResaleEntries:  rdb.NewResaleEntryRepository(db, announcer),
		Checkouts:      rdb.NewCheckoutRepository(db, announcer),
		Orders:         repository.NewOrderRepository(rdb.NewOrderRepository(db), infrapayment.NewNoopOrderPayments(logger)),
		Now:            time.Now,
	}
	users := usecase.NewUserUseCase(rdb.NewUserRepository(db, announcer), rdb.NewAreaRepository(db), deletionReads, nil,
		newIdentityRemover(&cfg.AccountEmailConfig),
		usecase.PasskeyMailers{
			RegistrationLinks: newPasskeyRegistrationLinkSender(&cfg.AccountEmailConfig, logger),
			ChangeEmails:      changeEmails,
			Email:             newEmailUseCase(db, cfg.Postmark, logger),
		}, usecase.FollowPlanEnding{Plans: rdb.NewFollowPlanRepository(db, announcer), Subscriptions: followPlans}, usecase.EmailChangePorts{
			Notices:    emailChangeNotices,
			Identities: newIdentityEmailSetter(&cfg.AccountEmailConfig),
			Plans:      rdb.NewFollowPlanRepository(db, announcer),
			Customers:  followPlans,
		}, rdb.NewTransactor(db), time.Now, logger)
	workflow.Register(rt, usecase.WorkflowNotifyEmailChange, users.RunNotifyEmailChange)
	workflow.Register(rt, usecase.WorkflowApplyEmailChange, users.RunApplyEmailChange)
	registerEmailVerificationWorkflows(rt, cfg, codeKey, db, announcer, logger)
	workflow.Register(rt, usecase.WorkflowSendPasskeyRecoveryLink, users.RunSendPasskeyRecoveryLink)
	workflow.Register(rt, usecase.WorkflowNotifyPasskeyChange, users.RunNotifyPasskeyChange)
	workflow.Register(rt, usecase.WorkflowDeleteUser, users.RunDeleteUser)
	workflow.Register(rt, usecase.WorkflowForgetRemovedIdentity, users.RunForgetRemovedIdentity)
	workflow.Register(rt, usecase.WorkflowForgetRemovedCustomer, users.RunForgetRemovedCustomer)

	workflows, err := provideWorkflows(ctx, db, logger)
	if err != nil {
		return err
	}
	passkeys := usecase.NewPasskeyUseCase(rdb.NewPasskeyRepository(db, announcer), rdb.NewUserRepository(db, announcer), workflows, time.Now, logger)
	workflow.Register(rt, usecase.WorkflowRecordPasskeyChange, passkeys.RunRecordChange)

	return registerOrganizerWorkflows(ctx, rt, cfg, db, announcer, logger)
}

// registerEmailVerificationWorkflows registers the workflow that emails the
// code of an EmailVerification the fan API asked for.
func registerEmailVerificationWorkflows(rt *workflow.Runtime, cfg *config.WorkerConfig, codeKey entity.EmailVerificationCodeKey,
	db *rdb.Database, announcer rdb.Announcer, logger *logging.Logger) {
	verifications := rdb.NewEmailVerificationRepository(db, announcer)
	emailVerifications := usecase.NewEmailVerificationUseCase(rdb.NewUserRepository(db, announcer), verifications, codeKey,
		newEmailVerificationMailer(verifications, codeKey, &cfg.AccountEmailConfig, logger), newEmailUseCase(db, cfg.Postmark, logger),
		nil, rdb.NewTransactor(db), time.Now, usecase.EmailVerificationLimits{}, logger)
	workflow.Register(rt, usecase.WorkflowSendEmailVerification, emailVerifications.RunSend)
}

// registerOrganizerWorkflows registers the workflows of an Organizer.
func registerOrganizerWorkflows(ctx context.Context, rt *workflow.Runtime, cfg *config.WorkerConfig, db *rdb.Database, announcer rdb.Announcer, logger *logging.Logger) error {
	// The organizer API starts send-sign-in-links; the worker reads the
	// Organizers the address owns and sends their links.
	signInLinks, err := newSignInLinkSender(cfg.Postmark, cfg.ZitadelDomain, logger)
	if err != nil {
		return err
	}
	// An Organizer's deletion removes its image files and its Organization. A
	// local worker has no image storage, and without the identity service it
	// skips the Organization.
	storer, err := provideImageStorer(ctx, cfg.IsLocal(), logger)
	if err != nil {
		return err
	}
	var images usecase.ImageStorer
	if storer != nil {
		images = storer
	}
	var organizations entity.OrganizationRepository = infrazitadel.NewNoopOrganizationRepository(logger)
	if cfg.IdentityServiceURL != "" {
		organizations = identity.NewOrganizationClient(cfg.IdentityServiceURL)
	}
	organizers := usecase.NewOrganizerUseCase(rdb.NewOrganizerRepository(db, announcer), signInLinks, nil, newEmailUseCase(db, cfg.Postmark, logger),
		nil, organizations, rdb.NewSeriesImageRepository(db, announcer), images,
		usecase.StorageBuckets{Internal: cfg.StorageInternalBucket, Served: cfg.StorageBucket}, nil, rdb.NewTransactor(db), time.Now, logger)
	workflow.Register(rt, usecase.WorkflowSendSignInLinks, organizers.RunSendSignInLinks)
	workflow.Register(rt, usecase.WorkflowDeleteOrganizer, organizers.RunDelete)
	return nil
}

// registerCreateFromDiscovered registers CreateFromDiscovered, which resolves
// venues with Google Maps and reports each batch to product analytics. A local
// worker without a GCP project leaves the started batches waiting.
func registerCreateFromDiscovered(ctx context.Context, rt *workflow.Runtime, cfg *config.WorkerConfig, db *rdb.Database, announcer rdb.Announcer, analyticsClient usecase.AnalyticsClient, logger *logging.Logger) error {
	if cfg.GCP.ProjectID == "" {
		logger.Warn(ctx, "GCP_PROJECT_ID is not set; create-from-discovered is not run")
		return nil
	}
	placeSearcher, err := newPlaceSearcher(ctx, cfg.GCP.ProjectID, rdb.NewAreaRepository(db), logger)
	if err != nil {
		return err
	}
	concerts := usecase.NewConcertCreationUseCase(
		rdb.NewConcertCandidateRepository(db),
		rdb.NewVenueRepository(db),
		rdb.NewConcertRepository(db, announcer),
		rdb.NewSeriesRepository(db, announcer),
		rdb.NewConcertSearchRepository(db),
		placeSearcher,
		analyticsClient, time.Now,
		logger,
	)
	if err := rt.RegisterQueue(usecase.ConcertDiscoveryQueue, usecase.ConcertDiscoveryQueueConcurrency); err != nil {
		return err
	}
	workflow.Register(rt, usecase.WorkflowCreateFromDiscovered, concerts.RunCreateFromDiscovered)
	workflow.Register(rt, usecase.WorkflowRemoveEmptyDiscoveredSeries, concerts.RunRemoveEmptyDiscoveredSeries)
	workflow.RegisterSchedule(rt, usecase.WorkflowScheduleEmptySeriesRemoval, usecase.RemoveEmptyDiscoveredSeriesSchedule, usecase.ScheduleTimeoutDaily, concerts.ScheduleEmptySeriesRemoval)
	return nil
}

// registerLotteryWorkflows registers the lottery draw, its schedule, the
// confirmation of an entry, the refund of an Order, the issue workflow of a Won entry or a placed Checkout, the
// release-card-authorization workflow of a Void Order, and the expiry of a
// Checkout's hold. The issue of an entry and every release call the payment
// provider from the payment queue, what a person waits for from the checkout
// queue (OpenSpec changes make-lottery-draw-durable, unify-order-issuance).
func registerLotteryWorkflows(ctx context.Context, rt *workflow.Runtime, cfg *config.WorkerConfig, db *rdb.Database, announcer rdb.Announcer, logger *logging.Logger) error {
	provider := rdb.CardAuthorizationProvider(infrapayment.NewNoopCardAuthorizationProvider(logger))
	if cfg.StripeSecretKey != "" {
		provider = infrapayment.NewStripeCardAuthorizationProvider(cfg.StripeSecretKey, infrapayment.LotteryCardAuthorizationPolicy, logger)
	} else {
		logger.Warn(ctx, "STRIPE_SECRET_KEY is not set; lottery captures and releases fail with Unavailable")
	}
	payments := newPaymentProviders(cfg.StripeSecretKey, logger)
	w := lotteryWorkerRepos{
		db:                 db,
		announcer:          announcer,
		logger:             logger,
		cardAuthorizations: entity.CardAuthorizationRepository(rdb.NewCardAuthorizationRepository(db, provider)),
		saleRepo:           rdb.NewTicketSaleRepository(db, announcer),
		stockRepo:          rdb.NewTicketStockRepository(db),
		entryRepo:          rdb.NewLotteryEntryRepository(db, announcer),
		orderRepo:          repository.NewOrderRepository(rdb.NewOrderRepository(db), payments.orders),
		disputeRepo:        rdb.NewDisputeRepository(db, payments.disputes),
		settlementRepo:     repository.NewSettlementRepository(rdb.NewSettlementRepository(db), payments.settlements),
	}
	w.registerDraws(rt)
	if err := w.registerOrderWorkflows(rt); err != nil {
		return err
	}
	w.registerCheckoutAndRefunds(rt)
	return nil
}

// lotteryWorkerRepos are the repositories the lottery, resale and order
// workflows of the worker share.
type lotteryWorkerRepos struct {
	db                 *rdb.Database
	announcer          rdb.Announcer
	logger             *logging.Logger
	cardAuthorizations entity.CardAuthorizationRepository
	saleRepo           entity.TicketSaleRepository
	stockRepo          entity.TicketStockRepository
	entryRepo          entity.LotteryEntryRepository
	orderRepo          entity.OrderRepository
	disputeRepo        entity.DisputeRepository
	settlementRepo     entity.SettlementRepository
}

// registerDraws registers the lottery draw and its schedule, and the official
// resale by lottery: draw-resale every minute starts the draw of each stock
// due at that time (OpenSpec change resell-tickets-by-lottery).
func (w lotteryWorkerRepos) registerDraws(rt *workflow.Runtime) {
	lottery := usecase.NewLotteryEntryUseCase(usecase.LotteryEntryDeps{
		SaleRepo:                 w.saleRepo,
		StockRepo:                w.stockRepo,
		EntryRepo:                w.entryRepo,
		OrderRepo:                w.orderRepo,
		EventRepo:                rdb.NewEventRepository(w.db),
		EventState:               rdb.NewEventPublishStateRepository(w.db),
		IdentityVerificationRepo: rdb.NewIdentityVerificationRepository(w.db),
		UserRepo:                 rdb.NewUserRepository(w.db, w.announcer),
		CardAuthorizations:       w.cardAuthorizations,
		Clock:                    time.Now,
		Logger:                   w.logger,
	})
	workflow.RegisterSchedule(rt, usecase.WorkflowDrawDueSales, usecase.DrawDueSalesSchedule, usecase.ScheduleTimeoutHourly, lottery.DrawDueSales)
	workflow.Register(rt, usecase.WorkflowDraw, lottery.Draw)
	workflow.Register(rt, usecase.WorkflowConfirmLotteryEntry, lottery.RunConfirm)

	resale := usecase.NewResaleEntryUseCase(usecase.ResaleEntryDeps{
		EntryRepo:          rdb.NewResaleEntryRepository(w.db, w.announcer),
		StockRepo:          w.stockRepo,
		EventRepo:          rdb.NewEventRepository(w.db),
		EventState:         rdb.NewEventPublishStateRepository(w.db),
		CardAuthorizations: w.cardAuthorizations,
		Clock:              time.Now,
		Logger:             w.logger,
	})
	workflow.RegisterSchedule(rt, usecase.WorkflowDrawResale, usecase.DrawResaleSchedule, usecase.ScheduleTimeoutHourly, resale.DrawResale)
	workflow.Register(rt, usecase.WorkflowDrawResaleStock, resale.DrawStock)
	workflow.Register(rt, usecase.WorkflowConfirmResaleEntry, resale.RunConfirm)
}

// registerOrderWorkflows registers the issue, release and refund workflows of
// the worker's OrderUseCase, which commits, charges, releases and refunds; it
// starts no workflow and places no order. A card authorization's policy
// only names the keys of its Create, so the lottery's repository also
// captures and releases a Checkout's.
func (w lotteryWorkerRepos) registerOrderWorkflows(rt *workflow.Runtime) error {
	orders := usecase.NewOrderUseCase(usecase.OrderDeps{
		IssuanceRepo:             rdb.NewIssuanceRepository(w.db, w.announcer),
		OrderRepo:                w.orderRepo,
		EntryRepo:                w.entryRepo,
		ResaleEntryRepo:          rdb.NewResaleEntryRepository(w.db, w.announcer),
		EventRepo:                rdb.NewEventRepository(w.db),
		EventState:               rdb.NewEventPublishStateRepository(w.db),
		CheckoutRepo:             rdb.NewCheckoutRepository(w.db, w.announcer),
		EventOrganizerRepo:       rdb.NewEventOrganizerRepository(w.db),
		OrganizerRepo:            rdb.NewOrganizerRepository(w.db, w.announcer),
		IdentityVerificationRepo: rdb.NewIdentityVerificationRepository(w.db),
		TicketSaleRepo:           w.saleRepo,
		StockRepo:                w.stockRepo,
		TicketRepo:               rdb.NewTicketRepository(w.db, w.announcer),
		CardAuthorizations:       w.cardAuthorizations,
		RefundRepo:               rdb.NewRefundRepository(w.db, w.announcer),
		DisputeRepo:              w.disputeRepo,
		SettlementRepo:           w.settlementRepo,
		ResaleListingRepo:        rdb.NewResaleListingRepository(w.db, w.announcer),
		Clock:                    time.Now,
		Logger:                   w.logger,
	})
	if err := rt.RegisterRateLimitedQueue(usecase.PaymentQueue, usecase.PaymentQueueStarts, time.Second); err != nil {
		return err
	}
	if err := rt.RegisterWaitedQueue(usecase.CheckoutQueue, usecase.CheckoutQueueStarts); err != nil {
		return err
	}
	workflow.Register(rt, usecase.WorkflowIssue, orders.Issue)
	workflow.Register(rt, usecase.WorkflowReleaseCardAuthorization, orders.ReleaseCardAuthorization)
	workflow.Register(rt, usecase.WorkflowRefundOrder, orders.RunRefund)
	return nil
}

// registerCheckoutAndRefunds registers the refund of a sold listing, which
// runs in its own workflow started from the sale's announcement (design D10),
// and the worker's CheckoutUseCase, which only ends holds.
func (w lotteryWorkerRepos) registerCheckoutAndRefunds(rt *workflow.Runtime) {
	resaleListings := usecase.NewResaleListingUseCase(usecase.ResaleListingDeps{
		Listings: rdb.NewResaleListingRepository(w.db, w.announcer),
		Orders:   w.orderRepo,
		Clock:    time.Now,
		Logger:   w.logger,
	})
	workflow.Register(rt, usecase.WorkflowRefundSold, resaleListings.RefundSold)

	checkouts := usecase.NewCheckoutUseCase(usecase.CheckoutDeps{
		CheckoutRepo: rdb.NewCheckoutRepository(w.db, w.announcer),
		Clock:        time.Now,
		Logger:       w.logger,
	})
	workflow.Register(rt, usecase.WorkflowExpireCheckout, checkouts.Expire)
}

// notificationMailers are the senders of the emails the notification
// workflows send.
type notificationMailers struct {
	confirmation     entity.OrderMailer
	resaleSold       entity.ResaleListingSoldEmailSender
	lotteryLoss      entity.LotteryLossEmailSender
	resaleEntryEnded entity.ResaleEntryEndedEmailSender
}

// provideNotificationMailers builds the senders of the purchase confirmation
// and of the sold, loss and ended emails. Each goes through Postmark when its
// server token is configured; otherwise a no-op sender reports Unavailable.
func provideNotificationMailers(pm config.PostmarkConfig, logger *logging.Logger) notificationMailers {
	m := notificationMailers{
		confirmation:     mail.NewNoopOrderMailer(logger),
		resaleSold:       mail.NewNoopResaleSoldSender(logger),
		lotteryLoss:      mail.NewNoopLotteryLossSender(logger),
		resaleEntryEnded: mail.NewNoopResaleEntryEndedSender(logger),
	}
	if pm.ServerToken == "" {
		return m
	}
	m.confirmation = mail.NewPostmarkOrderMailer(pm, logger)
	m.resaleSold = mail.NewPostmarkResaleSoldSender(pm, logger)
	m.lotteryLoss = mail.NewPostmarkLotteryLossSender(pm, logger)
	m.resaleEntryEnded = mail.NewPostmarkResaleEntryEndedSender(pm, logger)
	return m
}

// provideImageStorer builds the GCS image storer, which reads originals and
// writes variants: nil in local development, required in production. It stops
// in the external phase of the shutdown.
func provideImageStorer(ctx context.Context, local bool, logger *logging.Logger) (*gcsstorage.GCSStorer, error) {
	if local {
		return nil, nil
	}
	storer, err := gcsstorage.NewGCSStorer(ctx, logger)
	if err != nil {
		return nil, fmt.Errorf("create GCS storer: %w", err)
	}
	shutdown.AddExternalPhase(storer)
	return storer, nil
}

// InitializeWorkflowAdmin builds the workflow client the `workflow`
// subcommands use: an admin runs them in the worker's Pod, so the writes go
// through the worker's own database identity.
func InitializeWorkflowAdmin(ctx context.Context) (*workflow.Client, *logging.Logger, error) {
	cfg, err := config.Load[config.WorkerConfig]()
	if err != nil {
		return nil, nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, nil, err
	}
	// The command prints its result on stdout, so its logs go to stderr.
	logger, err := provideLogger(cfg.Logging, logging.WithWriter(os.Stderr))
	if err != nil {
		return nil, nil, err
	}
	shutdown.Init(logger)
	db, err := rdb.New(ctx, cfg.Database, cfg.IsLocal(), logger)
	if err != nil {
		return nil, nil, err
	}
	client, err := workflow.NewClient(ctx, db.Pool.Raw(), logger)
	if err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	shutdown.AddExternalPhase(client)
	shutdown.AddDatastorePhase(db)
	return client, logger, nil
}

// provideWorkflows returns the DBOS client through which the workflows the
// worker runs start and await others. API servers and jobs use a
// [workflow.ProcessClient] instead, which needs no right on the records of the
// workflow engine. It closes in the external phase, before the database.
func provideWorkflows(ctx context.Context, db *rdb.Database, logger *logging.Logger) (*workflow.Client, error) {
	client, err := workflow.NewClient(ctx, db.Pool.Raw(), logger)
	if err != nil {
		return nil, err
	}
	shutdown.AddExternalPhase(client)
	return client, nil
}
