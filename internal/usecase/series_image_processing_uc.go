package usecase

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

// variantTimeout bounds one try to make and store a variant, from the read of
// the original to the write of the variant, so a call that never ends does not
// keep the only place for an image.
const variantTimeout = time.Minute

// SeriesImageProcessingUseCase makes an uploaded SeriesImage the cover of its
// Series.
type SeriesImageProcessingUseCase interface {
	// RunProcess is the workflow that makes and stores the variants of a
	// SeriesImage, switches the cover of the Series to it, and deletes what is no
	// longer needed. It takes five steps, none of which records image bytes:
	//
	//  1. make and store the thumb;
	//  2. make and store the large variant;
	//  3. switch the cover. When the Series is gone, or its cover is a newer
	//     SeriesImage, the processed one is deleted instead;
	//  4. delete the variants of the SeriesImage that had to go in step 3: the
	//     replaced cover, or the processed one;
	//  5. delete the original.
	//
	// An original that is no usable image goes from step 1 or 2 to the deletions.
	// A SeriesImage or an original that no longer exists ends the run: it was
	// deleted, or processed before.
	//
	// One run at a time holds an image, whatever the number of runs. A run that
	// waits for its next try holds none.
	//
	// # Possible errors
	//
	//   - Internal: the storage or the database refuses a call for good, or the
	//     image cannot be rendered for a reason other than the image itself.
	RunProcess(ctx context.Context, f Flow, seriesImageID, seriesID string) error
}

type seriesImageProcessingUseCase struct {
	images   entity.SeriesImageRepository
	storer   ImageStorer
	renderer entity.SeriesImageRenderer
	buckets  StorageBuckets
	logger   *logging.Logger
	// place holds one value while a try works on an image.
	place chan struct{}
}

var _ SeriesImageProcessingUseCase = (*seriesImageProcessingUseCase)(nil)

// NewSeriesImageProcessingUseCase creates a SeriesImageProcessingUseCase. The
// limit of one image holds for the runs of one instance, so a process creates
// only one. storer is nil in a local worker without a storage, whose runs fail
// with Internal.
func NewSeriesImageProcessingUseCase(images entity.SeriesImageRepository, storer ImageStorer, renderer entity.SeriesImageRenderer, buckets StorageBuckets, logger *logging.Logger) SeriesImageProcessingUseCase {
	return &seriesImageProcessingUseCase{
		images: images, storer: storer, renderer: renderer, buckets: buckets, logger: logger, place: make(chan struct{}, 1),
	}
}

// variantOutcome is how the step of one variant ended.
type variantOutcome string

const (
	// variantStored: the variant is in the served bucket.
	variantStored variantOutcome = "stored"
	// variantUnusable: the original is no image a variant can be made of.
	variantUnusable variantOutcome = "unusable"
	// variantNothing: the SeriesImage or its original does not exist.
	variantNothing variantOutcome = "nothing to process"
)

// variantResult is the record of the step of one variant.
type variantResult struct {
	Outcome variantOutcome
	// OrganizerID is the Organizer the storage keys are scoped to; empty when the
	// SeriesImage does not exist.
	OrganizerID string
}

// RunProcess implements [SeriesImageProcessingUseCase].
func (uc *seriesImageProcessingUseCase) RunProcess(ctx context.Context, f Flow, seriesImageID, seriesID string) error {
	thumb, err := uc.storeVariant(ctx, f, seriesImageID, entity.SeriesImageVariantThumb)
	if err != nil || thumb.Outcome == variantNothing {
		return err
	}
	if thumb.Outcome == variantUnusable {
		return uc.deleteOriginal(ctx, f, thumb.OrganizerID, seriesImageID)
	}
	large, err := uc.storeVariant(ctx, f, seriesImageID, entity.SeriesImageVariantLarge)
	if err != nil || large.Outcome == variantNothing {
		return err
	}
	toRemove := seriesImageID
	if large.Outcome == variantStored {
		if toRemove, err = uc.switchCover(ctx, f, seriesID, seriesImageID); err != nil {
			return err
		}
	}
	if toRemove != "" {
		err := deleteFiles(ctx, f, "delete the variants", func(ctx context.Context) error {
			return uc.storer.DeleteVariants(ctx, uc.buckets.Served, large.OrganizerID, toRemove)
		})
		if err != nil {
			return err
		}
	}
	return uc.deleteOriginal(ctx, f, large.OrganizerID, seriesImageID)
}

// storeVariant is the step that makes one variant and stores it.
func (uc *seriesImageProcessingUseCase) storeVariant(ctx context.Context, f Flow, seriesImageID string, variant entity.SeriesImageVariant) (variantResult, error) {
	return Step(ctx, f, "store the variant "+string(variant), func(ctx context.Context) (variantResult, error) {
		if uc.storer == nil {
			return variantResult{}, apperr.New(codes.Internal, "image storage is not configured")
		}
		image, err := uc.images.Get(ctx, seriesImageID)
		if errors.Is(err, apperr.ErrNotFound) {
			uc.logger.Info(ctx, "series image no longer exists; not processed", slog.String("series_image_id", seriesImageID))
			return variantResult{Outcome: variantNothing}, nil
		}
		if err != nil {
			return variantResult{}, err
		}

		select {
		case uc.place <- struct{}{}:
		case <-ctx.Done():
			return variantResult{}, ctx.Err()
		}
		defer func() { <-uc.place }()
		ctx, cancel := context.WithTimeout(ctx, variantTimeout)
		defer cancel()
		outcome, err := uc.renderAndPut(ctx, image, variant)
		return variantResult{Outcome: outcome, OrganizerID: image.OrganizerID}, err
	})
}

func (uc *seriesImageProcessingUseCase) renderAndPut(ctx context.Context, image *entity.SeriesImage, variant entity.SeriesImageVariant) (variantOutcome, error) {
	attrs := []slog.Attr{slog.String("series_image_id", image.ID), slog.String("variant", string(variant))}
	original, err := uc.storer.ReadOriginal(ctx, uc.buckets.Internal, image.OrganizerID, image.ID)
	if errors.Is(err, apperr.ErrNotFound) {
		uc.logger.Info(ctx, "original already processed", attrs...)
		return variantNothing, nil
	}
	if err != nil {
		return "", err
	}
	rendered, err := uc.renderer.RenderVariant(ctx, original, variant)
	if errors.Is(err, apperr.ErrInvalidArgument) {
		// The member's file, not a failure of the system.
		uc.logger.Warn(ctx, "unsupported or unsafe image; not processed", append(attrs, slog.Any("error", err))...)
		return variantUnusable, nil
	}
	if err != nil {
		return "", err
	}
	if err := uc.storer.PutVariant(ctx, uc.buckets.Served, image.OrganizerID, image.ID, string(variant), "image/webp", rendered); err != nil {
		return "", err
	}
	return variantStored, nil
}

// switchCover is the step that makes the SeriesImage the cover. It returns the
// SeriesImage whose variants have to go, or none.
func (uc *seriesImageProcessingUseCase) switchCover(ctx context.Context, f Flow, seriesID, seriesImageID string) (string, error) {
	return Transaction(ctx, f, "switch the cover", func(ctx context.Context) (string, error) {
		attrs := []slog.Attr{slog.String("series_id", seriesID), slog.String("series_image_id", seriesImageID)}
		replaced, err := uc.images.ReplaceCover(ctx, seriesID, seriesImageID)
		switch {
		case err == nil:
			uc.logger.Info(ctx, "series cover switched", append(attrs, slog.String("old_series_image_id", replaced))...)
			return replaced, nil
		case errors.Is(err, apperr.ErrNotFound), errors.Is(err, apperr.ErrFailedPrecondition):
			uc.logger.Info(ctx, "series is gone or has a newer cover; the processed image is deleted", attrs...)
			return seriesImageID, uc.images.Delete(ctx, seriesImageID)
		default:
			return "", err
		}
	})
}

func (uc *seriesImageProcessingUseCase) deleteOriginal(ctx context.Context, f Flow, organizerID, seriesImageID string) error {
	return deleteFiles(ctx, f, "delete the original", func(ctx context.Context) error {
		return uc.storer.DeleteOriginal(ctx, uc.buckets.Internal, organizerID, seriesImageID)
	})
}

// deleteFiles is a step that deletes stored files. Whatever refuses it, it is
// tried again until the workflow's deadline: the cover is already served, and
// an admin can only delete the same files.
func deleteFiles(ctx context.Context, f Flow, name string, fn func(context.Context) error) error {
	_, err := Step(ctx, f, name, func(ctx context.Context) (struct{}, error) {
		if err := fn(ctx); err != nil {
			return struct{}{}, apperr.Wrap(err, codes.Unavailable, name)
		}
		return struct{}{}, nil
	})
	return err
}
