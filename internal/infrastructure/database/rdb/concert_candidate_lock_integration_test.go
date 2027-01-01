package rdb_test

import (
	"context"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
)

// reviewOver is the review use case of s on another candidate repository.
func (s *reviewStory) reviewOver(candidates entity.ConcertCandidateRepository) usecase.ConcertCandidateUseCase {
	s.t.Helper()
	logger, err := logging.New()
	require.NoError(s.t, err)
	concerts := usecase.NewConcertUseCase(rdb.NewArtistRepository(s.db, testAnnouncer), rdb.NewConcertRepository(s.db, testAnnouncer),
		rdb.NewVenueRepository(s.db), rdb.NewSeriesRepository(s.db, testAnnouncer), nil, nil, candidates,
		rdb.NewRejectedConcertRepository(s.db), nil, rdb.NewAreaRepository(s.db), nil, nil, nil, usecase.SearchFreshness{}, 30*time.Second, 70, time.Now, logger)
	return usecase.NewConcertCandidateUseCase(concerts, nil, rdb.NewTransactor(s.db))
}

// staged stores the Venue of the listed name and a candidate there, and
// returns the candidate.
func (s *reviewStory) staged(artistID string) *entity.ConcertCandidate {
	s.t.Helper()
	listed := "Hall " + entity.NewID()
	_, err := rdb.NewVenueRepository(s.db).Create(s.ctx, &entity.Venue{ID: entity.NewID(), Name: listed, ListedVenueName: &listed, AdminArea: new("JP-27"), TimeZone: new("Asia/Tokyo")})
	require.NoError(s.t, err)
	c := &entity.ConcertCandidate{
		ID: entity.NewID(), ArtistID: artistID, SeriesID: seedSeriesOnly(s.t, s.db, "Live"), Title: "Live", LocalDate: slotDate,
		StartTime: &entity.TimeOfDay{Hour: 18}, ListedVenueName: listed, AdminArea: new("JP-27"), TimeZone: new("Asia/Tokyo"),
	}
	require.NoError(s.t, rdb.NewConcertCandidateRepository(s.db).Upsert(s.ctx, c))
	return c
}

func (s *reviewStory) rejections(artistID string) []*entity.RejectedConcert {
	s.t.Helper()
	rejected, err := rdb.NewRejectedConcertRepository(s.db).ListByArtist(s.ctx, artistID)
	require.NoError(s.t, err)
	return rejected
}

// deleteFails is a ConcertCandidateRepository whose Delete fails.
type deleteFails struct {
	entity.ConcertCandidateRepository
}

func (deleteFails) Delete(context.Context, string) error { return apperr.ErrUnavailable }

// actsAfterRead is a ConcertCandidateRepository whose GetByID number read is
// followed by act before it returns.
type actsAfterRead struct {
	entity.ConcertCandidateRepository
	read  int
	calls int
	act   func()
}

func (r *actsAfterRead) GetByID(ctx context.Context, id string) (*entity.ConcertCandidate, error) {
	c, err := r.ConcertCandidateRepository.GetByID(ctx, id)
	if r.calls++; r.calls == r.read {
		r.act()
	}
	return c, err
}

func TestConcertCandidateLock(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	candidates := rdb.NewConcertCandidateRepository(db)

	approve := func(s *reviewStory, uc usecase.ConcertCandidateUseCase, id string) error {
		_, err := uc.Approve(s.ctx, id, usecase.ApproveResolutionUnspecified, nil, nil, "")
		return err
	}

	t.Run("approved and rejected at once", func(t *testing.T) {
		// @spec components/usecase/concert-candidate/approve "Approved and rejected at once"
		s := newReviewStory(t, db)
		artistID := seedArtist(t, db, "Artist "+entity.NewID(), entity.NewID())
		c := s.staged(artistID)
		rejected := make(chan error, 1)
		// The Reject starts once the Approve has read the candidate under its
		// lock, and gets time to finish if nothing makes it wait.
		uc := s.reviewOver(&actsAfterRead{ConcertCandidateRepository: candidates, read: 2, act: func() {
			go func() { rejected <- s.review.Reject(s.ctx, c.ID, "not a concert", "") }()
			select {
			case err := <-rejected:
				rejected <- err
			case <-time.After(300 * time.Millisecond):
			}
		}})

		require.NoError(t, approve(s, uc, c.ID))
		require.NoError(t, <-rejected)

		assert.Len(t, s.catalog(artistID), 1)
		assert.Empty(t, s.rejections(artistID), "the Reject finds the candidate gone")
		assert.Empty(t, s.queue(artistID))
	})

	t.Run("reject pressed twice", func(t *testing.T) {
		// @spec components/usecase/concert-candidate/reject "Reject pressed twice"
		s := newReviewStory(t, db)
		for range 20 {
			artistID := seedArtist(t, db, "Artist "+entity.NewID(), entity.NewID())
			c := s.staged(artistID)
			reject := func() error { return s.review.Reject(s.ctx, c.ID, "not a concert", "") }

			first, second := together(reject, reject)

			require.NoError(t, first)
			require.NoError(t, second)
			assert.Len(t, s.rejections(artistID), 1)
		}
	})

	t.Run("removal fails", func(t *testing.T) {
		// @spec components/usecase/concert-candidate/reject "Removal fails"
		s := newReviewStory(t, db)
		artistID := seedArtist(t, db, "Artist "+entity.NewID(), entity.NewID())
		c := s.staged(artistID)
		uc := s.reviewOver(deleteFails{candidates})

		require.ErrorIs(t, uc.Reject(s.ctx, c.ID, "not a concert", ""), apperr.ErrUnavailable)
		assert.Empty(t, s.rejections(artistID))

		require.ErrorIs(t, approve(s, uc, c.ID), apperr.ErrUnavailable)
		assert.Empty(t, s.catalog(artistID), "the approval is stored with the removal or not at all")
		assert.Len(t, s.queue(artistID), 1)
	})

	t.Run("discovery refreshes the candidate meanwhile", func(t *testing.T) {
		// @spec components/usecase/concert-candidate/approve "Discovery refreshes the ConcertCandidate meanwhile"
		s := newReviewStory(t, db)
		artistID := seedArtist(t, db, "Artist "+entity.NewID(), entity.NewID())
		c := s.staged(artistID)
		uc := s.reviewOver(&actsAfterRead{ConcertCandidateRepository: candidates, read: 1, act: func() {
			refreshed := *c
			refreshed.StartTime = &entity.TimeOfDay{Hour: 19}
			require.NoError(t, candidates.Upsert(s.ctx, &refreshed))
		}})

		require.NoError(t, approve(s, uc, c.ID))

		published := s.catalog(artistID)
		require.Len(t, published, 1)
		assert.Equal(t, &entity.TimeOfDay{Hour: 18}, published[0].StartTime, "the approved details are published")
		queue := s.queue(artistID)
		require.Len(t, queue, 1, "the new details wait for a decision")
		assert.Equal(t, &entity.TimeOfDay{Hour: 19}, queue[0].StartTime)
	})
}
