package rdb_test

import (
	"context"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
)

// answersAfter is an OfficialSiteCatalog that runs during and then answers
// with url, as when something changes while the catalog is asked.
type answersAfter struct {
	during func()
	url    string
}

func (c answersAfter) ListOfficialSiteRelations(context.Context, string) (*entity.OfficialSiteRelations, error) {
	c.during()
	return &entity.OfficialSiteRelations{Relations: []entity.OfficialSiteRelation{{URL: c.url}}}, nil
}

// siteReadThen is an ArtistRepository whose GetOfficialSite is followed by act
// before it returns.
type siteReadThen struct {
	entity.ArtistRepository
	act func()
}

func (r siteReadThen) GetOfficialSite(ctx context.Context, artistID string) (*entity.OfficialSite, error) {
	s, err := r.ArtistRepository.GetOfficialSite(ctx, artistID)
	r.act()
	return s, err
}

// artistReads is an ArtistRepository that reports every Get.
type artistReads struct {
	entity.ArtistRepository
	read chan<- struct{}
}

func (r artistReads) Get(ctx context.Context, id string) (*entity.Artist, error) {
	a, err := r.ArtistRepository.Get(ctx, id)
	r.read <- struct{}{}
	return a, err
}

func TestArtistChangedDuringALookup(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	logger, err := logging.New()
	require.NoError(t, err)
	sites := usecase.NewOfficialSiteUseCase(repo, rdb.NewTransactor(db))
	const wrong, right = "https://namesake.example/", "https://right.example/"
	refresh := func(artistID, mbid string, during func()) error {
		return usecase.NewOfficialSiteRefreshUseCase(repo, nil, answersAfter{during, wrong}, rdb.NewTransactor(db), time.Now, logger).
			RefreshOfficialSite(ctx, artistID, mbid)
	}

	t.Run("MBID corrected while the MBID is verified", func(t *testing.T) {
		// @spec components/usecase/artist/verify-mbid "MBID corrected during the lookups"
		for _, wellKnown := range [][]string{{mbidB}, {mbidA, mbidB}} {
			cleanTables(t, db)
			id := seedArtist(t, db, "Penthouse", mbidA)
			catalog := entitymocks.NewMockArtistIdentityManager(t)
			catalog.EXPECT().GetArtist(mock.Anything, mock.Anything).
				RunAndReturn(func(_ context.Context, mbid string) (*entity.Artist, error) {
					return &entity.Artist{Name: "Penthouse", MBID: mbid}, nil
				})
			namesakes := entitymocks.NewMockNamesakeCatalog(t)
			namesakes.EXPECT().ListNamesakes(mock.Anything, "Penthouse").
				RunAndReturn(func(context.Context, string) ([]*entity.CatalogArtist, error) {
					// An admin corrects the MBID while the namesakes are read.
					return []*entity.CatalogArtist{{MBID: mbidA, Name: "Penthouse"}, {MBID: mbidB, Name: "Penthouse"}},
						repo.UpdateMBID(ctx, id, mbidC, "PENTHOUSE", false, nil)
				}).Once()
			describer := entitymocks.NewMockNamesakeDescriber(t)
			var described []*entity.NamesakeDescription
			for _, mbid := range wellKnown {
				described = append(described, &entity.NamesakeDescription{MBID: mbid})
			}
			describer.EXPECT().DescribeNamesakes(mock.Anything, mock.Anything).Return(described, nil).Once()
			uc := usecase.NewArtistUseCase(repo, nil, nil, nil, catalog, namesakes, describer, nil, time.Now, logger)

			require.NoError(t, uc.RunVerifyMBID(ctx, inlineFlow{}, id))

			got, err := repo.Get(ctx, id)
			require.NoError(t, err)
			assert.Equal(t, mbidC, got.MBID, "the admin's MBID stays")
			assert.Equal(t, entity.MBIDStatusVerified, got.MBIDStatus)
		}
	})

	t.Run("MBID corrected while the official site is read", func(t *testing.T) {
		// @spec components/usecase/artist/refresh-official-site "MBID corrected during the catalog's answer"
		cleanTables(t, db)
		id := seedArtist(t, db, "Penthouse", mbidA)

		require.NoError(t, refresh(id, mbidA, func() { require.NoError(t, repo.UpdateMBID(ctx, id, mbidB, "Penthouse", false, nil)) }))

		_, err := repo.GetOfficialSite(ctx, id)
		require.ErrorIs(t, err, apperr.ErrNotFound)
		got, err := repo.Get(ctx, id)
		require.NoError(t, err)
		assert.Nil(t, got.OfficialSiteCheckTime, "the artist is still due")
	})

	t.Run("MBID corrected while a follow reads the official site", func(t *testing.T) {
		// @spec components/usecase/follow/follow "MBID corrected during the lookup"
		cleanTables(t, db)
		id := seedArtist(t, db, "Penthouse", mbidA)
		// The follow's work runs in the background; its last read of the
		// artist is the one under the lock.
		read := make(chan struct{}, 2)
		reads := artistReads{ArtistRepository: repo, read: read}
		follows := usecase.NewFollowUseCase(rdb.NewFollowRepository(db, testAnnouncer), reads,
			answersAfter{func() { assert.NoError(t, repo.UpdateMBID(ctx, id, mbidB, "Penthouse", false, nil)) }, wrong},
			rdb.NewTransactor(db), storyFollowMetrics{}, logger)

		require.NoError(t, follows.Follow(ctx, seedUser(t, db, "Follower", "follower@example.com", entity.NewID()), id))
		<-read
		<-read
		// Waits for the background transaction: it holds the artist's lock.
		require.NoError(t, rdb.NewTransactor(db).Run(ctx, usecase.LockArtist(id), func(context.Context) error { return nil }))

		_, err := repo.GetOfficialSite(ctx, id)
		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("admin's official site is kept", func(t *testing.T) {
		// @spec components/usecase/official-site/update "Refresh after a correction"
		// @spec components/infrastructure/backend/process/database-decisions "Data changed while another service answered"
		cleanTables(t, db)
		id := seedArtist(t, db, "Penthouse", mbidA)
		require.NoError(t, refresh(id, mbidA, func() {}))
		stored, err := repo.GetOfficialSite(ctx, id)
		require.NoError(t, err)
		require.Equal(t, wrong, stored.URL)

		// Corrected while the catalog is asked, then refreshed again.
		require.NoError(t, refresh(id, mbidA, func() { require.NoError(t, sites.Update(ctx, id, right)) }))
		require.NoError(t, refresh(id, mbidA, func() {}))

		got, err := repo.GetOfficialSite(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, right, got.URL)
		assert.Equal(t, stored.ID, got.ID)
	})

	t.Run("admin corrects the site while a refresh stores the catalog's", func(t *testing.T) {
		// @spec components/usecase/official-site/update "Update during a refresh"
		cleanTables(t, db)
		id := seedArtist(t, db, "Penthouse", mbidA)
		require.NoError(t, repo.CreateOfficialSite(ctx, entity.NewOfficialSite(id, "https://old.example/", entity.OfficialSiteDecidedByCatalog)))
		updated := make(chan error, 1)
		// The admin's update starts once the refresh has read the site, and
		// gets time to finish if nothing makes it wait.
		racing := siteReadThen{ArtistRepository: repo, act: func() {
			go func() { updated <- sites.Update(ctx, id, right) }()
			select {
			case err := <-updated:
				updated <- err
			case <-time.After(300 * time.Millisecond):
			}
		}}
		refreshing := usecase.NewOfficialSiteRefreshUseCase(racing, nil, answersAfter{func() {}, wrong}, rdb.NewTransactor(db), time.Now, logger)

		require.NoError(t, refreshing.RefreshOfficialSite(ctx, id, mbidA))
		require.NoError(t, <-updated)

		got, err := repo.GetOfficialSite(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, right, got.URL)
	})

	t.Run("site of an unknown artist", func(t *testing.T) {
		// @spec components/usecase/official-site/create "Unknown artist"
		require.ErrorIs(t, sites.Create(ctx, entity.NewID(), right), apperr.ErrFailedPrecondition)
		require.ErrorIs(t, sites.Update(ctx, entity.NewID(), right), apperr.ErrNotFound)
	})
}
