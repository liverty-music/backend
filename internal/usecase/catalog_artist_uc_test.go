package usecase_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The catalog artist use case holds only the artist repository: it has no
// namesake, official-site or identity catalog to read, which is what the
// scenarios below rely on.
func newCatalogArtistTestUseCase(t *testing.T) (*mocks.MockArtistRepository, usecase.CatalogArtistUseCase) {
	t.Helper()
	repo := mocks.NewMockArtistRepository(t)
	return repo, usecase.NewCatalogArtistUseCase(repo)
}

func TestCatalogArtistUseCase_ListByArtist(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	gb, jp := "GB", "JP"
	const jpSite = "https://penthouse.example/"

	// @spec components/usecase/catalog-artist/list-by-artist "Two candidates recorded"
	t.Run("Two candidates recorded", func(t *testing.T) {
		t.Parallel()
		repo, uc := newCatalogArtistTestUseCase(t)
		artist := unverifiedPenthouse()
		artist.MBIDStatus = entity.MBIDStatusAmbiguous
		artist.MBIDCandidates = []*entity.CatalogArtist{
			{MBID: ukBand, Name: "Penthouse", Country: &gb, ActivityEnded: true},
			{MBID: jpBand, Name: "Penthouse", Country: &jp, OfficialSiteURL: func() *string { s := jpSite; return &s }()},
		}
		repo.EXPECT().Get(anyCtx, "artist-1").Return(artist, nil).Once()

		got, err := uc.ListByArtist(ctx, "artist-1")

		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, ukBand, got[0].MBID, "in the recorded order")
		assert.Nil(t, got[0].OfficialSiteURL, "the UK band has no official site")
		assert.Equal(t, jpBand, got[1].MBID)
		require.NotNil(t, got[1].OfficialSiteURL)
		assert.Equal(t, jpSite, *got[1].OfficialSiteURL)
	})

	// @spec components/usecase/catalog-artist/list-by-artist "Japanese name and description recorded"
	t.Run("Japanese name and description recorded", func(t *testing.T) {
		t.Parallel()
		repo, uc := newCatalogArtistTestUseCase(t)
		repo.EXPECT().Get(anyCtx, "lisa").Return(ambiguousLisa(), nil).Once()

		got, err := uc.ListByArtist(ctx, "lisa")

		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, lisaJP, got[0].MBID)
		assert.Equal(t, new("LiSA"), got[0].LocalName)
		assert.Equal(t, new("日本の歌手"), got[0].Description)
	})

	// @spec components/usecase/catalog-artist/list-by-artist "Thirty-one candidates recorded"
	t.Run("Thirty-one candidates recorded", func(t *testing.T) {
		t.Parallel()
		repo, uc := newCatalogArtistTestUseCase(t)
		artist := unverifiedPenthouse()
		artist.MBIDStatus = entity.MBIDStatusAmbiguous
		for i := range 31 {
			artist.MBIDCandidates = append(artist.MBIDCandidates, &entity.CatalogArtist{MBID: fmt.Sprintf("%08d-0000-4000-8000-000000000000", i), Name: "TWICE"})
		}
		// Only the repository is called: the use case holds no catalog.
		repo.EXPECT().Get(anyCtx, "artist-1").Return(artist, nil).Once()

		got, err := uc.ListByArtist(ctx, "artist-1")

		require.NoError(t, err)
		assert.Len(t, got, 31)
	})

	// @spec components/usecase/catalog-artist/list-by-artist "Artist without candidates"
	t.Run("Artist without candidates", func(t *testing.T) {
		t.Parallel()
		repo, uc := newCatalogArtistTestUseCase(t)
		artist := unverifiedPenthouse()
		artist.MBIDStatus = entity.MBIDStatusVerified
		repo.EXPECT().Get(anyCtx, "artist-1").Return(artist, nil).Once()

		got, err := uc.ListByArtist(ctx, "artist-1")

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	// @spec components/usecase/catalog-artist/list-by-artist "Unknown artist"
	t.Run("Unknown artist", func(t *testing.T) {
		t.Parallel()
		repo, uc := newCatalogArtistTestUseCase(t)
		repo.EXPECT().Get(anyCtx, "missing").Return(nil, apperr.New(codes.NotFound, "artist not found")).Once()

		_, err := uc.ListByArtist(ctx, "missing")

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}
