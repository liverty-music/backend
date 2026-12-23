package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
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

// trackingRun is a run of the search that follows a Tracking of a concert with
// two performers, each of whom needs a search over a series of their own.
type trackingRun struct {
	*discoveryMocks
	uc      usecase.TicketSaleDiscoveryUseCase
	journey *entity.TicketJourney
	now     time.Time
}

func newTrackingRun(t *testing.T) *trackingRun {
	t.Helper()
	m := newDiscoveryMocks(t)
	now := time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)
	r := &trackingRun{discoveryMocks: m, now: now, journey: &entity.TicketJourney{UserID: "fan-1", EventID: "event-1", Status: entity.TicketJourneyStatusTracking}}
	r.uc = usecase.NewTicketSaleDiscoveryUseCase(m.concertRepo, m.artistRepo, m.salesRepo, m.searchRepo, m.journeyRepo, m.searcher, nil, func() time.Time { return now }, newTestLogger(t))
	m.concertRepo.EXPECT().ListByIDs(mock.Anything, []string{"event-1"}).Return([]*entity.Concert{{
		ID: "event-1", Artists: []*entity.Artist{{ID: "first"}, {ID: "second"}},
	}}, nil).Once()
	return r
}

// asks makes the performer need a search, times times.
func (r *trackingRun) asks(artistID string, times int) {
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
func (r *trackingRun) answers(artistID string, sale *entity.DiscoveredTicketSale, err error) {
	var found []*entity.DiscoveredTicketSale
	if sale != nil {
		found = append(found, sale)
	}
	r.searcher.EXPECT().SearchPublishedSales(mock.Anything, mock.MatchedBy(func(in *entity.PublishedSaleSearchInput) bool { return in.ArtistID == artistID })).
		Return(found, err).Once()
}

// stores expects the sale and the search of the performer to be stored once.
func (r *trackingRun) stores(artistID string, sale *entity.DiscoveredTicketSale) {
	r.salesRepo.EXPECT().UpsertDiscovered(mock.Anything, sale, mock.Anything).Return("sale", entity.UpsertOutcomeInserted, nil).Once()
	r.searchRepo.EXPECT().Record(mock.Anything, []string{"series-" + artistID}, r.now).Return(nil).Once()
}

func (r *trackingRun) sale(artistID string) *entity.DiscoveredTicketSale {
	return &entity.DiscoveredTicketSale{
		SeriesID: "series-" + artistID, Method: entity.TicketSaleMethodLottery,
		SaleStartTime: r.now.AddDate(0, 0, 7), SaleEndTime: r.now.AddDate(0, 0, 14),
	}
}

func TestTicketSaleDiscoveryUseCase_RunDiscoverOnTracking(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("a worker stopped after the answer searches once", func(t *testing.T) {
		t.Parallel()
		r := newTrackingRun(t)
		r.asks("first", 1)
		r.answers("first", r.sale("first"), nil)
		flow := newReplayFlow()
		flow.stopAt = "store the sales of first"
		require.ErrorIs(t, r.uc.RunDiscoverOnTracking(ctx, flow, r.journey), errStopped)

		flow.stopAt = ""
		r.stores("first", r.sale("first"))
		r.asks("second", 1)
		r.answers("second", r.sale("second"), nil)
		r.stores("second", r.sale("second"))
		require.NoError(t, r.uc.RunDiscoverOnTracking(ctx, flow, r.journey))
	})

	t.Run("a failed search for the second performer does not repeat the first", func(t *testing.T) {
		t.Parallel()
		r := newTrackingRun(t)
		r.asks("first", 1)
		r.answers("first", r.sale("first"), nil)
		r.stores("first", r.sale("first"))
		r.asks("second", 2)
		r.answers("second", nil, apperr.New(codes.Internal, "refused"))
		flow := newReplayFlow()
		require.ErrorIs(t, r.uc.RunDiscoverOnTracking(ctx, flow, r.journey), apperr.ErrInternal)

		r.answers("second", r.sale("second"), nil)
		r.stores("second", r.sale("second"))
		require.NoError(t, r.uc.RunDiscoverOnTracking(ctx, flow, r.journey))
	})

	t.Run("a sale the database cannot take now is stored later, without another search", func(t *testing.T) {
		t.Parallel()
		r := newTrackingRun(t)
		r.asks("first", 1)
		r.answers("first", r.sale("first"), nil)
		r.salesRepo.EXPECT().UpsertDiscovered(mock.Anything, r.sale("first"), mock.Anything).
			Return("", entity.UpsertOutcomeSkipped, apperr.New(codes.Unavailable, "no database")).Once()
		flow := newReplayFlow()
		require.ErrorIs(t, r.uc.RunDiscoverOnTracking(ctx, flow, r.journey), apperr.ErrUnavailable, "the search is not recorded")

		r.stores("first", r.sale("first"))
		flow.stopAt = "search the sales of second"
		require.ErrorIs(t, r.uc.RunDiscoverOnTracking(ctx, flow, r.journey), errStopped)
	})

	t.Run("a journey that is not Tracking searches nothing", func(t *testing.T) {
		t.Parallel()
		m := newDiscoveryMocks(t)
		uc := usecase.NewTicketSaleDiscoveryUseCase(m.concertRepo, m.artistRepo, m.salesRepo, m.searchRepo, m.journeyRepo, m.searcher, nil, time.Now, newTestLogger(t))
		assert.NoError(t, uc.RunDiscoverOnTracking(ctx, newReplayFlow(), &entity.TicketJourney{EventID: "event-1", Status: entity.TicketJourneyStatusPaid}))
	})
}
