package rdb_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"

	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Story tests for stories/hear-about-a-new-ticket-sale and
// stories/get-reminded-of-ticket-sale-milestones. They run the real use cases
// over the real repositories and local Postgres, from discovery or the
// reminder scan through the delivery use case, and stop at the push sender:
// a fake sender stands in for the browser and records what each registered
// browser would receive. The searcher is faked; its own behaviour is covered
// by the gemini package. Messaging is replaced by a publisher that captures
// each event so the test can hand it to the next use case, as the consumers
// do in production.

// storyWorkflows records the workflows a story starts; a start under an id
// already started starts nothing new, as the workflow runtime does.
type storyWorkflows struct {
	mu      sync.Mutex
	pending []storyStart
	started map[string]bool
	// sends are the outcomes of the send-push workflows, by id.
	sends map[string]usecase.PushSendOutcome
}

type storyStart struct {
	workflow string
	input    any
}

func (w *storyWorkflows) Start(_ context.Context, workflow, id string, input any, _ ...usecase.StartOption) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.started == nil {
		w.started = map[string]bool{}
	}
	if w.started[id] {
		return nil
	}
	w.started[id] = true
	w.pending = append(w.pending, storyStart{workflow: workflow, input: input})
	return nil
}

func (w *storyWorkflows) Send(context.Context, string, string, any) error { return nil }

// Await answers the outcome of the send-push workflow id.
func (w *storyWorkflows) Await(_ context.Context, id string, _ time.Duration, out any) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	outcome, ok := w.sends[id]
	if !ok {
		return apperr.New(codes.NotFound, "no workflow "+id)
	}
	*out.(*usecase.PushSendOutcome) = outcome
	return nil
}

func (w *storyWorkflows) Cancel(context.Context, string) (bool, error) { return false, nil }

// take returns the inputs of the started runs of workflow not yet taken.
func (w *storyWorkflows) take(workflow string) []any {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []any
	rest := w.pending[:0]
	for _, p := range w.pending {
		if p.workflow == workflow {
			out = append(out, p.input)
			continue
		}
		rest = append(rest, p)
	}
	w.pending = rest
	return out
}

// storyPush records each push a browser would receive.
type storyPush struct {
	mu    sync.Mutex
	sends []storySend
	// goneEndpoints are the browsers whose push service reports them gone.
	goneEndpoints map[string]bool
}

type storySend struct {
	userID  string
	payload entity.NotificationPayload
}

func (s *storyPush) Send(_ context.Context, payload []byte, _ string, sub *entity.PushSubscription) error {
	var p entity.NotificationPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.goneEndpoints[sub.Endpoint] {
		return apperr.New(codes.NotFound, "push subscription is no longer valid")
	}
	s.sends = append(s.sends, storySend{userID: sub.UserID, payload: p})
	return nil
}

func (s *storyPush) to(userID string) []entity.NotificationPayload {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []entity.NotificationPayload
	for _, send := range s.sends {
		if send.userID == userID {
			out = append(out, send.payload)
		}
	}
	return out
}

type storyMetrics struct{}

func (storyMetrics) RecordPushSend(context.Context, string)                {}
func (storyMetrics) RecordDeliveryOutcome(context.Context, string, string) {}

// storySearcher returns fixed sales and records the series it was asked for.
type storySearcher struct {
	sales    []*entity.DiscoveredTicketSale
	searched [][]string
}

func (s *storySearcher) SearchPublishedSales(_ context.Context, in *entity.PublishedSaleSearchInput) ([]*entity.DiscoveredTicketSale, error) {
	ids := make([]string, 0, len(in.Series))
	for _, ref := range in.Series {
		ids = append(ids, ref.SeriesID)
	}
	s.searched = append(s.searched, ids)
	return s.sales, nil
}

// storyFan seeds a user with a language, a time zone and one registered browser.
func storyFan(t *testing.T, db *rdb.Database, name, lang, tz string) string {
	t.Helper()
	ctx := context.Background()
	id := seedUser(t, db, name, name+"@test.com", "ext-"+name)
	_, err := db.Pool.Exec(ctx, `UPDATE users SET preferred_language = $2, time_zone = $3 WHERE id = $1`, id, lang, tz)
	require.NoError(t, err)
	require.NoError(t, rdb.NewPushSubscriptionRepository(db, testAnnouncer).Create(ctx, &entity.PushSubscription{
		UserID: id, Endpoint: "https://push.example/" + name, P256dh: "p256dh", Auth: "auth",
	}))
	return id
}

// storyFanWithoutBrowser seeds a user who never allowed push notifications.
func storyFanWithoutBrowser(t *testing.T, db *rdb.Database, name, lang, tz string) string {
	t.Helper()
	id := seedUser(t, db, name, name+"@test.com", "ext-"+name)
	_, err := db.Pool.Exec(context.Background(), `UPDATE users SET preferred_language = $2, time_zone = $3 WHERE id = $1`, id, lang, tz)
	require.NoError(t, err)
	return id
}

func storyJourney(t *testing.T, db *rdb.Database, userID, eventID string, status entity.TicketJourneyStatus) {
	t.Helper()
	require.NoError(t, rdb.NewTicketJourneyRepository(db, testAnnouncer).Upsert(context.Background(),
		&entity.TicketJourney{UserID: userID, EventID: eventID, Status: status, StatusSetBy: entity.TicketJourneySetByFan}))
}

// storyJST returns the given Japan-time clock time on the Japan date of day.
func storyAtJST(day time.Time, hour, minute int) time.Time {
	jst := time.FixedZone("JST", 9*60*60)
	d := day.In(jst)
	return time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, jst)
}

// storyJapaneseTime formats t as a push notification does for a Japan-time
// fan: 10/6(火) 19:00.
func storyJapaneseTime(t time.Time) string {
	local := t.In(time.FixedZone("JST", 9*60*60))
	return fmt.Sprintf("%d/%d(%s) %02d:%02d", int(local.Month()), local.Day(), entity.WeekdaysJA[local.Weekday()], local.Hour(), local.Minute())
}

func storyDay(offset int) string {
	return time.Now().AddDate(0, 0, offset).Format(time.DateOnly)
}

// storyNoonZone returns an Etc/GMT zone in which now is between 11:30 and
// 12:30, so a reminder due around now is never in quiet hours.
func storyNoonZone() string {
	now := time.Now().UTC()
	offset := 12 - now.Hour()
	if now.Minute() >= 30 {
		offset--
	}
	switch {
	case offset == 0:
		return "Etc/GMT"
	case offset > 0:
		return fmt.Sprintf("Etc/GMT-%d", offset)
	default:
		return fmt.Sprintf("Etc/GMT+%d", -offset)
	}
}

type storyDeps struct {
	wf       *storyWorkflows
	push     *storyPush
	notifs   *rdb.NotificationRepository
	users    *rdb.UserRepository
	deliver  usecase.NotificationUseCase
	reminder usecase.TicketSaleReminderDeliveryUseCase
	logger   *logging.Logger
}

func newStoryDeps(t *testing.T, db *rdb.Database) *storyDeps {
	t.Helper()
	logger, err := logging.New()
	require.NoError(t, err)
	d := &storyDeps{
		wf:     &storyWorkflows{},
		push:   &storyPush{},
		notifs: rdb.NewNotificationRepository(db),
		users:  rdb.NewUserRepository(db, testAnnouncer),
		logger: logger,
	}
	pushSubs := rdb.NewPushSubscriptionRepository(db, testAnnouncer)
	subjects := usecase.SubjectDeps{
		Now:           time.Now,
		Users:         d.users,
		Follows:       rdb.NewFollowRepository(db, testAnnouncer),
		Artists:       rdb.NewArtistRepository(db, testAnnouncer),
		Concerts:      rdb.NewConcertRepository(db, testAnnouncer),
		Orders:        orderRepository(t, rdb.NewOrderRepository(db)),
		TicketSales:   rdb.NewTicketSaleRepository(db, testAnnouncer),
		Entries:       rdb.NewLotteryEntryRepository(db, testAnnouncer),
		ResaleEntries: rdb.NewResaleEntryRepository(db, testAnnouncer),
	}
	d.deliver = usecase.NewNotificationUseCase(d.notifs, pushSubs, d.push, d.wf, storyMetrics{}, logger, usecase.OrderConfirmationDeps{Now: time.Now}, usecase.NewConcertsDeps{
		ArtistRepo:  subjects.Artists,
		ConcertRepo: rdb.NewConcertRepository(db, testAnnouncer),
		FollowRepo:  subjects.Follows,
	}, subjects)
	d.reminder = usecase.NewTicketSaleReminderDeliveryUseCase(
		rdb.NewTicketSaleReminderRepository(db), d.notifs, pushSubs, subjects, d.wf, storyMetrics{}, logger)
	return d
}

// storyDeliveryFlow runs the steps of a delivery at once, and the send-push
// workflows it starts.
type storyDeliveryFlow struct {
	inlineFlow
	d *storyDeps
}

func (f storyDeliveryFlow) Start(ctx context.Context, workflow, id string, input any, _ ...usecase.StartOption) error {
	if workflow != usecase.WorkflowSendPush {
		return fmt.Errorf("a delivery starts no workflow %s", workflow)
	}
	outcome, err := f.d.deliver.RunSendPush(ctx, inlineFlow{}, input.(usecase.SendPushRequest))
	if err != nil {
		return err
	}
	f.d.wf.mu.Lock()
	defer f.d.wf.mu.Unlock()
	if f.d.wf.sends == nil {
		f.d.wf.sends = map[string]usecase.PushSendOutcome{}
	}
	f.d.wf.sends[id] = outcome
	return nil
}

// deliverRequested runs every started deliver-notification workflow, as the
// workflow worker does.
func (d *storyDeps) deliverRequested(t *testing.T) {
	t.Helper()
	for _, input := range d.wf.take(usecase.WorkflowDeliverNotification) {
		_, err := d.deliver.RunDeliver(context.Background(), storyDeliveryFlow{d: d}, input.(usecase.DeliverRequest))
		require.NoError(t, err)
	}
}

// deliverReminders runs every started deliver-reminder workflow, as the workflow
// worker does.
func (d *storyDeps) deliverReminders(t *testing.T) {
	t.Helper()
	for _, data := range d.wf.take(usecase.WorkflowDeliverReminder) {
		_, err := d.reminder.RunDeliverReminder(context.Background(), storyDeliveryFlow{d: d}, data.(entity.TicketSaleReminderDueData))
		require.NoError(t, err)
	}
}

func (d *storyDeps) notificationsOf(t *testing.T, userID string, typ entity.NotificationType) int {
	t.Helper()
	return len(d.notificationList(t, userID, typ))
}

func (d *storyDeps) notificationList(t *testing.T, userID string, typ entity.NotificationType) []*entity.Notification {
	t.Helper()
	list, err := d.notifs.ListByUser(context.Background(), userID, 50)
	require.NoError(t, err)
	var out []*entity.Notification
	for _, nt := range list {
		if nt.Type == typ {
			out = append(out, nt)
		}
	}
	return out
}

// @spec stories/hear-about-a-new-ticket-sale "Tracking fan hears about the new phase"
// @spec stories/hear-about-a-new-ticket-sale "Tapping the push"
// @spec stories/hear-about-a-new-ticket-sale "Follower who tracks nothing"
// @spec stories/hear-about-a-new-ticket-sale "Fan who has already applied"
// @spec stories/hear-about-a-new-ticket-sale "Same phase found the next day"
// @spec stories/hear-about-a-new-ticket-sale "Never allowed push notifications"
func TestStory_HearAboutANewTicketSale(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	ctx := context.Background()
	d := newStoryDeps(t, db)

	artistID := seedArtist(t, db, "tuki.", "11112222-3333-4444-5555-666677778899")
	venueID := seedVenue(t, db, "story-venue")
	require.NoError(t, rdb.NewArtistRepository(db, testAnnouncer).CreateOfficialSite(ctx,
		entity.NewOfficialSite(artistID, "https://tuki-official.net/", entity.OfficialSiteDecidedByCatalog)))

	// 星降る晩餐会 is tracked; the other tour is followed but tracked by nobody.
	banquet := seedSeriesOnly(t, db, "星降る晩餐会")
	banquetEvent := seedEventForSeries(t, db, banquet, venueID, artistID, storyDay(75))
	otherTour := seedSeriesOnly(t, db, "秋の修学旅行")
	_ = seedEventForSeries(t, db, otherTour, venueID, artistID, storyDay(30))

	tracking := storyFan(t, db, "tracking", "ja", "Asia/Tokyo")
	follower := storyFan(t, db, "follower", "ja", "Asia/Tokyo")
	applied := storyFan(t, db, "applied", "ja", "Asia/Tokyo")
	noBrowser := storyFanWithoutBrowser(t, db, "nobrowser", "ja", "Asia/Tokyo")
	storyJourney(t, db, tracking, banquetEvent, entity.TicketJourneyStatusTracking)
	storyJourney(t, db, noBrowser, banquetEvent, entity.TicketJourneyStatusTracking)
	storyJourney(t, db, applied, banquetEvent, entity.TicketJourneyStatusApplied)

	// The presale opens in three days, so it is announced by its start.
	start := storyAtJST(time.Now().AddDate(0, 0, 3), 19, 0)
	searcher := &storySearcher{sales: []*entity.DiscoveredTicketSale{{SeriesWide: true,
		TimeZone:      "Asia/Tokyo",
		SeriesID:      banquet,
		Name:          "一般発売",
		Method:        entity.TicketSaleMethodFirstCome,
		SaleStartTime: start,
		SaleEndTime:   storyAtJST(time.Now().AddDate(0, 0, 17), 23, 59),
	}}}
	discover := usecase.NewTicketSaleDiscoveryUseCase(
		rdb.NewConcertRepository(db, testAnnouncer), rdb.NewArtistRepository(db, testAnnouncer), rdb.NewTicketSaleRepository(db, testAnnouncer),
		rdb.NewTicketSaleSearchRepository(db), rdb.NewTicketJourneyRepository(db, testAnnouncer),
		searcher, nil, time.Now, d.logger)
	announce := usecase.NewTicketSaleAnnouncementUseCase(
		rdb.NewUserRepository(db, testAnnouncer), rdb.NewTicketJourneyRepository(db, testAnnouncer), rdb.NewTicketSaleRepository(db, testAnnouncer), d.wf, d.logger)

	mark := announcementMark(t, db)
	n, err := discover.DiscoverForArtist(ctx, &entity.Artist{ID: artistID, Name: "tuki."})
	require.NoError(t, err)
	require.Equal(t, 1, n)
	// Only the tracked tour is searched.
	assert.Equal(t, [][]string{{banquet}}, searcher.searched)

	// TicketSale.UpsertDiscovered announced the created sale; its receiver
	// runs on that announcement.
	discovered := announcedSince(t, db, mark, entity.SubjectTicketSaleDiscovered, func() *entityv1.TicketSale { return &entityv1.TicketSale{} },
		func(s *entityv1.TicketSale) bool { return s.GetSeriesId().GetValue() == banquet })
	require.Len(t, discovered, 1)
	for _, sale := range discovered {
		start, _, err := pb.SaleTimeFromProto(sale.GetSaleStartTime())
		require.NoError(t, err)
		require.NoError(t, announce.AnnounceDiscoveredSale(ctx, storyDiscoveredData(sale, start)))
	}
	d.deliverRequested(t)

	pushes := d.push.to(tracking)
	require.Len(t, pushes, 1, "the tracking fan's browser receives one push")
	assert.Equal(t, "tuki.", pushes[0].Title)
	assert.Equal(t, "チケット先着販売が"+storyJapaneseTime(start)+"スタート!!\n星降る晩餐会", pushes[0].Body)
	assert.Equal(t, "/timetable?concert="+banquetEvent, pushes[0].Data[entity.NotificationDataKeyURL],
		"tapping the push opens the tracked 20 December event")
	records := d.notificationList(t, tracking, entity.NotificationTypeTicketSaleAnnouncement)
	require.Len(t, records, 1)
	assert.Equal(t, entity.NotificationSubject{
		TicketSaleID: discovered[0].GetId().GetValue(),
		EventID:      banquetEvent,
	}, records[0].Subject)

	for _, fan := range []string{follower, applied} {
		assert.Empty(t, d.push.to(fan))
		assert.Zero(t, d.notificationsOf(t, fan, entity.NotificationTypeTicketSaleAnnouncement))
	}

	// A tracking fan without a browser gets no push, and the notification center
	// lists the announcement.
	assert.Empty(t, d.push.to(noBrowser))
	noBrowserUser, err := d.users.Get(ctx, noBrowser)
	require.NoError(t, err)
	listed, err := d.deliver.List(ctx, noBrowserUser)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, entity.NotificationTypeTicketSaleAnnouncement, listed[0].Notification.Type)
	assert.Equal(t, "tuki.", listed[0].Message.Title)
	assert.Equal(t, "/timetable?concert="+banquetEvent, listed[0].Message.Link)

	// The next day the same presale is found again (the search log is cleared
	// so the series is searched): it is not announced again.
	_, err = db.Pool.Exec(ctx, `DELETE FROM ticket_sale_searches`)
	require.NoError(t, err)
	again := announcementMark(t, db)
	n, err = discover.DiscoverForArtist(ctx, &entity.Artist{ID: artistID, Name: "tuki."})
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Empty(t, announcedSince(t, db, again, entity.SubjectTicketSaleDiscovered, func() *entityv1.TicketSale { return &entityv1.TicketSale{} },
		func(s *entityv1.TicketSale) bool { return s.GetSeriesId().GetValue() == banquet }))
	assert.Len(t, d.push.to(tracking), 1, "no second push about the same sale")
}

// @spec stories/get-reminded-of-ticket-sale-milestones "First-come sale about to open"
// @spec stories/get-reminded-of-ticket-sale-milestones "Lottery reminders"
// @spec stories/get-reminded-of-ticket-sale-milestones "Next scan"
// @spec stories/get-reminded-of-ticket-sale-milestones "No registered browser"
// The quiet-hours scenarios "Lottery opening at 02:00" and "First-come sale
// at midnight" are covered by TestScheduledFireTime in the usecase package; the
// closing reminder of "Lottery reminders" by TestStory_LotteryClosingSoon.
func TestStory_GetRemindedOfTicketSaleMilestones(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	ctx := context.Background()
	d := newStoryDeps(t, db)
	sales := rdb.NewTicketSaleRepository(db, testAnnouncer)

	artistID := seedArtist(t, db, "story-artist", "11112222-3333-4444-5555-666677778800")
	venueID := seedVenue(t, db, "story-venue")
	shadows := seedSeriesOnly(t, db, "SHADOWS")
	shadowsEvent := seedEventForSeries(t, db, shadows, venueID, artistID, storyDay(20))
	kickoff := seedSeriesOnly(t, db, "KICKOFF")
	kickoffEvent := seedEventForSeries(t, db, kickoff, venueID, artistID, storyDay(60))

	tz := storyNoonZone()
	fan := storyFan(t, db, "fan", "ja", tz)
	appliedFan := storyFan(t, db, "applied", "ja", tz)
	noBrowser := storyFanWithoutBrowser(t, db, "nobrowser", "ja", tz)
	storyJourney(t, db, fan, shadowsEvent, entity.TicketJourneyStatusTracking)
	storyJourney(t, db, noBrowser, shadowsEvent, entity.TicketJourneyStatusTracking)
	storyJourney(t, db, fan, kickoffEvent, entity.TicketJourneyStatusTracking)
	storyJourney(t, db, appliedFan, kickoffEvent, entity.TicketJourneyStatusApplied)

	now := time.Now().Truncate(time.Minute)
	// A first-come sale opening in 10 minutes and a lottery that opened 10
	// minutes ago, both known since yesterday.
	_, _, err := sales.UpsertDiscovered(ctx, &entity.DiscoveredTicketSale{SeriesWide: true,
		TimeZone: "Asia/Tokyo",
		SeriesID: shadows, Name: "一般発売", Method: entity.TicketSaleMethodFirstCome,
		SaleStartTime: now.Add(10 * time.Minute), SaleEndTime: now.AddDate(0, 0, 10),
	}, time.Now())
	require.NoError(t, err)
	_, _, err = sales.UpsertDiscovered(ctx, &entity.DiscoveredTicketSale{SeriesWide: true,
		TimeZone: "Asia/Tokyo",
		SeriesID: kickoff, Name: "オフィシャル先行", Method: entity.TicketSaleMethodLottery,
		SaleStartTime: now.Add(-10 * time.Minute), SaleEndTime: now.AddDate(0, 0, 10),
	}, time.Now())
	require.NoError(t, err)
	_, err = db.Pool.Exec(ctx, `UPDATE ticket_sales SET find_time = NOW() - INTERVAL '1 day' WHERE find_time IS NOT NULL`)
	require.NoError(t, err)

	scan := usecase.NewTicketSaleReminderUseCase(
		sales, rdb.NewTicketSaleReminderRepository(db), rdb.NewTicketJourneyRepository(db, testAnnouncer),
		rdb.NewUserRepository(db, testAnnouncer), d.wf, 7*24*time.Hour, time.Now, d.logger)

	requested, err := scan.ScanDueReminders(ctx)
	require.NoError(t, err)
	assert.Equal(t, 3, requested, "two for the fan, one for the fan without a browser")
	d.deliverReminders(t)

	pushes := d.push.to(fan)
	require.Len(t, pushes, 2)
	for _, p := range pushes {
		assert.Equal(t, "story-artist", p.Title, "titled with the artist alone")
	}
	firstCome, ok := pushStartingWith(pushes, "まもなくチケット先着!! ")
	require.True(t, ok, "first-come reminder arrives before the sale opens")
	assert.True(t, strings.HasSuffix(firstCome.Body, "から\nSHADOWS"), firstCome.Body)
	assert.Equal(t, "/timetable?concert="+shadowsEvent, firstCome.Data[entity.NotificationDataKeyURL])
	lottery, ok := pushStartingWith(pushes, "チケット抽選受付スタート!! 締切は")
	require.True(t, ok, "lottery open reminder")
	assert.True(t, strings.HasSuffix(lottery.Body, "\nKICKOFF"), lottery.Body)
	assert.Equal(t, "/timetable?concert="+kickoffEvent, lottery.Data[entity.NotificationDataKeyURL])
	assert.Equal(t, 2, d.notificationsOf(t, fan, entity.NotificationTypeSalesReminder))

	assert.Empty(t, d.push.to(appliedFan), "a fan who has applied gets no reminder")

	// A fan without a browser gets nothing pushed; the reminder is still recorded.
	assert.Empty(t, d.push.to(noBrowser))
	assert.Equal(t, 1, d.notificationsOf(t, noBrowser, entity.NotificationTypeSalesReminder))

	// The next scan sends nothing again, including to the fan without a
	// browser who registers one later.
	require.NoError(t, rdb.NewPushSubscriptionRepository(db, testAnnouncer).Create(ctx, &entity.PushSubscription{
		UserID: noBrowser, Endpoint: "https://push.example/nobrowser", P256dh: "p256dh", Auth: "auth",
	}))
	requested, err = scan.ScanDueReminders(ctx)
	require.NoError(t, err)
	assert.Zero(t, requested)
	d.deliverReminders(t)
	assert.Len(t, d.push.to(fan), 2)
	assert.Empty(t, d.push.to(noBrowser))
}

// TestStory_LotteryClosingSoon runs the scan and the delivery over two
// discovered lotteries: KICKOFF closes in 12 hours and SHADOWS closed 3 days ago
// and announces its results today. One fan tracks and one has applied for an
// event of each: the tracking fan gets the closing reminder, and neither gets
// anything on the result day.
//
// @spec stories/get-reminded-of-ticket-sale-milestones "Lottery reminders"
// @spec stories/get-reminded-of-ticket-sale-milestones "Fan who has applied"
func TestStory_LotteryClosingSoon(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	ctx := context.Background()
	d := newStoryDeps(t, db)
	sales := rdb.NewTicketSaleRepository(db, testAnnouncer)

	artistID := seedArtist(t, db, "story-artist", "11112222-3333-4444-5555-666677778800")
	venueID := seedVenue(t, db, "story-venue")
	kickoff := seedSeriesOnly(t, db, "KICKOFF")
	kickoffEvent := seedEventForSeries(t, db, kickoff, venueID, artistID, storyDay(60))
	shadows := seedSeriesOnly(t, db, "SHADOWS")
	shadowsEvent := seedEventForSeries(t, db, shadows, venueID, artistID, storyDay(20))

	tz := storyNoonZone()
	tracking := storyFan(t, db, "tracking", "ja", tz)
	applied := storyFan(t, db, "applied", "ja", tz)
	storyJourney(t, db, tracking, kickoffEvent, entity.TicketJourneyStatusTracking)
	storyJourney(t, db, tracking, shadowsEvent, entity.TicketJourneyStatusTracking)
	storyJourney(t, db, applied, kickoffEvent, entity.TicketJourneyStatusApplied)
	storyJourney(t, db, applied, shadowsEvent, entity.TicketJourneyStatusApplied)

	now := time.Now().Truncate(time.Minute)
	kickoffEnd := now.Add(12 * time.Hour)
	kickoffResult := japanDate(kickoffEnd).AddDate(0, 0, 10)
	today := japanDate(now)
	kickoffID, _, err := sales.UpsertDiscovered(ctx, &entity.DiscoveredTicketSale{SeriesWide: true,
		TimeZone: "Asia/Tokyo",
		SeriesID: kickoff, Name: "オフィシャル先行", Method: entity.TicketSaleMethodLottery,
		SaleStartTime: now.AddDate(0, 0, -10), SaleEndTime: kickoffEnd, ResultDate: &kickoffResult,
	}, time.Now())
	require.NoError(t, err)
	_, _, err = sales.UpsertDiscovered(ctx, &entity.DiscoveredTicketSale{SeriesWide: true,
		TimeZone: "Asia/Tokyo",
		SeriesID: shadows, Name: "オフィシャル先行", Method: entity.TicketSaleMethodLottery,
		SaleStartTime: now.AddDate(0, 0, -15), SaleEndTime: now.AddDate(0, 0, -3), ResultDate: &today,
	}, time.Now())
	require.NoError(t, err)
	// Known since after the lotteries opened, so only the closing reminder of
	// KICKOFF is due.
	_, err = db.Pool.Exec(ctx, `UPDATE ticket_sales SET find_time = NOW() - INTERVAL '9 days' WHERE find_time IS NOT NULL`)
	require.NoError(t, err)

	scan := usecase.NewTicketSaleReminderUseCase(
		sales, rdb.NewTicketSaleReminderRepository(db), rdb.NewTicketJourneyRepository(db, testAnnouncer),
		rdb.NewUserRepository(db, testAnnouncer), d.wf, 7*24*time.Hour, time.Now, d.logger)

	requested, err := scan.ScanDueReminders(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, requested, "only the KICKOFF close for the tracking fan")
	d.deliverReminders(t)

	pushes := d.push.to(tracking)
	require.Len(t, pushes, 1, "the tracking fan gets the closing reminder and nothing about the result day")
	assert.Equal(t, "story-artist", pushes[0].Title)
	assert.True(t, strings.HasPrefix(pushes[0].Body, "まもなく抽選締切!! "), pushes[0].Body)
	assert.True(t, strings.HasSuffix(pushes[0].Body, "まで\nKICKOFF"), pushes[0].Body)
	assert.Equal(t, "/timetable?concert="+kickoffEvent, pushes[0].Data[entity.NotificationDataKeyURL])
	records := d.notificationList(t, tracking, entity.NotificationTypeSalesReminder)
	require.Len(t, records, 1)
	assert.Equal(t, entity.NotificationSubject{
		TicketSaleID: string(kickoffID),
		Stage:        entity.ReminderStageApplyClose24H,
		EventID:      kickoffEvent,
	}, records[0].Subject)

	assert.Empty(t, d.push.to(applied), "the applied fan gets no closing reminder and no push on the result day")
	assert.Zero(t, d.notificationsOf(t, applied, entity.NotificationTypeSalesReminder))
}

// TestStory_OrganizerSalesAreReminded runs the scan and the delivery over an
// Organizer's sales: a lottery and a first-come sale offering only the Tokyo
// event of a Published tour, and a lottery of a Cancelled tour.
//
// @spec stories/get-reminded-of-ticket-sale-milestones "Organizer's lottery reminders"
// @spec stories/get-reminded-of-ticket-sale-milestones "Organizer's first-come sale"
// @spec stories/get-reminded-of-ticket-sale-milestones "Sale for another event of the tour"
// @spec stories/get-reminded-of-ticket-sale-milestones "Series cancelled before the sale opens"
// The later milestone of "Organizer's lottery reminders" (the close reminder
// 24 hours before the end) is covered by TestScheduledFireTime in the usecase
// package.
func TestStory_OrganizerSalesAreReminded(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	ctx := context.Background()
	d := newStoryDeps(t, db)

	tour := seedFirstPartyEvents(t, db, "PUBLISHED", "PUBLISHED")
	tokyo, osaka := tour[0], tour[1]
	cancelled := seedFirstPartyEvents(t, db, "CANCELLED")[0]
	performer := seedArtist(t, db, "organizer-artist", "11112222-3333-4444-5555-666677778801")
	for _, eventID := range tour {
		_, err := db.Pool.Exec(ctx, `INSERT INTO concerts (event_id) VALUES ($1)`, eventID)
		require.NoError(t, err)
		_, err = db.Pool.Exec(ctx, `INSERT INTO concert_artists (event_id, artist_id) VALUES ($1, $2)`, eventID, performer)
		require.NoError(t, err)
	}

	tz := storyNoonZone()
	tokyoFan := storyFan(t, db, "tokyo", "ja", tz)
	osakaFan := storyFan(t, db, "osaka", "ja", tz)
	cancelledFan := storyFan(t, db, "cancelled", "ja", tz)
	storyJourney(t, db, tokyoFan, tokyo, entity.TicketJourneyStatusTracking)
	storyJourney(t, db, osakaFan, osaka, entity.TicketJourneyStatusTracking)
	storyJourney(t, db, cancelledFan, cancelled, entity.TicketJourneyStatusTracking)

	now := time.Now().Truncate(time.Minute)
	// A lottery that opened 10 minutes ago and a first-come sale opening in
	// 10 minutes, both offering the Tokyo event only, and a lottery of the
	// cancelled tour opening tomorrow.
	createSale(t, db, newSaleFor(t, db, entity.TicketSaleMethodLottery, now.Add(-10*time.Minute), now.AddDate(0, 0, 5), tokyo))
	createSale(t, db, newSaleFor(t, db, entity.TicketSaleMethodFirstCome, now.Add(10*time.Minute), now.AddDate(0, 0, 5), tokyo))
	createSale(t, db, newSaleFor(t, db, entity.TicketSaleMethodLottery, now.Add(-10*time.Minute), now.AddDate(0, 0, 5), cancelled))

	scan := usecase.NewTicketSaleReminderUseCase(
		rdb.NewTicketSaleRepository(db, testAnnouncer), rdb.NewTicketSaleReminderRepository(db), rdb.NewTicketJourneyRepository(db, testAnnouncer),
		rdb.NewUserRepository(db, testAnnouncer), d.wf, 7*24*time.Hour, time.Now, d.logger)

	requested, err := scan.ScanDueReminders(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, requested, "the lottery open and the first-come open reminders for the Tokyo fan")
	d.deliverReminders(t)

	pushes := d.push.to(tokyoFan)
	require.Len(t, pushes, 2)
	for _, p := range pushes {
		assert.Equal(t, "organizer-artist", p.Title, "titled with the artist alone")
	}
	lottery, ok := pushStartingWith(pushes, "チケット抽選受付スタート!! 締切は")
	require.True(t, ok, "the Organizer's lottery is reminded when it opens")
	assert.Equal(t, "/concerts/"+tokyo, lottery.Data[entity.NotificationDataKeyURL])
	_, ok = pushStartingWith(pushes, "まもなくチケット先着!! ")
	assert.True(t, ok, "the Organizer's first-come sale is reminded before it opens")
	assert.Equal(t, 2, d.notificationsOf(t, tokyoFan, entity.NotificationTypeSalesReminder))

	assert.Empty(t, d.push.to(osakaFan), "no reminder for a sale that does not offer the tracked event")
	assert.Empty(t, d.push.to(cancelledFan), "no reminder for a sale of a cancelled Series")
}

// pushStartingWith returns the push whose body starts with prefix.
func pushStartingWith(pushes []entity.NotificationPayload, prefix string) (entity.NotificationPayload, bool) {
	for _, p := range pushes {
		if strings.HasPrefix(p.Body, prefix) {
			return p, true
		}
	}
	return entity.NotificationPayload{}, false
}

// storyTour is an artist with one tour and an event of it.
type storyTour struct {
	artistID string
	seriesID string
	eventID  string
}

// seedStoryTour seeds an artist with its official site, one tour and an event
// of it 75 days ahead.
func seedStoryTour(t *testing.T, db *rdb.Database, artistName, mbid, tourTitle string) storyTour {
	t.Helper()
	ctx := context.Background()
	artistID := seedArtist(t, db, artistName, mbid)
	venueID := seedVenue(t, db, "story-venue-"+artistName)
	require.NoError(t, rdb.NewArtistRepository(db, testAnnouncer).CreateOfficialSite(ctx,
		entity.NewOfficialSite(artistID, "https://"+artistName+".example/", entity.OfficialSiteDecidedByCatalog)))
	series := seedSeriesOnly(t, db, tourTitle)
	event := seedEventForSeries(t, db, series, venueID, artistID, storyDay(75))
	return storyTour{artistID: artistID, seriesID: series, eventID: event}
}

// storyDiscoveredData is what the receiver of a TICKET_SALE.discovered
// announcement reads from the announced sale.
func storyDiscoveredData(sale *entityv1.TicketSale, start time.Time) entity.TicketSaleDiscoveredData {
	return entity.TicketSaleDiscoveredData{
		TicketSaleID:  sale.GetId().GetValue(),
		SeriesID:      sale.GetSeriesId().GetValue(),
		Method:        int16(sale.GetMethod()),
		SaleStartTime: start,
	}
}

// announceSince runs the receiver of every TICKET_SALE.discovered announced
// since mark for series, then the notification deliveries it started.
func (d *storyDeps) announceSince(t *testing.T, db *rdb.Database, announce usecase.TicketSaleAnnouncementUseCase, mark string, seriesID string) {
	t.Helper()
	discovered := announcedSince(t, db, mark, entity.SubjectTicketSaleDiscovered, func() *entityv1.TicketSale { return &entityv1.TicketSale{} },
		func(s *entityv1.TicketSale) bool { return s.GetSeriesId().GetValue() == seriesID })
	for _, sale := range discovered {
		start, _, err := pb.SaleTimeFromProto(sale.GetSaleStartTime())
		require.NoError(t, err)
		require.NoError(t, announce.AnnounceDiscoveredSale(context.Background(), storyDiscoveredData(sale, start)))
	}
	d.deliverRequested(t)
}

// discoveryFlow is an inlineFlow that runs the discoveries it starts, one after
// the other.
type discoveryFlow struct {
	inlineFlow
	discover usecase.TicketSaleDiscoveryUseCase
}

func (f discoveryFlow) Start(ctx context.Context, _, _ string, input any, _ ...usecase.StartOption) error {
	_, err := f.discover.RunDiscover(ctx, f, input.(usecase.TicketSaleDiscovery))
	return err
}

func newStoryDiscovery(db *rdb.Database, searcher entity.TicketSaleSearcher, d *storyDeps) (usecase.TicketSaleDiscoveryUseCase, usecase.TicketSaleAnnouncementUseCase) {
	discover := usecase.NewTicketSaleDiscoveryUseCase(
		rdb.NewConcertRepository(db, testAnnouncer), rdb.NewArtistRepository(db, testAnnouncer), rdb.NewTicketSaleRepository(db, testAnnouncer),
		rdb.NewTicketSaleSearchRepository(db), rdb.NewTicketJourneyRepository(db, testAnnouncer),
		searcher, nil, time.Now, d.logger)
	announce := usecase.NewTicketSaleAnnouncementUseCase(
		rdb.NewUserRepository(db, testAnnouncer), rdb.NewTicketJourneyRepository(db, testAnnouncer), rdb.NewTicketSaleRepository(db, testAnnouncer), d.wf, d.logger)
	return discover, announce
}

// @spec stories/hear-about-a-new-ticket-sale "Lottery opened before the daily run"
func TestStory_LotteryOpenedBeforeTheDailyRun(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	d := newStoryDeps(t, db)

	tour := seedStoryTour(t, db, "story-open", "22223333-4444-5555-6666-777788889900", "星降る晩餐会")
	fan := storyFan(t, db, "openfan", "ja", "Asia/Tokyo")
	storyJourney(t, db, fan, tour.eventID, entity.TicketJourneyStatusTracking)

	// The lottery opened three hours ago and closes in three days.
	end := storyAtJST(time.Now().AddDate(0, 0, 3), 23, 59)
	searcher := &storySearcher{sales: []*entity.DiscoveredTicketSale{{SeriesWide: true,
		TimeZone: "Asia/Tokyo", SeriesID: tour.seriesID, Name: "先行抽選",
		Method:        entity.TicketSaleMethodLottery,
		SaleStartTime: time.Now().Add(-3 * time.Hour).Truncate(time.Minute),
		SaleEndTime:   end,
	}}}
	discover, announce := newStoryDiscovery(db, searcher, d)

	mark := announcementMark(t, db)
	n, err := discover.DiscoverForArtist(ctx, &entity.Artist{ID: tour.artistID, Name: "story-open"})
	require.NoError(t, err)
	require.Equal(t, 1, n)
	d.announceSince(t, db, announce, mark, tour.seriesID)

	pushes := d.push.to(fan)
	require.Len(t, pushes, 1)
	assert.Equal(t, "チケット抽選受付中!! 締切は"+storyJapaneseTime(end)+"\n星降る晩餐会", pushes[0].Body)
}

// @spec stories/hear-about-a-new-ticket-sale "Tracking at noon"
func TestStory_TrackingStartsDiscoveryAtOnce(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	d := newStoryDeps(t, db)

	tour := seedStoryTour(t, db, "story-noon", "33334444-5555-6666-7777-888899990011", "星降る晩餐会")
	fan := storyFan(t, db, "noonfan", "ja", "Asia/Tokyo")

	end := storyAtJST(time.Now().AddDate(0, 0, 7), 23, 59)
	searcher := &storySearcher{sales: []*entity.DiscoveredTicketSale{{SeriesWide: true,
		TimeZone: "Asia/Tokyo", SeriesID: tour.seriesID, Name: "先行抽選",
		Method:        entity.TicketSaleMethodLottery,
		SaleStartTime: time.Now().Add(-time.Hour).Truncate(time.Minute),
		SaleEndTime:   end,
	}}}
	discover, announce := newStoryDiscovery(db, searcher, d)

	// The fan sets Tracking; the receiver of the announced status change runs
	// RunDiscoverOnTracking with the journey.
	mark := announcementMark(t, db)
	journey := &entity.TicketJourney{UserID: fan, EventID: tour.eventID, Status: entity.TicketJourneyStatusTracking, StatusSetBy: entity.TicketJourneySetByFan}
	require.NoError(t, rdb.NewTicketJourneyRepository(db, testAnnouncer).Upsert(ctx, journey))
	require.NoError(t, discover.RunDiscoverOnTracking(ctx, discoveryFlow{discover: discover}, "status-change-1", journey))
	assert.Equal(t, [][]string{{tour.seriesID}}, searcher.searched, "the tour is searched at once, not at the daily run")
	d.announceSince(t, db, announce, mark, tour.seriesID)

	pushes := d.push.to(fan)
	require.Len(t, pushes, 1)
	assert.Equal(t, "チケット抽選受付中!! 締切は"+storyJapaneseTime(end)+"\n星降る晩餐会", pushes[0].Body)

	// Tracking the same tour again the same day searches nothing: it was
	// searched within the last 10 days.
	require.NoError(t, discover.RunDiscoverOnTracking(ctx, discoveryFlow{discover: discover}, "status-change-2", journey))
	assert.Len(t, searcher.searched, 1)
}

// @spec stories/hear-about-a-new-ticket-sale "Presale for two dates does not reach a fan tracking another date"
// @spec stories/hear-about-a-new-ticket-sale "Series-wide sale reaches the whole tour"
func TestStory_AnnouncementFollowsTheNamedEvents(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	d := newStoryDeps(t, db)

	tour := seedStoryTour(t, db, "story-dates", "44445555-6666-7777-8888-999900001122", "星降る晩餐会")
	venueID := seedVenue(t, db, "story-venue-dates")
	kanagawa := seedEventForSeries(t, db, tour.seriesID, venueID, tour.artistID, storyDay(80))
	fukuoka := seedEventForSeries(t, db, tour.seriesID, venueID, tour.artistID, storyDay(85))
	miyagiFan := storyFan(t, db, "miyagi", "ja", "Asia/Tokyo")
	kanagawaFan := storyFan(t, db, "kanagawa", "ja", "Asia/Tokyo")
	fukuokaFan := storyFan(t, db, "fukuoka", "ja", "Asia/Tokyo")
	storyJourney(t, db, miyagiFan, tour.eventID, entity.TicketJourneyStatusTracking)
	storyJourney(t, db, kanagawaFan, kanagawa, entity.TicketJourneyStatusTracking)
	storyJourney(t, db, fukuokaFan, fukuoka, entity.TicketJourneyStatusTracking)

	sale := func(name string, method entity.TicketSaleMethod, startDays int, events ...string) *entity.DiscoveredTicketSale {
		return &entity.DiscoveredTicketSale{
			TimeZone: "Asia/Tokyo", SeriesID: tour.seriesID, Name: name, Method: method, EventIDs: events, SeriesWide: len(events) == 0,
			SaleStartTime: storyAtJST(time.Now().AddDate(0, 0, startDays), 19, 0),
			SaleEndTime:   storyAtJST(time.Now().AddDate(0, 0, startDays+10), 23, 59),
		}
	}
	searcher := &storySearcher{sales: []*entity.DiscoveredTicketSale{
		sale("宮城と神奈川の先行", entity.TicketSaleMethodLottery, 3, tour.eventID, kanagawa),
		sale("全公演の一般発売", entity.TicketSaleMethodFirstCome, 4),
	}}
	discover, announce := newStoryDiscovery(db, searcher, d)

	mark := announcementMark(t, db)
	n, err := discover.DiscoverForArtist(ctx, &entity.Artist{ID: tour.artistID, Name: "story-dates"})
	require.NoError(t, err)
	require.Equal(t, 2, n)
	d.announceSince(t, db, announce, mark, tour.seriesID)

	assert.Len(t, d.push.to(miyagiFan), 2, "the presale for two dates and the sale for every date")
	assert.Len(t, d.push.to(kanagawaFan), 2)
	fukuokaPushes := d.push.to(fukuokaFan)
	require.Len(t, fukuokaPushes, 1, "only the series-wide sale reaches the fan tracking another date")
	assert.Contains(t, fukuokaPushes[0].Body, "先着")
}
