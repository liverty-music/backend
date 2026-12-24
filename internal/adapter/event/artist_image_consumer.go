package event

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-logging/logging"
)

// ArtistImageConsumer handles artist.created events by delegating fanart.tv
// image resolution to the ArtistImageSyncUseCase.
type ArtistImageConsumer struct {
	imageSyncUC usecase.ArtistImageSyncUseCase
	logger      *logging.Logger
}

// NewArtistImageConsumer creates a new ArtistImageConsumer.
func NewArtistImageConsumer(
	imageSyncUC usecase.ArtistImageSyncUseCase,
	logger *logging.Logger,
) *ArtistImageConsumer {
	return &ArtistImageConsumer{
		imageSyncUC: imageSyncUC,
		logger:      logger,
	}
}

// Receive fetches and stores the fanart.tv image data of the announced artist,
// as the workflow f.
func (h *ArtistImageConsumer) Receive(ctx context.Context, f usecase.Flow, a entity.Announcement) error {
	data, err := parseArtistCreated(a)
	if err != nil {
		return fmt.Errorf("parse artist.created event: %w", err)
	}

	h.logger.Info(ctx, "processing artist.created event for image sync",
		slog.String("artist_id", data.ArtistID),
		slog.String("artist_name", data.ArtistName),
		slog.String("mbid", data.MBID),
	)

	if err := h.imageSyncUC.RunSyncArtistImage(ctx, f, data.ArtistID, data.MBID); err != nil {
		return fmt.Errorf("handle ARTIST.created event for image sync: %w", err)
	}

	return nil
}
