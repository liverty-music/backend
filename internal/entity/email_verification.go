package entity

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"strings"
	"time"
)

const (
	// EmailVerificationLifetime is how long after its create time an
	// EmailVerification is usable.
	EmailVerificationLifetime = time.Hour
	// MaxEmailVerificationAttempts is how many codes may be tried against one
	// EmailVerification, right or wrong.
	MaxEmailVerificationAttempts = 5
)

// EmailVerification is the one confirmation of an email address a User has in
// progress: the address, which is the User's own or one they want to change to,
// and the code that was emailed to it ([EmailVerification.Code]). It ends when
// the User confirms it or asks for another one.
type EmailVerification struct {
	// ID is the UUIDv7 that names it; its code follows from it.
	ID string
	// UserID is the User who confirms the address.
	UserID string
	// Email is the address the code is sent to.
	Email string
	// Attempts is how many codes were tried against it.
	Attempts int
	// CreateTime is when the User asked for it.
	CreateTime time.Time
}

// EmailVerificationCodeKey is the secret key of the product that the codes of
// EmailVerifications follow from.
type EmailVerificationCodeKey []byte

// Code is the 6-digit code of the EmailVerification: the HOTP truncation
// (RFC 4226, section 5.3) of HMAC-SHA-256 over its id with key, modulo 10^6,
// with leading zeros. The code is in no record, so a send that runs again
// carries the same one.
func (v *EmailVerification) Code(key EmailVerificationCodeKey) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(v.ID)) // a hash.Hash never fails to write
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	truncated := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", truncated%1_000_000)
}

// MatchesCode reports whether code is the code of the EmailVerification,
// compared in constant time.
func (v *EmailVerification) MatchesCode(key EmailVerificationCodeKey, code string) bool {
	return hmac.Equal([]byte(v.Code(key)), []byte(code))
}

// ExpireTime is when the EmailVerification stops being usable.
func (v *EmailVerification) ExpireTime() time.Time {
	return v.CreateTime.Add(EmailVerificationLifetime)
}

// IsUsableAt reports whether the EmailVerification is less than
// [EmailVerificationLifetime] old at now.
func (v *EmailVerification) IsUsableAt(now time.Time) bool {
	return now.Before(v.ExpireTime())
}

// IsChangeFrom reports whether the EmailVerification is a change of the User
// whose email is userEmail: its address differs, letter case ignored.
func (v *EmailVerification) IsChangeFrom(userEmail string) bool {
	return !strings.EqualFold(v.Email, userEmail)
}

// EmailVerificationRepository stores the EmailVerifications, at most one for
// each User.
type EmailVerificationRepository interface {
	// Create stores a new EmailVerification of the User for the address, with
	// a new id, no attempts and the current time, in place of the User's
	// earlier one: both happen or neither does.
	//
	// # Possible errors
	//
	//   - NotFound: no User has the id; nothing is stored.
	//   - InvalidArgument: the address is empty or longer than 165 characters.
	//   - Unavailable: the database cannot be reached.
	Create(ctx context.Context, userID, email string) (*EmailVerification, error)

	// Get returns the EmailVerification with the id.
	//
	// # Possible errors
	//
	//   - NotFound: it was replaced, confirmed or never existed.
	//   - Unavailable: the database cannot be reached.
	Get(ctx context.Context, id string) (*EmailVerification, error)

	// GetByUserID returns the User's EmailVerification, usable or not.
	//
	// # Possible errors
	//
	//   - NotFound: the User has none.
	//   - Unavailable: the database cannot be reached.
	GetByUserID(ctx context.Context, userID string) (*EmailVerification, error)

	// CountAttempt adds one attempt to the User's EmailVerification and returns
	// it. Attempts made at the same time are counted one after the other.
	//
	// # Possible errors
	//
	//   - NotFound: the User has none.
	//   - ResourceExhausted: [MaxEmailVerificationAttempts] attempts were made;
	//     nothing is added.
	//   - Unavailable: the database cannot be reached.
	CountAttempt(ctx context.Context, userID string) (*EmailVerification, error)

	// Confirm sets the User's email to the address of the EmailVerification
	// with the id, marks it verified, removes the EmailVerification and returns
	// the User: all of it happens or none.
	//
	// # Possible errors
	//
	//   - NotFound: no EmailVerification has the id.
	//   - AlreadyExists: another User has the address, letter case ignored;
	//     nothing changes.
	//   - Unavailable: the database cannot be reached, or the change cannot be
	//     announced; nothing changes.
	//
	// # Announces
	//
	// USER.email_changed when the address differs from the User's earlier one,
	// letter case ignored: the User as it was before the change (its id, the
	// previous email and whether that one was verified), without its full name,
	// phone number and display name, together with the change. Nothing when
	// the User confirms their own email.
	Confirm(ctx context.Context, id string) (*User, error)
}

// EmailVerificationMailer sends the emails of an EmailVerification
// (EmailVerification.SendCode and SendAddressTakenEmail), written in language
// ("ja" or "en") in the name of Liverty Music. Each email carries emailID, the
// id of its [Email], as the email_id metadata of the message, so
// [EmailFinder.Find] reports it, and returns the id the mail service gave the
// message, empty when the mail service was not asked (an address it never
// delivers to).
type EmailVerificationMailer interface {
	// SendCode sends the code of the EmailVerification to its address. The
	// subject begins with the code, and the email holds no link that confirms
	// the address. It reads the EmailVerification again at the time of the
	// send, so a send tried again never brings a code that stopped working.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the EmailVerification was replaced or confirmed,
	//     or is not usable any more; nothing is sent.
	//   - Unavailable: the mail service or the database cannot be reached.
	//   - Internal: any other failure to send.
	SendCode(ctx context.Context, emailID string, v *EmailVerification, language string) (messageID string, err error)

	// SendAddressTakenEmail tells the owner of the address that somebody tried
	// to use it for another account. It holds no code.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the EmailVerification was replaced or confirmed,
	//     or is not usable any more; nothing is sent.
	//   - Unavailable: the mail service or the database cannot be reached.
	//   - Internal: any other failure to send.
	SendAddressTakenEmail(ctx context.Context, emailID string, v *EmailVerification, language string) (messageID string, err error)
}
