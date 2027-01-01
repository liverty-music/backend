package usecase_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

// followTestDeps holds all dependencies for FollowUseCase tests. The
// repository and catalog mocks are strict: a background official-site
// lookup that a test does not expect fails it.
type followTestDeps struct {
	followRepo  *mocks.MockFollowRepository
	artistRepo  *mocks.MockArtistRepository
	siteCatalog *mocks.MockOfficialSiteCatalog
	uc          usecase.FollowUseCase
}

func newFollowTestDeps(t *testing.T) *followTestDeps {
	t.Helper()
	d := &followTestDeps{
		followRepo:  mocks.NewMockFollowRepository(t),
		artistRepo:  mocks.NewMockArtistRepository(t),
		siteCatalog: mocks.NewMockOfficialSiteCatalog(t),
	}
	d.uc = usecase.NewFollowUseCase(
		d.followRepo,
		d.artistRepo,
		d.siteCatalog,
		runsAnyLock(t),
		anyFollowMetrics(t),
		newTestLogger(t),
	)
	return d
}

// expectSiteAlreadyRecorded lets the background official-site lookup find a
// recorded site, and returns a channel closed when it looked.
func (d *followTestDeps) expectSiteAlreadyRecorded(artistID string) <-chan struct{} {
	looked := make(chan struct{})
	d.artistRepo.EXPECT().GetOfficialSite(mock.Anything, artistID).
		RunAndReturn(func(context.Context, string) (*entity.OfficialSite, error) {
			close(looked)
			return &entity.OfficialSite{}, nil
		}).Once()
	return looked
}

func TestFollowUseCase_Follow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("fan follows a new artist", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow/follow "Fan follows a new artist"
		d := newFollowTestDeps(t)
		d.followRepo.EXPECT().Follow(ctx, "user-1", "artist-1").Return(nil).Once()
		looked := d.expectSiteAlreadyRecorded("artist-1")

		assert.NoError(t, d.uc.Follow(ctx, "user-1", "artist-1"))
		<-looked
	})

	t.Run("announcement cannot be recorded", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow/follow "Announcement cannot be recorded"
		d := newFollowTestDeps(t)
		d.followRepo.EXPECT().Follow(ctx, "user-1", "artist-1").
			Return(apperr.New(codes.Unavailable, "failed to record the announcement")).Once()

		// No background work: the strict artist mock fails on any lookup.
		assert.ErrorIs(t, d.uc.Follow(ctx, "user-1", "artist-1"), apperr.ErrUnavailable)
	})

	t.Run("unknown artist", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow/follow "Unknown artist"
		d := newFollowTestDeps(t)
		d.followRepo.EXPECT().Follow(ctx, "user-1", "missing").
			Return(apperr.New(codes.NotFound, "artist not found")).Once()

		assert.ErrorIs(t, d.uc.Follow(ctx, "user-1", "missing"), apperr.ErrInternal)
	})

	// The usecase passes the store's refusal on; the store decides it from the
	// fan's FollowPlan, at Hall at 50 or without one at 30.
	for _, tc := range []struct{ name string }{
		{name: "fan at the limit of their plan"},
		{name: "fan without a follow plan at 30"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// @spec components/usecase/follow/follow "Fan at the limit of their plan"
			// @spec components/usecase/follow/follow "Fan without a FollowPlan at 30"
			d := newFollowTestDeps(t)
			d.followRepo.EXPECT().Follow(ctx, "user-1", "artist-1").
				Return(apperr.New(codes.FailedPrecondition, "the follow limit of the plan is reached")).Once()

			// No background work: the strict artist mock fails on any lookup.
			assert.ErrorIs(t, d.uc.Follow(ctx, "user-1", "artist-1"), apperr.ErrFailedPrecondition)
		})
	}

	t.Run("daily cap reached", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow/follow "Daily cap reached"
		d := newFollowTestDeps(t)
		d.followRepo.EXPECT().Follow(ctx, "user-1", "artist-1").
			Return(apperr.New(codes.ResourceExhausted, "the daily limit of new follows is reached")).Once()

		assert.ErrorIs(t, d.uc.Follow(ctx, "user-1", "artist-1"), apperr.ErrResourceExhausted)
	})

	t.Run("fan follows the same artist twice", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow/follow "Fan follows the same artist twice"
		d := newFollowTestDeps(t)
		d.followRepo.EXPECT().Follow(ctx, "user-1", "artist-1").Return(apperr.ErrAlreadyExists).Once()

		// The repository leaves the stored Follow and its level unchanged;
		// no background work starts.
		assert.NoError(t, d.uc.Follow(ctx, "user-1", "artist-1"))
	})
}

// hasTimeLimit reports whether ctx has a time limit.
func hasTimeLimit(ctx context.Context) bool {
	_, ok := ctx.Deadline()
	return ok
}

// finishesWithin reports whether ctx is one of work that has to finish, and
// ends limit after it started: the work started a moment ago.
func finishesWithin(ctx context.Context, limit time.Duration) bool {
	deadline, ok := ctx.Deadline()
	left := time.Until(deadline)
	return ok && usecase.HasToFinish(ctx) && left > limit-5*time.Second && left <= limit
}

// TestFollowUseCase_Follow_OfficialSite covers the lookup of the artist's
// official site that Follow starts in the background after it answered. In a
// synctest bubble, Wait returns once that work has ended.
func TestFollowUseCase_Follow_OfficialSite(t *testing.T) {
	t.Parallel()
	const mbid = "11111111-1111-4111-8111-111111111111"
	artist := &entity.Artist{ID: "artist-1", MBID: mbid}

	t.Run("artist without an official site", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow/follow "Artist without an official site"
		synctest.Test(t, func(t *testing.T) {
			d := newFollowTestDeps(t)
			answered := make(chan struct{})
			d.followRepo.EXPECT().Follow(mock.Anything, "user-1", "artist-1").Return(nil).Once()
			d.artistRepo.EXPECT().GetOfficialSite(mock.Anything, "artist-1").
				RunAndReturn(func(context.Context, string) (*entity.OfficialSite, error) {
					<-answered
					return nil, apperr.ErrNotFound
				}).Once()
			d.artistRepo.EXPECT().Get(mock.Anything, "artist-1").Return(artist, nil).Twice()
			d.siteCatalog.EXPECT().ListOfficialSiteRelations(mock.Anything, mbid).
				Return(&entity.OfficialSiteRelations{Relations: []entity.OfficialSiteRelation{{URL: "https://artist.example/"}}}, nil).Once()
			d.artistRepo.EXPECT().CreateOfficialSite(mock.Anything, mock.MatchedBy(func(s *entity.OfficialSite) bool {
				return s.ArtistID == "artist-1" && s.URL == "https://artist.example/" && s.URLDecidedBy == entity.OfficialSiteDecidedByCatalog
			})).Return(nil).Once()

			assert.NoError(t, d.uc.Follow(t.Context(), "user-1", "artist-1"))
			close(answered)
			synctest.Wait()
		})
	})

	t.Run("artist already has a site", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow/follow "Artist already has a site"
		synctest.Test(t, func(t *testing.T) {
			d := newFollowTestDeps(t)
			d.followRepo.EXPECT().Follow(mock.Anything, "user-1", "artist-1").Return(nil).Once()
			// The strict catalog mock expects no lookup.
			// Nobody waits for the lookup, so it has a time limit of its own.
			d.artistRepo.EXPECT().GetOfficialSite(mock.MatchedBy(hasTimeLimit), "artist-1").Return(&entity.OfficialSite{}, nil).Once()

			assert.NoError(t, d.uc.Follow(t.Context(), "user-1", "artist-1"))
			synctest.Wait()
		})
	})

	t.Run("catalog lookup fails", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow/follow "Catalog lookup fails"
		synctest.Test(t, func(t *testing.T) {
			d := newFollowTestDeps(t)
			d.followRepo.EXPECT().Follow(mock.Anything, "user-1", "artist-1").Return(nil).Once()
			d.artistRepo.EXPECT().GetOfficialSite(mock.Anything, "artist-1").Return(nil, apperr.ErrNotFound).Once()
			d.artistRepo.EXPECT().Get(mock.Anything, "artist-1").Return(artist, nil).Once()
			d.siteCatalog.EXPECT().ListOfficialSiteRelations(mock.Anything, mbid).Return(nil, apperr.ErrUnavailable).Once()

			assert.NoError(t, d.uc.Follow(t.Context(), "user-1", "artist-1"))
			synctest.Wait()
		})
	})

	t.Run("catalog gives no answer to the lookup", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow/follow "Look-up that does not end"
		synctest.Test(t, func(t *testing.T) {
			d := newFollowTestDeps(t)
			givenUp := make(chan time.Duration, 1)
			start := time.Now()
			d.followRepo.EXPECT().Follow(mock.Anything, "user-1", "artist-1").Return(nil).Once()
			d.artistRepo.EXPECT().GetOfficialSite(mock.Anything, "artist-1").Return(nil, apperr.ErrNotFound).Once()
			d.artistRepo.EXPECT().Get(mock.Anything, "artist-1").Return(artist, nil).Once()
			d.siteCatalog.EXPECT().ListOfficialSiteRelations(mock.Anything, mbid).
				RunAndReturn(func(ctx context.Context, _ string) (*entity.OfficialSiteRelations, error) {
					<-ctx.Done()
					givenUp <- time.Since(start)
					return nil, ctx.Err()
				}).Once()

			assert.NoError(t, d.uc.Follow(t.Context(), "user-1", "artist-1"))

			assert.Equal(t, 5*time.Minute, <-givenUp)
			synctest.Wait()
		})
	})
}

func TestFollowUseCase_Unfollow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("fan unfollows an artist", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow/unfollow "Fan unfollows an artist"
		d := newFollowTestDeps(t)
		d.followRepo.EXPECT().Unfollow(ctx, "user-1", "artist-1").Return(nil).Once()

		assert.NoError(t, d.uc.Unfollow(ctx, "user-1", "artist-1"))
	})

	t.Run("artist not followed", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow/unfollow "Artist not followed"
		d := newFollowTestDeps(t)
		// Follow.Unfollow succeeds without removing anything.
		d.followRepo.EXPECT().Unfollow(ctx, "user-1", "artist-1").Return(nil).Once()

		assert.NoError(t, d.uc.Unfollow(ctx, "user-1", "artist-1"))
	})

	t.Run("removal fails", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow/unfollow "Removal fails"
		d := newFollowTestDeps(t)
		d.followRepo.EXPECT().Unfollow(ctx, "user-1", "artist-1").
			Return(apperr.New(codes.Unavailable, "failed to record the announcement")).Once()

		assert.ErrorIs(t, d.uc.Unfollow(ctx, "user-1", "artist-1"), apperr.ErrUnavailable)
	})
}

func TestFollowUseCase_SetHype(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("fan raises the hype level", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow/set-hype "Fan raises the hype level"
		d := newFollowTestDeps(t)
		d.followRepo.EXPECT().SetHype(ctx, "user-1", "artist-1", entity.HypeAway).Return(nil).Once()

		assert.NoError(t, d.uc.SetHype(ctx, "user-1", "artist-1", entity.HypeAway))
	})

	t.Run("every level accepted", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow/set-hype "Every level accepted"
		// Follow.SetHype records each level as set by the fan.
		for _, h := range []entity.Hype{entity.HypeWatch, entity.HypeHome, entity.HypeNearby, entity.HypeAway} {
			d := newFollowTestDeps(t)
			d.followRepo.EXPECT().SetHype(ctx, "user-1", "artist-1", h).Return(nil).Once()

			assert.NoError(t, d.uc.SetHype(ctx, "user-1", "artist-1", h), h)
		}
	})

	t.Run("artist not followed", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/follow/set-hype "Artist not followed"
		d := newFollowTestDeps(t)
		d.followRepo.EXPECT().SetHype(ctx, "user-1", "artist-1", entity.HypeAway).Return(apperr.ErrNotFound).Once()

		assert.ErrorIs(t, d.uc.SetHype(ctx, "user-1", "artist-1", entity.HypeAway), apperr.ErrNotFound)
	})
}
