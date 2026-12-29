package entity

import (
	"context"
	"time"
)

// EmailKind is which email an [Email] is. It is stored verbatim in emails.kind
// and tags the message in the mail service's activity.
type EmailKind string

const (
	// EmailKindOrderConfirmation is the purchase confirmation of an Order.
	EmailKindOrderConfirmation EmailKind = "order_confirmation"
	// EmailKindOrderCancellation tells a user that their Order's concert is cancelled.
	EmailKindOrderCancellation EmailKind = "order_cancellation"
	// EmailKindOrderRefund tells a user that their Order was refunded.
	EmailKindOrderRefund EmailKind = "order_refund"
	// EmailKindLotteryLoss tells a user that their lottery entry lost.
	EmailKindLotteryLoss EmailKind = "lottery_loss"
	// EmailKindResaleEntryEnded tells a user that their resale entry ended without a ticket.
	EmailKindResaleEntryEnded EmailKind = "resale_entry_ended"
	// EmailKindResaleSold tells a user that their resale listing sold.
	EmailKindResaleSold EmailKind = "resale_sold"
	// EmailKindUserVerification carries a User's email verification code.
	EmailKindUserVerification EmailKind = "user_verification"
	// EmailKindPasskeyRegistrationLink carries a User's passkey registration link.
	EmailKindPasskeyRegistrationLink EmailKind = "passkey_registration_link"
	// EmailKindPasskeyChange tells a User that a passkey was added to or removed from their account.
	EmailKindPasskeyChange EmailKind = "passkey_change"
	// EmailKindSignInLinks carries an address's Organizer sign-in links.
	EmailKindSignInLinks EmailKind = "sign_in_links"
	// EmailKindEmailVerificationCode carries the code of an EmailVerification.
	EmailKindEmailVerificationCode EmailKind = "email_verification_code"
	// EmailKindEmailAddressTaken tells the owner of an address that somebody
	// tried to use it for another account.
	EmailKindEmailAddressTaken EmailKind = "email_address_taken"
	// EmailKindEmailChangeRequested tells the old address that a change of the
	// account's email was requested.
	EmailKindEmailChangeRequested EmailKind = "email_change_requested"
	// EmailKindEmailChangeDone tells the old address that the account's email
	// was changed.
	EmailKindEmailChangeDone EmailKind = "email_change_done"
)

// Valid reports whether k is one of the kinds above.
func (k EmailKind) Valid() bool {
	switch k {
	case EmailKindOrderConfirmation, EmailKindOrderCancellation, EmailKindOrderRefund,
		EmailKindLotteryLoss, EmailKindResaleEntryEnded, EmailKindResaleSold,
		EmailKindUserVerification, EmailKindPasskeyRegistrationLink, EmailKindPasskeyChange,
		EmailKindSignInLinks, EmailKindEmailVerificationCode, EmailKindEmailAddressTaken,
		EmailKindEmailChangeRequested, EmailKindEmailChangeDone:
		return true
	}
	return false
}

// Email is one email the product decided to send. The product keeps its id and
// kind; the address, the subject and the body are not kept, and the mail
// service holds the sent message and finds it by the id ([EmailFinder]).
type Email struct {
	// ID is the UUIDv7 that names the email, also to the mail service.
	ID string
	// Kind is which email it is.
	Kind EmailKind
	// CreateTime is when the send was decided.
	CreateTime time.Time
}

// EmailRepository stores the Emails.
type EmailRepository interface {
	// Create stores an Email of the kind with a new id and the current time, and
	// returns it. A step that runs again must not call it again: the caller runs
	// it as a transaction step, whose record keeps the first result.
	//
	// # Possible errors
	//
	//   - InvalidArgument: the kind is empty or is not a known kind.
	//   - Unavailable: the database cannot be reached.
	//   - Internal: database failure.
	Create(ctx context.Context, kind EmailKind) (*Email, error)
}

// EmailFinder asks the mail service whether it has the message of an Email.
type EmailFinder interface {
	// Find reports the id the mail service gave the message that carries the
	// Email id, and false when it has none. The mail service reports a message
	// for its retention period (45 days unless the account changes it), and may
	// report one only some seconds after accepting it.
	//
	// # Possible errors
	//
	//   - Unavailable: the mail service cannot be asked, or answers with an error
	//     that a later try may not.
	//   - DeadlineExceeded: the mail service did not answer in time.
	//   - Internal: the answer cannot be read.
	Find(ctx context.Context, id string) (messageID string, found bool, err error)
}
