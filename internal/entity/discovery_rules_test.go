package entity_test

import (
	"errors"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTicketSale_DrawDueAt(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 10, 3, 0, 0, 0, time.UTC)
	endedBefore := func(d time.Duration) *entity.TicketSale {
		return &entity.TicketSale{Method: entity.TicketSaleMethodLottery, SaleEndTime: now.Add(-d)}
	}

	tests := []struct {
		name string
		sale *entity.TicketSale
		want bool
	}{
		// @spec components/entity/ticket-sale "Closed two minutes ago"
		{name: "Closed two minutes ago", sale: endedBefore(2 * time.Minute), want: true},
		// @spec components/entity/ticket-sale "Closed exactly one minute ago"
		{name: "Closed exactly one minute ago", sale: endedBefore(time.Minute), want: true},
		// @spec components/entity/ticket-sale "Just closed"
		{name: "Just closed", sale: endedBefore(30 * time.Second), want: false},
		// @spec components/entity/ticket-sale "Lottery still open"
		{name: "Lottery still open", sale: endedBefore(-time.Hour), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.sale.DrawDueAt(now))
		})
	}
}

func TestTicketSale_HasPendingMilestoneAt(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 10, 3, 0, 0, 0, time.UTC)
	const day = 24 * time.Hour
	lookahead, lookback := 7*day, 2*time.Hour
	sale := func(start, end time.Time) *entity.TicketSale {
		return &entity.TicketSale{SaleStartTime: start, SaleEndTime: end}
	}

	tests := []struct {
		name string
		sale *entity.TicketSale
		want bool
	}{
		// @spec components/entity/ticket-sale "Opened days ago, closes tomorrow"
		{name: "Opened days ago, closes tomorrow", sale: sale(now.Add(-10*day), now.Add(day)), want: true},
		// @spec components/entity/ticket-sale "Opens beyond the lookahead"
		{name: "Opens beyond the lookahead", sale: sale(now.Add(10*day), now.Add(20*day)), want: false},
		// @spec components/entity/ticket-sale "All milestones long past"
		{name: "All milestones long past", sale: sale(now.Add(-10*day), now.Add(-3*time.Hour)), want: false},
		// @spec components/entity/ticket-sale "Latest milestone just past"
		{name: "Latest milestone just past", sale: sale(now.Add(-10*day), now.Add(-time.Hour)), want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.sale.HasPendingMilestoneAt(now, lookahead, lookback))
		})
	}
}

func TestDiscoveredSaleTimeZone(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		pageZone   string
		seriesZone string
		wantZone   string
		wantOK     bool
	}{
		// @spec components/entity/ticket-sale "Zone the page implies"
		{name: "Zone the page implies", pageZone: "Asia/Taipei", seriesZone: "Asia/Tokyo", wantZone: "Asia/Taipei", wantOK: true},
		// @spec components/entity/ticket-sale "Zone taken from the series"
		{name: "Zone taken from the series", pageZone: " ", seriesZone: "Europe/London", wantZone: "Europe/London", wantOK: true},
		// @spec components/entity/ticket-sale "No zone anywhere"
		{name: "No zone anywhere", pageZone: "", seriesZone: "", wantOK: false},
		// @spec components/entity/ticket-sale "Zone read that is not a time zone"
		{name: "Zone read that is not a time zone", pageZone: "JST", seriesZone: "Asia/Tokyo", wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			zone, loc, ok := entity.DiscoveredSaleTimeZone(tt.pageZone, tt.seriesZone)
			require.Equal(t, tt.wantOK, ok)
			if !ok {
				return
			}
			assert.Equal(t, tt.wantZone, zone)
			assert.Equal(t, tt.wantZone, loc.String())
		})
	}
}

func TestDiscoveredTicketSale_ResultDateDropReason(t *testing.T) {
	t.Parallel()

	tokyo, err := time.LoadLocation("Asia/Tokyo")
	require.NoError(t, err)
	closes := time.Date(2026, 10, 22, 23, 59, 0, 0, tokyo)
	day := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 0, 0, 0, 0, time.UTC) }
	sale := func(method entity.TicketSaleMethod) *entity.DiscoveredTicketSale {
		return &entity.DiscoveredTicketSale{Method: method, TimeZone: "Asia/Tokyo", SaleEndTime: closes}
	}

	t.Run("Result day after the close", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/ticket-sale "Result day after the close"
		assert.Empty(t, sale(entity.TicketSaleMethodLottery).ResultDateDropReason(day(time.November, 3)))
	})

	t.Run("Result day on a first-come sale", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/ticket-sale "Result day on a first-come sale"
		assert.Equal(t, "result_date on a first-come sale",
			sale(entity.TicketSaleMethodFirstCome).ResultDateDropReason(day(time.November, 3)))
	})

	t.Run("Result day before the close", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/ticket-sale "Result day before the close"
		assert.Equal(t, "result_date before the end date",
			sale(entity.TicketSaleMethodLottery).ResultDateDropReason(day(time.October, 20)))
	})
}

func TestDiscoveredTicketSale_IsStorable(t *testing.T) {
	t.Parallel()

	tokyo, err := time.LoadLocation("Asia/Tokyo")
	require.NoError(t, err)
	opens := time.Date(2026, 11, 1, 12, 0, 0, 0, tokyo)
	closes := time.Date(2026, 11, 5, 23, 59, 0, 0, tokyo)

	t.Run("Both times known", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/ticket-sale "Both times known"
		assert.True(t, (&entity.DiscoveredTicketSale{SaleStartTime: opens, SaleEndTime: closes}).IsStorable())
	})

	t.Run("Unknown start", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/ticket-sale "Unknown start"
		assert.False(t, (&entity.DiscoveredTicketSale{SaleEndTime: closes}).IsStorable())
	})

	t.Run("First-come sale until sold out", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/ticket-sale "First-come sale until sold out"
		sale := &entity.DiscoveredTicketSale{Method: entity.TicketSaleMethodFirstCome, SaleStartTime: opens}
		assert.False(t, sale.IsStorable())
	})
}

func TestDiscoveredEventTimeZone(t *testing.T) {
	t.Parallel()

	tokyo, chicago, london := "Asia/Tokyo", "America/Chicago", "Europe/London"
	usZones := []*entity.AreaTimeZone{{Name: chicago}, {Name: "America/New_York"}}
	listed := func(called *bool) func() ([]*entity.AreaTimeZone, error) {
		return func() ([]*entity.AreaTimeZone, error) { *called = true; return usZones, nil }
	}

	t.Run("Area with one time zone", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/discovered-series "Area with one time zone"
		var called bool
		zone, err := entity.DiscoveredEventTimeZone(&entity.Area{Code: "JP-23", CountryCode: "JP", TimeZone: &tokyo}, london, listed(&called))
		require.NoError(t, err)
		assert.Equal(t, &tokyo, zone)
		assert.False(t, called, "the country's zones are not read for an Area with its own")
	})

	t.Run("Area without a single time zone", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/discovered-series "Area without a single time zone"
		var called bool
		zone, err := entity.DiscoveredEventTimeZone(&entity.Area{Code: "US-TX", CountryCode: "US"}, chicago, listed(&called))
		require.NoError(t, err)
		require.NotNil(t, zone)
		assert.Equal(t, chicago, *zone)
	})

	t.Run("Zone of another country", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/discovered-series "Zone of another country"
		var called bool
		zone, err := entity.DiscoveredEventTimeZone(&entity.Area{Code: "US-TX", CountryCode: "US"}, london, listed(&called))
		require.NoError(t, err)
		assert.Nil(t, zone)
	})

	t.Run("Admin area that resolves to no Area", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/discovered-series "Admin area that resolves to no Area"
		var called bool
		zone, err := entity.DiscoveredEventTimeZone(nil, chicago, listed(&called))
		require.NoError(t, err)
		assert.Nil(t, zone)
		assert.False(t, called)
	})

	t.Run("an error reading the country's zones is returned as it is", func(t *testing.T) {
		t.Parallel()
		failure := errors.New("read failed")
		_, err := entity.DiscoveredEventTimeZone(&entity.Area{Code: "US-TX", CountryCode: "US"}, chicago,
			func() ([]*entity.AreaTimeZone, error) { return nil, failure })
		assert.ErrorIs(t, err, failure)
	})
}

func TestRepeatedEvents(t *testing.T) {
	t.Parallel()

	date := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	at18, at21 := entity.TimeOfDay{Hour: 18}, entity.TimeOfDay{Hour: 21}
	event := func(venue string, start *entity.TimeOfDay) *entity.DiscoveredEvent {
		return &entity.DiscoveredEvent{ListedVenueName: venue, LocalDate: date, StartTime: start}
	}
	kept := func(events ...*entity.DiscoveredEvent) []*entity.DiscoveredEvent {
		var r entity.RepeatedEvents
		var out []*entity.DiscoveredEvent
		for _, e := range events {
			if !r.IsRepeat(e) {
				out = append(out, e)
			}
		}
		return out
	}

	t.Run("Identical event listed twice", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/discovered-series "Identical event listed twice"
		first, second := event("Zepp Haneda", &at18), event("Zepp Haneda", &at18)
		got := kept(first, second)
		require.Len(t, got, 1)
		assert.Same(t, first, got[0])
	})

	t.Run("Same venue in two notations", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/discovered-series "Same venue in two notations"
		first := event("渋谷CLUB QUATTRO", &at18)
		got := kept(first, event("渋谷 CLUB QUATTRO", &at18))
		require.Len(t, got, 1)
		assert.Equal(t, "渋谷CLUB QUATTRO", got[0].ListedVenueName)
	})

	t.Run("First and second stage", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/discovered-series "First and second stage"
		assert.Len(t, kept(event("Billboard Live TOKYO", &at18), event("Billboard Live TOKYO", &at21)), 2)
	})

	t.Run("Two unknown start times", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/discovered-series "Two unknown start times"
		assert.Len(t, kept(event("Zepp Haneda", nil), event("Zepp Haneda", nil)), 1)
	})

	t.Run("Unknown start beside a known start", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/discovered-series "Unknown start beside a known start"
		assert.Len(t, kept(event("Zepp Haneda", &at18), event("Zepp Haneda", nil)), 2)
	})
}
