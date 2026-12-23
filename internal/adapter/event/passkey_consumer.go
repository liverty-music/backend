package event

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-logging/logging"
)

// PasskeyConsumer handles the Passkeys Passkey.Create announces as added
// (PASSKEY.added) and Passkey.Delete as removed (PASSKEY.removed):
// it starts the change email of each, in a workflow named after the
// announcement id. A returned error makes the router retry, and after the
// retry limit the message goes to the poison queue.
type PasskeyConsumer struct {
	userUC usecase.UserUseCase
	logger *logging.Logger
}

// NewPasskeyConsumer creates a new PasskeyConsumer.
func NewPasskeyConsumer(userUC usecase.UserUseCase, logger *logging.Logger) *PasskeyConsumer {
	return &PasskeyConsumer{userUC: userUC, logger: logger}
}

// HandlePasskeyAdded starts the added email of a PASSKEY.added
// announcement, with the Passkey's name and its create time as the time of
// the change.
func (h *PasskeyConsumer) HandlePasskeyAdded(ctx context.Context, a entity.Announcement) error {
	return h.handle(ctx, a, entity.PasskeyChangeAdded, entity.SubjectPasskeyAdded)
}

// HandlePasskeyRemoved starts the removed email of a PASSKEY.removed
// announcement, with the time the removal was announced as the time of the
// change.
func (h *PasskeyConsumer) HandlePasskeyRemoved(ctx context.Context, a entity.Announcement) error {
	return h.handle(ctx, a, entity.PasskeyChangeRemoved, entity.SubjectPasskeyRemoved)
}

func (h *PasskeyConsumer) handle(ctx context.Context, a entity.Announcement, kind entity.PasskeyChangeKind, subject string) error {
	notice, err := parsePasskeyAnnouncement(a, kind)
	if err != nil {
		h.logger.Error(ctx, "failed to parse "+subject+" announcement", err)
		return fmt.Errorf("parse %s announcement: %w", subject, err)
	}
	h.logger.Info(ctx, "starting the passkey change email",
		slog.String("user_id", notice.UserID), slog.String("kind", string(kind)))
	if err := h.userUC.StartNotifyPasskeyChange(ctx, a.ID, notice); err != nil {
		return fmt.Errorf("start the passkey change email of user %s: %w", notice.UserID, err)
	}
	return nil
}

// parsePasskeyAnnouncement reads the Passkey of an announcement as the change
// to email.
func parsePasskeyAnnouncement(a entity.Announcement, kind entity.PasskeyChangeKind) (usecase.PasskeyChangeNotice, error) {
	var passkey entityv1.Passkey
	if err := parsePayload(a, &passkey); err != nil {
		return usecase.PasskeyChangeNotice{}, err
	}
	userID := passkey.GetUserId().GetValue()
	if userID == "" {
		return usecase.PasskeyChangeNotice{}, errors.New("the Passkey names no User")
	}
	change := entity.PasskeyChange{Kind: kind}
	switch kind {
	case entity.PasskeyChangeAdded:
		change.Name = passkey.GetName().GetValue()
		change.ChangeTime = passkey.GetCreateTime().AsTime()
	case entity.PasskeyChangeRemoved:
		if a.Time.IsZero() {
			return usecase.PasskeyChangeNotice{}, errors.New("the announcement has no time")
		}
		change.ChangeTime = a.Time
	}
	return usecase.PasskeyChangeNotice{UserID: userID, Change: change}, nil
}
