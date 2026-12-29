package usecase_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const (
	// ukBand, jpBand and plBand are MBIDs of catalog artists that share the
	// name "Penthouse".
	ukBand = "c94eaf81-baae-465d-8197-9951c2ef52cd"
	jpBand = "9604bb00-65c5-4b67-a174-c46c063ba794"
	plBand = "0a427acb-c9f4-4ba6-a043-4ca854134dc0"
)

// unverifiedPenthouse is Penthouse registered with the UK band's MBID, not
// checked yet.
func unverifiedPenthouse() *entity.Artist {
	return &entity.Artist{ID: "artist-1", Name: "Penthouse", MBID: ukBand, ListeningMBID: new(ukBand), MBIDStatus: entity.MBIDStatusUnverified}
}

// expectNamesakes makes the catalog list the MBIDs as the artists named
// "Penthouse", in that order.
func (d *artistTestDeps) expectNamesakes(mbids ...string) {
	namesakes := make([]*entity.CatalogArtist, len(mbids))
	for i, mbid := range mbids {
		namesakes[i] = &entity.CatalogArtist{MBID: mbid, Name: "Penthouse"}
	}
	d.namesakes.EXPECT().ListNamesakes(anyCtx, "Penthouse").Return(namesakes, nil).Once()
}

// expectWellKnown makes the knowledge base, asked about asked in that order,
// have an entry for each of known, with no Japanese text.
func (d *artistTestDeps) expectWellKnown(asked []string, known ...string) {
	described := make([]*entity.NamesakeDescription, len(known))
	for i, mbid := range known {
		described[i] = &entity.NamesakeDescription{MBID: mbid}
	}
	d.describer.EXPECT().DescribeNamesakes(anyCtx, asked).Return(described, nil).Once()
}

func TestArtistUseCase_RunVerifyMBID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/usecase/artist/verify-mbid "No namesake"
	t.Run("No namesake", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		artist := &entity.Artist{ID: "artist-1", Name: "ado", MBID: jpBand, ListeningMBID: new(jpBand), MBIDStatus: entity.MBIDStatusUnverified}
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(artist, nil).Once()
		d.namesakes.EXPECT().ListNamesakes(anyCtx, "ado").Return([]*entity.CatalogArtist{{MBID: jpBand, Name: "Ado"}}, nil).Once()
		d.expectWellKnown([]string{jpBand}, jpBand)
		d.idManager.EXPECT().GetArtist(anyCtx, jpBand).Return(&entity.Artist{Name: "Ado", MBID: jpBand, ActivityEnded: true}, nil).Once()
		d.repo.EXPECT().VerifyMBID(anyCtx, "artist-1", jpBand, jpBand, "Ado", true, []string(nil)).Return(true, nil).Once()

		require.NoError(t, d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1"))
	})

	// @spec components/usecase/artist/verify-mbid "Its own MBID is the only well-known one"
	t.Run("Its own MBID is the only well-known one", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(unverifiedPenthouse(), nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, ukBand).Return(&entity.Artist{Name: "Penthouse", MBID: ukBand}, nil).Once()
		d.expectNamesakes(ukBand, jpBand)
		d.expectWellKnown([]string{ukBand, jpBand}, ukBand)
		d.repo.EXPECT().VerifyMBID(anyCtx, "artist-1", ukBand, ukBand, "Penthouse", false, []string(nil)).Return(true, nil).Once()

		require.NoError(t, d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1"))
	})

	// @spec components/usecase/artist/verify-mbid "A namesake is the only well-known one"
	// @spec components/usecase/artist/verify-mbid "Namesake chosen"
	t.Run("A namesake is the only well-known one", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(unverifiedPenthouse(), nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, ukBand).Return(&entity.Artist{Name: "Penthouse", MBID: ukBand}, nil).Once()
		d.expectNamesakes(ukBand, jpBand)
		d.expectWellKnown([]string{ukBand, jpBand}, jpBand)
		d.idManager.EXPECT().GetArtist(anyCtx, jpBand).Return(&entity.Artist{
			Name: "PENTHOUSE", MBID: jpBand, ActivityEnded: false, KnownNames: []string{"penthouse", "ペントハウス"},
		}, nil).Once()
		// UpdateMBID keeps the listening MBID; the corrected MBID and the
		// Japanese band's name and status go in one write.
		d.repo.EXPECT().VerifyMBID(anyCtx, "artist-1", ukBand, jpBand, "PENTHOUSE", false, []string{"penthouse", "ペントハウス"}).Return(true, nil).Once()

		require.NoError(t, d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1"))
	})

	// @spec components/usecase/artist/verify-mbid "A well-known namesake found by its alias"
	t.Run("A well-known namesake found by its alias", func(t *testing.T) {
		t.Parallel()
		const frenchDJ, sid = "941f8669-c238-4111-adc8-36c2ffd66480", "ec93e078-ef9c-4f0b-aab0-6eec009443dc"
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(&entity.Artist{ID: "artist-1", Name: "Sid", MBID: frenchDJ, ListeningMBID: new(frenchDJ), MBIDStatus: entity.MBIDStatusUnverified}, nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, frenchDJ).Return(&entity.Artist{Name: "Sid", MBID: frenchDJ}, nil).Once()
		// ListNamesakes lists the French DJ by name, then シド by its alias.
		d.namesakes.EXPECT().ListNamesakes(anyCtx, "Sid").Return([]*entity.CatalogArtist{{MBID: frenchDJ, Name: "Sid"}, {MBID: sid, Name: "シド"}}, nil).Once()
		d.expectWellKnown([]string{frenchDJ, sid}, sid)
		d.idManager.EXPECT().GetArtist(anyCtx, sid).Return(&entity.Artist{Name: "シド", MBID: sid}, nil).Once()
		d.repo.EXPECT().VerifyMBID(anyCtx, "artist-1", frenchDJ, sid, "シド", false, []string(nil)).Return(true, nil).Once()

		require.NoError(t, d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1"))
	})

	// @spec components/usecase/artist/verify-mbid "No well-known candidate"
	t.Run("No well-known candidate", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(unverifiedPenthouse(), nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, ukBand).Return(&entity.Artist{Name: "Penthouse", MBID: ukBand}, nil).Once()
		d.expectNamesakes(ukBand, jpBand, plBand)
		d.expectWellKnown([]string{ukBand, jpBand, plBand})
		d.repo.EXPECT().VerifyMBID(anyCtx, "artist-1", ukBand, ukBand, "Penthouse", false, []string(nil)).Return(true, nil).Once()

		require.NoError(t, d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1"))
	})

	// @spec components/usecase/artist/verify-mbid "Several well-known candidates"
	// @spec components/usecase/artist/verify-mbid "Ambiguous"
	t.Run("Several well-known candidates", func(t *testing.T) {
		t.Parallel()
		const italian, lisaJP, lisaBP = "fde67432-278f-4a41-9e2f-0d1b35d8a3dc", "85d76093-9865-4605-97fa-8c910929d366", "30aeb57f-bb16-47fa-86ca-79fc57b4d12c"
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(&entity.Artist{ID: "artist-1", Name: "Lisa", MBID: italian, ListeningMBID: new(italian), MBIDStatus: entity.MBIDStatusUnverified}, nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, italian).Return(&entity.Artist{Name: "Lisa", MBID: italian}, nil).Once()
		jp, kr := "JP", "KR"
		d.namesakes.EXPECT().ListNamesakes(anyCtx, "Lisa").Return([]*entity.CatalogArtist{
			{MBID: lisaJP, Name: "LiSA", Country: &jp},
			{MBID: lisaBP, Name: "LISA", Country: &kr},
			{MBID: italian, Name: "Lisa"},
		}, nil).Once()
		d.describer.EXPECT().DescribeNamesakes(anyCtx, []string{italian, lisaJP, lisaBP}).Return([]*entity.NamesakeDescription{
			{MBID: lisaBP, LocalName: new("リサ"), Description: new("BLACKPINKのメンバー")},
			{MBID: lisaJP, LocalName: new("LiSA"), Description: new("日本の歌手")},
		}, nil).Once()
		d.repo.EXPECT().MarkMBIDAmbiguous(anyCtx, "artist-1", italian, []*entity.CatalogArtist{
			{MBID: lisaJP, Name: "LiSA", Country: &jp, LocalName: new("LiSA"), Description: new("日本の歌手")},
			{MBID: lisaBP, Name: "LISA", Country: &kr, LocalName: new("リサ"), Description: new("BLACKPINKのメンバー")},
		}).Return(true, nil).Once()

		require.NoError(t, d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1"))

		assert.NotContains(t, d.logs.String(), `"level":"ERROR"`, "a fan chooses among the namesakes")
	})

	// @spec components/usecase/artist/verify-mbid "Own MBID among several well-known candidates"
	t.Run("Own MBID among several well-known candidates", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(unverifiedPenthouse(), nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, ukBand).Return(&entity.Artist{Name: "Penthouse", MBID: ukBand, ActivityEnded: true}, nil).Once()
		gb := "GB"
		d.namesakes.EXPECT().ListNamesakes(anyCtx, "Penthouse").Return([]*entity.CatalogArtist{
			{MBID: jpBand, Name: "Penthouse"},
			{MBID: ukBand, Name: "Penthouse", Country: &gb, Begin: &entity.ActivityDate{Year: 1995, Month: 10}},
		}, nil).Once()
		d.expectWellKnown([]string{ukBand, jpBand}, jpBand, ukBand)
		d.repo.EXPECT().MarkMBIDAmbiguous(anyCtx, "artist-1", ukBand, []*entity.CatalogArtist{
			// The artist's own first, with the details the name search
			// returned for it and the catalog's activity status.
			{MBID: ukBand, Name: "Penthouse", Country: &gb, Begin: &entity.ActivityDate{Year: 1995, Month: 10}, ActivityEnded: true},
			{MBID: jpBand, Name: "Penthouse"},
		}).Return(true, nil).Once()

		require.NoError(t, d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1"))
	})

	// @spec components/usecase/artist/verify-mbid "Merged MBID"
	t.Run("Merged MBID", func(t *testing.T) {
		t.Parallel()
		const merged = "11111111-0000-4000-8000-000000000000"
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(&entity.Artist{ID: "artist-1", Name: "Penthouse", MBID: merged, ListeningMBID: new(merged), MBIDStatus: entity.MBIDStatusUnverified}, nil).Once()
		// The catalog answers the merged MBID with the surviving artist.
		d.idManager.EXPECT().GetArtist(anyCtx, merged).Return(&entity.Artist{Name: "Penthouse", MBID: jpBand}, nil).Once()
		d.expectNamesakes(jpBand)
		d.expectWellKnown([]string{jpBand})
		d.repo.EXPECT().VerifyMBID(anyCtx, "artist-1", merged, jpBand, "Penthouse", false, []string(nil)).Return(true, nil).Once()

		require.NoError(t, d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1"))
	})

	// @spec components/usecase/artist/verify-mbid "Merged MBID with a namesake"
	t.Run("Merged MBID with a namesake", func(t *testing.T) {
		t.Parallel()
		const merged = "11111111-0000-4000-8000-000000000000"
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(&entity.Artist{ID: "artist-1", Name: "Penthouse", MBID: merged, ListeningMBID: new(merged), MBIDStatus: entity.MBIDStatusUnverified}, nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, merged).Return(&entity.Artist{Name: "Penthouse", MBID: jpBand}, nil).Once()
		d.expectNamesakes(jpBand, ukBand)
		// The merged MBID and the survivor count as one candidate.
		d.expectWellKnown([]string{jpBand, ukBand}, jpBand)
		d.repo.EXPECT().VerifyMBID(anyCtx, "artist-1", merged, jpBand, "Penthouse", false, []string(nil)).Return(true, nil).Once()

		require.NoError(t, d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1"))
	})

	// @spec components/usecase/artist/verify-mbid "Already verified"
	t.Run("Already verified", func(t *testing.T) {
		t.Parallel()
		for _, status := range []entity.MBIDStatus{entity.MBIDStatusVerified, entity.MBIDStatusAmbiguous} {
			t.Run(string(status), func(t *testing.T) {
				t.Parallel()
				d := newArtistTestDeps(t)
				artist := unverifiedPenthouse()
				artist.MBIDStatus = status
				d.repo.EXPECT().Get(anyCtx, "artist-1").Return(artist, nil).Once()
				// No catalog read and no write: the mocks fail the test on one.

				require.NoError(t, d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1"))
			})
		}
	})

	// @spec components/usecase/artist/verify-mbid "Catalog unavailable"
	t.Run("Catalog unavailable", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(unverifiedPenthouse(), nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, ukBand).Return(&entity.Artist{Name: "Penthouse", MBID: ukBand}, nil).Once()
		d.namesakes.EXPECT().ListNamesakes(anyCtx, "Penthouse").Return(nil, apperr.New(codes.Unavailable, "catalog down")).Once()

		err := d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1")

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	// @spec components/usecase/artist/verify-mbid "Knowledge base unavailable"
	t.Run("Knowledge base unavailable", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(unverifiedPenthouse(), nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, ukBand).Return(&entity.Artist{Name: "Penthouse", MBID: ukBand}, nil).Once()
		d.expectNamesakes(ukBand, jpBand)
		d.describer.EXPECT().DescribeNamesakes(anyCtx, []string{ukBand, jpBand}).Return(nil, apperr.New(codes.Unavailable, "wikidata down")).Once()
		// Nothing is stored: the mocks fail the test on a write.

		err := d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1")

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	// @spec components/usecase/artist/verify-mbid "MBID the catalog has never known"
	// @spec components/usecase/artist/verify-mbid "Ambiguous with no recorded namesake"
	t.Run("MBID the catalog has never known", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(unverifiedPenthouse(), nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, ukBand).Return(nil, apperr.New(codes.NotFound, "no such artist")).Once()
		d.namesakes.EXPECT().ListNamesakes(anyCtx, "Penthouse").Return([]*entity.CatalogArtist{}, nil).Once()
		d.expectWellKnown([]string{ukBand})
		d.repo.EXPECT().MarkMBIDAmbiguous(anyCtx, "artist-1", ukBand, []*entity.CatalogArtist(nil)).Return(true, nil).Once()

		require.NoError(t, d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1"))

		logs := d.logs.String()
		assert.Contains(t, logs, `"level":"ERROR"`, "no fan can choose, so an admin is alerted")
		assert.Contains(t, logs, `"artist_id":"artist-1"`)
		assert.Contains(t, logs, `"artist_name":"Penthouse"`)
		assert.Contains(t, logs, `"mbid":"`+ukBand+`"`)
	})

	// @spec components/usecase/artist/verify-mbid "Catalog unavailable when reading the name"
	t.Run("Catalog unavailable when reading the name", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(unverifiedPenthouse(), nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, ukBand).Return(&entity.Artist{Name: "Penthouse", MBID: ukBand}, nil).Once()
		d.expectNamesakes(ukBand, jpBand)
		d.expectWellKnown([]string{ukBand, jpBand}, jpBand)
		d.idManager.EXPECT().GetArtist(anyCtx, jpBand).Return(nil, apperr.New(codes.Unavailable, "catalog down")).Once()

		err := d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1")

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	// @spec components/usecase/artist/verify-mbid "Unknown artist"
	t.Run("Unknown artist", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "missing").Return(nil, apperr.New(codes.NotFound, "no such artist")).Once()

		err := d.uc.RunVerifyMBID(ctx, newReplayFlow(), "missing")

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	// @spec components/usecase/artist/verify-mbid "Corrected MBID already registered"
	t.Run("Corrected MBID already registered", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(unverifiedPenthouse(), nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, ukBand).Return(&entity.Artist{Name: "Penthouse", MBID: ukBand}, nil).Once()
		d.expectNamesakes(ukBand, jpBand)
		d.describer.EXPECT().DescribeNamesakes(anyCtx, []string{ukBand, jpBand}).Return([]*entity.NamesakeDescription{{MBID: jpBand, LocalName: new("ペントハウス")}}, nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, jpBand).Return(&entity.Artist{Name: "Penthouse", MBID: jpBand}, nil).Once()
		d.repo.EXPECT().VerifyMBID(anyCtx, "artist-1", ukBand, jpBand, "Penthouse", false, []string(nil)).Return(false, apperr.New(codes.AlreadyExists, "held")).Once()
		// The one candidate is recorded, so following the artist leads to the
		// registered artist that holds its MBID.
		d.repo.EXPECT().MarkMBIDAmbiguous(anyCtx, "artist-1", ukBand, []*entity.CatalogArtist{
			{MBID: jpBand, Name: "Penthouse", LocalName: new("ペントハウス")},
		}).Return(true, nil).Once()

		require.NoError(t, d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1"))
		assert.NotContains(t, d.logs.String(), `"level":"ERROR"`)
	})

	t.Run("a well-known namesake the catalog does not know makes the MBID ambiguous", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(unverifiedPenthouse(), nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, ukBand).Return(&entity.Artist{Name: "Penthouse", MBID: ukBand}, nil).Once()
		d.expectNamesakes(ukBand, jpBand)
		d.expectWellKnown([]string{ukBand, jpBand}, jpBand)
		d.idManager.EXPECT().GetArtist(anyCtx, jpBand).Return(nil, apperr.New(codes.NotFound, "no such artist")).Once()
		d.repo.EXPECT().MarkMBIDAmbiguous(anyCtx, "artist-1", ukBand, []*entity.CatalogArtist{{MBID: jpBand, Name: "Penthouse"}}).Return(true, nil).Once()

		require.NoError(t, d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1"))
	})

	// @spec components/usecase/artist/verify-mbid "MBID corrected during the lookups"
	t.Run("MBID corrected during the lookups", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(unverifiedPenthouse(), nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, ukBand).Return(&entity.Artist{Name: "Penthouse", MBID: ukBand}, nil).Once()
		d.expectNamesakes(ukBand, jpBand)
		d.expectWellKnown([]string{ukBand, jpBand}, ukBand, jpBand)
		d.repo.EXPECT().MarkMBIDAmbiguous(anyCtx, "artist-1", ukBand, mock.Anything).Return(false, nil).Once()
		corrected := &entity.Artist{ID: "artist-1", Name: "Penthouse", MBID: plBand, MBIDStatus: entity.MBIDStatusVerified}
		d.repo.EXPECT().Get(anyCtx, "artist-1").Return(corrected, nil).Once()

		require.NoError(t, d.uc.RunVerifyMBID(ctx, newReplayFlow(), "artist-1"))
		assert.NotContains(t, d.logs.String(), "is ambiguous", "the dropped decision is not logged as made")
	})
}

func TestArtistUseCase_RefreshDue_VerifiesUnverified(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// unverified returns n Unverified artists, oldest first, with no namesake.
	unverified := func(n int) []*entity.Artist {
		artists := make([]*entity.Artist, n)
		for i := range artists {
			mbid := fmt.Sprintf("%08d-0000-4000-8000-000000000000", i)
			artists[i] = &entity.Artist{ID: fmt.Sprintf("artist-%d", i), Name: fmt.Sprintf("Band %d", i), MBID: mbid, ListeningMBID: new(mbid), MBIDStatus: entity.MBIDStatusUnverified}
		}
		return artists
	}

	// @spec components/usecase/artist/verify-mbid "Announcement retries exhausted"
	t.Run("the daily run verifies an artist its announcement left unverified", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		artists := unverified(2)
		var order []string
		d.repo.EXPECT().ListByMBIDStatus(anyCtx, entity.MBIDStatusUnverified).Return(artists, nil).Once()
		for _, a := range artists {
			d.repo.EXPECT().Get(anyCtx, a.ID).Return(a, nil).Once()
			d.expectNoNamesake(a.Name, a.MBID, a.Name)
			d.repo.EXPECT().VerifyMBID(anyCtx, a.ID, a.MBID, a.MBID, a.Name, false, []string(nil)).
				Run(func(_ context.Context, id, _, _, _ string, _ bool, _ []string) { order = append(order, id) }).Return(true, nil).Once()
		}
		d.repo.EXPECT().ListRefreshDue(anyCtx, 30, mock.AnythingOfType("int")).Return([]*entity.Artist{}, nil).Once()

		summary, err := d.uc.RefreshDue(ctx)

		require.NoError(t, err)
		assert.Equal(t, []string{"artist-0", "artist-1"}, order, "oldest first, one at a time")
		assert.Equal(t, 2, summary.Unverified)
		assert.Equal(t, 2, summary.Verified)
		assert.False(t, summary.VerifyCircuitBroken)
	})

	// @spec components/usecase/artist/verify-mbid "Consecutive failures in the daily run"
	t.Run("the daily run stops verifying after 3 consecutive failures", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		artists := unverified(5)
		d.repo.EXPECT().ListByMBIDStatus(anyCtx, entity.MBIDStatusUnverified).Return(artists, nil).Once()
		// The first three verifications fail; nothing is written for them and
		// the last two artists are never looked at.
		for _, a := range artists[:3] {
			d.repo.EXPECT().Get(anyCtx, a.ID).Return(a, nil).Once()
			d.idManager.EXPECT().GetArtist(anyCtx, a.MBID).Return(nil, apperr.New(codes.Unavailable, "catalog down")).Once()
		}
		d.repo.EXPECT().ListRefreshDue(anyCtx, 30, mock.AnythingOfType("int")).Return([]*entity.Artist{}, nil).Once()

		summary, err := d.uc.RefreshDue(ctx)

		require.NoError(t, err)
		assert.True(t, summary.VerifyCircuitBroken)
		assert.Equal(t, 3, summary.VerifyAttempted)
		assert.Equal(t, 3, summary.VerifyFailed)
	})

	t.Run("an ambiguous artist is counted and the run goes on", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		penthouse := unverifiedPenthouse()
		d.repo.EXPECT().ListByMBIDStatus(anyCtx, entity.MBIDStatusUnverified).Return([]*entity.Artist{penthouse}, nil).Once()
		d.repo.EXPECT().Get(anyCtx, penthouse.ID).Return(penthouse, nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, ukBand).Return(&entity.Artist{Name: "Penthouse", MBID: ukBand}, nil).Once()
		d.expectNamesakes(ukBand, jpBand)
		d.expectWellKnown([]string{ukBand, jpBand}, ukBand, jpBand)
		d.repo.EXPECT().MarkMBIDAmbiguous(anyCtx, penthouse.ID, ukBand, mock.Anything).Return(true, nil).Once()
		d.repo.EXPECT().ListRefreshDue(anyCtx, 30, mock.AnythingOfType("int")).Return([]*entity.Artist{}, nil).Once()

		summary, err := d.uc.RefreshDue(ctx)

		require.NoError(t, err)
		assert.Equal(t, 1, summary.Ambiguous)
	})

	t.Run("listing the unverified artists fails", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.repo.EXPECT().ListRefreshDue(anyCtx, 30, mock.AnythingOfType("int")).Return([]*entity.Artist{}, nil).Once()
		d.repo.EXPECT().ListByMBIDStatus(anyCtx, entity.MBIDStatusUnverified).Return(nil, apperr.ErrInternal).Once()

		_, err := d.uc.RefreshDue(ctx)

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})

	// @spec components/usecase/artist/verify-mbid "Refresh slot first"
	t.Run("the daily run refreshes its slot before it verifies", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		var calls []string
		slotArtist := &entity.Artist{ID: "slot-1", Name: "Slot Band", MBID: "11111111-0000-4000-8000-000000000000", MBIDStatus: entity.MBIDStatusVerified}
		d.repo.EXPECT().ListRefreshDue(anyCtx, 30, mock.AnythingOfType("int")).
			Run(func(context.Context, int, int) { calls = append(calls, "slot") }).Return([]*entity.Artist{slotArtist}, nil).Once()
		// The catalog no longer knows it: Refresh changes nothing and succeeds.
		d.idManager.EXPECT().GetArtist(anyCtx, slotArtist.MBID).Return(nil, apperr.New(codes.NotFound, "no such artist")).Once()
		d.repo.EXPECT().ListByMBIDStatus(anyCtx, entity.MBIDStatusUnverified).
			Run(func(context.Context, entity.MBIDStatus) { calls = append(calls, "verify") }).Return([]*entity.Artist{}, nil).Once()

		summary, err := d.uc.RefreshDue(ctx)

		require.NoError(t, err)
		assert.Equal(t, []string{"slot", "verify"}, calls)
		assert.Equal(t, 1, summary.Attempted)
	})

	t.Run("a run asked to stop during its refresh slot ends without an error", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		stopCtx, stop := context.WithCancel(ctx)
		slot := []*entity.Artist{
			{ID: "slot-1", Name: "One", MBID: "11111111-0000-4000-8000-000000000000", MBIDStatus: entity.MBIDStatusVerified},
			{ID: "slot-2", Name: "Two", MBID: "22222222-0000-4000-8000-000000000000", MBIDStatus: entity.MBIDStatusVerified},
		}
		d.repo.EXPECT().ListRefreshDue(anyCtx, 30, mock.AnythingOfType("int")).Return(slot, nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, slot[0].MBID).RunAndReturn(func(context.Context, string) (*entity.Artist, error) {
			stop()
			return nil, apperr.New(codes.Canceled, "canceled")
		}).Once()
		// Nothing else runs: neither the second artist nor verification.

		summary, err := d.uc.RefreshDue(stopCtx)

		require.NoError(t, err)
		assert.Zero(t, summary.Failed)
		assert.False(t, summary.CircuitBroken)
		assert.NotContains(t, d.logs.String(), "failed to refresh artist")
	})

	// @spec components/usecase/artist/refresh "Unverified artist in the slot"
	t.Run("the daily refresh skips artists whose MBID is not verified", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		slot := []*entity.Artist{
			{ID: "slot-u", Name: "Penthouse", MBID: ukBand, ListeningMBID: new(ukBand), MBIDStatus: entity.MBIDStatusUnverified},
			{ID: "slot-a", Name: "Yama", MBID: jpBand, ListeningMBID: new(jpBand), MBIDStatus: entity.MBIDStatusAmbiguous},
		}
		d.repo.EXPECT().ListRefreshDue(anyCtx, 30, mock.AnythingOfType("int")).Return(slot, nil).Once()
		d.repo.EXPECT().ListByMBIDStatus(anyCtx, entity.MBIDStatusUnverified).Return([]*entity.Artist{}, nil).Once()
		// No catalog read and no write for either: the mocks fail the test on one.

		summary, err := d.uc.RefreshDue(ctx)

		require.NoError(t, err)
		assert.Equal(t, 2, summary.Listed)
		assert.Zero(t, summary.Attempted)
	})

	// @spec components/usecase/artist/verify-mbid "Run stopped while verifying"
	t.Run("a run asked to stop while verifying counts no failed artist", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		stopCtx, stop := context.WithCancel(ctx)
		artists := unverified(3)
		d.repo.EXPECT().ListRefreshDue(anyCtx, 30, mock.AnythingOfType("int")).Return([]*entity.Artist{}, nil).Once()
		d.repo.EXPECT().ListByMBIDStatus(anyCtx, entity.MBIDStatusUnverified).Return(artists, nil).Once()
		// The run is stopped while the first artist is being verified: the
		// catalog read fails with the cancellation, and nothing else runs.
		d.repo.EXPECT().Get(anyCtx, "artist-0").Return(artists[0], nil).Once()
		d.idManager.EXPECT().GetArtist(anyCtx, artists[0].MBID).RunAndReturn(func(context.Context, string) (*entity.Artist, error) {
			stop()
			return nil, apperr.New(codes.Canceled, "canceled")
		}).Once()

		summary, err := d.uc.RefreshDue(stopCtx)

		require.NoError(t, err, "the job, not the usecase, fails a stopped run")
		assert.Zero(t, summary.VerifyFailed)
		assert.Zero(t, summary.VerifyAttempted)
		assert.False(t, summary.VerifyCircuitBroken)
		assert.NotContains(t, d.logs.String(), "failed to verify artist MBID")
	})

}
