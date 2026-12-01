package event_test

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/jpeg"
	"testing"

	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pngHeader builds a minimal PNG (signature and IHDR chunk, no pixel data)
// declaring width x height; image.DecodeConfig reads only the IHDR chunk.
func pngHeader(width, height uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8
	ihdr[9] = 2
	length := make([]byte, 4)
	binary.BigEndian.PutUint32(length, uint32(len(ihdr)))
	buf.Write(length)
	buf.WriteString("IHDR")
	buf.Write(ihdr)
	crc := make([]byte, 4)
	binary.BigEndian.PutUint32(crc, crc32.ChecksumIEEE(append([]byte("IHDR"), ihdr...)))
	buf.Write(crc)
	return buf.Bytes()
}

func TestCheckImageSafety(t *testing.T) {
	t.Parallel()

	var jpegBuf bytes.Buffer
	require.NoError(t, jpeg.Encode(&jpegBuf, image.NewRGBA(image.Rect(0, 0, 40, 30)), nil))

	t.Run("returns the dimensions of a JPEG", func(t *testing.T) {
		t.Parallel()
		cfg, err := event.CheckImageSafety(jpegBuf.Bytes())
		require.NoError(t, err)
		assert.Equal(t, 40, cfg.Width)
		assert.Equal(t, 30, cfg.Height)
	})

	t.Run("accepts the limits themselves", func(t *testing.T) {
		t.Parallel()
		// 8000 x 6250 is 50,000,000 pixels with an edge of 8000.
		_, err := event.CheckImageSafety(pngHeader(8000, 6250))
		assert.NoError(t, err)
	})

	for name, data := range map[string][]byte{
		"an edge over 8000 px":   pngHeader(8001, 100),
		"a declared 10000x10000": pngHeader(10000, 10000),
		"more than 50 MP":        pngHeader(8000, 6251),
		"corrupt data":           []byte("not an image"),
		"an SVG":                 []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"/>`),
		"no data":                nil,
	} {
		t.Run("rejects "+name, func(t *testing.T) {
			t.Parallel()
			_, err := event.CheckImageSafety(data)
			assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		})
	}
}
