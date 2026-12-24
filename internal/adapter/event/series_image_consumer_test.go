package event_test

import (
	"testing"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/liverty-music/backend/internal/adapter/event"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSeriesImageReceiver_Receive(t *testing.T) {
	t.Parallel()
	image := &entityv1.SeriesImage{Id: &entityv1.SeriesImageId{Value: "image-1"}, OrganizerId: &entityv1.OrganizerId{Value: "org-1"}}

	// @spec components/usecase/series-image/process "SeriesImage uploaded"
	t.Run("processes the SeriesImage for the Series the request names", func(t *testing.T) {
		t.Parallel()
		processing := ucmocks.NewMockSeriesImageProcessingUseCase(t)
		processing.EXPECT().RunProcess(anyCtx, inlineFlow{}, "image-1", "series-1").Return(nil).Once()

		require.NoError(t, event.NewSeriesImageReceiver(processing).Receive(t.Context(), inlineFlow{}, makeAnnouncementMsg(t, "announcement-1", "series-1", image)))
	})

	t.Run("returns the error of the usecase", func(t *testing.T) {
		t.Parallel()
		processing := ucmocks.NewMockSeriesImageProcessingUseCase(t)
		processing.EXPECT().RunProcess(anyCtx, inlineFlow{}, "image-1", "series-1").Return(apperr.New(codes.Unavailable, "no storage")).Once()

		err := event.NewSeriesImageReceiver(processing).Receive(t.Context(), inlineFlow{}, makeAnnouncementMsg(t, "announcement-1", "series-1", image))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("refuses a request that names no Series or cannot be read", func(t *testing.T) {
		t.Parallel()
		receiver := event.NewSeriesImageReceiver(ucmocks.NewMockSeriesImageProcessingUseCase(t))

		assert.Error(t, receiver.Receive(t.Context(), inlineFlow{}, makeAnnouncementMsg(t, "announcement-1", "", image)))
		assert.Error(t, receiver.Receive(t.Context(), inlineFlow{}, malformedMsg()))
	})
}
