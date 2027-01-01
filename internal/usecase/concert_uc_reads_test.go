package usecase_test

import (
	"bytes"
	"context"
	"slices"
	"sync"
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
)

// concertOf returns a concert of the performers on a day of October 2027.
func concertOf(id string, day int, performers ...string) *entity.Concert {
	c := &entity.Concert{ID: id, LocalDate: time.Date(2027, 10, day, 0, 0, 0, 0, time.UTC), Venue: &entity.Venue{AdminArea: new("JP-13")}}
	for _, p := range performers {
		c.Artists = append(c.Artists, &entity.Artist{ID: p})
	}
	return c
}

// groupedIDs returns the ids of the grouped concerts, date by date.
func groupedIDs(groups []*entity.ProximityGroup) []string {
	var ids []string
	for _, g := range groups {
		ids = append(ids, concertIDs(slices.Concat(g.Home, g.Nearby, g.Away))...)
	}
	return ids
}

func TestConcertUseCase_ListByArtist_ReusesReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/usecase/concert/list-by-artist "Second call within 60 seconds"
	// @spec components/usecase/concert/list-by-artist "Concert cancelled after a read"
	// @spec stories/publish-an-organizer-concert "Cancel seen within 60 seconds"
	t.Run("reads again only once its read is 60 seconds old, so a cancel shows within that", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newConcertTestDeps(t)
			kept, cancelled := concertOf("kept", 1, "a1"), concertOf("cancelled", 2, "a1")
			d.concertRepo.EXPECT().ListByArtist(mock.Anything, "a1").Return([]*entity.Concert{kept, cancelled}, nil).Once()
			first, err := d.uc.ListByArtist(ctx, "a1")
			require.NoError(t, err)

			time.Sleep(59 * time.Second)
			within, err := d.uc.ListByArtist(ctx, "a1")
			require.NoError(t, err)

			time.Sleep(time.Second)
			d.concertRepo.EXPECT().ListByArtist(mock.Anything, "a1").Return([]*entity.Concert{kept}, nil).Once()
			after, err := d.uc.ListByArtist(ctx, "a1")
			require.NoError(t, err)

			assert.Equal(t, concertIDs(first), concertIDs(within))
			assert.Equal(t, []string{"kept"}, concertIDs(after))
		})
	})

	// @spec components/usecase/concert/list-by-artist "Read by ListByArtists"
	t.Run("answers from what ListByArtists read", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		d.concertRepo.EXPECT().ListByArtists(mock.Anything, []string{"a1", "a2"}).Return([]*entity.Concert{concertOf("c1", 1, "a1"), concertOf("c2", 2, "a2")}, nil).Once()
		_, err := d.uc.ListByArtists(ctx, []string{"a1", "a2"}, nil)
		require.NoError(t, err)

		got, err := d.uc.ListByArtist(ctx, "a1")

		require.NoError(t, err)
		assert.Equal(t, []string{"c1"}, concertIDs(got))
	})

	// @spec components/usecase/concert/list-by-artist "Many calls at once"
	t.Run("shares one read among calls made while it is under way", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newConcertTestDeps(t)
			d.concertRepo.EXPECT().ListByArtist(mock.Anything, "a1").
				RunAndReturn(func(context.Context, string) ([]*entity.Concert, error) {
					time.Sleep(time.Second)
					return []*entity.Concert{concertOf("c1", 1, "a1")}, nil
				}).Once()

			var calls sync.WaitGroup
			for range 100 {
				calls.Go(func() {
					got, err := d.uc.ListByArtist(ctx, "a1")
					assert.NoError(t, err)
					assert.Equal(t, []string{"c1"}, concertIDs(got))
				})
			}
			calls.Wait()
		})
	})

	// @spec components/usecase/concert/list-by-artist "Failed read"
	t.Run("reads again after a failed read", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		d.concertRepo.EXPECT().ListByArtist(mock.Anything, "a1").Return(nil, apperr.ErrUnavailable).Once()
		_, err := d.uc.ListByArtist(ctx, "a1")
		require.ErrorIs(t, err, apperr.ErrUnavailable)

		d.concertRepo.EXPECT().ListByArtist(mock.Anything, "a1").Return([]*entity.Concert{concertOf("c1", 1, "a1")}, nil).Once()
		got, err := d.uc.ListByArtist(ctx, "a1")

		require.NoError(t, err)
		assert.Equal(t, []string{"c1"}, concertIDs(got))
	})

	t.Run("takes an id in upper case as the same artist", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		d.concertRepo.EXPECT().ListByArtists(mock.Anything, []string{"0199-ab"}).Return([]*entity.Concert{concertOf("c1", 1, "0199-ab")}, nil).Once()

		groups, err := d.uc.ListByArtists(ctx, []string{"0199-AB"}, nil)
		require.NoError(t, err)
		got, err := d.uc.ListByArtist(ctx, "0199-Ab")

		require.NoError(t, err)
		assert.Equal(t, []string{"c1"}, groupedIDs(groups))
		assert.Equal(t, []string{"c1"}, concertIDs(got))
	})

	t.Run("gives each caller a list of its own", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		d.concertRepo.EXPECT().ListByArtist(mock.Anything, "a1").Return([]*entity.Concert{concertOf("c1", 1, "a1"), concertOf("c2", 2, "a1")}, nil).Once()
		first, err := d.uc.ListByArtist(ctx, "a1")
		require.NoError(t, err)

		slices.Reverse(first)
		second, err := d.uc.ListByArtist(ctx, "a1")

		require.NoError(t, err)
		assert.Equal(t, []string{"c1", "c2"}, concertIDs(second))
	})

	// @spec components/usecase/concert/list-by-artist "More Concerts than are kept"
	t.Run("drops the oldest reads when it holds too many concerts", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		many := func(artist string) []*entity.Concert {
			concerts := make([]*entity.Concert, 6000)
			for i := range concerts {
				concerts[i] = concertOf("c", 1, artist)
			}
			return concerts
		}
		d.concertRepo.EXPECT().ListByArtist(mock.Anything, "a1").Return(many("a1"), nil).Once()
		d.concertRepo.EXPECT().ListByArtist(mock.Anything, "a1").
			Return([]*entity.Concert{concertOf("read again", 1, "a1")}, nil).Once()
		d.concertRepo.EXPECT().ListByArtist(mock.Anything, "a2").Return(many("a2"), nil).Once()
		// The two reads hold 12,002 Artists and Concerts together. a2, the
		// newer one, is still answered without a read.
		for _, id := range []string{"a1", "a2", "a2"} {
			_, err := d.uc.ListByArtist(ctx, id)
			require.NoError(t, err)
		}

		got, err := d.uc.ListByArtist(ctx, "a1")

		require.NoError(t, err)
		assert.Equal(t, []string{"read again"}, concertIDs(got))
	})
}

func TestConcertUseCase_ListByArtists_ReusesReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/usecase/concert/list-by-artists "Some artists read recently"
	t.Run("reads only the artists it has no recent read for", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newConcertTestDeps(t)
			d.concertRepo.EXPECT().ListByArtists(mock.Anything, []string{"a1"}).Return([]*entity.Concert{concertOf("later", 9, "a1")}, nil).Once()
			_, err := d.uc.ListByArtists(ctx, []string{"a1"}, nil)
			require.NoError(t, err)

			time.Sleep(10 * time.Second)
			d.concertRepo.EXPECT().ListByArtists(mock.Anything, []string{"a2"}).Return([]*entity.Concert{concertOf("earlier", 1, "a2")}, nil).Once()
			groups, err := d.uc.ListByArtists(ctx, []string{"a1", "a2"}, nil)

			require.NoError(t, err)
			assert.Equal(t, []string{"earlier", "later"}, groupedIDs(groups))
		})
	})

	// @spec components/usecase/concert/list-by-artists "Concert of two chosen artists read at different times"
	t.Run("returns a concert of two artists read at different times once", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		d.concertRepo.EXPECT().ListByArtists(mock.Anything, []string{"a1"}).Return([]*entity.Concert{concertOf("both", 1, "a1", "a2")}, nil).Once()
		d.concertRepo.EXPECT().ListByArtists(mock.Anything, []string{"a2"}).Return([]*entity.Concert{concertOf("both", 1, "a1", "a2")}, nil).Once()
		for _, id := range []string{"a1", "a2"} {
			_, err := d.uc.ListByArtists(ctx, []string{id}, nil)
			require.NoError(t, err)
		}

		groups, err := d.uc.ListByArtists(ctx, []string{"a1", "a2"}, nil)

		require.NoError(t, err)
		assert.Equal(t, []string{"both"}, groupedIDs(groups))
	})

	// @spec components/usecase/concert/list-by-artists "Another home area"
	t.Run("groups what it read for each caller's home", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		d.areas.EXPECT().Resolve(mock.Anything, "JP-13", (*string)(nil)).Return(firstLevelArea("JP-13", nil), nil).Once()
		d.areas.EXPECT().Resolve(mock.Anything, "JP-40", (*string)(nil)).Return(firstLevelArea("JP-40", nil), nil).Once()
		d.concertRepo.EXPECT().ListByArtists(mock.Anything, []string{"a1"}).Return([]*entity.Concert{concertOf("tokyo", 1, "a1")}, nil).Once()

		inTokyo, err := d.uc.ListByArtists(ctx, []string{"a1"}, &entity.Home{CountryCode: "JP", Level1: "JP-13"})
		require.NoError(t, err)
		inFukuoka, err := d.uc.ListByArtists(ctx, []string{"a1"}, &entity.Home{CountryCode: "JP", Level1: "JP-40"})
		require.NoError(t, err)

		require.Len(t, inTokyo, 1)
		require.Len(t, inFukuoka, 1)
		assert.Len(t, inTokyo[0].Home, 1)
		assert.Len(t, inFukuoka[0].Away, 1)
	})

	// @spec components/usecase/concert/list-by-artists "Failed read"
	t.Run("reads again after a failed read", func(t *testing.T) {
		t.Parallel()
		d := newConcertTestDeps(t)
		d.concertRepo.EXPECT().ListByArtists(mock.Anything, []string{"a1"}).Return(nil, apperr.ErrUnavailable).Once()
		_, err := d.uc.ListByArtists(ctx, []string{"a1"}, nil)
		require.ErrorIs(t, err, apperr.ErrUnavailable)

		d.concertRepo.EXPECT().ListByArtists(mock.Anything, []string{"a1"}).Return([]*entity.Concert{concertOf("c1", 1, "a1")}, nil).Once()
		groups, err := d.uc.ListByArtists(ctx, []string{"a1"}, nil)

		require.NoError(t, err)
		assert.Equal(t, []string{"c1"}, groupedIDs(groups))
	})
}

// endsWithItsContext answers as a repository whose query ends with ctx after
// wait at the latest.
func endsWithItsContext(wait time.Duration, concerts ...*entity.Concert) func(context.Context, string) ([]*entity.Concert, error) {
	return func(ctx context.Context, _ string) ([]*entity.Concert, error) {
		select {
		case <-ctx.Done():
			return nil, apperr.Wrap(ctx.Err(), codes.DeadlineExceeded, "failed to list concerts by artist")
		case <-time.After(wait):
			return concerts, nil
		}
	}
}

func TestConcertUseCase_SharedReadLimits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("gives a shared read the time an API gives a call", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newConcertTestDeps(t)
			d.concertRepo.EXPECT().ListByArtist(mock.Anything, "a1").RunAndReturn(endsWithItsContext(29*time.Second, concertOf("c1", 1, "a1"))).Once()

			got, err := d.uc.ListByArtist(ctx, "a1")

			require.NoError(t, err)
			assert.Equal(t, []string{"c1"}, concertIDs(got))
		})
	})

	// @spec components/infrastructure/backend/process/request-time-limits "Concert call over the limit"
	// @spec components/infrastructure/backend/process/request-time-limits "Shared read over the limit"
	t.Run("answers Unavailable to every waiting call when the shared read runs over it", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newConcertTestDeps(t)
			d.concertRepo.EXPECT().ListByArtist(mock.Anything, "a1").RunAndReturn(endsWithItsContext(time.Hour)).Once()
			start := time.Now()
			first := make(chan error, 1)
			go func() {
				_, err := d.uc.ListByArtist(ctx, "a1")
				first <- err
			}()
			time.Sleep(25 * time.Second)

			// Its own time has only begun.
			_, err := d.uc.ListByArtist(ctx, "a1")

			assert.ErrorIs(t, err, apperr.ErrUnavailable)
			assert.ErrorIs(t, <-first, apperr.ErrUnavailable)
			assert.Equal(t, 30*time.Second, time.Since(start))
		})
	})

	// @spec components/infrastructure/backend/process/request-time-limits "Fault inside a shared read"
	t.Run("answers Internal to every waiting call, logs the panic and goes on answering", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var logs bytes.Buffer
			logger, err := logging.New(logging.WithWriter(&logs), logging.WithFormat(logging.FormatJSON))
			require.NoError(t, err)
			d := newConcertTestDeps(t)
			uc := usecase.NewConcertUseCase(nil, d.concertRepo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, testFreshness, testCallTimeout, 70, time.Now, logger)
			d.concertRepo.EXPECT().ListByArtist(mock.Anything, "a1").
				RunAndReturn(func(context.Context, string) ([]*entity.Concert, error) {
					time.Sleep(time.Second)
					panic("broken row")
				}).Once()
			d.concertRepo.EXPECT().ListByArtist(mock.Anything, "a1").
				Return([]*entity.Concert{concertOf("c1", 1, "a1")}, nil).Once()
			first := make(chan error, 1)
			go func() {
				_, err := uc.ListByArtist(ctx, "a1")
				first <- err
			}()
			synctest.Wait() // the read is under way

			_, err = uc.ListByArtist(ctx, "a1")

			assert.ErrorIs(t, err, apperr.ErrInternal)
			assert.ErrorIs(t, <-first, apperr.ErrInternal)
			assert.Contains(t, logs.String(), `"level":"ERROR"`)
			assert.Contains(t, logs.String(), "broken row")

			got, err := uc.ListByArtist(ctx, "a1")

			require.NoError(t, err)
			assert.Equal(t, []string{"c1"}, concertIDs(got))
		})
	})
}

// A shared read gets the time the server gives a call, whatever it is set to.
func TestUseCases_SharedReadTakesTheCallTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const callTimeout = 45 * time.Second

	newConcerts := func(t *testing.T) (usecase.ConcertUseCase, *concertTestDeps) {
		t.Helper()
		d := newConcertTestDeps(t)
		return usecase.NewConcertUseCase(nil, d.concertRepo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, testFreshness, callTimeout, 70, time.Now, newTestLogger(t)), d
	}

	t.Run("a list by artist succeeds after more than 30 seconds", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			uc, d := newConcerts(t)
			d.concertRepo.EXPECT().ListByArtist(mock.Anything, "a1").RunAndReturn(endsWithItsContext(40*time.Second, concertOf("c1", 1, "a1"))).Once()

			got, err := uc.ListByArtist(ctx, "a1")

			require.NoError(t, err)
			assert.Equal(t, []string{"c1"}, concertIDs(got))
		})
	})

	t.Run("a list by artist answers Unavailable when the time ends", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			uc, d := newConcerts(t)
			d.concertRepo.EXPECT().ListByArtist(mock.Anything, "a1").RunAndReturn(endsWithItsContext(time.Hour)).Once()
			start := time.Now()

			_, err := uc.ListByArtist(ctx, "a1")

			assert.ErrorIs(t, err, apperr.ErrUnavailable)
			assert.Equal(t, callTimeout, time.Since(start))
		})
	})

	t.Run("the top artists answer Unavailable when the time ends", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			repo := mocks.NewMockArtistRepository(t)
			uc := usecase.NewArtistUseCase(repo, nil, nil, nil, nil, nil, nil, nil, callTimeout, 1500, time.Now, newTestLogger(t))
			repo.EXPECT().ListTop(mock.Anything, "Japan").
				RunAndReturn(func(ctx context.Context, _ string) ([]*entity.Artist, error) {
					<-ctx.Done()
					return nil, apperr.Wrap(ctx.Err(), codes.DeadlineExceeded, "failed to list top artists")
				}).Once()
			start := time.Now()

			_, err := uc.ListTop(ctx, "Japan", "", 50)

			assert.ErrorIs(t, err, apperr.ErrUnavailable)
			assert.Equal(t, callTimeout, time.Since(start))
		})
	})
}
