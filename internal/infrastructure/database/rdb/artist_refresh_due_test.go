package rdb_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
)

// idInSlot returns an artist id whose slot of 30 is slot: the slot is the
// number of its last two bytes modulo 30.
func idInSlot(slot int) string {
	return fmt.Sprintf("019e7cca-1ad4-7245-9034-00000000%04x", slot)
}

// registerInSlot registers a Verified artist of the slot under the MBID, which
// is its listening MBID too.
func registerInSlot(t *testing.T, repo *rdb.ArtistRepository, slot int, mbid string) *entity.Artist {
	t.Helper()
	artist := entity.NewArtist(fmt.Sprintf("Slot %d", slot), mbid)
	artist.ID = idInSlot(slot)
	artist.MBIDStatus = entity.MBIDStatusVerified
	got, err := repo.Create(context.Background(), artist)
	require.NoError(t, err)
	require.Len(t, got, 1)
	return got[0]
}

// The scenarios of components/usecase/artist/refresh that depend on which
// artists are due run the real ArtistUseCase over the real ArtistRepository;
// the music catalog is faked.
func TestArtistUseCase_RefreshDue_DueArtists(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()
	logger, err := logging.New()
	require.NoError(t, err)

	japan := time.FixedZone("Asia/Tokyo", 9*60*60)
	// 2026-11-10 is 20,767 days after 1970-01-01: slot 7 of 30.
	slot7Day := time.Date(2026, 11, 10, 5, 0, 0, 0, japan)

	// setup empties the database and returns the fake catalog and a run of the
	// daily refresh on the given number of days after slot7Day.
	setup := func(t *testing.T) (*storyMusicBrainz, func(days int) usecase.ArtistRefreshSummary) {
		t.Helper()
		cleanArtistsAndMerges(t, db)
		mb := newStoryMusicBrainz()
		day := slot7Day
		uc := usecase.NewArtistUseCase(repo, nil, nil, nil, mb, mb, nil, nil, 30*time.Second, 1500, func() time.Time { return day }, logger)
		return mb, func(days int) usecase.ArtistRefreshSummary {
			t.Helper()
			day = slot7Day.AddDate(0, 0, days)
			summary, err := uc.RefreshDue(ctx)
			require.NoError(t, err)
			return summary
		}
	}
	register := func(t *testing.T, mb *storyMusicBrainz, slot int, mbid string) *entity.Artist {
		t.Helper()
		artist := registerInSlot(t, repo, slot, mbid)
		mb.names[mbid] = artist.Name
		return artist
	}
	// merge records in the catalog and in its copy that from was merged into
	// into.
	merge := func(t *testing.T, mb *storyMusicBrainz, from, into string) {
		t.Helper()
		mb.names[into] = mb.names[from]
		mb.merged[from] = into
		mergeInCatalog(t, db, from, into)
	}
	mbidOf := func(t *testing.T, artist *entity.Artist) string {
		t.Helper()
		return artistMBID(t, db, artist.ID)
	}

	// @spec components/usecase/artist/refresh "Run picks today's slot"
	t.Run("Run picks today's slot", func(t *testing.T) {
		mb, run := setup(t)
		register(t, mb, 7, mbidA)
		register(t, mb, 8, mbidB)
		register(t, mb, 3, mbidC)
		merge(t, mb, mbidC, mbidD)

		summary := run(0)

		assert.Equal(t, usecase.ArtistRefreshSummary{Slot: 7, Listed: 2, Attempted: 2}, summary)
		assert.Equal(t, map[string]int{mbidA: 1, mbidC: 1}, mb.reads)
	})

	// @spec components/usecase/artist/refresh "Every artist within 30 days"
	t.Run("Every artist within 30 days", func(t *testing.T) {
		mb, run := setup(t)
		var mbids []string
		for slot := range 30 {
			mbid := catalogMBID(slot)
			register(t, mb, slot, mbid)
			mbids = append(mbids, mbid)
		}

		for days := range 30 {
			run(days)
		}

		for _, mbid := range mbids {
			assert.Equal(t, 1, mb.reads[mbid], "%s", mbid)
		}
	})

	// @spec components/usecase/artist/refresh "Merged artist outside the day's slot"
	t.Run("Merged artist outside the day's slot", func(t *testing.T) {
		mb, run := setup(t)
		artist := register(t, mb, 3, mbidA)
		merge(t, mb, mbidA, mbidB)

		run(0)

		assert.Equal(t, mbidB, mbidOf(t, artist))
		// Back in its own slot only.
		assert.Zero(t, run(1).Listed)
	})

	// @spec components/usecase/artist/refresh "Failed artist"
	t.Run("Failed artist", func(t *testing.T) {
		mb, run := setup(t)
		register(t, mb, 7, mbidA)
		mb.unavailable[mbidA] = true
		require.Equal(t, 1, run(0).Failed)
		delete(mb.unavailable, mbidA)

		for days := 1; days < 30; days++ {
			run(days)
		}
		require.Equal(t, 1, mb.reads[mbidA], "not read in the next 29 days")

		run(30)

		assert.Equal(t, 2, mb.reads[mbidA])
	})

	// @spec components/usecase/artist/refresh "Failed artist with a merged MBID"
	t.Run("Failed artist with a merged MBID", func(t *testing.T) {
		mb, run := setup(t)
		artist := register(t, mb, 3, mbidA)
		merge(t, mb, mbidA, mbidB)
		mb.unavailable[mbidA] = true
		require.Equal(t, 1, run(0).Failed)
		require.Equal(t, mbidA, mbidOf(t, artist))
		delete(mb.unavailable, mbidA)

		run(1)

		assert.Equal(t, 2, mb.reads[mbidA])
		assert.Equal(t, mbidB, mbidOf(t, artist))
	})
}
