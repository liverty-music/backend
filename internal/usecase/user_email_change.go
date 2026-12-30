package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
)

// WorkflowNotifyEmailChange is the registered name of
// UserUseCase.RunNotifyEmailChange.
const WorkflowNotifyEmailChange = "notify-email-change"

// WorkflowApplyEmailChange is the registered name of
// UserUseCase.RunApplyEmailChange.
const WorkflowApplyEmailChange = "apply-email-change"

// Step names of RunApplyEmailChange.
const (
	identityEmailStep = "set identity email"
	customerEmailStep = "set customer email"
)

// EmailChangeNotice is the input of the notify-email-change workflow: a change
// of a User's email, requested or done, to tell the old address about.
type EmailChangeNotice struct {
	// UserID is the User whose email changes.
	UserID string `json:"user_id"`
	// OldEmail is the address to tell.
	OldEmail string `json:"old_email"`
	// Change is whether it was requested or done.
	Change entity.EmailChange `json:"change"`
	// ChangeTime is when it was requested or done.
	ChangeTime time.Time `json:"change_time"`
}

// EmailChangePorts are what the workflows about a change of a User's email
// need.
type EmailChangePorts struct {
	// Notices tells the old address.
	Notices entity.EmailChangeNoticeSender
	// Identities gives the User's identity the new email.
	Identities entity.IdentityEmailSetter
	// Plans reads the User's FollowPlan.
	Plans entity.FollowPlanRepository
	// Customers gives the payment provider's customer record the new email.
	Customers FollowPlanCustomerEmailSetter
}

// FollowPlanCustomerEmailSetter is the one FollowPlan subscription behavior a
// change of a User's email needs (FollowPlan.SetCustomerEmail);
// entity.FollowPlanSubscriptions satisfies it.
type FollowPlanCustomerEmailSetter interface {
	SetCustomerEmail(ctx context.Context, providerCustomerID, email string) error
}

// StartNotifyEmailChange implements [UserUseCase].
func (uc *userUseCase) StartNotifyEmailChange(ctx context.Context, announcementID string, notice EmailChangeNotice) error {
	if err := uc.workflows.Start(ctx, WorkflowNotifyEmailChange,
		requestWorkflowID(WorkflowNotifyEmailChange, announcementID), notice, WithTimeout(messageTimeout)); err != nil {
		return apperr.Wrap(err, codes.Unavailable, "start the email change notice", slog.String("user_id", notice.UserID))
	}
	return nil
}

// RunNotifyEmailChange implements [UserUseCase].
func (uc *userUseCase) RunNotifyEmailChange(ctx context.Context, f Flow, in EmailChangeNotice) (struct{}, error) {
	attrs := []slog.Attr{slog.String("user_id", in.UserID), slog.String("change", string(in.Change))}
	if !in.Change.IsValid() {
		return struct{}{}, apperr.New(codes.InvalidArgument, "unknown change of an email", attrs...)
	}
	if uc.emailChanges.Notices == nil {
		return struct{}{}, apperr.New(codes.Internal, "email change notices are not configured", attrs...)
	}
	kind := entity.EmailKindEmailChangeRequested
	if in.Change == entity.EmailChangeDone {
		kind = entity.EmailKindEmailChangeDone
	}
	err := uc.sendUserEmail(ctx, f, userEmail{
		kind: kind, userID: in.UserID,
		gone: "email change not told: the user no longer exists",
		send: func(ctx context.Context, emailID string, user *entity.User) (string, error) {
			return uc.emailChanges.Notices.SendEmailChangeNotice(ctx, emailID, user, in.OldEmail, in.Change, in.ChangeTime)
		},
	})
	if err != nil {
		return struct{}{}, fmt.Errorf("tell the old address of user %q: %w", in.UserID, err)
	}
	return struct{}{}, nil
}

// StartApplyEmailChange implements [UserUseCase].
func (uc *userUseCase) StartApplyEmailChange(ctx context.Context, announcementID, userID string) error {
	// Runs for one User do not overlap, so an earlier one cannot write an
	// older email after a later one.
	if err := uc.workflows.Start(ctx, WorkflowApplyEmailChange,
		requestWorkflowID(WorkflowApplyEmailChange, announcementID), UserRequest{UserID: userID},
		InOrderOf(userID), WithTimeout(messageTimeout)); err != nil {
		return apperr.Wrap(err, codes.Unavailable, "start applying the email change", slog.String("user_id", userID))
	}
	return nil
}

// identityOutcome is what the identity step of RunApplyEmailChange records.
type identityOutcome string

const (
	identitySet identityOutcome = "set"
	// identityGone: the User or the identity no longer exists.
	identityGone identityOutcome = "gone"
	// identityNameTaken: an identity without a User has the sign-in name.
	identityNameTaken identityOutcome = "name_taken"
)

// RunApplyEmailChange implements [UserUseCase].
func (uc *userUseCase) RunApplyEmailChange(ctx context.Context, f Flow, in UserRequest) (struct{}, error) {
	attrs := slog.String("user_id", in.UserID)
	if uc.emailChanges.Identities == nil || uc.emailChanges.Plans == nil || uc.emailChanges.Customers == nil {
		return struct{}{}, apperr.New(codes.Internal, "applying email changes is not configured", attrs)
	}
	// Each step reads the User's current email, so a repeated or late run
	// leaves the latest one in place.
	outcome, err := Step(ctx, f, identityEmailStep, func(ctx context.Context) (identityOutcome, error) {
		return uc.setIdentityEmail(ctx, in.UserID)
	})
	if err != nil || outcome == identityGone {
		return struct{}{}, err
	}
	if _, err := Step(ctx, f, customerEmailStep, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, uc.setCustomerEmail(ctx, in.UserID)
	}); err != nil {
		return struct{}{}, err
	}
	if outcome == identityNameTaken {
		return struct{}{}, apperr.New(codes.AlreadyExists, "another identity has the sign-in name: the fan signs in with the old one until it is freed", attrs)
	}
	return struct{}{}, nil
}

func (uc *userUseCase) setIdentityEmail(ctx context.Context, userID string) (identityOutcome, error) {
	user, err := uc.userRepo.Get(ctx, userID)
	if errors.Is(err, apperr.ErrNotFound) {
		return identityGone, nil
	}
	if err != nil {
		return "", err
	}
	err = uc.emailChanges.Identities.SetIdentityEmail(ctx, user.ProviderUserID, user.Email)
	switch {
	case errors.Is(err, apperr.ErrNotFound):
		uc.logger.Info(ctx, "email not applied: the identity no longer exists", slog.String("user_id", userID))
		return identityGone, nil
	case errors.Is(err, apperr.ErrAlreadyExists):
		return identityNameTaken, nil
	case err != nil:
		return "", err
	}
	return identitySet, nil
}

// customerEmailTimeout is how long setCustomerEmail waits for the payment
// provider under the User's lock, retries of the client included. It is the
// time a call of an API server has, so the lock is held no longer than by
// [FollowPlanUseCase] Subscribe, and shorter than the time after which
// PostgreSQL ends an idle transaction.
const customerEmailTimeout = 30 * time.Second

// setCustomerEmail gives the User's current email to the customer record of
// their FollowPlan, when they have one. The User's lock keeps a concurrent
// change from being overwritten with the email read before it.
//
// The call to the payment provider has a limit, because the lock is held until
// it ends: past it the step fails and the engine tries it again.
func (uc *userUseCase) setCustomerEmail(ctx context.Context, userID string) error {
	var locked bool
	err := uc.transactor.LockUser(ctx, entity.UserID(userID), func(ctx context.Context) error {
		locked = true
		user, err := uc.userRepo.Get(ctx, userID)
		if err != nil {
			return err
		}
		plan, err := uc.emailChanges.Plans.GetByUserID(ctx, userID)
		if errors.Is(err, apperr.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if plan.ProviderCustomerID == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(ctx, customerEmailTimeout)
		defer cancel()
		return uc.emailChanges.Customers.SetCustomerEmail(ctx, *plan.ProviderCustomerID, user.Email)
	})
	if !locked && errors.Is(err, apperr.ErrNotFound) {
		// The User was removed since the identity step. A NotFound of the
		// payment provider is not this: it is reported.
		return nil
	}
	return err
}
