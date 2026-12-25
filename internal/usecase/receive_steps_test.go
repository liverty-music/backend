package usecase_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// The receivers that ask another service about an artist record its answer as a
// step of its own, so a worker that stops after the answer asks only once. Each
// test stops the worker before the step that stores and takes the run up again.

func TestArtistUseCase_RunVerifyMBID_AsksOnce(t *testing.T) {
	t.Parallel()
	d := newArtistTestDeps(t)
	// Every expectation of a lookup is for one call.
	d.repo.EXPECT().Get(anyCtx, "artist-1").Return(unverifiedPenthouse(), nil).Once()
	d.idManager.EXPECT().GetArtist(anyCtx, ukBand).Return(&entity.Artist{Name: "Penthouse", MBID: ukBand}, nil).Once()
	d.expectNamesakes(ukBand, jpBand)
	d.expectWellKnown([]string{ukBand, jpBand}, jpBand)
	d.idManager.EXPECT().GetArtist(anyCtx, jpBand).Return(&entity.Artist{
		Name: "PENTHOUSE", MBID: jpBand, ActivityEnded: true, KnownNames: []string{"ペントハウス"},
	}, nil).Once()
	flow := newReplayFlow()
	flow.stopAt = "store the decision"

	require.ErrorIs(t, d.uc.RunVerifyMBID(context.Background(), flow, "artist-1"), errStopped)

	flow.stopAt = ""
	d.repo.EXPECT().VerifyMBID(anyCtx, "artist-1", ukBand, jpBand, "PENTHOUSE", true, []string{"ペントハウス"}).Return(true, nil).Once()
	require.NoError(t, d.uc.RunVerifyMBID(context.Background(), flow, "artist-1"))
}

func TestArtistImageSyncUseCase_RunSyncArtistImage_AsksOnce(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]*entity.Fanart{"images found": sampleFanart(), "no image": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newArtistImageSyncTestDeps(t)
			d.imageResolver.EXPECT().ResolveImages(anyCtx, jpBand).Return(answer, nil).Once()
			flow := newReplayFlow()
			flow.stopAt = "store the images"

			require.ErrorIs(t, d.uc.RunSyncArtistImage(context.Background(), flow, "artist-1", jpBand), errStopped)

			flow.stopAt = ""
			d.artistRepo.EXPECT().UpdateFanart(anyCtx, "artist-1", jpBand, answer, refreshNow).Return(nil).Once()
			require.NoError(t, d.uc.RunSyncArtistImage(context.Background(), flow, "artist-1", jpBand))
		})
	}
}

func TestArtistImageSyncUseCase_RunSyncArtistImage_WithoutMBID(t *testing.T) {
	t.Parallel()
	d := newArtistImageSyncTestDeps(t)
	assert.NoError(t, d.uc.RunSyncArtistImage(context.Background(), newReplayFlow(), "artist-1", ""))
}

// discoverRun is a run of the search for one artist of a tracked concert.
type discoverRun struct {
	*discoveryMocks
	uc  usecase.TicketSaleDiscoveryUseCase
	now time.Time
	// logs is what the use case logs.
	logs *bytes.Buffer
}

func newDiscoverRun(t *testing.T) *discoverRun {
	t.Helper()
	m := newDiscoveryMocks(t)
	now := time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)
	r := &discoverRun{discoveryMocks: m, now: now, logs: &bytes.Buffer{}}
	r.uc = r.useCase(t, nil)
	return r
}

// useCase returns the usecase over the mocks of r, reporting to analytics when
// it is given.
func (r *discoverRun) useCase(t *testing.T, analytics usecase.AnalyticsClient) usecase.TicketSaleDiscoveryUseCase {
	t.Helper()
	logger, err := logging.New(logging.WithWriter(r.logs), logging.WithFormat(logging.FormatJSON))
	require.NoError(t, err)
	return usecase.NewTicketSaleDiscoveryUseCase(r.concertRepo, r.artistRepo, r.salesRepo,
		r.searchRepo, r.journeyRepo, r.searcher, analytics, func() time.Time { return r.now }, logger)
}

// asks makes the performer need a search, times times.
func (r *discoverRun) asks(artistID string, times int) {
	seriesID := "series-" + artistID
	r.artistRepo.EXPECT().Get(mock.Anything, artistID).Return(&entity.Artist{ID: artistID, Name: artistID}, nil).Times(times)
	r.concertRepo.EXPECT().ListUpcomingByArtist(mock.Anything, artistID, mock.Anything).
		Return([]*entity.Concert{upcomingConcert(seriesID, "Tour", r.now.AddDate(0, 1, 0))}, nil).Times(times)
	r.journeyRepo.EXPECT().ListUserIDsTrackingSeries(mock.Anything, seriesID).
		Return([]*entity.SeriesTracker{{UserID: "fan-1", EventID: "event-1"}}, nil).Times(times)
	r.salesRepo.EXPECT().ListBySeries(mock.Anything, seriesID).Return(nil, nil).Times(times)
	r.searchRepo.EXPECT().ListBySeries(mock.Anything, []string{seriesID}).Return(nil, nil).Times(times)
	r.artistRepo.EXPECT().GetOfficialSite(mock.Anything, artistID).Return(&entity.OfficialSite{ArtistID: artistID, URL: "https://" + artistID}, nil).Times(times)
}

// answers makes one search for the performer return sale or err.
func (r *discoverRun) answers(artistID string, sale *entity.DiscoveredTicketSale, err error) {
	var found []*entity.DiscoveredTicketSale
	if sale != nil {
		found = append(found, sale)
	}
	r.searcher.EXPECT().SearchPublishedSales(mock.Anything, mock.MatchedBy(func(in *entity.PublishedSaleSearchInput) bool { return in.ArtistID == artistID })).
		Return(found, err).Once()
}

// stores expects the sale and the search of the performer to be stored once.
func (r *discoverRun) stores(artistID string, sale *entity.DiscoveredTicketSale) {
	r.salesRepo.EXPECT().UpsertDiscovered(mock.Anything, sale, mock.Anything).Return("sale", entity.UpsertOutcomeInserted, nil).Once()
	r.searchRepo.EXPECT().Record(mock.Anything, []string{"series-" + artistID}, r.now).Return(nil).Once()
}

func (r *discoverRun) sale(artistID string) *entity.DiscoveredTicketSale {
	return &entity.DiscoveredTicketSale{
		SeriesID: "series-" + artistID, Method: entity.TicketSaleMethodLottery,
		SaleStartTime: r.now.AddDate(0, 0, 7), SaleEndTime: r.now.AddDate(0, 0, 14),
	}
}

func TestTicketSaleDiscoveryUseCase_RunDiscoverOnTracking(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tracking := func(setBy entity.TicketJourneySetBy) *entity.TicketJourney {
		return &entity.TicketJourney{EventID: "event-1", Status: entity.TicketJourneyStatusTracking, StatusSetBy: setBy}
	}

	// @spec components/usecase/ticket-sale/discover-on-tracking "Fan starts tracking"
	// @spec components/usecase/ticket-sale/discover-on-tracking "Tracking inferred from the calendar"
	t.Run("the run for the performers starts, in order of the first artist", func(t *testing.T) {
		t.Parallel()
		r := newDiscoverRun(t)
		r.concertRepo.EXPECT().ListByIDs(mock.Anything, []string{"event-1"}).Return([]*entity.Concert{{
			ID: "event-1", Artists: []*entity.Artist{{ID: "first"}, {ID: "second"}},
		}}, nil).Twice()
		for _, setBy := range []entity.TicketJourneySetBy{entity.TicketJourneySetByFan, entity.TicketJourneySetByInference} {
			flow := &inlineFlow{}

			require.NoError(t, r.uc.RunDiscoverOnTracking(ctx, flow, "announcement-1", tracking(setBy)))

			require.Len(t, flow.starts, 1)
			s := flow.starts[0]
			assert.Equal(t, usecase.WorkflowDiscoverTicketSales, s.workflow)
			assert.Equal(t, "discover-ticket-sales:announcement-1:first", s.id)
			assert.Equal(t, usecase.TicketSaleDiscovery{RequestID: "announcement-1", ArtistIDs: []string{"first", "second"}}, s.input)
			assert.Equal(t, usecase.TicketSaleSearchQueue, s.options.Queue)
			assert.Equal(t, "first", s.options.PartitionKey)
		}
	})

	// @spec components/usecase/ticket-sale/discover-on-tracking "Event that is not a concert"
	t.Run("an event that is not a concert starts nothing", func(t *testing.T) {
		t.Parallel()
		r := newDiscoverRun(t)
		r.concertRepo.EXPECT().ListByIDs(mock.Anything, []string{"event-1"}).Return(nil, nil).Once()
		flow := &inlineFlow{}
		require.NoError(t, r.uc.RunDiscoverOnTracking(ctx, flow, "announcement-1", tracking(entity.TicketJourneySetByFan)))
		assert.Empty(t, flow.starts)
	})

	// @spec components/usecase/ticket-sale/discover-on-tracking "Concert cannot be read"
	t.Run("a concert that cannot be read fails with Unavailable", func(t *testing.T) {
		t.Parallel()
		r := newDiscoverRun(t)
		r.concertRepo.EXPECT().ListByIDs(mock.Anything, []string{"event-1"}).Return(nil, apperr.New(codes.Unavailable, "no database")).Once()
		flow := &inlineFlow{}
		require.ErrorIs(t, r.uc.RunDiscoverOnTracking(ctx, flow, "announcement-1", tracking(entity.TicketJourneySetByFan)), apperr.ErrUnavailable)
		assert.Empty(t, flow.starts)
	})

	// @spec components/usecase/ticket-sale/discover-on-tracking "Other status"
	t.Run("a journey that is not Tracking starts nothing", func(t *testing.T) {
		t.Parallel()
		r := newDiscoverRun(t)
		flow := &inlineFlow{}
		require.NoError(t, r.uc.RunDiscoverOnTracking(ctx, flow, "announcement-1", &entity.TicketJourney{EventID: "event-1", Status: entity.TicketJourneyStatusPaid}))
		assert.Empty(t, flow.starts)
	})
}

func TestTicketSaleDiscoveryUseCase_RunDiscover(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := usecase.TicketSaleDiscovery{RequestID: "announcement-1", ArtistIDs: []string{"first"}}

	// @spec components/usecase/ticket-sale/discover-on-tracking "Series never searched"
	// @spec components/usecase/ticket-sale/discover-for-artist "Run started by tracking"
	t.Run("a series never searched is searched at once and reported", func(t *testing.T) {
		t.Parallel()
		r := newDiscoverRun(t)
		analytics := ucmocks.NewMockAnalyticsClient(t)
		signals := captureAnalytics(analytics, nil)
		r.uc = r.useCase(t, analytics)
		r.asks("first", 1)
		r.answers("first", r.sale("first"), nil)
		r.stores("first", r.sale("first"))

		_, err := r.uc.RunDiscover(ctx, newReplayFlow(), in)

		require.NoError(t, err)
		assert.Equal(t, []usecase.AnalyticsProperties{{
			"artist_id":      "first",
			"trigger":        "tracking",
			"outcome":        "completed",
			"series_count":   1,
			"returned_count": 1,
			"new_count":      1,
		}}, signals.sent(usecase.EventTicketSaleSearchCompleted))
	})

	// @spec components/usecase/ticket-sale/discover-on-tracking "Series searched three days ago"
	// @spec components/usecase/ticket-sale/discover-on-tracking "Retry after a recorded search"
	t.Run("a series searched recently is not searched again", func(t *testing.T) {
		t.Parallel()
		r := newDiscoverRun(t)
		r.artistRepo.EXPECT().Get(mock.Anything, "first").Return(&entity.Artist{ID: "first", Name: "first"}, nil).Once()
		r.concertRepo.EXPECT().ListUpcomingByArtist(mock.Anything, "first", mock.Anything).
			Return([]*entity.Concert{upcomingConcert("series-first", "Tour", r.now.AddDate(0, 1, 0))}, nil).Once()
		r.tracked("series-first", true)
		r.sales("series-first")
		r.searches([]string{"series-first"}, &entity.TicketSaleSearch{SeriesID: "series-first", SearchTime: r.now.AddDate(0, 0, -3)})

		_, err := r.uc.RunDiscover(ctx, newReplayFlow(), in)

		require.NoError(t, err)
	})

	t.Run("an artist whose activity has ended is not searched", func(t *testing.T) {
		t.Parallel()
		r := newDiscoverRun(t)
		r.artistRepo.EXPECT().Get(mock.Anything, "first").Return(&entity.Artist{ID: "first", Name: "first", ActivityEnded: true}, nil).Once()

		_, err := r.uc.RunDiscover(ctx, newReplayFlow(), in)

		require.NoError(t, err)
	})

	t.Run("a worker stopped after the answer searches once", func(t *testing.T) {
		t.Parallel()
		r := newDiscoverRun(t)
		r.asks("first", 1)
		r.answers("first", r.sale("first"), nil)
		flow := newReplayFlow()
		flow.stopAt = "store the sales"
		_, err := r.uc.RunDiscover(ctx, flow, in)
		require.ErrorIs(t, err, errStopped)

		flow.stopAt = ""
		r.stores("first", r.sale("first"))
		_, err = r.uc.RunDiscover(ctx, flow, in)
		require.NoError(t, err)
	})

	t.Run("a sale the database cannot take now is stored later, without another search", func(t *testing.T) {
		t.Parallel()
		r := newDiscoverRun(t)
		r.asks("first", 1)
		r.answers("first", r.sale("first"), nil)
		r.salesRepo.EXPECT().UpsertDiscovered(mock.Anything, r.sale("first"), mock.Anything).
			Return("", entity.UpsertOutcomeSkipped, apperr.New(codes.Unavailable, "no database")).Once()
		flow := newReplayFlow()
		_, err := r.uc.RunDiscover(ctx, flow, in)
		require.ErrorIs(t, err, apperr.ErrUnavailable, "the search is not recorded")
		assert.Contains(t, r.logs.String(), `"level":"WARN"`)
		assert.NotContains(t, r.logs.String(), `"level":"ERROR"`, "the step is tried again")

		r.stores("first", r.sale("first"))
		_, err = r.uc.RunDiscover(ctx, flow, in)
		require.NoError(t, err)
	})

	failures := map[string]struct {
		// fails makes the discovery for the first performer end with err.
		fails func(r *discoverRun, err error)
		err   error
		next  bool
	}{
		"reading fails": {err: apperr.New(codes.Internal, "broken query"), next: true, fails: func(r *discoverRun, err error) {
			r.artistRepo.EXPECT().Get(mock.Anything, "first").Return(nil, err).Once()
		}},
		"storing fails": {err: apperr.New(codes.Internal, "broken query"), next: true, fails: func(r *discoverRun, err error) {
			r.asks("first", 1)
			r.answers("first", nil, nil)
			r.searchRepo.EXPECT().Record(mock.Anything, mock.Anything, mock.Anything).Return(err).Once()
		}},
		"the run is cancelled": {err: apperr.New(codes.Canceled, "cancelled"), fails: func(r *discoverRun, err error) {
			r.artistRepo.EXPECT().Get(mock.Anything, "first").Return(nil, err).Once()
		}},
		"another execution owns the run": {err: apperr.New(codes.Aborted, "conflict"), fails: func(r *discoverRun, err error) {
			r.artistRepo.EXPECT().Get(mock.Anything, "first").Return(nil, err).Once()
		}},
	}
	for name, tt := range failures {
		t.Run("the next performer when "+name, func(t *testing.T) {
			t.Parallel()
			r := newDiscoverRun(t)
			tt.fails(r, tt.err)
			flow := &inlineFlow{}

			_, err := r.uc.RunDiscover(ctx, flow, usecase.TicketSaleDiscovery{RequestID: "announcement-1", ArtistIDs: []string{"first", "second", "third"}})

			require.ErrorIs(t, err, tt.err, "the failure of the first is reported")
			if !tt.next {
				assert.Empty(t, flow.starts)
				return
			}
			require.Len(t, flow.starts, 1)
			assert.Equal(t, usecase.TicketSaleDiscovery{RequestID: "announcement-1", ArtistIDs: []string{"second", "third"}}, flow.starts[0].input)
		})
	}

	t.Run("a stop while the daily job searches is no error", func(t *testing.T) {
		t.Parallel()
		r := newDiscoverRun(t)
		r.asks("first", 1)
		stopping, stop := context.WithCancel(ctx)
		r.searcher.EXPECT().SearchPublishedSales(mock.Anything, mock.Anything).
			RunAndReturn(func(context.Context, *entity.PublishedSaleSearchInput) ([]*entity.DiscoveredTicketSale, error) {
				stop()
				return nil, apperr.Wrap(context.Canceled, codes.Canceled, "request")
			}).Once()

		artist, err := r.artistRepo.Get(ctx, "first")
		require.NoError(t, err)
		_, err = r.uc.DiscoverForArtist(stopping, artist)

		require.ErrorIs(t, err, context.Canceled)
		assert.NotContains(t, r.logs.String(), `"level":"ERROR"`)
	})

	t.Run("a stop while a sale is stored is no error", func(t *testing.T) {
		t.Parallel()
		r := newDiscoverRun(t)
		r.asks("first", 1)
		r.answers("first", r.sale("first"), nil)
		stopping, stop := context.WithCancel(ctx)
		r.salesRepo.EXPECT().UpsertDiscovered(mock.Anything, mock.Anything, mock.Anything).
			RunAndReturn(func(context.Context, *entity.DiscoveredTicketSale, time.Time) (entity.TicketSaleID, entity.UpsertOutcome, error) {
				stop()
				return "", entity.UpsertOutcomeSkipped, apperr.Wrap(context.Canceled, codes.Canceled, "query")
			}).Once()

		_, err := r.uc.RunDiscover(stopping, newReplayFlow(), in)

		require.ErrorIs(t, err, context.Canceled)
		assert.NotContains(t, r.logs.String(), `"level":"ERROR"`)
	})

	// Two artists of one Series store its sales at the same time; the same order
	// keeps their transactions from waiting for each other.
	t.Run("the sales are stored in one order", func(t *testing.T) {
		t.Parallel()
		r := newDiscoverRun(t)
		r.asks("first", 1)
		var found []*entity.DiscoveredTicketSale
		for _, seriesID := range []string{"s2", "s1"} {
			for _, day := range []int{9, 7} {
				found = append(found, &entity.DiscoveredTicketSale{SeriesID: seriesID, Method: entity.TicketSaleMethodLottery, SaleStartTime: r.now.AddDate(0, 0, day)})
			}
		}
		r.searcher.EXPECT().SearchPublishedSales(mock.Anything, mock.Anything).Return(found, nil).Once()
		var stored []string
		r.salesRepo.EXPECT().UpsertDiscovered(mock.Anything, mock.Anything, mock.Anything).
			RunAndReturn(func(_ context.Context, s *entity.DiscoveredTicketSale, _ time.Time) (entity.TicketSaleID, entity.UpsertOutcome, error) {
				stored = append(stored, s.SeriesID+" "+s.SaleStartTime.Format(time.DateOnly))
				return "sale", entity.UpsertOutcomeInserted, nil
			}).Times(4)
		r.searchRepo.EXPECT().Record(mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()

		_, err := r.uc.RunDiscover(ctx, newReplayFlow(), in)
		require.NoError(t, err)
		assert.Equal(t, []string{"s1 2026-11-08", "s1 2026-11-10", "s2 2026-11-08", "s2 2026-11-10"}, stored)
	})
}
