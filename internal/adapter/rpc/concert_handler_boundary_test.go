package rpc_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	concertv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/concert/v1/concertv1connect"
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	concertv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/concert/v1"
	"connectrpc.com/authn"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/validate"
	"github.com/liverty-music/backend/internal/adapter/rpc"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/auth"
	authmocks "github.com/liverty-music/backend/internal/infrastructure/auth/mocks"
	"github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/type/date"
)

// newConcertBoundaryClient serves the fan ConcertService behind the same
// authn middleware (with the production public-procedure allowlist) and
// validation interceptor as the consumer server, and returns a client that
// sends no bearer token, i.e. a guest.
func newConcertBoundaryClient(t *testing.T, concertUC *mocks.MockConcertUseCase) concertv1connect.ConcertServiceClient {
	t.Helper()

	logger, err := logging.New()
	require.NoError(t, err)
	h := rpc.NewConcertHandler(concertUC, mocks.NewMockUserUseCase(t), cdnURLs(t), nil, logger)

	server := connect.NewServer(validate.NewServerInterceptor())
	concertv1connect.RegisterConcertServiceHandler(server, h)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	authFunc := auth.NewAuthFunc(authmocks.NewMockTokenValidator(t), auth.FanPublicProcedures())
	srv := httptest.NewServer(authn.NewMiddleware(authFunc).Wrap(mux))
	t.Cleanup(srv.Close)

	return concertv1connect.NewConcertServiceClient(connect.NewClient(connecthttp.NewTransport(srv.Client(), srv.URL)))
}

func TestConcertHandler_Get_Boundary(t *testing.T) {
	t.Parallel()

	const eventID = "019a0000-0000-7000-8000-0000000000e1"

	t.Run("run Get for a guest", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/concert "Guest opens a concert page"
		t.Parallel()
		concertUC := mocks.NewMockConcertUseCase(t)
		concertUC.EXPECT().Get(mock.Anything, eventID).
			Return(firstPartyConcert(eventID, time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)), nil).Once()
		client := newConcertBoundaryClient(t, concertUC)

		resp, err := client.Get(context.Background(), &concertv1.GetRequest{
			EventId: &entityv1.EventId{Value: eventID},
		})

		require.NoError(t, err)
		assert.Equal(t, eventID, resp.GetConcert().GetEvent().GetId().GetValue())
	})

	tests := []struct {
		name string
		req  *concertv1.GetRequest
	}{
		{
			// @spec components/adapter/fan/api/rpc/concert "Concert page without an id"
			name: "return INVALID_ARGUMENT without an event id",
			req:  &concertv1.GetRequest{},
		},
		{
			name: "return INVALID_ARGUMENT for an event id that is not a UUID",
			req:  &concertv1.GetRequest{EventId: &entityv1.EventId{Value: "not-a-uuid"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// The mock fails the test if any usecase method runs.
			client := newConcertBoundaryClient(t, mocks.NewMockConcertUseCase(t))

			resp, err := client.Get(context.Background(), tt.req)

			assert.Nil(t, resp)
			assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
		})
	}
}

func TestConcertHandler_ListBySeries_Boundary(t *testing.T) {
	t.Parallel()

	t.Run("run ListBySeries for a guest", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/concert "Guest lists the dates of a series"
		t.Parallel()
		concertUC := mocks.NewMockConcertUseCase(t)
		concertUC.EXPECT().ListBySeries(mock.Anything, eventPageSeriesID).Return([]*entity.Concert{
			firstPartyConcert("019a0000-0000-7000-8000-0000000000e2", time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)),
		}, nil).Once()
		client := newConcertBoundaryClient(t, concertUC)

		resp, err := client.ListBySeries(context.Background(), &concertv1.ListBySeriesRequest{
			SeriesId: &entityv1.SeriesId{Value: eventPageSeriesID},
		})

		require.NoError(t, err)
		assert.Len(t, resp.GetConcerts(), 1)
	})

	t.Run("return INVALID_ARGUMENT without a series id", func(t *testing.T) {
		t.Parallel()
		client := newConcertBoundaryClient(t, mocks.NewMockConcertUseCase(t))

		resp, err := client.ListBySeries(context.Background(), &concertv1.ListBySeriesRequest{})

		assert.Nil(t, resp)
		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})

	t.Run("return UNAUTHENTICATED for a guest calling ListFollowed", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/concert "Guest asks for followed artists' concerts"
		t.Parallel()
		client := newConcertBoundaryClient(t, mocks.NewMockConcertUseCase(t))

		_, err := client.ListFollowed(context.Background(), &concertv1.ListFollowedRequest{})

		assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
	})
}

func TestConcertHandler_PublicLists_Boundary(t *testing.T) {
	t.Parallel()

	artistID := func(i int) *entityv1.ArtistId {
		return &entityv1.ArtistId{Value: fmt.Sprintf("019a0000-0000-7000-8000-%012d", i)}
	}
	home := &entityv1.Home{CountryCode: "JP", Level_1: "JP-13"}

	t.Run("run ListByArtists for a guest", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/concert "Guest lists concerts of chosen artists"
		t.Parallel()
		concertUC := mocks.NewMockConcertUseCase(t)
		concertUC.EXPECT().ListByArtists(mock.Anything, []string{artistID(1).GetValue(), artistID(2).GetValue()}, mock.Anything).
			Return([]*entity.ProximityGroup{}, nil).Once()
		client := newConcertBoundaryClient(t, concertUC)

		_, err := client.ListByArtists(context.Background(), &concertv1.ListByArtistsRequest{
			ArtistIds: []*entityv1.ArtistId{artistID(1), artistID(2)},
			Home:      home,
		})

		require.NoError(t, err)
	})

	t.Run("return INVALID_ARGUMENT for 51 artists", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/concert "Too many artists"
		t.Parallel()
		ids := make([]*entityv1.ArtistId, 51)
		for i := range ids {
			ids[i] = artistID(i)
		}
		client := newConcertBoundaryClient(t, mocks.NewMockConcertUseCase(t))

		_, err := client.ListByArtists(context.Background(), &concertv1.ListByArtistsRequest{
			ArtistIds: ids,
			Home:      home,
		})

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})

	t.Run("return INVALID_ARGUMENT for a range that ends before it starts", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/concert "Range backwards"
		t.Parallel()
		client := newConcertBoundaryClient(t, mocks.NewMockConcertUseCase(t))

		_, err := client.ListByLocation(context.Background(), &concertv1.ListByLocationRequest{
			Reference: &concertv1.ListByLocationRequest_AdminArea{AdminArea: &entityv1.AdminArea{Value: "JP-13"}},
			From:      &entityv1.LocalDate{Value: &date.Date{Year: 2026, Month: 10, Day: 2}},
			To:        &entityv1.LocalDate{Value: &date.Date{Year: 2026, Month: 10, Day: 1}},
		})

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})

	week := func() (*entityv1.LocalDate, *entityv1.LocalDate) {
		return &entityv1.LocalDate{Value: &date.Date{Year: 2026, Month: 10, Day: 1}},
			&entityv1.LocalDate{Value: &date.Date{Year: 2026, Month: 10, Day: 7}}
	}

	t.Run("return INVALID_ARGUMENT for a location search without an area", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/concert "Location search without an area"
		t.Parallel()
		client := newConcertBoundaryClient(t, mocks.NewMockConcertUseCase(t))
		from, to := week()

		_, err := client.ListByLocation(context.Background(), &concertv1.ListByLocationRequest{From: from, To: to})

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})

	t.Run("return INVALID_ARGUMENT for a free-text area", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/concert "Free-text area"
		t.Parallel()
		client := newConcertBoundaryClient(t, mocks.NewMockConcertUseCase(t))
		from, to := week()

		_, err := client.ListByLocation(context.Background(), &concertv1.ListByLocationRequest{
			Reference: &concertv1.ListByLocationRequest_AdminArea{AdminArea: &entityv1.AdminArea{Value: "Tokyo"}},
			From:      from, To: to,
		})

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})

	t.Run("pass the requested area to the usecase", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/concert "Guest searches near a prefecture"
		t.Parallel()
		uc := mocks.NewMockConcertUseCase(t)
		uc.EXPECT().ListByLocation(mock.Anything, "JP-13",
			time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)).
			Return(nil, nil).Once()
		client := newConcertBoundaryClient(t, uc)
		from, to := week()

		resp, err := client.ListByLocation(context.Background(), &concertv1.ListByLocationRequest{
			Reference: &concertv1.ListByLocationRequest_AdminArea{AdminArea: &entityv1.AdminArea{Value: "JP-13"}},
			From:      from, To: to,
		})

		require.NoError(t, err)
		assert.Empty(t, resp.GetGroups())
	})

	t.Run("return the usecase's INVALID_ARGUMENT for an area that is no first-level Area", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/concert "Area that is no first-level Area"
		t.Parallel()
		uc := mocks.NewMockConcertUseCase(t)
		uc.EXPECT().ListByLocation(mock.Anything, "JP-99", mock.Anything, mock.Anything).
			Return(nil, apperr.New(codes.InvalidArgument, "no first-level Area")).Once()
		logger, err := logging.New()
		require.NoError(t, err)
		h := rpc.NewConcertHandler(uc, mocks.NewMockUserUseCase(t), cdnURLs(t), nil, logger)
		from, to := week()

		// The handler returns the usecase's error as it is; the server's error
		// interceptor maps its code.
		_, err = h.ListByLocation(context.Background(), &concertv1.ListByLocationRequest{
			Reference: &concertv1.ListByLocationRequest_AdminArea{AdminArea: &entityv1.AdminArea{Value: "JP-99"}},
			From:      from, To: to,
		})

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})
}
