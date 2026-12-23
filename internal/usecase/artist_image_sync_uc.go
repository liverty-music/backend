package usecase

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/analyticslog"
	"github.com/pannpers/go-logging/logging"
)

// ArtistImageSyncUseCase defines the interface for syncing artist image data
// from an external provider (fanart.tv).
type ArtistImageSyncUseCase interface {
	// SyncArtistImage fetches image data for the given artist and persists
	// the result. When no images are found, the sync timestamp is still
	// updated to avoid re-fetching on every run.
	SyncArtistImage(ctx context.Context, artistID, mbid string) error

	// RunSyncArtistImage is SyncArtistImage as a workflow: one step asks the
	// provider, the next stores its answer, so a run that is taken up again
	// after a stop does not ask twice.
	RunSyncArtistImage(ctx context.Context, f Flow, artistID, mbid string) error
}

// artistImageSyncUseCase implements ArtistImageSyncUseCase.
type artistImageSyncUseCase struct {
	artistRepo    entity.ArtistRepository
	imageResolver entity.ArtistImageResolver
	clock         Clock
	logger        *logging.Logger
}

// Compile-time interface compliance check.
var _ ArtistImageSyncUseCase = (*artistImageSyncUseCase)(nil)

// NewArtistImageSyncUseCase creates a new artist image sync use case.
func NewArtistImageSyncUseCase(
	artistRepo entity.ArtistRepository,
	imageResolver entity.ArtistImageResolver,
	clock Clock,
	logger *logging.Logger,
) ArtistImageSyncUseCase {
	return &artistImageSyncUseCase{
		artistRepo:    artistRepo,
		imageResolver: imageResolver,
		clock:         clock,
		logger:        logger,
	}
}

// SyncArtistImage resolves images from the external provider and records them
// on the artist.
// When mbid is empty the artist has no MusicBrainz identity and image sync
// is skipped. When ResolveImages returns nil (no images found), fanart_sync_time
// is still updated to record that the artist was checked.
func (uc *artistImageSyncUseCase) SyncArtistImage(ctx context.Context, artistID, mbid string) error {
	if mbid == "" {
		uc.logger.Info(ctx, "skipping image sync: artist has no MusicBrainz ID", analyticslog.Attrs(analyticslog.TopicCatalogSync,
			slog.String("artist_id", artistID),
		)...)
		return nil
	}

	resolved, err := uc.resolveImages(ctx, artistID, mbid)
	if err != nil {
		return err
	}
	return uc.storeImages(ctx, artistID, mbid, resolved)
}

// RunSyncArtistImage implements [ArtistImageSyncUseCase].
func (uc *artistImageSyncUseCase) RunSyncArtistImage(ctx context.Context, f Flow, artistID, mbid string) error {
	if mbid == "" {
		return nil
	}
	resolved, err := Step(ctx, f, "resolve the images", func(ctx context.Context) (resolvedImages, error) {
		return uc.resolveImages(ctx, artistID, mbid)
	})
	if err != nil {
		return err
	}
	_, err = Transaction(ctx, f, "store the images", func(ctx context.Context) (struct{}, error) {
		return struct{}{}, uc.storeImages(ctx, artistID, mbid, resolved)
	})
	return err
}

// resolvedImages is the provider's answer for one artist.
type resolvedImages struct {
	// Fanart is nil when the provider has no image of the artist.
	Fanart *entity.Fanart
	// SyncTime is when the provider answered.
	SyncTime time.Time
}

func (uc *artistImageSyncUseCase) resolveImages(ctx context.Context, artistID, mbid string) (resolvedImages, error) {
	fanart, err := uc.imageResolver.ResolveImages(ctx, mbid)
	if err != nil {
		return resolvedImages{}, fmt.Errorf("resolve images for artist %s: %w", artistID, err)
	}
	return resolvedImages{Fanart: fanart, SyncTime: uc.clock()}, nil
}

func (uc *artistImageSyncUseCase) storeImages(ctx context.Context, artistID, mbid string, resolved resolvedImages) error {
	fanart := resolved.Fanart
	if err := uc.artistRepo.UpdateFanart(ctx, artistID, mbid, fanart, resolved.SyncTime); err != nil {
		return fmt.Errorf("update fanart for artist %s: %w", artistID, err)
	}

	if fanart == nil {
		uc.logger.Info(ctx, "no fanart.tv images found for artist", analyticslog.Attrs(analyticslog.TopicCatalogSync,
			slog.String("artist_id", artistID),
			slog.String("mbid", mbid),
		)...)
	} else {
		uc.logger.Info(ctx, "artist fanart synced", analyticslog.Attrs(analyticslog.TopicCatalogSync,
			slog.String("artist_id", artistID),
			slog.String("mbid", mbid),
			slog.Int("thumbs", len(fanart.ArtistThumb)),
			slog.Int("backgrounds", len(fanart.ArtistBackground)),
		)...)
	}

	return nil
}
