package entity_test

import (
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/stretchr/testify/assert"
)

func TestConcertSearch_IsFresh(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 3, 25, 12, 0, 0, 0, time.UTC)
	ttl := 24 * time.Hour

	tests := []struct {
		name string
		sl   *entity.ConcertSearch
		want bool
	}{
		{
			name: "completed within TTL is fresh",
			sl: &entity.ConcertSearch{
				Status:     entity.ConcertSearchStatusCompleted,
				SearchTime: now.Add(-1 * time.Hour),
			},
			want: true,
		},
		{
			name: "completed exactly at TTL boundary is not fresh",
			sl: &entity.ConcertSearch{
				Status:     entity.ConcertSearchStatusCompleted,
				SearchTime: now.Add(-ttl),
			},
			want: false,
		},
		{
			name: "completed beyond TTL is stale",
			sl: &entity.ConcertSearch{
				Status:     entity.ConcertSearchStatusCompleted,
				SearchTime: now.Add(-25 * time.Hour),
			},
			want: false,
		},
		{
			name: "pending status is never fresh",
			sl: &entity.ConcertSearch{
				Status:     entity.ConcertSearchStatusPending,
				SearchTime: now.Add(-1 * time.Minute),
			},
			want: false,
		},
		{
			name: "failed status is never fresh",
			sl: &entity.ConcertSearch{
				Status:     entity.ConcertSearchStatusFailed,
				SearchTime: now.Add(-1 * time.Minute),
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := tt.sl.IsFresh(now, ttl)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestConcertSearch_IsPending(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 3, 25, 12, 0, 0, 0, time.UTC)
	timeout := 3 * time.Minute

	tests := []struct {
		name string
		sl   *entity.ConcertSearch
		want bool
	}{
		{
			name: "pending within timeout is active",
			sl: &entity.ConcertSearch{
				Status:     entity.ConcertSearchStatusPending,
				SearchTime: now.Add(-1 * time.Minute),
			},
			want: true,
		},
		{
			name: "pending exactly at timeout boundary is not active",
			sl: &entity.ConcertSearch{
				Status:     entity.ConcertSearchStatusPending,
				SearchTime: now.Add(-timeout),
			},
			want: false,
		},
		{
			name: "pending beyond timeout is stale",
			sl: &entity.ConcertSearch{
				Status:     entity.ConcertSearchStatusPending,
				SearchTime: now.Add(-10 * time.Minute),
			},
			want: false,
		},
		{
			name: "completed status is never pending",
			sl: &entity.ConcertSearch{
				Status:     entity.ConcertSearchStatusCompleted,
				SearchTime: now.Add(-1 * time.Minute),
			},
			want: false,
		},
		{
			name: "failed status is never pending",
			sl: &entity.ConcertSearch{
				Status:     entity.ConcertSearchStatusFailed,
				SearchTime: now.Add(-1 * time.Minute),
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := tt.sl.IsPending(now, timeout)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestConcertSearch_WasRecentlyDiscovered(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 3, 25, 12, 0, 0, 0, time.UTC)
	window := 14 * 24 * time.Hour

	tests := []struct {
		name string
		sl   *entity.ConcertSearch
		want bool
	}{
		// @spec components/entity/concert-search "Never found"
		{
			name: "never discovered (zero) is not recent",
			sl:   &entity.ConcertSearch{},
			want: false,
		},
		// @spec components/entity/concert-search "Found 3 days ago with a 14-day window"
		{
			name: "discovered within window is recent",
			sl:   &entity.ConcertSearch{LastFindTime: now.Add(-3 * 24 * time.Hour)},
			want: true,
		},
		{
			name: "discovered exactly at window boundary is not recent",
			sl:   &entity.ConcertSearch{LastFindTime: now.Add(-window)},
			want: false,
		},
		{
			name: "discovered beyond window is not recent",
			sl:   &entity.ConcertSearch{LastFindTime: now.Add(-15 * 24 * time.Hour)},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := tt.sl.WasRecentlyDiscovered(now, window)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestConcertSearch_DueTime(t *testing.T) {
	t.Parallel()
	searched := time.Date(2027, 1, 10, 18, 0, 0, 0, time.UTC)
	const (
		freshFor        = 96 * time.Hour
		pendingTimeout  = 20 * time.Hour
		discoveryWindow = 14 * 24 * time.Hour
	)

	tests := []struct {
		name   string
		search entity.ConcertSearch
		want   time.Time
	}{
		// @spec components/entity/concert-search "Active Artist"
		{
			name:   "completed",
			search: entity.ConcertSearch{SearchTime: searched, Status: entity.ConcertSearchStatusCompleted},
			want:   time.Date(2027, 1, 14, 18, 0, 0, 0, time.UTC),
		},
		// @spec components/entity/concert-search "Concert found recently"
		{
			name:   "found a concert",
			search: entity.ConcertSearch{SearchTime: searched, Status: entity.ConcertSearchStatusCompleted, LastFindTime: searched},
			want:   time.Date(2027, 1, 24, 18, 0, 0, 0, time.UTC),
		},
		// @spec components/entity/concert-search "Failed search"
		{
			name:   "failed",
			search: entity.ConcertSearch{SearchTime: searched, Status: entity.ConcertSearchStatusFailed},
			want:   searched,
		},
		// @spec components/entity/concert-search "Pending search"
		{
			name:   "pending",
			search: entity.ConcertSearch{SearchTime: searched, Status: entity.ConcertSearchStatusPending},
			want:   time.Date(2027, 1, 11, 14, 0, 0, 0, time.UTC),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.search.DueTime(freshFor, pendingTimeout, discoveryWindow))
		})
	}
}
