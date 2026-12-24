package usecase_test

import (
	"context"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const (
	// lisaItalian is the MBID the listening service files "Lisa" under, an
	// Italian singer; lisaJP (LiSA) and lisaBP (BLACKPINK's Lisa) are its
	// well-known namesakes.
	lisaItalian = "fde67432-278f-4a41-9e2f-0d1b35d8a3dc"
	lisaJP      = "85d76093-9865-4605-97fa-8c910929d366"
	lisaBP      = "30aeb57f-bb16-47fa-86ca-79fc57b4d12c"
)

// ambiguousLisa is "Lisa", Ambiguous with LiSA and BLACKPINK's Lisa recorded.
func ambiguousLisa() *entity.Artist {
	return &entity.Artist{
		ID: "lisa", Name: "Lisa", MBID: lisaItalian, ListeningMBID: new(lisaItalian),
		MBIDStatus: entity.MBIDStatusAmbiguous,
		MBIDCandidates: []*entity.CatalogArtist{
			{MBID: lisaJP, Name: "LiSA", LocalName: new("LiSA"), Description: new("日本の歌手")},
			{MBID: lisaBP, Name: "LISA", LocalName: new("リサ"), Description: new("BLACKPINKのメンバー"), ActivityEnded: false},
		},
	}
}

// chosenNamesake matches the registration of the namesake with the MBID and
// name: Verified, without a listening MBID, with the recorded activity status.
func chosenNamesake(mbid, name string, ended bool) any {
	return mock.MatchedBy(func(a *entity.Artist) bool {
		return a.MBID == mbid && a.Name == name && a.ListeningMBID == nil &&
			a.MBIDStatus == entity.MBIDStatusVerified && a.ActivityEnded == ended
	})
}

func TestArtistUseCase_ChooseNamesake(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/usecase/artist/choose-namesake "Namesake not registered yet"
	t.Run("Namesake not registered yet", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "lisa").Return(ambiguousLisa(), nil).Once()
		registered := &entity.Artist{ID: "lisa-jp", Name: "LiSA", MBID: lisaJP, MBIDStatus: entity.MBIDStatusVerified}
		d.repo.EXPECT().Create(anyCtx, chosenNamesake(lisaJP, "LiSA", false)).Return([]*entity.Artist{registered}, nil).Once()

		got, err := d.uc.ChooseNamesake(ctx, "lisa", lisaJP)

		require.NoError(t, err)
		assert.Equal(t, registered, got)
	})

	// @spec components/usecase/artist/choose-namesake "Namesake already registered"
	t.Run("Namesake already registered", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "lisa").Return(ambiguousLisa(), nil).Once()
		// Artist.Create returns the registered artist holding the MBID
		// unchanged and registers nothing.
		existing := &entity.Artist{ID: "blackpink-lisa", Name: "LISA", MBID: lisaBP, ListeningMBID: new(lisaBP), MBIDStatus: entity.MBIDStatusVerified}
		d.repo.EXPECT().Create(anyCtx, chosenNamesake(lisaBP, "LISA", false)).Return([]*entity.Artist{existing}, nil).Once()

		got, err := d.uc.ChooseNamesake(ctx, "lisa", lisaBP)

		require.NoError(t, err)
		assert.Equal(t, existing, got)
	})

	// @spec components/usecase/artist/choose-namesake "The Ambiguous artist's own MBID chosen"
	t.Run("The Ambiguous artist's own MBID chosen", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		lisa := ambiguousLisa()
		lisa.MBID, lisa.ListeningMBID = lisaJP, new(lisaJP)
		d.repo.EXPECT().Get(anyCtx, "lisa").Return(lisa, nil).Once()
		// Create finds the Ambiguous artist under its own MBID and returns it
		// as it is: it stays Ambiguous for the next fan.
		d.repo.EXPECT().Create(anyCtx, chosenNamesake(lisaJP, "LiSA", false)).Return([]*entity.Artist{lisa}, nil).Once()

		got, err := d.uc.ChooseNamesake(ctx, "lisa", lisaJP)

		require.NoError(t, err)
		assert.Equal(t, "lisa", got.ID)
		assert.Equal(t, entity.MBIDStatusAmbiguous, got.MBIDStatus)
	})

	// @spec components/usecase/artist/choose-namesake "Unknown artist"
	t.Run("Unknown artist", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "missing").Return(nil, apperr.New(codes.NotFound, "no such artist")).Once()

		_, err := d.uc.ChooseNamesake(ctx, "missing", lisaJP)

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	// @spec components/usecase/artist/choose-namesake "Artist not Ambiguous"
	t.Run("Artist not Ambiguous", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		lisa := ambiguousLisa()
		lisa.MBIDStatus = entity.MBIDStatusVerified
		d.repo.EXPECT().Get(anyCtx, "lisa").Return(lisa, nil).Once()
		// Nothing is registered: the mock fails the test on a Create.

		_, err := d.uc.ChooseNamesake(ctx, "lisa", lisaJP)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	// @spec components/usecase/artist/choose-namesake "MBID not recorded"
	t.Run("MBID not recorded", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "lisa").Return(ambiguousLisa(), nil).Once()

		_, err := d.uc.ChooseNamesake(ctx, "lisa", lisaItalian)

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("a failed registration is returned unchanged", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "lisa").Return(ambiguousLisa(), nil).Once()
		d.repo.EXPECT().Create(anyCtx, mock.Anything).Return(nil, apperr.New(codes.Unavailable, "announcement not recorded")).Once()

		_, err := d.uc.ChooseNamesake(ctx, "lisa", lisaJP)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}
