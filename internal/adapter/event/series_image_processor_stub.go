//go:build !vips

package event

import (
	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

// NewSeriesImageRenderer always fails: the series image process does nothing
// but decode, so a build without libvips must not start. A stub that refused
// every image would make the caller delete the originals.
func NewSeriesImageRenderer(_ *logging.Logger) (entity.SeriesImageRenderer, error) {
	return nil, apperr.New(codes.Internal, "libvips not compiled in; rebuild with CGO_ENABLED=1 go build -tags vips")
}
