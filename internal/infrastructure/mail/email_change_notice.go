package mail

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

// emailChangeNoticeTag tags email change notices in Postmark's activity log.
const emailChangeNoticeTag = "email-change-notice"

// PostmarkEmailChangeNoticeSender implements
// [entity.EmailChangeNoticeSender] with Postmark's transactional message
// stream. The support address it names is the Reply-To address.
type PostmarkEmailChangeNoticeSender struct {
	postmarkClient
	// fanWebBaseURL is the fan web origin, e.g. https://liverty-music.app.
	fanWebBaseURL string
	// japanTime is the Asia/Tokyo location the time is shown in.
	japanTime *time.Location
}

var _ entity.EmailChangeNoticeSender = (*PostmarkEmailChangeNoticeSender)(nil)

// NewPostmarkEmailChangeNoticeSender creates a sender with the given Postmark
// settings whose links open the fan web at fanWebBaseURL and whose times are
// shown in japanTime.
func NewPostmarkEmailChangeNoticeSender(fanWebBaseURL string, japanTime *time.Location, cfg config.PostmarkConfig, logger *logging.Logger) *PostmarkEmailChangeNoticeSender {
	return newPostmarkEmailChangeNoticeSender(fanWebBaseURL, japanTime, postmarkAPIURL, cfg, logger)
}

func newPostmarkEmailChangeNoticeSender(fanWebBaseURL string, japanTime *time.Location, apiURL string, cfg config.PostmarkConfig, logger *logging.Logger) *PostmarkEmailChangeNoticeSender {
	return &PostmarkEmailChangeNoticeSender{
		postmarkClient: newPostmarkClient(apiURL, cfg, logger),
		fanWebBaseURL:  strings.TrimRight(fanWebBaseURL, "/"),
		japanTime:      japanTime,
	}
}

// SendEmailChangeNotice implements [entity.EmailChangeNoticeSender].
func (s *PostmarkEmailChangeNoticeSender) SendEmailChangeNotice(ctx context.Context, emailID string, user *entity.User, oldEmail string, change entity.EmailChange, at time.Time) (string, error) {
	attrs := []slog.Attr{slog.String("user_id", user.ID), slog.String("change", string(change))}
	if oldEmail == "" || !change.IsValid() {
		return "", apperr.New(codes.Internal, "the old address and a known change are needed", attrs...)
	}
	subject, body := s.emailChangeEmail(user.EmailLanguage(), change, at)
	id, err := s.post(ctx, emailID, oldEmail, subject, body, emailChangeNoticeTag,
		map[string]string{"user_id": user.ID, "change": string(change)}, attrs...)
	return id, asSendFailure(err)
}

// emailChangeEmail renders the notice in language ("ja" or "en"). It never
// names the new address.
func (s *PostmarkEmailChangeNoticeSender) emailChangeEmail(language string, change entity.EmailChange, at time.Time) (subject, body string) {
	at = at.In(s.japanTime)
	passkeysURL := s.fanWebBaseURL + "/settings/passkeys"
	done := change == entity.EmailChangeDone

	var b strings.Builder
	if language == "en" {
		if done {
			subject = "[Liverty Music] The email address of your account was changed"
			b.WriteString("The email address of your Liverty Music account was changed. Your account no longer uses this address.\n\n")
		} else {
			subject = "[Liverty Music] A change of your email address was requested"
			b.WriteString("A change of the email address of your Liverty Music account was requested.\n")
			b.WriteString("This address stays in use until the new one is confirmed.\n\n")
		}
		fmt.Fprintf(&b, "Time: %s (Japan time)\n\n", at.Format("Jan 2, 2006 15:04"))
		b.WriteString("If you asked for this, no action is needed.\n\n")
		b.WriteString("If you did not, someone else may have access to your account:\n")
		fmt.Fprintf(&b, "- Contact our support: %s\n", s.replyToAddress)
		fmt.Fprintf(&b, "- If you can sign in, remove any passkey you do not recognize in Settings: %s\n\n", passkeysURL)
		b.WriteString("Liverty Music\n")
		return subject, b.String()
	}

	if done {
		subject = "【Liverty Music】アカウントのメールアドレスが変更されました"
		b.WriteString("Liverty Music のアカウントのメールアドレスが変更されました。このメールアドレスは、アカウントで使われなくなりました。\n\n")
	} else {
		subject = "【Liverty Music】メールアドレスの変更がリクエストされました"
		b.WriteString("Liverty Music のアカウントで、メールアドレスの変更がリクエストされました。\n")
		b.WriteString("新しいメールアドレスが確認されるまで、このメールアドレスが引き続き使われます。\n\n")
	}
	fmt.Fprintf(&b, "日時: %d年%d月%d日 %s (日本時間)\n\n", at.Year(), int(at.Month()), at.Day(), at.Format("15:04"))
	b.WriteString("ご自身で操作した場合は、対応は不要です。\n\n")
	b.WriteString("お心当たりがない場合は、第三者があなたのアカウントを操作した可能性があります。\n")
	fmt.Fprintf(&b, "・サポートにご連絡ください: %s\n", s.replyToAddress)
	fmt.Fprintf(&b, "・サインインできる場合は、設定画面で見覚えのないパスキーを削除してください: %s\n\n", passkeysURL)
	b.WriteString("Liverty Music\n")
	return subject, b.String()
}

// NoopEmailChangeNoticeSender is used when no Postmark token is configured
// (local development): every call fails with Unavailable.
type NoopEmailChangeNoticeSender struct {
	logger *logging.Logger
}

var _ entity.EmailChangeNoticeSender = (*NoopEmailChangeNoticeSender)(nil)

// NewNoopEmailChangeNoticeSender creates a NoopEmailChangeNoticeSender.
func NewNoopEmailChangeNoticeSender(logger *logging.Logger) *NoopEmailChangeNoticeSender {
	return &NoopEmailChangeNoticeSender{logger: logger}
}

// SendEmailChangeNotice returns Unavailable because no Postmark token is set.
func (s *NoopEmailChangeNoticeSender) SendEmailChangeNotice(ctx context.Context, _ string, user *entity.User, _ string, _ entity.EmailChange, _ time.Time) (string, error) {
	s.logger.Warn(ctx, "email change notice skipped: POSTMARK_SERVER_TOKEN is not configured",
		slog.String("user_id", user.ID))
	return "", apperr.New(codes.Unavailable, "email is not configured")
}
