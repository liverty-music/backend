package usecase

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/entity"
)

// WorkflowSendEmailVerification is the registered name of
// EmailVerificationUseCase.RunSend.
const WorkflowSendEmailVerification = "send-email-verification"

// emailVerificationReadStep is the step of RunSend that reads what decides
// which email it sends.
const emailVerificationReadStep = "read email verification"

// The windows of [EmailVerificationLimits].
const (
	createVerificationWindow        = 10 * time.Minute
	createVerificationDayWindow     = 24 * time.Hour
	createVerificationAddressWindow = time.Hour
)

// EmailVerificationLimits is how many verification emails may be asked for, so
// a signed-in caller cannot use the service to flood an address with email.
// Each running process counts for itself. A process that does not call Create
// passes the zero value.
type EmailVerificationLimits struct {
	// PerUser is how many calls one User may make in any 10 minutes.
	PerUser int
	// PerUserDay is how many calls one User may make in any 24 hours.
	PerUserDay int
	// PerAddress is how many calls may name one address, letter case ignored,
	// in any 60 minutes, whoever asks.
	PerAddress int
}

// EmailVerificationSend is the input of the send-email-verification workflow.
type EmailVerificationSend struct {
	// EmailVerificationID is the EmailVerification to email.
	EmailVerificationID string `json:"email_verification_id"`
}

// EmailVerificationUseCase confirms the email address of the signed-in caller:
// their own, or one they want to change to.
type EmailVerificationUseCase interface {
	// Create stores a new EmailVerification of the User and starts its email.
	// Without an address it uses the address of the User's EmailVerification,
	// usable or not, and the User's email when there is none. A change from a
	// verified address also starts the notice to that address, once for each
	// new address. Whether another User has the address changes nothing in the
	// answer: the email tells the owner of the address instead.
	//
	// # Possible errors
	//
	//   - NotFound: the User does not exist.
	//   - InvalidArgument: the address is longer than 165 characters.
	//   - FailedPrecondition: the address is the User's email, letter case
	//     ignored, and already verified; nothing is stored.
	//   - ResourceExhausted: the User's call beyond [EmailVerificationLimits]
	//     of the User (a 4th within 10 minutes, an 11th within 24 hours), or
	//     one beyond the limit of the address (a 4th within 60 minutes);
	//     nothing is stored or started. The limits of the User are checked
	//     first, and a call they refuse counts for none of the limits.
	//   - Unavailable: the work cannot be stored or started; the User's earlier
	//     EmailVerification stays.
	Create(ctx context.Context, userID string, address *string) (*entity.EmailVerification, error)

	// Get returns the User's EmailVerification while its code still works.
	//
	// # Possible errors
	//
	//   - NotFound: there is none, it is 1 hour old or 5 codes were tried.
	//   - Unavailable: the database cannot be reached.
	Get(ctx context.Context, userID string) (*entity.EmailVerification, error)

	// Confirm counts an attempt, compares the code with the User's own
	// EmailVerification and, when they are equal, makes its address the User's
	// verified email and returns the User. A failure leaves the User
	// unchanged.
	//
	// # Possible errors
	//
	//   - InvalidArgument: the code is wrong.
	//   - FailedPrecondition: the User has no usable EmailVerification.
	//   - ResourceExhausted: 5 codes were already tried.
	//   - AlreadyExists: another User has the address.
	//   - Unavailable: the database cannot be reached.
	Confirm(ctx context.Context, userID, code string) (*entity.User, error)

	// RunSend is the send-email-verification workflow: it emails the code of
	// the EmailVerification or, when another User has the address, the
	// explanation without a code. It finishes without sending once the
	// EmailVerification stopped working.
	RunSend(ctx context.Context, f Flow, in EmailVerificationSend) (struct{}, error)
}

type emailVerificationUseCase struct {
	users         entity.UserRepository
	verifications entity.EmailVerificationRepository
	codeKey       entity.EmailVerificationCodeKey
	mailer        entity.EmailVerificationMailer
	emails        *EmailUseCase
	workflows     Workflows
	transactor    Transactor
	clock         func() time.Time
	// userLimiter and userDayLimiter count the calls of each User,
	// addressLimiter those that name each address.
	userLimiter    *slidingWindowLimiter
	userDayLimiter *slidingWindowLimiter
	addressLimiter *slidingWindowLimiter
	logger         *logging.Logger
}

var _ EmailVerificationUseCase = (*emailVerificationUseCase)(nil)

// NewEmailVerificationUseCase creates the EmailVerificationUseCase. codeKey is
// read by Confirm, mailer and emails by RunSend: a process that only runs one
// passes nil for the others.
func NewEmailVerificationUseCase(
	users entity.UserRepository,
	verifications entity.EmailVerificationRepository,
	codeKey entity.EmailVerificationCodeKey,
	mailer entity.EmailVerificationMailer,
	emails *EmailUseCase,
	workflows Workflows,
	transactor Transactor,
	clock func() time.Time,
	limits EmailVerificationLimits,
	logger *logging.Logger,
) EmailVerificationUseCase {
	return &emailVerificationUseCase{
		users:          users,
		verifications:  verifications,
		codeKey:        codeKey,
		mailer:         mailer,
		emails:         emails,
		workflows:      workflows,
		transactor:     transactor,
		clock:          clock,
		userLimiter:    newSlidingWindowLimiter(limits.PerUser, createVerificationWindow, clock),
		userDayLimiter: newSlidingWindowLimiter(limits.PerUserDay, createVerificationDayWindow, clock),
		addressLimiter: newSlidingWindowLimiter(limits.PerAddress, createVerificationAddressWindow, clock),
		logger:         logger,
	}
}

// Create implements [EmailVerificationUseCase].
func (uc *emailVerificationUseCase) Create(ctx context.Context, userID string, address *string) (*entity.EmailVerification, error) {
	attrs := []slog.Attr{slog.String("user_id", userID)}
	if userID == "" {
		return nil, apperr.New(codes.InvalidArgument, "user ID cannot be empty")
	}
	if !allowEach(userID, uc.userLimiter, uc.userDayLimiter) {
		return nil, apperr.New(codes.ResourceExhausted, "too many verification codes were asked for", attrs...)
	}

	var created *entity.EmailVerification
	// The record and the work it needs are stored together: the workflows are
	// started on the transaction that holds the User's lock.
	err := uc.transactor.LockUser(ctx, entity.UserID(userID), func(ctx context.Context) error {
		v, err := uc.createLocked(ctx, userID, address)
		created = v
		return err
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// createLocked stores the User's new EmailVerification and starts its email
// and, for a change of a verified address, the notice to the old one. It runs
// inside the transaction that holds the User's lock.
func (uc *emailVerificationUseCase) createLocked(ctx context.Context, userID string, address *string) (*entity.EmailVerification, error) {
	attrs := []slog.Attr{slog.String("user_id", userID)}
	user, err := uc.users.Get(ctx, userID)
	if err != nil {
		return nil, err
	}
	previous, err := uc.verifications.GetByUserID(ctx, userID)
	if errors.Is(err, apperr.ErrNotFound) {
		previous = nil
	} else if err != nil {
		return nil, err
	}
	email := user.Email
	switch {
	case address != nil:
		email = *address
	case previous != nil:
		email = previous.Email
	}
	if strings.EqualFold(email, user.Email) && user.EmailVerified {
		return nil, apperr.New(codes.FailedPrecondition, "the email is already verified", attrs...)
	}
	// Last, after the limits of the User: a User whose limit is used up cannot
	// use up the limit of an address.
	if !uc.addressLimiter.allow(strings.ToLower(email)) {
		return nil, apperr.New(codes.ResourceExhausted, "too many verification codes were asked for", attrs...)
	}
	v, err := uc.verifications.Create(ctx, userID, email)
	if err != nil {
		return nil, err
	}
	// Only a verified old address is warned: one that was never verified may be
	// a stranger's. Another code for the same address warns nobody again.
	warn := address != nil && v.IsChangeFrom(user.Email) && user.EmailVerified &&
		(previous == nil || !strings.EqualFold(previous.Email, email))
	if err := uc.startCreatedEmails(ctx, user, v, warn); err != nil {
		return nil, err
	}
	return v, nil
}

// startCreatedEmails starts the email of the code of v and, when warn, the
// notice of the requested change to the User's address.
func (uc *emailVerificationUseCase) startCreatedEmails(ctx context.Context, user *entity.User, v *entity.EmailVerification, warn bool) error {
	attrs := slog.String("user_id", user.ID)
	if err := uc.workflows.Start(ctx, WorkflowSendEmailVerification,
		requestWorkflowID(WorkflowSendEmailVerification, v.ID),
		EmailVerificationSend{EmailVerificationID: v.ID}, WithDeadline(v.ExpireTime())); err != nil {
		return apperr.Wrap(err, codes.Unavailable, "start the verification email", attrs)
	}
	if !warn {
		return nil
	}
	notice := EmailChangeNotice{UserID: user.ID, OldEmail: user.Email, Change: entity.EmailChangeRequested, ChangeTime: v.CreateTime}
	if err := uc.workflows.Start(ctx, WorkflowNotifyEmailChange,
		requestWorkflowID(WorkflowNotifyEmailChange, v.ID), notice, WithTimeout(messageTimeout)); err != nil {
		return apperr.Wrap(err, codes.Unavailable, "start the email change notice", attrs)
	}
	return nil
}

// Get implements [EmailVerificationUseCase].
func (uc *emailVerificationUseCase) Get(ctx context.Context, userID string) (*entity.EmailVerification, error) {
	v, err := uc.verifications.GetByUserID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !v.IsUsableAt(uc.clock()) || v.Attempts >= entity.MaxEmailVerificationAttempts {
		return nil, apperr.New(codes.NotFound, "no code works any more", slog.String("user_id", userID))
	}
	return v, nil
}

// Confirm implements [EmailVerificationUseCase].
func (uc *emailVerificationUseCase) Confirm(ctx context.Context, userID, code string) (*entity.User, error) {
	attrs := slog.String("user_id", userID)
	noneUsable := func() error {
		return apperr.New(codes.FailedPrecondition, "no code works any more, ask for a new one", attrs)
	}
	v, err := uc.verifications.CountAttempt(ctx, userID)
	if errors.Is(err, apperr.ErrNotFound) {
		return nil, noneUsable()
	}
	if err != nil {
		return nil, err
	}
	if !v.IsUsableAt(uc.clock()) {
		return nil, noneUsable()
	}
	if !v.MatchesCode(uc.codeKey, code) {
		return nil, apperr.New(codes.InvalidArgument, "the code is wrong", attrs)
	}
	user, err := uc.verifications.Confirm(ctx, v.ID)
	if errors.Is(err, apperr.ErrNotFound) {
		// Replaced since the attempt was counted.
		return nil, noneUsable()
	}
	if err != nil {
		return nil, err
	}
	return user, nil
}

// verificationMail is what RunSend records about the email it sends: never the
// code, which the send derives.
type verificationMail struct {
	// Send is false when the EmailVerification stopped working.
	Send bool `json:"send"`
	// EmailVerificationID is the EmailVerification.
	EmailVerificationID string `json:"email_verification_id,omitempty"`
	// UserID is its User.
	UserID string `json:"user_id,omitempty"`
	// Language is the User's preferred language.
	Language string `json:"language,omitempty"`
	// Taken is whether another User has the address.
	Taken bool `json:"taken,omitempty"`
}

// RunSend implements [EmailVerificationUseCase].
func (uc *emailVerificationUseCase) RunSend(ctx context.Context, f Flow, in EmailVerificationSend) (struct{}, error) {
	attrs := slog.String("email_verification_id", in.EmailVerificationID)
	if uc.mailer == nil || uc.emails == nil {
		return struct{}{}, apperr.New(codes.Internal, "verification emails are not configured", attrs)
	}
	mail, err := Step(ctx, f, emailVerificationReadStep, func(ctx context.Context) (verificationMail, error) {
		return uc.readVerificationMail(ctx, in.EmailVerificationID)
	})
	if err != nil || !mail.Send {
		return struct{}{}, err
	}

	kind := entity.EmailKindEmailVerificationCode
	send := uc.mailer.SendCode
	if mail.Taken {
		kind = entity.EmailKindEmailAddressTaken
		send = uc.mailer.SendAddressTakenEmail
	}
	_, err = SendEmail(ctx, f, uc.emails, EmailRequest[verificationMail]{
		Kind: kind,
		Prepare: func(context.Context) (verificationMail, bool, error) {
			return mail, true, nil
		},
		Send: func(ctx context.Context, emailID string, m verificationMail) (string, error) {
			return send(ctx, emailID, &entity.EmailVerification{ID: m.EmailVerificationID, UserID: m.UserID}, m.Language)
		},
	})
	if errors.Is(err, apperr.ErrFailedPrecondition) {
		uc.logger.Info(ctx, "verification email not sent: the code stopped working", attrs)
		return struct{}{}, nil
	}
	return struct{}{}, err
}

// readVerificationMail reads the EmailVerification, its User and whether
// another User has the address.
func (uc *emailVerificationUseCase) readVerificationMail(ctx context.Context, id string) (verificationMail, error) {
	v, err := uc.verifications.Get(ctx, id)
	if errors.Is(err, apperr.ErrNotFound) {
		return verificationMail{}, nil
	}
	if err != nil {
		return verificationMail{}, err
	}
	if !v.IsUsableAt(uc.clock()) {
		return verificationMail{}, nil
	}
	user, err := uc.users.Get(ctx, v.UserID)
	if errors.Is(err, apperr.ErrNotFound) {
		return verificationMail{}, nil
	}
	if err != nil {
		return verificationMail{}, err
	}
	mail := verificationMail{Send: true, EmailVerificationID: v.ID, UserID: v.UserID, Language: user.EmailLanguage()}
	owner, err := uc.users.GetByEmail(ctx, v.Email)
	switch {
	case errors.Is(err, apperr.ErrNotFound):
	case err != nil:
		return verificationMail{}, err
	default:
		mail.Taken = owner.ID != v.UserID
	}
	return mail, nil
}
