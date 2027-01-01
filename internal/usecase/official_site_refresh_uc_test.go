package usecase_test

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const (
	refreshArtistID = "019a0000-0000-7000-8000-000000000001"
	refreshMBID     = "4a6b6e1c-1b4e-4e43-9e8b-2f6c3c1f0a01"
)

// officialSiteRefreshTestDeps holds all dependencies for OfficialSiteRefreshUseCase tests.
type officialSiteRefreshTestDeps struct {
	artistRepo  *mocks.MockArtistRepository
	followRepo  *mocks.MockFollowRepository
	siteCatalog *mocks.MockOfficialSiteCatalog
	// mbidNow is the MBID the artist has when the store re-reads it.
	mbidNow string
	logs    *bytes.Buffer
	uc      usecase.OfficialSiteRefreshUseCase
}

func newOfficialSiteRefreshTestDeps(t *testing.T) *officialSiteRefreshTestDeps {
	t.Helper()
	logger, logs := newCaptureLogger(t)
	d := &officialSiteRefreshTestDeps{
		artistRepo:  mocks.NewMockArtistRepository(t),
		followRepo:  mocks.NewMockFollowRepository(t),
		siteCatalog: mocks.NewMockOfficialSiteCatalog(t),
		mbidNow:     refreshMBID,
		logs:        logs,
	}
	// The store re-reads the artist under its lock; it still has the MBID that
	// was looked up.
	d.artistRepo.EXPECT().Get(mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, id string) (*entity.Artist, error) {
			for _, f := range followedArtists(19) {
				if f.Artist.ID == id {
					return f.Artist, nil
				}
			}
			return &entity.Artist{ID: id, MBID: d.mbidNow}, nil
		}).Maybe()
	d.uc = usecase.NewOfficialSiteRefreshUseCase(d.artistRepo, d.followRepo, d.siteCatalog, runsAnyLock(t), func() time.Time { return refreshNow }, logger)
	return d
}

// refreshNow is the time the tests' clock reads; a refresh records it as the
// check time.
var refreshNow = time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)

func TestOfficialSiteRefreshUseCase_RefreshOfficialSite(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// @spec components/usecase/artist/refresh-official-site "Catalog resolves to a different site"
	t.Run("Catalog resolves to a different site", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)

		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, refreshMBID).Return(siteRelations("https://www.hitsujibungaku.info/"), nil).Once()
		d.artistRepo.EXPECT().GetOfficialSite(ctx, refreshArtistID).
			Return(&entity.OfficialSite{ID: "site-1", ArtistID: refreshArtistID, URL: "http://hitsujibungaku.jimdo.com/", URLDecidedBy: entity.OfficialSiteDecidedByCatalog}, nil).Once()
		d.artistRepo.EXPECT().UpdateOfficialSiteURL(ctx, refreshArtistID, "https://www.hitsujibungaku.info/", entity.OfficialSiteDecidedByCatalog).Return(nil).Once()
		d.artistRepo.EXPECT().MarkOfficialSiteChecked(ctx, refreshArtistID, refreshNow).Return(nil).Once()

		err := d.uc.RefreshOfficialSite(ctx, refreshArtistID, refreshMBID)

		assert.NoError(t, err)
	})

	// @spec components/usecase/artist/refresh-official-site "Catalog resolves to the stored site"
	t.Run("Catalog resolves to the stored site", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)

		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, refreshMBID).Return(siteRelations("https://yorushika.com/"), nil).Once()
		d.artistRepo.EXPECT().GetOfficialSite(ctx, refreshArtistID).
			Return(&entity.OfficialSite{ID: "site-1", ArtistID: refreshArtistID, URL: "https://yorushika.com/", URLDecidedBy: entity.OfficialSiteDecidedByCatalog}, nil).Once()
		d.artistRepo.EXPECT().MarkOfficialSiteChecked(ctx, refreshArtistID, refreshNow).Return(nil).Once()

		err := d.uc.RefreshOfficialSite(ctx, refreshArtistID, refreshMBID)

		assert.NoError(t, err)
		d.artistRepo.AssertNotCalled(t, "UpdateOfficialSiteURL", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		d.artistRepo.AssertNotCalled(t, "CreateOfficialSite", mock.Anything, mock.Anything)
	})

	// @spec components/usecase/artist/refresh-official-site "Artist without a site gets one"
	t.Run("Artist without a site gets one", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)

		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, refreshMBID).Return(siteRelations("https://illit-official.jp/"), nil).Once()
		d.artistRepo.EXPECT().GetOfficialSite(ctx, refreshArtistID).
			Return(nil, apperr.New(codes.NotFound, "official site not found")).Once()
		d.artistRepo.EXPECT().CreateOfficialSite(ctx, mock.MatchedBy(func(s *entity.OfficialSite) bool {
			return s.ID != "" && s.ArtistID == refreshArtistID && s.URL == "https://illit-official.jp/" && s.URLDecidedBy == entity.OfficialSiteDecidedByCatalog
		})).Return(nil).Once()
		d.artistRepo.EXPECT().MarkOfficialSiteChecked(ctx, refreshArtistID, refreshNow).Return(nil).Once()

		err := d.uc.RefreshOfficialSite(ctx, refreshArtistID, refreshMBID)

		assert.NoError(t, err)
	})

	// @spec components/usecase/artist/refresh-official-site "Admin corrected the site"
	t.Run("Admin corrected the site", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)

		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, refreshMBID).Return(siteRelations("https://wrong.example.com/"), nil).Once()
		d.artistRepo.EXPECT().GetOfficialSite(ctx, refreshArtistID).
			Return(&entity.OfficialSite{ID: "site-1", ArtistID: refreshArtistID, URL: "https://right.example.com/", URLDecidedBy: entity.OfficialSiteDecidedByAdmin}, nil).Once()
		d.artistRepo.EXPECT().MarkOfficialSiteChecked(ctx, refreshArtistID, refreshNow).Return(nil).Once()
		// UpdateOfficialSiteURL is not expected.

		assert.NoError(t, d.uc.RefreshOfficialSite(ctx, refreshArtistID, refreshMBID))
	})

	// @spec components/usecase/artist/refresh-official-site "MBID corrected during the catalog's answer"
	t.Run("MBID corrected during the catalog's answer", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)
		d.mbidNow = "9604bb00-65c5-4b67-a174-c46c063ba794"

		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, refreshMBID).Return(siteRelations("https://namesake.example.com/"), nil).Once()
		// Neither a site nor a check time is expected to be stored.

		assert.NoError(t, d.uc.RefreshOfficialSite(ctx, refreshArtistID, refreshMBID))
	})

	// @spec components/usecase/artist/refresh-official-site "Catalog lists no active homepage"
	t.Run("Catalog lists no active homepage", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)

		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, refreshMBID).Return(siteRelations(""), nil).Once()
		d.artistRepo.EXPECT().MarkOfficialSiteChecked(ctx, refreshArtistID, refreshNow).Return(nil).Once()

		err := d.uc.RefreshOfficialSite(ctx, refreshArtistID, refreshMBID)

		assert.NoError(t, err)
		d.artistRepo.AssertNotCalled(t, "UpdateOfficialSiteURL", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		d.artistRepo.AssertNotCalled(t, "CreateOfficialSite", mock.Anything, mock.Anything)
	})

	// @spec components/usecase/artist/refresh-official-site "No site anywhere"
	t.Run("No site anywhere", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)

		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, refreshMBID).Return(siteRelations(""), nil).Once()
		d.artistRepo.EXPECT().MarkOfficialSiteChecked(ctx, refreshArtistID, refreshNow).Return(nil).Once()

		err := d.uc.RefreshOfficialSite(ctx, refreshArtistID, refreshMBID)

		assert.NoError(t, err)
		d.artistRepo.AssertNotCalled(t, "CreateOfficialSite", mock.Anything, mock.Anything)
	})

	// @spec components/usecase/artist/refresh-official-site "MBID unknown to the catalog"
	t.Run("MBID unknown to the catalog", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)

		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, refreshMBID).
			Return(nil, apperr.New(codes.NotFound, "musicbrainz url-rels request failed")).Once()
		d.artistRepo.EXPECT().MarkOfficialSiteChecked(ctx, refreshArtistID, refreshNow).Return(nil).Once()

		err := d.uc.RefreshOfficialSite(ctx, refreshArtistID, refreshMBID)

		assert.NoError(t, err)
		d.artistRepo.AssertNotCalled(t, "GetOfficialSite", mock.Anything, mock.Anything)
		d.artistRepo.AssertNotCalled(t, "UpdateOfficialSiteURL", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		d.artistRepo.AssertNotCalled(t, "CreateOfficialSite", mock.Anything, mock.Anything)
	})

	// @spec components/usecase/artist/refresh-official-site "Catalog unreachable"
	t.Run("Catalog unreachable", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)

		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, refreshMBID).
			Return(nil, apperr.New(codes.Unavailable, "musicbrainz url-rels request failed")).Once()

		err := d.uc.RefreshOfficialSite(ctx, refreshArtistID, refreshMBID)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		d.artistRepo.AssertNotCalled(t, "UpdateOfficialSiteURL", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		d.artistRepo.AssertNotCalled(t, "CreateOfficialSite", mock.Anything, mock.Anything)
		d.artistRepo.AssertNotCalled(t, "MarkOfficialSiteChecked", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("a GetOfficialSite failure other than NotFound records no check", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)

		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, refreshMBID).Return(siteRelations("https://example.com/"), nil).Once()
		d.artistRepo.EXPECT().GetOfficialSite(ctx, refreshArtistID).
			Return(nil, apperr.New(codes.Internal, "db down")).Once()

		err := d.uc.RefreshOfficialSite(ctx, refreshArtistID, refreshMBID)

		assert.ErrorIs(t, err, apperr.ErrInternal)
		d.artistRepo.AssertNotCalled(t, "MarkOfficialSiteChecked", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("an UpdateOfficialSiteURL failure records no check", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)

		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, refreshMBID).Return(siteRelations("https://new.example.com/"), nil).Once()
		d.artistRepo.EXPECT().GetOfficialSite(ctx, refreshArtistID).
			Return(&entity.OfficialSite{ID: "site-1", ArtistID: refreshArtistID, URL: "https://old.example.com/", URLDecidedBy: entity.OfficialSiteDecidedByCatalog}, nil).Once()
		d.artistRepo.EXPECT().UpdateOfficialSiteURL(ctx, refreshArtistID, "https://new.example.com/", entity.OfficialSiteDecidedByCatalog).
			Return(apperr.New(codes.InvalidArgument, "invalid official site url")).Once()

		err := d.uc.RefreshOfficialSite(ctx, refreshArtistID, refreshMBID)

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		d.artistRepo.AssertNotCalled(t, "MarkOfficialSiteChecked", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("a CreateOfficialSite failure records no check", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)

		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, refreshMBID).Return(siteRelations("https://new.example.com/"), nil).Once()
		d.artistRepo.EXPECT().GetOfficialSite(ctx, refreshArtistID).
			Return(nil, apperr.New(codes.NotFound, "official site not found")).Once()
		d.artistRepo.EXPECT().CreateOfficialSite(ctx, mock.Anything).
			Return(apperr.New(codes.AlreadyExists, "official site exists")).Once()

		err := d.uc.RefreshOfficialSite(ctx, refreshArtistID, refreshMBID)

		assert.ErrorIs(t, err, apperr.ErrAlreadyExists)
		d.artistRepo.AssertNotCalled(t, "MarkOfficialSiteChecked", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("a change that is not committed is not logged as made", func(t *testing.T) {
		t.Parallel()
		for _, markErr := range []error{apperr.New(codes.Unavailable, "db down"), nil} {
			d := newOfficialSiteRefreshTestDeps(t)
			d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, refreshMBID).Return(siteRelations("https://new.example.com/"), nil).Once()
			d.artistRepo.EXPECT().GetOfficialSite(ctx, refreshArtistID).
				Return(nil, apperr.New(codes.NotFound, "official site not found")).Once()
			d.artistRepo.EXPECT().CreateOfficialSite(ctx, mock.Anything).Return(nil).Once()
			d.artistRepo.EXPECT().MarkOfficialSiteChecked(ctx, refreshArtistID, refreshNow).Return(markErr).Once()

			err := d.uc.RefreshOfficialSite(ctx, refreshArtistID, refreshMBID)

			assert.ErrorIs(t, err, markErr)
			assert.Equal(t, markErr == nil, strings.Contains(d.logs.String(), "official site created from catalog"))
		}
	})

	t.Run("a MarkOfficialSiteChecked failure is returned", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)

		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, refreshMBID).Return(siteRelations(""), nil).Once()
		d.artistRepo.EXPECT().MarkOfficialSiteChecked(ctx, refreshArtistID, mock.Anything).
			Return(apperr.New(codes.NotFound, "artist not found")).Once()

		err := d.uc.RefreshOfficialSite(ctx, refreshArtistID, refreshMBID)

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestOfficialSiteRefreshBatchSize(t *testing.T) {
	t.Parallel()

	tests := []struct {
		followed int
		want     int
	}{
		{followed: 133, want: 19},
		{followed: 0, want: 0},
		{followed: 1, want: 1},
		{followed: 7, want: 1},
		{followed: 8, want: 2},
		{followed: 140, want: 20},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("%d followed", tt.followed), func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, usecase.ExportedOfficialSiteRefreshBatchSize(tt.followed))
		})
	}
}

// followedArtists returns n distinct followed artists.
func followedArtists(n int) []*entity.AnyFollowedArtist {
	artists := make([]*entity.AnyFollowedArtist, n)
	for i := range n {
		artists[i] = &entity.AnyFollowedArtist{Artist: &entity.Artist{
			ID:   fmt.Sprintf("artist-%03d", i),
			Name: fmt.Sprintf("Artist %03d", i),
			MBID: fmt.Sprintf("00000000-0000-0000-0000-000000000%03d", i),
		}}
	}
	return artists
}

// artistsOf returns the artists of the followed artists, in order.
func artistsOf(followed []*entity.AnyFollowedArtist) []*entity.Artist {
	artists := make([]*entity.Artist, len(followed))
	for i, f := range followed {
		artists[i] = f.Artist
	}
	return artists
}

func TestOfficialSiteRefreshUseCase_RefreshDueOfficialSites(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	const age = 7 * 24 * time.Hour

	// @spec components/usecase/artist/refresh-official-site "Batch size"
	t.Run("Batch size", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)
		// 40 artists are due; ListStaleOfficialSite returns the first 19 of
		// them because the run asks for ceil(133 / 7) = 19.
		due := artistsOf(followedArtists(19))

		d.followRepo.EXPECT().ListAll(ctx).Return(followedArtists(133), nil).Once()
		d.artistRepo.EXPECT().ListStaleOfficialSite(ctx, mock.Anything, age, 19).Return(due, nil).Once()
		var refreshed []string
		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, mock.Anything).
			RunAndReturn(func(_ context.Context, mbid string) (*entity.OfficialSiteRelations, error) {
				refreshed = append(refreshed, mbid)
				return siteRelations(""), nil
			}).Times(19)
		d.artistRepo.EXPECT().MarkOfficialSiteChecked(ctx, mock.Anything, mock.Anything).Return(nil).Times(19)

		got, err := d.uc.RefreshDueOfficialSites(ctx)

		require.NoError(t, err)
		assert.Equal(t, &usecase.OfficialSiteRefreshSummary{
			Followed: 133, BatchSize: 19, Due: 19, Attempted: 19, Failed: 0,
		}, got)
		wantOrder := make([]string, len(due))
		for i, a := range due {
			wantOrder[i] = a.MBID
		}
		assert.Equal(t, wantOrder, refreshed)
	})

	// @spec components/usecase/artist/refresh-official-site "Nobody followed"
	t.Run("Nobody followed", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)

		d.followRepo.EXPECT().ListAll(ctx).Return([]*entity.AnyFollowedArtist{}, nil).Once()

		got, err := d.uc.RefreshDueOfficialSites(ctx)

		require.NoError(t, err)
		assert.Equal(t, &usecase.OfficialSiteRefreshSummary{}, got)
		d.artistRepo.AssertNotCalled(t, "ListStaleOfficialSite", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		d.siteCatalog.AssertNotCalled(t, "ListOfficialSiteRelations", mock.Anything, mock.Anything)
	})

	// @spec components/usecase/artist/refresh-official-site "Consecutive failures"
	t.Run("Consecutive failures", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)
		due := artistsOf(followedArtists(5))

		d.followRepo.EXPECT().ListAll(ctx).Return(followedArtists(35), nil).Once()
		d.artistRepo.EXPECT().ListStaleOfficialSite(ctx, mock.Anything, age, 5).Return(due, nil).Once()
		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, mock.Anything).
			Return(nil, apperr.New(codes.Unavailable, "musicbrainz url-rels request failed")).Times(3)

		got, err := d.uc.RefreshDueOfficialSites(ctx)

		require.NoError(t, err)
		assert.Equal(t, &usecase.OfficialSiteRefreshSummary{
			Followed: 35, BatchSize: 5, Due: 5, Attempted: 3, Failed: 3, CircuitBroken: true,
		}, got)
		// No check is recorded, so every artist stays due for the next run.
		d.artistRepo.AssertNotCalled(t, "MarkOfficialSiteChecked", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("a single failure does not stop the run", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)
		due := artistsOf(followedArtists(3))

		d.followRepo.EXPECT().ListAll(ctx).Return(followedArtists(21), nil).Once()
		d.artistRepo.EXPECT().ListStaleOfficialSite(ctx, mock.Anything, age, 3).Return(due, nil).Once()
		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, due[0].MBID).
			Return(nil, apperr.New(codes.Unavailable, "musicbrainz url-rels request failed")).Once()
		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, due[1].MBID).Return(siteRelations(""), nil).Once()
		d.siteCatalog.EXPECT().ListOfficialSiteRelations(ctx, due[2].MBID).Return(siteRelations(""), nil).Once()
		d.artistRepo.EXPECT().MarkOfficialSiteChecked(ctx, mock.Anything, mock.Anything).Return(nil).Times(2)

		got, err := d.uc.RefreshDueOfficialSites(ctx)

		require.NoError(t, err)
		assert.Equal(t, 3, got.Attempted)
		assert.Equal(t, 1, got.Failed)
		assert.False(t, got.CircuitBroken)
	})

	t.Run("stops when asked to shut down", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)
		runCtx, cancel := context.WithCancel(ctx)
		due := artistsOf(followedArtists(3))

		d.followRepo.EXPECT().ListAll(runCtx).Return(followedArtists(21), nil).Once()
		d.artistRepo.EXPECT().ListStaleOfficialSite(runCtx, mock.Anything, age, 3).Return(due, nil).Once()
		d.siteCatalog.EXPECT().ListOfficialSiteRelations(runCtx, due[0].MBID).
			RunAndReturn(func(context.Context, string) (*entity.OfficialSiteRelations, error) {
				cancel()
				return siteRelations(""), nil
			}).Once()
		d.artistRepo.EXPECT().MarkOfficialSiteChecked(runCtx, due[0].ID, mock.Anything).Return(nil).Once()

		got, err := d.uc.RefreshDueOfficialSites(runCtx)

		require.NoError(t, err)
		assert.Equal(t, 1, got.Attempted)
	})

	t.Run("a refresh cut off by a stop is no failure", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)
		runCtx, cancel := context.WithCancel(ctx)
		due := artistsOf(followedArtists(3))
		d.followRepo.EXPECT().ListAll(runCtx).Return(followedArtists(21), nil).Once()
		d.artistRepo.EXPECT().ListStaleOfficialSite(runCtx, mock.Anything, age, 3).Return(due, nil).Once()
		d.siteCatalog.EXPECT().ListOfficialSiteRelations(runCtx, due[0].MBID).
			RunAndReturn(func(context.Context, string) (*entity.OfficialSiteRelations, error) {
				cancel()
				return nil, apperr.Wrap(context.Canceled, codes.Canceled, "request")
			}).Once()

		got, err := d.uc.RefreshDueOfficialSites(runCtx)

		require.NoError(t, err)
		assert.Zero(t, got.Attempted)
		assert.Zero(t, got.Failed)
		assert.NotContains(t, d.logs.String(), `"level":"ERROR"`)
	})

	t.Run("a ListAll failure is returned", func(t *testing.T) {
		t.Parallel()
		d := newOfficialSiteRefreshTestDeps(t)

		d.followRepo.EXPECT().ListAll(ctx).Return(nil, apperr.New(codes.Internal, "db down")).Once()

		got, err := d.uc.RefreshDueOfficialSites(ctx)

		assert.ErrorIs(t, err, apperr.ErrInternal)
		assert.Nil(t, got)
	})
}

// siteRelations is what the catalog records for an artist whose only official
// homepage link is url, or for an artist with no link when url is "".
func siteRelations(url string) *entity.OfficialSiteRelations {
	rels := &entity.OfficialSiteRelations{ArtistName: "Artist"}
	if url != "" {
		rels.Relations = []entity.OfficialSiteRelation{{URL: url}}
	}
	return rels
}
