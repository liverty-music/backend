package mail

import (
	"context"
	"log/slog"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

// resaleSoldTag tags "your ticket sold" emails in Postmark's activity log.
const resaleSoldTag = "resale-sold"

// PostmarkResaleSoldSender implements [entity.ResaleListingSoldEmailSender]
// with Postmark's transactional message stream.
type PostmarkResaleSoldSender struct {
	postmarkClient
}

// Compile-time interface compliance check.
var _ entity.ResaleListingSoldEmailSender = (*PostmarkResaleSoldSender)(nil)

// NewPostmarkResaleSoldSender creates a sender with the given Postmark
// settings.
func NewPostmarkResaleSoldSender(cfg config.PostmarkConfig, logger *logging.Logger) *PostmarkResaleSoldSender {
	return newPostmarkResaleSoldSender(postmarkAPIURL, cfg, logger)
}

func newPostmarkResaleSoldSender(apiURL string, cfg config.PostmarkConfig, logger *logging.Logger) *PostmarkResaleSoldSender {
	return &PostmarkResaleSoldSender{
		postmarkClient: newPostmarkClient(apiURL, cfg, logger),
	}
}

// SendSoldEmail implements [entity.ResaleListingSoldEmailSender].
func (s *PostmarkResaleSoldSender) SendSoldEmail(ctx context.Context, emailID string, id entity.ResaleListingID, to string, msg entity.ResaleListingSoldEmail) (string, error) {
	attrs := slog.String("resale_listing_id", string(id))
	if to == "" || msg.Subject == "" || msg.TextBody == "" {
		return "", apperr.New(codes.InvalidArgument, "the address and the message must not be empty", attrs)
	}
	return s.post(ctx, emailID, to, msg.Subject, msg.TextBody, resaleSoldTag,
		map[string]string{"resale_listing_id": string(id)}, attrs)
}

// NoopResaleSoldSender is used when no Postmark token is configured (local
// development): every call fails with Unavailable.
type NoopResaleSoldSender struct {
	logger *logging.Logger
}

// Compile-time interface compliance check.
var _ entity.ResaleListingSoldEmailSender = (*NoopResaleSoldSender)(nil)

// NewNoopResaleSoldSender creates a NoopResaleSoldSender.
func NewNoopResaleSoldSender(logger *logging.Logger) *NoopResaleSoldSender {
	return &NoopResaleSoldSender{logger: logger}
}

// SendSoldEmail returns Unavailable because no Postmark token is set.
func (s *NoopResaleSoldSender) SendSoldEmail(ctx context.Context, _ string, id entity.ResaleListingID, _ string, _ entity.ResaleListingSoldEmail) (string, error) {
	s.logger.Warn(ctx, "resale sold email skipped: POSTMARK_SERVER_TOKEN is not configured",
		slog.String("resale_listing_id", string(id)))
	return "", apperr.New(codes.Unavailable, "email is not configured")
}
