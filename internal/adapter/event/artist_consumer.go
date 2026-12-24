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
// artist's MBID against the music catalog through ArtistUseCase.RunVerifyMBID,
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

// Receive verifies the MBID of the announced artist, as the workflow f. An
// Ambiguous result is a success: a fan chooses among its recorded namesakes.
func (h *ArtistRefreshConsumer) Receive(ctx context.Context, f usecase.Flow, a entity.Announcement) error {
	data, err := parseArtistCreated(a)
	if err != nil {
		return fmt.Errorf("parse artist.created event: %w", err)
	}

	h.logger.Info(ctx, "processing artist.created event",
		slog.String("artist_id", data.ArtistID),
		slog.String("artist_name", data.ArtistName),
		slog.String("mbid", data.MBID),
	)

	if err := h.artistUC.RunVerifyMBID(ctx, f, data.ArtistID); err != nil {
		return fmt.Errorf("handle ARTIST.created event: %w", err)
	}

	return nil
}
