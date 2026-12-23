package entity

import "context"

// SeriesImageVariant names one of the images made from the original of a
// SeriesImage and served to fans.
type SeriesImageVariant string

const (
	// SeriesImageVariantThumb is the thumbnail, at most 800 px wide.
	SeriesImageVariantThumb SeriesImageVariant = "thumb"
	// SeriesImageVariantLarge is the large image, at most 1920 px wide.
	SeriesImageVariantLarge SeriesImageVariant = "large"
)

// MaxWidth returns the greatest width of the variant in pixels, or 0 when v is
// not one of the variants. A narrower original keeps its own width.
func (v SeriesImageVariant) MaxWidth() int {
	switch v {
	case SeriesImageVariantThumb:
		return 800
	case SeriesImageVariantLarge:
		return 1920
	default:
		return 0
	}
}

// SeriesImageRenderer makes one variant from the original of a SeriesImage.
// Decoding an uploaded file is the step an attacker can aim at, so only the
// series image process (cmd/series-image-processor) decodes one.
type SeriesImageRenderer interface {
	// RenderVariant returns variant as a WebP image, with the aspect ratio of
	// original kept, nothing cropped and all embedded metadata removed. The
	// width, height and pixel count of original are checked before it is
	// fully decoded.
	//
	// # Possible errors
	//
	//   - InvalidArgument: original is not an accepted image (another format,
	//     corrupt or over the size limits), or variant is not a known one. The
	//     same call fails again.
	//   - Internal: the variant could not be made for another reason.
	RenderVariant(ctx context.Context, original []byte, variant SeriesImageVariant) ([]byte, error)
}
