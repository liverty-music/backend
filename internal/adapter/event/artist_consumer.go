package event

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-logging/logging"
)

// ArtistRefreshConsumer handles artist.created events by verifying the new
// artist's MBID against the music catalog through ArtistUseCase.VerifyMBID,
// which also adopts the catalog's name and activity status.
type ArtistRefreshConsumer struct {
	artistUC usecase.ArtistUseCase
	logger   *logging.Logger
}

// NewArtistRefreshConsumer creates a new ArtistRefreshConsumer.
func NewArtistRefreshConsumer(
	artistUC usecase.ArtistUseCase,
	logger *logging.Logger,
) *ArtistRefreshConsumer {
	return &ArtistRefreshConsumer{
		artistUC: artistUC,
		logger:   logger,
	}
}

// Handle processes an artist.created event by parsing the payload and
// verifying the announced artist's MBID. An Ambiguous result is a success
// (a fan chooses among its recorded namesakes); a failure is returned so the
// delivery is retried.
func (h *ArtistRefreshConsumer) Handle(ctx context.Context, a entity.Announcement) error {
	return h.handle(ctx, a, h.artistUC.VerifyMBID)
}

// Receive handles an ARTIST.created announcement as the workflow f, with the
// result of Handle.
func (h *ArtistRefreshConsumer) Receive(ctx context.Context, f usecase.Flow, a entity.Announcement) error {
	return h.handle(ctx, a, func(ctx context.Context, artistID string) error { return h.artistUC.RunVerifyMBID(ctx, f, artistID) })
}

func (h *ArtistRefreshConsumer) handle(ctx context.Context, a entity.Announcement, verify func(ctx context.Context, artistID string) error) error {
	data, err := parseArtistCreated(a)
	if err != nil {
		return fmt.Errorf("parse artist.created event: %w", err)
	}

	h.logger.Info(ctx, "processing artist.created event",
		slog.String("artist_id", data.ArtistID),
		slog.String("artist_name", data.ArtistName),
		slog.String("mbid", data.MBID),
	)

	if err := verify(ctx, data.ArtistID); err != nil {
		return fmt.Errorf("handle ARTIST.created event: %w", err)
	}

	return nil
}
