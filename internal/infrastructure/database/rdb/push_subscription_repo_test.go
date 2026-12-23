package rdb_test

import (
	"context"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPushSubscriptionRepository_Create(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewPushSubscriptionRepository(db, testAnnouncer)
	ctx := context.Background()

	// Captured by the setup/check closures of the re-registration cases below,
	// since each case's check runs against the id/owner recorded during setup.
	var (
		reregisterFirstID       string
		reassignFirstID         string
		reassignPreviousOwnerID string
	)

	tests := []struct {
		name    string
		setup   func() *entity.PushSubscription
		check   func(t *testing.T, got *entity.PushSubscription)
		wantErr error
	}{
		{
			name: "creates new subscription",
			setup: func() *entity.PushSubscription {
				cleanTables(t, db)
				userID := seedUser(t, db, "push-create-user", "push-create@example.com", "ext-push-create-01")
				return &entity.PushSubscription{
					UserID:   userID,
					Endpoint: "https://push.example.com/create-new",
					P256dh:   "p256dh-initial",
					Auth:     "auth-initial",
				}
			},
			check: func(t *testing.T, got *entity.PushSubscription) {
				t.Helper()
				assert.NotEmpty(t, got.ID, "Create must return the id the row is stored under")
			},
			wantErr: nil,
		},
		{
			name: "upsert updates existing subscription on same endpoint",
			setup: func() *entity.PushSubscription {
				cleanTables(t, db)
				userID := seedUser(t, db, "push-upsert-user", "push-upsert@example.com", "ext-push-upsert-01")
				first := &entity.PushSubscription{
					UserID:   userID,
					Endpoint: "https://push.example.com/upsert-endpoint",
					P256dh:   "p256dh-original",
					Auth:     "auth-original",
				}
				err := repo.Create(ctx, first)
				require.NoError(t, err)
				return &entity.PushSubscription{
					UserID:   userID,
					Endpoint: "https://push.example.com/upsert-endpoint",
					P256dh:   "p256dh-updated",
					Auth:     "auth-updated",
				}
			},
			check: func(t *testing.T, got *entity.PushSubscription) {
				t.Helper()
				subs, err := repo.ListByUserIDs(ctx, []string{got.UserID})
				require.NoError(t, err)
				require.Len(t, subs, 1)
				assert.Equal(t, "p256dh-updated", subs[0].P256dh)
				assert.Equal(t, "auth-updated", subs[0].Auth)
			},
			wantErr: nil,
		},
		{
			// Re-registering the same browser (same endpoint, same user) must
			// return the id the row was originally stored under, not a newly
			// minted one — the caller's second Create call constructs a fresh
			// entity.PushSubscription with no ID set, exactly like the
			// usecase layer does. See liverty-music/backend#474.
			name: "re-registering the same endpoint by the same user returns the existing stored id",
			setup: func() *entity.PushSubscription {
				cleanTables(t, db)
				userID := seedUser(t, db, "push-reregister-user", "push-reregister@example.com", "ext-push-reregister-01")
				first := &entity.PushSubscription{
					UserID:   userID,
					Endpoint: "https://push.example.com/reregister-endpoint",
					P256dh:   "p256dh-first",
					Auth:     "auth-first",
				}
				require.NoError(t, repo.Create(ctx, first))
				reregisterFirstID = first.ID

				return &entity.PushSubscription{
					UserID:   userID,
					Endpoint: "https://push.example.com/reregister-endpoint",
					P256dh:   "p256dh-second",
					Auth:     "auth-second",
				}
			},
			check: func(t *testing.T, got *entity.PushSubscription) {
				t.Helper()
				assert.NotEmpty(t, reregisterFirstID)
				assert.Equal(t, reregisterFirstID, got.ID)
			},
			wantErr: nil,
		},
		{
			// An endpoint belongs to a browser/device, not to a user: when a
			// different user registers an endpoint that is already stored,
			// the row is reassigned to that user (the latest signed-in user
			// owns it) but keeps its stored id. See liverty-music/backend#474.
			name: "re-registering the same endpoint by a different user reassigns it and keeps the stored id",
			setup: func() *entity.PushSubscription {
				cleanTables(t, db)
				ownerID := seedUser(t, db, "push-reassign-owner", "push-reassign-owner@example.com", "ext-push-reassign-owner-01")
				first := &entity.PushSubscription{
					UserID:   ownerID,
					Endpoint: "https://push.example.com/reassign-endpoint",
					P256dh:   "p256dh-owner",
					Auth:     "auth-owner",
				}
				require.NoError(t, repo.Create(ctx, first))
				reassignFirstID = first.ID
				reassignPreviousOwnerID = ownerID

				newOwnerID := seedUser(t, db, "push-reassign-new-owner", "push-reassign-new-owner@example.com", "ext-push-reassign-new-owner-01")
				return &entity.PushSubscription{
					UserID:   newOwnerID,
					Endpoint: "https://push.example.com/reassign-endpoint",
					P256dh:   "p256dh-new-owner",
					Auth:     "auth-new-owner",
				}
			},
			check: func(t *testing.T, got *entity.PushSubscription) {
				t.Helper()
				assert.NotEmpty(t, reassignFirstID)
				assert.Equal(t, reassignFirstID, got.ID, "the row keeps its stored id across reassignment")

				// The row now belongs to the new owner under its original id.
				movedSub, err := repo.Get(ctx, got.UserID, got.Endpoint)
				require.NoError(t, err)
				assert.Equal(t, reassignFirstID, movedSub.ID)

				// The previous owner no longer has the row.
				_, err = repo.Get(ctx, reassignPreviousOwnerID, got.Endpoint)
				assert.ErrorIs(t, err, apperr.ErrNotFound)
			},
			wantErr: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sub := tt.setup()

			err := repo.Create(ctx, sub)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}

			require.NoError(t, err)
			if tt.check != nil {
				tt.check(t, sub)
			}
		})
	}
}

func TestPushSubscriptionRepository_Get(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewPushSubscriptionRepository(db, testAnnouncer)
	ctx := context.Background()

	tests := []struct {
		name    string
		setup   func() (userID, endpoint string)
		check   func(t *testing.T, got *entity.PushSubscription)
		wantErr error
	}{
		{
			name: "returns matching subscription",
			setup: func() (string, string) {
				cleanTables(t, db)
				userID := seedUser(t, db, "push-get-user", "push-get@example.com", "ext-push-get-01")
				sub := &entity.PushSubscription{
					UserID:   userID,
					Endpoint: "https://push.example.com/get-endpoint",
					P256dh:   "p256dh-get",
					Auth:     "auth-get",
				}
				err := repo.Create(ctx, sub)
				require.NoError(t, err)
				return userID, sub.Endpoint
			},
			check: func(t *testing.T, got *entity.PushSubscription) {
				t.Helper()
				assert.Equal(t, "https://push.example.com/get-endpoint", got.Endpoint)
				assert.Equal(t, "p256dh-get", got.P256dh)
				assert.Equal(t, "auth-get", got.Auth)
			},
			wantErr: nil,
		},
		{
			name: "returns NotFound when endpoint does not match for user",
			setup: func() (string, string) {
				cleanTables(t, db)
				userID := seedUser(t, db, "push-get-miss-user", "push-get-miss@example.com", "ext-push-get-miss-01")
				return userID, "https://push.example.com/nonexistent"
			},
			wantErr: apperr.ErrNotFound,
		},
		{
			name: "returns NotFound when subscription exists but belongs to different user",
			setup: func() (string, string) {
				cleanTables(t, db)
				ownerID := seedUser(t, db, "push-get-owner", "push-get-owner@example.com", "ext-push-get-owner-01")
				sub := &entity.PushSubscription{
					UserID:   ownerID,
					Endpoint: "https://push.example.com/cross-user-endpoint",
					P256dh:   "p256dh-cross",
					Auth:     "auth-cross",
				}
				err := repo.Create(ctx, sub)
				require.NoError(t, err)
				otherID := seedUser(t, db, "push-get-other", "push-get-other@example.com", "ext-push-get-other-01")
				return otherID, sub.Endpoint
			},
			wantErr: apperr.ErrNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userID, endpoint := tt.setup()

			got, err := repo.Get(ctx, userID, endpoint)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}

			require.NoError(t, err)
			if tt.check != nil {
				tt.check(t, got)
			}
		})
	}
}

func TestPushSubscriptionRepository_Delete(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewPushSubscriptionRepository(db, testAnnouncer)
	ctx := context.Background()

	tests := []struct {
		name    string
		setup   func() (userID, endpoint, otherEndpoint string)
		wantErr error
	}{
		{
			name: "deletes only the specified browser's subscription",
			setup: func() (string, string, string) {
				cleanTables(t, db)
				userID := seedUser(t, db, "push-delete-user", "push-delete@example.com", "ext-push-delete-01")
				target := &entity.PushSubscription{
					UserID:   userID,
					Endpoint: "https://push.example.com/delete-target",
					P256dh:   "p256dh-target",
					Auth:     "auth-target",
				}
				require.NoError(t, repo.Create(ctx, target))
				other := &entity.PushSubscription{
					UserID:   userID,
					Endpoint: "https://push.example.com/delete-other",
					P256dh:   "p256dh-other",
					Auth:     "auth-other",
				}
				require.NoError(t, repo.Create(ctx, other))
				return userID, target.Endpoint, other.Endpoint
			},
			wantErr: nil,
		},
		{
			name: "deleting non-existent pair is idempotent",
			setup: func() (string, string, string) {
				cleanTables(t, db)
				userID := seedUser(t, db, "push-delete-idem-user", "push-delete-idem@example.com", "ext-push-delete-idem-01")
				return userID, "https://push.example.com/does-not-exist", ""
			},
			wantErr: nil,
		},
		{
			name: "deleting another user's endpoint does not remove their row",
			setup: func() (string, string, string) {
				cleanTables(t, db)
				ownerID := seedUser(t, db, "push-delete-owner", "push-delete-owner@example.com", "ext-push-delete-owner-01")
				sub := &entity.PushSubscription{
					UserID:   ownerID,
					Endpoint: "https://push.example.com/owner-endpoint",
					P256dh:   "p256dh-owner",
					Auth:     "auth-owner",
				}
				require.NoError(t, repo.Create(ctx, sub))
				otherID := seedUser(t, db, "push-delete-attacker", "push-delete-attacker@example.com", "ext-push-delete-attacker-01")
				// The attacker tries to delete the owner's endpoint using the attacker's userID.
				// Repository scoping by (userID, endpoint) must leave the owner's row intact.
				return otherID, sub.Endpoint, ""
			},
			wantErr: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userID, endpoint, otherEndpoint := tt.setup()

			err := repo.Delete(ctx, userID, endpoint)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}

			require.NoError(t, err)

			// Verify the specified (userID, endpoint) row is gone.
			_, getErr := repo.Get(ctx, userID, endpoint)
			assert.ErrorIs(t, getErr, apperr.ErrNotFound)

			// Verify other rows for the same user remain when provided.
			if otherEndpoint != "" {
				other, otherErr := repo.Get(ctx, userID, otherEndpoint)
				require.NoError(t, otherErr)
				assert.Equal(t, otherEndpoint, other.Endpoint)
			}
		})
	}
}

func TestPushSubscriptionRepository_ListByUserIDs(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	repo := rdb.NewPushSubscriptionRepository(db, testAnnouncer)
	ctx := context.Background()

	tests := []struct {
		name    string
		setup   func() []string
		want    int
		wantErr error
	}{
		{
			name: "empty input returns empty slice",
			setup: func() []string {
				cleanTables(t, db)
				return nil
			},
			want:    0,
			wantErr: nil,
		},
		{
			name: "returns subscriptions for matching users",
			setup: func() []string {
				cleanTables(t, db)
				userID1 := seedUser(t, db, "push-list-user1", "push-list-1@example.com", "ext-push-list-01")
				userID2 := seedUser(t, db, "push-list-user2", "push-list-2@example.com", "ext-push-list-02")
				err := repo.Create(ctx, &entity.PushSubscription{
					UserID:   userID1,
					Endpoint: "https://push.example.com/list-user1",
					P256dh:   "p256dh-u1",
					Auth:     "auth-u1",
				})
				require.NoError(t, err)
				err = repo.Create(ctx, &entity.PushSubscription{
					UserID:   userID2,
					Endpoint: "https://push.example.com/list-user2",
					P256dh:   "p256dh-u2",
					Auth:     "auth-u2",
				})
				require.NoError(t, err)
				return []string{userID1, userID2}
			},
			want:    2,
			wantErr: nil,
		},
		{
			name: "returns empty for non-matching users",
			setup: func() []string {
				cleanTables(t, db)
				return []string{"00000000-0000-0000-0000-000000000001"}
			},
			want:    0,
			wantErr: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userIDs := tt.setup()

			got, err := repo.ListByUserIDs(ctx, userIDs)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}

			require.NoError(t, err)
			assert.Len(t, got, tt.want)
			if len(userIDs) == 0 {
				assert.Equal(t, []*entity.PushSubscription{}, got)
			}
		})
	}
}
