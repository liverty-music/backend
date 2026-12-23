package usecase_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// @spec components/infrastructure/backend/process/series-image-isolation "Two images at once"
func TestSeriesImageVariantUseCase_Render_OneImageAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const decoding = 3 * time.Second
		type span struct{ start, end time.Time }
		var spans []span // appended without a lock: only one call may run at a time
		renderer := mocks.NewMockSeriesImageRenderer(t)
		renderer.EXPECT().RenderVariant(mock.Anything, mock.Anything, entity.SeriesImageVariantThumb).
			RunAndReturn(func(context.Context, []byte, entity.SeriesImageVariant) ([]byte, error) {
				s := span{start: time.Now()}
				time.Sleep(decoding)
				s.end = time.Now()
				spans = append(spans, s)
				return []byte("webp"), nil
			}).Times(2)
		uc := usecase.NewSeriesImageVariantUseCase(renderer)

		var wg sync.WaitGroup
		for _, original := range []string{"first", "second"} {
			wg.Go(func() {
				got, err := uc.Render(t.Context(), []byte(original), entity.SeriesImageVariantThumb)
				assert.NoError(t, err)
				assert.Equal(t, []byte("webp"), got)
			})
		}
		wg.Wait()

		require.Len(t, spans, 2)
		assert.Equal(t, spans[0].end, spans[1].start, "the second image is decoded once the first is done")
	})
}

func TestSeriesImageVariantUseCase_Render_CallerDoesNotWaitForever(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// end ends the waiting call's context.
		end  func(ctx context.Context) (context.Context, context.CancelFunc)
		want error
	}{
		{
			name: "fails with DeadlineExceeded when the deadline passes",
			end: func(ctx context.Context) (context.Context, context.CancelFunc) {
				return context.WithTimeout(ctx, time.Second)
			},
			want: apperr.ErrDeadlineExceeded,
		},
		{
			name: "fails with Canceled when the caller goes away",
			end: func(ctx context.Context) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(ctx)
				time.AfterFunc(time.Second, cancel)
				return ctx, cancel
			},
			want: apperr.ErrCanceled,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// One expected call: the waiting image is never decoded.
				renderer := mocks.NewMockSeriesImageRenderer(t)
				renderer.EXPECT().RenderVariant(mock.Anything, []byte("first"), entity.SeriesImageVariantLarge).
					RunAndReturn(func(context.Context, []byte, entity.SeriesImageVariant) ([]byte, error) {
						time.Sleep(time.Minute)
						return []byte("webp"), nil
					}).Once()
				uc := usecase.NewSeriesImageVariantUseCase(renderer)
				var wg sync.WaitGroup
				wg.Go(func() {
					_, err := uc.Render(t.Context(), []byte("first"), entity.SeriesImageVariantLarge)
					assert.NoError(t, err)
				})
				synctest.Wait()
				ctx, cancel := tt.end(t.Context())
				defer cancel()

				_, err := uc.Render(ctx, []byte("second"), entity.SeriesImageVariantLarge)

				assert.ErrorIs(t, err, tt.want)
				wg.Wait()
			})
		})
	}
}

func TestSeriesImageVariantUseCase_Render_FailureFreesTheTurn(t *testing.T) {
	t.Parallel()
	renderer := mocks.NewMockSeriesImageRenderer(t)
	renderer.EXPECT().RenderVariant(mock.Anything, []byte("bad"), entity.SeriesImageVariantThumb).
		Return(nil, apperr.New(codes.InvalidArgument, "corrupt")).Twice()
	uc := usecase.NewSeriesImageVariantUseCase(renderer)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	for range 2 {
		_, err := uc.Render(ctx, []byte("bad"), entity.SeriesImageVariantThumb)
		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	}
}
