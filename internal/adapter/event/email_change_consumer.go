package event

import (
	"context"
	"errors"
	"fmt"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-logging/logging"
)

// EmailChangeConsumer handles USER.email_changed announcements, which carry
// the User as it was before the change. It starts the workflow that gives the
// identity and the payment provider the new email
// (UserUseCase.StartApplyEmailChange) and, when the previous email was
// verified, the notice to it (UserUseCase.StartNotifyEmailChange), each named
// after the announcement id.
type EmailChangeConsumer struct {
	users  usecase.UserUseCase
	logger *logging.Logger
}

// NewEmailChangeConsumer creates a new EmailChangeConsumer.
func NewEmailChangeConsumer(users usecase.UserUseCase, logger *logging.Logger) *EmailChangeConsumer {
	return &EmailChangeConsumer{users: users, logger: logger}
}

// HandleApply starts applying the change of a USER.email_changed announcement.
func (h *EmailChangeConsumer) HandleApply(ctx context.Context, a entity.Announcement) error {
	before, err := h.parse(ctx, a)
	if err != nil {
		return err
	}
	userID := before.GetId().GetValue()
	if err := h.users.StartApplyEmailChange(ctx, a.ID, userID); err != nil {
		return fmt.Errorf("start applying the email change of user %s: %w", userID, err)
	}
	return nil
}

// HandleNotify starts the notice to the previous email of a
// USER.email_changed announcement. A previous email that was not verified may
// be a stranger's and gets nothing.
func (h *EmailChangeConsumer) HandleNotify(ctx context.Context, a entity.Announcement) error {
	before, err := h.parse(ctx, a)
	if err != nil {
		return err
	}
	if !before.GetEmailVerified() {
		return nil
	}
	userID := before.GetId().GetValue()
	notice := usecase.EmailChangeNotice{
		UserID:     userID,
		OldEmail:   before.GetEmail().GetValue(),
		Change:     entity.EmailChangeDone,
		ChangeTime: a.Time,
	}
	if err := h.users.StartNotifyEmailChange(ctx, a.ID, notice); err != nil {
		return fmt.Errorf("start the email change notice of user %s: %w", userID, err)
	}
	return nil
}

// parse reads the User of a USER.email_changed announcement.
func (h *EmailChangeConsumer) parse(ctx context.Context, a entity.Announcement) (*entityv1.User, error) {
	var user entityv1.User
	err := parsePayload(a, &user)
	if err == nil && (user.GetId().GetValue() == "" || user.GetEmail().GetValue() == "" || a.Time.IsZero()) {
		err = errors.New("the announcement needs the User's id, its previous email and a time")
	}
	if err != nil {
		h.logger.Error(ctx, "failed to parse "+entity.SubjectUserEmailChanged+" announcement", err)
		return nil, fmt.Errorf("parse %s announcement: %w", entity.SubjectUserEmailChanged, err)
	}
	return &user, nil
}
