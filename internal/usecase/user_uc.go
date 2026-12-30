// Package usecase contains business logic implementations for the application.
package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

// resendRateLimit and resendRateWindow bound how often a user may request a
// verification-email resend: at most resendRateLimit requests within any
// rolling resendRateWindow.
const (
	resendRateLimit  = 3
	resendRateWindow = 10 * time.Minute
)

// UserUseCase defines the interface for user-related business logic.
type UserUseCase interface {
	// Create registers a new user, or returns the existing user when the
	// caller's provider_user_id is already provisioned.
	//
	// Idempotent behavior: when the underlying repository reports a unique
	// violation and a user already exists for the supplied provider_user_id, the
	// existing entity is returned with no error and no UserCreated event is
	// published. The existing row's email, display name and home are NOT
	// overwritten — the duplicate call is a read, not an upsert.
	//
	// A unique violation on email by a different provider_user_id is NOT
	// idempotent and is surfaced as AlreadyExists.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If email or display name is invalid, or home is malformed.
	//  - AlreadyExists: If the email is already claimed by a different identity.
	//  - FailedPrecondition: If the account of this identity was removed.
	Create(ctx context.Context, params *entity.NewUser) (*entity.User, error)

	// Get retrieves a user by their unique ID.
	//
	// # Possible errors
	//
	//  - NotFound: If the user does not exist.
	Get(ctx context.Context, id string) (*entity.User, error)

	// GetByProviderUserID retrieves a user by identity provider ID (Zitadel sub claim).
	//
	// # Possible errors
	//
	//  - NotFound: If the user does not exist.
	GetByProviderUserID(ctx context.Context, providerUserID string) (*entity.User, error)

	// SetPreferredLanguage sets or changes the user's preferred display language.
	//
	// # Possible errors
	//
	//  - NotFound: If the user does not exist.
	SetPreferredLanguage(ctx context.Context, id, lang string) (*entity.User, error)

	// SetDisplayName sets or changes the user's display name, or removes it
	// when displayName is nil, and returns the updated user.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If the display name breaks the display name rule.
	//  - NotFound: If the user does not exist.
	SetDisplayName(ctx context.Context, id string, displayName *string) (*entity.User, error)

	// SetHome sets or changes the user's home area.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If the home value is malformed.
	//  - NotFound: If the user does not exist.
	SetHome(ctx context.Context, id string, home *entity.Home) (*entity.User, error)

	// Update changes the calling fan's own full name, phone number or both, the
	// 本人確認 (identity check) details shown on the face of their Tickets, and
	// returns the User. A nil value is not given and keeps the stored one; at
	// least one value must be given.
	//
	// # Possible errors
	//
	//  - InvalidArgument: no value is given, or a given value is empty or
	//    breaks the User's personal details rule; nothing changed.
	//  - NotFound: no user exists for providerUserID.
	Update(ctx context.Context, providerUserID string, fullName, phoneNumber *string) (*entity.User, error)

	// Delete permanently removes a fan user, at the fan's own request or an
	// admin's. It fails, removing nothing, while ListDeletionBlockers returns
	// any blocker. Otherwise it starts the delete-user workflow and waits 5
	// seconds for it. A removal still running then is a success, because it
	// goes on to its end on its own, and so is one that failed after removing
	// the User.
	//
	// # Possible errors
	//
	//  - NotFound: If the user does not exist.
	//  - FailedPrecondition: If the user has a deletion blocker.
	//  - Unavailable: If the removal could not be started, or the wait for it
	//    could not be read; a started removal goes on.
	//  - Any failure the removal ends with within the wait, with its own code.
	Delete(ctx context.Context, id string) error

	// RunDeleteUser is the delete-user workflow Delete starts: it ends at once,
	// with no refund, every subscription of the customer on the User's
	// FollowPlan (FollowPlan.EndSubscriptions; nothing when the User never
	// started paying), then removes the User (User.Delete) and then its
	// sign-in identity (User.DeleteIdentity),
	// and starts the forget-removed-identity workflow to run 90 seconds after
	// the identity is gone;
	// the User's Orders, Tickets, Checkouts, lottery entries and resale
	// listings are kept. The removal of the User runs under its deletion lock
	// (User.SerializeDeletion), counts a User already gone as removed and fails
	// while the User has a deletion blocker. A step that fails with Unavailable
	// is tried again.
	//
	// # Possible errors
	//
	//  - FailedPrecondition: the User has a deletion blocker.
	//  - Internal: identity removal or ending a follow plan is not configured.
	//  - Any other failure of the reads or the removals, with its own code.
	//  - The error of the workflow runtime (Canceled, Aborted).
	RunDeleteUser(ctx context.Context, f Flow, in UserDeletion) (struct{}, error)

	// RunForgetRemovedIdentity is the forget-removed-identity workflow that
	// RunDeleteUser starts 90 seconds after it removed the identity: it
	// removes the record that the identity belonged to a removed User
	// (User.ForgetRemovedIdentity). By then no token of the identity is
	// accepted, and no request it signed is still running. A step that fails
	// with Unavailable is tried again.
	//
	// # Possible errors
	//
	//  - Any failure of the removal, with its own code.
	//  - The error of the workflow runtime (Canceled, Aborted).
	RunForgetRemovedIdentity(ctx context.Context, f Flow, providerUserID string) (struct{}, error)

	// ListDeletionBlockers returns what currently stops the user from being
	// deleted: one blocker per kind the user has, in the order upcoming
	// ticket, listed resale (open, before its close time), pending lottery
	// entry, payment in progress (a Checkout being paid, or a Won entry with
	// no Order yet), or an empty slice. Delete applies the same rule.
	//
	// # Possible errors
	//
	//  - NotFound: If the user does not exist.
	//  - Any failure of the reads, with its own code.
	ListDeletionBlockers(ctx context.Context, id string) ([]entity.DeletionBlocker, error)

	// GetByEmail returns the user registered with the address, letter case
	// ignored.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If the address is empty.
	//  - NotFound: If no user has the address.
	GetByEmail(ctx context.Context, email string) (*entity.User, error)

	// ResolveCaller returns the caller's own User, identified by providerUserID
	// (the Zitadel subject claim). A request never names a User id, so a
	// per-user call always acts on the caller's own User.
	//
	// # Possible errors
	//
	//  - NotFound: no user exists for providerUserID.
	ResolveCaller(ctx context.Context, providerUserID string) (*entity.User, error)

	// ResendEmailVerification starts the reissue-email-verification workflow
	// for the caller identified by providerUserID (the Zitadel subject claim),
	// when the resend rate limit has not been exceeded. Each allowed request
	// starts one run; the fresh code is sent by RunReissueEmailVerification in
	// the workflow worker, so this process needs no identity-provider
	// credential. The call succeeds for an address that is already verified;
	// the run then sends nothing.
	//
	// The rate limit (3 resends per rolling 10-minute window) is tracked in
	// memory, scoped to this process. It is NOT shared across replicas, so
	// the effective limit is 3-per-replica and resets whenever the process
	// restarts. Make it shared (e.g. via Redis) if the limit must hold
	// cluster-wide.
	//
	// # Possible errors
	//
	//  - ResourceExhausted: the resend rate limit has been exceeded.
	//  - Unavailable: the workflow could not be started; the request still
	//    counts toward the limit.
	//  - NotFound: no user exists for providerUserID.
	ResendEmailVerification(ctx context.Context, providerUserID string) error

	// RequestPasskeyRecovery asks for a passkey registration link for the
	// User whose email is the given address, on behalf of a person who cannot
	// sign in. It succeeds in the same way whether or not the address belongs
	// to a User: after the per-address limit (at most 3 starts per 60
	// minutes, compared without regard to letter case; a further request
	// returns without starting anything) it returns at once, and the lookup
	// with User.GetByEmail and the start of the send-passkey-recovery-link
	// workflow for the User found run in the background, where failures are
	// logged. The per-client limit is applied before the call, by the server.
	RequestPasskeyRecovery(ctx context.Context, email string)

	// RecordLogin records the sign-in at the identity provider reported for
	// the identity providerUserID as its User's last login time
	// (User.RecordLogin), which keeps a later recorded time. When no User has
	// the identity, or the User was deleted after it was read, it succeeds
	// and records nothing.
	//
	// # Possible errors
	//
	//  - Any other failure of User.GetByProviderUserID or User.RecordLogin,
	//    unchanged.
	RecordLogin(ctx context.Context, providerUserID string, at time.Time) error

	// StartSendVerification starts the send-verification workflow for the
	// new User userID that the announcement announcementID announced, named
	// after it, so an announcement delivered twice sends one email.
	//
	// # Possible errors
	//
	//  - Unavailable: the workflow could not be started.
	StartSendVerification(ctx context.Context, announcementID, userID string) error

	// RunSendVerification is the send-verification workflow: it sends the
	// User's verification email (User.SendVerification), trying again a
	// minute after a failure, at most 4 times in all, and then gives up; the
	// User stays created. A User that no longer exists, an address already
	// verified or email verification that is not configured finishes without
	// sending.
	//
	// # Possible errors
	//
	//  - The error of a step or a wait as the workflow runtime returns it
	//    (Canceled, Aborted), so DBOS decides whether the run goes on.
	RunSendVerification(ctx context.Context, f Flow, in UserRequest) (struct{}, error)

	// StartNotifyPasskeyChange starts the notify-passkey-change workflow for
	// the Passkey announcement announcementID, named after it, so an
	// announcement delivered twice is emailed once.
	//
	// # Possible errors
	//
	//  - Unavailable: the workflow could not be started.
	StartNotifyPasskeyChange(ctx context.Context, announcementID string, notice PasskeyChangeNotice) error

	// RunNotifyPasskeyChange is the notify-passkey-change workflow: it sends
	// the email through [SendEmail]; a User that no longer exists is sent
	// nothing.
	//
	// # Possible errors
	//
	//  - InvalidArgument: the kind of change is unknown.
	//  - The error of the workflow runtime (Canceled, Aborted).
	RunNotifyPasskeyChange(ctx context.Context, f Flow, in PasskeyChangeNotice) (struct{}, error)

	// RunReissueEmailVerification is the reissue-email-verification workflow
	// ResendEmailVerification starts: it sends a fresh verification code
	// through [SendEmail]. A User that no longer exists, an address already
	// verified or email verification that is not configured finishes without
	// sending.
	//
	// # Possible errors
	//
	//  - The error of the workflow runtime (Canceled, Aborted).
	RunReissueEmailVerification(ctx context.Context, f Flow, in UserRequest) (struct{}, error)

	// StartNotifyEmailChange starts the notify-email-change workflow for a
	// done change of the announcement announcementID, named after it, so an
	// announcement delivered twice is emailed once.
	//
	// # Possible errors
	//
	//  - Unavailable: the workflow could not be started.
	StartNotifyEmailChange(ctx context.Context, announcementID string, notice EmailChangeNotice) error

	// RunNotifyEmailChange is the notify-email-change workflow: it tells the
	// old address of a change of the account's email through [SendEmail]; a
	// User that no longer exists is sent nothing.
	RunNotifyEmailChange(ctx context.Context, f Flow, in EmailChangeNotice) (struct{}, error)

	// StartApplyEmailChange starts the apply-email-change workflow for the
	// User.EmailChanged announcement announcementID, one at a time for each
	// User.
	//
	// # Possible errors
	//
	//  - Unavailable: the workflow could not be started.
	StartApplyEmailChange(ctx context.Context, announcementID, userID string) error

	// RunApplyEmailChange is the apply-email-change workflow: it gives the
	// User's current email to their identity, as its sign-in name, and then to
	// the payment provider's customer record of their FollowPlan. A User or
	// identity that no longer exists finishes it. A step that fails with
	// Unavailable is tried again until the workflow's deadline.
	//
	// # Possible errors
	//
	//  - AlreadyExists: an identity without a User has the sign-in name; the
	//    customer record has the new email all the same.
	//  - The error of the failed step.
	RunApplyEmailChange(ctx context.Context, f Flow, in UserRequest) (struct{}, error)

	// RunSendPasskeyRecoveryLink is the send-passkey-recovery-link workflow
	// RequestPasskeyRecovery starts: it sends the passkey registration link
	// through [SendEmail]. A User that no longer exists, an identity that no
	// longer exists and a User whose email is not verified are logged
	// and finish without sending.
	//
	// # Possible errors
	//
	//  - The error of the workflow runtime (Canceled, Aborted).
	RunSendPasskeyRecoveryLink(ctx context.Context, f Flow, in UserRequest) (struct{}, error)

	// VerifyEmail confirms the email address of the User userID with the code
	// from that User's verification email, for whoever holds the link: it
	// needs no sign-in. At most 5 attempts per User id in any 60 minutes are
	// accepted, counted before the User is read and whatever their outcome;
	// the per-client limit is applied before the call, by the server. An
	// unknown User and a wrong, expired or used code fail alike, so the
	// outcome never reveals whether a User exists.
	//
	// Like the resend limit, the per-User limit is held in memory per process.
	//
	// # Possible errors
	//
	//  - InvalidArgument: no User has the id, or the code is wrong, older
	//    than 1 hour or already used.
	//  - ResourceExhausted: the per-User limit is reached; nothing is read.
	//  - Unavailable: the identity provider cannot be reached, or email
	//    verification is not configured in this process.
	VerifyEmail(ctx context.Context, userID, code string) error
}

// PasskeyMailers are the senders of the passkey emails: the registration link
// of a recovery request and the passkey change email. Only the workflow worker
// sends them; elsewhere they are nil.
type PasskeyMailers struct {
	// RegistrationLinks sends the passkey registration link
	// (User.SendPasskeyRegistrationLink).
	RegistrationLinks entity.PasskeyRegistrationLinkSender
	// ChangeEmails sends the passkey change email
	// (User.SendPasskeyChangeEmail).
	ChangeEmails entity.PasskeyChangeEmailSender
	// Email sends the emails of the account workflows (verification, passkey
	// registration link and passkey change) through [SendEmail].
	Email *EmailUseCase
}

// passkeyRecoveryLimit and passkeyRecoveryWindow bound the passkey recovery
// links started for one address: at most passkeyRecoveryLimit within any
// passkeyRecoveryWindow.
const (
	passkeyRecoveryLimit  = 3
	passkeyRecoveryWindow = 60 * time.Minute
	// passkeyRecoveryTimeout bounds the background lookup and start.
	passkeyRecoveryTimeout = 30 * time.Second
)

// verifyEmailLimit and verifyEmailWindow bound the email verification
// attempts for one User id: at most verifyEmailLimit within any
// verifyEmailWindow.
const (
	verifyEmailLimit  = 5
	verifyEmailWindow = 60 * time.Minute
)

// FollowPlanEnding are the FollowPlan behaviors the removal of a User uses
// to end the fan's paid plan before the User is removed. The process that
// runs the delete-user workflow (the worker) needs both; elsewhere they may
// be empty.
type FollowPlanEnding struct {
	Plans         entity.FollowPlanRepository
	Subscriptions FollowPlanSubscriptionEnder
}

// FollowPlanSubscriptionEnder is the one FollowPlan subscription behavior the
// removal of a User needs (FollowPlan.EndSubscriptions);
// entity.FollowPlanSubscriptions satisfies it.
type FollowPlanSubscriptionEnder interface {
	// EndSubscriptions is [entity.FollowPlanSubscriptions.EndSubscriptions].
	EndSubscriptions(ctx context.Context, providerCustomerID string) error
}

// DeletionBlockerReads are the reads that tell whether a user can be deleted
// (UserUseCase.ListDeletionBlockers). The API processes that delete users and
// the workflow worker set them; elsewhere they are empty.
type DeletionBlockerReads struct {
	Tickets        entity.TicketRepository
	Events         entity.EventRepository
	ResaleListings entity.ResaleListingRepository
	LotteryEntries entity.LotteryEntryRepository
	ResaleEntries  entity.ResaleEntryRepository
	Checkouts      entity.CheckoutRepository
	Orders         entity.OrderRepository
	// Now is the clock (time.Now in production).
	Now Clock
}

// userUseCase implements the UserUseCase interface.
type userUseCase struct {
	followPlans     FollowPlanEnding
	userRepo        entity.UserRepository
	areas           entity.AreaRepository
	deletionReads   DeletionBlockerReads
	workflows       Workflows
	emailVerifier   entity.EmailVerifier
	emailCodes      entity.EmailCodeVerifier
	identityRemover entity.IdentityRemover
	passkeyMailers  PasskeyMailers
	emailChanges    EmailChangePorts
	transactor      Transactor
	clock           Clock
	logger          *logging.Logger

	// verifyEmailLimiter bounds the email verification attempts for one User
	// id.
	verifyEmailLimiter *slidingWindowLimiter

	// passkeyRecoveryLimiter bounds the recovery links started for one
	// address.
	passkeyRecoveryLimiter *slidingWindowLimiter
	// background runs the recovery lookup and start after
	// RequestPasskeyRecovery returns. Tests replace it to run the task
	// synchronously.
	background func(task func())

	// resendLimiter bounds the verification-email resends one identity
	// provider user may request.
	resendLimiter *slidingWindowLimiter
}

// Compile-time interface compliance check
var _ UserUseCase = (*userUseCase)(nil)

// NewUserUseCase creates a new user use case.
// It requires a user repository for data persistence, the Areas a Home is
// checked against, the reads that deletion
// checks for activity in progress, the workflows the resend and recovery
// requests start, an email verifier for triggering verification emails and an
// identity remover for the delete-user workflow (both set only in the
// workflow worker, and nil there without the identity service, e.g. local
// dev), the passkey email senders (empty outside the workflow worker), and a
// logger. emailCodes confirms addresses with emailed
// codes; it is nil outside the fan API.
func NewUserUseCase(
	userRepo entity.UserRepository,
	areas entity.AreaRepository,
	deletionReads DeletionBlockerReads,
	workflows Workflows,
	emailVerifier entity.EmailVerifier,
	emailCodes entity.EmailCodeVerifier,
	identityRemover entity.IdentityRemover,
	passkeyMailers PasskeyMailers,
	followPlans FollowPlanEnding,
	emailChanges EmailChangePorts,
	transactor Transactor,
	clock Clock,
	logger *logging.Logger,
) UserUseCase {
	return &userUseCase{
		followPlans:            followPlans,
		userRepo:               userRepo,
		areas:                  areas,
		deletionReads:          deletionReads,
		workflows:              workflows,
		emailVerifier:          emailVerifier,
		emailCodes:             emailCodes,
		identityRemover:        identityRemover,
		passkeyMailers:         passkeyMailers,
		emailChanges:           emailChanges,
		transactor:             transactor,
		clock:                  clock,
		logger:                 logger,
		passkeyRecoveryLimiter: newSlidingWindowLimiter(passkeyRecoveryLimit, passkeyRecoveryWindow, clock),
		verifyEmailLimiter:     newSlidingWindowLimiter(verifyEmailLimit, verifyEmailWindow, clock),
		background:             func(task func()) { go task() },
		resendLimiter:          newSlidingWindowLimiter(resendRateLimit, resendRateWindow, clock),
	}
}

// Create creates a new user, or returns the existing user on duplicate
// provider_user_id (idempotent).
func (uc *userUseCase) Create(ctx context.Context, params *entity.NewUser) (*entity.User, error) {
	if err := params.ValidateEmail(); err != nil {
		return nil, err
	}
	if err := entity.ValidateDisplayName(params.DisplayName); err != nil {
		return nil, err
	}
	if params.Home != nil {
		if err := uc.checkHome(ctx, params.Home); err != nil {
			return nil, err
		}
	}
	// preferred_language is required and MUST match the ISO 639-1 pattern;
	// otherwise a value like "EN" or "english" would round-trip into the
	// DB unchanged and the frontend's i18n.setLocale would silently
	// fall back to the fallbackLng.
	if !entity.IsValidLanguageCode(params.PreferredLanguage) {
		return nil, apperr.New(codes.InvalidArgument,
			"preferred_language must match ISO 639-1 (^[a-z]{2}$)",
			slog.String("preferred_language", params.PreferredLanguage),
		)
	}

	user, err := uc.userRepo.Create(ctx, params)
	if err != nil {
		// On AlreadyExists, distinguish:
		//   (a) Same caller retrying — duplicate provider_user_id. GetByProviderUserID
		//       returns the existing row; treat as idempotent success.
		//   (b) Different identity claiming the same email — GetByProviderUserID
		//       returns NotFound. Propagate the original AlreadyExists so the
		//       caller sees the email-collision signal.
		//   (c) GetByProviderUserID itself errored for a non-NotFound reason
		//       (Internal scan failure, Unavailable, transient pool error,
		//       etc.). Return the retry error so the admin sees the real
		//       failure instead of a masquerading AlreadyExists — masking
		//       caused a multi-hour incident on 2026-05-23 when scanUser
		//       failed on NULL columns and surfaced to clients as
		//       AlreadyExists with no log trail (the bug ate its own
		//       evidence). The original AlreadyExists is logged so the full
		//       chain is preserved for forensic review.
		if errors.Is(err, apperr.ErrAlreadyExists) {
			existing, getErr := uc.userRepo.GetByProviderUserID(ctx, params.ProviderUserID)
			if getErr == nil {
				uc.logger.Info(ctx, "Create returned existing user (idempotent on duplicate provider_user_id)",
					slog.String("user_id", existing.ID),
					slog.String("provider_user_id", existing.ProviderUserID),
				)
				return existing, nil
			}
			if errors.Is(getErr, apperr.ErrNotFound) {
				// Case (b): email-collision case.
				return nil, err
			}
			// Case (c): retry failure other than NotFound — return the
			// truthful error class.
			uc.logger.Warn(ctx, "Create retry GetByProviderUserID failed with non-NotFound error; returning retry error to surface real failure",
				slog.String("provider_user_id", params.ProviderUserID),
				slog.String("original_error", err.Error()),
				slog.String("retry_error", getErr.Error()),
			)
			return nil, getErr
		}
		return nil, err
	}

	if user == nil {
		return nil, apperr.New(codes.Internal, "repository returned nil user without error")
	}

	uc.logger.Info(ctx, "User created successfully", slog.String("user_id", user.ID))

	// User.Create announced the created User (USER.created).
	return user, nil
}

// Get retrieves a user by ID.
func (uc *userUseCase) Get(ctx context.Context, id string) (*entity.User, error) {
	user, err := uc.userRepo.Get(ctx, id)
	if err != nil {
		// Add context without overriding the repository's code: a missing
		// user is NotFound, but a database outage must stay Unavailable/
		// Internal rather than masquerade as NotFound.
		return nil, fmt.Errorf("failed to get user %q: %w", id, err)
	}

	return user, nil
}

// GetByProviderUserID retrieves a user by identity provider ID.
func (uc *userUseCase) GetByProviderUserID(ctx context.Context, providerUserID string) (*entity.User, error) {
	user, err := uc.userRepo.GetByProviderUserID(ctx, providerUserID)
	if err != nil {
		// Preserve the repository's error code (see Get above).
		return nil, fmt.Errorf("failed to get user by provider user ID %q: %w", providerUserID, err)
	}

	return user, nil
}

// SetPreferredLanguage sets the user's preferred display language.
//
// Validates `lang` against the ISO 639-1 two-letter pattern before reaching
// the repository — mirrors UpdateHome's `home.Validate()` posture so that
// non-RPC callers (integration tests, future internal handlers, scripts)
// don't bypass the wire-layer protovalidate constraint.
func (uc *userUseCase) SetPreferredLanguage(ctx context.Context, id, lang string) (*entity.User, error) {
	if id == "" {
		return nil, apperr.New(codes.InvalidArgument, "user id is required")
	}
	if !entity.IsValidLanguageCode(lang) {
		return nil, apperr.New(codes.InvalidArgument,
			"preferred_language must match ISO 639-1 (^[a-z]{2}$)",
			slog.String("preferred_language", lang),
		)
	}

	user, err := uc.userRepo.UpdatePreferredLanguage(ctx, id, lang)
	if err != nil {
		return nil, err
	}

	uc.logger.Info(ctx, "User preferred language updated",
		slog.String("user_id", id),
		slog.String("preferred_language", lang),
	)

	return user, nil
}

// checkHome checks that the Home is well-formed and that its level 1, resolved
// within its country, is that same first-level Area. A level 1 that resolves
// to nothing or to another Area (a lower-level or withdrawn code) fails with
// InvalidArgument.
func (uc *userUseCase) checkHome(ctx context.Context, home *entity.Home) error {
	if err := home.Validate(); err != nil {
		return err
	}
	area, err := uc.areas.Resolve(ctx, home.Level1, &home.CountryCode)
	if errors.Is(err, apperr.ErrNotFound) {
		area, err = nil, nil
	}
	if err != nil {
		return err
	}
	return home.CheckArea(area)
}

// SetDisplayName sets, changes or removes the user's display name. The
// repository checks the rule, and its failures are returned as they are.
func (uc *userUseCase) SetDisplayName(ctx context.Context, id string, displayName *string) (*entity.User, error) {
	return uc.userRepo.UpdateDisplayName(ctx, id, displayName)
}

// SetHome sets or changes the user's home Area after checking it names a
// first-level Area.
func (uc *userUseCase) SetHome(ctx context.Context, id string, home *entity.Home) (*entity.User, error) {
	if err := uc.checkHome(ctx, home); err != nil {
		return nil, err
	}

	user, err := uc.userRepo.UpdateHome(ctx, id, home)
	if err != nil {
		return nil, err
	}

	uc.logger.Info(ctx, "User home updated",
		slog.String("user_id", id),
		slog.String("country_code", home.CountryCode),
		slog.String("level_1", home.Level1),
	)

	return user, nil
}

// ListDeletionBlockers counts the user's activity in progress by kind.
func (uc *userUseCase) ListDeletionBlockers(ctx context.Context, id string) ([]entity.DeletionBlocker, error) {
	if _, err := uc.userRepo.Get(ctx, id); err != nil {
		return nil, err
	}
	c := &deletionBlockerCounter{
		reads:  uc.deletionReads,
		now:    uc.deletionReads.Now(),
		events: map[string]*entity.Event{},
		counts: map[entity.DeletionBlockerKind]int{},
	}
	userID := entity.UserID(id)
	for _, count := range []func(context.Context, entity.UserID) error{
		c.countUpcomingTickets, c.countListedResales, c.countLotteryEntries, c.countResaleEntries, c.countCheckouts,
	} {
		if err := count(ctx, userID); err != nil {
			return nil, err
		}
	}
	counts := c.counts

	blockers := []entity.DeletionBlocker{}
	for _, kind := range []entity.DeletionBlockerKind{
		entity.DeletionBlockerKindUpcomingTicket,
		entity.DeletionBlockerKindListedResale,
		entity.DeletionBlockerKindPendingLotteryEntry,
		entity.DeletionBlockerKindPendingResaleEntry,
		entity.DeletionBlockerKindPaymentInProgress,
	} {
		if n := counts[kind]; n > 0 {
			blockers = append(blockers, entity.DeletionBlocker{Kind: kind, Count: n})
		}
	}
	return blockers, nil
}

// deletionBlockerCounter counts, by kind, the activity of one user that blocks
// deleting the account.
type deletionBlockerCounter struct {
	reads DeletionBlockerReads
	now   time.Time
	// events caches each Event read, since several records name the same one.
	events map[string]*entity.Event
	counts map[entity.DeletionBlockerKind]int
}

// eventOf reads the Event, once per id.
func (c *deletionBlockerCounter) eventOf(ctx context.Context, id string) (*entity.Event, error) {
	if e, ok := c.events[id]; ok {
		return e, nil
	}
	e, err := c.reads.Events.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	c.events[id] = e
	return e, nil
}

// countUpcomingTickets counts the Issued tickets of events not yet passed.
func (c *deletionBlockerCounter) countUpcomingTickets(ctx context.Context, userID entity.UserID) error {
	tickets, err := c.reads.Tickets.ListByUser(ctx, userID)
	if err != nil {
		return err
	}
	for _, t := range tickets {
		if t.Status != entity.TicketStatusIssued {
			continue
		}
		event, err := c.eventOf(ctx, t.EventID)
		if err != nil {
			return err
		}
		if !event.HasPassedAt(c.now) {
			c.counts[entity.DeletionBlockerKindUpcomingTicket]++
		}
	}
	return nil
}

// countListedResales counts the listings that can still be bought. A Listed
// listing past its close time is expired: it can no longer be bought, and its
// stored status never changes. An event without a start time has no resale,
// so its listing is not open either.
func (c *deletionBlockerCounter) countListedResales(ctx context.Context, userID entity.UserID) error {
	listings, err := c.reads.ResaleListings.ListByUser(ctx, userID)
	if err != nil {
		return err
	}
	for _, l := range listings {
		if l.Status != entity.ResaleListingStatusListed {
			continue
		}
		event, err := c.eventOf(ctx, l.EventID)
		if err != nil {
			return err
		}
		if deadline, ok := entity.ResaleDeadlineOf(event); ok && l.IsOpenAt(c.now, deadline) {
			c.counts[entity.DeletionBlockerKindListedResale]++
		}
	}
	return nil
}

// countLotteryEntries counts the entries waiting for the draw and the wins
// not charged yet.
func (c *deletionBlockerCounter) countLotteryEntries(ctx context.Context, userID entity.UserID) error {
	entries, err := c.reads.LotteryEntries.ListByUser(ctx, userID)
	if err != nil {
		return err
	}
	for _, e := range entries {
		switch e.State {
		case entity.LotteryEntryStateEntered:
			c.counts[entity.DeletionBlockerKindPendingLotteryEntry]++
		case entity.LotteryEntryStateWon:
			order, err := c.reads.Orders.GetByLotteryEntryID(ctx, e.ID)
			if err != nil {
				return err
			}
			c.countWin(order)
		}
	}
	return nil
}

// countResaleEntries counts the resale entries waiting for a draw and the wins
// not charged yet.
func (c *deletionBlockerCounter) countResaleEntries(ctx context.Context, userID entity.UserID) error {
	entries, err := c.reads.ResaleEntries.ListByUser(ctx, userID)
	if err != nil {
		return err
	}
	for _, e := range entries {
		switch e.State {
		case entity.ResaleEntryStateEntered:
			c.counts[entity.DeletionBlockerKindPendingResaleEntry]++
		case entity.ResaleEntryStateWon:
			order, err := c.reads.Orders.Get(ctx, e.OrderID)
			if err != nil {
				return err
			}
			c.countWin(order)
		}
	}
	return nil
}

// countWin counts a win whose Order is Pending: its issuance still charges the
// card and reads the User.
func (c *deletionBlockerCounter) countWin(order *entity.Order) {
	if order.Status == entity.OrderStatusPending {
		c.counts[entity.DeletionBlockerKindPaymentInProgress]++
	}
}

// countCheckouts counts the checkouts holding or committed.
func (c *deletionBlockerCounter) countCheckouts(ctx context.Context, userID entity.UserID) error {
	checkouts, err := c.reads.Checkouts.ListByUser(ctx, userID)
	if err != nil {
		return err
	}
	for _, ck := range checkouts {
		if ck.Status == entity.CheckoutStatusCommitted || ck.IsHoldingAt(c.now) {
			c.counts[entity.DeletionBlockerKindPaymentInProgress]++
		}
	}
	return nil
}

// GetByEmail returns the user registered with the address.
func (uc *userUseCase) GetByEmail(ctx context.Context, email string) (*entity.User, error) {
	return uc.userRepo.GetByEmail(ctx, email)
}

// Update implements [UserUseCase]. It merges the given values with the
// caller's current ones, read under the caller's lock, so a value not given is
// kept, also one another Update stores at the same moment.
func (uc *userUseCase) Update(ctx context.Context, providerUserID string, fullName, phoneNumber *string) (*entity.User, error) {
	if fullName == nil && phoneNumber == nil {
		return nil, apperr.New(codes.InvalidArgument, "at least one of full name and phone number must be given")
	}
	if (fullName != nil && *fullName == "") || (phoneNumber != nil && *phoneNumber == "") {
		return nil, apperr.New(codes.InvalidArgument, "a given full name or phone number must not be empty")
	}
	user, err := uc.ResolveCaller(ctx, providerUserID)
	if err != nil {
		return nil, err
	}
	var updated *entity.User
	err = uc.transactor.LockUser(ctx, entity.UserID(user.ID), func(ctx context.Context) error {
		current, err := uc.userRepo.Get(ctx, user.ID)
		if err != nil {
			return err
		}
		name, phone := current.FullName, current.PhoneNumber
		if fullName != nil {
			name = fullName
		}
		if phoneNumber != nil {
			phone = phoneNumber
		}
		if err := entity.ValidatePersonalDetails(name, phone); err != nil {
			return err
		}
		updated, err = uc.userRepo.UpdatePersonalDetails(ctx, user.ID, name, phone)
		return err
	})
	if err != nil {
		return nil, err
	}
	uc.logger.Info(ctx, "User personal details updated", slog.String("user_id", user.ID))
	return updated, nil
}

// ResolveCaller returns the caller's own user, identified by providerUserID.
func (uc *userUseCase) ResolveCaller(ctx context.Context, providerUserID string) (*entity.User, error) {
	return uc.GetByProviderUserID(ctx, providerUserID)
}

// ResendEmailVerification starts one reissue-email-verification run for the
// caller, enforcing the in-memory resend rate limit first.
func (uc *userUseCase) ResendEmailVerification(ctx context.Context, providerUserID string) error {
	user, err := uc.ResolveCaller(ctx, providerUserID)
	if err != nil {
		return err
	}

	if !uc.resendLimiter.allow(user.ProviderUserID) {
		return apperr.New(codes.ResourceExhausted, "resend rate limit exceeded")
	}

	if err := uc.workflows.Start(ctx, WorkflowReissueEmailVerification,
		requestWorkflowID(WorkflowReissueEmailVerification, entity.NewID()), UserRequest{UserID: user.ID}, WithTimeout(messageTimeout)); err != nil {
		return apperr.Wrap(err, codes.Unavailable, "start email verification resend",
			slog.String("user_id", user.ID))
	}

	return nil
}

// VerifyEmail implements [UserUseCase].
func (uc *userUseCase) VerifyEmail(ctx context.Context, userID, code string) error {
	attrs := slog.String("user_id", userID)
	if !uc.verifyEmailLimiter.allow(userID) {
		return apperr.New(codes.ResourceExhausted, "too many email verification attempts for the user", attrs)
	}
	if uc.emailCodes == nil {
		return apperr.New(codes.Unavailable, "email verification is not configured", attrs)
	}
	user, err := uc.userRepo.Get(ctx, userID)
	if errors.Is(err, apperr.ErrNotFound) {
		return apperr.Wrap(err, codes.InvalidArgument, "email verification link is not valid", attrs)
	}
	if err != nil {
		return err
	}
	err = uc.emailCodes.VerifyEmail(ctx, user.ProviderUserID, code)
	if errors.Is(err, apperr.ErrInvalidArgument) || errors.Is(err, apperr.ErrNotFound) {
		return apperr.Wrap(err, codes.InvalidArgument, "email verification link is not valid", attrs)
	}
	if err != nil {
		return err
	}
	uc.logger.Info(ctx, "email verified", attrs)
	return nil
}

// RequestPasskeyRecovery implements [UserUseCase]. The per-address check runs
// before it returns; the lookup and the start run afterwards on a
// context detached from the request, so neither the answer nor its timing
// depends on whether the address belongs to a User.
func (uc *userUseCase) RequestPasskeyRecovery(ctx context.Context, email string) {
	if !uc.passkeyRecoveryLimiter.allow(strings.ToLower(email)) {
		uc.logger.Info(ctx, "passkey recovery not started: per-address limit reached")
		return
	}
	bgCtx, cancel := MustFinish(ctx, passkeyRecoveryTimeout)
	uc.background(func() {
		defer cancel()
		uc.startPasskeyRecovery(bgCtx, email)
	})
}

// startPasskeyRecovery reads the User whose email is the address and, when
// there is one, starts one send-passkey-recovery-link run for it. The address is
// never logged; failures are.
func (uc *userUseCase) startPasskeyRecovery(ctx context.Context, email string) {
	user, err := uc.userRepo.GetByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, apperr.ErrNotFound) {
			uc.logger.Info(ctx, "passkey recovery not started: no user has the address")
			return
		}
		uc.logger.Error(ctx, "failed to read the user for a passkey recovery request", err)
		return
	}
	if err := uc.workflows.Start(ctx, WorkflowSendPasskeyRecoveryLink,
		requestWorkflowID(WorkflowSendPasskeyRecoveryLink, entity.NewID()), UserRequest{UserID: user.ID}, WithTimeout(messageTimeout)); err != nil {
		uc.logger.Error(ctx, "failed to start a passkey recovery link", err,
			slog.String("user_id", user.ID))
		return
	}
	uc.logger.Info(ctx, "passkey recovery link started", slog.String("user_id", user.ID))
}

// RecordLogin implements [UserUseCase].
func (uc *userUseCase) RecordLogin(ctx context.Context, providerUserID string, at time.Time) error {
	attrs := slog.String("provider_user_id", providerUserID)
	user, err := uc.userRepo.GetByProviderUserID(ctx, providerUserID)
	if errors.Is(err, apperr.ErrNotFound) {
		uc.logger.Info(ctx, "sign-in not recorded: no user has the identity", attrs)
		return nil
	}
	if err != nil {
		return fmt.Errorf("get user by provider user ID %q for a sign-in: %w", providerUserID, err)
	}
	err = uc.userRepo.RecordLogin(ctx, user.ID, at)
	if errors.Is(err, apperr.ErrNotFound) {
		uc.logger.Info(ctx, "sign-in not recorded: the user no longer exists", attrs, slog.String("user_id", user.ID))
		return nil
	}
	if err != nil {
		return fmt.Errorf("record the sign-in of user %q: %w", user.ID, err)
	}
	return nil
}
