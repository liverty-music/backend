package rdb_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestArtistRepository_Create(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	// Pre-build reusable inputs so we can reference their generated IDs in want.
	beatles := entity.NewArtist("The Beatles", "b10bbbfc-cf9e-42e0-be17-e2c3e1d2600d")
	bulkA := entity.NewArtist("Artist A", "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaa111")
	bulkB := entity.NewArtist("Artist B", "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbb222")
	bulkC := entity.NewArtist("Artist C", "cccccccc-cccc-cccc-cccc-ccccccccc333")
	presetID := &entity.Artist{ID: "018b2f19-e591-7d12-bf9e-f0e74f1b4900", Name: "Pre-set ID Artist", MBID: "11111111-2222-3333-4444-55555preset1", ListeningMBID: new("11111111-2222-3333-4444-55555preset1")}

	type args struct {
		artists []*entity.Artist
	}

	tests := []struct {
		name    string
		setup   func()
		args    args
		want    []*entity.Artist
		wantErr error
	}{
		{
			name:  "single artist with MBID",
			setup: func() { cleanTables(t, db) },
			args:  args{artists: []*entity.Artist{beatles}},
			want:  []*entity.Artist{beatles},
		},
		{
			name:  "bulk insert multiple artists",
			setup: func() { cleanTables(t, db) },
			args:  args{artists: []*entity.Artist{bulkA, bulkB, bulkC}},
			want:  []*entity.Artist{bulkA, bulkB, bulkC},
		},
		// @spec components/entity/artist/create "Empty input"
		{
			name:  "empty slice returns empty",
			setup: func() { cleanTables(t, db) },
			args:  args{artists: nil},
			want:  []*entity.Artist{},
		},
		{
			name:  "preserves pre-set ID",
			setup: func() { cleanTables(t, db) },
			args:  args{artists: []*entity.Artist{presetID}},
			want:  []*entity.Artist{presetID},
		},
		{
			name: "duplicate MBID returns original artist",
			setup: func() {
				cleanTables(t, db)
				_, err := repo.Create(ctx, entity.NewArtist("Original Name", "eeeeeeee-eeee-eeee-eeee-eeeeeeeed001"))
				require.NoError(t, err)
			},
			args: args{artists: []*entity.Artist{entity.NewArtist("Different Name", "eeeeeeee-eeee-eeee-eeee-eeeeeeeed001")}},
			want: []*entity.Artist{{Name: "Original Name", MBID: "eeeeeeee-eeee-eeee-eeee-eeeeeeeed001", ListeningMBID: new("eeeeeeee-eeee-eeee-eeee-eeeeeeeed001")}},
		},
		// @spec components/entity/artist/create "Mixed input keeps order"
		{
			name: "known artist followed by a new artist keeps input order",
			setup: func() {
				cleanTables(t, db)
				_, err := repo.Create(ctx, entity.NewArtist("Known Name", "eeeeeeee-eeee-eeee-eeee-eeeeeeeed003"))
				require.NoError(t, err)
			},
			args: args{artists: []*entity.Artist{
				entity.NewArtist("Known Again", "eeeeeeee-eeee-eeee-eeee-eeeeeeeed003"),
				entity.NewArtist("New Name", "eeeeeeee-eeee-eeee-eeee-eeeeeeeed004"),
			}},
			want: []*entity.Artist{
				{Name: "Known Name", MBID: "eeeeeeee-eeee-eeee-eeee-eeeeeeeed003", ListeningMBID: new("eeeeeeee-eeee-eeee-eeee-eeeeeeeed003")},
				{Name: "New Name", MBID: "eeeeeeee-eeee-eeee-eeee-eeeeeeeed004", ListeningMBID: new("eeeeeeee-eeee-eeee-eeee-eeeeeeeed004")},
			},
		},
		{
			name:  "same MBID twice in one call registers the first and returns it for both",
			setup: func() { cleanTables(t, db) },
			args: args{artists: []*entity.Artist{
				entity.NewArtist("First Name", "eeeeeeee-eeee-eeee-eeee-eeeeeeeed002"),
				entity.NewArtist("Second Name", "eeeeeeee-eeee-eeee-eeee-eeeeeeeed002"),
			}},
			want: []*entity.Artist{
				{Name: "First Name", MBID: "eeeeeeee-eeee-eeee-eeee-eeeeeeeed002", ListeningMBID: new("eeeeeeee-eeee-eeee-eeee-eeeeeeeed002")},
				{Name: "First Name", MBID: "eeeeeeee-eeee-eeee-eeee-eeeeeeeed002", ListeningMBID: new("eeeeeeee-eeee-eeee-eeee-eeeeeeeed002")},
			},
		},
		{
			name:    "empty MBID returns error",
			setup:   func() { cleanTables(t, db) },
			args:    args{artists: []*entity.Artist{entity.NewArtist("Test", "")}},
			wantErr: apperr.ErrInvalidArgument,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.setup != nil {
				tt.setup()
			}

			got, err := repo.Create(ctx, tt.args.artists...)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}

			require.NoError(t, err)
			require.Len(t, got, len(tt.want))
			for i, w := range tt.want {
				if w.ID != "" {
					assert.Equal(t, w.ID, got[i].ID)
				} else {
					assert.NotEmpty(t, got[i].ID)
				}
				assert.Equal(t, w.Name, got[i].Name)
				assert.Equal(t, w.MBID, got[i].MBID)
			}
		})
	}
}

func TestArtistRepository_ListByMBIDs(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	tests := []struct {
		name    string
		setup   func()
		mbids   []string
		want    []*entity.Artist
		wantErr error
	}{
		{
			name: "returns matching artists in input order",
			setup: func() {
				cleanTables(t, db)
				_, err := repo.Create(ctx,
					entity.NewArtist("Artist A", "11111111-1111-1111-1111-11111111a001"),
					entity.NewArtist("Artist B", "22222222-2222-2222-2222-22222222b002"),
					entity.NewArtist("Artist C", "33333333-3333-3333-3333-33333333c003"),
				)
				require.NoError(t, err)
			},
			mbids: []string{"33333333-3333-3333-3333-33333333c003", "11111111-1111-1111-1111-11111111a001"},
			want: []*entity.Artist{
				{Name: "Artist C", MBID: "33333333-3333-3333-3333-33333333c003", ListeningMBID: new("33333333-3333-3333-3333-33333333c003")},
				{Name: "Artist A", MBID: "11111111-1111-1111-1111-11111111a001", ListeningMBID: new("11111111-1111-1111-1111-11111111a001")},
			},
		},
		// @spec components/entity/artist/list-by-mbids "Some MBIDs are known"
		{
			name: "known MBIDs are returned in input order and unknown ones skipped",
			setup: func() {
				cleanTables(t, db)
				_, err := repo.Create(ctx,
					entity.NewArtist("Artist C", "33333333-3333-3333-3333-33333333c003"),
					entity.NewArtist("Artist A", "11111111-1111-1111-1111-11111111a001"),
				)
				require.NoError(t, err)
			},
			mbids: []string{
				"11111111-1111-1111-1111-11111111a001",
				"22222222-2222-2222-2222-22222222b002",
				"33333333-3333-3333-3333-33333333c003",
			},
			want: []*entity.Artist{
				{Name: "Artist A", MBID: "11111111-1111-1111-1111-11111111a001", ListeningMBID: new("11111111-1111-1111-1111-11111111a001")},
				{Name: "Artist C", MBID: "33333333-3333-3333-3333-33333333c003", ListeningMBID: new("33333333-3333-3333-3333-33333333c003")},
			},
		},
		{
			name: "unknown MBIDs are silently skipped",
			setup: func() {
				cleanTables(t, db)
				_, err := repo.Create(ctx, entity.NewArtist("Known", "44444444-4444-4444-4444-444444known1"))
				require.NoError(t, err)
			},
			mbids: []string{"44444444-4444-4444-4444-444444known1", "55555555-5555-5555-5555-5555unknown1"},
			want: []*entity.Artist{
				{Name: "Known", MBID: "44444444-4444-4444-4444-444444known1", ListeningMBID: new("44444444-4444-4444-4444-444444known1")},
			},
		},
		// @spec components/entity/artist/list-by-mbids "Empty input"
		{
			name:  "empty input returns empty slice",
			setup: func() { cleanTables(t, db) },
			mbids: nil,
			want:  []*entity.Artist{},
		},
		// @spec components/entity/artist/list-by-mbids "No MBID is known"
		{
			name: "all MBIDs unknown returns empty slice",
			setup: func() {
				cleanTables(t, db)
			},
			mbids: []string{"66666666-6666-6666-6666-666nonexist1"},
			want:  []*entity.Artist{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.setup != nil {
				tt.setup()
			}

			got, err := repo.ListByMBIDs(ctx, tt.mbids)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}

			require.NoError(t, err)
			require.Len(t, got, len(tt.want))
			for i, w := range tt.want {
				assert.NotEmpty(t, got[i].ID)
				assert.Equal(t, w.Name, got[i].Name)
				assert.Equal(t, w.MBID, got[i].MBID)
			}
		})
	}
}

func TestArtistRepository_UpdateFanart(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	t.Run("stores and retrieves fanart data", func(t *testing.T) {
		// @spec components/entity/artist/update-fanart "Images given"
		cleanTables(t, db)
		created, err := repo.Create(ctx, entity.NewArtist("Fanart Artist", "fa000000-0000-0000-0000-00000000dd01"))
		require.NoError(t, err)
		artistID := created[0].ID

		fanart := &entity.Fanart{
			ArtistThumb: []entity.FanartImage{
				{ID: "100", URL: "https://assets.fanart.tv/thumb.jpg", Likes: 5, Lang: "en"},
			},
			ArtistBackground: []entity.FanartImage{
				{ID: "200", URL: "https://assets.fanart.tv/background.jpg", Likes: 10, Lang: "ja"},
			},
		}
		syncTime := time.Date(2026, 3, 16, 10, 0, 0, 0, time.UTC)

		err = repo.UpdateFanart(ctx, artistID, artistMBID(t, db, artistID), fanart, syncTime)
		require.NoError(t, err)

		got, err := repo.Get(ctx, artistID)
		require.NoError(t, err)
		require.NotNil(t, got.Fanart)
		assert.Len(t, got.Fanart.ArtistThumb, 1)
		assert.Equal(t, "https://assets.fanart.tv/thumb.jpg", got.Fanart.ArtistThumb[0].URL)
		assert.Equal(t, 5, got.Fanart.ArtistThumb[0].Likes)
		assert.Len(t, got.Fanart.ArtistBackground, 1)
		assert.Equal(t, "https://assets.fanart.tv/background.jpg", got.Fanart.ArtistBackground[0].URL)
		require.NotNil(t, got.FanartSyncTime)
		assert.True(t, syncTime.Equal(*got.FanartSyncTime))
	})

	t.Run("stores nil fanart with sync time", func(t *testing.T) {
		// @spec components/entity/artist/update-fanart "No images given"
		cleanTables(t, db)
		created, err := repo.Create(ctx, entity.NewArtist("No Fanart", "fa000000-0000-0000-0000-00000000dd02"))
		require.NoError(t, err)
		artistID := created[0].ID

		syncTime := time.Date(2026, 3, 16, 12, 0, 0, 0, time.UTC)
		err = repo.UpdateFanart(ctx, artistID, artistMBID(t, db, artistID), nil, syncTime)
		require.NoError(t, err)

		got, err := repo.Get(ctx, artistID)
		require.NoError(t, err)
		assert.Nil(t, got.Fanart)
		require.NotNil(t, got.FanartSyncTime)
		assert.True(t, syncTime.Equal(*got.FanartSyncTime))
	})

	t.Run("returns NotFound for unknown ID", func(t *testing.T) {
		// @spec components/entity/artist/update-fanart "Unknown artist"
		cleanTables(t, db)
		err := repo.UpdateFanart(ctx, "00000000-0000-0000-0000-000000000000", "00000000-0000-0000-0000-000000000000", nil, time.Now())
		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestArtistRepository_ListStaleOrMissingFanart(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()
	const age = 7 * 24 * time.Hour
	daysAgo := func(n int) time.Time { return time.Now().Add(-time.Duration(n) * 24 * time.Hour) }
	fanart := &entity.Fanart{
		ArtistThumb: []entity.FanartImage{
			{ID: "1", URL: "https://example.com/thumb.jpg", Likes: 1, Lang: "en"},
		},
	}

	// @spec components/entity/artist/list-stale-or-missing-fanart "Never-checked and stale artists"
	t.Run("Never-checked and stale artists", func(t *testing.T) {
		cleanTables(t, db)
		userID := seedUser(t, db, "Fan", "fan-fanart-stale@example.com", "ext-fan-fanart-stale")
		staleID := seedArtist(t, db, "Stale", "50000000-0000-0000-0000-00000000aa01")
		neverID := seedArtist(t, db, "Never", "50000000-0000-0000-0000-00000000aa02")
		followArtist(t, db, userID, staleID)
		require.NoError(t, repo.UpdateFanart(ctx, staleID, artistMBID(t, db, staleID), fanart, daysAgo(8)))

		got, err := repo.ListStaleOrMissingFanart(ctx, time.Now(), age, 10)

		require.NoError(t, err)
		assert.Equal(t, []string{"Never", "Stale"}, artistNames(got))
		assert.Equal(t, neverID, got[0].ID)
		assert.Nil(t, got[0].FanartSyncTime)
		require.NotNil(t, got[1].FanartSyncTime)
	})

	// @spec components/entity/artist/list-stale-or-missing-fanart "Never-checked artist nobody follows"
	t.Run("Never-checked artist nobody follows", func(t *testing.T) {
		cleanTables(t, db)
		artistID := seedArtist(t, db, "Unfollowed Never", "50000000-0000-0000-0000-00000000bb01")

		got, err := repo.ListStaleOrMissingFanart(ctx, time.Now(), age, 10)

		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, artistID, got[0].ID)
	})

	// @spec components/entity/artist/list-stale-or-missing-fanart "Stale artist nobody follows"
	t.Run("Stale artist nobody follows", func(t *testing.T) {
		cleanTables(t, db)
		artistID := seedArtist(t, db, "Unfollowed Stale", "50000000-0000-0000-0000-00000000cc01")
		require.NoError(t, repo.UpdateFanart(ctx, artistID, artistMBID(t, db, artistID), fanart, daysAgo(30)))

		got, err := repo.ListStaleOrMissingFanart(ctx, time.Now(), age, 10)

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	// @spec components/entity/artist/list-stale-or-missing-fanart "Artist followed by several fans"
	t.Run("Artist followed by several fans", func(t *testing.T) {
		cleanTables(t, db)
		artistID := seedArtist(t, db, "Popular", "50000000-0000-0000-0000-00000000dd01")
		for i := range 3 {
			userID := seedUser(t, db, fmt.Sprintf("Fan %d", i), fmt.Sprintf("fan-fanart-%d@example.com", i), fmt.Sprintf("ext-fan-fanart-%d", i))
			followArtist(t, db, userID, artistID)
		}
		require.NoError(t, repo.UpdateFanart(ctx, artistID, artistMBID(t, db, artistID), fanart, daysAgo(8)))

		got, err := repo.ListStaleOrMissingFanart(ctx, time.Now(), age, 10)

		require.NoError(t, err)
		assert.Equal(t, []string{"Popular"}, artistNames(got))
	})

	// @spec components/entity/artist/list-stale-or-missing-fanart "Recently checked artist without images"
	t.Run("Recently checked artist without images", func(t *testing.T) {
		cleanTables(t, db)
		userID := seedUser(t, db, "Fan", "fan-fanart-recent@example.com", "ext-fan-fanart-recent")
		artistID := seedArtist(t, db, "No Images", "50000000-0000-0000-0000-00000000ee01")
		followArtist(t, db, userID, artistID)
		require.NoError(t, repo.UpdateFanart(ctx, artistID, artistMBID(t, db, artistID), nil, daysAgo(2)))

		got, err := repo.ListStaleOrMissingFanart(ctx, time.Now(), age, 10)

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	// @spec components/entity/artist/list-stale-or-missing-fanart "More due artists than the limit"
	t.Run("More due artists than the limit", func(t *testing.T) {
		cleanTables(t, db)
		artists := make([]*entity.Artist, 600)
		for i := range artists {
			artists[i] = entity.NewArtist(fmt.Sprintf("Due %03d", i), fmt.Sprintf("50000000-0000-0000-0000-000000000%03d", i))
		}
		_, err := repo.Create(ctx, artists...)
		require.NoError(t, err)

		got, err := repo.ListStaleOrMissingFanart(ctx, time.Now(), age, 500)

		require.NoError(t, err)
		assert.Len(t, got, 500)
	})

	// @spec components/entity/artist/list-stale-or-missing-fanart "Nothing due"
	t.Run("Nothing due", func(t *testing.T) {
		cleanTables(t, db)
		userID := seedUser(t, db, "Fan", "fan-fanart-none@example.com", "ext-fan-fanart-none")
		followedID := seedArtist(t, db, "Fresh Followed", "50000000-0000-0000-0000-00000000ff01")
		unfollowedID := seedArtist(t, db, "Old Unfollowed", "50000000-0000-0000-0000-00000000ff02")
		followArtist(t, db, userID, followedID)
		require.NoError(t, repo.UpdateFanart(ctx, followedID, artistMBID(t, db, followedID), fanart, time.Now()))
		require.NoError(t, repo.UpdateFanart(ctx, unfollowedID, artistMBID(t, db, unfollowedID), fanart, daysAgo(30)))

		got, err := repo.ListStaleOrMissingFanart(ctx, time.Now(), age, 10)

		require.NoError(t, err)
		assert.Empty(t, got)
	})
}

func TestArtistRepository_UpdateName(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	// @spec components/entity/artist/update-name "Known artist"
	t.Run("Known artist", func(t *testing.T) {
		cleanTables(t, db)
		const mbid = "77777777-7777-7777-7777-00000000ee01"
		artistID := seedArtist(t, db, "Old Name", mbid)

		stored, err := repo.UpdateName(ctx, artistID, mbid, "New Name")

		require.NoError(t, err)
		assert.True(t, stored)
		got, err := repo.Get(ctx, artistID)
		require.NoError(t, err)
		assert.Equal(t, "New Name", got.Name)
	})

	// @spec components/entity/artist/update-name "Name of a replaced MBID"
	t.Run("Name of a replaced MBID", func(t *testing.T) {
		cleanTables(t, db)
		const mbidA, mbidB = "77777777-7777-7777-7777-00000000ee02", "77777777-7777-7777-7777-00000000ee03"
		artistID := seedArtist(t, db, "Namesake", mbidA)
		require.NoError(t, repo.UpdateMBID(ctx, artistID, mbidB, "Right Name", false, nil))

		stored, err := repo.UpdateName(ctx, artistID, mbidA, "Namesake")

		require.NoError(t, err)
		assert.False(t, stored)
		got, err := repo.Get(ctx, artistID)
		require.NoError(t, err)
		assert.Equal(t, "Right Name", got.Name)
	})

	// @spec components/entity/artist/update-name "Unknown artist"
	t.Run("Unknown artist", func(t *testing.T) {
		cleanTables(t, db)

		_, err := repo.UpdateName(ctx, entity.NewID(), "77777777-7777-7777-7777-00000000ee04", "Anything")

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestArtistRepository_Get(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	type args struct {
		id string
	}

	tests := []struct {
		name    string
		setup   func() string // returns artistID
		args    args
		wantErr error
	}{
		{
			name: "returns existing artist",
			setup: func() string {
				cleanTables(t, db)
				created, err := repo.Create(ctx, entity.NewArtist("Get Test Artist", "aa000000-0000-0000-0000-000000get001"))
				require.NoError(t, err)
				return created[0].ID
			},
			wantErr: nil,
		},
		{
			name: "returns NotFound for non-existent ID",
			setup: func() string {
				cleanTables(t, db)
				return "00000000-0000-0000-0000-000000000000"
			},
			wantErr: apperr.ErrNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			artistID := tt.setup()
			tt.args = args{id: artistID}

			got, err := repo.Get(ctx, tt.args.id)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, artistID, got.ID)
			assert.Equal(t, "Get Test Artist", got.Name)
		})
	}
}

func TestArtistRepository_GetByMBID(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	const knownMBID = "bb000000-0000-0000-0000-0000getmbid1"

	type args struct {
		mbid string
	}

	tests := []struct {
		name    string
		setup   func()
		args    args
		wantErr error
	}{
		{
			name: "returns artist by known MBID",
			setup: func() {
				cleanTables(t, db)
				_, err := repo.Create(ctx, entity.NewArtist("MBID Test Artist", knownMBID))
				require.NoError(t, err)
			},
			args:    args{mbid: knownMBID},
			wantErr: nil,
		},
		{
			name: "returns NotFound for unknown MBID",
			setup: func() {
				cleanTables(t, db)
			},
			args:    args{mbid: "00000000-0000-0000-0000-000000000000"},
			wantErr: apperr.ErrNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setup()

			got, err := repo.GetByMBID(ctx, tt.args.mbid)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, knownMBID, got.MBID)
			assert.Equal(t, "MBID Test Artist", got.Name)
		})
	}
}

func TestArtistRepository_List(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	tests := []struct {
		name      string
		setup     func()
		wantLen   int
		wantEmpty bool
		wantErr   error
	}{
		{
			name: "empty database returns empty slice",
			setup: func() {
				cleanTables(t, db)
			},
			wantEmpty: true,
		},
		{
			name: "returns all artists",
			setup: func() {
				cleanTables(t, db)
				_, err := repo.Create(ctx,
					entity.NewArtist("List Artist A", "cc000000-0000-0000-0000-00000list001"),
					entity.NewArtist("List Artist B", "cc000000-0000-0000-0000-00000list002"),
					entity.NewArtist("List Artist C", "cc000000-0000-0000-0000-00000list003"),
				)
				require.NoError(t, err)
			},
			wantLen: 3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setup()

			got, err := repo.List(ctx)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}

			require.NoError(t, err)
			if tt.wantEmpty {
				assert.Empty(t, got)
			} else {
				assert.Len(t, got, tt.wantLen)
			}
		})
	}
}

func TestArtistRepository_CreateOfficialSite(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	type args struct {
		site *entity.OfficialSite
	}

	tests := []struct {
		name    string
		setup   func() string // returns artistID
		args    args
		wantErr error
	}{
		{
			// @spec components/entity/artist/create-official-site "First site for an artist"
			name: "creates site for existing artist",
			setup: func() string {
				cleanTables(t, db)
				created, err := repo.Create(ctx, entity.NewArtist("Site Artist", "dd000000-0000-0000-0000-00000site001"))
				require.NoError(t, err)
				return created[0].ID
			},
			wantErr: nil,
		},
		{
			// @spec components/entity/artist/create-official-site "Artist already has a site"
			name: "returns AlreadyExists when creating second site for same artist",
			setup: func() string {
				cleanTables(t, db)
				created, err := repo.Create(ctx, entity.NewArtist("Site Artist Dup", "dd000000-0000-0000-0000-00000site002"))
				require.NoError(t, err)
				artistID := created[0].ID
				err = repo.CreateOfficialSite(ctx, entity.NewOfficialSite(artistID, "https://first.example.com", entity.OfficialSiteDecidedByCatalog))
				require.NoError(t, err)
				return artistID
			},
			wantErr: apperr.ErrAlreadyExists,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			artistID := tt.setup()
			tt.args = args{site: entity.NewOfficialSite(artistID, "https://example.com", entity.OfficialSiteDecidedByCatalog)}

			err := repo.CreateOfficialSite(ctx, tt.args.site)

			got, getErr := repo.GetOfficialSite(ctx, artistID)
			require.NoError(t, getErr)
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				assert.Equal(t, "https://first.example.com", got.URL, "the existing site is kept")
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.args.site, got)
		})
	}

	t.Run("unknown artist", func(t *testing.T) {
		// @spec components/entity/artist/create-official-site "Unknown artist"
		artistID := entity.NewID()

		err := repo.CreateOfficialSite(ctx, entity.NewOfficialSite(artistID, "https://example.com", entity.OfficialSiteDecidedByCatalog))

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		_, err = repo.GetOfficialSite(ctx, artistID)
		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("site without an id", func(t *testing.T) {
		// @spec components/entity/artist/create-official-site "Site without an id"
		cleanTables(t, db)
		artistID := seedArtist(t, db, "Site Artist", "dd000000-0000-0000-0000-00000site003")
		site := entity.NewOfficialSite(artistID, "https://example.com", entity.OfficialSiteDecidedByCatalog)
		site.ID = ""

		err := repo.CreateOfficialSite(ctx, site)

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		_, err = repo.GetOfficialSite(ctx, artistID)
		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestArtistRepository_GetOfficialSite(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	type args struct {
		artistID string
	}

	tests := []struct {
		name    string
		setup   func() string // returns artistID
		args    args
		wantURL string
		wantErr error
	}{
		{
			name: "returns site after creating one",
			setup: func() string {
				cleanTables(t, db)
				created, err := repo.Create(ctx, entity.NewArtist("Get Site Artist", "ee000000-0000-0000-0000-0000getsite1"))
				require.NoError(t, err)
				artistID := created[0].ID
				err = repo.CreateOfficialSite(ctx, entity.NewOfficialSite(artistID, "https://getsite.example.com", entity.OfficialSiteDecidedByCatalog))
				require.NoError(t, err)
				return artistID
			},
			wantURL: "https://getsite.example.com",
			wantErr: nil,
		},
		{
			name: "returns NotFound when artist has no official site",
			setup: func() string {
				cleanTables(t, db)
				created, err := repo.Create(ctx, entity.NewArtist("No Site Artist", "ee000000-0000-0000-0000-0000getsite2"))
				require.NoError(t, err)
				return created[0].ID
			},
			wantErr: apperr.ErrNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			artistID := tt.setup()
			tt.args = args{artistID: artistID}

			got, err := repo.GetOfficialSite(ctx, tt.args.artistID)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, artistID, got.ArtistID)
			assert.Equal(t, tt.wantURL, got.URL)
			assert.NotEmpty(t, got.ID)
		})
	}
}

func TestArtistRepository_UpdateActivityEnded(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	// @spec components/entity/artist/update-activity-ended "Activity ended"
	t.Run("Activity ended", func(t *testing.T) {
		cleanTables(t, db)
		artistID := seedArtist(t, db, "SMAP", "60000000-0000-0000-0000-00000000aa01")

		err := repo.UpdateActivityEnded(ctx, artistID, artistMBID(t, db, artistID), true)

		require.NoError(t, err)
		got, err := repo.Get(ctx, artistID)
		require.NoError(t, err)
		assert.True(t, got.ActivityEnded)
	})

	// @spec components/entity/artist/update-activity-ended "Activity resumed in the catalog"
	t.Run("Activity resumed in the catalog", func(t *testing.T) {
		cleanTables(t, db)
		artistID := seedArtist(t, db, "ELLEGARDEN", "60000000-0000-0000-0000-00000000aa02")
		require.NoError(t, repo.UpdateActivityEnded(ctx, artistID, artistMBID(t, db, artistID), true))

		err := repo.UpdateActivityEnded(ctx, artistID, artistMBID(t, db, artistID), false)

		require.NoError(t, err)
		got, err := repo.Get(ctx, artistID)
		require.NoError(t, err)
		assert.False(t, got.ActivityEnded)
	})

	// @spec components/entity/artist/update-activity-ended "Same value"
	t.Run("Same value", func(t *testing.T) {
		cleanTables(t, db)
		artistID := seedArtist(t, db, "BiSH", "60000000-0000-0000-0000-00000000aa03")
		require.NoError(t, repo.UpdateActivityEnded(ctx, artistID, artistMBID(t, db, artistID), true))
		before, err := repo.Get(ctx, artistID)
		require.NoError(t, err)

		err = repo.UpdateActivityEnded(ctx, artistID, artistMBID(t, db, artistID), true)

		require.NoError(t, err)
		after, err := repo.Get(ctx, artistID)
		require.NoError(t, err)
		assert.Equal(t, before, after)
	})

	// @spec components/entity/artist/update-activity-ended "Status of a replaced MBID"
	t.Run("Status of a replaced MBID", func(t *testing.T) {
		cleanTables(t, db)
		const mbidA, mbidB = "60000000-0000-0000-0000-00000000aa04", "60000000-0000-0000-0000-00000000aa05"
		artistID := seedArtist(t, db, "Penthouse", mbidA)
		require.NoError(t, repo.UpdateMBID(ctx, artistID, mbidB, "Penthouse", false, nil))

		err := repo.UpdateActivityEnded(ctx, artistID, mbidA, true)

		require.NoError(t, err)
		got, err := repo.Get(ctx, artistID)
		require.NoError(t, err)
		assert.False(t, got.ActivityEnded)
	})

	// @spec components/entity/artist/update-activity-ended "Unknown artist"
	t.Run("Unknown artist", func(t *testing.T) {
		cleanTables(t, db)

		err := repo.UpdateActivityEnded(ctx, entity.NewID(), "60000000-0000-0000-0000-00000000aa09", true)

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestArtistRepository_ListRefreshDue(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()
	const slots = 30

	seedArtists := func(t *testing.T, n int) []string {
		t.Helper()
		artists := make([]*entity.Artist, n)
		for i := range artists {
			artists[i] = entity.NewArtist(fmt.Sprintf("Refresh %04d", i), fmt.Sprintf("61000000-0000-0000-0000-00000000%04d", i))
		}
		created, err := repo.Create(ctx, artists...)
		require.NoError(t, err)
		ids := make([]string, len(created))
		for i, a := range created {
			ids[i] = a.ID
		}
		return ids
	}
	idsOf := func(artists []*entity.Artist) []string {
		ids := make([]string, len(artists))
		for i, a := range artists {
			ids[i] = a.ID
		}
		return ids
	}

	// @spec components/entity/artist/list-refresh-due "Same slot on every call"
	t.Run("Same slot on every call", func(t *testing.T) {
		cleanTables(t, db)
		seedArtists(t, 300)

		first, err := repo.ListRefreshDue(ctx, slots, 7)
		require.NoError(t, err)
		second, err := repo.ListRefreshDue(ctx, slots, 7)
		require.NoError(t, err)

		assert.NotEmpty(t, first)
		assert.Equal(t, idsOf(first), idsOf(second))
	})

	// @spec components/entity/artist/list-refresh-due "Every artist in one slot"
	t.Run("Every artist in one slot", func(t *testing.T) {
		cleanTables(t, db)
		seeded := seedArtists(t, 300)
		userID := seedUser(t, db, "Fan", "fan-refresh-due@example.com", "ext-fan-refresh-due")
		followArtist(t, db, userID, seeded[0])

		var listed []string
		for slot := range slots {
			got, err := repo.ListRefreshDue(ctx, slots, slot)
			require.NoError(t, err)
			listed = append(listed, idsOf(got)...)
		}

		assert.ElementsMatch(t, seeded, listed)
	})

	// @spec components/entity/artist/list-refresh-due "Spread over the slots"
	t.Run("Spread over the slots", func(t *testing.T) {
		cleanTables(t, db)
		seedArtists(t, 3000)

		for slot := range slots {
			got, err := repo.ListRefreshDue(ctx, slots, slot)
			require.NoError(t, err)
			assert.GreaterOrEqual(t, len(got), 50, "slot %d", slot)
			assert.LessOrEqual(t, len(got), 150, "slot %d", slot)
		}
	})

	// @spec components/entity/artist/list-refresh-due "Empty slot"
	t.Run("Empty slot", func(t *testing.T) {
		cleanTables(t, db)
		artistID := seedArtist(t, db, "Only", "61000000-0000-0000-0000-00000000ff01")
		occupied := -1
		for slot := range slots {
			got, err := repo.ListRefreshDue(ctx, slots, slot)
			require.NoError(t, err)
			if len(got) > 0 {
				require.Equal(t, []string{artistID}, idsOf(got))
				occupied = slot
			}
		}
		require.NotEqual(t, -1, occupied)

		got, err := repo.ListRefreshDue(ctx, slots, (occupied+1)%slots)

		require.NoError(t, err)
		assert.Empty(t, got)
	})
}

// TestArtistRepository_FanartDueParity checks that the due-artist query of
// ListStaleOrMissingFanart selects exactly the followed or never-synced artists
// Artist.FanartDueAt accepts, for a sync just before, at and after the age, and
// for a stored sync time one nanosecond each side of the threshold.
func TestArtistRepository_FanartDueParity(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	threshold := now.Add(-entity.FanartStaleAge)
	fanart := &entity.Fanart{ArtistThumb: []entity.FanartImage{{ID: "1", URL: "https://example.com/t.jpg", Likes: 1, Lang: "en"}}}

	syncs := map[string]*time.Time{
		"never":        nil,
		"just before":  new(threshold.Add(-time.Nanosecond)),
		"at threshold": new(threshold),
		"just after":   new(threshold.Add(time.Nanosecond)),
		"recently":     new(now),
	}
	// The query also needs a follower for an artist that was synced before;
	// a never-synced artist is due whether or not anyone follows it.
	for name, sync := range syncs {
		for _, followed := range []bool{false, true} {
			cleanTables(t, db)
			artistID := seedArtist(t, db, name, fmt.Sprintf("60000000-0000-0000-0000-%012d", len(name)*2+map[bool]int{false: 0, true: 1}[followed]))
			if followed {
				userID := seedUser(t, db, "Fan", "fan-parity@example.com", "ext-fan-parity")
				followArtist(t, db, userID, artistID)
			}
			if sync != nil {
				require.NoError(t, repo.UpdateFanart(ctx, artistID, artistMBID(t, db, artistID), fanart, *sync))
			}

			got, err := repo.ListStaleOrMissingFanart(ctx, now, entity.FanartStaleAge, 10)
			require.NoError(t, err)

			stored, err := repo.Get(ctx, artistID)
			require.NoError(t, err)
			wantDue := stored.FanartDueAt(now) && (sync == nil || followed)
			gotDue := len(got) == 1 && got[0].ID == artistID
			assert.Equal(t, wantDue, gotDue, "fanart due for a sync %q, followed %v", name, followed)
		}
	}
}
