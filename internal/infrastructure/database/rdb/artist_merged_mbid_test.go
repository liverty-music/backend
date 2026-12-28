package rdb_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/testutil"
)

// mergeInCatalog records in the copy of the music catalog that it merged the
// MBID from into the MBID into.
func mergeInCatalog(t *testing.T, db *rdb.Database, from, into string) {
	t.Helper()
	_, err := db.Pool.Exec(context.Background(),
		`INSERT INTO musicbrainz.artist_redirects (merged_mbid, mbid) VALUES ($1, $2)`, from, into)
	require.NoError(t, err)
}

// cleanArtistsAndMerges empties the artists and the catalog's merged MBIDs,
// which cleanTables leaves.
func cleanArtistsAndMerges(t *testing.T, db *rdb.Database) {
	t.Helper()
	cleanTables(t, db)
	_, err := db.Pool.Exec(context.Background(), `TRUNCATE musicbrainz.artist_redirects`)
	require.NoError(t, err)
}

func TestArtistRepository_UpdateMergedMBID(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	get := func(t *testing.T, id string) *entity.Artist {
		t.Helper()
		got, err := repo.Get(ctx, id)
		require.NoError(t, err)
		return got
	}

	// @spec components/entity/artist/update-merged-mbid "Merged MBID"
	t.Run("Merged MBID", func(t *testing.T) {
		cleanTables(t, db)
		id := seedArtist(t, db, "Penthouse", mbidA)
		giveDetails(t, db, repo, id)
		userID := seedUser(t, db, "Fan", "fan-merged@example.com", "ext-fan-merged")
		followArtist(t, db, userID, id)
		before := get(t, id)
		site, err := repo.GetOfficialSite(ctx, id)
		require.NoError(t, err)
		announced := countAnnouncements(t, db)

		require.NoError(t, repo.UpdateMergedMBID(ctx, id, mbidA, mbidB))

		want := *before
		want.MBID = mbidB
		assert.Equal(t, &want, get(t, id), "only the MBID changes")
		assert.Equal(t, new(mbidA), get(t, id).ListeningMBID)
		siteAfter, err := repo.GetOfficialSite(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, site, siteAfter)
		var followers int
		require.NoError(t, db.Pool.QueryRow(ctx, `SELECT count(*) FROM followed_artists WHERE artist_id = $1`, id).Scan(&followers))
		assert.Equal(t, 1, followers)
		assert.Equal(t, announced, countAnnouncements(t, db), "nothing is announced")
	})

	// @spec components/entity/artist/update-merged-mbid "Merged into its own listening MBID"
	t.Run("Merged into its own listening MBID", func(t *testing.T) {
		cleanTables(t, db)
		id := seedArtist(t, db, "Penthouse", mbidB)
		_, err := db.Pool.Exec(ctx, `UPDATE artists SET mbid = $2 WHERE id = $1`, id, mbidA)
		require.NoError(t, err)

		require.NoError(t, repo.UpdateMergedMBID(ctx, id, mbidA, mbidB))

		got := get(t, id)
		assert.Equal(t, mbidB, got.MBID)
		assert.Equal(t, new(mbidB), got.ListeningMBID)
	})

	// @spec components/entity/artist/update-merged-mbid "MBID corrected in the meantime"
	t.Run("MBID corrected in the meantime", func(t *testing.T) {
		cleanTables(t, db)
		id := seedArtist(t, db, "Penthouse", mbidA)
		require.NoError(t, repo.UpdateMBID(ctx, id, mbidC, "Penthouse", false, nil))

		require.NoError(t, repo.UpdateMergedMBID(ctx, id, mbidA, mbidB))

		assert.Equal(t, mbidC, get(t, id).MBID)
	})

	// @spec components/entity/artist/update-merged-mbid "Both MBIDs registered"
	t.Run("Both MBIDs registered", func(t *testing.T) {
		for name, seedOther := range map[string]func(*testing.T) string{
			"as the other's mbid": func(t *testing.T) string { return seedArtist(t, db, "Survivor", mbidB) },
			"as the other's listening MBID": func(t *testing.T) string {
				id := seedArtist(t, db, "Survivor", mbidB)
				require.NoError(t, repo.UpdateMBID(ctx, id, mbidC, "Survivor", false, nil))
				return id
			},
		} {
			t.Run(name, func(t *testing.T) {
				cleanTables(t, db)
				id := seedArtist(t, db, "Penthouse", mbidA)
				other := seedOther(t)
				before, otherBefore := get(t, id), get(t, other)

				err := repo.UpdateMergedMBID(ctx, id, mbidA, mbidB)

				assert.ErrorIs(t, err, apperr.ErrAlreadyExists)
				assert.Equal(t, before, get(t, id))
				assert.Equal(t, otherBefore, get(t, other))
			})
		}
	})

	// @spec components/entity/artist/update-merged-mbid "Registered at the same time"
	t.Run("Waits while a registration holds the lock", func(t *testing.T) {
		cleanTables(t, db)
		id := seedArtist(t, db, "Penthouse", mbidA)
		holder, err := db.Pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = holder.Rollback(ctx) }()
		// The lock Create takes before it registers.
		_, err = holder.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('artists.mbid', 0))`)
		require.NoError(t, err)

		done := make(chan error, 1)
		go func() { done <- repo.UpdateMergedMBID(ctx, id, mbidA, mbidB) }()

		testutil.Never(t, func() bool { return len(done) > 0 }, 300*time.Millisecond, 10*time.Millisecond,
			"UpdateMergedMBID did not wait for the registration")
		require.NoError(t, holder.Commit(ctx))
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("UpdateMergedMBID did not finish after the registration ended")
		}
	})

	// @spec components/entity/artist/update-merged-mbid "Registered at the same time"
	t.Run("Registered at the same time", func(t *testing.T) {
		for i := range 15 {
			cleanTables(t, db)
			id := seedArtist(t, db, "Penthouse", mbidA)

			var wg sync.WaitGroup
			var createErr, updateErr error
			wg.Go(func() { _, createErr = repo.Create(ctx, entity.NewArtist("Penthouse", mbidB)) })
			wg.Go(func() { updateErr = repo.UpdateMergedMBID(ctx, id, mbidA, mbidB) })
			wg.Wait()

			require.NoError(t, createErr, "round %d", i)
			if updateErr != nil {
				require.ErrorIs(t, updateErr, apperr.ErrAlreadyExists, "round %d: Create registered first", i)
			}
			assert.Equal(t, 1, countHolders(t, db, mbidB), "round %d", i)
		}
	})

	// @spec components/entity/artist/update-merged-mbid "Unknown artist"
	t.Run("Unknown artist", func(t *testing.T) {
		cleanTables(t, db)

		err := repo.UpdateMergedMBID(ctx, entity.NewID(), mbidA, mbidB)

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	// @spec components/entity/artist/update-merged-mbid "Malformed MBID"
	t.Run("Malformed MBID", func(t *testing.T) {
		cleanTables(t, db)
		id := seedArtist(t, db, "Penthouse", mbidA)

		err := repo.UpdateMergedMBID(ctx, id, mbidA, "too-short")

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assert.Equal(t, mbidA, get(t, id).MBID)
	})
}

func TestArtistRepository_ListRefreshDue_MergedMBID(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	ids := func(t *testing.T, slot int) []string {
		t.Helper()
		got, err := repo.ListRefreshDue(ctx, 30, slot)
		require.NoError(t, err)
		return artistIDs(got)
	}

	// @spec components/entity/artist/list-refresh-due "Merged artist of another slot"
	t.Run("Merged artist of another slot", func(t *testing.T) {
		cleanArtistsAndMerges(t, db)
		merged := registerInSlot(t, repo, 3, mbidA)
		due := registerInSlot(t, repo, 7, mbidC)
		registerInSlot(t, repo, 8, mbidD)
		mergeInCatalog(t, db, mbidA, mbidB)

		assert.Equal(t, []string{merged.ID, due.ID}, ids(t, 7))
	})

	// @spec components/entity/artist/list-refresh-due "Merged artist of the given slot"
	t.Run("Merged artist of the given slot", func(t *testing.T) {
		cleanArtistsAndMerges(t, db)
		merged := registerInSlot(t, repo, 7, mbidA)
		mergeInCatalog(t, db, mbidA, mbidB)

		assert.Equal(t, []string{merged.ID}, ids(t, 7))
	})

	// @spec components/entity/artist/list-refresh-due "Only the listening MBID merged"
	t.Run("Only the listening MBID merged", func(t *testing.T) {
		cleanArtistsAndMerges(t, db)
		artist := registerInSlot(t, repo, 3, mbidA)
		require.NoError(t, repo.UpdateMBID(ctx, artist.ID, mbidB, artist.Name, false, nil))
		mergeInCatalog(t, db, mbidA, mbidB)

		assert.Empty(t, ids(t, 7))
	})
}

func TestArtistRepository_Create_MergedMBID(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	create := func(t *testing.T, artists ...*entity.Artist) []*entity.Artist {
		t.Helper()
		got, err := repo.Create(ctx, artists...)
		require.NoError(t, err)
		require.Len(t, got, len(artists))
		return got
	}

	// @spec components/entity/artist/create "Merged MBID, nothing registered"
	t.Run("Merged MBID, nothing registered", func(t *testing.T) {
		cleanArtistsAndMerges(t, db)
		mergeInCatalog(t, db, mbidA, mbidB)
		given := entity.NewArtist("Penthouse", mbidA)
		// As ArtistUseCase.Create gives it: the listening MBID points at MBID.
		given.ListeningMBID = &given.MBID

		got := create(t, given)

		stored, err := repo.Get(ctx, got[0].ID)
		require.NoError(t, err)
		assert.Equal(t, given.ID, stored.ID)
		assert.Equal(t, mbidB, stored.MBID)
		assert.Equal(t, new(mbidA), stored.ListeningMBID)
		assert.Equal(t, mbidA, given.MBID, "the given artist is not changed")
	})

	t.Run("a namesake chosen under a merged MBID", func(t *testing.T) {
		cleanArtistsAndMerges(t, db)
		mergeInCatalog(t, db, mbidA, mbidB)

		got := create(t, entity.NewArtistFromNamesake(&entity.CatalogArtist{MBID: mbidA, Name: "LiSA"}))

		assert.Equal(t, mbidB, got[0].MBID)
		assert.Nil(t, got[0].ListeningMBID)
	})

	// @spec components/entity/artist/create "Merged MBID, survivor registered"
	t.Run("Merged MBID, survivor registered", func(t *testing.T) {
		cleanArtistsAndMerges(t, db)
		id := seedArtist(t, db, "Penthouse", mbidB)
		mergeInCatalog(t, db, mbidA, mbidB)
		before := countAnnouncements(t, db)

		got := create(t, entity.NewArtist("Penthouse", mbidA))

		assert.Equal(t, id, got[0].ID)
		assert.Zero(t, countHolders(t, db, mbidA))
		assert.Equal(t, before, countAnnouncements(t, db), "nothing is announced")
	})

	// @spec components/entity/artist/create "Merged MBID itself registered"
	t.Run("Merged MBID itself registered", func(t *testing.T) {
		cleanArtistsAndMerges(t, db)
		id := seedArtist(t, db, "Penthouse", mbidA)
		mergeInCatalog(t, db, mbidA, mbidB)
		before := countAnnouncements(t, db)

		// A fan chooses the namesake under the artist's own merged MBID.
		got := create(t, entity.NewArtistFromNamesake(&entity.CatalogArtist{MBID: mbidA, Name: "Penthouse"}))

		assert.Equal(t, id, got[0].ID)
		assert.Equal(t, mbidA, got[0].MBID)
		assert.Zero(t, countHolders(t, db, mbidB))
		assert.Equal(t, before, countAnnouncements(t, db), "nothing is announced")
	})

	// @spec components/entity/artist/create "Only the listening MBID merged"
	t.Run("Only the listening MBID merged", func(t *testing.T) {
		cleanArtistsAndMerges(t, db)
		mergeInCatalog(t, db, mbidA, mbidB)
		given := entity.NewArtist("Penthouse", mbidA)
		given.MBID = mbidC

		got := create(t, given)

		assert.Equal(t, mbidC, got[0].MBID)
		assert.Equal(t, new(mbidA), got[0].ListeningMBID)
	})

	// @spec components/entity/artist/create "Merged MBID and its survivor in one call"
	t.Run("Merged MBID and its survivor in one call", func(t *testing.T) {
		for name, order := range map[string][]string{
			"merged first":   {mbidA, mbidB},
			"survivor first": {mbidB, mbidA},
		} {
			t.Run(name, func(t *testing.T) {
				cleanArtistsAndMerges(t, db)
				mergeInCatalog(t, db, mbidA, mbidB)
				before := countAnnouncements(t, db)

				got := create(t, entity.NewArtist("Penthouse", order[0]), entity.NewArtist("Penthouse", order[1]))

				assert.Equal(t, got[0].ID, got[1].ID)
				assert.Equal(t, mbidB, got[0].MBID)
				assert.Equal(t, 1, countHolders(t, db, mbidB))
				assert.Equal(t, before+1, countAnnouncements(t, db), "announced once")
			})
		}
	})

	// A registered artist is not one of those that two given artists sharing an
	// MBID are reduced to, so it cannot take the new one with it.
	t.Run("a new artist sharing an MBID with a registered given one", func(t *testing.T) {
		cleanArtistsAndMerges(t, db)
		id := seedArtist(t, db, "Penthouse", mbidA)
		registered := entity.NewArtist("Penthouse", mbidA)
		registered.MBID = mbidC

		got := create(t, registered, entity.NewArtist("Other", mbidC))

		assert.Equal(t, id, got[0].ID)
		assert.Equal(t, "Other", got[1].Name)
		assert.Equal(t, mbidC, got[1].MBID)
	})

	// @spec components/entity/artist/create "Artist given with an id"
	t.Run("Artist given with an id", func(t *testing.T) {
		cleanArtistsAndMerges(t, db)
		given := entity.NewArtist("Penthouse", mbidA)
		given.MBIDStatus = entity.MBIDStatusVerified
		given.ActivityEnded = true
		wantID := given.ID

		got := create(t, given)

		assert.Equal(t, wantID, got[0].ID)
		assert.Equal(t, entity.MBIDStatusVerified, got[0].MBIDStatus)
		assert.True(t, got[0].ActivityEnded)
	})

	// @spec components/entity/artist/create "Artist given without an id"
	t.Run("Artist given without an id", func(t *testing.T) {
		cleanArtistsAndMerges(t, db)
		first, second := entity.NewArtist("First", mbidA), entity.NewArtist("Second", mbidB)
		first.ID, second.ID = "", ""

		got := create(t, first, second)

		assert.NotEmpty(t, got[0].ID)
		assert.NotEmpty(t, got[1].ID)
		assert.NotEqual(t, got[0].ID, got[1].ID)
	})
}
