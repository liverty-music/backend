package entity_test

import (
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
)

func TestNotificationSubject_Validate(t *testing.T) {
	t.Parallel()

	sale := "sale-1"
	event := "event-1"
	order := entity.NotificationSubject{OrderID: "order-1"}

	t.Run("reminder without a stage", func(t *testing.T) {
		// @spec components/entity/notification "Reminder without a stage"
		t.Parallel()

		err := entity.NotificationSubject{TicketSaleID: sale, EventID: event}.Validate(entity.NotificationTypeSalesReminder)

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("new concerts subject", func(t *testing.T) {
		// @spec components/entity/notification "New concerts subject"
		t.Parallel()

		err := entity.NotificationSubject{ArtistID: "artist-1", EventIDs: []string{"e-1", "e-2"}}.Validate(entity.NotificationTypeNewConcerts)

		assert.NoError(t, err)
	})

	t.Run("each type accepts the records it is about", func(t *testing.T) {
		t.Parallel()

		for typ, subject := range map[entity.NotificationType]entity.NotificationSubject{
			entity.NotificationTypeTicketSaleAnnouncement: {TicketSaleID: sale, EventID: event},
			entity.NotificationTypeSalesReminder:          {TicketSaleID: sale, EventID: event, Stage: entity.ReminderStageApplyOpen},
			entity.NotificationTypeLotteryWin:             order,
			entity.NotificationTypeResaleWin:              order,
			entity.NotificationTypeLotteryLoss:            {LotteryEntryID: "entry-1"},
			entity.NotificationTypeResaleEntryLapsed:      {ResaleEntryID: "entry-1"},
			entity.NotificationTypeResaleEntryLost:        {ResaleEntryID: "entry-1"},
			entity.NotificationTypeConcertCancelled:       order,
			entity.NotificationTypeOrderRefunded:          order,
		} {
			assert.NoError(t, subject.Validate(typ), string(typ))
		}
	})

	t.Run("each type names exactly the records it is about", func(t *testing.T) {
		// @spec components/entity/notification "Subject of each type"
		t.Parallel()

		events := []string{"e-1", "e-2"}
		stage := entity.ReminderStageApplyOpen
		// One row of the spec table for each type.
		table := map[entity.NotificationType]entity.NotificationSubject{
			entity.NotificationTypeNewConcerts:            {ArtistID: "artist-1", EventIDs: events},
			entity.NotificationTypeTicketSaleAnnouncement: {TicketSaleID: sale, EventID: event},
			entity.NotificationTypeSalesReminder:          {TicketSaleID: sale, EventID: event, Stage: stage},
			entity.NotificationTypeLotteryWin:             order,
			entity.NotificationTypeResaleWin:              order,
			entity.NotificationTypeLotteryLoss:            {LotteryEntryID: "entry-1"},
			entity.NotificationTypeResaleEntryLapsed:      {ResaleEntryID: "entry-1"},
			entity.NotificationTypeResaleEntryLost:        {ResaleEntryID: "entry-1"},
			entity.NotificationTypeConcertCancelled:       order,
			entity.NotificationTypeOrderRefunded:          order,
		}
		// toggle drops a record the subject names and adds one it does not.
		toggle := map[string]func(*entity.NotificationSubject){
			"artist":        func(s *entity.NotificationSubject) { s.ArtistID = flip(s.ArtistID, "artist-1") },
			"event":         func(s *entity.NotificationSubject) { s.EventID = flip(s.EventID, event) },
			"ticket sale":   func(s *entity.NotificationSubject) { s.TicketSaleID = flip(s.TicketSaleID, sale) },
			"order":         func(s *entity.NotificationSubject) { s.OrderID = flip(s.OrderID, "order-1") },
			"lottery entry": func(s *entity.NotificationSubject) { s.LotteryEntryID = flip(s.LotteryEntryID, "entry-1") },
			"resale entry":  func(s *entity.NotificationSubject) { s.ResaleEntryID = flip(s.ResaleEntryID, "entry-1") },
			"concerts": func(s *entity.NotificationSubject) {
				if s.EventIDs == nil {
					s.EventIDs = events
				} else {
					s.EventIDs = nil
				}
			},
			"stage": func(s *entity.NotificationSubject) {
				if s.Stage == 0 {
					s.Stage = stage
				} else {
					s.Stage = 0
				}
			},
		}

		for typ, subject := range table {
			assert.NoError(t, subject.Validate(typ), string(typ))
			for record, change := range toggle {
				changed := subject
				change(&changed)
				assert.ErrorIs(t, changed.Validate(typ), apperr.ErrInvalidArgument, "%s with the %s changed", typ, record)
			}
		}
	})

	t.Run("a record the type is not about is invalid", func(t *testing.T) {
		t.Parallel()

		err := entity.NotificationSubject{OrderID: "order-1", ArtistID: "artist-1"}.Validate(entity.NotificationTypeLotteryWin)

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("an undefined stage is invalid", func(t *testing.T) {
		t.Parallel()

		err := entity.NotificationSubject{TicketSaleID: sale, EventID: event, Stage: 4}.Validate(entity.NotificationTypeSalesReminder)

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("an unknown type is invalid", func(t *testing.T) {
		t.Parallel()

		assert.ErrorIs(t, order.Validate("order_confirmation"), apperr.ErrInvalidArgument)
	})
}

// flip returns value when id is empty, and empty otherwise.
func flip(id, value string) string {
	if id == "" {
		return value
	}
	return ""
}
