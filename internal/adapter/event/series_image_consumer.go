// Package event provides Watermill event consumers for the consumer process.
package event

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-logging/logging"
)

// SeriesImageConsumer handles SERIES_IMAGE.uploaded requests by delegating orchestration
// (read original, transcode, cut over series_cover_images, reclaim storage) to
// SeriesImageUseCase.Process. It only decodes the message.
type SeriesImageConsumer struct {
	seriesImageUC usecase.SeriesImageUseCase
	logger        *logging.Logger
}

// NewSeriesImageConsumer creates a new SeriesImageConsumer.
func NewSeriesImageConsumer(
	seriesImageUC usecase.SeriesImageUseCase,
	logger *logging.Logger,
) *SeriesImageConsumer {
	return &SeriesImageConsumer{
		seriesImageUC: seriesImageUC,
		logger:        logger,
	}
}

// Handle processes a SERIES_IMAGE.uploaded request by reading the SeriesImage
// and the Series it names and delegating to SeriesImageUseCase.Process. It
// returns nil to ack (including after a permanent-failure cleanup the use case
// already performed) or a wrapped error to nak (retry).
func (h *SeriesImageConsumer) Handle(ctx context.Context, a entity.Announcement) error {
	seriesImageID, seriesID, err := parseSeriesImageUploaded(a)
	if err != nil {
		h.logger.Error(ctx, "failed to parse SERIES_IMAGE.uploaded event", err)
		return fmt.Errorf("parse SERIES_IMAGE.uploaded: %w", err)
	}

	h.logger.Info(ctx, "processing SERIES_IMAGE.uploaded event",
		slog.String("series_image_id", seriesImageID),
		slog.String("series_id", seriesID),
	)

	if err := h.seriesImageUC.Process(ctx, seriesImageID, seriesID); err != nil {
		return fmt.Errorf("process series image %s: %w", seriesImageID, err)
	}

	return nil
}

// parseSeriesImageUploaded returns the SeriesImage and the Series of a
// processing request: from the SeriesImage payload and ce_subject when it was
// recorded by SeriesImage.Create.
func parseSeriesImageUploaded(a entity.Announcement) (seriesImageID, seriesID string, err error) {
	var img entityv1.SeriesImage
	if err := parsePayload(a, &img); err != nil {
		return "", "", err
	}
	seriesImageID, seriesID = img.GetId().GetValue(), a.About
	if seriesImageID == "" || seriesID == "" {
		return "", "", errors.New("the request names no SeriesImage or no Series")
	}
	return seriesImageID, seriesID, nil
}

// SeriesImageReceiver handles SERIES_IMAGE.uploaded announcements in the
// workflow worker.
type SeriesImageReceiver struct {
	processing usecase.SeriesImageProcessingUseCase
}

// NewSeriesImageReceiver creates a new SeriesImageReceiver.
func NewSeriesImageReceiver(processing usecase.SeriesImageProcessingUseCase) *SeriesImageReceiver {
	return &SeriesImageReceiver{processing: processing}
}

// Receive makes the announced SeriesImage the cover of its Series, as the
// workflow f.
func (h *SeriesImageReceiver) Receive(ctx context.Context, f usecase.Flow, a entity.Announcement) error {
	seriesImageID, seriesID, err := parseSeriesImageUploaded(a)
	if err != nil {
		return fmt.Errorf("parse SERIES_IMAGE.uploaded: %w", err)
	}
	return h.processing.RunProcess(ctx, f, seriesImageID, seriesID)
}
