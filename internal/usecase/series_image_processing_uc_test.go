package usecase_test

import (
	"context"
	"errors"
	"maps"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

const (
	processedOriginal = "the bytes of the original"
	processedVariant  = "the bytes of a variant"
)

// imageWorld is the storage and the rows of one SeriesImage being processed.
// The ports change it, so a step that runs twice shows.
type imageWorld struct {
	// cover is the Series' cover; empty when it has none.
	cover string
	// seriesGone and newerCover make ReplaceCover fail as the repository does.
	seriesGone, newerCover bool
	imageRow, original     bool
	served                 map[string]bool
	rendered               int
}

type imageDeps struct {
	images   *entitymocks.MockSeriesImageRepository
	storer   *ucmocks.MockImageStorer
	renderer *entitymocks.MockSeriesImageRenderer
	uc       usecase.SeriesImageProcessingUseCase
}

func newImageDeps(t *testing.T) *imageDeps {
	t.Helper()
	d := &imageDeps{images: entitymocks.NewMockSeriesImageRepository(t), storer: ucmocks.NewMockImageStorer(t), renderer: entitymocks.NewMockSeriesImageRenderer(t)}
	d.uc = usecase.NewSeriesImageProcessingUseCase(d.images, d.storer, d.renderer, usecase.StorageBuckets{Internal: "originals", Served: "served"}, newTestLogger(t))
	return d
}

// in makes the ports read and change w. The previous cover is "old".
func (d *imageDeps) in(w *imageWorld) {
	d.images.EXPECT().Get(anyCtx, "new").RunAndReturn(func(context.Context, string) (*entity.SeriesImage, error) {
		if !w.imageRow {
			return nil, apperr.New(codes.NotFound, "no image")
		}
		return &entity.SeriesImage{ID: "new", OrganizerID: "org"}, nil
	}).Maybe()
	d.images.EXPECT().Delete(anyCtx, "new").RunAndReturn(func(context.Context, string) error { w.imageRow = false; return nil }).Maybe()
	d.images.EXPECT().ReplaceCover(anyCtx, "series", "new").RunAndReturn(func(context.Context, string, string) (string, error) {
		switch {
		case w.seriesGone:
			return "", apperr.New(codes.NotFound, "no series")
		case w.newerCover:
			return "", apperr.New(codes.FailedPrecondition, "the series has a newer cover")
		case w.cover == "new":
			return "", nil
		}
		old := w.cover
		w.cover = "new"
		return old, nil
	}).Maybe()
	d.storer.EXPECT().ReadOriginal(anyCtx, "originals", "org", "new").RunAndReturn(func(context.Context, string, string, string) ([]byte, error) {
		if !w.original {
			return nil, apperr.New(codes.NotFound, "no original")
		}
		return []byte(processedOriginal), nil
	}).Maybe()
	d.renderer.EXPECT().RenderVariant(anyCtx, []byte(processedOriginal), mock.Anything).RunAndReturn(func(context.Context, []byte, entity.SeriesImageVariant) ([]byte, error) {
		w.rendered++
		return []byte(processedVariant), nil
	}).Maybe()
	d.storer.EXPECT().PutVariant(anyCtx, "served", "org", "new", mock.Anything, "image/webp", []byte(processedVariant)).
		RunAndReturn(func(_ context.Context, _, _, id, variant, _ string, _ []byte) error {
			w.served[id+"/"+variant] = true
			return nil
		}).Maybe()
	d.storer.EXPECT().DeleteVariants(anyCtx, "served", "org", mock.Anything).RunAndReturn(func(_ context.Context, _, _, id string) error {
		delete(w.served, id+"/thumb")
		delete(w.served, id+"/large")
		return nil
	}).Maybe()
	d.storer.EXPECT().DeleteOriginal(anyCtx, "originals", "org", "new").RunAndReturn(func(context.Context, string, string, string) error { w.original = false; return nil }).Maybe()
}

var imageSteps = []string{"store the variant thumb", "store the variant large", "switch the cover", "delete the variants", "delete the original"}

// A worker that stops before any step, or after a step's effect and before its
// record, leaves the same end as a run that was never stopped.
func TestSeriesImageProcessingUseCase_RunProcess_StoppedAnywhere(t *testing.T) {
	t.Parallel()
	servedOld := map[string]bool{"old/thumb": true, "old/large": true}
	servedNew := map[string]bool{"new/thumb": true, "new/large": true}
	cases := []struct {
		name  string
		world imageWorld
		want  imageWorld
	}{
		// @spec components/usecase/series-image/process "Replacing a published cover"
		{name: "it becomes the cover", world: imageWorld{cover: "old"}, want: imageWorld{cover: "new", imageRow: true, served: servedNew}},
		// @spec components/usecase/series-image/process "Older image processed last"
		{name: "a newer one is the cover", world: imageWorld{cover: "old", newerCover: true}, want: imageWorld{cover: "old", newerCover: true, served: servedOld}},
		// @spec components/usecase/series-image/process "Series deleted meanwhile"
		{name: "the Series is gone", world: imageWorld{seriesGone: true, cover: "old"}, want: imageWorld{seriesGone: true, cover: "old", served: servedOld}},
	}
	for _, tt := range cases {
		for _, stop := range append([]string{""}, imageSteps...) {
			for _, repeated := range []bool{false, true} {
				if stop == "" && repeated {
					continue
				}
				name := tt.name + ", stopped before " + stop
				if repeated {
					name = tt.name + ", stopped before the record of " + stop
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					w := tt.world
					w.imageRow, w.original = true, true
					w.served = map[string]bool{"old/thumb": true, "old/large": true}
					d := newImageDeps(t)
					d.in(&w)
					replay := newReplayFlow()
					var flow usecase.Flow = replay
					if repeated {
						flow = &unrecordedFlow{replayFlow: replay, step: stop}
					} else {
						replay.stopAt = stop
					}

					err := d.uc.RunProcess(context.Background(), flow, "new", "series")
					if stop != "" {
						require.ErrorIs(t, err, errStopped)
						replay.stopAt = ""
						err = d.uc.RunProcess(context.Background(), replay, "new", "series")
					}

					require.NoError(t, err)
					w.rendered = 0
					assert.Equal(t, tt.want, w)
					for step, record := range replay.recorded {
						assert.NotContains(t, string(record), "bytes", "step %s records no image bytes", step)
						assert.Less(t, len(record), 200, "step %s", step)
					}
				})
			}
		}
	}
}

// unrecordedFlow stops the worker once, after step ran and before its result
// was recorded.
type unrecordedFlow struct {
	*replayFlow
	step string
}

func (f *unrecordedFlow) Step(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	if name != f.step {
		return f.replayFlow.Step(ctx, name, fn, opts...)
	}
	if _, err := fn(ctx); err != nil {
		return nil, err
	}
	return nil, errStopped
}

// Transaction stops before the commit: a transaction and its record are one.
func (f *unrecordedFlow) Transaction(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	if name == f.step {
		return nil, errStopped
	}
	return f.replayFlow.Step(ctx, name, fn, opts...)
}

func TestSeriesImageProcessingUseCase_RunProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/usecase/series-image/process "Decompression bomb"
	t.Run("an original that is no usable image is deleted and the cover stays", func(t *testing.T) {
		t.Parallel()
		d := newImageDeps(t)
		d.images.EXPECT().Get(anyCtx, "new").Return(&entity.SeriesImage{ID: "new", OrganizerID: "org"}, nil).Once()
		d.storer.EXPECT().ReadOriginal(anyCtx, "originals", "org", "new").Return([]byte("svg"), nil).Once()
		d.renderer.EXPECT().RenderVariant(anyCtx, []byte("svg"), entity.SeriesImageVariantThumb).Return(nil, apperr.New(codes.InvalidArgument, "no image")).Once()
		d.storer.EXPECT().DeleteOriginal(anyCtx, "originals", "org", "new").Return(nil).Once()

		assert.NoError(t, d.uc.RunProcess(ctx, newReplayFlow(), "new", "series"))
	})

	// @spec components/usecase/series-image/process "SeriesImage gone"
	t.Run("an image that no longer exists ends the run", func(t *testing.T) {
		t.Parallel()
		d := newImageDeps(t)
		d.images.EXPECT().Get(anyCtx, "new").Return(nil, apperr.New(codes.NotFound, "no image")).Once()

		assert.NoError(t, d.uc.RunProcess(ctx, newReplayFlow(), "new", "series"))
	})

	// @spec components/usecase/series-image/process "Delivered twice"
	t.Run("a second request for a processed image changes nothing", func(t *testing.T) {
		t.Parallel()
		d := newImageDeps(t)
		w := &imageWorld{cover: "old", imageRow: true, original: true, served: map[string]bool{"old/thumb": true, "old/large": true}}
		d.in(w)

		require.NoError(t, d.uc.RunProcess(ctx, newReplayFlow(), "new", "series"))
		want := *w
		want.served = maps.Clone(w.served)
		require.NoError(t, d.uc.RunProcess(ctx, newReplayFlow(), "new", "series"))

		assert.Equal(t, "new", w.cover)
		assert.Equal(t, want, *w)
	})

	// @spec components/usecase/series-image/process "Storage briefly unavailable"
	t.Run("an original that cannot be read now is processed later", func(t *testing.T) {
		t.Parallel()
		d := newImageDeps(t)
		w := &imageWorld{imageRow: true, original: true, served: map[string]bool{}}
		d.storer.EXPECT().ReadOriginal(anyCtx, "originals", "org", "new").Return(nil, apperr.New(codes.Unavailable, "no storage")).Once()
		d.in(w)
		flow := newReplayFlow()

		require.ErrorIs(t, d.uc.RunProcess(ctx, flow, "new", "series"), apperr.ErrUnavailable, "the step is tried again")
		assert.Empty(t, w.cover)
		require.NoError(t, d.uc.RunProcess(ctx, flow, "new", "series"))
		assert.Equal(t, "new", w.cover)
	})

	// @spec components/usecase/series-image/process "Old variants cannot be deleted"
	t.Run("a refused deletion is tried again, whatever the refusal", func(t *testing.T) {
		t.Parallel()
		d := newImageDeps(t)
		d.images.EXPECT().Get(anyCtx, "new").Return(&entity.SeriesImage{ID: "new", OrganizerID: "org"}, nil)
		d.storer.EXPECT().ReadOriginal(anyCtx, "originals", "org", "new").Return([]byte("jpeg"), nil)
		d.renderer.EXPECT().RenderVariant(anyCtx, []byte("jpeg"), mock.Anything).Return([]byte("webp"), nil)
		d.storer.EXPECT().PutVariant(anyCtx, "served", "org", "new", mock.Anything, "image/webp", []byte("webp")).Return(nil)
		d.images.EXPECT().ReplaceCover(anyCtx, "series", "new").Return("old", nil).Once()
		d.storer.EXPECT().DeleteVariants(anyCtx, "served", "org", "old").Return(apperr.New(codes.PermissionDenied, "refused")).Once()
		flow := newReplayFlow()

		assert.ErrorIs(t, d.uc.RunProcess(ctx, flow, "new", "series"), apperr.ErrUnavailable, "the step is tried again")
		assert.Contains(t, flow.recorded, "switch the cover", "the new cover is served")
	})
}

// However many images wait, one original is in memory.
func TestSeriesImageProcessingUseCase_RunProcess_HoldsOneOriginal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const waiting = 5
		d := newImageDeps(t)
		var held, most atomic.Int32
		d.images.EXPECT().Get(anyCtx, mock.Anything).RunAndReturn(func(_ context.Context, id string) (*entity.SeriesImage, error) {
			return &entity.SeriesImage{ID: id, OrganizerID: "org"}, nil
		})
		d.storer.EXPECT().ReadOriginal(anyCtx, "originals", "org", mock.Anything).RunAndReturn(func(context.Context, string, string, string) ([]byte, error) {
			most.Store(max(most.Load(), held.Add(1)))
			return []byte("jpeg"), nil
		})
		d.renderer.EXPECT().RenderVariant(anyCtx, []byte("jpeg"), mock.Anything).RunAndReturn(func(ctx context.Context, _ []byte, _ entity.SeriesImageVariant) ([]byte, error) {
			defer held.Add(-1)
			time.Sleep(time.Second)
			return nil, apperr.New(codes.InvalidArgument, "no image")
		})
		d.storer.EXPECT().DeleteOriginal(anyCtx, "originals", "org", mock.Anything).Return(nil)
		done := make(chan error, waiting)
		for i := range waiting {
			go func() { done <- d.uc.RunProcess(t.Context(), newReplayFlow(), string(rune('a'+i)), "series") }()
		}
		for range waiting {
			require.NoError(t, <-done)
		}
		assert.Equal(t, int32(1), most.Load())
	})
}

// A process that takes the image and never answers gives the place back.
func TestSeriesImageProcessingUseCase_RunProcess_GivesUpAfterAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newImageDeps(t)
		d.images.EXPECT().Get(anyCtx, "new").Return(&entity.SeriesImage{ID: "new", OrganizerID: "org"}, nil)
		d.storer.EXPECT().ReadOriginal(anyCtx, "originals", "org", "new").Return([]byte("jpeg"), nil)
		d.renderer.EXPECT().RenderVariant(anyCtx, []byte("jpeg"), mock.Anything).RunAndReturn(func(ctx context.Context, _ []byte, _ entity.SeriesImageVariant) ([]byte, error) {
			<-ctx.Done()
			return nil, apperr.Wrap(ctx.Err(), codes.DeadlineExceeded, "no answer")
		})
		start := time.Now()

		err := d.uc.RunProcess(t.Context(), newReplayFlow(), "new", "series")

		assert.True(t, errors.Is(err, apperr.ErrDeadlineExceeded))
		assert.Equal(t, time.Minute, time.Since(start))
	})
}
