package usecase

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-logging/logging"
)

const (
	// quietStartHour is the start of the quiet window (22:00 local).
	quietStartHour = 22
	// quietEndHour is the end of the quiet window (08:00 local).
	quietEndHour = 8
	// preQuietAlertHour is one hour before quietStartHour (21:00 local). A
	// first-come APPLY_OPEN reminder that would land inside quiet hours fires
	// here, the evening before the window, so it still arrives before the sale
	// opens.
	preQuietAlertHour = quietStartHour - 1
)

// TicketSaleReminderUseCase scans the ticket sales, discovered and the
// Organizer's, for milestones that became due in the current scan window and
// starts a deliver-reminder workflow for each (user, sale, stage) not yet
// recorded in the sent-log.
type TicketSaleReminderUseCase interface {
	// ScanDueReminders runs one scan pass. It lists the sales with a pending
	// milestone, resolves each sale's tracking fans, applies quiet hours, checks
	// the sent-log, and publishes due reminders. Returns the number of events
	// published.
	ScanDueReminders(ctx context.Context) (int, error)
}

type ticketSaleReminderUseCase struct {
	ticketSaleRepo entity.TicketSaleRepository
	reminderRepo   entity.TicketSaleReminderRepository
	journeyRepo    entity.TicketJourneyRepository
	userRepo       entity.UserRepository
	workflows      Workflows
	// lookahead is the forward horizon passed to ListWithPendingMilestones.
	lookahead time.Duration
	// lookbackMargin is the grace period passed to ListWithPendingMilestones.
	lookbackMargin time.Duration
	clock          Clock
	logger         *logging.Logger
}

// Compile-time interface compliance check.
var _ TicketSaleReminderUseCase = (*ticketSaleReminderUseCase)(nil)

// reminderScanLookbackMargin is the default grace period. Include sales whose
// latest milestone fired up to 2 hours ago so a milestone that occurred just
// before this scan run is not silently dropped.
const reminderScanLookbackMargin = 2 * time.Hour

// NewTicketSaleReminderUseCase wires the reminder scan use case.
func NewTicketSaleReminderUseCase(
	ticketSaleRepo entity.TicketSaleRepository,
	reminderRepo entity.TicketSaleReminderRepository,
	journeyRepo entity.TicketJourneyRepository,
	userRepo entity.UserRepository,
	workflows Workflows,
	lookahead time.Duration,
	clock Clock,
	logger *logging.Logger,
) TicketSaleReminderUseCase {
	return &ticketSaleReminderUseCase{
		ticketSaleRepo: ticketSaleRepo,
		reminderRepo:   reminderRepo,
		journeyRepo:    journeyRepo,
		userRepo:       userRepo,
		workflows:      workflows,
		lookahead:      lookahead,
		lookbackMargin: reminderScanLookbackMargin,
		clock:          clock,
		logger:         logger,
	}
}

// ScanDueReminders implements [TicketSaleReminderUseCase].
func (uc *ticketSaleReminderUseCase) ScanDueReminders(ctx context.Context) (int, error) {
	now := uc.clock().UTC()
	uc.logger.Info(ctx, "ticket_sale_reminder: starting scan", slog.String("now", now.Format(time.RFC3339)))

	sales, err := uc.ticketSaleRepo.ListWithPendingMilestones(ctx, now, uc.lookahead, uc.lookbackMargin)
	if err != nil {
		return 0, fmt.Errorf("ticket_sale_reminder: list sales: %w", err)
	}
	uc.logger.Info(ctx, "ticket_sale_reminder: sales in window", slog.Int("count", len(sales)))

	var totalPublished int
	for _, sale := range sales {
		if ctx.Err() != nil {
			break
		}
		n, err := uc.processSale(ctx, sale, now)
		if err != nil && ctx.Err() != nil {
			// Asked to stop: not a failure; the next run reads the sale again.
			break
		}
		if err != nil {
			uc.logger.Error(ctx, "ticket_sale_reminder: error processing sale", err,
				slog.String("ticket_sale_id", string(sale.ID)),
			)
			continue
		}
		totalPublished += n
	}

	uc.logger.Info(ctx, "ticket_sale_reminder: scan complete",
		slog.Int("sales_processed", len(sales)),
		slog.Int("reminders_published", totalPublished),
	)
	return totalPublished, nil
}

// reminderStages are the stages of every sale.
var reminderStages = []entity.ReminderStage{
	entity.ReminderStageApplyOpen,
	entity.ReminderStageApplyClose24H,
}

// listTrackers lists the fans to remind of a sale, each with the event the
// reminder links them to: the fans tracking an event the sale names, because
// it may cover only some events of the tour, for a series-wide sale every fan
// tracking an event of its series, and nobody for a sale that is for no event.
func (uc *ticketSaleReminderUseCase) listTrackers(ctx context.Context, sale *entity.TicketSale) ([]*entity.SeriesTracker, error) {
	audience := sale.ReminderAudience()
	if audience.IsEmpty() {
		return nil, nil
	}
	if audience.SeriesID != "" {
		return uc.journeyRepo.ListUserIDsTrackingSeries(ctx, audience.SeriesID)
	}
	return uc.journeyRepo.ListUserIDsTrackingEvents(ctx, audience.EventIDs)
}

// processSale evaluates all reminder stages for one sale and returns the
// number of reminder events published.
func (uc *ticketSaleReminderUseCase) processSale(ctx context.Context, sale *entity.TicketSale, now time.Time) (int, error) {
	trackers, err := uc.listTrackers(ctx, sale)
	if err != nil {
		return 0, fmt.Errorf("ticket_sale_reminder: list audience: %w", err)
	}
	return uc.remindAudience(ctx, sale, reminderStages, trackers, now), nil
}

// remindAudience requests the due reminders of the stages for each fan of
// one audience of the sale and returns the number of reminder events
// published.
func (uc *ticketSaleReminderUseCase) remindAudience(
	ctx context.Context,
	sale *entity.TicketSale,
	stages []entity.ReminderStage,
	trackers []*entity.SeriesTracker,
	now time.Time,
) int {
	attrs := []slog.Attr{
		slog.String("ticket_sale_id", string(sale.ID)),
		slog.String("series_id", sale.SeriesID),
	}
	if len(trackers) == 0 {
		return 0
	}

	recipients := uc.hydrateRecipients(ctx, trackers, attrs)
	if len(recipients) == 0 {
		return 0
	}

	// Batch already-sent check: one query per audience instead of per
	// (user,stage).
	onlyUserIDs := make([]string, len(recipients))
	for i, r := range recipients {
		onlyUserIDs[i] = r.user.ID
	}
	sentSet, err := uc.reminderRepo.ListSentStages(ctx, sale.ID, onlyUserIDs)
	if ctx.Err() != nil {
		return 0
	}
	if err != nil {
		uc.logger.Error(ctx, "ticket_sale_reminder: ListSentStages failed", err, attrs...)
		// Non-fatal: fall back to publishing (consumer will guard with AlreadySent).
		sentSet = make(map[string]map[entity.ReminderStage]bool)
	}

	var published int
	for _, stage := range stages {
		for _, r := range recipients {
			if ctx.Err() != nil {
				return published
			}
			user := r.user

			// Consult the batched sent set.
			if sentSet[user.ID][stage] {
				continue
			}

			expiry, due := reminderDue(stage, sale, user, now)
			if !due {
				continue
			}

			if !uc.startReminder(ctx, sale, user, stage, r.linkEventID, expiry, attrs) {
				continue
			}
			// RecordSent is intentionally NOT called here: the delivery use
			// case is the sole writer of the sent-log, after a confirmed
			// delivery. The ListSentStages check above is a best-effort
			// de-dup optimization.
			published++
		}
	}
	return published
}

// startReminder starts the delivery of the stage's reminder to user, which
// ends by the expiry of the stage, and reports whether it started.
func (uc *ticketSaleReminderUseCase) startReminder(ctx context.Context, sale *entity.TicketSale, user *entity.User, stage entity.ReminderStage, linkEventID string, expiry time.Time, attrs []slog.Attr) bool {
	data := entity.TicketSaleReminderDueData{
		UserID:       user.ID,
		TicketSaleID: string(sale.ID),
		Stage:        int16(stage),
		LinkEventID:  linkEventID,
		ExpireTime:   expiry,
	}
	if err := uc.workflows.Start(ctx, WorkflowDeliverReminder, reminderWorkflowID(data), data, WithDeadline(expiry)); err != nil {
		if ctx.Err() != nil {
			return false
		}
		uc.logger.Error(ctx, "ticket_sale_reminder: start failed", err,
			append(attrs, slog.String("user_id", user.ID), slog.Int("stage", int(stage)))...)
		return false
	}
	return true
}

// reminderRecipient is a fan who tracks the sale's series, hydrated for the
// time zone and language of the reminder, with the event the reminder links to.
type reminderRecipient struct {
	user        *entity.User
	linkEventID string
}

// hydrateRecipients reads the user of each tracker; a user that cannot be read
// is logged and skipped.
// TODO(perf): batch user hydration when UserRepository gains ListByIDs.
func (uc *ticketSaleReminderUseCase) hydrateRecipients(ctx context.Context, trackers []*entity.SeriesTracker, attrs []slog.Attr) []reminderRecipient {
	recipients := make([]reminderRecipient, 0, len(trackers))
	for _, tr := range trackers {
		u, err := uc.userRepo.Get(ctx, tr.UserID)
		if err != nil {
			uc.logger.Warn(ctx, "ticket_sale_reminder: failed to hydrate user; skipping",
				append(attrs, slog.String("user_id", tr.UserID), slog.String("error", err.Error()))...)
			continue
		}
		recipients = append(recipients, reminderRecipient{user: u, linkEventID: tr.EventID})
	}
	return recipients
}

// reminderDue returns the expiry of the stage and reports whether the stage's reminder is due for the user at now:
// the stage applies to the sale (method, known milestone, the first-sight
// guard), its fire time has come in the user's time zone, and its moment has
// not passed (the sale opened or the application window closed), so a stale
// reminder is never sent.
func reminderDue(stage entity.ReminderStage, sale *entity.TicketSale, user *entity.User, now time.Time) (expiry time.Time, due bool) {
	fire, expiry, ok := scheduledFireTime(stage, sale, userTimezone(user))
	return expiry, ok && !now.Before(fire) && now.Before(expiry)
}

// scheduledFireTime returns the absolute instant at which stage should fire
// for this sale in the user's timezone, with quiet hours applied, plus the
// expiry instant at or after which the stage must no longer be sent.
//
// ok=false means the stage does not apply (see [entity.ReminderStage.Anchor])
// or, for a discovered sale, its anchor was already past when the sale was
// first stored (the first-sight guard). An Organizer's sale has no such
// guard: a sale created after it opened still gets APPLY_OPEN.
//
// Per stage and method:
//
//   - APPLY_OPEN, FirstCome: anchor = start - 30m; expiry = start. In quiet
//     hours it fires earlier, at 21:00 on the local date the quiet window
//     started (the same day when the anchor is at or after 22:00, the
//     previous day when it is before 08:00), so it still arrives before the
//     sale opens.
//   - APPLY_OPEN, Lottery: anchor = start; expiry = end.
//   - APPLY_CLOSE_24H, Lottery: anchor = end - 24h; expiry = end. The next
//     08:00 after an anchor in quiet hours is always before the end, because
//     the anchor is 24 hours before it.
//
// Every stage other than the first-come APPLY_OPEN that falls in the quiet
// window (22:00–08:00 in tz) fires at the next 08:00.
func scheduledFireTime(stage entity.ReminderStage, sale *entity.TicketSale, tz *time.Location) (fire time.Time, expiry time.Time, ok bool) {
	base, ok := stage.Anchor(sale)
	if !ok {
		return time.Time{}, time.Time{}, false
	}
	firstComeOpen := false

	switch stage {
	case entity.ReminderStageApplyOpen:
		if sale.Method == entity.TicketSaleMethodFirstCome {
			expiry = sale.SaleStartTime
			firstComeOpen = true
		} else {
			expiry = sale.SaleEndTime
		}
	case entity.ReminderStageApplyClose24H:
		expiry = sale.SaleEndTime
	}

	// First-sight guard: a discovered sale whose anchor was already in the
	// past when it was first stored does not fire retroactively.
	if sale.FindTime != nil && base.Before(*sale.FindTime) {
		return time.Time{}, time.Time{}, false
	}

	local := base.In(tz)
	if local.Hour() < quietStartHour && local.Hour() >= quietEndHour {
		return base, expiry, true
	}

	if firstComeOpen {
		// 21:00 on the local date the quiet window containing base started.
		day := local
		if local.Hour() < quietEndHour {
			day = base.AddDate(0, 0, -1).In(tz)
		}
		return time.Date(day.Year(), day.Month(), day.Day(), preQuietAlertHour, 0, 0, 0, tz), expiry, true
	}

	// The next 08:00 in tz strictly after base. DST-safe: anchors via
	// time.Date after AddDate so the hour is re-confirmed.
	morning := time.Date(local.Year(), local.Month(), local.Day(), quietEndHour, 0, 0, 0, tz)
	if !morning.After(base) {
		next := morning.AddDate(0, 0, 1).In(tz)
		morning = time.Date(next.Year(), next.Month(), next.Day(), quietEndHour, 0, 0, 0, tz)
	}
	return morning, expiry, true
}

// userTimezone returns the user's time zone, falling back to Asia/Tokyo when
// it is unset or not recognised.
func userTimezone(u *entity.User) *time.Location {
	return entity.TimeZoneOf(u.TimeZone)
}
