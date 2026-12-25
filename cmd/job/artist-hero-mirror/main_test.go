// Package main cannot be imported, so this test is in-package.
package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newLogger(t *testing.T) *logging.Logger {
	t.Helper()
	logger, err := logging.New(logging.WithWriter(io.Discard))
	require.NoError(t, err)
	return logger
}

// dueArtist is an artist whose best background is not its hero's image, so
// MirrorHero would act. current is an artist whose hero is its best background.
func dueArtist(id string) *entity.Artist {
	return &entity.Artist{ID: id, Fanart: &entity.Fanart{ArtistBackground: []entity.FanartImage{{ID: "10361", URL: "https://assets.fanart.tv/a.jpg"}}}}
}

func currentArtist(id string) *entity.Artist {
	a := dueArtist(id)
	a.HeroFanartImageID = new("10361")
	return a
}

func artists(n int, make func(id string) *entity.Artist) []*entity.Artist {
	var out []*entity.Artist
	for i := range n {
		out = append(out, make(fmt.Sprintf("artist-%04d", i)))
	}
	return out
}

func TestMirrorHeroes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	made := func(context.Context, *entity.Artist) (usecase.HeroMirrorResult, error) {
		return usecase.HeroMirrorResult{Made: true}, nil
	}

	t.Run("runs for every artist that needs a hero", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Backfill"
		t.Parallel()
		candidates := artists(1823, dueArtist)
		var seen []string

		res := mirrorHeroes(ctx, newLogger(t), candidates, func(ctx context.Context, a *entity.Artist) (usecase.HeroMirrorResult, error) {
			seen = append(seen, a.ID)
			return made(ctx, a)
		})

		assert.Len(t, seen, 1823)
		assert.Equal(t, candidates[0].ID, seen[0], "in the returned order")
		assert.Equal(t, 1823, res.attempted)
		assert.Equal(t, 1823, res.made)
		assert.Zero(t, res.failed)
		assert.Zero(t, res.waiting)
	})

	t.Run("changes nothing and ends without error when every hero is current", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Nothing to do"
		t.Parallel()
		called := 0

		res := mirrorHeroes(ctx, newLogger(t), artists(50, currentArtist), func(ctx context.Context, a *entity.Artist) (usecase.HeroMirrorResult, error) {
			called++
			return made(ctx, a)
		})

		assert.Zero(t, called)
		assert.Equal(t, mirrorResult{}, res)
	})

	t.Run("stops after three failures in a row without processing the rest", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Three consecutive failures"
		t.Parallel()
		called := 0

		res := mirrorHeroes(ctx, newLogger(t), artists(10, dueArtist), func(context.Context, *entity.Artist) (usecase.HeroMirrorResult, error) {
			called++
			return usecase.HeroMirrorResult{}, apperr.New(codes.Unavailable, "image host down")
		})

		assert.Equal(t, 3, called)
		assert.Equal(t, 3, res.failed)
		assert.True(t, res.circuitBroken)
		assert.Equal(t, 7, res.waiting)
	})

	t.Run("a success resets the count of failures", func(t *testing.T) {
		t.Parallel()
		calls := 0

		res := mirrorHeroes(ctx, newLogger(t), artists(8, dueArtist), func(ctx context.Context, a *entity.Artist) (usecase.HeroMirrorResult, error) {
			calls++
			// fail, fail, succeed, fail, fail, succeed, fail, fail
			if calls%3 != 0 {
				return usecase.HeroMirrorResult{}, apperr.New(codes.Unavailable, "flaky")
			}
			return made(ctx, a)
		})

		assert.False(t, res.circuitBroken)
		assert.Equal(t, 8, res.attempted)
		assert.Equal(t, 6, res.failed)
		assert.Equal(t, 2, res.made)
	})

	t.Run("skipped artists do not stop the run and do not reset the count", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Skipped artists do not stop the run"
		t.Parallel()
		candidates := artists(7, dueArtist)

		res := mirrorHeroes(ctx, newLogger(t), candidates, func(ctx context.Context, a *entity.Artist) (usecase.HeroMirrorResult, error) {
			if a.ID != candidates[5].ID && a.ID != candidates[6].ID {
				return usecase.HeroMirrorResult{Skip: entity.ArtistHeroSkipGone}, nil
			}
			return made(ctx, a)
		})

		assert.False(t, res.circuitBroken)
		assert.Equal(t, 5, res.skipped)
		assert.Equal(t, 2, res.made, "the next artist has its hero")
		assert.Zero(t, res.failed)
	})

	t.Run("skips between failures do not reset the count", func(t *testing.T) {
		t.Parallel()
		calls := 0

		res := mirrorHeroes(ctx, newLogger(t), artists(10, dueArtist), func(context.Context, *entity.Artist) (usecase.HeroMirrorResult, error) {
			calls++
			if calls%2 == 0 {
				return usecase.HeroMirrorResult{Skip: entity.ArtistHeroSkipGone}, nil
			}
			return usecase.HeroMirrorResult{}, apperr.New(codes.Unavailable, "down")
		})

		assert.True(t, res.circuitBroken, "fail, skip, fail, skip, fail")
		assert.Equal(t, 3, res.failed)
		assert.Equal(t, 2, res.skipped)
	})

	t.Run("acts on 2000 artists and leaves the rest for the next run", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "More artists than the limit"
		t.Parallel()
		// Artists with a current hero are not counted toward the limit.
		candidates := append(artists(300, currentArtist), artists(2500, func(id string) *entity.Artist { return dueArtist("due-" + id) })...)
		called := 0

		res := mirrorHeroes(ctx, newLogger(t), candidates, func(ctx context.Context, a *entity.Artist) (usecase.HeroMirrorResult, error) {
			called++
			return made(ctx, a)
		})

		assert.Equal(t, 2000, called)
		assert.Equal(t, 2000, res.made)
		assert.Equal(t, 500, res.waiting)
	})

	t.Run("stops when asked to shut down", func(t *testing.T) {
		t.Parallel()
		runCtx, cancel := context.WithCancel(ctx)
		calls := 0

		res := mirrorHeroes(runCtx, newLogger(t), artists(10, dueArtist), func(ctx context.Context, a *entity.Artist) (usecase.HeroMirrorResult, error) {
			calls++
			if calls == 4 {
				cancel()
			}
			return made(ctx, a)
		})

		assert.Equal(t, 4, calls)
		assert.Equal(t, 6, res.waiting)
	})

	t.Run("counts a removal", func(t *testing.T) {
		t.Parallel()
		res := mirrorHeroes(ctx, newLogger(t), artists(2, dueArtist), func(context.Context, *entity.Artist) (usecase.HeroMirrorResult, error) {
			return usecase.HeroMirrorResult{Removed: true}, nil
		})

		assert.Equal(t, 2, res.removed)
		assert.Zero(t, res.skipped)
	})
}

func TestMirrorHeroes_AskedToStop(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	logger, err := logging.New(logging.WithWriter(&logs), logging.WithFormat(logging.FormatJSON))
	require.NoError(t, err)
	ctx, stop := context.WithCancel(context.Background())

	res := mirrorHeroes(ctx, logger, artists(3, dueArtist), func(ctx context.Context, _ *entity.Artist) (usecase.HeroMirrorResult, error) {
		stop()
		return usecase.HeroMirrorResult{}, ctx.Err()
	})

	assert.Equal(t, mirrorResult{waiting: 3}, res, "the artist the stop cut off waits for the next run")
	assert.Empty(t, logs.String())
}
