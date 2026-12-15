package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const trackedEventID = "event-tracked"

func trackingJourney(status entity.TicketJourneyStatus, setBy entity.TicketJourneySetBy) *entity.TicketJourney {
	return &entity.TicketJourney{UserID: "fan-1", EventID: trackedEventID, Status: status, StatusSetBy: setBy}
}

// concertOf is the concert of the tracked event, performed by artists.
func concertOf(artists ...*entity.Artist) *entity.Concert {
	return &entity.Concert{ID: trackedEventID, Artists: artists}
}

// artistRead expects the read of each artist by id that DiscoverOnTracking
// makes before it searches for the artist.
func (m *discoveryMocks) artistRead(artists ...*entity.Artist) {
	for _, a := range artists {
		m.artistRepo.EXPECT().Get(mock.Anything, a.ID).Return(a, nil).Once()
	}
}

func (m *discoveryMocks) concertByID(cs ...*entity.Concert) {
	m.concertRepo.EXPECT().ListByIDs(mock.Anything, []string{trackedEventID}).Return(cs, nil).Once()
}

func TestTicketSaleDiscoveryUseCase_DiscoverOnTracking(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)
	newUC := func(m *discoveryMocks, analytics usecase.AnalyticsClient) usecase.TicketSaleDiscoveryUseCase {
		return usecase.NewTicketSaleDiscoveryUseCase(m.concertRepo, m.artistRepo, m.salesRepo, m.searchRepo, m.journeyRepo,
			m.searcher, analytics, func() time.Time { return now }, newTestLogger(t))
	}
	series := []string{"series-a"}

	// @spec components/usecase/ticket-sale/discover-on-tracking "Fan starts tracking"
	// @spec components/usecase/ticket-sale/discover-on-tracking "Series never searched"
	t.Run("series never searched is searched at once", func(t *testing.T) {
		t.Parallel()
		m := newDiscoveryMocks(t)
		m.concertByID(concertOf(discoveryArtist))
		m.artistRead(discoveryArtist)
		m.concerts(upcomingConcert("series-a", "Tour A", now.AddDate(0, 1, 0)))
		m.tracked("series-a", true)
		m.sales("series-a")
		m.searches(series)
		m.officialSite()
		found := &entity.DiscoveredTicketSale{SeriesID: "series-a", Method: entity.TicketSaleMethodFirstCome, SaleStartTime: now.AddDate(0, 0, 3)}
		m.search(series, []*entity.DiscoveredTicketSale{found}, nil)
		m.salesRepo.EXPECT().UpsertDiscovered(mock.Anything, found, mock.Anything).Return(entity.TicketSaleID("sale-1"), entity.UpsertOutcomeInserted, nil).Once()
		m.record(series, nil)
		analytics := ucmocks.NewMockAnalyticsClient(t)
		signals := captureAnalytics(analytics, nil)

		err := newUC(m, analytics).DiscoverOnTracking(context.Background(), trackingJourney(entity.TicketJourneyStatusTracking, entity.TicketJourneySetByFan))
		require.NoError(t, err)

		sent := signals.sent(usecase.EventTicketSaleSearchCompleted)
		require.Len(t, sent, 1)
		assert.Equal(t, "tracking", sent[0]["trigger"])
		assert.Equal(t, 1, sent[0]["new_count"])
	})

	// @spec components/usecase/ticket-sale/discover-on-tracking "Tracking inferred from the calendar"
	t.Run("tracking set by inference starts discovery", func(t *testing.T) {
		t.Parallel()
		m := newDiscoveryMocks(t)
		m.concertByID(concertOf(discoveryArtist))
		m.artistRead(discoveryArtist)
		m.concerts()

		err := newUC(m, nil).DiscoverOnTracking(context.Background(), trackingJourney(entity.TicketJourneyStatusTracking, entity.TicketJourneySetByInference))
		require.NoError(t, err)
	})

	// @spec components/usecase/ticket-sale/discover-on-tracking "Other status"
	t.Run("other status does nothing", func(t *testing.T) {
		t.Parallel()
		m := newDiscoveryMocks(t) // no expectation: any repository call fails the test

		err := newUC(m, nil).DiscoverOnTracking(context.Background(), trackingJourney(entity.TicketJourneyStatusApplied, entity.TicketJourneySetByFan))
		require.NoError(t, err)
	})

	// @spec components/usecase/ticket-sale/discover-on-tracking "Series searched three days ago"
	// @spec components/usecase/ticket-sale/discover-on-tracking "Retry after a recorded search"
	t.Run("series searched recently is not searched again", func(t *testing.T) {
		t.Parallel()
		m := newDiscoveryMocks(t)
		m.concertByID(concertOf(discoveryArtist))
		m.artistRead(discoveryArtist)
		m.concerts(upcomingConcert("series-a", "Tour A", now.AddDate(0, 1, 0)))
		m.tracked("series-a", true)
		m.sales("series-a")
		m.searches(series, &entity.TicketSaleSearch{SeriesID: "series-a", SearchTime: now.Add(-3 * 24 * time.Hour)})

		err := newUC(m, nil).DiscoverOnTracking(context.Background(), trackingJourney(entity.TicketJourneyStatusTracking, entity.TicketJourneySetByFan))
		require.NoError(t, err)
	})

	// @spec components/usecase/ticket-sale/discover-on-tracking "Two performers"
	t.Run("two performers run one after the other", func(t *testing.T) {
		t.Parallel()
		m := newDiscoveryMocks(t)
		a := &entity.Artist{ID: "artist-a", Name: "A"}
		b := &entity.Artist{ID: "artist-b", Name: "B"}
		m.concertByID(concertOf(a, b))
		m.artistRead(a, b)
		var order []string
		for _, artist := range []*entity.Artist{a, b} {
			m.concertRepo.EXPECT().ListUpcomingByArtist(mock.Anything, artist.ID, mock.Anything).
				RunAndReturn(func(context.Context, string, time.Time) ([]*entity.Concert, error) {
					order = append(order, artist.ID)
					return nil, nil
				}).Once()
		}

		err := newUC(m, nil).DiscoverOnTracking(context.Background(), trackingJourney(entity.TicketJourneyStatusTracking, entity.TicketJourneySetByFan))
		require.NoError(t, err)
		assert.Equal(t, []string{"artist-a", "artist-b"}, order)
	})

	// DiscoverForArtist skips an artist whose activity has ended; the artist
	// DiscoverOnTracking passes is read, because a concert's performers do not
	// say whether it has.
	t.Run("artist whose activity has ended is not searched", func(t *testing.T) {
		t.Parallel()
		m := newDiscoveryMocks(t)
		ended := &entity.Artist{ID: "artist-ended", Name: "Ended", ActivityEnded: true}
		m.concertByID(concertOf(&entity.Artist{ID: ended.ID, Name: ended.Name}))
		m.artistRead(ended)

		err := newUC(m, nil).DiscoverOnTracking(context.Background(), trackingJourney(entity.TicketJourneyStatusTracking, entity.TicketJourneySetByFan))
		require.NoError(t, err)
	})

	// @spec components/usecase/ticket-sale/discover-on-tracking "Event that is not a concert"
	t.Run("event that is not a concert", func(t *testing.T) {
		t.Parallel()
		m := newDiscoveryMocks(t)
		m.concertByID()

		err := newUC(m, nil).DiscoverOnTracking(context.Background(), trackingJourney(entity.TicketJourneyStatusTracking, entity.TicketJourneySetByFan))
		require.NoError(t, err)
	})

	// @spec components/usecase/ticket-sale/discover-on-tracking "Search fails"
	t.Run("search failure is returned", func(t *testing.T) {
		t.Parallel()
		m := newDiscoveryMocks(t)
		m.concertByID(concertOf(discoveryArtist))
		m.artistRead(discoveryArtist)
		m.concerts(upcomingConcert("series-a", "Tour A", now.AddDate(0, 1, 0)))
		m.tracked("series-a", true)
		m.sales("series-a")
		m.searches(series)
		m.officialSite()
		m.search(series, nil, apperr.New(codes.Unavailable, "gemini unavailable"))

		err := newUC(m, nil).DiscoverOnTracking(context.Background(), trackingJourney(entity.TicketJourneyStatusTracking, entity.TicketJourneySetByFan))
		require.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	// @spec components/usecase/ticket-sale/discover-on-tracking "Search fails"
	// @spec components/usecase/ticket-sale/discover-on-tracking "Retry after a recorded search"
	t.Run("a failed search is processed again and then recorded", func(t *testing.T) {
		t.Parallel()
		m := newDiscoveryMocks(t)
		// Both deliveries read the same state; nothing is recorded by the first.
		for range 2 {
			m.concertByID(concertOf(discoveryArtist))
			m.artistRead(discoveryArtist)
			m.concerts(upcomingConcert("series-a", "Tour A", now.AddDate(0, 1, 0)))
			m.tracked("series-a", true)
			m.sales("series-a")
			m.searches(series)
			m.officialSite()
		}
		m.search(series, nil, apperr.New(codes.Unavailable, "gemini unavailable"))
		m.search(series, nil, nil)
		m.record(series, nil) // Once: the failed delivery recorded nothing, and the journey repository has no expectation.

		journey := trackingJourney(entity.TicketJourneyStatusTracking, entity.TicketJourneySetByFan)
		require.ErrorIs(t, newUC(m, nil).DiscoverOnTracking(context.Background(), journey), apperr.ErrUnavailable)
		require.NoError(t, newUC(m, nil).DiscoverOnTracking(context.Background(), journey))
		assert.Equal(t, entity.TicketJourneyStatusTracking, journey.Status, "the journey stays Tracking")
	})

	t.Run("concert read failure is returned", func(t *testing.T) {
		t.Parallel()
		m := newDiscoveryMocks(t)
		m.concertRepo.EXPECT().ListByIDs(mock.Anything, []string{trackedEventID}).
			Return(nil, apperr.New(codes.Unavailable, "db down")).Once()

		err := newUC(m, nil).DiscoverOnTracking(context.Background(), trackingJourney(entity.TicketJourneyStatusTracking, entity.TicketJourneySetByFan))
		require.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}
