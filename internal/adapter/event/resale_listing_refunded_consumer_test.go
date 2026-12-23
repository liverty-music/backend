package event_test

import (
	"context"
	"errors"
	"testing"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/entity"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
)

var listingRefunded = entity.ResaleListingRefundedData{
	ResaleListingID: "listing-1", UserID: "fan-1", OrderID: "order-1", EventID: "event-1",
}

// makeListingRefundedMsg builds the RESALE_LISTING.refunded
// announcement of listingRefunded.
func makeListingRefundedMsg(t *testing.T) entity.Announcement {
	t.Helper()
	return makeAnnouncementMsg(t, "announcement-1", "", &entityv1.ResaleListing{
		Id:      &entityv1.ResaleListingId{Value: listingRefunded.ResaleListingID},
		UserId:  &entityv1.UserId{Value: listingRefunded.UserID},
		OrderId: &entityv1.OrderId{Value: listingRefunded.OrderID},
		EventId: &entityv1.EventId{Value: listingRefunded.EventID},
	})
}

func TestResaleListingRefundedConsumer(t *testing.T) {
	t.Parallel()

	t.Run("a failed email is returned for redelivery", func(t *testing.T) {
		t.Parallel()
		notifications := ucmocks.NewMockNotificationUseCase(t)
		consumer := event.NewResaleListingRefundedConsumer(notifications, newTestLogger(t))
		notifications.EXPECT().SendResaleSold(anyCtx, listingRefunded).Return(errors.New("postmark down"))

		assert.Error(t, consumer.Handle(context.Background(), makeListingRefundedMsg(t)))
	})

	t.Run("an unavailable mail service is returned for the router to deliver again", func(t *testing.T) {
		t.Parallel()
		notifications := ucmocks.NewMockNotificationUseCase(t)
		consumer := event.NewResaleListingRefundedConsumer(notifications, newTestLogger(t))
		notifications.EXPECT().SendResaleSold(anyCtx, listingRefunded).Return(apperr.New(codes.Unavailable, "postmark down")).Once()

		err := consumer.Handle(context.Background(), makeListingRefundedMsg(t))

		assert.ErrorIs(t, err, apperr.ErrUnavailable, "the router delivers it again")
	})

	t.Run("a malformed payload is rejected", func(t *testing.T) {
		t.Parallel()
		consumer := event.NewResaleListingRefundedConsumer(ucmocks.NewMockNotificationUseCase(t), newTestLogger(t))

		assert.Error(t, consumer.Handle(context.Background(), malformedMsg()))
	})
}
