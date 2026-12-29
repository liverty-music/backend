package mail

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

const (
	// emailVerificationCodeTag tags code emails in Postmark's activity log.
	emailVerificationCodeTag = "email-verification-code"
	// emailAddressTakenTag tags the emails that an address has an account.
	emailAddressTakenTag = "email-address-taken"
)

// PostmarkEmailVerificationMailer implements
// [entity.EmailVerificationMailer] with Postmark's transactional message
// stream. The code is a credential, so it is never logged.
type PostmarkEmailVerificationMailer struct {
	postmarkClient
	verifications entity.EmailVerificationRepository
	key           entity.EmailVerificationCodeKey
	now           func() time.Time
}

var _ entity.EmailVerificationMailer = (*PostmarkEmailVerificationMailer)(nil)

// NewPostmarkEmailVerificationMailer creates a mailer that reads the
// EmailVerification from verifications before each send and derives its code
// with key.
func NewPostmarkEmailVerificationMailer(verifications entity.EmailVerificationRepository, key entity.EmailVerificationCodeKey, cfg config.PostmarkConfig, now func() time.Time, logger *logging.Logger) *PostmarkEmailVerificationMailer {
	return newPostmarkEmailVerificationMailer(verifications, key, postmarkAPIURL, cfg, now, logger)
}

func newPostmarkEmailVerificationMailer(verifications entity.EmailVerificationRepository, key entity.EmailVerificationCodeKey, apiURL string, cfg config.PostmarkConfig, now func() time.Time, logger *logging.Logger) *PostmarkEmailVerificationMailer {
	return &PostmarkEmailVerificationMailer{
		postmarkClient: newPostmarkClient(apiURL, cfg, logger),
		verifications:  verifications,
		key:            key,
		now:            now,
	}
}

// current reads the EmailVerification again and fails with FailedPrecondition
// when it stopped working since the send was decided.
func (s *PostmarkEmailVerificationMailer) current(ctx context.Context, v *entity.EmailVerification) (*entity.EmailVerification, error) {
	attrs := []slog.Attr{slog.String("user_id", v.UserID), slog.String("email_verification_id", v.ID)}
	current, err := s.verifications.Get(ctx, v.ID)
	if errors.Is(err, apperr.ErrNotFound) {
		return nil, apperr.New(codes.FailedPrecondition, "the email verification was replaced or confirmed", attrs...)
	}
	if err != nil {
		return nil, err
	}
	if !current.IsUsableAt(s.now()) {
		return nil, apperr.New(codes.FailedPrecondition, "the email verification is not usable any more", attrs...)
	}
	return current, nil
}

// SendCode implements [entity.EmailVerificationMailer].
func (s *PostmarkEmailVerificationMailer) SendCode(ctx context.Context, emailID string, v *entity.EmailVerification, language string) (string, error) {
	current, err := s.current(ctx, v)
	if err != nil {
		return "", err
	}
	subject, body := emailVerificationCodeEmail(language, current.Code(s.key))
	id, err := s.post(ctx, emailID, current.Email, subject, body, emailVerificationCodeTag,
		map[string]string{"user_id": current.UserID}, slog.String("user_id", current.UserID))
	return id, asSendFailure(err)
}

// SendAddressTakenEmail implements [entity.EmailVerificationMailer].
func (s *PostmarkEmailVerificationMailer) SendAddressTakenEmail(ctx context.Context, emailID string, v *entity.EmailVerification, language string) (string, error) {
	current, err := s.current(ctx, v)
	if err != nil {
		return "", err
	}
	subject, body := addressTakenEmail(language)
	id, err := s.post(ctx, emailID, current.Email, subject, body, emailAddressTakenTag,
		map[string]string{"user_id": current.UserID}, slog.String("user_id", current.UserID))
	return id, asSendFailure(err)
}

// asSendFailure gives a failed send the codes of the email ports: Unavailable
// when the mail service cannot be reached and Internal otherwise.
func asSendFailure(err error) error {
	switch {
	case err == nil:
		return nil
	case isTemporary(err):
		return apperr.Wrap(err, codes.Unavailable, "the mail service cannot be reached")
	default:
		return apperr.Wrap(err, codes.Internal, "failed to send the email")
	}
}

// emailVerificationCodeEmail renders the code email in language ("ja" or
// "en"). The subject begins with the code, so it can be read from the
// notification. It holds no link: the code is typed into the app.
func emailVerificationCodeEmail(language, code string) (subject, body string) {
	var b strings.Builder
	if language == "en" {
		b.WriteString("Your Liverty Music verification code:\n\n")
		b.WriteString(code)
		b.WriteString("\n\n")
		b.WriteString("- Type this code in the Liverty Music app.\n")
		b.WriteString("- It works for 1 hour after you asked for it.\n")
		b.WriteString("- Liverty Music never asks for this code anywhere else. Do not tell it to anyone who asks by phone or message.\n")
		b.WriteString("- If you did not ask for it, you can ignore this email.\n\n")
		b.WriteString("Liverty Music\n")
		return code + " is your Liverty Music verification code", b.String()
	}
	b.WriteString("Liverty Music の確認コードです。\n\n")
	b.WriteString(code)
	b.WriteString("\n\n")
	b.WriteString("・このコードを Liverty Music のアプリに入力してください。\n")
	b.WriteString("・コードは、リクエストしてから1時間有効です。\n")
	b.WriteString("・Liverty Music が、アプリ以外でこのコードをお尋ねすることはありません。電話やメッセージで聞かれても、教えないでください。\n")
	b.WriteString("・お心当たりがない場合は、このメールを無視してください。\n\n")
	b.WriteString("Liverty Music\n")
	return code + " は Liverty Music の確認コードです", b.String()
}

// addressTakenEmail renders the email that an address already has an account,
// in language ("ja" or "en"). It holds no code.
func addressTakenEmail(language string) (subject, body string) {
	var b strings.Builder
	if language == "en" {
		b.WriteString("Someone tried to use this email address for another Liverty Music account.\n\n")
		b.WriteString("This address already has a Liverty Music account, so the other account was not changed.\n\n")
		b.WriteString("You can sign in to your account with this address. If you did not ask for this, you can ignore this email.\n\n")
		b.WriteString("Liverty Music\n")
		return "[Liverty Music] This email address already has an account", b.String()
	}
	b.WriteString("Liverty Music の別のアカウントで、このメールアドレスを使おうとする操作がありました。\n\n")
	b.WriteString("このメールアドレスには、すでに Liverty Music のアカウントがあります。そのため、別のアカウントは変更されていません。\n\n")
	b.WriteString("このメールアドレスで、お持ちのアカウントにサインインできます。お心当たりがない場合は、このメールを無視してください。\n\n")
	b.WriteString("Liverty Music\n")
	return "【Liverty Music】このメールアドレスには、すでにアカウントがあります", b.String()
}

// NoopEmailVerificationMailer is used when no Postmark token is configured
// (local development): every call fails with Unavailable.
type NoopEmailVerificationMailer struct {
	logger *logging.Logger
}

var _ entity.EmailVerificationMailer = (*NoopEmailVerificationMailer)(nil)

// NewNoopEmailVerificationMailer creates a NoopEmailVerificationMailer.
func NewNoopEmailVerificationMailer(logger *logging.Logger) *NoopEmailVerificationMailer {
	return &NoopEmailVerificationMailer{logger: logger}
}

// SendCode returns Unavailable because no Postmark token is set.
func (s *NoopEmailVerificationMailer) SendCode(ctx context.Context, _ string, v *entity.EmailVerification, _ string) (string, error) {
	return "", s.skip(ctx, v)
}

// SendAddressTakenEmail returns Unavailable because no Postmark token is set.
func (s *NoopEmailVerificationMailer) SendAddressTakenEmail(ctx context.Context, _ string, v *entity.EmailVerification, _ string) (string, error) {
	return "", s.skip(ctx, v)
}

func (s *NoopEmailVerificationMailer) skip(ctx context.Context, v *entity.EmailVerification) error {
	s.logger.Warn(ctx, "email verification email skipped: POSTMARK_SERVER_TOKEN is not configured",
		slog.String("user_id", v.UserID))
	return apperr.New(codes.Unavailable, "email is not configured")
}
