package rdb_test

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
)

// registerArtistAt stores an artist registered at the given moment.
func registerArtistAt(t *testing.T, db *rdb.Database, at time.Time) {
	t.Helper()
	id := entity.FirstIDAt(at)
	_, err := db.Pool.Exec(context.Background(),
		`INSERT INTO artists (id, name, mbid, listening_mbid) VALUES ($1, $2, $2, $2)`, id, id)
	require.NoError(t, err)
}

func TestArtistRepository_CountRegisteredSince(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()
	noon := time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)

	// @spec components/entity/artist "Artist registered"
	t.Run("the id of a registered artist holds its registration time", func(t *testing.T) {
		cleanTables(t, db)
		before := time.Now()

		created, err := repo.Create(ctx, entity.NewArtist("Now", "c1000000-0000-0000-0000-000000000001"))

		require.NoError(t, err)
		assert.GreaterOrEqual(t, created[0].ID, entity.FirstIDAt(before))
		assert.Less(t, created[0].ID, entity.FirstIDAt(time.Now().Add(time.Millisecond)))
		count, err := repo.CountRegisteredSince(ctx, before)
		require.NoError(t, err)
		assert.Equal(t, 1, count)
	})

	// @spec components/entity/artist/count-registered-since "Artists before and after"
	t.Run("counts the artists registered at or after the moment", func(t *testing.T) {
		cleanTables(t, db)
		for _, at := range []time.Time{noon.Add(-time.Minute), noon, noon.Add(30 * time.Minute)} {
			registerArtistAt(t, db, at)
		}

		count, err := repo.CountRegisteredSince(ctx, noon)

		require.NoError(t, err)
		assert.Equal(t, 2, count)
	})

	// @spec components/entity/artist/count-registered-since "Nothing registered"
	t.Run("returns zero when every artist is older", func(t *testing.T) {
		cleanTables(t, db)
		registerArtistAt(t, db, noon.Add(-time.Hour))

		count, err := repo.CountRegisteredSince(ctx, noon)

		require.NoError(t, err)
		assert.Zero(t, count)
	})

	t.Run("counts by the primary key", func(t *testing.T) {
		cleanTables(t, db)
		ids := make([]string, 20000)
		for i := range ids {
			ids[i] = entity.FirstIDAt(noon.Add(-time.Duration(i) * time.Minute))
		}
		_, err := db.Pool.Exec(ctx, `INSERT INTO artists (id, name, mbid, listening_mbid)
			SELECT id, id::text, id::text, id::text FROM unnest($1::uuid[]) AS id`, ids)
		require.NoError(t, err)
		_, err = db.Pool.Exec(ctx, `ANALYZE artists`)
		require.NoError(t, err)

		rows, err := db.Pool.Query(ctx, "EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF, SUMMARY OFF) "+
			rdb.CountArtistsRegisteredSinceQuery, entity.FirstIDAt(noon.Add(-time.Hour)))
		require.NoError(t, err)
		var plan []string
		for rows.Next() {
			var line string
			require.NoError(t, rows.Scan(&line))
			plan = append(plan, line)
		}
		require.NoError(t, rows.Err())

		t.Log("\n" + strings.Join(plan, "\n"))
		assert.Contains(t, strings.Join(plan, "\n"), "using artists_pkey")
		assert.NotContains(t, strings.Join(plan, "\n"), "Seq Scan")
	})
}

// searchedAt records a completed search of the artist at the given moment.
func searchedAt(t *testing.T, db *rdb.Database, artistID string, at time.Time) {
	t.Helper()
	_, err := db.Pool.Exec(context.Background(),
		`INSERT INTO concert_searches (artist_id, search_time, status) VALUES ($1, $2, 'completed')`, artistID, at)
	require.NoError(t, err)
}

func TestConcertSearchRepository_CountSinceAndListByArtists(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewConcertSearchRepository(db)
	ctx := context.Background()
	since := time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC)
	seed := func(t *testing.T, n int) string {
		t.Helper()
		return seedArtist(t, db, fmt.Sprintf("Searched %d", n), fmt.Sprintf("c2000000-0000-0000-0000-%012d", n))
	}

	// @spec components/entity/concert-search/count-since "Searches before and after"
	t.Run("counts the searches at or after the moment, whatever their status", func(t *testing.T) {
		cleanTables(t, db)
		searchedAt(t, db, seed(t, 1), since.AddDate(0, 0, -1))
		searchedAt(t, db, seed(t, 2), since)
		failed := seed(t, 3)
		searchedAt(t, db, failed, since.Add(15*time.Hour))
		require.NoError(t, repo.UpdateStatus(ctx, failed, since.Add(15*time.Hour), entity.ConcertSearchStatusFailed))

		count, err := repo.CountSince(ctx, since)

		require.NoError(t, err)
		assert.Equal(t, 2, count)
	})

	// @spec components/entity/concert-search/count-since "Nothing searched"
	t.Run("returns zero when every search is older", func(t *testing.T) {
		cleanTables(t, db)
		searchedAt(t, db, seed(t, 1), since.Add(-time.Second))

		count, err := repo.CountSince(ctx, since)

		require.NoError(t, err)
		assert.Zero(t, count)
	})

	// @spec components/entity/concert-search/list-by-artists "One Artist never searched"
	t.Run("lists the searches of the artists that have one", func(t *testing.T) {
		cleanTables(t, db)
		first, second, never, other := seed(t, 1), seed(t, 2), seed(t, 3), seed(t, 4)
		searchedAt(t, db, first, since)
		searchedAt(t, db, second, since)
		searchedAt(t, db, other, since)

		got, err := repo.ListByArtists(ctx, []string{first, second, never})

		require.NoError(t, err)
		var ids []string
		for _, s := range got {
			ids = append(ids, s.ArtistID)
			assert.True(t, since.Equal(s.SearchTime))
			assert.Equal(t, entity.ConcertSearchStatusCompleted, s.Status)
			assert.True(t, s.LastFindTime.IsZero())
		}
		assert.ElementsMatch(t, []string{first, second}, ids)
	})

	// @spec components/entity/concert-search/list-by-artists "No Artists"
	t.Run("returns an empty list for no artists", func(t *testing.T) {
		got, err := repo.ListByArtists(ctx, nil)

		require.NoError(t, err)
		assert.Empty(t, got)
	})
}

// followedAt stores a follow made at the given moment.
func followedAt(t *testing.T, db *rdb.Database, userID, artistID string, at time.Time) {
	t.Helper()
	_, err := db.Pool.Exec(context.Background(),
		`INSERT INTO followed_artists (user_id, artist_id, create_time) VALUES ($1, $2, $3)`, userID, artistID, at)
	require.NoError(t, err)
}

func TestFollowRepository_ListAll_OldestFollow(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewFollowRepository(db, testAnnouncer)
	ctx := context.Background()
	third := time.Date(2027, 1, 3, 0, 0, 0, 0, time.UTC)
	fifth := third.AddDate(0, 0, 2)

	// @spec components/entity/follow/list-all "Time of the oldest follow"
	// @spec components/entity/follow/list-all "First follower left"
	artistID := seedArtist(t, db, "Followed twice", "c3000000-0000-0000-0000-000000000001")
	first := seedUser(t, db, "oldest-1@example.com", "ext-oldest-1")
	second := seedUser(t, db, "oldest-2@example.com", "ext-oldest-2")
	followedAt(t, db, second, artistID, fifth)
	followedAt(t, db, first, artistID, third)

	got, err := repo.ListAll(ctx)

	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.True(t, third.Equal(got[0].OldestFollowCreateTime), "got %s", got[0].OldestFollowCreateTime)

	require.NoError(t, repo.Unfollow(ctx, first, artistID))
	got, err = repo.ListAll(ctx)

	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.True(t, fifth.Equal(got[0].OldestFollowCreateTime), "got %s", got[0].OldestFollowCreateTime)
}

// The order of a daily run over what PostgreSQL holds: a never-searched artist
// is due since its oldest present follow, a searched one since its search
// stopped holding it back.
func TestListSearchDue_Order(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	now := time.Date(2027, 1, 20, 9, 0, 0, 0, time.UTC)
	days := func(n int) time.Time { return now.AddDate(0, 0, -n) }
	follows := rdb.NewFollowRepository(db, testAnnouncer)
	searches := rdb.NewConcertSearchRepository(db)
	logger, err := logging.New(logging.WithWriter(io.Discard))
	require.NoError(t, err)
	uc := usecase.NewConcertUseCase(rdb.NewArtistRepository(db, testAnnouncer), nil, nil, nil, rdb.NewOrganizerRepository(db, testAnnouncer),
		searches, nil, nil, nil, nil, nil, nil, nil,
		usecase.SearchFreshness{CacheTTL: 4 * 24 * time.Hour, DiscoveryWindow: 14 * 24 * time.Hour, QuietAfter: 30 * 24 * time.Hour, QuietTTL: 7 * 24 * time.Hour},
		0, 0, func() time.Time { return now }, logger)

	fan := seedUser(t, db, "due-order@example.com", "ext-due-order")
	artist := func(name string, n int, followed time.Time) string {
		id := seedArtist(t, db, name, fmt.Sprintf("c4000000-0000-0000-0000-%012d", n))
		followedAt(t, db, fan, id, followed)
		return id
	}
	// Followed 5 days ago and never searched: due 5 days.
	neverOld := artist("never, old follow", 1, days(5))
	// Followed today and never searched.
	neverNew := artist("never, new follow", 2, days(0))
	// Quiet, searched 9 days ago: due 2 days.
	quiet := artist("quiet", 3, days(90))
	searchedAt(t, db, quiet, days(9))
	// Found 20 days ago and searched 7 days ago, fresh for 4: due 3 days.
	active := artist("active", 4, days(90))
	searchedAt(t, db, active, days(7))
	_, err = db.Pool.Exec(ctx, `UPDATE concert_searches SET last_find_time = $2 WHERE artist_id = $1`, active, days(20))
	require.NoError(t, err)
	// Searched yesterday: not due.
	fresh := artist("fresh", 5, days(90))
	searchedAt(t, db, fresh, days(1))

	followed, err := follows.ListAll(ctx)
	require.NoError(t, err)
	due, err := uc.ListSearchDue(ctx, followed)
	require.NoError(t, err)

	var got []string
	for _, d := range due {
		got = append(got, d.Artist.ID)
	}
	assert.Equal(t, []string{neverOld, active, quiet, neverNew}, got)
}

func TestPushSubscriptionRepository_Create_Limit(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewPushSubscriptionRepository(db, testAnnouncer, 10)
	ctx := context.Background()
	sub := func(userID, name string) *entity.PushSubscription {
		return &entity.PushSubscription{
			UserID: userID, Endpoint: "https://fcm.googleapis.com/fcm/send/" + name, P256dh: "p256dh", Auth: "auth",
		}
	}
	endpoints := func(t *testing.T, userID string) []string {
		t.Helper()
		subs, err := repo.ListByUserIDs(ctx, []string{userID})
		require.NoError(t, err)
		var got []string
		for _, s := range subs {
			got = append(got, s.Endpoint)
		}
		return got
	}
	// fanWithTen is a fan who has 10 subscriptions, old-0 the oldest.
	fanWithTen := func(t *testing.T, n int) string {
		t.Helper()
		userID := seedUser(t, db, fmt.Sprintf("push-limit-%d@example.com", n), fmt.Sprintf("ext-push-limit-%d", n))
		for i := range 10 {
			require.NoError(t, repo.Create(ctx, sub(userID, fmt.Sprintf("%d-old-%d", n, i))))
		}
		return userID
	}

	// @spec components/entity/push-subscription/create "Eleventh browser"
	t.Run("the eleventh replaces the oldest", func(t *testing.T) {
		userID := fanWithTen(t, 0)
		eleventh := sub(userID, "0-eleventh")

		require.NoError(t, repo.Create(ctx, eleventh))

		got := endpoints(t, userID)
		assert.Len(t, got, 10)
		assert.Contains(t, got, eleventh.Endpoint)
		assert.NotContains(t, got, sub(userID, "0-old-0").Endpoint)
		assert.Contains(t, got, sub(userID, "0-old-1").Endpoint)
	})

	t.Run("registering the oldest again removes nothing", func(t *testing.T) {
		userID := fanWithTen(t, 1)
		again := sub(userID, "1-old-0")
		again.Auth = "changed"

		require.NoError(t, repo.Create(ctx, again))

		assert.Len(t, endpoints(t, userID), 10)
	})

	// @spec components/entity/push-subscription/create "Two new browsers at once"
	t.Run("two new browsers at once leave ten with both", func(t *testing.T) {
		for round := range 20 {
			n := round + 2
			userID := fanWithTen(t, n)
			added := []*entity.PushSubscription{sub(userID, fmt.Sprintf("%d-a", n)), sub(userID, fmt.Sprintf("%d-b", n))}
			errs := make([]error, len(added))
			var wg sync.WaitGroup
			for i, s := range added {
				wg.Go(func() { errs[i] = repo.Create(ctx, s) })
			}
			wg.Wait()

			require.NoError(t, errs[0])
			require.NoError(t, errs[1])
			got := endpoints(t, userID)
			require.Len(t, got, 10, "round %d", round)
			assert.Contains(t, got, added[0].Endpoint)
			assert.Contains(t, got, added[1].Endpoint)
		}
	})
}
