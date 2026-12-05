package entity_test

import (
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
)

func TestSeries_CheckFirstShareToken(t *testing.T) {
	t.Parallel()

	t.Run("Public series has no token", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/series "Public series has no token"
		s := firstPartySeries(entity.SeriesVisibilityPublic)
		s.PublishState = new(entity.PublishStatePublished)
		assert.False(t, s.MayHoldShareToken())
		assert.False(t, (&entity.Series{Title: "Discovered Tour"}).MayHoldShareToken(), "a discovered series has no token either")
	})

	t.Run("Unlisted series without a token", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/series "Unlisted series without a token"
		assert.NoError(t, firstPartySeries(entity.SeriesVisibilityUnlisted).CheckFirstShareToken())
	})

	t.Run("Public series offered a first token", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/series "Public series offered a first token"
		assert.ErrorIs(t, firstPartySeries(entity.SeriesVisibilityPublic).CheckFirstShareToken(), apperr.ErrFailedPrecondition)
		assert.ErrorIs(t, (&entity.Series{Title: "Discovered Tour"}).CheckFirstShareToken(), apperr.ErrFailedPrecondition)
	})

	t.Run("Unlisted series that has a token", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/series "Unlisted series that has a token"
		s := firstPartySeries(entity.SeriesVisibilityUnlisted)
		s.UnlistedToken = new("T1")
		assert.ErrorIs(t, s.CheckFirstShareToken(), apperr.ErrFailedPrecondition)
	})
}

func TestOrganizer_CheckRosterChangeable(t *testing.T) {
	t.Parallel()

	t.Run("Roster of a provisioning or active Organizer", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/organizer "Roster of a provisioning or active Organizer"
		for _, status := range []entity.OrganizerStatus{entity.OrganizerStatusProvisioning, entity.OrganizerStatusActive} {
			assert.NoError(t, (&entity.Organizer{Status: status}).CheckRosterChangeable())
		}
	})

	t.Run("Roster of a deactivated Organizer", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/organizer "Roster of a deactivated Organizer"
		err := (&entity.Organizer{Status: entity.OrganizerStatusDeactivated}).CheckRosterChangeable()
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
}
