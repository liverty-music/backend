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

func TestFollowRepository_ListByUser(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	followRepo := rdb.NewFollowRepository(db, testAnnouncer)
	artistRepo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	tests := []struct {
		name    string
		setup   func() string // returns userID
		want    []*entity.FollowedArtist
		wantErr error
	}{
		{
			name: "includes fanart when artist has fanart data",
			setup: func() string {
				cleanTables(t, db)
				created, err := artistRepo.Create(ctx, entity.NewArtist("Fanart Artist", "f1000000-0000-0000-0000-00000000fa01"))
				require.NoError(t, err)
				artistID := created[0].ID

				userID := seedUser(t, db, "Test User 1", "fanart-test-1@example.com", "ext-fanart-01")

				fanart := &entity.Fanart{
					ArtistThumb: []entity.FanartImage{
						{ID: "100", URL: "https://assets.fanart.tv/thumb.jpg", Likes: 5, Lang: "en"},
					},
					ArtistBackground: []entity.FanartImage{
						{ID: "200", URL: "https://assets.fanart.tv/background.jpg", Likes: 10, Lang: "ja"},
					},
				}
				err = artistRepo.UpdateFanart(ctx, artistID, artistMBID(t, db, artistID), fanart, time.Date(2026, 3, 16, 10, 0, 0, 0, time.UTC))
				require.NoError(t, err)

				err = followRepo.Follow(ctx, userID, artistID)
				require.NoError(t, err)
				err = followRepo.SetHype(ctx, userID, artistID, entity.HypeAway)
				require.NoError(t, err)

				return userID
			},
			want: []*entity.FollowedArtist{
				{
					Artist: &entity.Artist{
						Name:       "Fanart Artist",
						MBID:       "f1000000-0000-0000-0000-00000000fa01",
						MBIDStatus: entity.MBIDStatusUnverified,
						Fanart: &entity.Fanart{
							ArtistThumb: []entity.FanartImage{
								{ID: "100", URL: "https://assets.fanart.tv/thumb.jpg", Likes: 5, Lang: "en"},
							},
							ArtistBackground: []entity.FanartImage{
								{ID: "200", URL: "https://assets.fanart.tv/background.jpg", Likes: 10, Lang: "ja"},
							},
						},
					},
					Hype:      entity.HypeAway,
					HypeSetBy: entity.HypeSetByFan,
				},
			},
		},
		{
			// @spec components/entity/follow/list-by-user "Fan follows nobody"
			name: "no followed artists returns empty slice",
			setup: func() string {
				cleanTables(t, db)
				return seedUser(t, db, "Lonely User", "lonely@example.com", "ext-lonely-01")
			},
			want: nil,
		},
		{
			name: "multiple artists with mixed fanart presence",
			setup: func() string {
				cleanTables(t, db)

				created, err := artistRepo.Create(ctx,
					entity.NewArtist("With Fanart", "f3000000-0000-0000-0000-00000000fa03"),
					entity.NewArtist("Without Fanart", "f4000000-0000-0000-0000-00000000fa04"),
				)
				require.NoError(t, err)

				fanart := &entity.Fanart{
					ArtistThumb: []entity.FanartImage{
						{ID: "300", URL: "https://assets.fanart.tv/mixed-thumb.jpg", Likes: 3, Lang: "en"},
					},
				}
				err = artistRepo.UpdateFanart(ctx, created[0].ID, artistMBID(t, db, created[0].ID), fanart, time.Date(2026, 3, 16, 10, 0, 0, 0, time.UTC))
				require.NoError(t, err)

				userID := seedUser(t, db, "Mixed User", "mixed@example.com", "ext-mixed-01")

				err = followRepo.Follow(ctx, userID, created[0].ID)
				require.NoError(t, err)
				err = followRepo.Follow(ctx, userID, created[1].ID)
				require.NoError(t, err)

				return userID
			},
			want: []*entity.FollowedArtist{
				{
					Artist: &entity.Artist{
						Name:       "With Fanart",
						MBID:       "f3000000-0000-0000-0000-00000000fa03",
						MBIDStatus: entity.MBIDStatusUnverified,
						Fanart: &entity.Fanart{
							ArtistThumb: []entity.FanartImage{
								{ID: "300", URL: "https://assets.fanart.tv/mixed-thumb.jpg", Likes: 3, Lang: "en"},
							},
						},
					},
					Hype:      entity.DefaultHype,
					HypeSetBy: entity.HypeSetByDefault,
				},
				{
					Artist: &entity.Artist{
						Name:       "Without Fanart",
						MBID:       "f4000000-0000-0000-0000-00000000fa04",
						MBIDStatus: entity.MBIDStatusUnverified,
					},
					Hype:      entity.DefaultHype,
					HypeSetBy: entity.HypeSetByDefault,
				},
			},
		},
		{
			name: "returns nil fanart when artist has no fanart data",
			setup: func() string {
				cleanTables(t, db)
				created, err := artistRepo.Create(ctx, entity.NewArtist("Plain Artist", "f2000000-0000-0000-0000-00000000fa02"))
				require.NoError(t, err)
				artistID := created[0].ID

				userID := seedUser(t, db, "Test User 2", "fanart-test-2@example.com", "ext-fanart-02")

				err = followRepo.Follow(ctx, userID, artistID)
				require.NoError(t, err)

				return userID
			},
			want: []*entity.FollowedArtist{
				{
					Artist: &entity.Artist{
						Name:       "Plain Artist",
						MBID:       "f2000000-0000-0000-0000-00000000fa02",
						MBIDStatus: entity.MBIDStatusUnverified,
					},
					Hype:      entity.DefaultHype,
					HypeSetBy: entity.HypeSetByDefault,
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userID := tt.setup()

			got, err := followRepo.ListByUser(ctx, userID)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}

			require.NoError(t, err)
			require.Len(t, got, len(tt.want))

			// Build lookup by MBID for order-independent comparison.
			gotByMBID := make(map[string]*entity.FollowedArtist, len(got))
			for _, g := range got {
				assert.NotEmpty(t, g.Artist.ID)
				gotByMBID[g.Artist.MBID] = g
			}
			for _, w := range tt.want {
				g, ok := gotByMBID[w.Artist.MBID]
				require.True(t, ok, "expected artist MBID %s not found", w.Artist.MBID)
				w.UserID = userID
				w.Artist.ID = g.Artist.ID
				assert.WithinDuration(t, time.Now(), g.CreateTime, time.Minute)
				w.CreateTime = g.CreateTime
				assert.Equal(t, w, g)
			}
		})
	}
}

func TestFollowRepository_Follow(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	followRepo := rdb.NewFollowRepository(db, testAnnouncer)
	ctx := context.Background()

	tests := []struct {
		name    string
		setup   func() (userID, artistID string)
		wantErr error
		verify  func(t *testing.T, userID, artistID string)
	}{
		{
			// @spec components/entity/follow/follow "First follow"
			name: "follow succeeds",
			setup: func() (string, string) {
				cleanTables(t, db)
				userID := seedUser(t, db, "Follow User", "follow@test.com", "ext-follow-01")
				artistID := seedArtist(t, db, "Follow Artist", "a1000000-0000-0000-0000-000000000001")
				return userID, artistID
			},
		},
		{
			// @spec components/entity/follow/follow "Repeat follow"
			//
			// Matches the "Repeat follow" scenario in the entity spec
			// (components/entity/follow/follow): a duplicate follow fails
			// with AlreadyExists and leaves the existing row, including its
			// hype level, untouched.
			name: "duplicate follow fails with AlreadyExists and leaves hype unchanged",
			setup: func() (string, string) {
				cleanTables(t, db)
				userID := seedUser(t, db, "Dup Follow User", "dupfollow@test.com", "ext-dupfollow-01")
				artistID := seedArtist(t, db, "Dup Follow Artist", "a1000000-0000-0000-0000-000000000002")
				err := followRepo.Follow(ctx, userID, artistID)
				require.NoError(t, err)
				err = followRepo.SetHype(ctx, userID, artistID, entity.HypeAway)
				require.NoError(t, err)
				return userID, artistID
			},
			wantErr: apperr.ErrAlreadyExists,
			verify: func(t *testing.T, userID, artistID string) {
				t.Helper()
				followed, err := followRepo.ListByUser(ctx, userID)
				require.NoError(t, err)
				require.Len(t, followed, 1)
				assert.Equal(t, artistID, followed[0].Artist.ID)
				assert.Equal(t, entity.HypeAway, followed[0].Hype)
			},
		},
		{
			// @spec components/entity/follow/follow "Unknown artist"
			name: "unknown artist fails with NotFound and stores nothing",
			setup: func() (string, string) {
				cleanTables(t, db)
				userID := seedUser(t, db, "Orphan Follow User", "orphanfollow@test.com", "ext-orphanfollow-01")
				// A syntactically valid but non-existent artist id.
				return userID, entity.NewID()
			},
			wantErr: apperr.ErrNotFound,
			verify: func(t *testing.T, userID, _ string) {
				t.Helper()
				followed, err := followRepo.ListByUser(ctx, userID)
				require.NoError(t, err)
				assert.Empty(t, followed)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userID, artistID := tt.setup()

			err := followRepo.Follow(ctx, userID, artistID)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
			} else {
				assert.NoError(t, err)
			}

			if tt.verify != nil {
				tt.verify(t, userID, artistID)
			}
		})
	}
}

func TestFollowRepository_Unfollow(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	followRepo := rdb.NewFollowRepository(db, testAnnouncer)
	ctx := context.Background()

	tests := []struct {
		name    string
		setup   func() (userID, artistID string)
		wantErr error
	}{
		{
			name: "unfollow existing relationship",
			setup: func() (string, string) {
				cleanTables(t, db)
				userID := seedUser(t, db, "Unfollow User", "unfollow@test.com", "ext-unfollow-01")
				artistID := seedArtist(t, db, "Unfollow Artist", "a2000000-0000-0000-0000-000000000001")
				err := followRepo.Follow(ctx, userID, artistID)
				require.NoError(t, err)
				return userID, artistID
			},
		},
		{
			name: "unfollow non-existent relationship",
			setup: func() (string, string) {
				cleanTables(t, db)
				userID := seedUser(t, db, "Ghost Unfollow User", "ghost-unfollow@test.com", "ext-ghost-unfollow-01")
				artistID := seedArtist(t, db, "Ghost Artist", "a2000000-0000-0000-0000-000000000002")
				return userID, artistID
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userID, artistID := tt.setup()

			err := followRepo.Unfollow(ctx, userID, artistID)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}

			assert.NoError(t, err)
		})
	}
}

func TestFollowRepository_SetHype(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	followRepo := rdb.NewFollowRepository(db, testAnnouncer)
	ctx := context.Background()

	tests := []struct {
		name    string
		setup   func() (userID, artistID string)
		hype    entity.Hype
		wantErr error
	}{
		{
			name: "set hype on existing follow",
			setup: func() (string, string) {
				cleanTables(t, db)
				userID := seedUser(t, db, "Hype User", "hype@test.com", "ext-hype-01")
				artistID := seedArtist(t, db, "Hype Artist", "a3000000-0000-0000-0000-000000000001")
				err := followRepo.Follow(ctx, userID, artistID)
				require.NoError(t, err)
				return userID, artistID
			},
			hype: entity.HypeAway,
		},
		{
			name: "set hype on non-existent follow returns NotFound",
			setup: func() (string, string) {
				cleanTables(t, db)
				userID := seedUser(t, db, "No Follow Hype User", "nofollow-hype@test.com", "ext-nofollow-hype-01")
				artistID := seedArtist(t, db, "No Follow Hype Artist", "a3000000-0000-0000-0000-000000000002")
				return userID, artistID
			},
			hype:    entity.HypeAway,
			wantErr: apperr.ErrNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userID, artistID := tt.setup()

			err := followRepo.SetHype(ctx, userID, artistID, tt.hype)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}

			require.NoError(t, err)

			// Verify hype was updated via ListByUser.
			followed, err := followRepo.ListByUser(ctx, userID)
			require.NoError(t, err)
			require.Len(t, followed, 1)
			assert.Equal(t, tt.hype, followed[0].Hype)
			assert.Equal(t, artistID, followed[0].Artist.ID)
		})
	}
}

func TestFollowRepository_ListAll(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	followRepo := rdb.NewFollowRepository(db, testAnnouncer)
	artistRepo := rdb.NewArtistRepository(db, testAnnouncer)
	ctx := context.Background()

	// @spec components/entity/follow/list-all "Artist followed by two fans"
	t.Run("Artist followed by two fans", func(t *testing.T) {
		cleanTables(t, db)
		artistID := seedArtist(t, db, "ListAll Artist 1", "a4000000-0000-0000-0000-000000000001")
		user1ID := seedUser(t, db, "ListAll User 1", "listall-user1@test.com", "ext-listall-01")
		user2ID := seedUser(t, db, "ListAll User 2", "listall-user2@test.com", "ext-listall-02")
		require.NoError(t, followRepo.Follow(ctx, user1ID, artistID))
		require.NoError(t, followRepo.Follow(ctx, user2ID, artistID))

		got, err := followRepo.ListAll(ctx)

		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, artistID, got[0].ID)
		assert.Equal(t, "ListAll Artist 1", got[0].Name)
		assert.Equal(t, "a4000000-0000-0000-0000-000000000001", got[0].MBID)
		assert.False(t, got[0].ActivityEnded)
	})

	// @spec components/entity/follow/list-all "Unfollowed artist"
	t.Run("Unfollowed artist", func(t *testing.T) {
		cleanTables(t, db)
		keptID := seedArtist(t, db, "ListAll Kept", "a4000000-0000-0000-0000-000000000002")
		droppedID := seedArtist(t, db, "ListAll Dropped", "a4000000-0000-0000-0000-000000000003")
		userID := seedUser(t, db, "ListAll User 3", "listall-user3@test.com", "ext-listall-03")
		require.NoError(t, followRepo.Follow(ctx, userID, keptID))
		require.NoError(t, followRepo.Follow(ctx, userID, droppedID))
		require.NoError(t, followRepo.Unfollow(ctx, userID, droppedID))

		got, err := followRepo.ListAll(ctx)

		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, keptID, got[0].ID)
	})

	// @spec components/entity/follow/list-all "No follows"
	t.Run("No follows", func(t *testing.T) {
		cleanTables(t, db)
		seedArtist(t, db, "ListAll Unfollowed", "a4000000-0000-0000-0000-000000000004")

		got, err := followRepo.ListAll(ctx)

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	// @spec components/entity/follow/list-all "Followed artist whose activity has ended"
	t.Run("Followed artist whose activity has ended", func(t *testing.T) {
		cleanTables(t, db)
		artistID := seedArtist(t, db, "ListAll Ended", "a4000000-0000-0000-0000-000000000005")
		require.NoError(t, artistRepo.UpdateActivityEnded(ctx, artistID, artistMBID(t, db, artistID), true))
		userID := seedUser(t, db, "ListAll User 4", "listall-user4@test.com", "ext-listall-04")
		require.NoError(t, followRepo.Follow(ctx, userID, artistID))

		got, err := followRepo.ListAll(ctx)

		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, artistID, got[0].ID)
		assert.True(t, got[0].ActivityEnded)
	})
}

func TestFollowRepository_ListFollowers(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	followRepo := rdb.NewFollowRepository(db, testAnnouncer)
	ctx := context.Background()

	tests := []struct {
		name    string
		setup   func() string // returns artistID
		check   func(t *testing.T, got []*entity.Follower)
		wantErr error
	}{
		{
			name: "empty when no followers",
			setup: func() string {
				cleanTables(t, db)
				return seedArtist(t, db, "No Followers Artist", "a5000000-0000-0000-0000-000000000001")
			},
			check: func(t *testing.T, got []*entity.Follower) {
				t.Helper()
				assert.Empty(t, got)
			},
		},
		{
			name: "returns followers with hype and home",
			setup: func() string {
				cleanTables(t, db)
				artistID := seedArtist(t, db, "Followers Artist", "a5000000-0000-0000-0000-000000000002")

				// User without home area.
				noHomeUserID := seedUser(t, db, "No Home User", "nohome@test.com", "ext-nohome-01")
				err := followRepo.Follow(ctx, noHomeUserID, artistID)
				require.NoError(t, err)
				err = followRepo.SetHype(ctx, noHomeUserID, artistID, entity.HypeAway)
				require.NoError(t, err)

				// User with home area.
				homeUserID := seedUser(t, db, "Home User", "home@test.com", "ext-home-01")
				seedUserHome(t, db, homeUserID, "JP-13")
				err = followRepo.Follow(ctx, homeUserID, artistID)
				require.NoError(t, err)
				err = followRepo.SetHype(ctx, homeUserID, artistID, entity.HypeHome)
				require.NoError(t, err)

				return artistID
			},
			check: func(t *testing.T, got []*entity.Follower) {
				t.Helper()
				require.Len(t, got, 2)

				// Build lookup by user ID for order-independent assertions.
				byUserID := make(map[string]*entity.Follower, len(got))
				for _, f := range got {
					assert.NotEmpty(t, f.User.ID)
					byUserID[f.User.ID] = f
				}

				// Find the home user by checking which follower has a non-nil Home.
				var homeFollower, noHomeFollower *entity.Follower
				for _, f := range byUserID {
					if f.User.Home != nil {
						homeFollower = f
					} else {
						noHomeFollower = f
					}
				}

				require.NotNil(t, homeFollower, "expected a follower with home area")
				assert.Equal(t, entity.HypeHome, homeFollower.Hype)
				assert.Equal(t, "JP-13", homeFollower.User.Home.Level1)
				assert.Equal(t, "JP", homeFollower.User.Home.CountryCode)

				require.NotNil(t, noHomeFollower, "expected a follower without home area")
				assert.Equal(t, entity.HypeAway, noHomeFollower.Hype)
				assert.Nil(t, noHomeFollower.User.Home)
			},
		},
		{
			// Regression test for backend#469: ListFollowers must select the home
			// Area's reference point so Hype.MatchingConcerts can evaluate
			// ProximityNearby for HypeNearby followers (the default hype).
			name: "populates the home Area's reference point",
			setup: func() string {
				cleanTables(t, db)
				artistID := seedArtist(t, db, "Centroid Artist", "a5000000-0000-0000-0000-000000000004")

				userID := seedUser(t, db, "Centroid User", "centroid@test.com", "ext-centroid-01")
				seedUserHome(t, db, userID, "JP-13")
				err := followRepo.Follow(ctx, userID, artistID)
				require.NoError(t, err)
				err = followRepo.SetHype(ctx, userID, artistID, entity.HypeNearby)
				require.NoError(t, err)

				return artistID
			},
			check: func(t *testing.T, got []*entity.Follower) {
				t.Helper()
				require.Len(t, got, 1)
				require.NotNil(t, got[0].User.Home)
				var lat, lng float64
				require.NoError(t, db.Pool.QueryRow(ctx,
					`SELECT reference_latitude, reference_longitude FROM areas WHERE code = 'JP-13'`).Scan(&lat, &lng))
				require.NotNil(t, got[0].User.Home.ReferencePoint, "the home Area's reference point should be populated")
				assert.InDelta(t, lat, got[0].User.Home.ReferencePoint.Latitude, 0.0001)
				assert.InDelta(t, lng, got[0].User.Home.ReferencePoint.Longitude, 0.0001)
			},
		},
		{
			name: "populates preferred_language",
			setup: func() string {
				cleanTables(t, db)
				artistID := seedArtist(t, db, "Lang Artist", "a5000000-0000-0000-0000-000000000003")

				jaUserID := seedUser(t, db, "JA User", "ja@test.com", "ext-ja-01")
				err := followRepo.Follow(ctx, jaUserID, artistID)
				require.NoError(t, err)

				enUserID := seedUser(t, db, "EN User", "en@test.com", "ext-en-01")
				_, err = db.Pool.Exec(ctx,
					`UPDATE users SET preferred_language = $1 WHERE id = $2`,
					"en", enUserID,
				)
				require.NoError(t, err)
				err = followRepo.Follow(ctx, enUserID, artistID)
				require.NoError(t, err)

				return artistID
			},
			check: func(t *testing.T, got []*entity.Follower) {
				t.Helper()
				require.Len(t, got, 2)

				var langs []string
				for _, f := range got {
					langs = append(langs, f.User.PreferredLanguage)
				}
				assert.Contains(t, langs, "ja", "expected the ja user's language to be populated")
				assert.Contains(t, langs, "en", "expected the en user's language to be populated")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			artistID := tt.setup()

			got, err := followRepo.ListFollowers(ctx, artistID)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}

			require.NoError(t, err)
			tt.check(t, got)
		})
	}
}
