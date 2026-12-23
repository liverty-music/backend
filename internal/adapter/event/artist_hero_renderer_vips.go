//go:build vips

package event

import (
	"context"
	"fmt"

	"github.com/davidbyttow/govips/v2/vips"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

// artistHeroWebPQuality is the WebP quality of the hero images: between the
// q75 and q85 sizes measured for the change (OpenSpec serve-artist-hero-from-own-cdn,
// design decision 5).
const artistHeroWebPQuality = 80

// vipsHeroRenderer implements entity.ArtistHeroRenderer using libvips via
// govips. Build with: CGO_ENABLED=1 go build -tags vips
type vipsHeroRenderer struct {
	logger *logging.Logger
}

var _ entity.ArtistHeroRenderer = (*vipsHeroRenderer)(nil)

// NewArtistHeroRenderer returns the production vips-backed renderer.
func NewArtistHeroRenderer(logger *logging.Logger) entity.ArtistHeroRenderer {
	startVips(logger)
	return &vipsHeroRenderer{logger: logger}
}

// Render checks the original's header (see checkImageSafety), loads it with
// libvips and returns one WebP image for each hero width, narrowest first.
// An image is never enlarged: when the original is narrower than a width, that
// image has the original's own width. Aspect ratio is kept, nothing is
// cropped, the image is upright and all metadata is removed.
func (r *vipsHeroRenderer) Render(_ context.Context, original []byte) ([]entity.ArtistHeroImage, error) {
	if _, err := checkImageSafety(original); err != nil {
		return nil, err
	}
	img, err := vips.NewImageFromBuffer(original)
	if err != nil {
		return nil, apperr.Wrap(err, codes.InvalidArgument, "unsupported or unsafe image: vips load")
	}
	defer img.Close()

	if err := img.AutoRotate(); err != nil {
		return nil, apperr.Wrap(err, codes.Internal, "turn upright")
	}
	if err := img.RemoveMetadata(); err != nil {
		return nil, apperr.Wrap(err, codes.Internal, "strip metadata")
	}

	var images []entity.ArtistHeroImage
	for _, width := range entity.ArtistHeroWidths() {
		pixelWidth, _ := entity.ArtistHeroImageSize(width, img.Width(), img.Height())
		data, err := resizeAndEncodeWebP(img, pixelWidth, artistHeroWebPQuality)
		if err != nil {
			return nil, apperr.Wrap(err, codes.Internal, fmt.Sprintf("encode hero image of width %d", width))
		}
		images = append(images, entity.ArtistHeroImage{Width: width, Data: data})
	}
	return images, nil
}
