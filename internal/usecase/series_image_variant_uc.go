package usecase

import (
	"context"
	"errors"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// SeriesImageVariantUseCase is what the series image process does: it makes
// the variants of an uploaded image and stores nothing.
type SeriesImageVariantUseCase interface {
	// Render makes one variant of original. It decodes one image at a time,
	// because one image can need most of the process's memory; a call that
	// arrives during another waits for its turn until ctx ends.
	//
	// # Possible errors
	//
	//   - InvalidArgument: original is not an accepted image (another format,
	//     corrupt or over the size limits). The same original fails again.
	//   - DeadlineExceeded: another image was still being decoded when the
	//     deadline of ctx passed.
	//   - Canceled: the caller went away while it waited for its turn.
	//   - Internal: the variant could not be made for another reason.
	Render(ctx context.Context, original []byte, variant entity.SeriesImageVariant) ([]byte, error)
}

// seriesImageVariantUseCase implements SeriesImageVariantUseCase.
type seriesImageVariantUseCase struct {
	renderer entity.SeriesImageRenderer
	// turn holds one value while an image is being decoded.
	turn chan struct{}
}

// Compile-time interface check.
var _ SeriesImageVariantUseCase = (*seriesImageVariantUseCase)(nil)

// NewSeriesImageVariantUseCase creates a SeriesImageVariantUseCase. The limit
// of one image at a time holds for the calls of one instance, so a process
// creates only one.
func NewSeriesImageVariantUseCase(renderer entity.SeriesImageRenderer) SeriesImageVariantUseCase {
	return &seriesImageVariantUseCase{renderer: renderer, turn: make(chan struct{}, 1)}
}

// Render implements [SeriesImageVariantUseCase].
func (uc *seriesImageVariantUseCase) Render(ctx context.Context, original []byte, variant entity.SeriesImageVariant) ([]byte, error) {
	select {
	case uc.turn <- struct{}{}:
	case <-ctx.Done():
		return nil, turnNotReached(ctx)
	}
	// The decoder cannot be interrupted, so the turn ends when it returns, not
	// when the caller goes away.
	defer func() { <-uc.turn }()

	// select picks at random when both are ready: nobody waits for the answer
	// of a call whose context has ended.
	if ctx.Err() != nil {
		return nil, turnNotReached(ctx)
	}
	return uc.renderer.RenderVariant(ctx, original, variant)
}

// turnNotReached is the error of a call whose ctx ended before its turn.
func turnNotReached(ctx context.Context) error {
	code := codes.Canceled
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		code = codes.DeadlineExceeded
	}
	return apperr.Wrap(ctx.Err(), code, "another image was still being decoded")
}
