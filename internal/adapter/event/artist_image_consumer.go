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

// Handle processes an artist.created event by fetching and persisting
// fanart.tv image data for the newly created artist.
func (h *ArtistImageConsumer) Handle(ctx context.Context, a entity.Announcement) error {
	return h.handle(ctx, a, h.imageSyncUC.SyncArtistImage)
}

// Receive handles an ARTIST.created announcement as the workflow f, with the
// result of Handle.
func (h *ArtistImageConsumer) Receive(ctx context.Context, f usecase.Flow, a entity.Announcement) error {
	return h.handle(ctx, a, func(ctx context.Context, artistID, mbid string) error {
		return h.imageSyncUC.RunSyncArtistImage(ctx, f, artistID, mbid)
	})
}

func (h *ArtistImageConsumer) handle(ctx context.Context, a entity.Announcement, sync func(ctx context.Context, artistID, mbid string) error) error {
	data, err := parseArtistCreated(a)
	if err != nil {
		return fmt.Errorf("parse artist.created event: %w", err)
	}

	h.logger.Info(ctx, "processing artist.created event for image sync",
		slog.String("artist_id", data.ArtistID),
		slog.String("artist_name", data.ArtistName),
		slog.String("mbid", data.MBID),
	)

	if err := sync(ctx, data.ArtistID, data.MBID); err != nil {
		return fmt.Errorf("handle ARTIST.created event for image sync: %w", err)
	}

	return nil
}
