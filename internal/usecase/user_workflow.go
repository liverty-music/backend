package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
)

// WorkflowReissueEmailVerification is the registered name of
// UserUseCase.RunReissueEmailVerification.
const WorkflowReissueEmailVerification = "reissue-email-verification"

// WorkflowSendPasskeyRecoveryLink is the registered name of
// UserUseCase.RunSendPasskeyRecoveryLink.
const WorkflowSendPasskeyRecoveryLink = "send-passkey-recovery-link"

// WorkflowNotifyPasskeyChange is the registered name of
// UserUseCase.RunNotifyPasskeyChange.
const WorkflowNotifyPasskeyChange = "notify-passkey-change"

// PasskeyChangeNotice is the input of the notify-passkey-change workflow: the
// User of an announced Passkey and the change to email.
type PasskeyChangeNotice struct {
	// UserID is the User the Passkey belongs to.
	UserID string `json:"user_id"`
	// Change is the kind of change, the Passkey's name and the time of the
	// change.
	Change entity.PasskeyChange `json:"change"`
}

// UserRequest is the input of the user workflows: the User the request is
// for.
type UserRequest struct {
	// UserID is the User the request is for.
	UserID string `json:"user_id"`
}

// requestWorkflowID names a workflow after the request itself: requestID is
// new for every request (or the id of the announcement it runs for), so each
// request starts one run.
func requestWorkflowID(workflow, requestID string) string {
	return workflow + ":" + requestID
}

// RunReissueEmailVerification is the reissue-email-verification workflow: it
// sends a fresh verification code through [SendEmail].
func (uc *userUseCase) RunReissueEmailVerification(ctx context.Context, f Flow, in UserRequest) (struct{}, error) {
	if err := f.DeprecatePatch(ctx, sendThroughEmailPatch); err != nil {
		return struct{}{}, err
	}
	return struct{}{}, uc.reissueEmailVerification(ctx, f, in.UserID)
}

// RunSendPasskeyRecoveryLink is the send-passkey-recovery-link workflow: it
// sends the registration link through [SendEmail].
func (uc *userUseCase) RunSendPasskeyRecoveryLink(ctx context.Context, f Flow, in UserRequest) (struct{}, error) {
	if err := f.DeprecatePatch(ctx, sendThroughEmailPatch); err != nil {
		return struct{}{}, err
	}
	return struct{}{}, uc.sendPasskeyRecoveryLink(ctx, f, in.UserID)
}

// StartNotifyPasskeyChange implements [UserUseCase].
func (uc *userUseCase) StartNotifyPasskeyChange(ctx context.Context, announcementID string, notice PasskeyChangeNotice) error {
	if err := uc.workflows.Start(ctx, WorkflowNotifyPasskeyChange,
		requestWorkflowID(WorkflowNotifyPasskeyChange, announcementID), notice, WithTimeout(messageTimeout)); err != nil {
		return apperr.Wrap(err, codes.Unavailable, "start the passkey change email",
			slog.String("user_id", notice.UserID), slog.String("kind", string(notice.Change.Kind)))
	}
	return nil
}

// RunNotifyPasskeyChange implements [UserUseCase].
func (uc *userUseCase) RunNotifyPasskeyChange(ctx context.Context, f Flow, in PasskeyChangeNotice) (struct{}, error) {
	if err := f.DeprecatePatch(ctx, sendThroughEmailPatch); err != nil {
		return struct{}{}, err
	}
	return struct{}{}, uc.notifyPasskeyChange(ctx, f, in)
}

// WorkflowSendVerification is the registered name of
// UserUseCase.RunSendVerification.
const WorkflowSendVerification = "send-verification"

// sendVerificationAttempts is how many times RunSendVerification tries to
// send the verification email: the first try and 3 retries.
const sendVerificationAttempts = 4

// StartSendVerification implements [UserUseCase].
func (uc *userUseCase) StartSendVerification(ctx context.Context, announcementID, userID string) error {
	if err := uc.workflows.Start(ctx, WorkflowSendVerification,
		requestWorkflowID(WorkflowSendVerification, announcementID), UserRequest{UserID: userID}, WithTimeout(messageTimeout)); err != nil {
		return apperr.Wrap(err, codes.Unavailable, "start the verification email", slog.String("user_id", userID))
	}
	return nil
}

// RunSendVerification implements [UserUseCase]. A send that fails with
// Unavailable or DeadlineExceeded is tried again, a minute later at first, and
// given up after the last try; any other failure ends the run at once.
func (uc *userUseCase) RunSendVerification(ctx context.Context, f Flow, in UserRequest) (struct{}, error) {
	if err := f.DeprecatePatch(ctx, sendThroughEmailPatch); err != nil {
		return struct{}{}, err
	}
	return struct{}{}, uc.sendVerificationEmail(ctx, f, in.UserID)
}

// emailRecipient is what the create step of a User's email records: the
// fields of the User the senders read, never a code or a link, which the send
// behavior issues itself.
type emailRecipient struct {
	// UserID is the User.
	UserID string `json:"user_id"`
	// ProviderUserID is the User's identity at the identity provider.
	ProviderUserID string `json:"provider_user_id"`
	// Email is the User's email address.
	Email string `json:"email"`
	// EmailVerified is whether the User confirmed it.
	EmailVerified bool `json:"email_verified,omitempty"`
	// Language is the User's preferred language.
	Language string `json:"language,omitempty"`
}

// recipientOf keeps what the senders need of the User.
func recipientOf(u *entity.User) emailRecipient {
	return emailRecipient{UserID: u.ID, ProviderUserID: u.ProviderUserID, Email: u.Email, EmailVerified: u.EmailVerified, Language: u.PreferredLanguage}
}

// user returns the User as the senders read it.
func (r emailRecipient) user() *entity.User {
	return &entity.User{ID: r.UserID, ProviderUserID: r.ProviderUserID, Email: r.Email, EmailVerified: r.EmailVerified, PreferredLanguage: r.Language}
}

// userEmail is one email of an account workflow.
type userEmail struct {
	kind   entity.EmailKind
	userID string
	// gone is logged when the User no longer exists, and nothing is sent.
	gone string
	// maxTries limits the tries of the send step; zero means no limit.
	maxTries int
	// send is the send behavior of the kind.
	send func(ctx context.Context, emailID string, user *entity.User) (string, error)
}

// sendUserEmail sends the email of a User through [SendEmail]. A User that no
// longer exists is sent nothing.
func (uc *userUseCase) sendUserEmail(ctx context.Context, f Flow, e userEmail) error {
	if uc.passkeyMailers.Email == nil {
		return apperr.New(codes.Internal, "emails are not configured", slog.String("user_id", e.userID))
	}
	_, err := SendEmail(ctx, f, uc.passkeyMailers.Email, EmailRequest[emailRecipient]{
		Kind:     e.kind,
		MaxTries: e.maxTries,
		Prepare: func(ctx context.Context) (emailRecipient, bool, error) {
			user, err := uc.userRepo.Get(ctx, e.userID)
			if errors.Is(err, apperr.ErrNotFound) {
				uc.logger.Info(ctx, e.gone, slog.String("user_id", e.userID))
				return emailRecipient{}, false, nil
			}
			if err != nil {
				return emailRecipient{}, false, fmt.Errorf("get user %q for an email: %w", e.userID, err)
			}
			return recipientOf(user), true, nil
		},
		Send: func(ctx context.Context, emailID string, r emailRecipient) (string, error) {
			return e.send(ctx, emailID, r.user())
		},
	})
	return err
}

// sendVerificationEmail sends the verification email of the User userID. A
// User that no longer exists, an address already verified, or email
// verification that is not configured in this process finishes without
// sending. The send is tried at most sendVerificationAttempts times, and a
// send that fails after the last is reported for an admin.
func (uc *userUseCase) sendVerificationEmail(ctx context.Context, f Flow, userID string) error {
	attrs := slog.String("user_id", userID)
	if uc.emailVerifier == nil {
		uc.logger.Warn(ctx, "email verifier not configured, skipping verification", attrs)
		return nil
	}
	err := uc.sendUserEmail(ctx, f, userEmail{
		kind: entity.EmailKindUserVerification, userID: userID, maxTries: sendVerificationAttempts,
		gone: "user deleted since sign-up, skipping verification",
		send: uc.emailVerifier.SendVerification,
	})
	if errors.Is(err, apperr.ErrFailedPrecondition) {
		uc.logger.Info(ctx, "email already verified, skipping verification", attrs)
		return nil
	}
	if err != nil {
		return fmt.Errorf("send the verification email of user %q: %w", userID, err)
	}
	return nil
}

// reissueEmailVerification sends a fresh verification code for a resend
// request, as sendVerificationEmail does, until the workflow's deadline.
func (uc *userUseCase) reissueEmailVerification(ctx context.Context, f Flow, userID string) error {
	attrs := slog.String("user_id", userID)
	if uc.emailVerifier == nil {
		uc.logger.Warn(ctx, "email verifier not configured, skipping verification resend", attrs)
		return nil
	}
	err := uc.sendUserEmail(ctx, f, userEmail{
		kind: entity.EmailKindUserVerification, userID: userID,
		gone: "user deleted since the resend request, skipping verification resend",
		send: uc.emailVerifier.ResendVerification,
	})
	if errors.Is(err, apperr.ErrFailedPrecondition) {
		uc.logger.Info(ctx, "email already verified, skipping verification resend", attrs)
		return nil
	}
	return err
}

// sendPasskeyRecoveryLink sends the registration link of a recovery request.
// Nothing is sent to an identity that no longer exists or to a User whose email
// is not verified.
func (uc *userUseCase) sendPasskeyRecoveryLink(ctx context.Context, f Flow, userID string) error {
	attrs := slog.String("user_id", userID)
	if uc.passkeyMailers.RegistrationLinks == nil {
		return apperr.New(codes.Internal, "passkey registration links are not configured", attrs)
	}
	err := uc.sendUserEmail(ctx, f, userEmail{
		kind: entity.EmailKindPasskeyRegistrationLink, userID: userID,
		gone: "passkey recovery link not sent: the user no longer exists",
		send: uc.passkeyMailers.RegistrationLinks.SendPasskeyRegistrationLink,
	})
	switch {
	case errors.Is(err, apperr.ErrNotFound):
		uc.logger.Info(ctx, "passkey recovery link not sent: the identity no longer exists", attrs)
		return nil
	case errors.Is(err, apperr.ErrFailedPrecondition):
		uc.logger.Info(ctx, "passkey recovery link not sent: the email is not verified", attrs)
		return nil
	case err != nil:
		return fmt.Errorf("send passkey registration link to user %q: %w", userID, err)
	}
	return nil
}

// notifyPasskeyChange emails the User of the change of a Passkey. A User that
// no longer exists is sent nothing.
func (uc *userUseCase) notifyPasskeyChange(ctx context.Context, f Flow, in PasskeyChangeNotice) error {
	attrs := []slog.Attr{slog.String("user_id", in.UserID), slog.String("kind", string(in.Change.Kind))}
	if !in.Change.Kind.IsValid() {
		return apperr.New(codes.InvalidArgument, "unknown kind of passkey change", attrs...)
	}
	if uc.passkeyMailers.ChangeEmails == nil {
		return apperr.New(codes.Unavailable, "passkey change emails are not configured", attrs...)
	}
	err := uc.sendUserEmail(ctx, f, userEmail{
		kind: entity.EmailKindPasskeyChange, userID: in.UserID,
		gone: "passkey change not emailed: the user no longer exists",
		send: func(ctx context.Context, emailID string, user *entity.User) (string, error) {
			return uc.passkeyMailers.ChangeEmails.SendPasskeyChangeEmail(ctx, emailID, user, in.Change)
		},
	})
	if err != nil {
		return fmt.Errorf("send passkey change email to user %q: %w", in.UserID, err)
	}
	return nil
}
