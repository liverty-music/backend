package mail_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/mail"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newEmailChangeNoticeSender(t *testing.T, stub *stubPostmark) *mail.PostmarkEmailChangeNoticeSender {
	t.Helper()
	logger, err := logging.New()
	require.NoError(t, err)
	japanTime, err := time.LoadLocation("Asia/Tokyo")
	require.NoError(t, err)
	return mail.NewPostmarkEmailChangeNoticeSenderForTest("https://liverty-music.app", japanTime, stub.serve(t).URL, "server-token", logger)
}

func TestPostmarkEmailChangeNoticeSender_SendEmailChangeNotice(t *testing.T) {
	t.Parallel()
	// 2026-12-29 03:04 UTC is 12:04 in Japan.
	at := time.Date(2026, 12, 29, 3, 4, 0, 0, time.UTC)
	fan := &entity.User{ID: "user-1", Email: "new@example.com", PreferredLanguage: "ja"}

	// @spec components/entity/user/send-email-change-notice "Change requested"
	// @spec components/entity/user/send-email-change-notice "The email carries the Email id"
	t.Run("tells the old address a change was requested", func(t *testing.T) {
		t.Parallel()
		stub := &stubPostmark{status: http.StatusOK}

		err := errOf(newEmailChangeNoticeSender(t, stub).SendEmailChangeNotice(context.Background(), "email-1", fan, "fan@example.com", entity.EmailChangeRequested, at))

		require.NoError(t, err)
		require.Len(t, stub.sent, 1)
		sent := stub.sent[0]
		assert.Equal(t, "fan@example.com", sent["To"])
		assert.Equal(t, "【Liverty Music】メールアドレスの変更がリクエストされました", sent["Subject"])
		assert.Equal(t, "Liverty Music のアカウントで、メールアドレスの変更がリクエストされました。\n"+
			"新しいメールアドレスが確認されるまで、このメールアドレスが引き続き使われます。\n\n"+
			"日時: 2026年12月29日 12:04 (日本時間)\n\n"+
			"ご自身で操作した場合は、対応は不要です。\n\n"+
			"お心当たりがない場合は、第三者があなたのアカウントを操作した可能性があります。\n"+
			"・サポートにご連絡ください: support@liverty-music.app\n"+
			"・サインインできる場合は、設定画面で見覚えのないパスキーを削除してください: https://liverty-music.app/settings/passkeys\n\n"+
			"Liverty Music\n",
			sent["TextBody"])
		assert.NotContains(t, sent["TextBody"], "new@example.com", "the new address is not named")
		stub.requireFindable(t, "email-1")
	})

	// @spec components/entity/user/send-email-change-notice "Change done"
	t.Run("tells the old address the account no longer uses it", func(t *testing.T) {
		t.Parallel()
		stub := &stubPostmark{status: http.StatusOK}
		english := &entity.User{ID: "user-1", Email: "new@example.com", PreferredLanguage: "en"}

		err := errOf(newEmailChangeNoticeSender(t, stub).SendEmailChangeNotice(context.Background(), "email-1", english, "fan@example.com", entity.EmailChangeDone, at))

		require.NoError(t, err)
		require.Len(t, stub.sent, 1)
		sent := stub.sent[0]
		assert.Equal(t, "fan@example.com", sent["To"])
		assert.Equal(t, "[Liverty Music] The email address of your account was changed", sent["Subject"])
		body, _ := sent["TextBody"].(string)
		assert.Contains(t, body, "no longer uses this address")
		assert.Contains(t, body, "Dec 29, 2026 12:04 (Japan time)")
		assert.Contains(t, body, "support@liverty-music.app")
		assert.NotContains(t, body, "new@example.com")
	})

	// @spec components/entity/user/send-email-change-notice "Mail service down"
	t.Run("fails with Unavailable when the mail service is down", func(t *testing.T) {
		t.Parallel()
		stub := &stubPostmark{status: http.StatusServiceUnavailable}

		err := errOf(newEmailChangeNoticeSender(t, stub).SendEmailChangeNotice(context.Background(), "email-1", fan, "fan@example.com", entity.EmailChangeDone, at))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}
