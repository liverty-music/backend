package rpc_test

import (
	"context"
	"testing"
	"time"

	adminconcertv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/admin/concert/v1"
	organizerconcertv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/organizer/concert/v1"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"connectrpc.com/connect/v2"
	pbmocks "github.com/liverty-music/backend/internal/adapter/pb/mocks"
	handler "github.com/liverty-music/backend/internal/adapter/rpc"
	"github.com/liverty-music/backend/internal/entity"
	usecasemocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/liverty-music/backend/pkg/authctx"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/type/date"
)

const (
	mergeSourceID = "019a0000-0000-7000-8000-0000000000e1"
	mergeTargetID = "019a0000-0000-7000-8000-0000000000e2"
)

func TestOrganizerConcertHandler_ListByPlace(t *testing.T) {
	t.Parallel()
	req := &organizerconcertv1.ListByPlaceRequest{
		PlaceId:   &entityv1.PlaceId{Value: "place"},
		LocalDate: &entityv1.LocalDate{Value: &date.Date{Year: 2026, Month: 3, Day: 1}},
	}
	ctx := authctx.WithCallerOrgID(context.Background(), "org")

	t.Run("return the concert with its series and artists", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/organizer/api/rpc/concert "Member of an active Organizer"
		concertUC := usecasemocks.NewMockConcertUseCase(t)
		organizerUC := usecasemocks.NewMockOrganizerUseCase(t)
		organizerUC.EXPECT().ResolveCaller(mock.Anything, "org").Return(&entity.Organizer{ID: "o"}, nil).Once()
		concertUC.EXPECT().ListByPlace(mock.Anything, "place", time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)).
			Return([]*entity.Concert{{
				Event:   entity.Event{ID: "e", SeriesID: "s"},
				Series:  &entity.Series{ID: "s", Title: "Tour"},
				Artists: []*entity.Artist{{ID: "a", Name: "Band"}},
			}}, nil).Once()

		got, err := handler.NewOrganizerConcertHandler(concertUC, organizerUC, pbmocks.NewMockSeriesImageURLs(t)).ListByPlace(ctx, req)

		require.NoError(t, err)
		require.Len(t, got.GetConcerts(), 1)
		assert.True(t, got.GetConcerts()[0].GetEvent().GetInCatalog())
		assert.Len(t, got.GetSeries(), 1)
		assert.Len(t, got.GetArtists(), 1)
	})

	t.Run("refuse a caller without an Organizer", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/organizer/api/rpc/concert "Caller without an Organizer"
		concertUC := usecasemocks.NewMockConcertUseCase(t)
		organizerUC := usecasemocks.NewMockOrganizerUseCase(t)
		organizerUC.EXPECT().ResolveCaller(mock.Anything, "org").Return(nil, apperr.New(codes.PermissionDenied, "no organizer")).Once()

		_, err := handler.NewOrganizerConcertHandler(concertUC, organizerUC, pbmocks.NewMockSeriesImageURLs(t)).ListByPlace(ctx, req)

		assert.ErrorIs(t, err, apperr.ErrPermissionDenied)
	})
}

func TestAdminConcertHandler_Merge(t *testing.T) {
	t.Parallel()
	req := &adminconcertv1.MergeRequest{
		SourceEventId: &entityv1.EventId{Value: mergeSourceID},
		TargetEventId: &entityv1.EventId{Value: mergeTargetID},
	}

	t.Run("merge for an admin", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/admin/api/rpc/concert "Admin merges"
		uc := usecasemocks.NewMockConcertUseCase(t)
		uc.EXPECT().Merge(mock.Anything, mergeSourceID, mergeTargetID).Return(nil).Once()

		_, err := callThroughAdminPipeline(t, adminCtx(), req, newAdminConcertHandler(t, uc).Merge)

		assert.NoError(t, err)
	})

	t.Run("refuse a caller without the admin role", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/admin/api/rpc/concert "Non-admin merges"
		uc := usecasemocks.NewMockConcertUseCase(t)

		_, err := callThroughAdminPipeline(t, nonAdminCtx(), req, newAdminConcertHandler(t, uc).Merge)

		assert.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err))
	})
}
