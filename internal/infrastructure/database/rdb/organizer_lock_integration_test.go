package rdb_test

import (
	"context"
	"testing"
	"time"

	guuid "github.com/google/uuid"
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

// setStatusFails is an OrganizerRepository whose SetStatus fails.
type setStatusFails struct {
	entity.OrganizerRepository
}

func (setStatusFails) SetStatus(context.Context, string, entity.OrganizerStatus) error {
	return assert.AnError
}

func TestOrganizerLock_Deactivate(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	logger, err := logging.New()
	require.NoError(t, err)
	repo := rdb.NewOrganizerRepository(db, testAnnouncer)
	identities := entitymocks.NewMockOrganizationRepository(t)
	identities.EXPECT().GetByName(mock.Anything, mock.Anything).Return("", apperr.ErrNotFound).Maybe()
	identities.EXPECT().DeactivateIdentities(mock.Anything, mock.Anything).Return(nil).Maybe()
	newUseCase := func(repo entity.OrganizerRepository) usecase.OrganizerUseCase {
		return usecase.NewOrganizerUseCase(repo, nil, nil, nil, rdb.NewArtistRepository(db, testAnnouncer), identities,
			nil, nil, usecase.StorageBuckets{}, nil, rdb.NewTransactor(db), time.Now, logger)
	}

	t.Run("artist associated at the same moment", func(t *testing.T) {
		// @spec components/usecase/organizer/deactivate "Artist associated at the same moment"
		uc := newUseCase(repo)
		for range 30 {
			organizerID := seedOrganizer(t, db)
			artistID := seedArtist(t, db, "Artist "+guuid.NewString(), guuid.NewString())

			deactivated, associated := together(
				func() error { return uc.Deactivate(ctx, organizerID) },
				func() error { return uc.AssociateArtist(ctx, organizerID, artistID) },
			)

			require.NoError(t, deactivated)
			if associated != nil {
				require.ErrorIs(t, associated, apperr.ErrFailedPrecondition)
			}
			artists, err := repo.ListArtists(ctx, organizerID)
			require.NoError(t, err)
			assert.Empty(t, artists, "a deactivated Organizer represents no Artist")
		}
	})

	t.Run("status cannot be stored", func(t *testing.T) {
		// @spec components/usecase/organizer/deactivate "Status cannot be stored"
		organizerID := seedOrganizer(t, db)
		artistID := seedArtist(t, db, "Artist "+guuid.NewString(), guuid.NewString())
		require.NoError(t, repo.AssociateArtist(ctx, organizerID, artistID))

		err := newUseCase(setStatusFails{repo}).Deactivate(ctx, organizerID)

		require.ErrorIs(t, err, assert.AnError)
		artists, err := repo.ListArtists(ctx, organizerID)
		require.NoError(t, err)
		assert.Len(t, artists, 1, "the Organizer keeps its Artists")
		got, err := repo.Get(ctx, organizerID)
		require.NoError(t, err)
		assert.Equal(t, entity.OrganizerStatusActive, got.Status)
	})
}
