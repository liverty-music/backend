package rpc_test

import (
	"context"
	"testing"
	"time"

	pbmocks "github.com/liverty-music/backend/internal/adapter/pb/mocks"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	concertv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/concert/v1"
	"connectrpc.com/connect/v2"
	"github.com/liverty-music/backend/internal/adapter/rpc"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/liverty-music/backend/pkg/authctx"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/type/date"
)

func TestConcertHandler_ListByArtist(t *testing.T) {
	t.Parallel()

	t.Run("returns concerts for a specific artist", func(t *testing.T) {
		t.Parallel()
		logger, err := logging.New()
		require.NoError(t, err)
		concertUC := mocks.NewMockConcertUseCase(t)
		userUC := mocks.NewMockUserUseCase(t)
		h := rpc.NewConcertHandler(concertUC, userUC, pbmocks.NewMockSeriesImageURLs(t), nil, logger)

		artistID := "artist-123"
		supportID := "artist-456"
		localDate := time.Date(2025, 6, 15, 0, 0, 0, 0, time.UTC)
		concertUC.EXPECT().ListByArtist(mock.Anything, artistID).Return([]*entity.Concert{
			{
				ID: "concert-1", SeriesID: "series-1", VenueID: "venue-1", LocalDate: localDate,
				Series: &entity.Series{ID: "series-1", Title: "Summer Tour", Type: entity.SeriesTypeTour, SourceURL: "https://example.com/tour"},
				Artists: []*entity.Artist{
					{ID: artistID, Name: "Headliner", MBID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"},
					{ID: supportID, Name: "Support", MBID: "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"},
				},
			},
		}, nil).Once()

		req := &concertv1.ListByArtistRequest{
			ArtistId: &entityv1.ArtistId{Value: artistID},
		}

		resp, err := h.ListByArtist(context.Background(), req)

		assert.NoError(t, err)
		assert.NotNil(t, resp)
		assert.Len(t, resp.Concerts, 1)
		concert := resp.Concerts[0]
		assert.Equal(t, "concert-1", concert.GetEvent().GetId().GetValue())
		assert.Equal(t, "series-1", concert.GetEvent().GetSeriesId().GetValue())
		assert.Equal(t, int32(2025), concert.GetEvent().GetLocalDate().GetValue().GetYear())
		assert.Equal(t, int32(6), concert.GetEvent().GetLocalDate().GetValue().GetMonth())
		assert.Equal(t, int32(15), concert.GetEvent().GetLocalDate().GetValue().GetDay())
		// Title / source URL come with the Series in the side list, the
		// performers as ids on the Concert and Artists in the side list.
		require.Len(t, resp.Series, 1)
		assert.Equal(t, "Summer Tour", resp.Series[0].GetTitle().GetValue())
		assert.Equal(t, "https://example.com/tour", resp.Series[0].GetSourceUrl().GetValue())
		require.Len(t, concert.GetArtistIds(), 2, "multi-performer concert must round-trip both performers")
		assert.Equal(t, artistID, concert.GetArtistIds()[0].GetValue())
		assert.Equal(t, supportID, concert.GetArtistIds()[1].GetValue())
		require.Len(t, resp.Artists, 2)
	})

	t.Run("returns empty slice when no concerts exist", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/concert "Artist without concerts"
		t.Parallel()
		logger, err := logging.New()
		require.NoError(t, err)
		concertUC := mocks.NewMockConcertUseCase(t)
		userUC := mocks.NewMockUserUseCase(t)
		h := rpc.NewConcertHandler(concertUC, userUC, pbmocks.NewMockSeriesImageURLs(t), nil, logger)

		concertUC.EXPECT().ListByArtist(mock.Anything, "artist-999").Return([]*entity.Concert{}, nil).Once()

		req := &concertv1.ListByArtistRequest{
			ArtistId: &entityv1.ArtistId{Value: "artist-999"},
		}

		resp, err := h.ListByArtist(context.Background(), req)

		assert.NoError(t, err)
		assert.NotNil(t, resp)
		assert.Empty(t, resp.Concerts)
	})

	t.Run("propagates use case error", func(t *testing.T) {
		t.Parallel()
		logger, err := logging.New()
		require.NoError(t, err)
		concertUC := mocks.NewMockConcertUseCase(t)
		userUC := mocks.NewMockUserUseCase(t)
		h := rpc.NewConcertHandler(concertUC, userUC, pbmocks.NewMockSeriesImageURLs(t), nil, logger)

		concertUC.EXPECT().ListByArtist(mock.Anything, "artist-123").Return(nil, assert.AnError).Once()

		req := &concertv1.ListByArtistRequest{
			ArtistId: &entityv1.ArtistId{Value: "artist-123"},
		}

		resp, err := h.ListByArtist(context.Background(), req)

		assert.Error(t, err)
		assert.Nil(t, resp)
		assert.ErrorIs(t, err, assert.AnError)
	})
}

func TestConcertHandler_ListFollowed(t *testing.T) {
	t.Parallel()

	internalUserID := "internal-user-uuid-1"

	t.Run("unauthenticated", func(t *testing.T) {
		t.Parallel()

		logger, err := logging.New()
		require.NoError(t, err)

		concertUC := mocks.NewMockConcertUseCase(t)
		userUC := mocks.NewMockUserUseCase(t)
		h := rpc.NewConcertHandler(concertUC, userUC, pbmocks.NewMockSeriesImageURLs(t), nil, logger)

		// No auth context → GetExternalUserID returns CodeUnauthenticated.
		req := &concertv1.ListFollowedRequest{}

		resp, err := h.ListFollowed(context.Background(), req)

		assert.Error(t, err)
		assert.Nil(t, resp)
		assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
	})

	t.Run("group around the fan's stored home", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/concert "Fan with a home"
		t.Parallel()

		logger, err := logging.New()
		require.NoError(t, err)

		concertUC := mocks.NewMockConcertUseCase(t)
		userUC := mocks.NewMockUserUseCase(t)
		h := rpc.NewConcertHandler(concertUC, userUC, pbmocks.NewMockSeriesImageURLs(t), nil, logger)

		ctx := authctx.WithClaims(context.Background(), &authctx.Claims{Sub: "ext-user-1"})
		user := &entity.User{ID: internalUserID, Home: &entity.Home{CountryCode: "JP", Level1: "JP-13"}}
		userUC.EXPECT().ResolveCaller(mock.Anything, "ext-user-1").Return(user, nil).Once()
		concertUC.EXPECT().ListFollowed(mock.Anything, internalUserID,
			mock.MatchedBy(func(h *entity.Home) bool { return h != nil && h.Level1 == "JP-13" }), mock.Anything).
			Return([]*entity.ProximityGroup{}, nil).Once()

		req := &concertv1.ListFollowedRequest{}

		resp, err := h.ListFollowed(ctx, req)

		assert.NoError(t, err)
		assert.NotNil(t, resp)
	})

	t.Run("leave the from date out of the use case call when the request has none", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/concert "Upcoming view without a from-date"
		t.Parallel()

		logger, err := logging.New()
		require.NoError(t, err)

		concertUC := mocks.NewMockConcertUseCase(t)
		userUC := mocks.NewMockUserUseCase(t)
		h := rpc.NewConcertHandler(concertUC, userUC, pbmocks.NewMockSeriesImageURLs(t), nil, logger)

		ctx := authctx.WithClaims(t.Context(), &authctx.Claims{Sub: "ext-user-1"})
		user := &entity.User{ID: internalUserID}
		userUC.EXPECT().ResolveCaller(mock.Anything, "ext-user-1").Return(user, nil).Once()
		// A nil from date asks for each Concert on or after the current date at
		// its own Venue; the handler must not fill in a date of its own.
		concertUC.EXPECT().ListFollowed(mock.Anything, internalUserID, user.Home, (*time.Time)(nil)).
			Return([]*entity.ProximityGroup{}, nil).Once()

		_, err = h.ListFollowed(ctx, &concertv1.ListFollowedRequest{})

		require.NoError(t, err)
	})

	t.Run("threads the request from date to the use case", func(t *testing.T) {
		t.Parallel()

		logger, err := logging.New()
		require.NoError(t, err)

		concertUC := mocks.NewMockConcertUseCase(t)
		userUC := mocks.NewMockUserUseCase(t)
		h := rpc.NewConcertHandler(concertUC, userUC, pbmocks.NewMockSeriesImageURLs(t), nil, logger)

		ctx := authctx.WithClaims(context.Background(), &authctx.Claims{Sub: "ext-user-1"})
		user := &entity.User{ID: internalUserID}
		userUC.EXPECT().ResolveCaller(mock.Anything, "ext-user-1").Return(user, nil).Once()

		// A client-supplied from must reach the use case mapped to a UTC-midnight
		// *time.Time; the getter chain is nil-safe when the field is omitted.
		wantFrom := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		concertUC.EXPECT().
			ListFollowed(mock.Anything, internalUserID, user.Home,
				mock.MatchedBy(func(from *time.Time) bool {
					return from != nil && from.Equal(wantFrom)
				})).
			Return([]*entity.ProximityGroup{}, nil).Once()

		req := &concertv1.ListFollowedRequest{
			From: &entityv1.LocalDate{Value: &date.Date{Year: 2020, Month: 1, Day: 1}},
		}

		resp, err := h.ListFollowed(ctx, req)

		assert.NoError(t, err)
		assert.NotNil(t, resp)
	})

	t.Run("caller without an account", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/concert "Caller without an account"
		t.Parallel()

		logger, err := logging.New()
		require.NoError(t, err)

		concertUC := mocks.NewMockConcertUseCase(t)
		userUC := mocks.NewMockUserUseCase(t)
		h := rpc.NewConcertHandler(concertUC, userUC, pbmocks.NewMockSeriesImageURLs(t), nil, logger)

		ctx := authctx.WithClaims(context.Background(), &authctx.Claims{Sub: "ext-user-1"})
		userUC.EXPECT().ResolveCaller(mock.Anything, "ext-user-1").Return(nil, apperr.ErrNotFound).Once()

		_, err = h.ListFollowed(ctx, &concertv1.ListFollowedRequest{})

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}
