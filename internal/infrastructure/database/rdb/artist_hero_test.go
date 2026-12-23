package rdb_test

import (
	"context"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// createHeroArtist registers an artist with the given fanart (none when nil)
// and hero id (none when empty), and returns its id.
func createHeroArtist(t *testing.T, ctx context.Context, repo *rdb.ArtistRepository, db *rdb.Database, mbid string, fanart *entity.Fanart, heroID string) string {
	t.Helper()
	created, err := repo.Create(ctx, entity.NewArtist("Hero "+mbid, mbid))
	require.NoError(t, err)
	id := created[0].ID
	if fanart != nil {
		require.NoError(t, repo.UpdateFanart(ctx, id, mbid, fanart, time.Now()))
	}
	if heroID != "" {
		require.NoError(t, repo.UpdateHero(ctx, id, &heroID))
	}
	return id
}

func backgroundFanart(ids ...string) *entity.Fanart {
	f := &entity.Fanart{}
	for _, id := range ids {
		f.ArtistBackground = append(f.ArtistBackground, entity.FanartImage{ID: id, URL: "https://assets.fanart.tv/fanart/" + id + ".jpg", Likes: 1})
	}
	return f
}

func candidateIDs(t *testing.T, ctx context.Context, repo *rdb.ArtistRepository) []string {
	t.Helper()
	got, err := repo.ListHeroCandidates(ctx)
	require.NoError(t, err)
	ids := make([]string, 0, len(got))
	for _, a := range got {
		ids = append(ids, a.ID)
	}
	return ids
}

func TestArtistRepository_ListHeroCandidates(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	t.Run("returns an artist with a background image", func(t *testing.T) {
		// @spec components/entity/artist/list-hero-candidates "Artist with a background image"
		cleanTables(t, db)
		id := createHeroArtist(t, ctx, repo, db, "fa000000-0000-0000-0000-00000000e001", backgroundFanart("10361"), "")

		got, err := repo.ListHeroCandidates(ctx)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, id, got[0].ID)
		require.NotNil(t, got[0].Fanart)
		assert.Equal(t, "10361", got[0].Fanart.ArtistBackground[0].ID)
		assert.Nil(t, got[0].HeroFanartImageID)
	})

	t.Run("returns an artist whose background is gone but has a hero", func(t *testing.T) {
		// @spec components/entity/artist/list-hero-candidates "Artist whose background is gone"
		cleanTables(t, db)
		// A fanart without backgrounds stores artistbackground as JSON null.
		noBackground := &entity.Fanart{ArtistThumb: []entity.FanartImage{{ID: "1", URL: "https://assets.fanart.tv/t.jpg"}}}
		id := createHeroArtist(t, ctx, repo, db, "fa000000-0000-0000-0000-00000000e002", noBackground, "10361")

		got, err := repo.ListHeroCandidates(ctx)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, id, got[0].ID)
		require.NotNil(t, got[0].HeroFanartImageID)
		assert.Equal(t, "10361", *got[0].HeroFanartImageID)
	})

	t.Run("leaves out an artist with other kinds only", func(t *testing.T) {
		// @spec components/entity/artist/list-hero-candidates "Artist with other kinds only"
		cleanTables(t, db)
		thumbsOnly := &entity.Fanart{ArtistThumb: []entity.FanartImage{{ID: "1", URL: "https://assets.fanart.tv/t.jpg"}}}
		createHeroArtist(t, ctx, repo, db, "fa000000-0000-0000-0000-00000000e003", thumbsOnly, "")
		// An empty (not null) list of backgrounds does not qualify either.
		createHeroArtist(t, ctx, repo, db, "fa000000-0000-0000-0000-00000000e004", &entity.Fanart{ArtistBackground: []entity.FanartImage{}}, "")

		assert.Empty(t, candidateIDs(t, ctx, repo))
	})

	t.Run("leaves out an artist never checked", func(t *testing.T) {
		// @spec components/entity/artist/list-hero-candidates "Artist never checked"
		cleanTables(t, db)
		createHeroArtist(t, ctx, repo, db, "fa000000-0000-0000-0000-00000000e005", nil, "")

		assert.Empty(t, candidateIDs(t, ctx, repo))
	})

	t.Run("returns an empty list without error when nothing qualifies", func(t *testing.T) {
		// @spec components/entity/artist/list-hero-candidates "Nothing qualifies"
		cleanTables(t, db)

		got, err := repo.ListHeroCandidates(ctx)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("returns each qualifying artist once", func(t *testing.T) {
		cleanTables(t, db)
		id := createHeroArtist(t, ctx, repo, db, "fa000000-0000-0000-0000-00000000e006", backgroundFanart("1", "2", "3"), "1")

		assert.Equal(t, []string{id}, candidateIDs(t, ctx, repo))
	})
}

func TestArtistRepository_UpdateHero(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	heroOf := func(t *testing.T, id string) *string {
		t.Helper()
		got, err := repo.Get(ctx, id)
		require.NoError(t, err)
		return got.HeroFanartImageID
	}

	t.Run("sets the id for an artist without a hero", func(t *testing.T) {
		// @spec components/entity/artist/update-hero "Id given"
		cleanTables(t, db)
		id := createHeroArtist(t, ctx, repo, db, "fa000000-0000-0000-0000-00000000e101", nil, "")

		require.NoError(t, repo.UpdateHero(ctx, id, new("10361")))

		assert.Equal(t, new("10361"), heroOf(t, id))
	})

	t.Run("replaces the id", func(t *testing.T) {
		// @spec components/entity/artist/update-hero "Replaced"
		cleanTables(t, db)
		id := createHeroArtist(t, ctx, repo, db, "fa000000-0000-0000-0000-00000000e102", nil, "A")

		require.NoError(t, repo.UpdateHero(ctx, id, new("B")))

		assert.Equal(t, new("B"), heroOf(t, id))
	})

	t.Run("removes the id when none is given", func(t *testing.T) {
		// @spec components/entity/artist/update-hero "Cleared"
		cleanTables(t, db)
		id := createHeroArtist(t, ctx, repo, db, "fa000000-0000-0000-0000-00000000e103", nil, "A")

		require.NoError(t, repo.UpdateHero(ctx, id, nil))

		assert.Nil(t, heroOf(t, id))
	})

	t.Run("changes no other attribute", func(t *testing.T) {
		// @spec components/entity/artist/update-hero "Other attributes"
		cleanTables(t, db)
		id := createHeroArtist(t, ctx, repo, db, "fa000000-0000-0000-0000-00000000e104", backgroundFanart("10361"), "")
		before, err := repo.Get(ctx, id)
		require.NoError(t, err)

		require.NoError(t, repo.UpdateHero(ctx, id, new("10361")))

		after, err := repo.Get(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, before.Fanart, after.Fanart)
		require.NotNil(t, after.FanartSyncTime)
		assert.True(t, before.FanartSyncTime.Equal(*after.FanartSyncTime))
		assert.Equal(t, before.Name, after.Name)
		assert.Equal(t, before.MBID, after.MBID)
	})

	t.Run("returns NotFound for an unknown artist", func(t *testing.T) {
		// @spec components/entity/artist/update-hero "Unknown artist"
		cleanTables(t, db)

		err := repo.UpdateHero(ctx, "00000000-0000-0000-0000-000000000000", new("10361"))

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("refuses an id that is not safe in an object key", func(t *testing.T) {
		cleanTables(t, db)
		id := createHeroArtist(t, ctx, repo, db, "fa000000-0000-0000-0000-00000000e105", nil, "")

		assert.Error(t, repo.UpdateHero(ctx, id, new("../x")))
		assert.Error(t, repo.UpdateHero(ctx, id, new("")))
		assert.Nil(t, heroOf(t, id))
	})

	t.Run("UpdateFanart keeps the hero id", func(t *testing.T) {
		// @spec components/entity/artist/update-fanart "Hero kept"
		cleanTables(t, db)
		id := createHeroArtist(t, ctx, repo, db, "fa000000-0000-0000-0000-00000000e106", backgroundFanart("A"), "A")

		require.NoError(t, repo.UpdateFanart(ctx, id, "fa000000-0000-0000-0000-00000000e106", backgroundFanart("B"), time.Now()))
		assert.Equal(t, new("A"), heroOf(t, id))

		require.NoError(t, repo.UpdateFanart(ctx, id, "fa000000-0000-0000-0000-00000000e106", nil, time.Now()))
		assert.Equal(t, new("A"), heroOf(t, id))
	})
}

func TestConcertRepository_PerformersCarryTheHeroID(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	artistRepo := rdb.NewArtistRepository(db, testAnnouncer)
	concertRepo := rdb.NewConcertRepository(db, testAnnouncer)
	ctx := context.Background()

	withHero := createHeroArtist(t, ctx, artistRepo, db, "fa000000-0000-0000-0000-00000000e201", nil, "10361")
	without := createHeroArtist(t, ctx, artistRepo, db, "fa000000-0000-0000-0000-00000000e202", nil, "")
	venueID := seedVenue(t, db, "Hero Hall")
	seedEvent(t, db, venueID, withHero, "Hero Show", "2099-01-01")
	seedEvent(t, db, venueID, without, "Plain Show", "2099-01-02")

	for artistID, want := range map[string]*string{withHero: new("10361"), without: nil} {
		concerts, err := concertRepo.ListByArtist(ctx, artistID)
		require.NoError(t, err)
		require.Len(t, concerts, 1)
		require.Len(t, concerts[0].Artists, 1)
		assert.Equal(t, want, concerts[0].Artists[0].HeroFanartImageID, artistID)
	}
}

func TestFollowRepository_ListByUserCarriesTheHeroID(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	artistRepo := rdb.NewArtistRepository(db, testAnnouncer)
	followRepo := rdb.NewFollowRepository(db, testAnnouncer)
	ctx := context.Background()

	withHero := createHeroArtist(t, ctx, artistRepo, db, "fa000000-0000-0000-0000-00000000e301", nil, "10361")
	without := createHeroArtist(t, ctx, artistRepo, db, "fa000000-0000-0000-0000-00000000e302", nil, "")
	userID := seedUser(t, db, "Hero Fan", "hero-fan@example.com", "ext-hero-fan")
	require.NoError(t, followRepo.Follow(ctx, userID, withHero))
	require.NoError(t, followRepo.Follow(ctx, userID, without))

	followed, err := followRepo.ListByUser(ctx, userID)

	require.NoError(t, err)
	require.Len(t, followed, 2)
	got := map[string]*string{}
	for _, f := range followed {
		got[f.Artist.ID] = f.Artist.HeroFanartImageID
	}
	assert.Equal(t, map[string]*string{withHero: new("10361"), without: nil}, got)
}
