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

// vipsProcessor implements entity.SeriesImageProcessor using libvips via govips.
// Build with: CGO_ENABLED=1 go build -tags vips
type vipsProcessor struct {
	logger *logging.Logger
}

// Compile-time interface checks.
var (
	_ entity.SeriesImageProcessor = (*vipsProcessor)(nil)
	_ entity.SeriesImageRenderer  = (*vipsProcessor)(nil)
)

// NewSeriesImageProcessor returns the production vips-backed processor.
func NewSeriesImageProcessor(logger *logging.Logger) entity.SeriesImageProcessor {
	startVips(logger)
	return &vipsProcessor{logger: logger}
}

// NewSeriesImageRenderer returns the vips-backed renderer of the series image
// process. It never fails in a build with libvips.
func NewSeriesImageRenderer(logger *logging.Logger) (entity.SeriesImageRenderer, error) {
	startVips(logger)
	return &vipsProcessor{logger: logger}, nil
}

// RenderVariant implements [entity.SeriesImageRenderer] using libvips.
func (p *vipsProcessor) RenderVariant(_ context.Context, original []byte, variant entity.SeriesImageVariant) ([]byte, error) {
	maxWidth := variant.MaxWidth()
	if maxWidth == 0 {
		return nil, apperr.New(codes.InvalidArgument, fmt.Sprintf("unknown series image variant %q", variant))
	}
	if _, err := checkImageSafety(original); err != nil {
		return nil, err
	}
	if err := checkPixels(original); err != nil {
		return nil, err
	}
	file, err := thumbnailWebP(original, maxWidth, seriesImageWebPQuality)
	if err != nil {
		return nil, apperr.Wrap(err, codes.Internal, "make "+string(variant)+" variant")
	}
	return file, nil
}

// thumbnailWebP returns original as a WebP at most maxWidth pixels wide, upright
// and without metadata. libvips makes a thumbnail in one pass over the original:
// it reads it piece by piece, makes it smaller, and only then turns the small
// image as the camera's orientation tag says. The height is not limited.
func thumbnailWebP(original []byte, maxWidth, quality int) ([]byte, error) {
	img, err := vips.LoadThumbnailFromBuffer(original, maxWidth, noHeightLimit, vips.InterestingNone, vips.SizeDown, vips.NewImportParams())
	if err != nil {
		return nil, fmt.Errorf("thumbnail: %w", err)
	}
	defer img.Close()
	return encodeWebP(img, quality)
}

// noHeightLimit is the largest height libvips accepts for a thumbnail.
const noHeightLimit = 10_000_000

// openOnePass opens an image whose pixels can be read once, from top to
// bottom. libvips then decodes it piece by piece instead of first holding every
// pixel: 400 MB for the largest accepted image with 16 bits a channel.
func openOnePass(data []byte) (*vips.ImageRef, error) {
	params := vips.NewImportParams()
	params.Access.Set(vips.AccessSequential)
	img, err := vips.LoadImageFromBuffer(data, params)
	if err != nil {
		return nil, apperr.Wrap(err, codes.InvalidArgument, "unsupported or unsafe image: vips load")
	}
	return img, nil
}

// checkPixels reads every pixel of data and returns InvalidArgument when that
// fails. The thumbnail of a file that is cut off after its header would
// otherwise succeed, with the missing part grey.
func checkPixels(data []byte) error {
	img, err := openOnePass(data)
	if err != nil {
		return err
	}
	defer img.Close()
	if _, err := img.Average(); err != nil {
		return apperr.Wrap(err, codes.InvalidArgument, "unsupported or unsafe image: corrupt pixels")
	}
	return nil
}

// ProcessImage decodes raw image bytes using libvips, applies safety limits,
// strips EXIF, and encodes WebP thumb (≤800 w) and large (≤1920 w) variants
// with aspect ratio preserved and no cropping.
func (p *vipsProcessor) ProcessImage(ctx context.Context, data []byte) (thumb []byte, large []byte, err error) {
	// Magic-byte + header-first safety check (see checkImageSafety).
	if _, err := checkImageSafety(data); err != nil {
		return nil, nil, err
	}

	// Load via libvips.
	img, err := vips.NewImageFromBuffer(data)
	if err != nil {
		return nil, nil, apperr.Wrap(err, codes.InvalidArgument, "unsupported or unsafe image: vips load")
	}
	defer img.Close()

	// Turn the pixels as the camera's orientation tag says, before the tag goes.
	if err := img.AutoRotate(); err != nil {
		return nil, nil, apperr.Wrap(err, codes.Internal, "turn upright")
	}

	// Strip EXIF / ICC profile metadata.
	if err := img.RemoveMetadata(); err != nil {
		return nil, nil, apperr.Wrap(err, codes.Internal, "strip metadata")
	}

	// Encode thumb (max 800 w, aspect-preserved, no crop).
	thumb, err = resizeAndEncodeWebP(img, 800, seriesImageWebPQuality)
	if err != nil {
		return nil, nil, apperr.Wrap(err, codes.Internal, "encode thumb")
	}

	// Encode large (max 1920 w, aspect-preserved, no crop).
	large, err = resizeAndEncodeWebP(img, 1920, seriesImageWebPQuality)
	if err != nil {
		return nil, nil, apperr.Wrap(err, codes.Internal, "encode large")
	}

	return thumb, large, nil
}

// seriesImageWebPQuality is the WebP quality of the series image variants.
const seriesImageWebPQuality = 85

// resizeAndEncodeWebP resizes img to at most maxWidth pixels wide (preserving
// aspect ratio, no crop) and returns the WebP-encoded bytes at the given
// quality.
func resizeAndEncodeWebP(img *vips.ImageRef, maxWidth, quality int) ([]byte, error) {
	// Clone so we can resize independently for each variant.
	clone, err := img.Copy()
	if err != nil {
		return nil, fmt.Errorf("clone image: %w", err)
	}
	defer clone.Close()

	w := clone.Width()
	if w > maxWidth {
		scale := float64(maxWidth) / float64(w)
		if err := clone.Resize(scale, vips.KernelLanczos3); err != nil {
			return nil, fmt.Errorf("resize: %w", err)
		}
	}

	return encodeWebP(clone, quality)
}

// encodeWebP returns img as a lossy WebP without metadata.
func encodeWebP(img *vips.ImageRef, quality int) ([]byte, error) {
	ep := vips.NewWebpExportParams()
	ep.Quality = quality
	ep.Lossless = false
	// img.RemoveMetadata() clears header fields on the in-memory image, but
	// libvips' webp saver independently re-attaches EXIF/ICC/XMP from the
	// original source at save time unless explicitly told to strip; without
	// this the "no EXIF in the output" guarantee silently does not hold.
	ep.StripMetadata = true

	buf, _, err := img.ExportWebp(ep)
	if err != nil {
		return nil, fmt.Errorf("export webp: %w", err)
	}
	return buf, nil
}
