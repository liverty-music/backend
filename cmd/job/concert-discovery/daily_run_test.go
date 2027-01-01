package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

const (
	day        = 24 * time.Hour
	dailyLimit = 40
)

// freshness is the windows production searches by.
var freshness = usecase.SearchFreshness{CacheTTL: 4 * day, DiscoveryWindow: 14 * day, QuietAfter: 30 * day, QuietTTL: 7 * day}

// dailyWorld is the followed artists and their ConcertSearches, in memory,
// behind the repositories of a real ConcertUseCase.
type dailyWorld struct {
	t        *testing.T
	now      time.Time
	followed []*entity.AnyFollowedArtist
	artists  map[string]*entity.Artist
	searches map[string]*entity.ConcertSearch
	uc       usecase.ConcertUseCase
	// searched is the artists the last run started a search of, in order.
	searched []string
}

func newDailyWorld(t *testing.T) *dailyWorld {
	t.Helper()
	w := &dailyWorld{
		t: t,
		// 18:00 JST.
		now:      time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC),
		artists:  map[string]*entity.Artist{},
		searches: map[string]*entity.ConcertSearch{},
	}
	logger, err := logging.New(logging.WithWriter(io.Discard))
	require.NoError(t, err)

	artistRepo := entitymocks.NewMockArtistRepository(t)
	artistRepo.EXPECT().Get(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, id string) (*entity.Artist, error) { return w.artists[id], nil }).Maybe()
	organizers := entitymocks.NewMockOrganizerRepository(t)
	organizers.EXPECT().IsArtistRepresentedByActiveOrganizer(mock.Anything, mock.Anything).Return(false, nil).Maybe()
	searchRepo := entitymocks.NewMockConcertSearchRepository(t)
	searchRepo.EXPECT().ListByArtists(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, ids []string) ([]*entity.ConcertSearch, error) {
			var found []*entity.ConcertSearch
			for _, id := range ids {
				if s, ok := w.searches[id]; ok {
					found = append(found, s)
				}
			}
			return found, nil
		}).Maybe()
	searchRepo.EXPECT().GetByArtistID(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, id string) (*entity.ConcertSearch, error) {
			if s, ok := w.searches[id]; ok {
				return s, nil
			}
			return nil, errNeverSearched
		}).Maybe()
	searchRepo.EXPECT().Upsert(mock.Anything, mock.Anything, entity.ConcertSearchStatusPending).RunAndReturn(
		func(_ context.Context, id string, status entity.ConcertSearchStatus) (time.Time, error) {
			s, ok := w.searches[id]
			if !ok {
				s = &entity.ConcertSearch{ArtistID: id}
				w.searches[id] = s
			}
			s.SearchTime, s.Status = w.now, status
			w.searched = append(w.searched, id)
			return w.now, nil
		}).Maybe()
	workflows := ucmocks.NewMockWorkflows(t)
	workflows.EXPECT().Start(mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Maybe()

	w.uc = usecase.NewConcertUseCase(artistRepo, nil, nil, nil, organizers, searchRepo, nil, nil, nil, nil,
		workflows, nil, nil, freshness, 0, 0, func() time.Time { return w.now }, logger)
	return w
}

var errNeverSearched = apperr.New(codes.NotFound, "never searched")

// follow adds an artist followed since ago before now.
func (w *dailyWorld) follow(id string, ago time.Duration) {
	a := &entity.Artist{ID: id, Name: id, MBID: fmt.Sprintf("%036d", len(w.artists))}
	w.artists[id] = a
	w.followed = append(w.followed, &entity.AnyFollowedArtist{Artist: a, OldestFollowCreateTime: w.now.Add(-ago)})
}

// search records a completed search of the artist, ago before now, whose last
// find was found before now (never when found is 0).
func (w *dailyWorld) search(id string, ago, found time.Duration) {
	s := &entity.ConcertSearch{ArtistID: id, SearchTime: w.now.Add(-ago), Status: entity.ConcertSearchStatusCompleted}
	if found > 0 {
		s.LastFindTime = w.now.Add(-found)
	}
	w.searches[id] = s
}

// run is one daily run: it returns how far it got and its summary line, and
// completes the searches it started.
func (w *dailyWorld) run() (searchResult, map[string]any) {
	w.t.Helper()
	ctx := context.Background()
	quiet, err := logging.New(logging.WithWriter(io.Discard))
	require.NoError(w.t, err)
	var logs bytes.Buffer
	logger, err := logging.New(logging.WithWriter(&logs), logging.WithFormat(logging.FormatJSON))
	require.NoError(w.t, err)

	w.searched = nil
	due, err := w.uc.ListSearchDue(ctx, w.followed)
	require.NoError(w.t, err)
	result := searchArtists(ctx, quiet, due, dailyLimit, func(ctx context.Context, a *entity.Artist) (bool, error) {
		return w.uc.SearchNewConcerts(ctx, a.ID, usecase.SearchTriggerDaily)
	})
	logSummary(ctx, logger, len(w.followed), result, w.now)
	for _, id := range w.searched {
		w.searches[id].Status = entity.ConcertSearchStatusCompleted
	}

	var line map[string]any
	require.NoError(w.t, json.Unmarshal(logs.Bytes(), &line), "logs: %s", logs.String())
	return result, line
}

func TestDailyRun(t *testing.T) {
	t.Parallel()

	// @spec components/usecase/concert/search-new-concerts "More Artists due than fit"
	// @spec components/usecase/concert/search-new-concerts "Artists left"
	t.Run("searches the 40 due longest and says how many are left", func(t *testing.T) {
		t.Parallel()
		w := newDailyWorld(t)
		for i := range 60 {
			id := fmt.Sprintf("a%02d", i)
			w.follow(id, 30*day)
			// Due for 4 days (a00) down to just over 3 days (a59): a search is
			// due 7 days after a quiet artist's last one.
			w.search(id, 11*day-time.Duration(i)*time.Minute, 0)
		}

		result, line := w.run()

		want := make([]string, 40)
		for i := range want {
			want[i] = fmt.Sprintf("a%02d", i)
		}
		assert.Equal(t, want, w.searched)
		assert.Equal(t, 40, result.Started)
		assert.InDelta(t, 20, line["artists_left"], 0)
		assert.InDelta(t, 3, line["first_left_due_days"], 0)

		w.now = w.now.Add(day)
		_, line = w.run()

		assert.Len(t, w.searched, 20)
		assert.Equal(t, "a40", w.searched[0])
		assert.InDelta(t, 0, line["artists_left"], 0)
	})

	// @spec components/usecase/concert/search-new-concerts "Many Artists followed for the first time"
	t.Run("an artist due for 2 days comes before artists followed today", func(t *testing.T) {
		t.Parallel()
		w := newDailyWorld(t)
		for i := range 50 {
			w.follow(fmt.Sprintf("new%02d", i), time.Hour)
		}
		w.follow("waiting", 60*day)
		w.search("waiting", 9*day, 0)

		w.run()

		require.Len(t, w.searched, 40)
		assert.Equal(t, "waiting", w.searched[0])
	})

	// @spec components/usecase/concert/search-new-concerts "Quiet Artist and active Artist"
	t.Run("the artist due longer comes first, quiet or not", func(t *testing.T) {
		t.Parallel()
		w := newDailyWorld(t)
		w.follow("quiet", 90*day)
		w.search("quiet", 8*day, 0)
		w.follow("found", 90*day)
		w.search("found", 8*day, 20*day)

		w.run()

		assert.Equal(t, []string{"found", "quiet"}, w.searched)
	})

	// @spec components/usecase/concert/search-new-concerts "Fewer Artists due"
	// @spec components/usecase/concert/search-new-concerts "Fresh ConcertSearch"
	// @spec components/usecase/concert/search-new-concerts "Search started"
	t.Run("searches every due artist and no fresh one", func(t *testing.T) {
		t.Parallel()
		w := newDailyWorld(t)
		for i := range 15 {
			w.follow(fmt.Sprintf("due%02d", i), day)
		}
		w.follow("fresh", 90*day)
		w.search("fresh", day, 0)

		result, line := w.run()

		assert.Equal(t, 15, result.Started)
		assert.NotContains(t, w.searched, "fresh")
		assert.InDelta(t, 15, line["searches_started"], 0)
		assert.InDelta(t, 0, line["artists_left"], 0)
		assert.NotContains(t, line, "first_left_due_days")

		started, err := w.uc.SearchNewConcerts(context.Background(), "fresh", usecase.SearchTriggerDaily)
		require.NoError(t, err)
		assert.False(t, started)
	})
}

// A run a day for 60 days over 500 followed artists, which need more searches
// than the limit allows: artists of the same interval wait about equally long.
func TestDailyRun_SimulatedLoad(t *testing.T) {
	t.Parallel()
	const followed, days = 500, 60

	// The measured mix of 154 artists: 43 found lately (every 14 days), 20 found
	// 14 to 30 days ago (every 4 days), 91 quiet (every 7 days).
	type class struct {
		name     string
		interval time.Duration
		count    int
	}
	classes := []class{
		{name: "found in the last 14 days", interval: 14 * day, count: followed * 43 / 154},
		{name: "found 14 to 30 days ago", interval: 4 * day, count: followed * 20 / 154},
		{name: "quiet", interval: 7 * day},
	}
	classes[2].count = followed - classes[0].count - classes[1].count

	w := newDailyWorld(t)
	classOf := map[string]int{}
	for c, cl := range classes {
		for i := range cl.count {
			id := fmt.Sprintf("c%d-%03d", c, i)
			classOf[id] = c
			w.follow(id, 90*day)
			// Spread over the interval, as a run that kept up leaves them.
			ago := cl.interval * time.Duration(i) / time.Duration(cl.count)
			var found time.Duration
			if c == 0 {
				found = ago + time.Nanosecond
			}
			w.search(id, ago, found)
		}
	}

	spread := make([]time.Duration, len(classes))
	waited := make([]time.Duration, len(classes))
	times := map[string]int{}
	var left int
	for range days {
		// An artist found 14 to 30 days ago stays so.
		for id, c := range classOf {
			if c == 1 {
				w.searches[id].LastFindTime = w.now.Add(-20 * day)
			}
		}
		before, err := w.uc.ListSearchDue(context.Background(), w.followed)
		require.NoError(t, err)
		dueSince := map[string]time.Time{}
		for _, d := range before {
			dueSince[d.Artist.ID] = d.DueTime
		}

		result, _ := w.run()
		left = len(result.Left)

		waits := make([][]time.Duration, len(classes))
		for _, id := range w.searched {
			c := classOf[id]
			waits[c] = append(waits[c], w.now.Sub(dueSince[id]))
			times[id]++
			if c == 0 {
				// Its search finds a concert again.
				w.searches[id].LastFindTime = w.now
			}
		}
		for c, ws := range waits {
			if len(ws) == 0 {
				continue
			}
			spread[c] = max(spread[c], slices.Max(ws)-slices.Min(ws))
			waited[c] = max(waited[c], slices.Max(ws))
		}
		// No artist left for later has been due longer than one searched today.
		for _, d := range result.Left {
			for _, id := range w.searched {
				require.False(t, d.DueTime.Before(dueSince[id]), "%s was passed over for %s", d.Artist.ID, id)
			}
		}
		w.now = w.now.Add(day)
	}

	assert.Positive(t, left, "the load is above the limit")
	for c, cl := range classes {
		t.Logf("%s: %d artists, longest wait %s, widest difference on one day %s", cl.name, cl.count, waited[c], spread[c])
		assert.LessOrEqual(t, spread[c], 2*day, cl.name)
	}
	assert.Len(t, times, followed, "every artist was searched")
}
