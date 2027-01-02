package di

import (
	"context"
	"io"
	"net/http"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/analytics/posthog"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/music/fanarttv"
	infrapayment "github.com/liverty-music/backend/internal/infrastructure/payment"
	"github.com/liverty-music/backend/internal/infrastructure/repository"
	infratelemetry "github.com/liverty-music/backend/internal/infrastructure/telemetry"
	infrawebpush "github.com/liverty-music/backend/internal/infrastructure/webpush"
	"github.com/liverty-music/backend/internal/infrastructure/wikidata"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-logging/logging"
)

// receiverSettings are the settings of the receivers.
type receiverSettings struct {
	local          bool
	fanartTVAPIKey string
	vapid          config.VAPIDConfig
	gcp            config.GCPConfig
	// internalEmailDomains are the email domains of our own Users, whose persons
	// product analytics leaves out.
	internalEmailDomains []string
	// firstFollowSearchLimit is how many artists may have been searched in the
	// last 24 hours for a first follow still to start a search.
	firstFollowSearchLimit int
}

// receiverBuilder builds the usecases and the handlers of the receivers, and
// their table.
type receiverBuilder struct {
	ctx             context.Context
	cfg             receiverSettings
	db              *rdb.Database
	workflows       usecase.Workflows
	analyticsClient usecase.AnalyticsClient
	logger          *logging.Logger

	artistRepo        *rdb.ArtistRepository
	concertRepo       *rdb.ConcertRepository
	followRepo        *rdb.FollowRepository
	userRepo          *rdb.UserRepository
	areaRepo          *rdb.AreaRepository
	ticketJourneyRepo *rdb.TicketJourneyRepository
	ticketStockRepo   *rdb.TicketStockRepository
	lotteryEntryRepo  *rdb.LotteryEntryRepository
	resaleEntryRepo   *rdb.ResaleEntryRepository
	// orderRepo: no receiver refunds an Order or reads its charge, so
	// the Order's payment provider part is the no-op.
	orderRepo *repository.OrderRepository
}

// newReceiverBuilder creates the repositories the usecases of the receivers
// share. analyticsClient is nil in local development without PostHog.
func newReceiverBuilder(ctx context.Context, cfg receiverSettings, db *rdb.Database, workflows usecase.Workflows, analyticsClient usecase.AnalyticsClient, logger *logging.Logger) *receiverBuilder {
	return &receiverBuilder{
		ctx: ctx, cfg: cfg, db: db, workflows: workflows, analyticsClient: analyticsClient, logger: logger,

		artistRepo:        rdb.NewArtistRepository(db, newAnnouncer()),
		concertRepo:       rdb.NewConcertRepository(db, newAnnouncer()),
		followRepo:        rdb.NewFollowRepository(db, newAnnouncer()),
		userRepo:          rdb.NewUserRepository(db, newAnnouncer()),
		areaRepo:          rdb.NewAreaRepository(db),
		ticketJourneyRepo: rdb.NewTicketJourneyRepository(db, newAnnouncer()),
		ticketStockRepo:   rdb.NewTicketStockRepository(db),
		lotteryEntryRepo:  rdb.NewLotteryEntryRepository(db, newAnnouncer()),
		resaleEntryRepo:   rdb.NewResaleEntryRepository(db, newAnnouncer()),
		orderRepo:         repository.NewOrderRepository(rdb.NewOrderRepository(db), infrapayment.NewNoopOrderPayments(logger)),
	}
}

// musicCatalog is what the receivers read from the music catalog: an artist
// and its namesakes (the copy of the catalog in the database).
type musicCatalog interface {
	entity.ArtistIdentityManager
	entity.NamesakeCatalog
}

// receiverUseCases are the usecases the receivers call.
type receiverUseCases struct {
	notification       usecase.NotificationUseCase
	ticketJourney      usecase.TicketJourneyUseCase
	artist             usecase.ArtistUseCase
	artistImageSync    usecase.ArtistImageSyncUseCase
	concert            usecase.ConcertUseCase
	ticketSaleAnnounce usecase.TicketSaleAnnouncementUseCase
	ticketSaleDiscover usecase.TicketSaleDiscoveryUseCase
	user               usecase.UserUseCase
}

// handlers builds the usecases and the handlers of the receivers. It also
// returns the external clients to close in the external phase of the shutdown.
func (b *receiverBuilder) handlers() (*receiverHandlers, []io.Closer, error) {
	// Infrastructure - the music catalog, read from its copy in the database
	// (for artist name resolution)
	catalog := rdb.NewCatalogArtistRepository(b.db)
	extHTTPClient := &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport)}

	// Infrastructure - fanart.tv (for artist image resolution)
	fanarttvClient := fanarttv.NewClient(b.cfg.fanartTVAPIKey, extHTTPClient, b.logger)

	// Infrastructure - Wikidata (which namesakes are well known)
	wikidataClient := wikidata.NewClient(extHTTPClient, b.logger)

	uc, err := b.useCases(catalog, wikidataClient, fanarttvClient)
	if err != nil {
		return nil, nil, err
	}
	return b.handlersOf(uc), []io.Closer{fanarttvClient}, nil
}

// useCases builds the usecases of the receivers.
func (b *receiverBuilder) useCases(catalog musicCatalog, describer entity.NamesakeDescriber, fanart entity.ArtistImageResolver) (receiverUseCases, error) {
	logger := b.logger
	ticketJourneyUC := usecase.NewTicketJourneyUseCase(b.ticketJourneyRepo, b.userRepo, b.concertRepo, b.followRepo, b.lotteryEntryRepo, b.orderRepo, b.ticketStockRepo, rdb.NewTransactor(b.db), logger)

	// The receivers call only ArtistUseCase.RunVerifyMBID, which needs the
	// repository, the catalog and the knowledge base; the chart lookups and
	// their cache belong to the API server.
	artistUC := usecase.NewArtistUseCase(b.artistRepo, nil, nil, nil, catalog, catalog, describer, nil, servesNoCalls, registersNoMatches, time.Now, logger)
	artistImageSyncUC := usecase.NewArtistImageSyncUseCase(b.artistRepo, fanart, time.Now, logger)

	concertUC := b.concertUseCase()
	notificationUC, err := b.notificationUseCase()
	if err != nil {
		return receiverUseCases{}, err
	}
	discoveryUC, err := b.ticketSaleDiscoveryUseCase()
	if err != nil {
		return receiverUseCases{}, err
	}
	return receiverUseCases{
		notification:    notificationUC,
		ticketJourney:   ticketJourneyUC,
		artist:          artistUC,
		artistImageSync: artistImageSyncUC,
		concert:         concertUC,
		// The TICKET_SALE.discovered receiver's use case. AnnounceDiscoveredSale
		// starts a deliver-notification workflow per recipient, so it depends on
		// Workflows, not NotificationUseCase.
		ticketSaleAnnounce: usecase.NewTicketSaleAnnouncementUseCase(b.userRepo, b.ticketJourneyRepo, rdb.NewTicketSaleRepository(b.db, newAnnouncer()), b.workflows, logger),
		ticketSaleDiscover: discoveryUC,
		// The receivers' UserUseCase starts the workflows that send the
		// passkey change and email change emails; it never deletes users.
		user: usecase.NewUserUseCase(b.userRepo, b.areaRepo, usecase.DeletionBlockerReads{}, b.workflows, nil,
			usecase.PasskeyMailers{}, usecase.FollowPlanEnding{}, usecase.EmailChangePorts{}, rdb.NewTransactor(b.db), time.Now, logger),
	}, nil
}

// notificationUseCase builds the notification usecase of the receivers: push
// requests for new concerts, and the starts of the workflows that send the
// emails of purchases, sold listings, lost entries and ended entries.
func (b *receiverBuilder) notificationUseCase() (usecase.NotificationUseCase, error) {
	cfg, db, logger := b.cfg, b.db, b.logger
	return usecase.NewNotificationUseCase(rdb.NewNotificationRepository(db), rdb.NewPushSubscriptionRepository(db, newAnnouncer(), storesNoSubscriptions),
		infrawebpush.NewSender(cfg.vapid.PublicKey, cfg.vapid.PrivateKey, cfg.vapid.Contact), b.workflows, infratelemetry.NewBusinessMetrics(), logger,
		// SendEventCancelled lists the Orders of the event; the rest is read by
		// the workflows.
		usecase.OrderConfirmationDeps{Now: time.Now, Orders: b.orderRepo},
		usecase.NewConcertsDeps{ArtistRepo: b.artistRepo, ConcertRepo: b.concertRepo, FollowRepo: b.followRepo},
		usecase.SubjectDeps{
			Now:           time.Now,
			Users:         b.userRepo,
			Follows:       b.followRepo,
			Artists:       b.artistRepo,
			Concerts:      b.concertRepo,
			Orders:        b.orderRepo,
			TicketSales:   rdb.NewTicketSaleRepository(db, newAnnouncer()),
			Entries:       b.lotteryEntryRepo,
			ResaleEntries: b.resaleEntryRepo,
		}), nil
}

// concertUseCase builds the ConcertUseCase: needed here (not just by the RPC
// server) so the search-first-followed-artist receiver can call
// SearchNewConcertsOnFirstFollow when FOLLOW.created fires. It starts the
// search as a workflow, so it needs no external searcher.
func (b *receiverBuilder) concertUseCase() usecase.ConcertUseCase {
	cfg, db, logger := b.cfg, b.db, b.logger
	return usecase.NewConcertUseCase(
		b.artistRepo,
		b.concertRepo,
		rdb.NewVenueRepository(db),
		rdb.NewSeriesRepository(db, newAnnouncer()),
		rdb.NewOrganizerRepository(db, newAnnouncer()),
		rdb.NewConcertSearchRepository(db),
		rdb.NewConcertCandidateRepository(db),
		rdb.NewRejectedConcertRepository(db),
		nil,
		b.areaRepo,
		b.workflows,
		infratelemetry.NewBusinessMetrics(),
		b.analyticsClient,
		searchFreshness(&cfg.gcp), servesNoCalls, cfg.firstFollowSearchLimit, time.Now,
		logger,
	)
}

// ticketSaleDiscoveryUseCase builds the TicketSaleDiscoveryUseCase of the
// TICKET_JOURNEY.status_changed receiver, which searches for the published
// sales of the artists of an event a fan starts tracking. It runs the same
// pipeline as the sales-phase discovery job, so it needs the Gemini searcher
// and fails to build without GCP_GEMINI_SEARCH_API_KEY, which only local
// development may run without: it then returns nil, and the
// table leaves the discover-ticket-sales-on-tracking receiver out.
func (b *receiverBuilder) ticketSaleDiscoveryUseCase() (usecase.TicketSaleDiscoveryUseCase, error) {
	logger, db := b.logger, b.db
	if b.cfg.gcp.GeminiSearchAPIKey == "" && b.cfg.local {
		logger.Warn(b.ctx, "GCP_GEMINI_SEARCH_API_KEY is not set; the worker does not search for ticket sales when a fan starts tracking")
		return nil, nil
	}
	searcher, err := provideTicketSaleSearcher(b.ctx, b.cfg.gcp, posthog.NewGenerationReporter(b.analyticsClient, logger), logger)
	if err != nil {
		return nil, err
	}
	return usecase.NewTicketSaleDiscoveryUseCase(
		b.concertRepo,
		b.artistRepo,
		rdb.NewTicketSaleRepository(db, newAnnouncer()),
		rdb.NewTicketSaleSearchRepository(db),
		b.ticketJourneyRepo,
		searcher,
		b.analyticsClient, time.Now,
		logger,
	), nil
}

// receiverHandlers are the handlers of the receivers, by the entity they are
// about.
type receiverHandlers struct {
	analytics              *event.AnalyticsConsumer
	notification           *event.NotificationConsumer
	artistRefresh          *event.ArtistRefreshConsumer
	artistImage            *event.ArtistImageConsumer
	ticketSaleAnnouncement *event.TicketSaleAnnouncementConsumer
	followSearch           *event.FollowSearchConsumer
	passkey                *event.PasskeyConsumer
	emailChange            *event.EmailChangeConsumer
	orderPaid              *event.OrderPaidConsumer
	lotteryEntryEntered    *event.LotteryEntryEnteredConsumer
	resaleListingRefunded  *event.ResaleListingRefundedConsumer
	cancellationNotice     *event.CancellationNoticeConsumer
	lotteryCancellation    *event.LotteryCancellationConsumer
	lotteryEntryResult     *event.LotteryEntryResultConsumer
	resaleEntry            *event.ResaleEntryConsumer
	resaleListingSold      *event.ResaleListingSoldConsumer
	checkout               *event.CheckoutConsumer
	// ticketJourneyTracking and ticketSaleDiscover, whose workflow it starts, are
	// nil in a local process without the Gemini key.
	ticketJourneyTracking *event.TicketJourneyTrackingConsumer
	ticketSaleDiscover    usecase.TicketSaleDiscoveryUseCase
}

// handlersOf builds the handlers over uc.
func (b *receiverBuilder) handlersOf(uc receiverUseCases) *receiverHandlers {
	logger, workflows, notificationUC := b.logger, b.workflows, uc.notification
	h := &receiverHandlers{
		analytics: event.NewAnalyticsConsumer(b.analyticsClient, infratelemetry.NewOTelAnalyticsConsumerMetrics(), b.orderRepo, b.ticketStockRepo, b.cfg.internalEmailDomains, logger),
	}
	h.notification = event.NewNotificationConsumer(uc.notification, logger)
	h.artistRefresh = event.NewArtistRefreshConsumer(uc.artist, logger)
	h.artistImage = event.NewArtistImageConsumer(uc.artistImageSync, logger)
	h.ticketSaleAnnouncement = event.NewTicketSaleAnnouncementConsumer(uc.ticketSaleAnnounce, logger)
	h.followSearch = event.NewFollowSearchConsumer(uc.concert, logger)
	h.passkey = event.NewPasskeyConsumer(uc.user, logger)
	h.emailChange = event.NewEmailChangeConsumer(uc.user, logger)
	h.orderPaid = event.NewOrderPaidConsumer(notificationUC, uc.ticketJourney, b.ticketStockRepo, logger)
	h.lotteryEntryEntered = event.NewLotteryEntryEnteredConsumer(uc.ticketJourney, b.ticketStockRepo, logger)
	h.resaleListingRefunded = event.NewResaleListingRefundedConsumer(notificationUC, logger)
	// The cancellation and refund notices: the receiver only starts their
	// workflows.
	h.cancellationNotice = event.NewCancellationNoticeConsumer(notificationUC, logger)
	// The receiver's LotteryEntryUseCase only ends the Entered entries of a
	// cancelled Event (EndForCancelledEvent), which needs the entries alone;
	// the release and the notice follow from the announcement of each.
	h.lotteryCancellation = event.NewLotteryCancellationConsumer(usecase.NewLotteryEntryUseCase(usecase.LotteryEntryDeps{
		EntryRepo: b.lotteryEntryRepo,
		Clock:     time.Now,
		Logger:    logger,
	}), logger)
	// The receiver's OrderUseCase only starts the workflow that follows each
	// Won or Lost entry.
	h.lotteryEntryResult = event.NewLotteryEntryResultConsumer(usecase.NewOrderUseCase(usecase.OrderDeps{
		Workflows: workflows,
		Clock:     time.Now,
		Logger:    logger,
	}), notificationUC, uc.ticketJourney, logger)
	// The resale entry's workflow starter and ended notice, and the start of a
	// sold listing's refund.
	h.resaleEntry = event.NewResaleEntryConsumer(usecase.NewOrderUseCase(usecase.OrderDeps{
		Workflows: workflows,
		Clock:     time.Now,
		Logger:    logger,
	}), notificationUC, logger)
	h.resaleListingSold = event.NewResaleListingSoldConsumer(usecase.NewResaleListingUseCase(usecase.ResaleListingDeps{
		Workflows: workflows,
		Clock:     time.Now,
		Logger:    logger,
	}), logger)
	// The receiver's CheckoutUseCase only starts the workflow that follows
	// each announced Checkout.
	h.checkout = event.NewCheckoutConsumer(usecase.NewCheckoutUseCase(usecase.CheckoutDeps{
		Workflows: workflows,
		Clock:     time.Now,
		Logger:    logger,
	}), logger)
	if uc.ticketSaleDiscover != nil {
		h.ticketSaleDiscover = uc.ticketSaleDiscover
		h.ticketJourneyTracking = event.NewTicketJourneyTrackingConsumer(uc.ticketSaleDiscover, logger)
	}
	return h
}

// on lists the subjects of a receiver.
func on(subjects ...string) []string { return subjects }

// receivers is the table of receivers: which reaction gets which event. Every
// row becomes the workflow receive:<Name>, and the worker starts one run of it
// for each announcement of its Subjects.
//
//   - To add a receiver, add a row. Announcements made before the new worker
//     runs do not reach it.
//   - To remove one, take two releases: first empty its Subjects, so no run
//     starts while the runs already started still find their handler, and, when
//     no run of it is left, remove the row.
//   - An event keeps at least one receiver as long as it is announced: an
//     announcement without one counts as unknown to this worker and waits. Stop
//     announcing the event in the release that removes its last receiver.
func (h *receiverHandlers) receivers(images *event.SeriesImageReceiver) []usecase.Receiver {
	table := []usecase.Receiver{
		{Name: "notify-concert", Subjects: on(entity.SubjectConcertCreated), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.notification.Handle)},
		{Name: "refresh-artist", Subjects: on(entity.SubjectArtistCreated), Queue: usecase.ArtistLookupQueue, Receive: h.artistRefresh.Receive},
		{Name: "resolve-artist-image", Subjects: on(entity.SubjectArtistCreated), Queue: usecase.ArtistLookupQueue, Receive: h.artistImage.Receive},
		{Name: "track-artist-represented", Subjects: on(entity.SubjectArtistRepresented), Queue: usecase.AnalyticsQueue, Receive: usecase.ReceiveInStep(h.analytics.HandleArtistRepresented)},
		{Name: "search-first-followed-artist", Subjects: on(entity.SubjectFollowCreated), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.followSearch.Handle)},
		{Name: "track-follow-created", Subjects: on(entity.SubjectFollowCreated), Queue: usecase.AnalyticsQueue, Receive: usecase.ReceiveInStep(h.analytics.HandleFollowCreated)},
		{Name: "track-follow-removed", Subjects: on(entity.SubjectFollowRemoved), Queue: usecase.AnalyticsQueue, Receive: usecase.ReceiveInStep(h.analytics.HandleFollowRemoved)},
		{Name: "track-follow-hype-changed", Subjects: on(entity.SubjectFollowHypeChanged), Queue: usecase.AnalyticsQueue, Receive: usecase.ReceiveInStep(h.analytics.HandleFollowHypeChanged)},
		{Name: "track-follow-plan-changed", Subjects: on(entity.SubjectFollowPlanChanged), Queue: usecase.AnalyticsQueue, Receive: usecase.ReceiveInStep(h.analytics.HandleFollowPlanChanged)},
		{Name: "track-user-created", Subjects: on(entity.SubjectUserCreated), Queue: usecase.AnalyticsQueue, Receive: usecase.ReceiveInStep(h.analytics.HandleUserCreated)},
		{Name: "track-user-signed-in", Subjects: on(entity.SubjectUserSignedIn), Queue: usecase.AnalyticsQueue, Receive: usecase.ReceiveInStep(h.analytics.HandleUserSignedIn)},
		{Name: "notify-passkey-added", Subjects: on(entity.SubjectPasskeyAdded), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.passkey.HandlePasskeyAdded)},
		{Name: "notify-passkey-removed", Subjects: on(entity.SubjectPasskeyRemoved), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.passkey.HandlePasskeyRemoved)},
		{Name: "apply-email-change", Subjects: on(entity.SubjectUserEmailChanged), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.emailChange.HandleApply)},
		{Name: "notify-email-change", Subjects: on(entity.SubjectUserEmailChanged), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.emailChange.HandleNotify)},
		{Name: "track-push-subscription-subscribed", Subjects: on(entity.SubjectPushSubscriptionSubscribed), Queue: usecase.AnalyticsQueue, Receive: usecase.ReceiveInStep(h.analytics.HandlePushSubscriptionSubscribed)},
		{Name: "track-push-subscription-unsubscribed", Subjects: on(entity.SubjectPushSubscriptionUnsubscribed), Queue: usecase.AnalyticsQueue, Receive: usecase.ReceiveInStep(h.analytics.HandlePushSubscriptionUnsubscribed)},
		{Name: "notify-ticket-sale-discovered", Subjects: on(entity.SubjectTicketSaleDiscovered), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.ticketSaleAnnouncement.Handle)},
		{Name: "track-ticket-journey", Subjects: on(entity.SubjectTicketJourneyStatusChanged), Queue: usecase.AnalyticsQueue, Receive: usecase.ReceiveInStep(h.analytics.HandleTicketJourneyStatusChanged)},
		{Name: "track-organizer-activated", Subjects: on(entity.SubjectOrganizerActivated), Queue: usecase.AnalyticsQueue, Receive: usecase.ReceiveInStep(h.analytics.HandleOrganizerActivated)},
		{Name: "track-ticket-admitted", Subjects: on(entity.SubjectTicketAdmitted), Queue: usecase.AnalyticsQueue, Receive: usecase.ReceiveInStep(h.analytics.HandleTicketAdmitted)},
		{Name: "send-event-cancelled", Subjects: on(entity.SubjectEventCancelled), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.cancellationNotice.HandleEventCancelled)},
		{Name: "end-lottery-entries-of-cancelled-event", Subjects: on(entity.SubjectEventCancelled), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInTransaction(h.lotteryCancellation.HandleEventCancelled)},
		{Name: "send-order-confirmation", Subjects: on(entity.SubjectOrderPaid), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.orderPaid.HandleSendOrderConfirmation)},
		{Name: "mark-ticket-journey-paid", Subjects: on(entity.SubjectOrderPaid), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInTransaction(h.orderPaid.HandleMarkPaid)},
		{Name: "track-order-paid", Subjects: on(entity.SubjectOrderPaid), Queue: usecase.AnalyticsQueue, Receive: usecase.ReceiveInStep(h.analytics.HandleOrderPaid)},
		{Name: "send-order-refunded", Subjects: on(entity.SubjectOrderRefunded), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.cancellationNotice.HandleOrderRefunded)},
		{Name: "start-resale-refund", Subjects: on(entity.SubjectResaleListingSold), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.resaleListingSold.HandleStartRefund)},
		{Name: "send-resale-sold", Subjects: on(entity.SubjectResaleListingRefunded), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.resaleListingRefunded.Handle)},
		{Name: "mark-ticket-journey-applied", Subjects: on(entity.SubjectLotteryEntryEntered), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInTransaction(h.lotteryEntryEntered.HandleMarkApplied)},
		{Name: "start-lottery-entry-workflow", Subjects: on(entity.SubjectLotteryEntryWon, entity.SubjectLotteryEntryLost), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.lotteryEntryResult.HandleStartWorkflow)},
		{Name: "track-lottery-entry-result", Subjects: on(entity.SubjectLotteryEntryWon, entity.SubjectLotteryEntryLost), Queue: usecase.AnalyticsQueue, Receive: usecase.ReceiveInStep(h.analytics.HandleLotteryEntryResult)},
		{Name: "send-lottery-loss", Subjects: on(entity.SubjectLotteryEntryLost), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.lotteryEntryResult.HandleSendLotteryLoss)},
		{Name: "mark-ticket-journey-lost", Subjects: on(entity.SubjectLotteryEntryLost), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInTransaction(h.lotteryEntryResult.HandleMarkLost)},
		{Name: "start-resale-entry-workflow", Subjects: on(entity.SubjectResaleEntryWon, entity.SubjectResaleEntryLapsed, entity.SubjectResaleEntryLost, entity.SubjectResaleEntryWithdrawn), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.resaleEntry.HandleStartWorkflow)},
		{Name: "send-resale-entry-ended", Subjects: on(entity.SubjectResaleEntryLapsed, entity.SubjectResaleEntryLost), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.resaleEntry.HandleSendResaleEntryEnded)},
		{Name: "start-checkout-expiry", Subjects: on(entity.SubjectCheckoutHeld), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.checkout.HandleStartWorkflow)},
		{Name: "release-expired-checkout", Subjects: on(entity.SubjectCheckoutExpired), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.checkout.HandleStartWorkflow)},
		{Name: "track-checkout-expired", Subjects: on(entity.SubjectCheckoutExpired), Queue: usecase.AnalyticsQueue, Receive: usecase.ReceiveInStep(h.analytics.HandleCheckoutExpired)},
		{Name: "release-released-checkout", Subjects: on(entity.SubjectCheckoutReleased), Queue: usecase.DeliveryQueue, Receive: usecase.ReceiveInStep(h.checkout.HandleStartWorkflow)},
		{Name: "process-series-image", Subjects: on(entity.SubjectSeriesImageUploaded), Queue: usecase.SeriesImageQueue, Timeout: usecase.SeriesImageTimeout, Receive: images.Receive},
	}
	if h.ticketJourneyTracking != nil {
		table = append(table, usecase.Receiver{Name: "discover-ticket-sales-on-tracking", Subjects: on(entity.SubjectTicketJourneyStatusChanged),
			Queue: usecase.DeliveryQueue, Receive: h.ticketJourneyTracking.Receive})
	}
	return table
}
