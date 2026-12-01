package entity_test

import (
	"testing"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
)

// heroPixelWidths returns, for each offered width, the pixel width of its copy.
func heroPixelWidths(originalWidth, originalHeight int) (offered, pixels []int, sizes [][2]int) {
	for _, width := range entity.ArtistHeroWidths() {
		w, h := entity.ArtistHeroImageSize(width, originalWidth, originalHeight)
		offered = append(offered, width)
		pixels = append(pixels, w)
		sizes = append(sizes, [2]int{w, h})
	}
	return offered, pixels, sizes
}

func TestArtistHeroImageSize(t *testing.T) {
	t.Parallel()

	// @spec components/entity/artist-hero "Full-size original"
	t.Run("Full-size original", func(t *testing.T) {
		t.Parallel()
		offered, pixels, _ := heroPixelWidths(1920, 1080)
		assert.Equal(t, []int{640, 960, 1280, 1920}, offered)
		assert.Equal(t, []int{640, 960, 1280, 1920}, pixels)
	})

	// @spec components/entity/artist-hero "Narrower original"
	t.Run("Narrower original", func(t *testing.T) {
		t.Parallel()
		offered, pixels, _ := heroPixelWidths(1000, 562)
		assert.Equal(t, []int{640, 960, 1280, 1920}, offered)
		assert.Equal(t, []int{640, 960, 1000, 1000}, pixels)
	})

	// @spec components/entity/artist-hero "Aspect ratio kept"
	t.Run("Aspect ratio kept", func(t *testing.T) {
		t.Parallel()
		_, _, sizes := heroPixelWidths(1920, 1080)
		assert.Equal(t, [][2]int{{640, 360}, {960, 540}, {1280, 720}, {1920, 1080}}, sizes)
	})

	t.Run("is never smaller than one pixel high", func(t *testing.T) {
		t.Parallel()
		_, h := entity.ArtistHeroImageSize(640, 8000, 1)
		assert.Equal(t, 1, h)
	})
}

func TestNewArtistHero(t *testing.T) {
	t.Parallel()

	// @spec components/entity/artist-hero "Order"
	t.Run("Order", func(t *testing.T) {
		t.Parallel()
		images := []entity.ArtistHeroImage{{Width: 1280, Data: []byte("c")}, {Width: 640, Data: []byte("a")}, {Width: 960, Data: []byte("b")}}

		hero := entity.NewArtistHero("artist-1", "10361", images)

		var widths []int
		for _, img := range hero.Images {
			widths = append(widths, img.Width)
		}
		assert.Equal(t, []int{640, 960, 1280}, widths)
		assert.Equal(t, 1280, images[0].Width, "the given slice is not reordered")
	})
}

func TestArtistHero_Validate(t *testing.T) {
	t.Parallel()

	img := func(w int) entity.ArtistHeroImage { return entity.ArtistHeroImage{Width: w, Data: []byte("x")} }
	tests := []struct {
		name    string
		hero    *entity.ArtistHero
		wantErr bool
	}{
		{"valid", entity.NewArtistHero("a", "10361", []entity.ArtistHeroImage{img(640), img(960)}), false},
		{"no images", entity.NewArtistHero("a", "10361", nil), true},
		{"same width twice", entity.NewArtistHero("a", "10361", []entity.ArtistHeroImage{img(960), img(960)}), true},
		{"no artist", entity.NewArtistHero("", "10361", []entity.ArtistHeroImage{img(640)}), true},
		{"unsafe catalog id", entity.NewArtistHero("a", "../10361", []entity.ArtistHeroImage{img(640)}), true},
		{"empty catalog id", entity.NewArtistHero("a", "", []entity.ArtistHeroImage{img(640)}), true},
		{"non-positive width", entity.NewArtistHero("a", "10361", []entity.ArtistHeroImage{img(0)}), true},
		{"empty data", entity.NewArtistHero("a", "10361", []entity.ArtistHeroImage{{Width: 640}}), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.hero.Validate()
			if tt.wantErr {
				assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestIsValidFanartImageID(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]bool{
		"10361": true, "a_b-C9": true, "": false, "a/b": false, "a.b": false, "a b": false, "../x": false,
	} {
		assert.Equal(t, want, entity.IsValidFanartImageID(id), id)
	}
	long := make([]byte, 65)
	for i := range long {
		long[i] = 'a'
	}
	assert.False(t, entity.IsValidFanartImageID(string(long)))
	assert.True(t, entity.IsValidFanartImageID(string(long[:64])))
}

func TestArtist_HeroDue(t *testing.T) {
	t.Parallel()

	bg := func(ids ...string) *entity.Fanart {
		f := &entity.Fanart{}
		for i, id := range ids {
			// Later ids have more likes, so the last one is the best.
			f.ArtistBackground = append(f.ArtistBackground, entity.FanartImage{ID: id, URL: "https://assets.fanart.tv/" + id, Likes: i})
		}
		return f
	}
	tests := []struct {
		name   string
		fanart *entity.Fanart
		hero   *string
		want   bool
	}{
		{"background and no hero", bg("1"), nil, true},
		{"hero is the best background", bg("1", "2"), new("2"), false},
		{"best background changed", bg("1", "2"), new("1"), true},
		{"background withdrawn", &entity.Fanart{}, new("1"), true},
		{"no fanart and a hero", nil, new("1"), true},
		{"neither", nil, nil, false},
		{"fanart without backgrounds and no hero", &entity.Fanart{}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			a := &entity.Artist{Fanart: tt.fanart, HeroFanartImageID: tt.hero}
			assert.Equal(t, tt.want, a.HeroDue())
		})
	}
}

func TestFanart_BestBackground(t *testing.T) {
	t.Parallel()

	t.Run("most liked, first listed on a tie", func(t *testing.T) {
		t.Parallel()
		f := &entity.Fanart{ArtistBackground: []entity.FanartImage{{ID: "1", Likes: 3}, {ID: "2", Likes: 5}, {ID: "3", Likes: 5}}}
		best, ok := f.BestBackground()
		require.True(t, ok)
		assert.Equal(t, "2", best.ID)
	})
	t.Run("none", func(t *testing.T) {
		t.Parallel()
		var f *entity.Fanart
		_, ok := f.BestBackground()
		assert.False(t, ok)
		_, ok = (&entity.Fanart{}).BestBackground()
		assert.False(t, ok)
		assert.False(t, f.ListsBackground("1"))
	})
}
