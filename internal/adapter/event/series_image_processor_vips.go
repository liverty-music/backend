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
	img, err := openOnePass(original)
	if err != nil {
		return nil, err
	}
	defer img.Close()

	file, err := resizeAndEncodeWebP(img, maxWidth, seriesImageWebPQuality)
	if err != nil {
		if corrupt := checkPixels(original); corrupt != nil {
			return nil, corrupt
		}
		return nil, apperr.Wrap(err, codes.Internal, "make "+string(variant)+" variant")
	}
	return file, nil
}

// openOnePass opens an image whose pixels can be read once, from top to
// bottom. libvips then decodes it piece by piece while the variant is made,
// instead of first holding every pixel: 400 MB for the largest accepted image
// with 16 bits a channel.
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
// fails. libvips reads pixels only while a variant is made, so a file that is
// corrupt after its header fails there, as a failure to encode does; this tells
// the two apart.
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

	ep := vips.NewWebpExportParams()
	ep.Quality = quality
	ep.Lossless = false
	// img.RemoveMetadata() above clears header fields on the in-memory image,
	// but libvips' webp saver independently re-attaches EXIF/ICC/XMP from the
	// original source at save time unless explicitly told to strip; without
	// this the "no EXIF in the output" guarantee silently does not hold.
	ep.StripMetadata = true

	buf, _, err := clone.ExportWebp(ep)
	if err != nil {
		return nil, fmt.Errorf("export webp: %w", err)
	}
	return buf, nil
}
