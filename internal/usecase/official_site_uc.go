package usecase

import (
	"context"
	"errors"
	"log/slog"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// OfficialSiteUseCase records and corrects an artist's official site. Only an
// admin reaches it (see the admin OfficialSiteService).
type OfficialSiteUseCase interface {
	// Create mints a fresh OfficialSite for the artist from the given
	// URL, decided by an admin, and persists it. An artist has at most one official site.
	//
	// # Possible errors:
	//
	//   - AlreadyExists: the artist already has an official site.
	//   - FailedPrecondition: no artist exists with the given artistID.
	//   - Internal: database execution failure.
	Create(ctx context.Context, artistID, url string) error

	// Update replaces the URL of the artist's stored official site, keeping
	// the site's id. The URL is decided by an admin from then on, so the daily
	// refresh keeps it.
	//
	// # Possible errors:
	//
	//   - InvalidArgument: the URL is not a valid official site URL.
	//   - NotFound: the artist has no official site, or no artist has the id.
	//   - Internal: database execution failure.
	Update(ctx context.Context, artistID, url string) error
}

// officialSiteUseCase implements [OfficialSiteUseCase].
type officialSiteUseCase struct {
	artistRepo entity.ArtistRepository
	transactor Transactor
}

var _ OfficialSiteUseCase = (*officialSiteUseCase)(nil)

// NewOfficialSiteUseCase creates an OfficialSiteUseCase.
func NewOfficialSiteUseCase(artistRepo entity.ArtistRepository, transactor Transactor) OfficialSiteUseCase {
	return &officialSiteUseCase{artistRepo: artistRepo, transactor: transactor}
}

// Create implements [OfficialSiteUseCase].
func (uc *officialSiteUseCase) Create(ctx context.Context, artistID, url string) error {
	locked := false
	err := uc.transactor.Run(ctx, LockArtist(artistID), func(ctx context.Context) error {
		locked = true
		return uc.artistRepo.CreateOfficialSite(ctx, entity.NewOfficialSite(artistID, url, entity.OfficialSiteDecidedByAdmin))
	})
	if !locked && errors.Is(err, apperr.ErrNotFound) {
		return apperr.New(codes.FailedPrecondition, "no artist has the id", slog.String("artist_id", artistID))
	}
	return err
}

// Update implements [OfficialSiteUseCase].
func (uc *officialSiteUseCase) Update(ctx context.Context, artistID, url string) error {
	return uc.transactor.Run(ctx, LockArtist(artistID), func(ctx context.Context) error {
		return uc.artistRepo.UpdateOfficialSiteURL(ctx, artistID, url, entity.OfficialSiteDecidedByAdmin)
	})
}
