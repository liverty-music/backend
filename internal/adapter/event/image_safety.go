package event

import (
	"bytes"
	"fmt"
	"image"
	_ "image/jpeg" // Register the JPEG decoder for the magic-byte safety check below.
	_ "image/png"  // Register the PNG decoder for the magic-byte safety check below.

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	_ "golang.org/x/image/webp" // Register the WebP decoder for the magic-byte safety check below.
)

// maxPixels is the pre-decode safety limit: images whose decoded pixel count
// exceeds this value are rejected without a full decode (~50 MP).
const maxPixels = 50_000_000

// maxEdgePx is the per-dimension limit: any single edge exceeding this (8000 px)
// is rejected before the full decode.
const maxEdgePx = 8_000

// checkImageSafety reads only the header of data and returns its dimensions,
// or InvalidArgument when it is not a JPEG, PNG or WebP image, an edge is over
// maxEdgePx or the pixel count is over maxPixels. Every image processor of
// this package calls it before it decodes the image fully, so the processors
// cannot drift apart on what they accept.
//
// image.DecodeConfig is fast (it does not decode the full image) and catches
// invalid or corrupt headers and SVG (not registered, so an unknown format).
func checkImageSafety(data []byte) (image.Config, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return image.Config{}, apperr.Wrap(err, codes.InvalidArgument, "unsupported or unsafe image: decode config")
	}
	if format == "svg" || format == "" {
		return image.Config{}, apperr.New(codes.InvalidArgument, fmt.Sprintf("unsupported or unsafe image: format %q not allowed", format))
	}
	// Edge limit (before full decode).
	if cfg.Width > maxEdgePx || cfg.Height > maxEdgePx {
		return image.Config{}, apperr.New(codes.InvalidArgument, fmt.Sprintf("unsupported or unsafe image: image edge %dx%d exceeds limit %d",
			cfg.Width, cfg.Height, maxEdgePx))
	}
	// Pixel-count limit (before full decode).
	if int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return image.Config{}, apperr.New(codes.InvalidArgument, fmt.Sprintf("unsupported or unsafe image: pixel count %d exceeds limit %d",
			int64(cfg.Width)*int64(cfg.Height), maxPixels))
	}
	return cfg, nil
}
