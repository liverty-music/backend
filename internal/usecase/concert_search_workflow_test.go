package usecase_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// testSearchTime is the search time the ConcertSearch mock returns from Upsert.
var testSearchTime = time.Date(2026, 5, 1, 9, 30, 0, 0, time.UTC)

// searchedArtist is an Artist with everything a search needs.
func searchedArtist() *entity.Artist {
	return &entity.Artist{ID: "artist-1", Name: "Test Artist", MBID: "11111111-1111-1111-1111-111111111111"}
}

// firstAttempt is the first attempt of a search of artist requested now.
func firstAttempt(artist *entity.Artist, trigger usecase.SearchTrigger) usecase.ConcertSearchAttempt {
	return usecase.ConcertSearchAttempt{ArtistID: artist.ID, SearchTime: time.Now(), Trigger: trigger, Attempt: 1}
}

// expectCheck sets up an attempt's check: the ConcertSearch is pending with
// the attempt's search time and the Artist is read.
func expectCheck(d *concertTestDeps, artist *entity.Artist, in usecase.ConcertSearchAttempt) {
	d.concertSearchRepo.EXPECT().GetByArtistID(mock.Anything, artist.ID).Return(&entity.ConcertSearch{
		ArtistID: artist.ID, SearchTime: in.SearchTime, Status: entity.ConcertSearchStatusPending,
	}, nil).Once()
	d.artistRepo.EXPECT().Get(mock.Anything, artist.ID).Return(artist, nil).Once()
}

// expectReads sets up what an attempt reads before it calls the search: the
// artist without an official site, the existing upcoming concerts, no pending
// candidate and no rejected concert.
func expectReads(d *concertTestDeps, artist *entity.Artist, existing []*entity.Concert) {
	d.artistRepo.EXPECT().Get(mock.Anything, artist.ID).Return(artist, nil).Once()
	d.artistRepo.EXPECT().GetOfficialSite(mock.Anything, artist.ID).Return(nil, apperr.ErrNotFound).Once()
	d.concertRepo.EXPECT().ListUpcomingByArtist(mock.Anything, artist.ID, mock.Anything).Return(existing, nil).Once()
	d.concertCandidateRepo.EXPECT().ListPendingDedupKeysByArtist(mock.Anything, artist.ID).Return(nil, nil).Once()
	d.rejectedConcertRepo.EXPECT().ListByArtist(mock.Anything, artist.ID).Return(nil, nil).Once()
}

// expectSearch sets up an attempt up to the external search, which answers
// with found and err.
func expectSearch(d *concertTestDeps, artist *entity.Artist, in usecase.ConcertSearchAttempt, found []*entity.DiscoveredSeries, err error) {
	expectCheck(d, artist, in)
	expectReads(d, artist, nil)
	d.searcher.EXPECT().Search(mock.Anything, artist, (*entity.OfficialSite)(nil), mock.Anything).Return(found, err).Once()
}

// searchErr is the error of a SearchNewConcerts whose answer the test does not
// look at.
func searchErr(_ bool, err error) error { return err }

// expectStatus expects the search to end with status.
func expectStatus(d *concertTestDeps, artistID string, status entity.ConcertSearchStatus) {
	d.concertSearchRepo.EXPECT().UpdateStatus(mock.Anything, artistID, mock.Anything, status).Return(nil).Once()
}

// runAttempt runs one search-concerts run and returns what it started.
func runAttempt(t *testing.T, d *concertTestDeps, in usecase.ConcertSearchAttempt) *inlineFlow {
	t.Helper()
	f := &inlineFlow{}
	_, err := d.uc.RunSearch(context.Background(), f, in)
	require.NoError(t, err)
	return f
}

// runFailingAttempt runs one search-concerts run of a search that ends as
// failed and returns what it started.
func runFailingAttempt(t *testing.T, d *concertTestDeps, in usecase.ConcertSearchAttempt) *inlineFlow {
	t.Helper()
	f := &backoffFlow{}
	_, err := d.uc.RunSearch(context.Background(), f, in)
	require.ErrorIs(t, err, apperr.ErrInternal, "a search that failed is reported")
	return &f.inlineFlow
}

// handedOn returns the number of events handed to the create-from-discovered
// workflows f started.
func handedOn(t *testing.T, f *inlineFlow) int {
	t.Helper()
	n := 0
	for _, start := range f.starts {
		require.Equal(t, usecase.WorkflowCreateFromDiscovered, start.workflow)
		data, ok := start.input.(entity.ConcertDiscoveredData)
		require.True(t, ok)
		n += data.EventCount()
	}
	return n
}

// newShows are two series, a tour of two dates and a single show.
func newShows() []*entity.DiscoveredSeries {
	day := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	return []*entity.DiscoveredSeries{
		{Title: "Tour", Type: entity.SeriesTypeTour, Events: []*entity.DiscoveredEvent{
			{ListedVenueName: "Zepp Haneda", LocalDate: day},
			{ListedVenueName: "Zepp Namba", LocalDate: day.AddDate(0, 0, 2)},
		}},
		{Title: "Show", Type: entity.SeriesTypeSingle, Events: []*entity.DiscoveredEvent{
			{ListedVenueName: "Budokan", LocalDate: day.AddDate(0, 1, 0)},
		}},
	}
}

func TestConcertUseCase_SearchNewConcerts_Starts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/usecase/concert/search-new-concerts "Daily run starts searches and ends"
	t.Run("records each due search as pending and starts it without searching", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		var ids []string
		for i := range 80 {
			artist := searchedArtist()
			artist.ID = fmt.Sprintf("artist-%d", i)
			ids = append(ids, artist.ID)
			d.artistRepo.EXPECT().Get(ctx, artist.ID).Return(artist, nil).Once()
			d.concertSearchRepo.EXPECT().GetByArtistID(ctx, artist.ID).Return(nil, apperr.ErrNotFound).Once()
			d.concertSearchRepo.EXPECT().Upsert(ctx, artist.ID, entity.ConcertSearchStatusPending).Return(testSearchTime, nil).Once()
		}

		// The searcher mock has no expectation: no external search runs here.
		for _, id := range ids {
			require.NoError(t, searchErr(d.uc.SearchNewConcerts(ctx, id, usecase.SearchTriggerDaily)))
		}

		started := d.starts()
		require.Len(t, started, 80)
		first := started[0]
		assert.Equal(t, usecase.WorkflowSearchConcerts, first.workflow)
		assert.Equal(t, fmt.Sprintf("search-concerts:artist-0:%d:1", testSearchTime.UnixMicro()), first.id)
		assert.Equal(t, usecase.ConcertSearchAttempt{ArtistID: "artist-0", SearchTime: testSearchTime, Trigger: usecase.SearchTriggerDaily, Attempt: 1}, first.input)
	})

	t.Run("starts the first attempt on the search queue with a day to end and no delay", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		workflows := ucmocks.NewMockWorkflows(t)
		artist := searchedArtist()
		var options usecase.StartOptions
		workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSearchConcerts, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			RunAndReturn(func(_ context.Context, _, _ string, _ any, opts ...usecase.StartOption) error {
				options = usecase.NewStartOptions(opts...)
				return nil
			}).Once()
		d.artistRepo.EXPECT().Get(ctx, artist.ID).Return(artist, nil).Once()
		d.concertSearchRepo.EXPECT().GetByArtistID(ctx, artist.ID).Return(nil, apperr.ErrNotFound).Once()
		d.concertSearchRepo.EXPECT().Upsert(ctx, artist.ID, entity.ConcertSearchStatusPending).Return(testSearchTime, nil).Once()

		require.NoError(t, searchErr(newUseCaseWithWorkflows(t, d, workflows, nil).SearchNewConcerts(ctx, artist.ID, usecase.SearchTriggerDaily)))

		assert.Equal(t, usecase.StartOptions{Queue: usecase.ConcertSearchQueue, Timeout: 24 * time.Hour}, options)
	})

	// @spec components/usecase/concert/search-new-concerts "Same search started twice"
	t.Run("the same search is started under the same workflow id", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		workflows := ucmocks.NewMockWorkflows(t)
		artist := searchedArtist()
		var ids []string
		workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSearchConcerts, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			RunAndReturn(func(_ context.Context, _, id string, _ any, _ ...usecase.StartOption) error {
				ids = append(ids, id)
				return nil
			}).Twice()
		d.artistRepo.EXPECT().Get(ctx, artist.ID).Return(artist, nil).Twice()
		d.concertSearchRepo.EXPECT().GetByArtistID(ctx, artist.ID).Return(nil, apperr.ErrNotFound).Twice()
		d.concertSearchRepo.EXPECT().Upsert(ctx, artist.ID, entity.ConcertSearchStatusPending).Return(testSearchTime, nil).Twice()
		uc := newUseCaseWithWorkflows(t, d, workflows, nil)

		require.NoError(t, searchErr(uc.SearchNewConcerts(ctx, artist.ID, usecase.SearchTriggerDaily)))
		require.NoError(t, searchErr(uc.SearchNewConcerts(ctx, artist.ID, usecase.SearchTriggerDaily)))

		require.Len(t, ids, 2)
		assert.Equal(t, ids[0], ids[1], "the engine runs one workflow for one id")
	})

	// @spec components/usecase/concert/search-new-concerts "Cannot be started"
	t.Run("fails when the background search cannot be started", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		workflows := ucmocks.NewMockWorkflows(t)
		artist := searchedArtist()
		workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSearchConcerts, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Return(apperr.New(codes.Unavailable, "database down")).Once()
		d.artistRepo.EXPECT().Get(ctx, artist.ID).Return(artist, nil).Once()
		d.concertSearchRepo.EXPECT().GetByArtistID(ctx, artist.ID).Return(nil, apperr.ErrNotFound).Once()
		d.concertSearchRepo.EXPECT().Upsert(ctx, artist.ID, entity.ConcertSearchStatusPending).Return(testSearchTime, nil).Once()

		_, err := newUseCaseWithWorkflows(t, d, workflows, nil).SearchNewConcerts(ctx, artist.ID, usecase.SearchTriggerDaily)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	// @spec components/usecase/concert/search-new-concerts "The pending search cannot be recorded"
	t.Run("fails without starting when the search cannot be recorded", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		d.artistRepo.EXPECT().Get(ctx, artist.ID).Return(artist, nil).Once()
		d.concertSearchRepo.EXPECT().GetByArtistID(ctx, artist.ID).Return(nil, apperr.ErrNotFound).Once()
		d.concertSearchRepo.EXPECT().Upsert(ctx, artist.ID, entity.ConcertSearchStatusPending).Return(time.Time{}, apperr.ErrInternal).Once()

		_, err := d.uc.SearchNewConcerts(ctx, artist.ID, usecase.SearchTriggerDaily)

		assert.ErrorIs(t, err, apperr.ErrInternal)
		assert.Empty(t, d.starts())
	})

	// The strict mock fails the test if the ConcertSearch is written.
	// @spec components/usecase/concert/search-new-concerts "Artist without MBID"
	t.Run("fails an artist without an MBID before recording anything", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		artist.MBID = ""
		d.artistRepo.EXPECT().Get(ctx, artist.ID).Return(artist, nil).Once()
		d.concertSearchRepo.EXPECT().GetByArtistID(ctx, artist.ID).Return(nil, apperr.ErrNotFound).Once()

		_, err := d.uc.SearchNewConcerts(ctx, artist.ID, usecase.SearchTriggerDaily)

		assert.ErrorIs(t, err, apperr.ErrInternal)
		assert.Empty(t, d.starts())
	})

	// @spec components/usecase/concert/search-new-concerts "Represented artist"
	t.Run("an active organizer's artist is not searched", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		organizers := mocks.NewMockOrganizerRepository(t)
		organizers.EXPECT().IsArtistRepresentedByActiveOrganizer(mock.Anything, artist.ID).Return(true, nil).Once()
		d.artistRepo.EXPECT().Get(ctx, artist.ID).Return(artist, nil).Once()

		require.NoError(t, searchErr(newUseCaseWithWorkflows(t, d, d.workflows, organizers).SearchNewConcerts(ctx, artist.ID, usecase.SearchTriggerDaily)))

		assert.Empty(t, d.starts())
	})

	// @spec components/usecase/concert/search-new-concerts "Representation check unavailable"
	t.Run("does not search when the representation check fails", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		organizers := mocks.NewMockOrganizerRepository(t)
		organizers.EXPECT().IsArtistRepresentedByActiveOrganizer(mock.Anything, artist.ID).Return(false, apperr.ErrUnavailable).Once()
		d.artistRepo.EXPECT().Get(ctx, artist.ID).Return(artist, nil).Once()

		_, err := newUseCaseWithWorkflows(t, d, d.workflows, organizers).SearchNewConcerts(ctx, artist.ID, usecase.SearchTriggerDaily)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Empty(t, d.starts())
	})
}

// newUseCaseWithWorkflows is d's use case with workflows and organizers.
func newUseCaseWithWorkflows(t *testing.T, d *concertTestDeps, workflows usecase.Workflows, organizers entity.OrganizerRepository) usecase.ConcertUseCase {
	t.Helper()
	return usecase.NewConcertUseCase(d.artistRepo, d.concertRepo, d.venueRepo, d.seriesRepo, organizers, d.concertSearchRepo, d.concertCandidateRepo,
		d.rejectedConcertRepo, d.searcher, d.areas, workflows, anyConcertMetrics(t), d.analytics, testFreshness, testCallTimeout, 70, time.Now, newTestLogger(t))
}

// The skip rules, on a fake clock.
func TestConcertUseCase_SearchNewConcerts_SkipRules(t *testing.T) {
	t.Parallel()

	const day = 24 * time.Hour
	tests := []struct {
		name string
		// searchedAgo and foundAgo are how long ago the Artist's last search
		// started and last found a concert; foundAgo 0 means never.
		status      entity.ConcertSearchStatus
		searchedAgo time.Duration
		foundAgo    time.Duration
		wantSearch  bool
	}{
		// @spec components/usecase/concert/search-new-concerts "Searched 2 hours ago"
		{name: "Searched 2 hours ago", status: entity.ConcertSearchStatusCompleted, searchedAgo: 2 * time.Hour},
		{name: "completed search older than the freshness window", status: entity.ConcertSearchStatusCompleted, searchedAgo: 25 * time.Hour, foundAgo: 20 * day, wantSearch: true},
		// @spec components/usecase/concert/search-new-concerts "New concert found 3 days ago"
		{name: "New concert found 3 days ago", status: entity.ConcertSearchStatusCompleted, searchedAgo: 30 * time.Hour, foundAgo: 3 * day},
		{name: "found longer ago than the discovery window", status: entity.ConcertSearchStatusCompleted, searchedAgo: 15 * day, foundAgo: 15 * day, wantSearch: true},
		// @spec components/usecase/concert/search-new-concerts "Another search running"
		{name: "Another search running", status: entity.ConcertSearchStatusPending, searchedAgo: 5 * time.Hour},
		// @spec components/usecase/concert/search-new-concerts "Abandoned search"
		{name: "Abandoned search", status: entity.ConcertSearchStatusPending, searchedAgo: 21 * time.Hour, wantSearch: true},
		{name: "pending search started 20 hours ago", status: entity.ConcertSearchStatusPending, searchedAgo: 20 * time.Hour, wantSearch: true},
		// @spec components/usecase/concert/search-new-concerts "Previous search failed"
		{name: "Previous search failed", status: entity.ConcertSearchStatusFailed, searchedAgo: time.Minute, wantSearch: true},
		// @spec components/usecase/concert/search-new-concerts "Quiet artist searched 5 days ago"
		{name: "Quiet artist searched 5 days ago", status: entity.ConcertSearchStatusCompleted, searchedAgo: 5 * day, foundAgo: 40 * day},
		// @spec components/usecase/concert/search-new-concerts "Quiet artist searched 8 days ago"
		{name: "Quiet artist searched 8 days ago", status: entity.ConcertSearchStatusCompleted, searchedAgo: 8 * day, wantSearch: true},
		{name: "never-found artist searched 2 days ago", status: entity.ConcertSearchStatusCompleted, searchedAgo: 2 * day},
		// @spec components/usecase/concert/search-new-concerts "Artist found 20 days ago"
		{name: "Artist found 20 days ago", status: entity.ConcertSearchStatusCompleted, searchedAgo: 5 * day, foundAgo: 20 * day, wantSearch: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				d := newConcertTestDeps(t)
				artist := searchedArtist()
				now := time.Now()
				search := &entity.ConcertSearch{ArtistID: artist.ID, SearchTime: now.Add(-tt.searchedAgo), Status: tt.status}
				if tt.foundAgo > 0 {
					search.LastFindTime = now.Add(-tt.foundAgo)
				}
				d.artistRepo.EXPECT().Get(ctx, artist.ID).Return(artist, nil).Once()
				d.concertSearchRepo.EXPECT().GetByArtistID(ctx, artist.ID).Return(search, nil).Once()
				if tt.wantSearch {
					d.concertSearchRepo.EXPECT().Upsert(ctx, artist.ID, entity.ConcertSearchStatusPending).Return(now, nil).Once()
				}

				require.NoError(t, searchErr(d.uc.SearchNewConcerts(ctx, artist.ID, usecase.SearchTriggerDaily)))

				if tt.wantSearch {
					assert.Len(t, d.starts(), 1)
				} else {
					assert.Empty(t, d.starts())
				}
			})
		})
	}
}

// TestConcertUseCase_SearchNewConcertsOnFirstFollow verifies the discovery
// trigger consumed by the search-first-followed-artist consumer: it searches
// only when the artist has never been searched before (ConcertSearch.GetByArtistID
// NotFound), and is a no-op otherwise.
func TestConcertUseCase_SearchNewConcertsOnFirstFollow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	artist := searchedArtist()

	// @spec components/usecase/concert/search-new-concerts-on-first-follow "Artist never searched"
	t.Run("starts a search of an artist never searched", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		d.concertSearchRepo.EXPECT().CountSince(mock.Anything, mock.Anything).Return(21, nil).Once()
		// Read once for the never-searched check and once by SearchNewConcerts.
		d.concertSearchRepo.EXPECT().GetByArtistID(ctx, artist.ID).Return(nil, apperr.ErrNotFound).Twice()
		d.artistRepo.EXPECT().Get(ctx, artist.ID).Return(artist, nil).Once()
		d.concertSearchRepo.EXPECT().Upsert(ctx, artist.ID, entity.ConcertSearchStatusPending).Return(testSearchTime, nil).Once()

		require.NoError(t, d.uc.SearchNewConcertsOnFirstFollow(ctx, artist.ID))

		started := d.starts()
		require.Len(t, started, 1)
		assert.Equal(t, usecase.SearchTriggerFirstFollow, started[0].input.(usecase.ConcertSearchAttempt).Trigger)
	})

	// @spec components/usecase/concert/search-new-concerts-on-first-follow "Artist searched before"
	t.Run("does nothing for an artist searched before", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		d.concertSearchRepo.EXPECT().GetByArtistID(ctx, artist.ID).Return(&entity.ConcertSearch{
			ArtistID: artist.ID, SearchTime: time.Now().Add(-time.Hour), Status: entity.ConcertSearchStatusCompleted,
		}, nil).Once()

		require.NoError(t, d.uc.SearchNewConcertsOnFirstFollow(ctx, artist.ID))

		assert.Empty(t, d.starts())
	})

	// @spec components/usecase/concert/search-new-concerts-on-first-follow "Search history unreadable"
	t.Run("fails when the search history cannot be read", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		d.concertSearchRepo.EXPECT().GetByArtistID(ctx, artist.ID).Return(nil, apperr.ErrInternal).Once()

		assert.ErrorIs(t, d.uc.SearchNewConcertsOnFirstFollow(ctx, artist.ID), apperr.ErrInternal)
	})

	// @spec components/usecase/concert/search-new-concerts-on-first-follow "Search fails"
	t.Run("fails when SearchNewConcerts fails", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		d.concertSearchRepo.EXPECT().CountSince(mock.Anything, mock.Anything).Return(21, nil).Once()
		d.concertSearchRepo.EXPECT().GetByArtistID(ctx, artist.ID).Return(nil, apperr.ErrNotFound).Twice()
		d.artistRepo.EXPECT().Get(ctx, artist.ID).Return(artist, nil).Once()
		d.concertSearchRepo.EXPECT().Upsert(ctx, artist.ID, entity.ConcertSearchStatusPending).Return(time.Time{}, apperr.ErrInternal).Once()

		assert.ErrorIs(t, d.uc.SearchNewConcertsOnFirstFollow(ctx, artist.ID), apperr.ErrInternal)
	})
}

// TestSearchNewConcerts_EndedArtist shows that an artist whose activity has
// ended is never searched: the mocks carry no expectation for the search
// history, so any further call fails the test.
func TestSearchNewConcerts_EndedArtist(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ended := &entity.Artist{ID: "artist-ended", Name: "SMAP", MBID: "11111111-1111-1111-1111-111111111111", ActivityEnded: true}

	// @spec components/usecase/concert/search-new-concerts "Ended artist"
	t.Run("Ended artist", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		d.artistRepo.EXPECT().Get(mock.Anything, ended.ID).Return(ended, nil).Once()

		require.NoError(t, searchErr(d.uc.SearchNewConcerts(ctx, ended.ID, usecase.SearchTriggerManual)))

		assert.Empty(t, d.starts())
	})

	// @spec components/usecase/concert/search-new-concerts "Ended artist in the daily run"
	t.Run("Ended artist in the daily run", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		d.artistRepo.EXPECT().Get(mock.Anything, ended.ID).Return(ended, nil).Once()

		// No error: the daily run (cmd/job/concert-discovery) counts a failure
		// only for an error, so it moves on to the next artist.
		require.NoError(t, searchErr(d.uc.SearchNewConcerts(ctx, ended.ID, usecase.SearchTriggerDaily)))
	})

	// @spec components/usecase/concert/search-new-concerts "Ended artist followed for the first time"
	t.Run("Ended artist followed for the first time", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		d.concertSearchRepo.EXPECT().CountSince(mock.Anything, mock.Anything).Return(21, nil).Once()
		d.concertSearchRepo.EXPECT().GetByArtistID(mock.Anything, ended.ID).Return(nil, apperr.ErrNotFound).Once()
		d.artistRepo.EXPECT().Get(mock.Anything, ended.ID).Return(ended, nil).Once()

		require.NoError(t, d.uc.SearchNewConcertsOnFirstFollow(ctx, ended.ID))
	})
}

func TestRunSearch_Retries(t *testing.T) {
	t.Parallel()

	// @spec components/usecase/concert/search-new-concerts "Queued until late"
	t.Run("an attempt first able to call 20 hours later does not call and sends no signal on the first attempt", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newConcertTestDeps(t)
			artist := searchedArtist()
			in := firstAttempt(artist, usecase.SearchTriggerDaily)
			time.Sleep(20*time.Hour + 5*time.Minute)
			expectCheck(d, artist, in)
			expectReads(d, artist, nil)
			expectStatus(d, artist.ID, entity.ConcertSearchStatusFailed)

			// The strict searcher mock fails the test if it is called.
			f := runFailingAttempt(t, d, in)

			assert.Empty(t, f.starts)
			assert.Empty(t, d.signals.sent(usecase.EventConcertSearchCompleted))
		})
	})

	t.Run("a late retry ends the search with the last call's error kind", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newConcertTestDeps(t)
			artist := searchedArtist()
			in := firstAttempt(artist, usecase.SearchTriggerDaily)
			in.Attempt, in.LastErrorKind = 5, "deadline_exceeded"
			time.Sleep(21 * time.Hour)
			expectCheck(d, artist, in)
			expectReads(d, artist, nil)
			expectStatus(d, artist.ID, entity.ConcertSearchStatusFailed)

			runFailingAttempt(t, d, in)

			sent := d.signals.sent(usecase.EventConcertSearchCompleted)
			require.Len(t, sent, 1)
			assert.Equal(t, "deadline_exceeded", sent[0]["error_code"])
		})
	})
}

// failingStartFlow runs steps at once and fails every Start with err.
type failingStartFlow struct {
	inlineFlow
	err error
}

// Start implements usecase.Flow.
func (f *failingStartFlow) Start(context.Context, string, string, any, ...usecase.StartOption) error {
	return f.err
}

func TestRunSearch_ChecksAgain(t *testing.T) {
	t.Parallel()

	// @spec components/usecase/concert/search-new-concerts "Represented while waiting"
	t.Run("completes without calling when an organizer came to represent the artist", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		in.Attempt = 3
		organizers := mocks.NewMockOrganizerRepository(t)
		organizers.EXPECT().IsArtistRepresentedByActiveOrganizer(mock.Anything, artist.ID).Return(true, nil).Once()
		expectCheck(d, artist, in)
		expectStatus(d, artist.ID, entity.ConcertSearchStatusCompleted)
		f := &inlineFlow{}

		_, err := newUseCaseWithWorkflows(t, d, d.workflows, organizers).RunSearch(context.Background(), f, in)

		require.NoError(t, err)
		assert.Empty(t, f.starts)
		sent := d.signals.sent(usecase.EventConcertSearchCompleted)
		require.Len(t, sent, 1, "an earlier attempt called the search")
		assert.Equal(t, "nothing_new", sent[0]["outcome"])
	})

	t.Run("completes without a signal when the activity ended before the first call", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		artist.ActivityEnded = true
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		expectCheck(d, artist, in)
		expectStatus(d, artist.ID, entity.ConcertSearchStatusCompleted)

		runAttempt(t, d, in)

		assert.Empty(t, d.signals.sent(usecase.EventConcertSearchCompleted))
	})

	t.Run("does not search when the representation check fails, and leaves the search as it is", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		organizers := mocks.NewMockOrganizerRepository(t)
		organizers.EXPECT().IsArtistRepresentedByActiveOrganizer(mock.Anything, artist.ID).Return(false, apperr.ErrUnavailable).Once()
		expectCheck(d, artist, in)

		// The strict searcher mock fails the test if it is called.
		_, err := newUseCaseWithWorkflows(t, d, d.workflows, organizers).RunSearch(context.Background(), &inlineFlow{}, in)

		assert.ErrorIs(t, err, apperr.ErrUnavailable, "the step's error, which the engine retries")
	})

	// The strict mocks fail the test if the search is called or the
	// ConcertSearch is written.
	// @spec components/usecase/concert/search-new-concerts "Artist read fails for good"
	t.Run("fails and leaves the search as it is when the artist cannot be read for good", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		d.concertSearchRepo.EXPECT().GetByArtistID(mock.Anything, artist.ID).Return(&entity.ConcertSearch{
			ArtistID: artist.ID, SearchTime: in.SearchTime, Status: entity.ConcertSearchStatusPending,
		}, nil).Once()
		d.artistRepo.EXPECT().Get(mock.Anything, artist.ID).Return(nil, apperr.ErrInternal).Once()
		f := &inlineFlow{}

		_, err := d.uc.RunSearch(context.Background(), f, in)

		assert.ErrorIs(t, err, apperr.ErrInternal)
		assert.Empty(t, f.starts, "no further attempt")
	})

	// The strict mocks fail the test if the search is called or the
	// ConcertSearch is written.
	// @spec components/usecase/concert/search-new-concerts "Representation check fails for good"
	t.Run("fails and leaves the search as it is when the representation check fails for good", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		organizers := mocks.NewMockOrganizerRepository(t)
		organizers.EXPECT().IsArtistRepresentedByActiveOrganizer(mock.Anything, artist.ID).Return(false, apperr.ErrInternal).Once()
		expectCheck(d, artist, in)
		f := &inlineFlow{}

		_, err := newUseCaseWithWorkflows(t, d, d.workflows, organizers).RunSearch(context.Background(), f, in)

		assert.ErrorIs(t, err, apperr.ErrInternal)
		assert.Empty(t, f.starts, "no further attempt")
	})

	// The strict mocks fail the test if anything is read further or written.
	// @spec components/usecase/concert/search-new-concerts "Search replaced"
	t.Run("changes nothing when a later search replaced this one", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		d.concertSearchRepo.EXPECT().GetByArtistID(mock.Anything, artist.ID).Return(&entity.ConcertSearch{
			ArtistID: artist.ID, SearchTime: in.SearchTime.Add(time.Hour), Status: entity.ConcertSearchStatusPending,
		}, nil).Once()

		f := runAttempt(t, d, in)

		assert.Empty(t, f.starts)
		assert.Empty(t, d.signals.sent(usecase.EventConcertSearchCompleted))
	})
}

func TestRunSearch_Outcome(t *testing.T) {
	t.Parallel()

	// @spec components/usecase/concert/search-new-concerts "Two series found"
	// @spec components/usecase/concert/search-new-concerts "Productive search"
	t.Run("hands both series on once and records the find", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerFirstFollow)
		expectSearch(d, artist, in, newShows(), nil)
		d.concertSearchRepo.EXPECT().MarkFound(mock.Anything, artist.ID).Return(nil).Once()
		expectStatus(d, artist.ID, entity.ConcertSearchStatusCompleted)

		f := runAttempt(t, d, in)

		require.Len(t, f.starts, 1)
		assert.Equal(t, usecase.WorkflowCreateFromDiscovered, f.starts[0].workflow)
		assert.Equal(t, usecase.ExportedDiscoveryWorkflowID(artist.ID, in.SearchTime), f.starts[0].id)
		// @spec components/usecase/concert/create-from-discovered "Two Artists of one concert found together"
		// The discovery queue runs one batch at a time, so a second Artist's
		// batch waits for this one and sees what it stored.
		assert.Equal(t, usecase.ConcertDiscoveryQueue, f.starts[0].options.Queue)
		assert.Greater(t, f.starts[0].options.Deadline.Year(), 2000, "a run stuck retrying ends and frees the queue")
		assert.Equal(t, 1, usecase.ConcertDiscoveryQueueConcurrency)
		data := f.starts[0].input.(entity.ConcertDiscoveredData)
		assert.Equal(t, artist.ID, data.ArtistID)
		assert.Equal(t, artist.Name, data.ArtistName)
		assert.Len(t, data.Series, 2)
		assert.Equal(t, []usecase.AnalyticsProperties{{
			"artist_id": artist.ID, "trigger": "first_follow", "outcome": "found",
			"series_count": 2, "event_count": 3,
		}}, d.signals.sent(usecase.EventConcertSearchCompleted))
		// A signal the use case sends directly is personless, with a new
		// event id and the time the search ended.
		sent := d.signals.captured(usecase.EventConcertSearchCompleted)
		assert.True(t, sent[0].Personless)
		assert.NotEmpty(t, sent[0].UUID)
		assert.WithinDuration(t, time.Now(), sent[0].Time, time.Minute)
	})

	// The strict ConcertSearch mock fails the test if a find is recorded.
	// @spec components/usecase/concert/search-new-concerts "Nothing new"
	t.Run("starts nothing and completes when every event is known", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		date := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
		hall := "Hall A"
		expectCheck(d, artist, in)
		expectReads(d, artist, []*entity.Concert{{LocalDate: date, ListedVenueName: &hall}})
		d.searcher.EXPECT().Search(mock.Anything, artist, (*entity.OfficialSite)(nil), mock.Anything).Return([]*entity.DiscoveredSeries{{
			Title: "Tour", Events: []*entity.DiscoveredEvent{{ListedVenueName: "Hall A", LocalDate: date}},
		}}, nil).Once()
		expectStatus(d, artist.ID, entity.ConcertSearchStatusCompleted)

		f := runAttempt(t, d, in)

		assert.Empty(t, f.starts)
		assert.Equal(t, []usecase.AnalyticsProperties{{
			"artist_id": artist.ID, "trigger": "daily_run", "outcome": "nothing_new",
			"series_count": 0, "event_count": 0,
		}}, d.signals.sent(usecase.EventConcertSearchCompleted))
	})

	// @spec components/usecase/concert/search-new-concerts "External search fails"
	t.Run("fails at once on a permanent error", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		expectSearch(d, artist, in, nil, apperr.New(codes.PermissionDenied, "spend cap breached"))
		expectStatus(d, artist.ID, entity.ConcertSearchStatusFailed)

		f := runFailingAttempt(t, d, in)

		assert.Empty(t, f.starts, "no further attempt")
		sent := d.signals.sent(usecase.EventConcertSearchCompleted)
		require.Len(t, sent, 1)
		assert.Equal(t, "permission_denied", sent[0]["error_code"])
	})

	// @spec components/usecase/concert/search-new-concerts "Failure without a kind"
	t.Run("reports an error that states no kind as unknown", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		expectSearch(d, artist, in, nil, errors.New("connection reset"))
		expectStatus(d, artist.ID, entity.ConcertSearchStatusFailed)

		runFailingAttempt(t, d, in)

		sent := d.signals.sent(usecase.EventConcertSearchCompleted)
		require.Len(t, sent, 1)
		assert.Equal(t, "failed", sent[0]["outcome"])
		assert.Equal(t, "unknown", sent[0]["error_code"])
	})

	// @spec components/usecase/concert/search-new-concerts "Cannot be started"
	t.Run("fails the search when CreateFromDiscovered cannot be started", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		expectSearch(d, artist, in, newShows(), nil)
		expectStatus(d, artist.ID, entity.ConcertSearchStatusFailed)

		_, err := d.uc.RunSearch(context.Background(), &failingStartFlow{err: apperr.New(codes.Unavailable, "database down")}, in)

		require.ErrorIs(t, err, apperr.ErrInternal, "a search that failed is reported")
		sent := d.signals.sent(usecase.EventConcertSearchCompleted)
		require.Len(t, sent, 1)
		assert.Equal(t, "failed", sent[0]["outcome"])
		assert.Equal(t, "unavailable", sent[0]["error_code"])
		assert.Equal(t, 0, sent[0]["event_count"])
	})

	// The strict mocks fail the test if the search is recorded as ended.
	t.Run("leaves a cancelled start to the engine", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		expectSearch(d, artist, in, newShows(), nil)
		cancelled := apperr.New(codes.Canceled, "workflow cancelled")

		_, err := d.uc.RunSearch(context.Background(), &failingStartFlow{err: cancelled}, in)

		assert.ErrorIs(t, err, apperr.ErrCanceled)
	})

	t.Run("a transient read failure is the step's error and calls nothing", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		expectCheck(d, artist, in)
		d.artistRepo.EXPECT().Get(mock.Anything, artist.ID).Return(nil, apperr.ErrUnavailable).Once()

		_, err := d.uc.RunSearch(context.Background(), &inlineFlow{}, in)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("any other read failure fails the search without a signal", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		expectCheck(d, artist, in)
		d.artistRepo.EXPECT().Get(mock.Anything, artist.ID).Return(nil, apperr.ErrInternal).Once()
		expectStatus(d, artist.ID, entity.ConcertSearchStatusFailed)

		runFailingAttempt(t, d, in)

		assert.Empty(t, d.signals.sent(usecase.EventConcertSearchCompleted))
	})

	// ConcertSearch.UpdateStatus leaves a later search alone, so the end names
	// the search it ends.
	// @spec components/usecase/concert/search-new-concerts "Replaced while the last call ran"
	t.Run("ends only its own search", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerFirstFollow)
		expectSearch(d, artist, in, nil, nil)
		d.concertSearchRepo.EXPECT().UpdateStatus(mock.Anything, artist.ID, in.SearchTime, entity.ConcertSearchStatusCompleted).Return(nil).Once()

		runAttempt(t, d, in)

		assert.Len(t, d.signals.sent(usecase.EventConcertSearchCompleted), 1)
	})

	// @spec components/usecase/concert/search-new-concerts "Status write fails for a moment"
	t.Run("tries a transient failure to write the status again before reporting", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		expectSearch(d, artist, in, nil, nil)
		d.concertSearchRepo.EXPECT().UpdateStatus(mock.Anything, artist.ID, in.SearchTime, entity.ConcertSearchStatusCompleted).
			Return(apperr.ErrUnavailable).Once()
		f := newReplayFlow()

		_, err := d.uc.RunSearch(context.Background(), f, in)

		require.ErrorIs(t, err, apperr.ErrUnavailable, "the step's error, which the engine retries")
		assert.Empty(t, d.signals.sent(usecase.EventConcertSearchCompleted))

		expectStatus(d, artist.ID, entity.ConcertSearchStatusCompleted)
		_, err = d.uc.RunSearch(context.Background(), f, in)

		require.NoError(t, err)
		assert.Len(t, d.signals.sent(usecase.EventConcertSearchCompleted), 1)
	})

	t.Run("a permanent failure to write the status ends the run with it", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		expectSearch(d, artist, in, nil, nil)
		d.concertSearchRepo.EXPECT().UpdateStatus(mock.Anything, artist.ID, in.SearchTime, entity.ConcertSearchStatusCompleted).
			Return(apperr.ErrInternal).Once()

		_, err := d.uc.RunSearch(context.Background(), &inlineFlow{}, in)

		assert.ErrorIs(t, err, apperr.ErrInternal)
		assert.Empty(t, d.signals.sent(usecase.EventConcertSearchCompleted))
	})

	// The strict mocks fail the test if the search is recorded as ended.
	t.Run("a search cut short by the run's cancellation is not an outcome", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		expectCheck(d, artist, in)
		expectReads(d, artist, nil)
		d.searcher.EXPECT().Search(mock.Anything, artist, (*entity.OfficialSite)(nil), mock.Anything).
			RunAndReturn(func(context.Context, *entity.Artist, *entity.OfficialSite, time.Time) ([]*entity.DiscoveredSeries, error) {
				cancel()
				return nil, apperr.New(codes.Canceled, "caller's context ended")
			}).Once()

		_, err := d.uc.RunSearch(ctx, &inlineFlow{}, in)

		assert.ErrorIs(t, err, apperr.ErrCanceled)
	})

	t.Run("a status write cut short by the run's cancellation records nothing", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		expectSearch(d, artist, in, nil, nil)
		d.concertSearchRepo.EXPECT().UpdateStatus(mock.Anything, artist.ID, in.SearchTime, entity.ConcertSearchStatusCompleted).
			RunAndReturn(func(context.Context, string, time.Time, entity.ConcertSearchStatus) error {
				cancel()
				return context.Canceled
			}).Once()

		_, err := d.uc.RunSearch(ctx, &inlineFlow{}, in)

		assert.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, d.signals.sent(usecase.EventConcertSearchCompleted))
	})

	// A permanent failure alerts; a busy search that is tried again does not
	// even warn.
	for _, tt := range []struct {
		name  string
		err   error
		level string
	}{
		{name: "logs a permanent failure at ERROR", err: apperr.New(codes.FailedPrecondition, "credits depleted"), level: "ERROR"},
		// A reached spending cap keeps the ResourceExhausted code of every 429
		// and still alerts: only Unavailable and DeadlineExceeded are transient.
		{name: "logs a reached spending cap at ERROR", err: apperr.New(codes.ResourceExhausted, "monthly spending cap reached"), level: "ERROR"},
		{name: "logs a busy answer at INFO", err: apperr.New(codes.Unavailable, "busy"), level: "INFO"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := newConcertTestDeps(t)
			artist := searchedArtist()
			in := firstAttempt(artist, usecase.SearchTriggerDaily)
			expectSearch(d, artist, in, nil, tt.err)
			d.concertSearchRepo.EXPECT().UpdateStatus(mock.Anything, artist.ID, in.SearchTime, entity.ConcertSearchStatusFailed).Return(nil).Maybe()
			var logs bytes.Buffer
			logger, err := logging.New(logging.WithWriter(&logs), logging.WithFormat(logging.FormatJSON))
			require.NoError(t, err)
			uc := usecase.NewConcertUseCase(d.artistRepo, d.concertRepo, d.venueRepo, d.seriesRepo, nil, d.concertSearchRepo, d.concertCandidateRepo,
				d.rejectedConcertRepo, d.searcher, d.areas, d.workflows, anyConcertMetrics(t), nil, testFreshness, testCallTimeout, 70, time.Now, logger)

			_, err = uc.RunSearch(context.Background(), &inlineFlow{}, in)

			// A busy answer fails the search step, which the runtime tries
			// again; a permanent one ends the run as failed.
			if tt.level == "ERROR" {
				require.ErrorIs(t, err, apperr.ErrInternal)
			} else {
				require.ErrorIs(t, err, apperr.ErrUnavailable)
			}
			assert.Contains(t, logs.String(), `"level":"`+tt.level+`"`)
			if tt.level != "ERROR" {
				assert.NotContains(t, logs.String(), `"level":"ERROR"`)
			}
		})
	}

	// A resumed run must not search, hand on or record twice.
	t.Run("a run resumed after the search step does not call the search again", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		artist := searchedArtist()
		in := firstAttempt(artist, usecase.SearchTriggerDaily)
		expectSearch(d, artist, in, newShows(), nil)
		d.concertSearchRepo.EXPECT().MarkFound(mock.Anything, artist.ID).Return(nil).Once()
		expectStatus(d, artist.ID, entity.ConcertSearchStatusCompleted)
		f := newReplayFlow()
		f.stopAt = "record-end"

		_, err := d.uc.RunSearch(context.Background(), f, in)
		require.ErrorIs(t, err, errStopped)
		f.stopAt = ""
		_, err = d.uc.RunSearch(context.Background(), f, in)

		require.NoError(t, err)
		assert.Len(t, d.signals.sent(usecase.EventConcertSearchCompleted), 1)
	})
}

func TestRunSearch_DiscoveryNotRecorded(t *testing.T) {
	t.Parallel()
	d := newConcertTestDeps(t)
	artist := searchedArtist()
	in := firstAttempt(artist, usecase.SearchTriggerDaily)
	expectSearch(d, artist, in, newShows(), nil)
	d.concertSearchRepo.EXPECT().MarkFound(mock.Anything, artist.ID).Return(apperr.ErrUnavailable).Once()

	// The search still ends, so it does not stay pending.
	expectStatus(d, artist.ID, entity.ConcertSearchStatusCompleted)

	_, err := d.uc.RunSearch(context.Background(), &inlineFlow{}, in)

	assert.ErrorIs(t, err, apperr.ErrUnavailable)
}

// handOnCase runs one attempt whose search answers scraped, against existing
// concerts and pending candidate keys, and asserts how many events are handed
// on.
func handOnCase(t *testing.T, existing []*entity.Concert, pending []entity.ConcertCandidateDedupKey, scraped []*entity.DiscoveredSeries, want int) {
	t.Helper()
	handOnRejectedCase(t, existing, pending, nil, scraped, want)
}

// handOnRejectedCase is handOnCase with the Artist's RejectedConcert entries.
func handOnRejectedCase(t *testing.T, existing []*entity.Concert, pending []entity.ConcertCandidateDedupKey, rejected []*entity.RejectedConcert, scraped []*entity.DiscoveredSeries, want int) {
	t.Helper()
	d := newConcertTestDeps(t)
	artist := searchedArtist()
	in := firstAttempt(artist, usecase.SearchTriggerDaily)
	expectCheck(d, artist, in)
	d.artistRepo.EXPECT().Get(mock.Anything, artist.ID).Return(artist, nil).Once()
	d.artistRepo.EXPECT().GetOfficialSite(mock.Anything, artist.ID).Return(nil, apperr.ErrNotFound).Once()
	// The upcoming Concerts are read at the instant the search runs from.
	var listedAt time.Time
	d.concertRepo.EXPECT().ListUpcomingByArtist(mock.Anything, artist.ID, mock.Anything).
		Run(func(_ context.Context, _ string, now time.Time) { listedAt = now }).
		Return(existing, nil).Once()
	d.concertCandidateRepo.EXPECT().ListPendingDedupKeysByArtist(mock.Anything, artist.ID).Return(pending, nil).Once()
	d.rejectedConcertRepo.EXPECT().ListByArtist(mock.Anything, artist.ID).Return(rejected, nil).Once()
	d.searcher.EXPECT().Search(mock.Anything, artist, (*entity.OfficialSite)(nil),
		mock.MatchedBy(func(now time.Time) bool { return !listedAt.IsZero() && now.Equal(listedAt) })).Return(scraped, nil).Once()
	expectStatus(d, artist.ID, entity.ConcertSearchStatusCompleted)
	// A hand-on records last_find_time; nothing handed on records none.
	if want > 0 {
		d.concertSearchRepo.EXPECT().MarkFound(mock.Anything, artist.ID).Return(nil).Once()
	}

	f := runAttempt(t, d, in)

	assert.Equal(t, want, handedOn(t, f))
}

// TestSearchNewConcerts_Deduplication verifies that a search correctly
// deduplicates scraped series against existing DB records via
// entity.FilterNewSeries, aligned with the events physical natural key
// (venue_id, local_event_date, start_time). start_time disambiguates
// asymmetrically: two differing known starts are distinct shows (昼夜2公演),
// an unknown-start event is dropped when anything is already known at that
// (date, venue), and a known-start event passes when only an unknown-start
// row exists (so the creation path can fill it).
func TestSearchNewConcerts_Deduplication(t *testing.T) {
	t.Parallel()
	concertDate := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

	startUTC := todAt(18, 0)

	type testCase struct {
		name            string
		existing        []*entity.Concert
		scraped         []*entity.DiscoveredSeries
		wantNewConcerts int // 0 = all deduped (no publish), >0 = event published with N events
	}

	tests := []testCase{
		// ── Cases where dedup SHOULD filter (wantNewConcerts = 0) ──

		{
			name: "same date, same start_time — deduped",
			existing: []*entity.Concert{
				{ID: "c1", LocalDate: concertDate, StartTime: startUTC, ListedVenueName: new("Zepp Tokyo")},
			},
			scraped: []*entity.DiscoveredSeries{
				{
					Title: "Concert A", Type: entity.SeriesTypeSingle, SourceURL: "https://example.com",
					Events: []*entity.DiscoveredEvent{{ListedVenueName: "Zepp Tokyo", LocalDate: concertDate, StartTime: startUTC}},
				},
			},
			wantNewConcerts: 0,
		},
		{
			name: "same date, scraped nil start_time — deduped",
			existing: []*entity.Concert{
				{ID: "c1", LocalDate: concertDate, StartTime: startUTC, ListedVenueName: new("Zepp Tokyo")},
			},
			scraped: []*entity.DiscoveredSeries{
				{
					Title: "Concert A", Type: entity.SeriesTypeSingle, SourceURL: "https://example.com",
					Events: []*entity.DiscoveredEvent{{ListedVenueName: "Zepp Tokyo", LocalDate: concertDate}},
				},
			},
			wantNewConcerts: 0,
		},
		{
			// Existing row has no published start_time; the scrape now carries one.
			// This is the FILL case: it MUST pass the filter so the creation path
			// can fill the announced time onto the existing row rather than being
			// silently dropped here (an unknown-start row does not absorb a known
			// start). The creation path then UPSERT-dedups it onto that row.
			name: "same date, existing nil start_time, scraped has start_time — passes for fill",
			existing: []*entity.Concert{
				{ID: "c1", LocalDate: concertDate, StartTime: nil, ListedVenueName: new("Zepp Tokyo")},
			},
			scraped: []*entity.DiscoveredSeries{
				{
					Title: "Concert A", Type: entity.SeriesTypeSingle, SourceURL: "https://example.com",
					Events: []*entity.DiscoveredEvent{{ListedVenueName: "Zepp Tokyo", LocalDate: concertDate, StartTime: startUTC}},
				},
			},
			wantNewConcerts: 1,
		},
		{
			name: "both nil start_time, same date — deduped",
			existing: []*entity.Concert{
				{ID: "c1", LocalDate: concertDate, StartTime: nil, ListedVenueName: new("Zepp Tokyo")},
			},
			scraped: []*entity.DiscoveredSeries{
				{
					Title: "Concert A", Type: entity.SeriesTypeSingle, SourceURL: "https://example.com",
					Events: []*entity.DiscoveredEvent{{ListedVenueName: "Zepp Tokyo", LocalDate: concertDate}},
				},
			},
			wantNewConcerts: 0,
		},
		{
			// Within-batch dedup: two events within the same series at the same venue/date.
			// The second (unknown-start) is dropped because a known-start entry was already
			// marked for that (date, venue) in the same batch.
			name:     "within-batch dedup: two events at same venue/date",
			existing: nil,
			scraped: []*entity.DiscoveredSeries{
				{
					Title: "Concert A", Type: entity.SeriesTypeSingle, SourceURL: "https://example.com/a",
					Events: []*entity.DiscoveredEvent{
						{ListedVenueName: "Zepp Tokyo", LocalDate: concertDate, StartTime: startUTC},
						// unknown-start duplicate of the same (date, venue) — absorbed
						{ListedVenueName: "Zepp Tokyo", LocalDate: concertDate},
					},
				},
			},
			wantNewConcerts: 1, // second is intra-batch duplicate
		},
		{
			// FilterNewSeries' key is (date, listedVenueName) aligned with the events
			// natural key (series_id, local_event_date, venue_id) — same date at a
			// different venue is a legitimate separate event and MUST NOT be deduplicated.
			name: "same date, different venue — NOT deduped (venue in key)",
			existing: []*entity.Concert{
				{ID: "c1", LocalDate: concertDate, StartTime: nil, ListedVenueName: new("Zepp Tokyo")},
			},
			scraped: []*entity.DiscoveredSeries{
				{
					Title: "Festival B", Type: entity.SeriesTypeSingle, SourceURL: "https://example.com",
					Events: []*entity.DiscoveredEvent{{ListedVenueName: "Tokyo Dome", LocalDate: concertDate}},
				},
			},
			wantNewConcerts: 1,
		},

		// ── Cases where dedup should NOT filter (wantNewConcerts > 0) ──

		{
			name: "different date — distinct concerts",
			existing: []*entity.Concert{
				{ID: "c1", LocalDate: concertDate, StartTime: startUTC, ListedVenueName: new("Zepp Tokyo")},
			},
			scraped: []*entity.DiscoveredSeries{
				{
					Title: "Concert Day 2", Type: entity.SeriesTypeSingle, SourceURL: "https://example.com",
					Events: []*entity.DiscoveredEvent{{ListedVenueName: "Zepp Tokyo", LocalDate: concertDate.AddDate(0, 0, 1), StartTime: startUTC}},
				},
			},
			wantNewConcerts: 1,
		},
		// @spec components/usecase/concert/search-new-concerts "Already in the catalog"
		{
			name: "mixed batch: one matches existing date, one is genuinely new date",
			existing: []*entity.Concert{
				{ID: "c1", LocalDate: concertDate, StartTime: startUTC, ListedVenueName: new("Zepp Tokyo")},
			},
			scraped: []*entity.DiscoveredSeries{
				{
					// existing — deduped away
					Title: "Existing Concert", Type: entity.SeriesTypeSingle, SourceURL: "https://example.com/old",
					Events: []*entity.DiscoveredEvent{{ListedVenueName: "Zepp Tokyo", LocalDate: concertDate}},
				},
				{
					// genuinely new
					Title: "New Concert", Type: entity.SeriesTypeSingle, SourceURL: "https://example.com/new",
					Events: []*entity.DiscoveredEvent{{ListedVenueName: "Tokyo Dome", LocalDate: concertDate.AddDate(0, 0, 7)}},
				},
			},
			wantNewConcerts: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			handOnCase(t, tt.existing, nil, tt.scraped, tt.wantNewConcerts)
		})
	}
}

// TestSearchNewConcerts_CandidateDedup verifies that concerts already pending in
// concert_candidates are excluded from the discovery batch so they are not
// re-staged, and that a listing the rejection log holds is left out while a
// corrected one is not.
func TestSearchNewConcerts_CandidateDedup(t *testing.T) {
	t.Parallel()

	date := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	show := func(title, venue string, start *entity.TimeOfDay) *entity.DiscoveredSeries {
		return &entity.DiscoveredSeries{
			Title: title, Type: entity.SeriesTypeSingle, SourceURL: "https://example.com/" + title,
			Events: []*entity.DiscoveredEvent{{ListedVenueName: venue, LocalDate: date, StartTime: start}},
		}
	}
	pendingAt := func(venue string) []entity.ConcertCandidateDedupKey {
		return []entity.ConcertCandidateDedupKey{{LocalDate: date, ListedVenueName: venue}}
	}

	t.Run("leaves out a concert matching a pending candidate key", func(t *testing.T) {
		t.Parallel()
		handOnCase(t, nil, pendingAt("Zepp Tokyo"),
			[]*entity.DiscoveredSeries{show("pending", "Zepp Tokyo", nil), show("new", "Osaka Hall", nil)}, 1)
	})

	// The pending candidate was captured under the canonical venue name; this
	// search drifted to a prefixed spelling of the same venue.
	t.Run("matches a drifted venue name to a pending candidate key", func(t *testing.T) {
		t.Parallel()
		handOnCase(t, nil, pendingAt("フェスティバルホール"),
			[]*entity.DiscoveredSeries{show("drifted", "大阪・フェスティバルホール", nil), show("new", "Osaka Hall", nil)}, 1)
	})

	// The strict ConcertCandidate mock fails the test if the pending candidate
	// is refreshed.
	// @spec components/usecase/concert/search-new-concerts "Pending review at another start time"
	t.Run("drops an event pending review at the same date and venue at another start time", func(t *testing.T) {
		t.Parallel()
		handOnCase(t, nil, pendingAt("Zepp Haneda"),
			[]*entity.DiscoveredSeries{show("evening", "Zepp Haneda", todAt(18, 0))}, 0)
	})

	// @spec components/usecase/concert/search-new-concerts "Known show listed with one under review"
	t.Run("hands on neither a known show nor one under review on the same date", func(t *testing.T) {
		t.Parallel()
		known := "Zepp Haneda"
		both := show("day", known, todAt(17, 0))
		both.Events = append(both.Events, &entity.DiscoveredEvent{ListedVenueName: known, LocalDate: date, StartTime: todAt(19, 0)})
		handOnCase(t, []*entity.Concert{{LocalDate: date, ListedVenueName: &known, StartTime: todAt(17, 0)}},
			pendingAt(known), []*entity.DiscoveredSeries{both}, 0)
	})

	rejectedAt := func(venue string, start *entity.TimeOfDay) []*entity.RejectedConcert {
		return []*entity.RejectedConcert{{ArtistID: searchedArtist().ID, LocalDate: date, ListedVenueName: venue, StartTime: start}}
	}

	// @spec components/usecase/concert/search-new-concerts "Previously rejected"
	t.Run("leaves out the same listing as a rejected concert", func(t *testing.T) {
		t.Parallel()
		handOnRejectedCase(t, nil, nil, rejectedAt("【振替公演】仙台GIGS", todAt(19, 0)),
			[]*entity.DiscoveredSeries{show("rejected", "【振替公演】仙台GIGS", todAt(19, 0)), show("new", "Osaka Hall", nil)}, 1)
	})

	// @spec components/usecase/concert/search-new-concerts "Rejected listing corrected"
	t.Run("hands on a rejected listing that now has a start time", func(t *testing.T) {
		t.Parallel()
		handOnRejectedCase(t, nil, nil, rejectedAt("Zepp Tokyo", nil),
			[]*entity.DiscoveredSeries{show("corrected", "Zepp Tokyo", todAt(19, 0))}, 1)
	})
}

func TestDiscoveryWorkflowID(t *testing.T) {
	t.Parallel()

	assert.Equal(t, usecase.ExportedDiscoveryWorkflowID("artist-1", testSearchTime), usecase.ExportedDiscoveryWorkflowID("artist-1", testSearchTime),
		"one search names one workflow")
	assert.NotEqual(t, usecase.ExportedDiscoveryWorkflowID("artist-1", testSearchTime), usecase.ExportedDiscoveryWorkflowID("artist-1", testSearchTime.Add(time.Hour)),
		"a later search names a new one")
}

// The signal of a search is sent under an id recorded before, so a send that is
// repeated after a stop is the one event the analytics service keeps.
//
// @spec components/usecase/concert/search-new-concerts "Productive search"
func TestRunSearch_SignalKeepsItsID(t *testing.T) {
	t.Parallel()
	d := newConcertTestDeps(t)
	artist := searchedArtist()
	in := firstAttempt(artist, usecase.SearchTriggerFirstFollow)
	expectSearch(d, artist, in, newShows(), nil)
	d.concertSearchRepo.EXPECT().MarkFound(mock.Anything, artist.ID).Return(nil).Once()
	expectStatus(d, artist.ID, entity.ConcertSearchStatusCompleted)
	f := newReplayFlow()
	f.stopAt = "report the outcome"

	_, stopped := d.uc.RunSearch(context.Background(), f, in)
	require.ErrorIs(t, stopped, errStopped)
	require.Empty(t, d.signals.captured(usecase.EventConcertSearchCompleted), "stopped before the send")
	f.stopAt = ""
	_, err := d.uc.RunSearch(context.Background(), f, in)

	require.NoError(t, err)
	sent := d.signals.captured(usecase.EventConcertSearchCompleted)
	require.Len(t, sent, 1)
	var mark struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(f.recorded["mark the signal"], &mark))
	assert.Equal(t, mark.ID, sent[0].UUID, "the id was recorded before the send")
}

// backoffFlow retries a step that fails with Unavailable or DeadlineExceeded as
// the workflow runtime does: it waits the step's first interval, doubling up
// to an hour, and gives up after the step's tries.
type backoffFlow struct {
	inlineFlow
	waits []time.Duration
}

func (f *backoffFlow) Step(ctx context.Context, _ string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	o := usecase.NewStepOptions(opts...)
	wait := o.RetryInterval
	for try := 1; ; try++ {
		out, err := fn(ctx)
		transient := errors.Is(err, apperr.ErrUnavailable) || errors.Is(err, apperr.ErrDeadlineExceeded)
		if !transient || try == o.MaxTries {
			return out, err
		}
		f.waits = append(f.waits, wait)
		time.Sleep(wait)
		wait = min(2*wait, time.Hour)
	}
}

func (f *backoffFlow) Transaction(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	return f.Step(ctx, name, fn, opts...)
}

// A busy search is tried again by its own step, not by a new run.
//
// @spec components/usecase/concert/search-new-concerts "Service busy for 3 hours"
func TestRunSearch_StepRetriesABusySearch(t *testing.T) {
	t.Parallel()
	busy := apperr.New(codes.Unavailable, "busy")
	setup := func(d *concertTestDeps, artist *entity.Artist, in usecase.ConcertSearchAttempt, answer func(elapsed time.Duration) ([]*entity.DiscoveredSeries, error)) {
		d.concertSearchRepo.EXPECT().GetByArtistID(mock.Anything, artist.ID).Return(&entity.ConcertSearch{
			ArtistID: artist.ID, SearchTime: in.SearchTime, Status: entity.ConcertSearchStatusPending,
		}, nil)
		d.artistRepo.EXPECT().Get(mock.Anything, artist.ID).Return(artist, nil)
		d.artistRepo.EXPECT().GetOfficialSite(mock.Anything, artist.ID).Return(nil, apperr.ErrNotFound)
		d.concertRepo.EXPECT().ListUpcomingByArtist(mock.Anything, artist.ID, mock.Anything).Return(nil, nil)
		d.concertCandidateRepo.EXPECT().ListPendingDedupKeysByArtist(mock.Anything, artist.ID).Return(nil, nil)
		d.rejectedConcertRepo.EXPECT().ListByArtist(mock.Anything, artist.ID).Return(nil, nil)
		d.searcher.EXPECT().Search(mock.Anything, artist, (*entity.OfficialSite)(nil), mock.Anything).
			RunAndReturn(func(context.Context, *entity.Artist, *entity.OfficialSite, time.Time) ([]*entity.DiscoveredSeries, error) {
				elapsed := time.Since(in.SearchTime)
				require.Less(t, elapsed, 20*time.Hour, "no call 20 hours or more after the search time")
				return answer(elapsed)
			})
	}

	t.Run("completes once the service answers", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newConcertTestDeps(t)
			artist := searchedArtist()
			in := firstAttempt(artist, usecase.SearchTriggerDaily)
			setup(d, artist, in, func(elapsed time.Duration) ([]*entity.DiscoveredSeries, error) {
				if elapsed < 3*time.Hour {
					return nil, busy
				}
				return newShows(), nil
			})
			expectStatus(d, artist.ID, entity.ConcertSearchStatusCompleted)
			d.concertSearchRepo.EXPECT().MarkFound(mock.Anything, artist.ID).Return(nil).Once()
			f := &backoffFlow{}

			_, err := d.uc.RunSearch(context.Background(), f, in)

			require.NoError(t, err)
			m := time.Minute
			assert.Equal(t, []time.Duration{m, 2 * m, 4 * m, 8 * m, 16 * m, 32 * m, 60 * m, 60 * m}, f.waits)
			assert.Equal(t, 3, handedOn(t, &f.inlineFlow))
			sent := d.signals.sent(usecase.EventConcertSearchCompleted)
			require.Len(t, sent, 1, "one signal for the whole search")
			assert.Equal(t, "found", sent[0]["outcome"])
		})
	})

	// @spec components/usecase/concert/search-new-concerts "Service busy for a whole day"
	t.Run("fails when still busy once the window has passed", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newConcertTestDeps(t)
			artist := searchedArtist()
			in := firstAttempt(artist, usecase.SearchTriggerDaily)
			setup(d, artist, in, func(time.Duration) ([]*entity.DiscoveredSeries, error) { return nil, busy })
			expectStatus(d, artist.ID, entity.ConcertSearchStatusFailed)
			f := &backoffFlow{}

			_, err := d.uc.RunSearch(context.Background(), f, in)

			assert.ErrorIs(t, err, apperr.ErrInternal, "a search that failed is reported")
			assert.Empty(t, f.starts, "no further run starts")
			assert.Equal(t, []usecase.AnalyticsProperties{{
				"artist_id": artist.ID, "trigger": "daily_run", "outcome": "failed",
				"series_count": 0, "event_count": 0, "error_code": "unavailable",
			}}, d.signals.sent(usecase.EventConcertSearchCompleted))
		})
	})

	// The workflow is cancelled 24 hours after it starts and then writes nothing,
	// so a search still trying to read by then would stay pending.
	//
	// @spec components/usecase/concert/search-new-concerts "Read fails for a whole day"
	t.Run("fails when a read before the call still fails once the window has passed", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newConcertTestDeps(t)
			artist := searchedArtist()
			in := firstAttempt(artist, usecase.SearchTriggerDaily)
			d.concertSearchRepo.EXPECT().GetByArtistID(mock.Anything, artist.ID).Return(&entity.ConcertSearch{
				ArtistID: artist.ID, SearchTime: in.SearchTime, Status: entity.ConcertSearchStatusPending,
			}, nil)
			d.artistRepo.EXPECT().Get(mock.Anything, artist.ID).Return(artist, nil)
			d.artistRepo.EXPECT().GetOfficialSite(mock.Anything, artist.ID).Return(nil, apperr.ErrNotFound)
			d.concertRepo.EXPECT().ListUpcomingByArtist(mock.Anything, artist.ID, mock.Anything).Return(nil, busy)
			expectStatus(d, artist.ID, entity.ConcertSearchStatusFailed)
			f := &backoffFlow{}

			_, err := d.uc.RunSearch(context.Background(), f, in)

			assert.ErrorIs(t, err, apperr.ErrInternal, "a search that failed is reported")
			assert.Less(t, time.Since(in.SearchTime), 24*time.Hour, "ended before the workflow is cancelled")
			assert.Empty(t, d.signals.sent(usecase.EventConcertSearchCompleted), "Concert.Search was never called")
		})
	})

	t.Run("reports the last call's error kind when reads fail after it until the window has passed", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newConcertTestDeps(t)
			artist := searchedArtist()
			in := firstAttempt(artist, usecase.SearchTriggerDaily)
			d.concertSearchRepo.EXPECT().GetByArtistID(mock.Anything, artist.ID).Return(&entity.ConcertSearch{
				ArtistID: artist.ID, SearchTime: in.SearchTime, Status: entity.ConcertSearchStatusPending,
			}, nil)
			d.artistRepo.EXPECT().Get(mock.Anything, artist.ID).Return(artist, nil)
			d.artistRepo.EXPECT().GetOfficialSite(mock.Anything, artist.ID).Return(nil, apperr.ErrNotFound)
			d.concertRepo.EXPECT().ListUpcomingByArtist(mock.Anything, artist.ID, mock.Anything).Return(nil, nil).Once()
			d.concertRepo.EXPECT().ListUpcomingByArtist(mock.Anything, artist.ID, mock.Anything).Return(nil, busy)
			d.concertCandidateRepo.EXPECT().ListPendingDedupKeysByArtist(mock.Anything, artist.ID).Return(nil, nil)
			d.rejectedConcertRepo.EXPECT().ListByArtist(mock.Anything, artist.ID).Return(nil, nil)
			d.searcher.EXPECT().Search(mock.Anything, artist, (*entity.OfficialSite)(nil), mock.Anything).
				Return(nil, apperr.New(codes.DeadlineExceeded, "too slow")).Once()
			expectStatus(d, artist.ID, entity.ConcertSearchStatusFailed)

			_, err := d.uc.RunSearch(context.Background(), &backoffFlow{}, in)

			assert.ErrorIs(t, err, apperr.ErrInternal, "a search that failed is reported")
			sent := d.signals.sent(usecase.EventConcertSearchCompleted)
			require.Len(t, sent, 1)
			assert.Equal(t, "deadline_exceeded", sent[0]["error_code"])
		})
	})

	// @spec components/usecase/concert/search-new-concerts "Permanent failure is reported"
	t.Run("a permanent failure fails the search and is reported", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newConcertTestDeps(t)
			artist := searchedArtist()
			in := firstAttempt(artist, usecase.SearchTriggerDaily)
			refused := apperr.New(codes.InvalidArgument, "the search input was refused")
			setup(d, artist, in, func(time.Duration) ([]*entity.DiscoveredSeries, error) { return nil, refused })
			expectStatus(d, artist.ID, entity.ConcertSearchStatusFailed)

			f := &backoffFlow{}
			_, err := d.uc.RunSearch(context.Background(), f, in)

			assert.Error(t, err, "the workflow ends with a failure, which is reported for an admin")
			assert.Empty(t, f.waits, "a permanent failure is not tried again")
			assert.Empty(t, f.starts, "no further run starts")
		})
	})

	// @spec components/usecase/concert/search-new-concerts "Search failed"
	t.Run("a deadline of the search fails with that kind and no message", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newConcertTestDeps(t)
			artist := searchedArtist()
			in := firstAttempt(artist, usecase.SearchTriggerDaily)
			deadline := apperr.New(codes.DeadlineExceeded, "caller's context ended during the gemini concert search")
			setup(d, artist, in, func(time.Duration) ([]*entity.DiscoveredSeries, error) { return nil, deadline })
			expectStatus(d, artist.ID, entity.ConcertSearchStatusFailed)

			f := &backoffFlow{}
			_, err := d.uc.RunSearch(context.Background(), f, in)

			require.ErrorIs(t, err, apperr.ErrInternal, "a search that failed is reported")
			assert.Empty(t, f.starts)
			sent := d.signals.sent(usecase.EventConcertSearchCompleted)
			require.Len(t, sent, 1)
			assert.Equal(t, "failed", sent[0]["outcome"])
			assert.Equal(t, "deadline_exceeded", sent[0]["error_code"])
			for key, value := range sent[0] {
				assert.NotContains(t, fmt.Sprint(value), "caller's context", "property %s carries the message", key)
			}
		})
	})
}

// A follow starts a search only while fewer than 70 Artists were searched in
// the last 24 hours.
func TestConcertUseCase_SearchNewConcertsOnFirstFollow_Limit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/usecase/concert/search-new-concerts-on-first-follow "New fan"
	t.Run("every follow of a new fan starts its search", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		searched := 21
		d.concertSearchRepo.EXPECT().CountSince(mock.Anything, mock.MatchedBy(func(since time.Time) bool {
			return time.Since(since) >= 24*time.Hour && time.Since(since) < 25*time.Hour
		})).RunAndReturn(func(context.Context, time.Time) (int, error) { return searched, nil }).Times(25)
		for i := range 25 {
			artist := searchedArtist()
			artist.ID = fmt.Sprintf("artist-%d", i)
			d.concertSearchRepo.EXPECT().GetByArtistID(ctx, artist.ID).Return(nil, apperr.ErrNotFound).Twice()
			d.artistRepo.EXPECT().Get(ctx, artist.ID).Return(artist, nil).Once()
			d.concertSearchRepo.EXPECT().Upsert(ctx, artist.ID, entity.ConcertSearchStatusPending).Return(testSearchTime, nil).Once()

			require.NoError(t, d.uc.SearchNewConcertsOnFirstFollow(ctx, artist.ID))
			searched++
		}

		assert.Len(t, d.starts(), 25)
	})

	// @spec components/usecase/concert/search-new-concerts-on-first-follow "Many searches already"
	t.Run("leaves the artist to the daily run after 70 searches", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		d.concertSearchRepo.EXPECT().GetByArtistID(ctx, "artist-1").Return(nil, apperr.ErrNotFound).Once()
		d.concertSearchRepo.EXPECT().CountSince(mock.Anything, mock.Anything).Return(70, nil).Once()
		// No Upsert expectation: the artist stays never searched.

		require.NoError(t, d.uc.SearchNewConcertsOnFirstFollow(ctx, "artist-1"))

		assert.Empty(t, d.starts())
	})

	// @spec components/usecase/concert/search-new-concerts-on-first-follow "Number of searches unreadable"
	t.Run("fails when the searches cannot be counted", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		d.concertSearchRepo.EXPECT().GetByArtistID(ctx, "artist-1").Return(nil, apperr.ErrNotFound).Once()
		d.concertSearchRepo.EXPECT().CountSince(mock.Anything, mock.Anything).Return(0, apperr.ErrInternal).Once()

		assert.ErrorIs(t, d.uc.SearchNewConcertsOnFirstFollow(ctx, "artist-1"), apperr.ErrInternal)
		assert.Empty(t, d.starts())
	})
}
