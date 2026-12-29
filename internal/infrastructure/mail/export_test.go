package mail

import (
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-logging/logging"
)

// testConfig is the Postmark settings of the senders under test.
func testConfig(serverToken string) config.PostmarkConfig {
	return config.PostmarkConfig{
		ServerToken:    serverToken,
		FromAddress:    "noreply@mail.dev.liverty-music.app",
		ReplyToAddress: "support@liverty-music.app",
		MessageStream:  "outbound",
	}
}

// NewPostmarkOrderMailerForTest points the sender at a stub Postmark API.
func NewPostmarkOrderMailerForTest(apiURL, serverToken string, logger *logging.Logger) *PostmarkOrderMailer {
	return newPostmarkOrderMailer(apiURL, testConfig(serverToken), logger)
}

// NewPostmarkSignInLinkSenderForTest points the sender at a stub Postmark API.
func NewPostmarkSignInLinkSenderForTest(consoleBaseURL, apiURL, serverToken string, logger *logging.Logger) *PostmarkSignInLinkSender {
	return newPostmarkSignInLinkSender(consoleBaseURL, apiURL, testConfig(serverToken), logger)
}

// NewPostmarkResaleSoldSenderForTest points the sender at a stub Postmark API.
func NewPostmarkResaleSoldSenderForTest(apiURL, serverToken string, logger *logging.Logger) *PostmarkResaleSoldSender {
	return newPostmarkResaleSoldSender(apiURL, testConfig(serverToken), logger)
}

// NewPostmarkPasskeyRegistrationLinkSenderForTest points the sender at a stub Postmark API.
func NewPostmarkPasskeyRegistrationLinkSenderForTest(links PasskeyRegistrationLinkIssuer, apiURL, serverToken string, logger *logging.Logger) *PostmarkPasskeyRegistrationLinkSender {
	return newPostmarkPasskeyRegistrationLinkSender(links, apiURL, testConfig(serverToken), logger)
}

// NewPostmarkPasskeyChangeSenderForTest points the sender at a stub Postmark API.
func NewPostmarkPasskeyChangeSenderForTest(fanWebBaseURL string, japanTime *time.Location, apiURL, serverToken string, logger *logging.Logger) *PostmarkPasskeyChangeSender {
	return newPostmarkPasskeyChangeSender(fanWebBaseURL, japanTime, apiURL, testConfig(serverToken), logger)
}

// NewPostmarkEmailVerificationSenderForTest points the sender at a stub Postmark API.
func NewPostmarkEmailVerificationSenderForTest(codes EmailVerificationCodeIssuer, fanWebBaseURL, apiURL, serverToken string, logger *logging.Logger) *PostmarkEmailVerificationSender {
	return newPostmarkEmailVerificationSender(codes, fanWebBaseURL, apiURL, testConfig(serverToken), logger)
}

// NewPostmarkLotteryLossSenderForTest points the sender at a stub Postmark API.
func NewPostmarkLotteryLossSenderForTest(apiURL, serverToken string, logger *logging.Logger) *PostmarkLotteryLossSender {
	return newPostmarkLotteryLossSender(apiURL, testConfig(serverToken), logger)
}

// NewPostmarkResaleEntryEndedSenderForTest points the sender at a stub
// Postmark API.
func NewPostmarkResaleEntryEndedSenderForTest(apiURL, serverToken string, logger *logging.Logger) *PostmarkResaleEntryEndedSender {
	return newPostmarkResaleEntryEndedSender(apiURL, testConfig(serverToken), logger)
}

// NewPostmarkEmailFinderForTest points the finder at a stub Postmark search.
func NewPostmarkEmailFinderForTest(searchURL, serverToken string, logger *logging.Logger) *PostmarkEmailFinder {
	return newPostmarkEmailFinder(searchURL, testConfig(serverToken), logger)
}

// NewPostmarkEmailVerificationMailerForTest points the mailer at a stub
// Postmark API.
func NewPostmarkEmailVerificationMailerForTest(verifications entity.EmailVerificationRepository, key entity.EmailVerificationCodeKey, apiURL, serverToken string, now func() time.Time, logger *logging.Logger) *PostmarkEmailVerificationMailer {
	return newPostmarkEmailVerificationMailer(verifications, key, apiURL, testConfig(serverToken), now, logger)
}

// NewPostmarkEmailChangeNoticeSenderForTest points the sender at a stub
// Postmark API.
func NewPostmarkEmailChangeNoticeSenderForTest(fanWebBaseURL string, japanTime *time.Location, apiURL, serverToken string, logger *logging.Logger) *PostmarkEmailChangeNoticeSender {
	return newPostmarkEmailChangeNoticeSender(fanWebBaseURL, japanTime, apiURL, testConfig(serverToken), logger)
}
