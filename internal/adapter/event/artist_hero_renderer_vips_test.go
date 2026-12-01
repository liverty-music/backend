//go:build vips

package event_test

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"log"
	"os"
	"testing"

	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gradientJPEG returns a JPEG of the given size.
func gradientJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 255 / width), G: uint8(y * 255 / height), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}))
	return buf.Bytes()
}

// withEXIF inserts an APP1 EXIF segment holding a camera make right after the
// JPEG's start marker, as a camera does.
func withEXIF(t *testing.T, jpegData []byte) []byte {
	t.Helper()
	// "Exif\0\0", a little-endian TIFF header and one IFD entry (Make, ASCII, "Cam\0").
	payload := []byte{
		'E', 'x', 'i', 'f', 0, 0,
		'I', 'I', 0x2a, 0x00, 0x08, 0x00, 0x00, 0x00, // TIFF header, IFD0 at offset 8
		0x01, 0x00, // one entry
		0x0f, 0x01, 0x02, 0x00, 0x04, 0x00, 0x00, 0x00, 'C', 'a', 'm', 0x00, // Make, ASCII, 4 chars, inline
		0x00, 0x00, 0x00, 0x00, // no next IFD
	}
	segLen := len(payload) + 2
	seg := append([]byte{0xFF, 0xE1, byte(segLen >> 8), byte(segLen)}, payload...)
	require.Equal(t, []byte{0xFF, 0xD8}, jpegData[:2])
	return append(append(append([]byte{}, jpegData[:2]...), seg...), jpegData[2:]...)
}

// decodedSizes returns the pixel size of each image.
func decodedSizes(t *testing.T, images []entity.ArtistHeroImage) [][2]int {
	t.Helper()
	var sizes [][2]int
	for _, img := range images {
		cfg, format, err := image.DecodeConfig(bytes.NewReader(img.Data))
		require.NoError(t, err)
		require.Equal(t, "webp", format)
		sizes = append(sizes, [2]int{cfg.Width, cfg.Height})
	}
	return sizes
}

func offeredWidths(images []entity.ArtistHeroImage) []int {
	var widths []int
	for _, img := range images {
		widths = append(widths, img.Width)
	}
	return widths
}

// TestVipsHeroRenderer_Render exercises the real libvips-backed renderer. It
// runs only with `-tags vips`. Not parallel: vips.Startup mutates
// process-global libvips state.
func TestVipsHeroRenderer_Render(t *testing.T) {
	renderer := event.NewArtistHeroRenderer(newTestLogger(t))
	ctx := context.Background()

	t.Run("renders 640, 960, 1280 and 1920 px images at 16:9 from a 1920x1080 original", func(t *testing.T) {
		// @spec components/entity/artist-hero "Full-size original"
		// @spec components/entity/artist-hero "Aspect ratio kept"
		images, err := renderer.Render(ctx, gradientJPEG(t, 1920, 1080))

		require.NoError(t, err)
		assert.Equal(t, []int{640, 960, 1280, 1920}, offeredWidths(images))
		assert.Equal(t, [][2]int{{640, 360}, {960, 540}, {1280, 720}, {1920, 1080}}, decodedSizes(t, images))
	})

	t.Run("never enlarges: a 1000 px original gives 640, 960, 1000 and 1000 px", func(t *testing.T) {
		// @spec components/entity/artist-hero "Narrower original"
		images, err := renderer.Render(ctx, gradientJPEG(t, 1000, 562))

		require.NoError(t, err)
		assert.Equal(t, []int{640, 960, 1280, 1920}, offeredWidths(images))
		sizes := decodedSizes(t, images)
		var pixelWidths []int
		for _, s := range sizes {
			pixelWidths = append(pixelWidths, s[0])
		}
		assert.Equal(t, []int{640, 960, 1000, 1000}, pixelWidths)
	})

	t.Run("prints no libvips message to the standard logger", func(t *testing.T) {
		// govips' default handler prints informational messages through the
		// standard logger to stderr, which GKE reads as severity ERROR.
		var out bytes.Buffer
		log.SetOutput(&out)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })

		_, err := renderer.Render(ctx, gradientJPEG(t, 1920, 1080))

		require.NoError(t, err)
		assert.Empty(t, out.String())
	})

	t.Run("renders a real photograph of 4000x3000", func(t *testing.T) {
		photo, err := os.ReadFile("testdata/valid_photo_4000x3000.jpg")
		require.NoError(t, err)

		images, err := renderer.Render(ctx, photo)

		require.NoError(t, err)
		assert.Equal(t, [][2]int{{640, 480}, {960, 720}, {1280, 960}, {1920, 1440}}, decodedSizes(t, images))
	})

	t.Run("rejects a declared 10000x10000 image before decoding it", func(t *testing.T) {
		images, err := renderer.Render(ctx, fakePNGHeader(10000, 10000))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assert.Nil(t, images)
	})

	t.Run("rejects corrupt data", func(t *testing.T) {
		images, err := renderer.Render(ctx, []byte("not an image"))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assert.Nil(t, images)
	})

	t.Run("leaves no EXIF in any image", func(t *testing.T) {
		// @spec components/usecase/artist/mirror-hero "Valid original"
		// The use case's own test checks that a hero is made from the original;
		// this checks the other half, that the images carry no embedded metadata.
		original := withEXIF(t, gradientJPEG(t, 1920, 1080))
		require.Contains(t, string(original), "Exif", "the input carries an EXIF segment")

		images, err := renderer.Render(ctx, original)

		require.NoError(t, err)
		require.Len(t, images, 4)
		for _, img := range images {
			assertNoEXIF(t, img.Data)
		}
	})
}
