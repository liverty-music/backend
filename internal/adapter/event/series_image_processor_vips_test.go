//go:build vips

package event_test

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"os"
	"testing"

	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSeriesImageRenderer_RenderVariant exercises the real libvips-backed
// renderer. It only runs when built with `-tags vips`, since it links libvips
// via CGO, and not in parallel: starting libvips changes process-global state.
func TestSeriesImageRenderer_RenderVariant(t *testing.T) {
	jpegOriginal, err := os.ReadFile("testdata/valid_photo_4000x3000.jpg")
	require.NoError(t, err)
	webpOriginal, err := os.ReadFile("testdata/valid_photo_4000x3000.webp")
	require.NoError(t, err)

	tests := []struct {
		name    string
		data    []byte
		wantErr error
	}{
		// @spec components/usecase/series-image/process "Valid photo"
		{name: "a 4000x3000 JPEG", data: jpegOriginal},
		// @spec components/usecase/series-image/process "WebP original"
		{name: "a 4000x3000 WebP, the same as a JPEG or PNG", data: webpOriginal},
		// @spec components/usecase/series-image/process "Decompression bomb"
		{name: "a declared 10000x10000 image is rejected before full decode", data: fakePNGHeader(10000, 10000), wantErr: apperr.ErrInvalidArgument},
		{name: "corrupt data is rejected", data: []byte("not an image"), wantErr: apperr.ErrInvalidArgument},
	}
	widths := map[entity.SeriesImageVariant]int{entity.SeriesImageVariantThumb: 800, entity.SeriesImageVariantLarge: 1920}

	for _, tt := range tests {
		for variant, width := range widths {
			t.Run(tt.name+", "+string(variant), func(t *testing.T) {
				renderer, err := event.NewSeriesImageRenderer(newTestLogger(t))
				require.NoError(t, err)

				got, err := renderer.RenderVariant(t.Context(), tt.data, variant)

				if tt.wantErr != nil {
					require.ErrorIs(t, err, tt.wantErr)
					assert.Nil(t, got)
					return
				}
				require.NoError(t, err)
				assertValidWebPVariant(t, got, width)
				assertNoEXIF(t, got)
			})
		}
	}
}

// assertValidWebPVariant asserts that data decodes as a WebP image resized
// down to exactly maxWidth (the original in these tests is always wider, so
// the resize cap is what determines the output width; aspect ratio is
// preserved and there is no cropping).
func assertValidWebPVariant(t *testing.T, data []byte, maxWidth int) {
	t.Helper()
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	require.NoError(t, err)
	assert.Equal(t, "webp", format)
	assert.Equal(t, maxWidth, cfg.Width)
}

// assertNoEXIF asserts that the encoded WebP bytes carry no EXIF chunk, i.e.
// metadata was stripped before encoding. It parses the RIFF/VP8X container
// structure rather than substring-matching "EXIF" in the raw bytes, since
// compressed VP8 pixel data can coincidentally contain that byte sequence.
func assertNoEXIF(t *testing.T, data []byte) {
	t.Helper()
	require.False(t, hasWebPEXIFChunk(data), "output WebP unexpectedly carries an EXIF chunk")
}

// hasWebPEXIFChunk reports whether a WebP file's VP8X extended-format header
// declares an EXIF chunk (flags bit 3; see the WebP container spec). A
// simple (non-extended) "VP8 " or "VP8L" file never carries metadata.
func hasWebPEXIFChunk(data []byte) bool {
	const vp8xFlagsOffset = 20
	if len(data) <= vp8xFlagsOffset {
		return false
	}
	if string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" || string(data[12:16]) != "VP8X" {
		return false
	}
	const exifFlagBit = 0x08
	return data[vp8xFlagsOffset]&exifFlagBit != 0
}

// fakePNGHeader builds a minimal PNG (signature + IHDR chunk only, no pixel
// data) declaring the given width and height. image.DecodeConfig reads only
// the IHDR chunk, so this is enough to exercise the pre-decode safety check
// without needing a real (and enormous) decompression-bomb fixture.
func fakePNGHeader(width, height uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})

	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // color type: truecolor

	length := make([]byte, 4)
	binary.BigEndian.PutUint32(length, uint32(len(ihdr)))
	buf.Write(length)
	buf.WriteString("IHDR")
	buf.Write(ihdr)
	crc := crc32.ChecksumIEEE(append([]byte("IHDR"), ihdr...))
	crcBytes := make([]byte, 4)
	binary.BigEndian.PutUint32(crcBytes, crc)
	buf.Write(crcBytes)

	return buf.Bytes()
}
