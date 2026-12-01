//go:build !vips

package event

import (
	"context"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

// StubArtistHeroRenderer is the non-vips fallback that always fails. Unlike
// [StubSeriesImageProcessor], which reports an unusable upload, it fails with
// Internal: the artist-hero-mirror job must not read a binary built without
// libvips as "every original is unsafe" and skip every artist silently; the
// failures stop the run after three artists and are logged as errors.
type StubArtistHeroRenderer struct {
	logger *logging.Logger
}

var _ entity.ArtistHeroRenderer = (*StubArtistHeroRenderer)(nil)

// NewArtistHeroRenderer returns the stub renderer used when libvips is absent.
// Production binaries must be built with `CGO_ENABLED=1 go build -tags vips`.
func NewArtistHeroRenderer(logger *logging.Logger) entity.ArtistHeroRenderer {
	logger.Warn(context.Background(), "libvips not available: hero rendering always fails; rebuild with -tags vips for production")
	return &StubArtistHeroRenderer{logger: logger}
}

// Render always fails with Internal when libvips is not compiled in.
func (s *StubArtistHeroRenderer) Render(_ context.Context, _ []byte) ([]entity.ArtistHeroImage, error) {
	return nil, apperr.New(codes.Internal, "libvips not compiled in; rebuild with -tags vips")
}
