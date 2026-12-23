//go:build vips

package event_test

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"

	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// turnedPhoto returns the JPEG a camera held upright writes: the pixels lie on
// their side, 2000 wide and 1000 high, and the EXIF orientation 6 says that
// their left edge is the top. The top of the photo is red and its bottom blue.
func turnedPhoto(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2000, 1000))
	for y := range 1000 {
		for x := range 2000 {
			c := color.RGBA{R: 255, A: 255}
			if x >= 1000 {
				c = color.RGBA{B: 255, A: 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, nil))
	exif := []byte{
		0xFF, 0xE1, 0, 34, 'E', 'x', 'i', 'f', 0, 0,
		'I', 'I', 0x2a, 0, 8, 0, 0, 0, // TIFF header, IFD0 at offset 8
		1, 0, // one entry
		0x12, 0x01, 3, 0, 1, 0, 0, 0, 6, 0, 0, 0, // Orientation, SHORT, 6
		0, 0, 0, 0, // no next IFD
	}
	data := buf.Bytes()
	return append(append(append([]byte{}, data[:2]...), exif...), data[2:]...)
}

// requireUpright checks that data is the turned photo upright, width pixels
// wide.
func requireUpright(t *testing.T, data []byte, width int) {
	t.Helper()
	img, _, err := image.Decode(bytes.NewReader(data))
	require.NoError(t, err)
	b := img.Bounds()
	require.Equal(t, [2]int{width, 2 * width}, [2]int{b.Dx(), b.Dy()})
	r, _, blue, _ := img.At(width/2, 10).RGBA()
	assert.Greater(t, r, blue, "the top is red")
	r, _, blue, _ = img.At(width/2, b.Dy()-10).RGBA()
	assert.Greater(t, blue, r, "the bottom is blue")
}

// @spec components/usecase/series-image/process "Photo taken with the phone upright"
func TestTurnedPhoto_IsStoredUpright(t *testing.T) {
	photo := turnedPhoto(t)
	logger := newTestLogger(t)

	t.Run("a series image variant", func(t *testing.T) {
		renderer, err := event.NewSeriesImageRenderer(logger)
		require.NoError(t, err)
		thumb, err := renderer.RenderVariant(t.Context(), photo, entity.SeriesImageVariantThumb)
		require.NoError(t, err)
		requireUpright(t, thumb, 800)
		large, err := renderer.RenderVariant(t.Context(), photo, entity.SeriesImageVariantLarge)
		require.NoError(t, err)
		requireUpright(t, large, 1000)
		assertNoEXIF(t, large)
	})

	t.Run("both variants of the previous release's consumer", func(t *testing.T) {
		thumb, large, err := event.NewSeriesImageProcessor(logger).ProcessImage(t.Context(), photo)
		require.NoError(t, err)
		requireUpright(t, thumb, 800)
		requireUpright(t, large, 1000)
	})

	t.Run("an artist hero image", func(t *testing.T) {
		images, err := event.NewArtistHeroRenderer(logger).Render(t.Context(), photo)
		require.NoError(t, err)
		require.NotEmpty(t, images)
		cfg, _, err := image.DecodeConfig(bytes.NewReader(images[0].Data))
		require.NoError(t, err)
		requireUpright(t, images[0].Data, cfg.Width)
	})
}
