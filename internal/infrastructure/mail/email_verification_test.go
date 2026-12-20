package mail_test

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/mail"
	mailmocks "github.com/liverty-music/backend/internal/infrastructure/mail/mocks"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// issues returns an identity-service mock whose sign-up code (Issue) answers
// with the address and code, or err.
func issues(t *testing.T, err error) *mailmocks.MockEmailVerificationCodeIssuer {
	t.Helper()
	m := mailmocks.NewMockEmailVerificationCodeIssuer(t)
	if err != nil {
		m.EXPECT().IssueEmailVerificationCode(mock.Anything, "zitadel-fan-1").Return("", "", err).Once()
	} else {
		m.EXPECT().IssueEmailVerificationCode(mock.Anything, "zitadel-fan-1").Return("fan@example.com", "AB12CD", nil).Once()
	}
	return m
}

// reissues is issues for the resend code (Reissue).
func reissues(t *testing.T, err error) *mailmocks.MockEmailVerificationCodeIssuer {
	t.Helper()
	m := mailmocks.NewMockEmailVerificationCodeIssuer(t)
	if err != nil {
		m.EXPECT().ReissueEmailVerificationCode(mock.Anything, "zitadel-fan-1").Return("", "", err).Once()
	} else {
		m.EXPECT().ReissueEmailVerificationCode(mock.Anything, "zitadel-fan-1").Return("fan@example.com", "AB12CD", nil).Once()
	}
	return m
}

func newEmailVerificationSender(t *testing.T, codes mail.EmailVerificationCodeIssuer, stub *stubPostmark) (*mail.PostmarkEmailVerificationSender, *bytes.Buffer) {
	t.Helper()
	srv := stub.serve(t)
	logs := &bytes.Buffer{}
	logger, err := logging.New(logging.WithWriter(logs))
	require.NoError(t, err)
	return mail.NewPostmarkEmailVerificationSenderForTest(codes, "https://liverty-music.app", srv.URL, "server-token", logger), logs
}

func TestPostmarkEmailVerificationSender(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const userID = "019a0000-0000-7000-8000-000000000001"
	wantLink := "https://liverty-music.app/verify-email?" + url.Values{"user": {userID}, "code": {"AB12CD"}}.Encode()

	// @spec components/entity/user/send-verification "The email carries the Email id"
	// @spec components/entity/user/send-verification "Unverified user"
	t.Run("sends an English fan an English email linking to the email verification screen", func(t *testing.T) {
		t.Parallel()
		issuer := issues(t, nil)
		stub := &stubPostmark{status: http.StatusOK}
		sender, logs := newEmailVerificationSender(t, issuer, stub)

		err := errOf(sender.SendVerification(ctx, "email-1", &entity.User{ID: userID, ProviderUserID: "zitadel-fan-1", PreferredLanguage: "en"}))

		require.NoError(t, err)
		require.Len(t, stub.sent, 1)
		assert.Equal(t, "email-1", stub.sent[0]["Metadata"].(map[string]any)["email_id"], "the email carries the Email id")
		stub.requireFindable(t, "email-1")
		sent := stub.sent[0]
		assert.Equal(t, "fan@example.com", sent["To"])
		assert.Equal(t, "[Liverty Music] Verify your email address", sent["Subject"])
		assert.Equal(t, "email-verification", sent["Tag"])
		body, _ := sent["TextBody"].(string)
		assert.Contains(t, body, wantLink)
		assert.Contains(t, body, "1 hour")
		assert.Contains(t, body, "If you did not sign up for Liverty Music, you can ignore this email.")
		assert.NotContains(t, logs.String(), "AB12CD", "neither the code nor the link is logged")
	})

	t.Run("writes in Japanese when the fan has no preferred language", func(t *testing.T) {
		t.Parallel()
		issuer := issues(t, nil)
		stub := &stubPostmark{status: http.StatusOK}
		sender, _ := newEmailVerificationSender(t, issuer, stub)

		err := errOf(sender.SendVerification(ctx, "email-1", &entity.User{ID: userID, ProviderUserID: "zitadel-fan-1"}))

		require.NoError(t, err)
		require.Len(t, stub.sent, 1)
		assert.Equal(t, "【Liverty Music】メールアドレスの確認", stub.sent[0]["Subject"])
		body, _ := stub.sent[0]["TextBody"].(string)
		assert.Contains(t, body, wantLink)
		assert.Contains(t, body, "1時間")
		assert.Contains(t, body, "お心当たりがない場合は、このメールを無視してください")
		assert.NotContains(t, body, "Zitadel")
	})

	// @spec components/entity/user/send-verification "Sending fails"
	t.Run("an email the mail service cannot take is Unavailable", func(t *testing.T) {
		t.Parallel()
		issuer := issues(t, nil)
		sender, _ := newEmailVerificationSender(t, issuer, &stubPostmark{status: http.StatusInternalServerError})

		err := errOf(sender.SendVerification(ctx, "email-1", &entity.User{ID: userID, ProviderUserID: "zitadel-fan-1"}))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	// @spec components/entity/user/send-verification "Already verified"
	t.Run("an address already verified at sign-up sends nothing and is FailedPrecondition", func(t *testing.T) {
		t.Parallel()
		issuer := issues(t, apperr.New(codes.FailedPrecondition, "email is already verified"))
		stub := &stubPostmark{status: http.StatusOK}
		sender, _ := newEmailVerificationSender(t, issuer, stub)

		err := errOf(sender.SendVerification(ctx, "email-1", &entity.User{ID: userID, ProviderUserID: "zitadel-fan-1"}))

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Empty(t, stub.sent)
	})

	t.Run("an unreachable identity service at sign-up is Unavailable", func(t *testing.T) {
		t.Parallel()
		issuer := issues(t, apperr.New(codes.Unavailable, "identity service down"))
		stub := &stubPostmark{status: http.StatusOK}
		sender, _ := newEmailVerificationSender(t, issuer, stub)

		err := errOf(sender.SendVerification(ctx, "email-1", &entity.User{ID: userID, ProviderUserID: "zitadel-fan-1"}))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Empty(t, stub.sent)
	})

	// @spec components/entity/user/resend-verification "The email carries the Email id"
	t.Run("the resent email carries the Email id", func(t *testing.T) {
		t.Parallel()
		stub := &stubPostmark{status: http.StatusOK}
		sender, _ := newEmailVerificationSender(t, reissues(t, nil), stub)

		err := errOf(sender.ResendVerification(ctx, "email-1", &entity.User{ID: userID, ProviderUserID: "zitadel-fan-1"}))

		require.NoError(t, err)
		require.Len(t, stub.sent, 1)
		assert.Equal(t, "email-1", stub.sent[0]["Metadata"].(map[string]any)["email_id"])
		stub.requireFindable(t, "email-1")
	})

	resendTests := []struct {
		name     string
		issueErr error
		wantErr  error
		wantSent int
	}{
		// @spec components/entity/user/resend-verification "Earlier code exists"
		// @spec components/entity/user/resend-verification "No earlier code"
		// @spec components/infrastructure/backend/process/identity-provider-credentials "Fan requests a verification resend"
		{name: "the resend asks the identity service for a fresh code and emails it", wantSent: 1},
		// @spec components/entity/user/resend-verification "Already verified"
		{name: "an already verified address sends nothing and is FailedPrecondition", issueErr: apperr.New(codes.FailedPrecondition, "email is already verified"), wantErr: apperr.ErrFailedPrecondition},
		// @spec components/entity/user/resend-verification "Other failure"
		{name: "any other failure is Internal", issueErr: apperr.New(codes.Internal, "identity service failed"), wantErr: apperr.ErrInternal},
		{name: "an unreachable identity service is Unavailable", issueErr: apperr.New(codes.Unavailable, "identity service down"), wantErr: apperr.ErrUnavailable},
	}
	for _, tt := range resendTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			issuer := reissues(t, tt.issueErr)
			stub := &stubPostmark{status: http.StatusOK}
			sender, _ := newEmailVerificationSender(t, issuer, stub)

			err := errOf(sender.ResendVerification(ctx, "email-1", &entity.User{ID: userID, ProviderUserID: "zitadel-fan-1"}))

			require.Len(t, stub.sent, tt.wantSent)
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			body, _ := stub.sent[0]["TextBody"].(string)
			assert.Contains(t, body, wantLink)
		})
	}
}
