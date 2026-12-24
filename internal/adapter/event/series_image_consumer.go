// Package event holds the receivers of the announcements: each decodes the
// announced entity and calls a usecase. The workflow worker runs them. It also
// holds the libvips renderers of the images made from an upload.
package event

import (
	"context"
	"errors"
	"fmt"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
)

// parseSeriesImageUploaded returns the SeriesImage and the Series of a
// processing request, which SeriesImage.Create announces with the SeriesImage
// as the payload and about the Series.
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
