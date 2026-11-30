package usecase

import (
	"context"

	"github.com/liverty-music/backend/internal/entity"
)

// CatalogArtistUseCase serves the music catalog's artists to the admin
// console. It reads nothing from the catalog: an admin waits for the answer,
// and one official-homepage read per namesake at the catalog's 1 request per
// second outlasts the console's 10-second request deadline.
type CatalogArtistUseCase interface {
	// ListByArtist returns the catalog artists that ArtistUseCase.VerifyMBID
	// recorded for the artist when it marked the artist Ambiguous: the
	// artist's own MBID first, then its namesakes in the catalog's order, each
	// with the official homepage read for it then, so an admin can choose the
	// artist's MBID. It returns none for an artist that is not Ambiguous.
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
