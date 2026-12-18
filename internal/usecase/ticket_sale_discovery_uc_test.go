package usecase_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// discoveryMocks bundles the mocks for the per-artist discovery pipeline.
type discoveryMocks struct {
	concertRepo *entitymocks.MockConcertRepository
	artistRepo  *entitymocks.MockArtistRepository
	salesRepo   *entitymocks.MockTicketSaleRepository
	searchRepo  *entitymocks.MockTicketSaleSearchRepository
	journeyRepo *entitymocks.MockTicketJourneyRepository
	searcher    *entitymocks.MockTicketSaleSearcher
}

func newDiscoveryMocks(t *testing.T) *discoveryMocks {
	t.Helper()
	return &discoveryMocks{
		concertRepo: entitymocks.NewMockConcertRepository(t),
		artistRepo:  entitymocks.NewMockArtistRepository(t),
		salesRepo:   entitymocks.NewMockTicketSaleRepository(t),
		searchRepo:  entitymocks.NewMockTicketSaleSearchRepository(t),
		journeyRepo: entitymocks.NewMockTicketJourneyRepository(t),
		searcher:    entitymocks.NewMockTicketSaleSearcher(t),
	}
}

const (
	discoveryArtistID    = "artist-001"
	discoveryOfficialURL = "https://official.example"
)

var discoveryArtist = &entity.Artist{ID: discoveryArtistID, Name: "TestArtist"}

func upcomingConcert(seriesID, title string, date time.Time) *entity.Concert {
	return &entity.Concert{
		ID:        "event-" + seriesID + "-" + date.Format(time.DateOnly),
		SeriesID:  seriesID,
		LocalDate: date,
		Series:    &entity.Series{ID: seriesID, Title: title},
	}
}

func (m *discoveryMocks) concerts(cs ...*entity.Concert) {
	m.concertRepo.EXPECT().ListUpcomingByArtist(mock.Anything, discoveryArtistID, mock.Anything).Return(cs, nil).Once()
}

func (m *discoveryMocks) tracked(seriesID string, tracked bool) {
	var trackers []*entity.SeriesTracker
	if tracked {
		trackers = []*entity.SeriesTracker{{UserID: "fan-1", EventID: "event-1"}}
	}
	m.journeyRepo.EXPECT().ListUserIDsTrackingSeries(mock.Anything, seriesID).Return(trackers, nil).Once()
}

func (m *discoveryMocks) sales(seriesID string, sales ...*entity.TicketSale) {
	m.salesRepo.EXPECT().ListBySeries(mock.Anything, seriesID).Return(sales, nil).Once()
}

func (m *discoveryMocks) searches(seriesIDs []string, searches ...*entity.TicketSaleSearch) {
	m.searchRepo.EXPECT().ListBySeries(mock.Anything, seriesIDs).Return(searches, nil).Once()
}

func (m *discoveryMocks) officialSite() {
	m.artistRepo.EXPECT().GetOfficialSite(mock.Anything, discoveryArtistID).
		Return(&entity.OfficialSite{ArtistID: discoveryArtistID, URL: discoveryOfficialURL}, nil).Once()
}

// search expects one search over exactly the given series and returns result.
func (m *discoveryMocks) search(seriesIDs []string, result []*entity.DiscoveredTicketSale, err error) {
	m.searcher.EXPECT().SearchPublishedSales(mock.Anything, mock.MatchedBy(func(in *entity.PublishedSaleSearchInput) bool {
		if in.ArtistName != discoveryArtist.Name || in.OfficialSiteURL != discoveryOfficialURL || len(in.Series) != len(seriesIDs) {
			return false
		}
		for i, ref := range in.Series {
			if ref.SeriesID != seriesIDs[i] || len(ref.EventDates) == 0 {
				return false
			}
		}
		return true
	})).Return(result, err).Once()
}

func (m *discoveryMocks) record(seriesIDs []string, err error) {
	m.searchRepo.EXPECT().Record(mock.Anything, seriesIDs, mock.AnythingOfType("time.Time")).Return(err).Once()
}

func TestTicketSaleDiscoveryUseCase_DiscoverForArtist(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)
	nextMonth := now.AddDate(0, 1, 0)
	candidate := &entity.DiscoveredTicketSale{
		SeriesID:      "series-a",
		Method:        entity.TicketSaleMethodLottery,
		SaleStartTime: now.AddDate(0, 0, 7),
		SaleEndTime:   now.AddDate(0, 0, 14),
	}
	candidate2 := &entity.DiscoveredTicketSale{
		SeriesID:      "series-a",
		Method:        entity.TicketSaleMethodFirstCome,
		SaleStartTime: now.AddDate(0, 0, 20),
	}
	candidate3 := &entity.DiscoveredTicketSale{
		SeriesID:      "series-a",
		Method:        entity.TicketSaleMethodFirstCome,
		SaleStartTime: now.AddDate(0, 0, 25),
	}
	// stored returns a discovered sale of series-a found a month ago.
	stored := func(method entity.TicketSaleMethod, start, end time.Time) *entity.TicketSale {
		return (&entity.DiscoveredTicketSale{SeriesID: "series-a", Method: method, SaleStartTime: start, SaleEndTime: end}).
			TicketSale(now.AddDate(0, -1, 0))
	}
	// searchedAgo returns the search of series-a last searched d ago.
	searchedAgo := func(d time.Duration) *entity.TicketSaleSearch {
		return &entity.TicketSaleSearch{SeriesID: "series-a", SearchTime: now.Add(-d)}
	}
	const day = 24 * time.Hour
	jst := time.FixedZone("JST", 9*60*60)
	searchErr := apperr.New(codes.PermissionDenied, "spend cap reached")

	tests := []struct {
		name       string
		setup      func(m *discoveryMocks)
		wantCount  int
		wantErr    error
		wantErrMsg string
	}{
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "Tracked series with nothing pending"
			// @spec components/usecase/ticket-sale/discover-for-artist "New sale"
			// @spec components/usecase/ticket-sale/announce-discovered-sale "New discovered sale created"
			name: "Tracked series with nothing pending",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
				m.tracked("series-a", true)
				m.sales("series-a")
				m.searches([]string{"series-a"}, searchedAgo(12*day))
				m.officialSite()
				m.search([]string{"series-a"}, []*entity.DiscoveredTicketSale{candidate}, nil)
				m.salesRepo.EXPECT().UpsertDiscovered(mock.Anything, candidate, mock.Anything).Return(entity.TicketSaleID("sale-1"), entity.UpsertOutcomeInserted, nil).Once()
				m.record([]string{"series-a"}, nil)
			},
			wantCount: 1,
		},
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "Organizer's series"
			name: "Organizer's series",
			setup: func(m *discoveryMocks) {
				organizer := "organizer-1"
				c := upcomingConcert("series-org", "Organizer Tour", nextMonth)
				c.Series.OrganizerID = &organizer
				m.concerts(c)
				// No tracker, sale or search lookup: the series is never a candidate.
			},
		},
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "Nobody tracks the series"
			name: "Nobody tracks the series",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
				m.tracked("series-a", false)
			},
		},
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "A sale is still open"
			name: "A sale is still open",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
				m.tracked("series-a", true)
				m.sales("series-a", stored(entity.TicketSaleMethodLottery, now.AddDate(0, 0, -3), now.AddDate(0, 0, 7)))
			},
		},
		{
			name: "First-come sale until sold out has opened",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
				m.tracked("series-a", true)
				m.sales("series-a", stored(entity.TicketSaleMethodFirstCome, now.AddDate(0, 0, -1), time.Time{}))
				m.searches([]string{"series-a"}, searchedAgo(11*day))
				m.officialSite()
				m.search([]string{"series-a"}, nil, nil)
				m.record([]string{"series-a"}, nil)
			},
		},
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "Ten days counted by date"
			// The run starts at 12:00 on 1 November in Japan time; the last
			// search was at 21:00:30 on 22 October, less than ten days but ten
			// dates before.
			name: "Ten days counted by date",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
				m.tracked("series-a", true)
				m.sales("series-a")
				m.searches([]string{"series-a"}, &entity.TicketSaleSearch{SeriesID: "series-a", SearchTime: time.Date(2026, 10, 22, 21, 0, 30, 0, jst)})
				m.officialSite()
				m.search([]string{"series-a"}, nil, nil)
				m.record([]string{"series-a"}, nil)
			},
		},
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "Nine days counted by date"
			// The last search was at 00:00 on 23 October in Japan time, nine
			// dates before the run.
			name: "Nine days counted by date",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
				m.tracked("series-a", true)
				m.sales("series-a")
				m.searches([]string{"series-a"}, &entity.TicketSaleSearch{SeriesID: "series-a", SearchTime: time.Date(2026, 10, 23, 0, 0, 0, 0, jst)})
			},
		},
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "Searched recently"
			name: "Searched recently",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
				m.tracked("series-a", true)
				m.sales("series-a")
				m.searches([]string{"series-a"}, searchedAgo(5*day))
			},
		},
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "Events far ahead"
			name: "Events far ahead",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", now.AddDate(0, 10, 0)))
				m.tracked("series-a", true)
				m.sales("series-a")
				m.searches([]string{"series-a"})
				m.officialSite()
				m.search([]string{"series-a"}, nil, nil)
				m.record([]string{"series-a"}, nil)
			},
		},
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "Two tracked series"
			name: "Two tracked series",
			setup: func(m *discoveryMocks) {
				m.concerts(
					upcomingConcert("series-a", "Tour A", nextMonth),
					upcomingConcert("series-b", "Tour B", nextMonth.AddDate(0, 0, 3)),
					upcomingConcert("series-a", "Tour A", nextMonth.AddDate(0, 0, 7)),
				)
				m.tracked("series-a", true)
				m.sales("series-a")
				m.tracked("series-b", true)
				m.sales("series-b")
				m.searches([]string{"series-a", "series-b"})
				m.officialSite()
				m.search([]string{"series-a", "series-b"}, nil, nil)
				m.record([]string{"series-a", "series-b"}, nil)
			},
		},
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "No official site"
			name: "No official site",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
				m.tracked("series-a", true)
				m.sales("series-a")
				m.searches([]string{"series-a"})
				m.artistRepo.EXPECT().GetOfficialSite(mock.Anything, discoveryArtistID).
					Return(nil, apperr.New(codes.NotFound, "no official site")).Once()
			},
		},
		{
			name: "empty official site URL",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
				m.tracked("series-a", true)
				m.sales("series-a")
				m.searches([]string{"series-a"})
				m.artistRepo.EXPECT().GetOfficialSite(mock.Anything, discoveryArtistID).
					Return(&entity.OfficialSite{ArtistID: discoveryArtistID}, nil).Once()
			},
		},
		{
			name: "no upcoming concerts",
			setup: func(m *discoveryMocks) {
				m.concerts()
			},
		},
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "Search finds nothing"
			name: "Search finds nothing",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
				m.tracked("series-a", true)
				m.sales("series-a")
				m.searches([]string{"series-a"})
				m.officialSite()
				m.search([]string{"series-a"}, nil, nil)
				m.record([]string{"series-a"}, nil)
			},
		},
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "Search fails"
			// @spec components/usecase/ticket-sale/discover-for-artist "Search fails with a spend cap"
			name: "Search fails",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
				m.tracked("series-a", true)
				m.sales("series-a")
				m.searches([]string{"series-a"})
				m.officialSite()
				m.search([]string{"series-a"}, nil, searchErr)
				// No Record: the next daily run searches the series again.
			},
			wantErr: searchErr,
		},
		{
			name: "recording fails after the sales are stored",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
				m.tracked("series-a", true)
				m.sales("series-a")
				m.searches([]string{"series-a"})
				m.officialSite()
				m.search([]string{"series-a"}, []*entity.DiscoveredTicketSale{candidate}, nil)
				m.salesRepo.EXPECT().UpsertDiscovered(mock.Anything, candidate, mock.Anything).Return(entity.TicketSaleID("sale-1"), entity.UpsertOutcomeInserted, nil).Once()
				m.record([]string{"series-a"}, errors.New("db down"))
			},
			wantCount:  1,
			wantErrMsg: "db down",
		},
		{
			name: "trackers cannot be read",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
				m.journeyRepo.EXPECT().ListUserIDsTrackingSeries(mock.Anything, "series-a").Return(nil, errors.New("db down")).Once()
			},
			wantErrMsg: "db down",
		},
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "Known sale discovered again"
			name: "Known sale discovered again",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
				m.tracked("series-a", true)
				m.sales("series-a")
				m.searches([]string{"series-a"})
				m.officialSite()
				m.search([]string{"series-a"}, []*entity.DiscoveredTicketSale{candidate}, nil)
				m.salesRepo.EXPECT().UpsertDiscovered(mock.Anything, candidate, mock.Anything).Return(entity.TicketSaleID("sale-1"), entity.UpsertOutcomeUpdated, nil).Once()
				m.record([]string{"series-a"}, nil)
			},
		},
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "One sale cannot be stored"
			// @spec components/usecase/ticket-sale/discover-for-artist "Sale cannot be stored with its announcement"
			name: "One sale cannot be stored",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
				m.tracked("series-a", true)
				m.sales("series-a")
				m.searches([]string{"series-a"})
				m.officialSite()
				m.search([]string{"series-a"}, []*entity.DiscoveredTicketSale{candidate, candidate2, candidate3}, nil)
				m.salesRepo.EXPECT().UpsertDiscovered(mock.Anything, candidate, mock.Anything).Return(entity.TicketSaleID("sale-1"), entity.UpsertOutcomeInserted, nil).Once()
				m.salesRepo.EXPECT().UpsertDiscovered(mock.Anything, candidate2, mock.Anything).Return("", entity.UpsertOutcomeSkipped, apperr.New(codes.Unavailable, "failed to record the announcement")).Once()
				m.salesRepo.EXPECT().UpsertDiscovered(mock.Anything, candidate3, mock.Anything).Return(entity.TicketSaleID("sale-3"), entity.UpsertOutcomeInserted, nil).Once()
				m.record([]string{"series-a"}, nil)
			},
			wantCount: 2,
		},
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "New sale"
			name: "New sale",
			setup: func(m *discoveryMocks) {
				m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
				m.tracked("series-a", true)
				m.sales("series-a")
				m.searches([]string{"series-a"})
				m.officialSite()
				m.search([]string{"series-a"}, []*entity.DiscoveredTicketSale{candidate}, nil)
				m.salesRepo.EXPECT().UpsertDiscovered(mock.Anything, candidate, mock.Anything).Return(entity.TicketSaleID("sale-1"), entity.UpsertOutcomeInserted, nil).Once()
				m.record([]string{"series-a"}, nil)
			},
			wantCount: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			logger, err := logging.New()
			require.NoError(t, err)
			m := newDiscoveryMocks(t)
			tt.setup(m)

			uc := usecase.NewTicketSaleDiscoveryUseCase(
				m.concertRepo, m.artistRepo, m.salesRepo, m.searchRepo, m.journeyRepo,
				m.searcher, nil, func() time.Time { return now }, logger,
			)
			got, err := uc.DiscoverForArtist(context.Background(), discoveryArtist, usecase.DiscoveryTriggerDaily)

			switch {
			case tt.wantErr != nil:
				require.ErrorIs(t, err, tt.wantErr)
			case tt.wantErrMsg != "":
				require.ErrorContains(t, err, tt.wantErrMsg)
			default:
				require.NoError(t, err)
			}
			assert.Equal(t, tt.wantCount, got)
		})
	}
}

func TestTicketSaleDiscoveryUseCase_DiscoverForArtist_ReportsOutcome(t *testing.T) {
	t.Parallel()

	nextMonth := time.Now().AddDate(0, 1, 0)
	series := []string{"series-a", "series-b", "series-c"}
	// setup expects three tracked, never-searched series with no stored sale.
	setup := func(m *discoveryMocks) {
		m.concerts(
			upcomingConcert("series-a", "Tour A", nextMonth),
			upcomingConcert("series-b", "Tour B", nextMonth),
			upcomingConcert("series-c", "Tour C", nextMonth),
		)
		for _, id := range series {
			m.tracked(id, true)
			m.sales(id)
		}
		m.searches(series)
		m.officialSite()
	}
	sale := func(seriesID string, days int) *entity.DiscoveredTicketSale {
		return &entity.DiscoveredTicketSale{SeriesID: seriesID, Method: entity.TicketSaleMethodFirstCome, SaleStartTime: time.Now().AddDate(0, 0, days)}
	}

	t.Run("one new sale", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/ticket-sale/discover-for-artist "One new sale"
		m := newDiscoveryMocks(t)
		setup(m)
		found := []*entity.DiscoveredTicketSale{sale("series-a", 7), sale("series-b", 9)}
		m.search(series, found, nil)
		m.salesRepo.EXPECT().UpsertDiscovered(mock.Anything, found[0], mock.Anything).Return(entity.TicketSaleID("sale-new"), entity.UpsertOutcomeInserted, nil).Once()
		m.salesRepo.EXPECT().UpsertDiscovered(mock.Anything, found[1], mock.Anything).Return(entity.TicketSaleID("sale-old"), entity.UpsertOutcomeUpdated, nil).Once()
		m.record(series, nil)
		analytics := ucmocks.NewMockAnalyticsClient(t)
		signals := captureAnalytics(analytics, nil)
		uc := usecase.NewTicketSaleDiscoveryUseCase(m.concertRepo, m.artistRepo, m.salesRepo, m.searchRepo, m.journeyRepo,
			m.searcher, analytics, time.Now, newTestLogger(t))

		n, err := uc.DiscoverForArtist(context.Background(), discoveryArtist, usecase.DiscoveryTriggerDaily)
		require.NoError(t, err)
		require.Equal(t, 1, n)

		assert.Equal(t, []usecase.AnalyticsProperties{{
			"artist_id":      discoveryArtistID,
			"trigger":        "daily",
			"outcome":        "completed",
			"series_count":   3,
			"returned_count": 2,
			"new_count":      1,
		}}, signals.sent(usecase.EventTicketSaleSearchCompleted))
	})

	t.Run("run started by tracking", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/ticket-sale/discover-for-artist "Run started by tracking"
		m := newDiscoveryMocks(t)
		m.concerts(upcomingConcert("series-a", "Tour A", nextMonth))
		m.tracked("series-a", true)
		m.sales("series-a")
		m.searches([]string{"series-a"})
		m.officialSite()
		m.search([]string{"series-a"}, nil, nil)
		m.record([]string{"series-a"}, nil)
		analytics := ucmocks.NewMockAnalyticsClient(t)
		signals := captureAnalytics(analytics, nil)
		uc := usecase.NewTicketSaleDiscoveryUseCase(m.concertRepo, m.artistRepo, m.salesRepo, m.searchRepo, m.journeyRepo,
			m.searcher, analytics, time.Now, newTestLogger(t))

		n, err := uc.DiscoverForArtist(context.Background(), discoveryArtist, usecase.DiscoveryTriggerTracking)
		require.NoError(t, err)
		require.Equal(t, 0, n)

		assert.Equal(t, []usecase.AnalyticsProperties{{
			"artist_id":      discoveryArtistID,
			"trigger":        "tracking",
			"outcome":        "completed",
			"series_count":   1,
			"returned_count": 0,
			"new_count":      0,
		}}, signals.sent(usecase.EventTicketSaleSearchCompleted))
	})

	// A search that always times out would be paid every minute if the router
	// delivered the message of a tracking again after each failure.
	t.Run("a search of a tracking that is unavailable or too slow is not redelivered", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/ticket-sale/discover-on-tracking "Search fails"
		for name, failure := range map[string]error{
			"unavailable":       apperr.New(codes.Unavailable, "gemini unavailable"),
			"deadline exceeded": apperr.New(codes.DeadlineExceeded, "gemini timed out"),
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				m := newDiscoveryMocks(t)
				setup(m)
				m.search(series, nil, failure)
				analytics := ucmocks.NewMockAnalyticsClient(t)
				captureAnalytics(analytics, nil)
				uc := usecase.NewTicketSaleDiscoveryUseCase(m.concertRepo, m.artistRepo, m.salesRepo, m.searchRepo, m.journeyRepo,
					m.searcher, analytics, time.Now, newTestLogger(t))

				_, err := uc.DiscoverForArtist(context.Background(), discoveryArtist, usecase.DiscoveryTriggerTracking)

				require.Error(t, err)
				assert.NotErrorIs(t, err, apperr.ErrUnavailable)
				assert.NotErrorIs(t, err, apperr.ErrDeadlineExceeded)
				assert.ErrorIs(t, err, apperr.ErrInternal)
				assert.ErrorContains(t, err, failure.Error())
			})
		}
	})

	t.Run("a search of the daily run that is unavailable stays unavailable", func(t *testing.T) {
		t.Parallel()
		m := newDiscoveryMocks(t)
		setup(m)
		m.search(series, nil, apperr.New(codes.Unavailable, "gemini unavailable"))
		analytics := ucmocks.NewMockAnalyticsClient(t)
		captureAnalytics(analytics, nil)
		uc := usecase.NewTicketSaleDiscoveryUseCase(m.concertRepo, m.artistRepo, m.salesRepo, m.searchRepo, m.journeyRepo,
			m.searcher, analytics, time.Now, newTestLogger(t))

		_, err := uc.DiscoverForArtist(context.Background(), discoveryArtist, usecase.DiscoveryTriggerDaily)

		require.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("failed search", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/ticket-sale/discover-for-artist "Search failed for a spent quota"
		m := newDiscoveryMocks(t)
		setup(m)
		m.search(series, nil, apperr.New(codes.PermissionDenied, "Spend cap breached for project"))
		analytics := ucmocks.NewMockAnalyticsClient(t)
		signals := captureAnalytics(analytics, nil)
		uc := usecase.NewTicketSaleDiscoveryUseCase(m.concertRepo, m.artistRepo, m.salesRepo, m.searchRepo, m.journeyRepo,
			m.searcher, analytics, time.Now, newTestLogger(t))

		_, err := uc.DiscoverForArtist(context.Background(), discoveryArtist, usecase.DiscoveryTriggerDaily)
		require.ErrorIs(t, err, apperr.ErrPermissionDenied)

		sent := signals.sent(usecase.EventTicketSaleSearchCompleted)
		require.Len(t, sent, 1)
		assert.Equal(t, "failed", sent[0]["outcome"])
		assert.Equal(t, "permission_denied", sent[0]["error_code"])
		assert.Equal(t, 3, sent[0]["series_count"])
		assert.NotContains(t, fmt.Sprint(sent[0]), "Spend cap")
	})

	t.Run("a signal that cannot be sent does not change the run", func(t *testing.T) {
		t.Parallel()
		m := newDiscoveryMocks(t)
		setup(m)
		m.search(series, nil, nil)
		m.record(series, nil)
		analytics := ucmocks.NewMockAnalyticsClient(t)
		analytics.EXPECT().Capture(mock.Anything, mock.Anything).Return(errors.New("queue full"))
		uc := usecase.NewTicketSaleDiscoveryUseCase(m.concertRepo, m.artistRepo, m.salesRepo, m.searchRepo, m.journeyRepo,
			m.searcher, analytics, time.Now, newTestLogger(t))

		n, err := uc.DiscoverForArtist(context.Background(), discoveryArtist, usecase.DiscoveryTriggerDaily)
		require.NoError(t, err)
		assert.Zero(t, n)
	})
}

// @spec components/usecase/ticket-sale/discover-for-artist "Ended artist"
func TestTicketSaleDiscoveryUseCase_DiscoverForArtist_EndedArtist(t *testing.T) {
	t.Parallel()

	logger, err := logging.New()
	require.NoError(t, err)
	// The artist has a tracked series with an upcoming event, but the mocks
	// carry no expectation: listing its concerts, searching, storing or
	// recording anything fails the test.
	m := newDiscoveryMocks(t)
	uc := usecase.NewTicketSaleDiscoveryUseCase(
		m.concertRepo, m.artistRepo, m.salesRepo, m.searchRepo, m.journeyRepo,
		m.searcher, nil, time.Now, logger,
	)
	ended := *discoveryArtist
	ended.ActivityEnded = true

	got, err := uc.DiscoverForArtist(context.Background(), &ended, usecase.DiscoveryTriggerDaily)

	require.NoError(t, err)
	assert.Equal(t, 0, got)
}

func TestTicketSaleDiscoveryUseCase_DiscoverForArtist_TimeZones(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)
	nextMonth := now.AddDate(0, 1, 0)
	at := func(date time.Time, zone string) *entity.Concert {
		c := upcomingConcert("series-a", "Tour A", date)
		c.Venue = &entity.Venue{TimeZone: &zone}
		return c
	}

	tests := []struct {
		name     string
		concerts []*entity.Concert
		wantZone string
	}{
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "Series in one time zone"
			name:     "give the series the time zone its venues share",
			concerts: []*entity.Concert{at(nextMonth, "Asia/Taipei"), at(nextMonth.AddDate(0, 0, 1), "Asia/Taipei")},
			wantZone: "Asia/Taipei",
		},
		{
			// @spec components/usecase/ticket-sale/discover-for-artist "Series across time zones"
			name:     "give no time zone to a series whose venues have different ones",
			concerts: []*entity.Concert{at(nextMonth, "Asia/Tokyo"), at(nextMonth.AddDate(0, 0, 1), "Asia/Seoul")},
			wantZone: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newDiscoveryMocks(t)
			m.concerts(tt.concerts...)
			m.tracked("series-a", true)
			m.sales("series-a")
			m.searches([]string{"series-a"})
			m.officialSite()
			var given []*entity.SalesSeriesRef
			m.searcher.EXPECT().SearchPublishedSales(mock.Anything, mock.Anything).
				Run(func(_ context.Context, in *entity.PublishedSaleSearchInput) { given = in.Series }).
				Return(nil, nil).Once()
			m.record([]string{"series-a"}, nil)
			uc := usecase.NewTicketSaleDiscoveryUseCase(m.concertRepo, m.artistRepo, m.salesRepo, m.searchRepo, m.journeyRepo,
				m.searcher, nil, func() time.Time { return now }, newTestLogger(t))

			_, err := uc.DiscoverForArtist(context.Background(), discoveryArtist, usecase.DiscoveryTriggerDaily)

			require.NoError(t, err)
			require.Len(t, given, 1)
			assert.Equal(t, tt.wantZone, given[0].TimeZone)
		})
	}
}

// @spec components/usecase/ticket-sale/discover-for-artist "Series given with its events"
func TestTicketSaleDiscoveryUseCase_DiscoverForArtist_GivesTheSeriesItsEvents(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)
	osaka := upcomingConcert("series-a", "Tour A", now.AddDate(0, 0, 40))
	osaka.Venue = &entity.Venue{Name: "Osaka-jo Hall", AdminArea: new("JP-27")}
	tokyo := upcomingConcert("series-a", "Tour A", now.AddDate(0, 0, 41))
	tokyo.Venue = &entity.Venue{Name: "Tokyo Dome", AdminArea: new("JP-13")}
	listed := upcomingConcert("series-a", "Tour A", now.AddDate(0, 0, 42))
	listed.ListedVenueName = new("Listed Arena")
	// The name the event listed wins over the Venue's own name: the official
	// pages use the former, which the searcher matches against them.
	both := upcomingConcert("series-a", "Tour A", now.AddDate(0, 0, 43))
	both.Venue = &entity.Venue{Name: "Yokohama Arena", AdminArea: new("JP-14")}
	both.ListedVenueName = new("横浜アリーナ")

	m := newDiscoveryMocks(t)
	m.concerts(osaka, tokyo, listed, both)
	m.tracked("series-a", true)
	m.sales("series-a")
	m.searches([]string{"series-a"})
	m.officialSite()
	var got *entity.PublishedSaleSearchInput
	m.searcher.EXPECT().SearchPublishedSales(mock.Anything, mock.Anything).
		Run(func(_ context.Context, in *entity.PublishedSaleSearchInput) { got = in }).
		Return(nil, nil).Once()
	m.record([]string{"series-a"}, nil)
	uc := usecase.NewTicketSaleDiscoveryUseCase(m.concertRepo, m.artistRepo, m.salesRepo, m.searchRepo, m.journeyRepo,
		m.searcher, nil, func() time.Time { return now }, newTestLogger(t))

	_, err := uc.DiscoverForArtist(context.Background(), discoveryArtist, usecase.DiscoveryTriggerDaily)
	require.NoError(t, err)

	require.NotNil(t, got)
	require.Len(t, got.Series, 1)
	assert.Equal(t, []*entity.SalesEventRef{
		{ID: osaka.ID, Date: osaka.LocalDate, VenueName: "Osaka-jo Hall", AdminArea: "JP-27"},
		{ID: tokyo.ID, Date: tokyo.LocalDate, VenueName: "Tokyo Dome", AdminArea: "JP-13"},
		{ID: listed.ID, Date: listed.LocalDate, VenueName: "Listed Arena"},
		{ID: both.ID, Date: both.LocalDate, VenueName: "横浜アリーナ", AdminArea: "JP-14"},
	}, got.Series[0].Events)
}
