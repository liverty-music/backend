package usecase_test

import (
	"context"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type heroMirrorDeps struct {
	artistRepo *mocks.MockArtistRepository
	source     *mocks.MockArtistHeroSource
	renderer   *mocks.MockArtistHeroRenderer
	store      *mocks.MockArtistHeroStore
	uc         usecase.ArtistHeroMirrorUseCase
}

func newHeroMirrorDeps(t *testing.T) *heroMirrorDeps {
	t.Helper()
	d := &heroMirrorDeps{
		artistRepo: mocks.NewMockArtistRepository(t),
		source:     mocks.NewMockArtistHeroSource(t),
		renderer:   mocks.NewMockArtistHeroRenderer(t),
		store:      mocks.NewMockArtistHeroStore(t),
	}
	d.uc = usecase.NewArtistHeroMirrorUseCase(d.artistRepo, d.source, d.renderer, d.store, newTestLogger(t))
	return d
}

const heroArtistID = "0192f6a0-0000-7000-8000-000000000001"

func heroBackground(id string, likes int) entity.FanartImage {
	return entity.FanartImage{ID: id, URL: "https://assets.fanart.tv/fanart/music/x/artistbackground/" + id + ".jpg", Likes: likes}
}

// heroArtist is an artist whose fanart lists the given backgrounds (the most
// liked is the last one) and whose hero was made from heroID (none when empty).
func heroArtist(heroID string, backgrounds ...entity.FanartImage) *entity.Artist {
	a := &entity.Artist{ID: heroArtistID, Name: "Artist", MBID: "5b11f448-2d57-455b-8292-629df8357062"}
	if len(backgrounds) > 0 {
		a.Fanart = &entity.Fanart{ArtistBackground: backgrounds}
	}
	if heroID != "" {
		a.HeroFanartImageID = &heroID
	}
	return a
}

var heroImages = []entity.ArtistHeroImage{
	{Width: 640, Data: []byte("a")}, {Width: 960, Data: []byte("b")}, {Width: 1280, Data: []byte("c")}, {Width: 1920, Data: []byte("d")},
}

// expectMade sets up the fetch, render and store of a hero made from the
// background and returns the Store call, so later steps can be ordered after it.
func (d *heroMirrorDeps) expectMade(ctx context.Context, bg entity.FanartImage) *mock.Call {
	original := []byte("original-" + bg.ID)
	d.source.EXPECT().FetchOriginal(ctx, bg.URL).Return(original, entity.ArtistHeroSkipNone, nil).Once()
	d.renderer.EXPECT().Render(ctx, original).Return(heroImages, nil).Once()
	return d.store.EXPECT().Store(ctx, entity.NewArtistHero(heroArtistID, bg.ID, heroImages)).Return(nil).Once()
}

func TestArtistHeroMirrorUseCase_MirrorHero(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("makes the hero for an artist without one", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Artist without a hero"
		// @spec components/usecase/artist/mirror-hero "Valid original"
		t.Parallel()
		d := newHeroMirrorDeps(t)
		bg := heroBackground("10361", 5)
		d.expectMade(ctx, bg)
		d.artistRepo.EXPECT().UpdateHero(ctx, heroArtistID, &bg.ID).Return(nil).Once()

		res, err := d.uc.MirrorHero(ctx, heroArtist("", bg))

		require.NoError(t, err)
		assert.True(t, res.Made)
		assert.False(t, res.Removed)
	})

	t.Run("does nothing when the hero is already current", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Hero already current"
		t.Parallel()
		d := newHeroMirrorDeps(t) // no expectations: any call fails the test

		res, err := d.uc.MirrorHero(ctx, heroArtist("10361", heroBackground("10361", 5)))

		require.NoError(t, err)
		assert.False(t, res.Acted())
	})

	t.Run("does nothing for an artist with neither a background nor a hero", func(t *testing.T) {
		t.Parallel()
		d := newHeroMirrorDeps(t)

		res, err := d.uc.MirrorHero(ctx, heroArtist(""))

		require.NoError(t, err)
		assert.False(t, res.Acted())
	})

	t.Run("stores the new hero, deletes the old one and records the new id, in that order", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Best background changed"
		t.Parallel()
		d := newHeroMirrorDeps(t)
		bgA, bgB := heroBackground("A", 1), heroBackground("B", 9)
		stored := d.expectMade(ctx, bgB)
		deleted := d.store.EXPECT().Delete(ctx, heroArtistID, "A").Return(nil).Once().NotBefore(stored)
		d.artistRepo.EXPECT().UpdateHero(ctx, heroArtistID, &bgB.ID).Return(nil).Once().NotBefore(deleted)

		res, err := d.uc.MirrorHero(ctx, heroArtist("A", bgA, bgB))

		require.NoError(t, err)
		assert.True(t, res.Made)
	})

	t.Run("fails and records nothing when deleting the replaced hero fails", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "A step fails"
		t.Parallel()
		d := newHeroMirrorDeps(t)
		bgA, bgB := heroBackground("A", 1), heroBackground("B", 9)
		d.expectMade(ctx, bgB)
		d.store.EXPECT().Delete(ctx, heroArtistID, "A").Return(apperr.New(codes.Unavailable, "storage down")).Once()
		// UpdateHero is not expected: hero_fanart_image_id is still A.

		_, err := d.uc.MirrorHero(ctx, heroArtist("A", bgA, bgB))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("deletes the hero and removes its id when the background is withdrawn", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Background withdrawn at the catalog"
		t.Parallel()
		d := newHeroMirrorDeps(t)
		artist := heroArtist("A")
		artist.Fanart = &entity.Fanart{ArtistThumb: []entity.FanartImage{{ID: "1"}}}
		deleted := d.store.EXPECT().Delete(ctx, heroArtistID, "A").Return(nil).Once()
		d.artistRepo.EXPECT().UpdateHero(ctx, heroArtistID, (*string)(nil)).Return(nil).Once().NotBefore(deleted)

		res, err := d.uc.MirrorHero(ctx, artist)

		require.NoError(t, err)
		assert.True(t, res.Removed)
		assert.False(t, res.Made)
	})

	t.Run("removes the withdrawn hero when the only listed background cannot be used", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Withdrawn image and an unusable new background"
		t.Parallel()
		d := newHeroMirrorDeps(t)
		bgB := heroBackground("B", 1)
		d.source.EXPECT().FetchOriginal(ctx, bgB.URL).Return(nil, entity.ArtistHeroSkipGone, nil).Once()
		deleted := d.store.EXPECT().Delete(ctx, heroArtistID, "A").Return(nil).Once()
		d.artistRepo.EXPECT().UpdateHero(ctx, heroArtistID, (*string)(nil)).Return(nil).Once().NotBefore(deleted)

		res, err := d.uc.MirrorHero(ctx, heroArtist("A", bgB))

		require.NoError(t, err)
		assert.True(t, res.Removed)
		assert.False(t, res.Made)
		assert.Equal(t, entity.ArtistHeroSkipGone, res.Skip)
	})

	t.Run("keeps a hero whose image is still listed when the new best background cannot be used", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Still listed but no longer best, new background unusable"
		t.Parallel()
		d := newHeroMirrorDeps(t)
		bgA, bgB := heroBackground("A", 1), heroBackground("B", 9)
		d.source.EXPECT().FetchOriginal(ctx, bgB.URL).Return(nil, entity.ArtistHeroSkipGone, nil).Once()
		// No Delete, no UpdateHero.

		res, err := d.uc.MirrorHero(ctx, heroArtist("A", bgA, bgB))

		require.NoError(t, err)
		assert.False(t, res.Made)
		assert.False(t, res.Removed)
		assert.Equal(t, entity.ArtistHeroSkipGone, res.Skip)
	})

	t.Run("fails and keeps the id when deleting a withdrawn hero fails", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Deletion fails"
		t.Parallel()
		d := newHeroMirrorDeps(t)
		artist := heroArtist("A")
		d.store.EXPECT().Delete(ctx, heroArtistID, "A").Return(apperr.New(codes.Unavailable, "storage down")).Once()

		_, err := d.uc.MirrorHero(ctx, artist)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("gives no hero and succeeds for an original on another host", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Other host"
		t.Parallel()
		d := newHeroMirrorDeps(t)
		bg := heroBackground("10361", 5)
		d.source.EXPECT().FetchOriginal(ctx, bg.URL).Return(nil, entity.ArtistHeroSkipOtherHost, nil).Once()

		res, err := d.uc.MirrorHero(ctx, heroArtist("", bg))

		require.NoError(t, err)
		assert.False(t, res.Made)
		assert.Equal(t, entity.ArtistHeroSkipOtherHost, res.Skip)
	})

	t.Run("gives no hero and succeeds when the host redirects", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Redirect"
		t.Parallel()
		d := newHeroMirrorDeps(t)
		bg := heroBackground("10361", 5)
		d.source.EXPECT().FetchOriginal(ctx, bg.URL).Return(nil, entity.ArtistHeroSkipRedirect, nil).Once()

		res, err := d.uc.MirrorHero(ctx, heroArtist("", bg))

		require.NoError(t, err)
		assert.Equal(t, entity.ArtistHeroSkipRedirect, res.Skip)
	})

	t.Run("gives no hero and succeeds when the original is gone", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Original gone"
		t.Parallel()
		d := newHeroMirrorDeps(t)
		bg := heroBackground("10361", 5)
		d.source.EXPECT().FetchOriginal(ctx, bg.URL).Return(nil, entity.ArtistHeroSkipGone, nil).Once()

		res, err := d.uc.MirrorHero(ctx, heroArtist("", bg))

		require.NoError(t, err)
		assert.Equal(t, entity.ArtistHeroSkipGone, res.Skip)
	})

	t.Run("gives no hero and succeeds when the original is too large", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Original too large"
		t.Parallel()
		d := newHeroMirrorDeps(t)
		bg := heroBackground("10361", 5)
		d.source.EXPECT().FetchOriginal(ctx, bg.URL).Return(nil, entity.ArtistHeroSkipTooLarge, nil).Once()

		res, err := d.uc.MirrorHero(ctx, heroArtist("", bg))

		require.NoError(t, err)
		assert.Equal(t, entity.ArtistHeroSkipTooLarge, res.Skip)
	})

	t.Run("gives no hero and succeeds when the original fails a safety check", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Decompression bomb"
		t.Parallel()
		d := newHeroMirrorDeps(t)
		bg := heroBackground("10361", 5)
		d.source.EXPECT().FetchOriginal(ctx, bg.URL).Return([]byte("bomb"), entity.ArtistHeroSkipNone, nil).Once()
		d.renderer.EXPECT().Render(ctx, []byte("bomb")).Return(nil, apperr.New(codes.InvalidArgument, "10000x10000")).Once()

		res, err := d.uc.MirrorHero(ctx, heroArtist("", bg))

		require.NoError(t, err)
		assert.False(t, res.Made)
		assert.Equal(t, entity.ArtistHeroSkipUnsafeImage, res.Skip)
	})

	t.Run("skips a catalog image id that is not safe in an object key, without fetching", func(t *testing.T) {
		t.Parallel()
		d := newHeroMirrorDeps(t)

		res, err := d.uc.MirrorHero(ctx, heroArtist("", heroBackground("../etc", 5)))

		require.NoError(t, err)
		assert.Equal(t, entity.ArtistHeroSkipUnsafeImageID, res.Skip)
	})

	t.Run("fails with Unavailable and stores nothing when the image host cannot be reached", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Image host unreachable"
		t.Parallel()
		d := newHeroMirrorDeps(t)
		bg := heroBackground("10361", 5)
		d.source.EXPECT().FetchOriginal(ctx, bg.URL).Return(nil, entity.ArtistHeroSkipNone, apperr.New(codes.Unavailable, "unreachable")).Once()

		_, err := d.uc.MirrorHero(ctx, heroArtist("", bg))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("fails with Unavailable and stores nothing when the image host rate-limits", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Image host rate-limits"
		t.Parallel()
		d := newHeroMirrorDeps(t)
		bg := heroBackground("10361", 5)
		d.source.EXPECT().FetchOriginal(ctx, bg.URL).Return(nil, entity.ArtistHeroSkipNone, apperr.New(codes.Unavailable, "status 429")).Once()

		_, err := d.uc.MirrorHero(ctx, heroArtist("A", bg))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("fails with NotFound when recording the hero fails with it", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Recording fails"
		t.Parallel()
		d := newHeroMirrorDeps(t)
		bg := heroBackground("10361", 5)
		d.expectMade(ctx, bg)
		d.artistRepo.EXPECT().UpdateHero(ctx, heroArtistID, &bg.ID).Return(apperr.New(codes.NotFound, "artist not found")).Once()

		_, err := d.uc.MirrorHero(ctx, heroArtist("", bg))

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("returns a rendering failure other than a safety check unchanged", func(t *testing.T) {
		t.Parallel()
		d := newHeroMirrorDeps(t)
		bg := heroBackground("10361", 5)
		d.source.EXPECT().FetchOriginal(ctx, bg.URL).Return([]byte("x"), entity.ArtistHeroSkipNone, nil).Once()
		d.renderer.EXPECT().Render(ctx, []byte("x")).Return(nil, apperr.New(codes.Internal, "libvips not compiled in")).Once()

		_, err := d.uc.MirrorHero(ctx, heroArtist("", bg))

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})

	t.Run("fails and stores nothing more when storing the images fails", func(t *testing.T) {
		t.Parallel()
		d := newHeroMirrorDeps(t)
		bg := heroBackground("10361", 5)
		original := []byte("original")
		d.source.EXPECT().FetchOriginal(ctx, bg.URL).Return(original, entity.ArtistHeroSkipNone, nil).Once()
		d.renderer.EXPECT().Render(ctx, original).Return(heroImages, nil).Once()
		d.store.EXPECT().Store(ctx, mock.Anything).Return(apperr.New(codes.Unavailable, "storage down")).Once()

		_, err := d.uc.MirrorHero(ctx, heroArtist("A", bg))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}
