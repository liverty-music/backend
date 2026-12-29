package mail_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/mail"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

var codeKey = entity.EmailVerificationCodeKey("0123456789abcdef0123456789abcdef")

// newCodeMailer returns a mailer over stub whose clock is now and whose
// repository answers Get for the given EmailVerification with v, or err.
func newCodeMailer(t *testing.T, stub *stubPostmark, now time.Time, v *entity.EmailVerification, err error) *mail.PostmarkEmailVerificationMailer {
	t.Helper()
	repo := entitymocks.NewMockEmailVerificationRepository(t)
	repo.EXPECT().Get(mock.Anything, mock.Anything).Return(v, err).Maybe()
	logger, lerr := logging.New()
	require.NoError(t, lerr)
	return mail.NewPostmarkEmailVerificationMailerForTest(repo, codeKey, stub.serve(t).URL, "server-token", func() time.Time { return now }, logger)
}

func pendingVerification(address string, createTime time.Time) *entity.EmailVerification {
	return &entity.EmailVerification{ID: "019b0000-0000-7000-8000-00000000000a", UserID: "user-1", Email: address, CreateTime: createTime}
}

func TestPostmarkEmailVerificationMailer_SendCode(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	v := pendingVerification("fan@example.com", now.Add(-time.Minute))

	// @spec components/entity/email-verification/send-code "Japanese email"
	// @spec components/entity/email-verification/send-code "The email carries the Email id"
	t.Run("sends one Japanese email whose subject begins with the code and holds no link", func(t *testing.T) {
		t.Parallel()
		stub := &stubPostmark{status: http.StatusOK}

		err := errOf(newCodeMailer(t, stub, now, v, nil).SendCode(context.Background(), "email-1", v, "ja"))

		require.NoError(t, err)
		require.Len(t, stub.sent, 1, "one email")
		sent := stub.sent[0]
		code := v.Code(codeKey)
		assert.Equal(t, "fan@example.com", sent["To"])
		assert.Equal(t, code+" は Liverty Music の確認コードです", sent["Subject"])
		assert.Equal(t, "Liverty Music の確認コードです。\n\n"+
			code+"\n\n"+
			"・このコードを Liverty Music のアプリに入力してください。\n"+
			"・コードは、リクエストしてから1時間有効です。\n"+
			"・Liverty Music が、アプリ以外でこのコードをお尋ねすることはありません。電話やメッセージで聞かれても、教えないでください。\n"+
			"・お心当たりがない場合は、このメールを無視してください。\n\n"+
			"Liverty Music\n",
			sent["TextBody"])
		assert.NotContains(t, sent["TextBody"], "http", "no link confirms anything")
		assert.Equal(t, "email-1", sent["Metadata"].(map[string]any)["email_id"])
		stub.requireFindable(t, "email-1")
	})

	t.Run("sends the English email", func(t *testing.T) {
		t.Parallel()
		stub := &stubPostmark{status: http.StatusOK}

		err := errOf(newCodeMailer(t, stub, now, v, nil).SendCode(context.Background(), "email-1", v, "en"))

		require.NoError(t, err)
		require.Len(t, stub.sent, 1)
		assert.Equal(t, v.Code(codeKey)+" is your Liverty Music verification code", stub.sent[0]["Subject"])
		assert.NotContains(t, stub.sent[0]["TextBody"], "http")
	})

	stopped := []struct {
		name string
		row  *entity.EmailVerification
		err  error
	}{
		// @spec components/entity/email-verification/send-code "Replaced while the mail service was down"
		{name: "replaced or confirmed", err: apperr.New(codes.NotFound, "gone")},
		{name: "not usable any more", row: pendingVerification("fan@example.com", now.Add(-time.Hour))},
	}
	for _, tt := range stopped {
		t.Run("sends nothing for a code "+tt.name, func(t *testing.T) {
			t.Parallel()
			stub := &stubPostmark{status: http.StatusOK}

			err := errOf(newCodeMailer(t, stub, now, tt.row, tt.err).SendCode(context.Background(), "email-1", v, "ja"))

			assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
			assert.Empty(t, stub.sent)
		})
	}

	failures := []struct {
		name   string
		status int
		want   error
	}{
		// @spec components/entity/email-verification/send-code "Mail service down"
		{name: "the mail service is down", status: http.StatusServiceUnavailable, want: apperr.ErrUnavailable},
		{name: "the mail service refuses the email", status: http.StatusUnprocessableEntity, want: apperr.ErrInternal},
	}
	for _, tt := range failures {
		t.Run("fails when "+tt.name, func(t *testing.T) {
			t.Parallel()
			stub := &stubPostmark{status: tt.status}

			err := errOf(newCodeMailer(t, stub, now, v, nil).SendCode(context.Background(), "email-1", v, "ja"))

			assert.ErrorIs(t, err, tt.want)
		})
	}
}

func TestPostmarkEmailVerificationMailer_SendAddressTakenEmail(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	v := pendingVerification("taken@example.com", now)

	// @spec components/entity/email-verification/send-address-taken-email "Address with an account"
	// @spec components/entity/email-verification/send-address-taken-email "The email carries the Email id"
	t.Run("sends one email without a code", func(t *testing.T) {
		t.Parallel()
		stub := &stubPostmark{status: http.StatusOK}

		err := errOf(newCodeMailer(t, stub, now, v, nil).SendAddressTakenEmail(context.Background(), "email-1", v, "ja"))

		require.NoError(t, err)
		require.Len(t, stub.sent, 1)
		sent := stub.sent[0]
		assert.Equal(t, "taken@example.com", sent["To"])
		assert.Equal(t, "【Liverty Music】このメールアドレスには、すでにアカウントがあります", sent["Subject"])
		body, _ := sent["TextBody"].(string)
		assert.Contains(t, body, "すでに Liverty Music のアカウントがあります")
		assert.Contains(t, body, "無視してください")
		assert.NotContains(t, body+sent["Subject"].(string), v.Code(codeKey))
		stub.requireFindable(t, "email-1")
	})

	t.Run("sends nothing once replaced", func(t *testing.T) {
		t.Parallel()
		stub := &stubPostmark{status: http.StatusOK}

		err := errOf(newCodeMailer(t, stub, now, nil, apperr.New(codes.NotFound, "gone")).SendAddressTakenEmail(context.Background(), "email-1", v, "en"))

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Empty(t, stub.sent)
	})
}
