package rdb_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/repository"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/testutil/patientworkflows"
	"github.com/liverty-music/backend/internal/usecase"
)

// The story tests of stories/remove-a-cancelled-concert run the cancellation,
// the payout sweep and the refund notices against a real local Postgres and the real workflow
// runtime: a member of the Event's Organizer cancels it with
// SeriesUseCase.Cancel, the EVENT.cancelled announcements are handed to
// their consumer, which starts a notice workflow per Order that the worker
// runs; the admin's `Refund all`, which calls OrderService.Refund once per
// Paid Order, refunds each Order with OrderUseCase.Refund, and the
// ORDER.refunded announcements start the refund notices the same way. The payment provider is an in-memory refunder
// and payout provider (storyPayouts), the Organizer's payout account is
// Active, and the mail service an in-memory mailer (storyMailer); the fans register
// no browser, so each push is recorded as a Notification without a send.

// storyRefunder refunds a charge in memory once per Order, as the payment
// provider does with the Order's idempotency key.
type storyRefunder struct {
	entity.OrderRepository
	mu      sync.Mutex
	refunds map[entity.OrderID]int64
}

func (r *storyRefunder) GetProviderChargeID(_ context.Context, providerPaymentID string) (string, error) {
	return "ch_" + strings.TrimPrefix(providerPaymentID, "pi_"), nil
}

// GetProviderRefund reports no refund made before the story's.
func (r *storyRefunder) GetProviderRefund(context.Context, entity.OrderID, entity.RefundPurpose) (*entity.ProviderRefund, error) {
	return nil, nil
}

func (r *storyRefunder) CreateRefund(_ context.Context, params entity.RefundParams) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.refunds[params.OrderID]; !ok {
		r.refunds[params.OrderID] = params.Amount
	}
	return "re_" + string(params.OrderID), nil
}

// storyPayouts is the payment provider's payout side in memory: it records
// every payout and reversal, and reports every payout account as Active.
type storyPayouts struct {
	repository.PayoutAccountProvider
	mu        sync.Mutex
	payouts   []entity.PayoutParams
	reversals []entity.ReversePayoutParams
}

func (p *storyPayouts) CreatePayout(_ context.Context, params entity.PayoutParams) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.payouts = append(p.payouts, params)
	return "tr_" + string(params.SettlementID), nil
}

func (p *storyPayouts) ReversePayout(_ context.Context, params entity.ReversePayoutParams) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reversals = append(p.reversals, params)
	return "trr_" + params.ProviderPayoutID, nil
}

func (p *storyPayouts) GetStatus(context.Context, string) (entity.PayoutOnboardingStatus, error) {
	return entity.PayoutOnboardingStatusActive, nil
}

// noStoryMetrics records nothing.
type noStoryMetrics struct{}

func (noStoryMetrics) RecordPushSend(context.Context, string)                {}
func (noStoryMetrics) RecordDeliveryOutcome(context.Context, string, string) {}

// cancelledConcertStory is one first-party Event with the Paid Orders of two
// fans, the worker running the notice workflows, and the consumer of the
// cancellation and refund announcements.
type cancelledConcertStory struct {
	// noNotice are the Orders for which no notice and so no push is expected.
	noNotice map[entity.OrderID]bool
	// db is the database of the test.
	db          *rdb.Database
	t           *testing.T
	ctx         context.Context
	eventID     string
	seriesID    string
	organizerID string
	series      usecase.SeriesUseCase
	orders      []entity.OrderID
	fans        []string
	emails      []string

	mailer   *storyMailer
	refunder *storyRefunder
	payouts  *storyPayouts
	refunds  usecase.OrderUseCase
	consumer *event.CancellationNoticeConsumer
	client   *workflow.Client
	mark     string
}

func newCancelledConcertStory(t *testing.T, db *rdb.Database) *cancelledConcertStory {
	t.Helper()
	logger, err := logging.New()
	require.NoError(t, err)

	s := &cancelledConcertStory{db: db, t: t, ctx: context.Background()}
	f := seedStock(t, db, entity.TicketSaleMethodLottery, 10, 4)
	s.eventID = f.EventID
	// The payout sweep needs a start time: 19:00 JST on 1 March 2027.
	setEventStartInstant(t, db, s.eventID, time.Date(2027, 3, 1, 10, 0, 0, 0, time.UTC))
	require.NoError(t, db.Pool.QueryRow(s.ctx,
		`SELECT s.id, s.organizer_id FROM events e JOIN series s ON s.id = e.series_id WHERE e.id = $1`, s.eventID).
		Scan(&s.seriesID, &s.organizerID))
	for range 2 {
		fan := seedFanUser(t, db)
		tickets := seedIssuedTicketsOf(t, db, f, fan, 2)
		var orderID, email string
		require.NoError(t, db.Pool.QueryRow(s.ctx, `SELECT order_id FROM tickets WHERE id = $1`, string(tickets[0])).Scan(&orderID))
		require.NoError(t, db.Pool.QueryRow(s.ctx, `SELECT email FROM users WHERE id = $1`, fan).Scan(&email))
		_, err := db.Pool.Exec(s.ctx, `UPDATE orders SET card_brand = 'visa', card_last4 = '4242' WHERE id = $1`, orderID)
		require.NoError(t, err)
		settlementID := entity.NewID()
		_, err = db.Pool.Exec(s.ctx, `
			INSERT INTO settlements (id, order_id, organizer_id, event_id, status, create_time) VALUES ($1, $2, $3, $4, 1, $5)`,
			settlementID, orderID, s.organizerID, s.eventID, issuedTicketsTime)
		require.NoError(t, err)
		insertSettlementSplit(t, db, entity.SettlementID(settlementID), s.organizerID, 5400)
		s.orders = append(s.orders, entity.OrderID(orderID))
		s.fans = append(s.fans, fan)
		s.emails = append(s.emails, email)
	}

	orderRepo := orderRepository(t, rdb.NewOrderRepository(db))
	s.refunder = &storyRefunder{OrderRepository: orderRepo, refunds: map[entity.OrderID]int64{}}
	ticketRepo := rdb.NewTicketRepository(db, testAnnouncer)
	s.mailer = &storyMailer{}
	notifications := func(workflows usecase.Workflows) usecase.NotificationUseCase {
		return usecase.NewNotificationUseCase(rdb.NewNotificationRepository(db),
			rdb.NewPushSubscriptionRepository(db, testAnnouncer, 10), nil, workflows, noStoryMetrics{}, logger,
			usecase.OrderConfirmationDeps{
				Now:            time.Now,
				Orders:         orderRepo,
				Users:          rdb.NewUserRepository(db, testAnnouncer),
				Concerts:       rdb.NewConcertRepository(db, testAnnouncer),
				Tickets:        ticketRepo,
				Mailer:         s.mailer,
				Email:          usecase.NewEmailUseCase(rdb.NewEmailRepository(db), s.mailer),
				TimeZone:       time.UTC,
				ResaleListings: rdb.NewResaleListingRepository(db, testAnnouncer),
			}, usecase.NewConcertsDeps{}, usecase.SubjectDeps{
				Now:           time.Now,
				Users:         rdb.NewUserRepository(db, testAnnouncer),
				Follows:       rdb.NewFollowRepository(db, testAnnouncer),
				Artists:       rdb.NewArtistRepository(db, testAnnouncer),
				Concerts:      rdb.NewConcertRepository(db, testAnnouncer),
				Orders:        orderRepo,
				TicketSales:   rdb.NewTicketSaleRepository(db, testAnnouncer),
				Entries:       rdb.NewLotteryEntryRepository(db, testAnnouncer),
				ResaleEntries: rdb.NewResaleEntryRepository(db, testAnnouncer),
			})
	}

	// refunds refunds through the in-memory refunder.
	s.payouts = &storyPayouts{}
	refunds := func(workflows usecase.Workflows) usecase.OrderUseCase {
		return usecase.NewOrderUseCase(usecase.OrderDeps{
			OrderRepo:  s.refunder,
			TicketRepo: ticketRepo,
			EventRepo:  rdb.NewEventRepository(db),
			RefundRepo: rdb.NewRefundRepository(db, testAnnouncer),
			// No Order of the story is disputed; no call reaches the provider.
			DisputeRepo: rdb.NewDisputeRepository(db, nil),
			// Held Settlements are reversed without a payout to claw back.
			SettlementRepo:    repository.NewSettlementRepository(rdb.NewSettlementRepository(db), s.payouts),
			ResaleListingRepo: rdb.NewResaleListingRepository(db, testAnnouncer),
			Workflows:         workflows,
			Clock:             time.Now,
			Logger:            logger,
		})
	}

	// The worker runs the refunds, the notices and their pushes, as cmd/worker
	// registers them.
	rt, err := workflow.NewRuntime(s.ctx, s.newPool(), logger)
	require.NoError(t, err)
	worker := notifications(nil)
	workflow.Register(rt, usecase.WorkflowDeliverNotification, worker.RunDeliver)
	workflow.Register(rt, usecase.WorkflowNotifyEventCancelled, worker.RunNotifyEventCancelled)
	workflow.Register(rt, usecase.WorkflowNotifyOrderRefunded, worker.RunNotifyOrderRefunded)
	require.NoError(t, rt.RegisterWaitedQueue(usecase.CheckoutQueue, usecase.CheckoutQueueStarts))
	workflow.Register(rt, usecase.WorkflowRefundOrder, refunds(nil).RunRefund)
	require.NoError(t, rt.Launch())
	t.Cleanup(func() { _ = rt.Close() })
	s.client, err = workflow.NewClient(s.ctx, s.newPool(), logger)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.client.Close() })

	// The receiver only starts the notices.
	s.consumer = event.NewCancellationNoticeConsumer(notifications(s.client), logger)
	require.NoError(t, rdb.NewPayoutAccountRepository(db).Upsert(s.ctx, &entity.PayoutAccount{
		OrganizerID:       s.organizerID,
		ProviderAccountID: "acct_story",
		Status:            entity.PayoutOnboardingStatusActive,
	}))
	// The admin API starts the refund and answers with its result.
	s.refunds = refunds(patientworkflows.New(s.client))
	// The organizer console's SeriesUseCase: Cancel reads the authored series
	// and cancels through the series repository.
	s.series = usecase.NewSeriesUseCase(rdb.NewSeriesRepository(db, testAnnouncer), rdb.NewSeriesImageRepository(db, testAnnouncer),
		rdb.NewVenueRepository(db), nil, rdb.NewOrganizerRepository(db, testAnnouncer), rdb.NewTicketSaleRepository(db, testAnnouncer),
		nil, usecase.StorageBuckets{}, rdb.NewTransactor(db), logger, time.Now)
	s.mark = announcementMark(t, db)
	return s
}

// newPool returns the database pool of one simulated process.
func (s *cancelledConcertStory) newPool() *pgxpool.Pool {
	s.t.Helper()
	// At most 4 connections, as newTestDB: the default is one per CPU, and
	// the stories that run together would pass the server's max_connections.
	pool, err := pgxpool.New(s.ctx, databaseOf(s.t, s.db).URL("app")+"&pool_max_conns=4")
	require.NoError(s.t, err)
	s.t.Cleanup(pool.Close)
	return pool
}

// deliver hands the announcements of subject recorded since the last
// hand-over to the consumer, then awaits the workflow named after each Order
// with prefix and its push.
func (s *cancelledConcertStory) deliver(subject string, handle func(context.Context, entity.Announcement) error, prefix string, push entity.NotificationType) {
	s.t.Helper()
	msgs := announcementsSince(s.t, s.db, s.mark, subject)
	require.NotEmpty(s.t, msgs, "%s announced", subject)
	for _, msg := range msgs {
		require.NoError(s.t, handle(context.Background(), msg))
	}
	for _, o := range s.orders {
		require.NoError(s.t, s.client.Await(s.ctx, prefix+string(o), storyWait, nil), "%s%s", prefix, o)
		if s.noNotice[o] {
			continue
		}
		require.NoError(s.t, s.client.Await(s.ctx, "deliver:"+string(push)+":"+string(o), storyWait, nil), "push of %s", o)
	}
}

// cancel has a member of the Organizer cancel the Event and the consumer
// start its notices.
func (s *cancelledConcertStory) cancel() {
	s.t.Helper()
	require.NoError(s.t, s.series.Cancel(s.ctx, s.organizerID, s.seriesID, []string{s.eventID}))
	s.deliver(entity.SubjectEventCancelled, s.consumer.HandleEventCancelled, usecase.WorkflowNotifyEventCancelled+":", entity.NotificationTypeConcertCancelled)
}

// refundAll refunds every Paid Order of the Event for the cancellation, as
// the admin's `Refund all` does, and has the consumer start the notices.
func (s *cancelledConcertStory) refundAll() {
	s.t.Helper()
	for _, o := range s.orders {
		_, err := s.refunds.Refund(s.ctx, o, usecase.RefundReasonCancellation)
		require.NoError(s.t, err)
	}
	s.deliver(entity.SubjectOrderRefunded, s.consumer.HandleOrderRefunded, usecase.WorkflowNotifyOrderRefunded+":", entity.NotificationTypeOrderRefunded)
}

// sweepFlow is an inlineFlow whose starts go to the story's workflows.
type sweepFlow struct {
	inlineFlow
	workflows usecase.Workflows
}

func (f sweepFlow) Start(ctx context.Context, workflow, id string, input any, opts ...usecase.StartOption) error {
	return f.workflows.Start(ctx, workflow, id, input, opts...)
}

// releaseDue runs the payout sweep, wired as the worker wires it, 8 days after
// the event's start.
func (s *cancelledConcertStory) releaseDue() {
	s.t.Helper()
	logger, err := logging.New()
	require.NoError(s.t, err)
	starts := rdb.NewEventStartTimeRepository(s.db)
	start, err := starts.GetEventStartTime(s.ctx, s.eventID)
	require.NoError(s.t, err)
	instant, ok := start.Instant()
	require.True(s.t, ok, "the event has a start time")
	sweep := usecase.NewSettlementUseCase(usecase.SettlementDeps{
		Settlements:     repository.NewSettlementRepository(rdb.NewSettlementRepository(s.db), s.payouts),
		Orders:          s.refunder,
		PayoutAccounts:  repository.NewPayoutAccountRepository(rdb.NewPayoutAccountRepository(s.db), s.payouts),
		Events:          rdb.NewEventRepository(s.db),
		EventStartTimes: starts,
		Disputes:        rdb.NewDisputeRepository(s.db, nil),
		Workflows:       s.client,
		DisputeBuffer:   7 * 24 * time.Hour,
		Clock:           func() time.Time { return instant.Add(8 * 24 * time.Hour) },
		Logger:          logger,
	})
	require.NoError(s.t, sweep.ReleaseDueSettlements(s.ctx, sweepFlow{workflows: s.client}))
}

// settlementStatuses returns the status of each Order's Settlement.
func (s *cancelledConcertStory) settlementStatuses() []entity.SettlementStatus {
	s.t.Helper()
	statuses := make([]entity.SettlementStatus, len(s.orders))
	for i, o := range s.orders {
		require.NoError(s.t, s.db.Pool.QueryRow(s.ctx, `SELECT status FROM settlements WHERE order_id = $1`, string(o)).Scan(&statuses[i]))
	}
	return statuses
}

// emailsTo returns the subjects and bodies of the emails sent to the fan i.
func (s *cancelledConcertStory) emailsTo(i int) []sentEmail {
	return s.mailer.to(s.emails[i])
}

// notifications counts the fan's recorded notifications of the type.
func (s *cancelledConcertStory) notifications(i int, typ entity.NotificationType) int {
	s.t.Helper()
	var n int
	require.NoError(s.t, s.db.Pool.QueryRow(s.ctx,
		`SELECT count(*) FROM notifications WHERE user_id = $1 AND type = $2`, s.fans[i], string(typ)).Scan(&n))
	return n
}

func TestCancelledConcertStory_CancelledAndRefunded(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// @spec stories/remove-a-cancelled-concert "Cancelled and refunded"
	// @spec components/usecase/order/refund "Tickets voided"
	s := newCancelledConcertStory(t, db)

	s.cancel()
	for i := range s.fans {
		got := s.emailsTo(i)
		require.Len(t, got, 1, "fan %d gets one cancellation email", i)
		assert.Contains(t, got[0].subject, "公演中止")
		assert.Contains(t, got[0].body, "6,000円（税込）")
		assert.Equal(t, 1, s.notifications(i, entity.NotificationTypeConcertCancelled))
	}

	s.refundAll()
	for i := range s.fans {
		got := s.emailsTo(i)
		require.Len(t, got, 2, "fan %d gets one refund email after the cancellation email", i)
		assert.Contains(t, got[1].subject, "返金完了")
		assert.Contains(t, got[1].body, "6,000円（税込）")
		assert.Contains(t, got[1].body, "VISA 末尾4242")
		assert.Equal(t, 1, s.notifications(i, entity.NotificationTypeOrderRefunded))
	}
	for _, o := range s.orders {
		assert.Equal(t, int64(6000), s.refunder.refunds[o], "the fan's card was refunded the price of both tickets")
		got, err := s.refunder.Get(s.ctx, o)
		require.NoError(t, err)
		assert.Equal(t, entity.OrderStatusRefunded, got.Status)
		var issued int
		require.NoError(t, db.Pool.QueryRow(s.ctx, `SELECT count(*) FROM tickets WHERE order_id = $1 AND status = $2`,
			string(o), int16(entity.TicketStatusIssued)).Scan(&issued))
		assert.Zero(t, issued, "both Tickets of the Order are Voided")
	}

	// A repeated delivery of every announcement sends nothing new.
	s.mark = ""
	for _, msg := range announcementsSince(t, db, s.mark, entity.SubjectEventCancelled) {
		require.NoError(t, s.consumer.HandleEventCancelled(context.Background(), msg))
	}
	for _, msg := range announcementsSince(t, db, s.mark, entity.SubjectOrderRefunded) {
		require.NoError(t, s.consumer.HandleOrderRefunded(context.Background(), msg))
	}
	for _, o := range s.orders {
		require.NoError(t, s.client.Await(s.ctx, usecase.WorkflowNotifyOrderRefunded+":"+string(o), storyWait, nil))
	}
	for i := range s.fans {
		assert.Len(t, s.emailsTo(i), 2, "fan %d gets each notice once", i)
	}
}

// resell records every Ticket of the fan i as sold through official resale:
// the listings Sold, the Tickets Voided and the Settlement given up.
func (s *cancelledConcertStory) resell(i int) {
	s.t.Helper()
	exec := func(query string, args ...any) {
		s.t.Helper()
		_, err := s.db.Pool.Exec(s.ctx, query, args...)
		require.NoError(s.t, err)
	}
	order := string(s.orders[i])
	rows, err := s.db.Pool.Query(s.ctx, `SELECT id::text FROM tickets WHERE order_id = $1`, order)
	require.NoError(s.t, err)
	tickets, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(s.t, err)
	for _, ticketID := range tickets {
		exec(`INSERT INTO resale_listings (id, ticket_id, user_id, ticket_stock_id, price, status, create_time, sell_time)
			SELECT $2, t.id, t.user_id, o.ticket_stock_id, 3000, $3, $4, $4
			FROM tickets t JOIN orders o ON o.id = t.order_id WHERE t.id = $1`,
			ticketID, entity.NewID(), int16(entity.ResaleListingStatusSold), issuedTicketsTime)
	}
	exec(`UPDATE tickets SET status = $2 WHERE order_id = $1`, order, int16(entity.TicketStatusVoided))
	exec(`UPDATE settlements SET status = $2 WHERE order_id = $1`, order, int16(entity.SettlementStatusReversed))
}

func TestCancelledConcertStory_EveryTicketResold(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// @spec stories/remove-a-cancelled-concert "Every Ticket of the Order resold"
	s := newCancelledConcertStory(t, db)
	s.resell(0)
	s.noNotice = map[entity.OrderID]bool{s.orders[0]: true}

	s.cancel()
	s.refundAll()

	assert.Empty(t, s.emailsTo(0), "neither the cancellation nor the refund email")
	assert.Zero(t, s.notifications(0, entity.NotificationTypeConcertCancelled))
	assert.Zero(t, s.notifications(0, entity.NotificationTypeOrderRefunded))
	assert.NotContains(t, s.refunder.refunds, s.orders[0], "nothing of the Order is refunded")
	assert.Len(t, s.emailsTo(1), 2, "the fan who kept their Tickets gets both")
}

func TestCancelledConcertStory_DeletedRightAfterTheRefunds(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// @spec stories/remove-a-cancelled-concert "Deleted right after the refunds"
	s := newCancelledConcertStory(t, db)
	s.cancel()
	s.refundAll()

	require.NoError(t, rdb.NewConcertRepository(db, testAnnouncer).Delete(s.ctx, s.eventID))

	assert.False(t, rowExists(t, db, `SELECT 1 FROM events WHERE id = $1`, s.eventID), "the Event no longer exists")
	for i := range s.fans {
		got := s.emailsTo(i)
		require.Len(t, got, 2, "fan %d keeps the cancellation and the refund email", i)
		assert.Contains(t, got[1].subject, "返金完了")
	}
}

func TestCancelledConcertStory_DeletedDuringTheWindow(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// @spec stories/remove-a-cancelled-concert "Deleted during the window"
	// The lottery story's harness: the Event is the only one of its Series,
	// its lottery is open and one fan is Entered.
	s := newLotteryStory(t, db)
	stock := s.stock("S席", 8000, 100)
	end := storyWindowStart.Add(3 * 24 * time.Hour)
	sale := s.createLottery("抽選", storyWindowStart, end)
	s.setNow(storyWindowStart.Add(time.Hour))
	fan := s.newFan()
	entry := s.enter(sale, stock.ID, fan, 2)

	s.cancel(s.eventID)
	require.Equal(t, entity.LotteryEntryStateLost, s.ownEntry(sale, fan, entry.ID).State, "the entry has ended")

	require.NoError(t, rdb.NewConcertRepository(db, testAnnouncer).Delete(s.ctx, s.eventID))

	assert.False(t, rowExists(t, db, `SELECT 1 FROM events WHERE id = $1`, s.eventID), "the Event no longer exists")
	assert.False(t, rowExists(t, db, `SELECT 1 FROM series WHERE id = $1`, s.seriesID), "the Series no longer exists")
	assert.False(t, rowExists(t, db, `SELECT 1 FROM lottery_entries WHERE id = $1`, string(entry.ID)), "the entry no longer exists")
	assert.False(t, rowExists(t, db, `SELECT 1 FROM orders WHERE id = $1`, string(entry.OrderID)), "its Void Order no longer exists")
}

func TestCancelledConcertStory_ReleaseDatePassesBeforeTheRefunds(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// @spec stories/remove-a-cancelled-concert "Release date passes before the refunds"
	s := newCancelledConcertStory(t, db)
	s.cancel()

	s.releaseDue()

	assert.Empty(t, s.payouts.payouts, "nothing is paid to the Organizer")
	assert.Equal(t, []entity.SettlementStatus{entity.SettlementStatusHeld, entity.SettlementStatusHeld}, s.settlementStatuses())
}

func TestCancelledConcertStory_RefundedAfterTheReleaseDate(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// @spec stories/remove-a-cancelled-concert "Refunded after the release date"
	s := newCancelledConcertStory(t, db)
	s.cancel()
	s.releaseDue()

	s.refundAll()

	for _, o := range s.orders {
		got, err := s.refunder.Get(s.ctx, o)
		require.NoError(t, err)
		assert.Equal(t, entity.OrderStatusRefunded, got.Status)
	}
	assert.Equal(t, []entity.SettlementStatus{entity.SettlementStatusReversed, entity.SettlementStatusReversed}, s.settlementStatuses())
	assert.Empty(t, s.payouts.payouts, "no payout was made")
	assert.Empty(t, s.payouts.reversals, "no payout was reversed")
}
