package usecase

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/entity"
)

// TicketJourneyUseCase defines the interface for ticket journey business logic.
type TicketJourneyUseCase interface {
	// SetStatus records the status the fan set for the event, set by the fan.
	// After Applied, Unpaid or Paid it raises the fan's hype level for the
	// concert's artist to match the concert (see [raiseHypeToMatch]); a failed
	// raise does not fail SetStatus.
	//
	// # Possible errors:
	//
	//   - The upsert's failure, unchanged.
	SetStatus(ctx context.Context, userID, eventID string, status entity.TicketJourneyStatus) error

	// InferTracking starts tracking an event whose concert the fan added to
	// their calendar: it records Tracking, set by inference, only when the fan
	// has no journey for the event, and reports whether it did. It never
	// raises a hype level.
	//
	// # Possible errors:
	//
	//   - FailedPrecondition: the event or the fan does not exist.
	//   - The guarded upsert's other failures, unchanged.
	InferTracking(ctx context.Context, userID, eventID string) (bool, error)

	// Delete removes a ticket journey for the authenticated user and event.
	// Idempotent — deleting a non-existent journey succeeds silently.
	//
	// # Possible errors:
	//
	//   - Internal: unexpected failure.
	Delete(ctx context.Context, userID, eventID string) error

	// List retrieves all ticket journeys for the authenticated user.
	//
	// # Possible errors:
	//
	//   - Internal: query failure.
	List(ctx context.Context, userID string) ([]*entity.TicketJourney, error)

	// MarkPaid sets the fan's ticket journey for the event to Paid, set by the
	// platform, for a paid Order, from a checkout or a won lottery, replacing
	// whatever status the fan set, and then raises the fan's hype level to
	// match the concert. Running it again for the same Order leaves the
	// journey Paid. A failed raise does not fail MarkPaid.
	//
	// # Possible errors:
	//
	//   - The upsert's failure, unchanged; the announcement is redelivered.
	MarkPaid(ctx context.Context, paid entity.OrderPaidData) error

	// MarkApplied sets the fan's ticket journey for the event to Applied, set
	// by the platform, for each lottery entry announced as entered
	// (LotteryEntry.Entered, LOTTERY_ENTRY.entered), unless the entry is no longer
	// Entered or the journey is not replaceable by it (Unpaid or Paid). When it
	// recorded Applied, it raises the fan's hype level to match the concert. A
	// failed raise does not fail MarkApplied.
	//
	// # Possible errors:
	//
	//   - The entry read's or the guarded upsert's failure, unchanged; the
	//     announcement is redelivered.
	MarkApplied(ctx context.Context, entered entity.LotteryEntryEnteredData) error

	// MarkLost sets the fan's ticket journey for the event to Lost, set by the
	// platform, for each lottery entry announced as lost (LotteryEntry.Lost,
	// LOTTERY_ENTRY.lost). It records nothing when the entry was lost because
	// the concert was cancelled, when another entry of the fan for the event is
	// Entered or Won, because that entry's result decides the journey, or when
	// the journey is not replaceable by it (Unpaid, Paid or Lost). A checkout
	// or a resale entry does not hold the record back. It never raises a hype
	// level. Nothing stores that an entry's loss was applied: each run decides
	// from the fan's entries and journey as they are then. Running it again for
	// the same entry therefore changes nothing while both are as the first run
	// left them, but a redelivery can record Lost after the fan set Tracking or
	// Applied or removed the journey, or after the other open entry that held
	// the record back ended because the concert was cancelled.
	//
	// # Possible errors:
	//
	//   - A read's or the guarded upsert's failure, unchanged; the
	//     announcement is redelivered.
	MarkLost(ctx context.Context, lost *entity.LotteryEntry) error
}

// ticketJourneyUseCase implements the TicketJourneyUseCase interface.
type ticketJourneyUseCase struct {
	repo     entity.TicketJourneyRepository
	users    entity.UserRepository
	concerts entity.ConcertRepository
	follows  entity.FollowRepository
	entries  entity.LotteryEntryRepository
	orders   entity.OrderRepository
	stocks   entity.TicketStockRepository
	// transactor keeps a failed raise of the hype level from ending the
	// transaction the journey is recorded in.
	transactor Transactor
	logger     *logging.Logger
}

// Compile-time interface compliance check.
var _ TicketJourneyUseCase = (*ticketJourneyUseCase)(nil)

// NewTicketJourneyUseCase creates a new ticket journey use case.
func NewTicketJourneyUseCase(
	repo entity.TicketJourneyRepository,
	users entity.UserRepository,
	concerts entity.ConcertRepository,
	follows entity.FollowRepository,
	entries entity.LotteryEntryRepository,
	orders entity.OrderRepository,
	stocks entity.TicketStockRepository,
	transactor Transactor,
	logger *logging.Logger,
) TicketJourneyUseCase {
	return &ticketJourneyUseCase{
		repo:       repo,
		users:      users,
		concerts:   concerts,
		follows:    follows,
		entries:    entries,
		orders:     orders,
		stocks:     stocks,
		transactor: transactor,
		logger:     logger,
	}
}

// SetStatus records the status through TicketJourney.Upsert, which announces a
// created journey or a changed status (TICKET_JOURNEY.status_changed)
// together with the change, and then raises the hype level.
func (uc *ticketJourneyUseCase) SetStatus(ctx context.Context, userID, eventID string, status entity.TicketJourneyStatus) error {
	err := uc.repo.Upsert(ctx, &entity.TicketJourney{
		UserID:      userID,
		EventID:     eventID,
		Status:      status,
		StatusSetBy: entity.TicketJourneySetByFan,
	})
	if err != nil {
		return err
	}
	uc.raiseHypeToMatch(ctx, userID, eventID, status)
	return nil
}

// InferTracking implements [TicketJourneyUseCase].
func (uc *ticketJourneyUseCase) InferTracking(ctx context.Context, userID, eventID string) (bool, error) {
	return uc.repo.UpsertIfReplaceable(ctx, &entity.TicketJourney{
		UserID:      userID,
		EventID:     eventID,
		Status:      entity.TicketJourneyStatusTracking,
		StatusSetBy: entity.TicketJourneySetByInference,
	})
}

// Delete removes a ticket journey.
func (uc *ticketJourneyUseCase) Delete(ctx context.Context, userID, eventID string) error {
	return uc.repo.Delete(ctx, userID, eventID)
}

// List retrieves all ticket journeys for a user.
func (uc *ticketJourneyUseCase) List(ctx context.Context, userID string) ([]*entity.TicketJourney, error) {
	return uc.repo.ListByUser(ctx, userID)
}

// MarkPaid implements [TicketJourneyUseCase].
func (uc *ticketJourneyUseCase) MarkPaid(ctx context.Context, paid entity.OrderPaidData) error {
	err := uc.repo.Upsert(ctx, &entity.TicketJourney{
		UserID:      paid.UserID,
		EventID:     paid.EventID,
		Status:      entity.TicketJourneyStatusPaid,
		StatusSetBy: entity.TicketJourneySetByPlatform,
	})
	if err != nil {
		return err
	}
	uc.raiseHypeToMatch(ctx, paid.UserID, paid.EventID, entity.TicketJourneyStatusPaid)
	return nil
}

// MarkApplied implements [TicketJourneyUseCase]. It reads the entry first, so
// an announcement the forwarder delivered after the draw records nothing.
func (uc *ticketJourneyUseCase) MarkApplied(ctx context.Context, entered entity.LotteryEntryEnteredData) error {
	entry, err := uc.entries.Get(ctx, entered.LotteryEntryID)
	if err != nil {
		return err
	}
	if entry.State != entity.LotteryEntryStateEntered {
		uc.logger.Info(ctx, "lottery entry no longer entered; journey left as it is",
			slog.String("lottery_entry_id", string(entered.LotteryEntryID)))
		return nil
	}
	stored, err := uc.repo.UpsertIfReplaceable(ctx, &entity.TicketJourney{
		UserID:      entered.UserID,
		EventID:     entered.EventID,
		Status:      entity.TicketJourneyStatusApplied,
		StatusSetBy: entity.TicketJourneySetByPlatform,
	})
	if err != nil {
		return err
	}
	if stored {
		uc.raiseHypeToMatch(ctx, entered.UserID, entered.EventID, entity.TicketJourneyStatusApplied)
	}
	return nil
}

// MarkLost implements [TicketJourneyUseCase]. The announcement carries the
// entry without its Order, so the fan and the event are read from the Order
// and its TicketStock. Lost is final, so the entry itself is not read again.
func (uc *ticketJourneyUseCase) MarkLost(ctx context.Context, lost *entity.LotteryEntry) error {
	if lost.LostReason == entity.LotteryEntryLostReasonConcertCancelled {
		return nil
	}
	order, err := uc.orders.Get(ctx, lost.OrderID)
	if err != nil {
		return err
	}
	stock, err := uc.stocks.Get(ctx, order.TicketStockID, time.Now())
	if err != nil {
		return err
	}
	open, err := uc.hasOtherOpenEntry(ctx, order.UserID, lost.ID, stock.EventID)
	if err != nil {
		return err
	}
	if open {
		uc.logger.Info(ctx, "another lottery entry for the event is still open; journey left as it is",
			slog.String("lottery_entry_id", string(lost.ID)))
		return nil
	}
	_, err = uc.repo.UpsertIfReplaceable(ctx, &entity.TicketJourney{
		UserID:      string(order.UserID),
		EventID:     stock.EventID,
		Status:      entity.TicketJourneyStatusLost,
		StatusSetBy: entity.TicketJourneySetByPlatform,
	})
	return err
}

// hasOtherOpenEntry reports whether the user has a lottery entry for the event,
// other than except, that is Entered or Won.
func (uc *ticketJourneyUseCase) hasOtherOpenEntry(ctx context.Context, userID entity.UserID, except entity.LotteryEntryID, eventID string) (bool, error) {
	entries, err := uc.entries.ListByUser(ctx, userID)
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if e.ID == except || (e.State != entity.LotteryEntryStateEntered && e.State != entity.LotteryEntryStateWon) {
			continue
		}
		stock, err := uc.stocks.Get(ctx, e.Order.TicketStockID, time.Now())
		if err != nil {
			return false, err
		}
		if stock.EventID == eventID {
			return true, nil
		}
	}
	return false, nil
}

// raiseHypeToMatch raises the fan's hype level for the artist of the event's
// concert when entity.HypeRaiseFor asks for a raise. It reads nothing when the
// status raises no hype or the fan has no home. The journey write has already
// succeeded and is what the caller asked for, so a failure is logged and
// swallowed, and undone apart from that write ([Transactor.Attempt]).
func (uc *ticketJourneyUseCase) raiseHypeToMatch(ctx context.Context, userID, eventID string, status entity.TicketJourneyStatus) {
	if !status.RaisesHype() {
		return
	}
	err := uc.transactor.Attempt(ctx, func(ctx context.Context) error {
		return uc.raiseHype(ctx, userID, eventID, status)
	})
	if err != nil {
		uc.logger.Warn(ctx, "hype raise failed",
			slog.String("user_id", userID), slog.String("event_id", eventID), slog.Any("error", err))
	}
}

func (uc *ticketJourneyUseCase) raiseHype(ctx context.Context, userID, eventID string, status entity.TicketJourneyStatus) error {
	user, err := uc.users.Get(ctx, userID)
	if err != nil {
		return fmt.Errorf("read the user: %w", err)
	}
	if user.Home == nil {
		return nil
	}
	concerts, err := uc.concerts.ListByIDs(ctx, []string{eventID})
	if err != nil {
		return fmt.Errorf("read the concert: %w", err)
	}
	if len(concerts) == 0 {
		return nil
	}
	followed, err := uc.follows.ListByUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("read the follows: %w", err)
	}
	follow, target, ok := entity.HypeRaiseFor(status, user.Home, concerts[0], followed)
	if !ok {
		return nil
	}
	raised, err := uc.follows.RaiseHype(ctx, userID, follow.ArtistID, target)
	if err != nil {
		return err
	}
	if raised {
		uc.logger.Info(ctx, "hype raised to match a concert",
			slog.String("user_id", userID), slog.String("event_id", eventID),
			slog.String("artist_id", follow.ArtistID), slog.String("hype", string(target)))
	}
	return nil
}
