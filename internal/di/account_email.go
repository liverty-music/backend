package di

import (
	"fmt"
	"time"

	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/identity"
	"github.com/liverty-music/backend/internal/infrastructure/mail"
	infrazitadel "github.com/liverty-music/backend/internal/infrastructure/zitadel"
	"github.com/liverty-music/backend/pkg/config"
)

// newEmailVerifier returns the sender of verification emails, whose
// codes the identity service issues and whose links open the fan web (origin
// derived from the issuer), or nil without IDENTITY_SERVICE_URL (local
// development), which makes the verification handlers skip with a warning.
// Without a Postmark token (local development) the sender fails every send.
func newEmailVerifier(cfg *config.AccountEmailConfig, logger *logging.Logger) (entity.EmailVerifier, error) {
	if cfg.IdentityServiceURL == "" {
		return nil, nil
	}
	if cfg.Postmark.ServerToken == "" {
		return mail.NewNoopEmailVerificationSender(logger), nil
	}
	fanWebBaseURL, err := infrazitadel.FanWebBaseURLFromIssuer(cfg.ZitadelDomain)
	if err != nil {
		return nil, fmt.Errorf("derive fan web base url: %w", err)
	}
	return mail.NewPostmarkEmailVerificationSender(identity.NewUserClient(cfg.IdentityServiceURL), fanWebBaseURL,
		cfg.Postmark, logger), nil
}

// newEmailVerificationMailer returns the mailer of EmailVerification codes:
// Postmark when its server token is set, else (local development) a mailer
// that fails with Unavailable.
func newEmailVerificationMailer(verifications entity.EmailVerificationRepository, key entity.EmailVerificationCodeKey, cfg *config.AccountEmailConfig, logger *logging.Logger) entity.EmailVerificationMailer {
	if cfg.Postmark.ServerToken == "" {
		return mail.NewNoopEmailVerificationMailer(logger)
	}
	return mail.NewPostmarkEmailVerificationMailer(verifications, key, cfg.Postmark, time.Now, logger)
}

// newEmailChangeNoticeSender returns the sender of the notices to an old
// address, like newPasskeyChangeEmailSender.
func newEmailChangeNoticeSender(cfg *config.AccountEmailConfig, japanTime *time.Location, logger *logging.Logger) (entity.EmailChangeNoticeSender, error) {
	if cfg.Postmark.ServerToken == "" {
		return mail.NewNoopEmailChangeNoticeSender(logger), nil
	}
	fanWebBaseURL, err := infrazitadel.FanWebBaseURLFromIssuer(cfg.ZitadelDomain)
	if err != nil {
		return nil, fmt.Errorf("derive fan web base url: %w", err)
	}
	return mail.NewPostmarkEmailChangeNoticeSender(fanWebBaseURL, japanTime, cfg.Postmark, logger), nil
}

// newIdentityEmailSetter returns the identity service's client that gives a
// fan's identity their email. Without the identity service (local
// development) it is nil, and applying an email change fails.
func newIdentityEmailSetter(cfg *config.AccountEmailConfig) entity.IdentityEmailSetter {
	if cfg.IdentityServiceURL == "" {
		return nil
	}
	return identity.NewUserClient(cfg.IdentityServiceURL)
}

// newIdentityRemover returns the identity service's client that removes a
// fan's sign-in identity. Without the identity service (local development) it
// is nil, and a removal fails.
func newIdentityRemover(cfg *config.AccountEmailConfig) entity.IdentityRemover {
	if cfg.IdentityServiceURL == "" {
		return nil
	}
	return identity.NewUserClient(cfg.IdentityServiceURL)
}

// newPasskeyRegistrationLinkSender returns the sender of passkey recovery
// links, whose link the identity service issues, or nil without
// IDENTITY_SERVICE_URL (local development). Without a Postmark token (local
// development) the sender fails every send.
func newPasskeyRegistrationLinkSender(cfg *config.AccountEmailConfig, logger *logging.Logger) entity.PasskeyRegistrationLinkSender {
	if cfg.IdentityServiceURL == "" {
		return nil
	}
	if cfg.Postmark.ServerToken == "" {
		return mail.NewNoopPasskeyRegistrationLinkSender(logger)
	}
	return mail.NewPostmarkPasskeyRegistrationLinkSender(identity.NewUserClient(cfg.IdentityServiceURL), cfg.Postmark, logger)
}

// newPasskeyChangeEmailSender returns the sender of the passkey change email:
// Postmark when its server token is set, else (local development) a sender
// that fails with Unavailable. Its links open the fan web, whose origin is
// derived from the issuer.
func newPasskeyChangeEmailSender(cfg *config.AccountEmailConfig, japanTime *time.Location, logger *logging.Logger) (entity.PasskeyChangeEmailSender, error) {
	if cfg.Postmark.ServerToken == "" {
		return mail.NewNoopPasskeyChangeSender(logger), nil
	}
	fanWebBaseURL, err := infrazitadel.FanWebBaseURLFromIssuer(cfg.ZitadelDomain)
	if err != nil {
		return nil, fmt.Errorf("derive fan web base url: %w", err)
	}
	return mail.NewPostmarkPasskeyChangeSender(fanWebBaseURL, japanTime, cfg.Postmark, logger), nil
}
