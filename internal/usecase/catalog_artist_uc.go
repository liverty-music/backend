package usecase

import (
	"context"

	"github.com/liverty-music/backend/internal/entity"
)

// CatalogArtistUseCase serves the music catalog's artists recorded for an
// artist to the fan app and the admin console. It reads nothing from the
// catalog, so it answers at once.
type CatalogArtistUseCase interface {
	// ListByArtist returns the well-known namesakes ArtistUseCase.RunVerifyMBID
	// recorded for the artist when it marked the artist Ambiguous, in the
	// recorded order (the artist's own MBID first when it is well known), each
	// with the knowledge base's Japanese name and description, so a fan can
	// choose whom to follow and an admin can choose the artist's MBID. It
	// returns none for an artist that is not Ambiguous.
	//
	// # Possible errors:
	//
	//   - NotFound: no artist has the id.
	//   - Internal: unexpected failure.
	ListByArtist(ctx context.Context, artistID string) ([]*entity.CatalogArtist, error)
}

// catalogArtistUseCase implements CatalogArtistUseCase.
type catalogArtistUseCase struct {
	artistRepo entity.ArtistRepository
}

var _ CatalogArtistUseCase = (*catalogArtistUseCase)(nil)

// NewCatalogArtistUseCase creates the catalog artist use case.
func NewCatalogArtistUseCase(artistRepo entity.ArtistRepository) CatalogArtistUseCase {
	return &catalogArtistUseCase{artistRepo: artistRepo}
}

// ListByArtist implements [CatalogArtistUseCase].
func (uc *catalogArtistUseCase) ListByArtist(ctx context.Context, artistID string) ([]*entity.CatalogArtist, error) {
	artist, err := uc.artistRepo.Get(ctx, artistID)
	if err != nil {
		return nil, err
	}
	if artist.MBIDCandidates == nil {
		return []*entity.CatalogArtist{}, nil
	}
	return artist.MBIDCandidates, nil
}
