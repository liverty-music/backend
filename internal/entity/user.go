package entity

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// UserID is the opaque identifier for a fan account, as referenced by the
// ticketing records (lottery entries, checkouts, orders and tickets).
//
// Mirrors liverty_music.entity.v1.UserId.value (a UUID string).
type UserID string

// e164Re matches a phone number in E.164 form: "+" then 2 to 15 digits, the
// first not 0. Mirrors the protovalidate pattern on PhoneNumber and the CHECK
// constraints in storage.
var e164Re = regexp.MustCompile(`^\+[1-9][0-9]{1,14}$`)

// IsE164 reports whether s is a phone number in E.164 form.
func IsE164(s string) bool {
	return e164Re.MatchString(s)
}

// FullNameMaxLen is the longest full name accepted, in characters.
const FullNameMaxLen = 200

// ValidatePersonalDetails reports whether a full name and a phone number
// follow the User's personal details rule: a full name, when given, is 1 to
// 200 characters, and a phone number, when given, is in E.164 form. A nil
// value is absent, which is valid. It fails with InvalidArgument, which
// callers return as it is.
func ValidatePersonalDetails(fullName, phoneNumber *string) error {
	if fullName != nil {
		if n := utf8.RuneCountInString(*fullName); n < 1 || n > FullNameMaxLen {
			return apperr.New(codes.InvalidArgument, "full name must be 1 to 200 characters")
		}
	}
	if phoneNumber != nil && !IsE164(*phoneNumber) {
		return apperr.New(codes.InvalidArgument, "phone number must be in E.164 form")
	}
	return nil
}

// DisplayNameMaxLen is the longest display name accepted, in Unicode code
// points.
const DisplayNameMaxLen = 20

// displayNameRe is the form of a display name. It is the pattern of the proto's
// DisplayName, so the server answers as the generated validation does.
//
// It names what may not come first (marks, separators, the categories Cc, Cf,
// Co and Cs, and the letters and symbols drawn blank: U+115F, U+1160, U+2800,
// U+3164, U+FFA0) instead of listing what may, so a code point Unicode has not
// assigned yet passes: an emoji newer than the server's Unicode version is
// accepted. \p{C} would not do, as it includes unassigned code points. After
// the first character, control characters, line and paragraph separators,
// characters that change the writing direction and the blank ones are refused,
// and the last character is not white space.
var displayNameRe = regexp.MustCompile(`^[^\p{M}\p{Z}\p{Cc}\p{Cf}\p{Co}\p{Cs}\x{115F}\x{1160}\x{2800}\x{3164}\x{FFA0}]` +
	`(?:[^\p{Cc}\p{Zl}\p{Zp}\x{061C}\x{200E}\x{200F}\x{202A}-\x{202E}\x{2066}-\x{2069}\x{115F}\x{1160}\x{2800}\x{3164}\x{FFA0}]*` +
	`[^\p{Z}\p{Cc}\p{Zl}\p{Zp}\x{061C}\x{200E}\x{200F}\x{202A}-\x{202E}\x{2066}-\x{2069}\x{115F}\x{1160}\x{2800}\x{3164}\x{FFA0}])?$`)

// ValidateDisplayName reports whether name follows the User's display name
// rule: when given, 1 to 20 Unicode code points of the form [displayNameRe]
// describes. A nil value is absent, which is valid. It fails with
// InvalidArgument, which callers return as it is.
func ValidateDisplayName(name *string) error {
	if name == nil {
		return nil
	}
	if utf8.RuneCountInString(*name) > DisplayNameMaxLen || !displayNameRe.MatchString(*name) {
		return apperr.New(codes.InvalidArgument, "display name must be 1 to 20 characters, without leading or trailing spaces, control or invisible characters")
	}
	return nil
}

// countryCodeRe validates ISO 3166-1 alpha-2 country codes (e.g., "JP", "US").
var countryCodeRe = regexp.MustCompile(`^[A-Z]{2}$`)

// homeAreaRe is the form of a first-level Area code a Home can name: a
// subdivision code (JP-13) or a country code (HK).
var homeAreaRe = regexp.MustCompile(`^[A-Z]{2}(-[A-Z0-9]{1,3})?$`)

// languageCodeRe validates ISO 639-1 two-letter lowercase codes (e.g., "ja", "en").
// Mirrors the protovalidate constraint on the proto wire types
// (CreateRequest.preferred_language, UpdatePreferredLanguageRequest.preferred_language,
// User.preferred_language) so the entity-level invariant matches what the wire
// accepts.
var languageCodeRe = regexp.MustCompile(`^[a-z]{2}$`)

// IsValidLanguageCode reports whether s is a syntactically valid ISO 639-1
// two-letter language code. Single source of truth for the user-language
// format check — used by the use case (authoritative gate for all callers)
// and the RPC handler (defense-in-depth at the seam). Keeping it on the
// entity package avoids duplicating the regex across layers.
func IsValidLanguageCode(s string) bool {
	return languageCodeRe.MatchString(s)
}

// Validate checks the form of the Home: a country code of two uppercase
// letters and a level 1 in the form of a first-level Area code of that
// country. Whether the code names a first-level Area is [Home.CheckArea]'s.
//
// # Possible errors
//
//   - InvalidArgument: the form does not hold.
func (h *Home) Validate() error {
	if !countryCodeRe.MatchString(h.CountryCode) {
		return apperr.New(codes.InvalidArgument, fmt.Sprintf("country_code must be a valid ISO 3166-1 alpha-2 code (e.g., JP), got %q", h.CountryCode))
	}
	if !homeAreaRe.MatchString(h.Level1) {
		return apperr.New(codes.InvalidArgument, fmt.Sprintf("level_1 must be a first-level Area code (e.g., JP-13 or HK), got %q", h.Level1))
	}
	if h.Level1[:2] != h.CountryCode {
		return apperr.New(codes.InvalidArgument, fmt.Sprintf("level_1 %q is not in country_code %q", h.Level1, h.CountryCode))
	}
	return nil
}

// CheckArea checks that area, what the Home's level 1 resolved to, is the
// first-level Area the level 1 names, in the Home's country. A nil area
// (nothing resolved) fails.
//
// # Possible errors
//
//   - InvalidArgument: the level 1 names no first-level Area of the country.
func (h *Home) CheckArea(area *Area) error {
	if area == nil || area.Code != h.Level1 || !area.IsFirstLevel() || area.CountryCode != h.CountryCode {
		return apperr.New(codes.InvalidArgument, fmt.Sprintf("level_1 %q is no first-level Area of %q", h.Level1, h.CountryCode))
	}
	return nil
}

// Home is the user's home Area: the first-level Area where the user
// regularly attends live events without considering it a trip (遠征).
//
// Corresponds to liverty_music.entity.v1.Home.
//
// The home area determines proximity classification:
//   - HOME: the event's venue is in the home Area.
//   - NEARBY: the event is within 200km of the home Area's reference point.
//   - AWAY: the event is beyond 200km, has no known area, or the user has no home set.
type Home struct {
	// CountryCode is the ISO 3166-1 alpha-2 code of the home Area's country.
	CountryCode string
	// Level1 is the code of the home's first-level Area (JP-13, HK).
	Level1 string
	// ReferencePoint is the current reference point of the home Area, read
	// with the Home; nil when the Area has none. A Home keeps no point of
	// its own.
	ReferencePoint *Coordinates
}

// User represents a user who registers for concert notifications.
//
// Corresponds to liverty_music.entity.v1.User.
type User struct {
	// ID is the unique identifier for the user (UUID).
	ID string
	// ProviderUserID is the identity provider's user identifier (Zitadel sub claim).
	ProviderUserID string
	// Email is the user's email address, at most 165 characters.
	Email string
	// EmailVerified is whether a code sent to Email was typed: during sign-up
	// (NewUser.EmailVerified) or later (EmailVerification.Confirm). It stays
	// true until Email changes. What the identity provider says about an
	// existing User's address does not count. The payment gates and passkey
	// recovery read it.
	EmailVerified bool
	// DisplayName is the public name the user chose, shown on the images they
	// share ([ValidateDisplayName]); nil while they have none. It is never
	// derived from another value, and two users may have the same one.
	DisplayName *string
	// PreferredLanguage is the user's preferred ISO 639-1 two-letter language code
	// (e.g., "en", "ja"). A User always has one; Create requires it.
	PreferredLanguage string
	// TimeZone is the time zone in which the user's notifications show
	// times: an IANA time zone name (e.g. "Asia/Tokyo"). Empty when the user
	// has none; an empty or unknown name means Asia/Tokyo ([TimeZoneOf]).
	TimeZone string
	// LastLoginTime is when the user last signed in, as reported by the
	// identity provider. Nil until the first sign-in is recorded.
	LastLoginTime *time.Time
	// Home is the user's home area. Nil when not set.
	// Determines proximity classification (home/nearby/away).
	Home *Home
	// FullName is the user's legal name as on their ID, the 本人確認 (identity
	// check) name shown on the face of their tickets; 1 to 200 characters, or
	// nil until first given.
	FullName *string
	// PhoneNumber is the user's contact phone number in E.164 form (e.g.
	// "+819012345678"), shown on the face of their tickets; nil until first
	// given.
	PhoneNumber *string
}

// ValidatePersonalDetails reports whether the user's full name and phone
// number follow the personal details rule ([ValidatePersonalDetails]).
func (u *User) ValidatePersonalDetails() error {
	return ValidatePersonalDetails(u.FullName, u.PhoneNumber)
}

// NewUser represents data for creating a new user.
type NewUser struct {
	// ProviderUserID is the identity provider's user identifier (Zitadel sub claim).
	ProviderUserID string
	// Email is the user's email address, at most 165 characters.
	Email string
	// EmailVerified is whether the code emailed to Email was typed during
	// sign-up (User.EmailVerified of the new User).
	EmailVerified bool
	// DisplayName is the display name the user chose before signing up
	// (User.DisplayName of the new User); nil when they chose none.
	DisplayName *string
	// PreferredLanguage is the user's preferred ISO 639-1 two-letter language code
	// (e.g., "en", "ja"). A User always has one; Create requires it.
	PreferredLanguage string
	// TimeZone is the user's preferred time zone.
	TimeZone string
	// Home is the user's home area. Nil when not provided during creation.
	Home *Home
}

// ValidateEmail reports whether the new user's email is at most
// [EmailMaxLen] characters. The email comes from the identity provider's
// signed claims, so its form is not checked again here.
func (n *NewUser) ValidateEmail() error {
	if utf8.RuneCountInString(n.Email) > EmailMaxLen {
		return apperr.New(codes.InvalidArgument, "email must be at most 165 characters")
	}
	return nil
}

// CreateUser creates a new User with an auto-generated UUIDv7 ID from the given parameters.
func CreateUser(params *NewUser) *User {
	return &User{
		ID:                NewID(),
		ProviderUserID:    params.ProviderUserID,
		Email:             params.Email,
		EmailVerified:     params.EmailVerified,
		DisplayName:       params.DisplayName,
		PreferredLanguage: params.PreferredLanguage,
		TimeZone:          params.TimeZone,
	}
}

// EmailLanguage is the language the emails to the user are written in: "en"
// for a user who prefers English, otherwise Japanese ("ja"), including a user
// with no preference.
func (u *User) EmailLanguage() string {
	if u.PreferredLanguage == "en" {
		return "en"
	}
	return "ja"
}

// UserRepository defines the interface for user data access.
type UserRepository interface {
	// Create stores a new User with the email as given, in its own letter
	// case, its display name when params.DisplayName is set and, when
	// params.Home is set, its Home together with it.
	//
	// # Possible errors
	//
	//  - InvalidArgument: params is nil, its preferred language is empty or
	//    its display name breaks the display name rule. Nothing is stored.
	//  - AlreadyExists: another User has the same provider user ID or the
	//    same email; two emails are the same when they are equal with letter
	//    case ignored. Nothing is stored.
	//  - FailedPrecondition: the provider user ID is recorded as that of a
	//    removed User (Delete, until ForgetRemovedIdentity), also when the
	//    removal completes while Create runs. Nothing is stored.
	//  - Unavailable: The announcement could not be recorded; nothing is
	//    stored.
	//
	// # Announces
	//
	// USER.created with the User without its full name, phone number and display
	// name, together with the insert. Nothing on AlreadyExists or
	// FailedPrecondition.
	Create(ctx context.Context, params *NewUser) (*User, error)

	// RecordLogin sets the user's last login time to at when it has none or
	// an earlier one; a same or later stored time is left unchanged.
	//
	// # Possible errors
	//
	//  - NotFound: If the user does not exist.
	//  - Unavailable: The announcement could not be recorded; nothing is
	//    stored.
	//
	// # Announces
	//
	// USER.signed_in with the User and its new last login time, without its full
	// name, phone number and display name, together with the change. Nothing
	// when the stored time is the same or later.
	RecordLogin(ctx context.Context, id string, at time.Time) error

	// Get retrieves a user by ID.
	//
	// # Possible errors
	//
	//  - NotFound: If the user does not exist.
	Get(ctx context.Context, id string) (*User, error)

	// GetByProviderUserID retrieves a user by identity provider ID.
	//
	// # Possible errors
	//
	//  - NotFound: If the user does not exist.
	GetByProviderUserID(ctx context.Context, providerUserID string) (*User, error)

	// GetByEmail retrieves the user whose email equals the given address when
	// letter case is ignored.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If the address is empty.
	//  - NotFound: If no user has the address.
	//  - Internal: If more than one user has the address once letter case is
	//    ignored.
	GetByEmail(ctx context.Context, email string) (*User, error)

	// Delete removes a user and records its provider user ID as removed,
	// together: Create refuses that ID until ForgetRemovedIdentity removes
	// the record.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If the id is empty.
	//  - NotFound: If the user does not exist.
	//  - Unavailable: the store cannot be reached.
	Delete(ctx context.Context, id string) error

	// ForgetRemovedIdentity removes the record that providerUserID belonged
	// to a removed User, after which Create no longer refuses it. An ID with
	// no record counts as forgotten. It is called once the identity can no
	// longer be used to sign in.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If providerUserID is empty.
	//  - Unavailable: the store cannot be reached.
	ForgetRemovedIdentity(ctx context.Context, providerUserID string) error

	// SerializeDeletion runs fn while holding an exclusive lock keyed on the
	// user. LotteryEntryRepository.Create, CheckoutRepository.GetOrCreateHeld
	// and ResaleListingRepository.Create hold the same key shared while they
	// store, and store nothing once the user is gone, so a deletion that
	// checks what blocks it inside fn never misses a record created
	// concurrently. The lock is released when fn returns, and also when the
	// process holding it dies. The context passed to fn is bound to the
	// transaction that holds the lock, so fn's database work runs on that one
	// connection, one query at a time; the transaction commits when fn
	// returns nil, and fn's writes are rolled back when it fails.
	//
	// # Possible errors
	//
	//  - Internal: the lock could not be taken.
	//  - Any error returned by fn, unchanged.
	SerializeDeletion(ctx context.Context, id string, fn func(ctx context.Context) error) error

	// UpdatePreferredLanguage sets the user's preferred display language.
	// Performs a focused UPDATE on the preferred_language column and returns
	// the refreshed user entity.
	//
	// # Possible errors
	//
	//  - NotFound: If the user does not exist.
	UpdatePreferredLanguage(ctx context.Context, id, lang string) (*User, error)

	// UpdateHome sets or changes the user's home area.
	// Creates or updates the associated home record.
	//
	// # Possible errors
	//
	//  - NotFound: If the user does not exist.
	UpdateHome(ctx context.Context, id string, home *Home) (*User, error)

	// UpdateDisplayName sets the user's display name to the given one, or
	// removes it when displayName is nil, changes no other attribute and
	// returns the updated user. It announces nothing.
	//
	// # Possible errors
	//
	//  - InvalidArgument: the id is empty or the display name breaks the
	//    display name rule. Nothing changes.
	//  - NotFound: If the user does not exist.
	UpdateDisplayName(ctx context.Context, id string, displayName *string) (*User, error)

	// UpdatePersonalDetails sets the user's full name and phone number to the
	// given values (nil stores the value as absent), leaves the user's
	// other attributes unchanged and returns the updated user. Repeating it
	// with the same values succeeds without a further change.
	//
	// # Possible errors
	//
	//  - InvalidArgument: the values break the personal details rule.
	//  - NotFound: If the user does not exist.
	UpdatePersonalDetails(ctx context.Context, id string, fullName, phoneNumber *string) (*User, error)
}

// EmailVerifier sends a User's verification email (User.SendVerification and
// User.ResendVerification). The email is written in the User's preferred
// language (Japanese when none), is sent in the name of Liverty Music and
// links to the fan web's email verification screen with the User's id and a
// fresh code, valid for 1 hour.
type EmailVerifier interface {
	// SendVerification sends the verification email at sign-up.
	//
	// The email carries emailID, the id of its [Email], as the email_id
	// metadata of the message, so [EmailFinder.Find] reports it; an empty one
	// adds none. It returns the id the mail service gave the message, empty
	// when the mail service was not asked (an address it never delivers to).
	//
	// # Possible errors
	//
	//  - FailedPrecondition: the User's email is already verified; nothing is
	//    sent.
	//  - Unavailable: the identity provider cannot be reached or the email cannot
	//    be handed to the mail service.
	//  - Internal: any other failure to issue or send.
	SendVerification(ctx context.Context, emailID string, user *User) (messageID string, err error)

	// ResendVerification sends a verification email with a fresh code, even
	// when no earlier code was issued. Earlier codes stop working.
	//
	// The email carries emailID, the id of its [Email], as the email_id
	// metadata of the message, so [EmailFinder.Find] reports it; an empty one
	// adds none. It returns the id the mail service gave the message, empty
	// when the mail service was not asked (an address it never delivers to).
	//
	// # Possible errors
	//
	//  - FailedPrecondition: the User's email is already verified; nothing is
	//    sent.
	//  - Unavailable: the identity provider cannot be reached or the email cannot
	//    be handed to the mail service.
	//  - Internal: any other failure to issue or send.
	ResendVerification(ctx context.Context, emailID string, user *User) (messageID string, err error)
}

// EmailCodeVerifier confirms a User's email address at the identity provider
// with the code from the User's verification email (User.VerifyEmail).
type EmailCodeVerifier interface {
	// VerifyEmail marks the address of the identity providerUserID verified
	// when code is the latest one issued for it and is less than 1 hour old.
	//
	// # Possible errors
	//
	//  - InvalidArgument: the code is wrong, older than 1 hour or already
	//    used; nothing changes.
	//  - NotFound: no identity has the provider user ID.
	//  - Unavailable: the identity provider cannot be reached.
	VerifyEmail(ctx context.Context, providerUserID, code string) error
}

// IdentityRemover removes a User's sign-in identity at the identity provider.
// Implementations call the Zitadel API.
type IdentityRemover interface {
	// DeleteIdentity removes the identity-provider user identified by
	// providerUserID (the Zitadel subject claim), so it can no longer sign in. An
	// identity that no longer exists counts as removed.
	//
	// # Possible errors
	//
	//  - Internal: the identity provider failed to remove the identity.
	DeleteIdentity(ctx context.Context, providerUserID string) error
}

// IdentityEmail is an identity's email address as the identity provider
// records it, read before a passkey registration link is issued for it.
type IdentityEmail struct {
	// Address is the identity's email address, "" when it has none.
	Address string
	// Verified reports whether the identity provider has verified Address.
	Verified bool
	// Organization is the identity provider's id of the Organization the
	// identity belongs to.
	Organization string
}

// CheckEmailVerified checks that the User may pay: emails about a payment go
// to the User's email, so it must be verified.
//
// # Possible errors
//
//   - FailedPrecondition: the email is not verified.
func (u *User) CheckEmailVerified() error {
	if !u.EmailVerified {
		return apperr.New(codes.FailedPrecondition, "the email is not verified: verify it before paying",
			slog.String("user_id", u.ID))
	}
	return nil
}

// EmailChange is what an email about a change of a User's email tells.
type EmailChange string

const (
	// EmailChangeRequested means a change of the address was asked for.
	EmailChangeRequested EmailChange = "requested"
	// EmailChangeDone means the account's email is now another address.
	EmailChangeDone EmailChange = "done"
)

// IsValid reports whether c is one of the changes above.
func (c EmailChange) IsValid() bool {
	return c == EmailChangeRequested || c == EmailChangeDone
}

// EmailChangeNoticeSender emails a User's old address that a change of the
// account's email was requested or done (User.SendEmailChangeNotice).
type EmailChangeNoticeSender interface {
	// SendEmailChangeNotice sends one email to oldEmail, in the User's
	// preferred language (Japanese when none), saying which of the two
	// happened and when, in Japan time, with the support address and to remove
	// unknown passkeys for a reader who did not ask for it. It never names the
	// new address. The email carries emailID, the id of its [Email], as the
	// email_id metadata of the message, and it returns the id the mail service
	// gave the message, empty when the mail service was not asked.
	//
	// # Possible errors
	//
	//   - Unavailable: the mail service cannot be reached.
	//   - Internal: any other failure to send.
	SendEmailChangeNotice(ctx context.Context, emailID string, user *User, oldEmail string, change EmailChange, at time.Time) (messageID string, err error)
}

// IdentityEmailSetter gives a User's identity at the identity provider the
// User's email, as its address and as its sign-in name
// (User.SetIdentityEmail).
type IdentityEmailSetter interface {
	// SetIdentityEmail sets the email and the sign-in name of the identity
	// providerUserID to email, together or not at all, and marks the address
	// verified there, so the identity provider asks for no confirmation and
	// sends no email. The identity's passkeys stay registered. Setting the same
	// address again succeeds.
	//
	// # Possible errors
	//
	//   - NotFound: no identity has the provider user ID.
	//   - AlreadyExists: another identity has the sign-in name; nothing changes.
	//   - Unavailable: the identity provider cannot be reached.
	//   - Internal: any other failure.
	SetIdentityEmail(ctx context.Context, providerUserID, email string) error
}

// PasskeyRegistrationLinkSender sends a User's verified email address a link
// that registers a new passkey for the User's identity on whichever device
// the link is opened (User.SendPasskeyRegistrationLink). The link stops
// working 1 hour after it is sent and once a registration has been started
// with it; the identity's existing passkeys stay registered. A link is issued
// only for a User whose email is verified, so it reaches only a mailbox the
// User has proven to own.
type PasskeyRegistrationLinkSender interface {
	// SendPasskeyRegistrationLink sends one email, in the user's preferred
	// language (Japanese when none), to the user's verified email.
	//
	// # Possible errors
	//
	//  - FailedPrecondition: the user's email is not verified; nothing
	//    is sent.
	//  - NotFound: the user's identity no longer exists.
	//  - Unavailable: the identity provider cannot be reached or the email cannot
	//    be handed to the mail service.
	//  - Internal: any other failure to send.
	SendPasskeyRegistrationLink(ctx context.Context, emailID string, user *User) (messageID string, err error)
}

// PasskeyChangeKind is the kind of change made to a User's passkeys.
type PasskeyChangeKind string

const (
	// PasskeyChangeAdded is a passkey that finished registration.
	PasskeyChangeAdded PasskeyChangeKind = "added"
	// PasskeyChangeRemoved is a passkey that was removed.
	PasskeyChangeRemoved PasskeyChangeKind = "removed"
)

// IsValid reports whether k is a known kind of passkey change.
func (k PasskeyChangeKind) IsValid() bool {
	return k == PasskeyChangeAdded || k == PasskeyChangeRemoved
}

// PasskeyChange is a passkey added to or removed from a User's identity at
// the identity provider: what the change email shows.
type PasskeyChange struct {
	// Kind is whether the passkey was added or removed.
	Kind PasskeyChangeKind
	// Name is the passkey's name at the identity provider; empty when not
	// known (always for a removal).
	Name string
	// ChangeTime is when the change was made.
	ChangeTime time.Time
}

// PasskeyChangeEmailSender emails a User that a passkey was added to or
// removed from their account (User.SendPasskeyChangeEmail).
type PasskeyChangeEmailSender interface {
	// SendPasskeyChangeEmail sends one email to the user's email address, in
	// the user's preferred language (Japanese when none), stating the kind of
	// change, the passkey's name when it is not empty and the time of the
	// change in Japan time, and telling the reader to open the "can't sign
	// in" screen and remove unknown passkeys in Settings when they did not
	// make the change.
	//
	// # Possible errors
	//
	//  - InvalidArgument: the user has no email address.
	//  - Unavailable: email cannot be sent.
	SendPasskeyChangeEmail(ctx context.Context, emailID string, user *User, change PasskeyChange) (messageID string, err error)
}
