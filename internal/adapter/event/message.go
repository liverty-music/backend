package event

import (
	"context"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/liverty-music/backend/internal/entity"
)

// FromMessage adapts a receiver to the event consumers, which still deliver the
// announcements recorded in the outbox by the previous release. It goes with
// them (OpenSpec change deliver-events-through-dbos, task 7.1).
func FromMessage(handle func(context.Context, entity.Announcement) error) message.NoPublishHandlerFunc {
	return func(msg *message.Message) error { return handle(msg.Context(), announcementOf(msg)) }
}

// announcementOf reads the announcement msg carries: its CloudEvents attributes
// and its payload. A missing or unreadable ce_time leaves the time zero.
func announcementOf(msg *message.Message) entity.Announcement {
	a := entity.Announcement{
		ID:      msg.Metadata.Get("ce_id"),
		Subject: msg.Metadata.Get("ce_type"),
		About:   msg.Metadata.Get("ce_subject"),
		Payload: msg.Payload,
	}
	if a.ID == "" {
		a.ID = msg.UUID
	}
	if at, err := time.Parse(time.RFC3339Nano, msg.Metadata.Get("ce_time")); err == nil {
		a.Time = at
	}
	return a
}
