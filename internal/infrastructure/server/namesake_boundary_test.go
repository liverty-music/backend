package server_test

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	artistv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/artist/v1/artistv1connect"
	catalogartistv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/catalog_artist/v1/catalog_artistv1connect"
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	artistv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/artist/v1"
	catalogartistv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/catalog_artist/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/liverty-music/backend/internal/adapter/rpc"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/auth"
	authmocks "github.com/liverty-music/backend/internal/infrastructure/auth/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/server"
	"github.com/liverty-music/backend/internal/infrastructure/server/ratelimit"
	usecasemocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const (
	namesakeArtistID = "019a0000-0000-7000-8000-0000000000a1"
	namesakeLisaJP   = "85d76093-9865-4605-97fa-8c910929d366"
	namesakeLisaBP   = "30aeb57f-bb16-47fa-86ca-79fc57b4d12c"
)

// newTestFanNamesakeServer builds a fan Connect server with the fan public
// procedures, as the API wiring does, serving ArtistService and
// CatalogArtistService. Calls carry no Authorization header: a guest's.
func newTestFanNamesakeServer(t *testing.T, artistUC *usecasemocks.MockArtistUseCase, catalogUC *usecasemocks.MockCatalogArtistUseCase) *httptest.Server {
	t.Helper()
	logger, err := logging.New()
	require.NoError(t, err)
	rateLimiter := ratelimit.NewLimiter(ratelimit.Config{AuthRPS: 100, AuthBurst: 100, AnonRPS: 100, AnonBurst: 100}, time.Minute, time.Now)
	t.Cleanup(func() { _ = rateLimiter.Close() })
	handlers := []server.RPCHandlerFunc{
		func(s *connect.Server) {
			artistv1connect.RegisterArtistServiceHandler(s, rpc.NewArtistHandler(artistUC, nil, logger))
		},
		func(s *connect.Server) {
			catalogartistv1connect.RegisterCatalogArtistServiceHandler(s, rpc.NewCatalogArtistHandler(catalogUC))
		},
	}
	cfg := config.ServerSettings{
		Host: "127.0.0.1", HandlerTimeout: 5 * time.Second, ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout: 2 * time.Second, IdleTimeout: 5 * time.Second,
	}
	srv := server.NewConnectServer(cfg, logger, auth.NewAuthFunc(authmocks.NewMockTokenValidator(t), auth.FanPublicProcedures()), rateLimiter,
		func(*connect.Server) {}, nil, nil, handlers...)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func TestFanServer_ArtistChooseNamesake(t *testing.T) {
	t.Parallel()
	choose := func(ts *httptest.Server, req *artistv1.ChooseNamesakeRequest) (*artistv1.ChooseNamesakeResponse, error) {
		return artistv1connect.NewArtistServiceClient(connect.NewClient(connecthttp.NewTransport(ts.Client(), ts.URL))).ChooseNamesake(context.Background(), req)
	}

	// @spec components/adapter/fan/api/rpc/artist "Guest chooses a namesake"
	t.Run("Guest chooses a namesake", func(t *testing.T) {
		t.Parallel()
		artistUC := usecasemocks.NewMockArtistUseCase(t)
		chosen := &entity.Artist{ID: "019a0000-0000-7000-8000-0000000000a2", Name: "LiSA", MBID: namesakeLisaJP, MBIDStatus: entity.MBIDStatusVerified}
		artistUC.EXPECT().ChooseNamesake(mock.Anything, namesakeArtistID, namesakeLisaJP).Return(chosen, nil).Once()
		ts := newTestFanNamesakeServer(t, artistUC, usecasemocks.NewMockCatalogArtistUseCase(t))

		resp, err := choose(ts, &artistv1.ChooseNamesakeRequest{ArtistId: &entityv1.ArtistId{Value: namesakeArtistID}, Mbid: &entityv1.Mbid{Value: namesakeLisaJP}})

		require.NoError(t, err)
		assert.Equal(t, chosen.ID, resp.GetArtist().GetId().GetValue())
		assert.Equal(t, entityv1.ArtistMbidStatus_ARTIST_MBID_STATUS_VERIFIED, resp.GetArtist().GetMbidStatus())
	})

	// @spec components/adapter/fan/api/rpc/artist "Malformed MBID"
	t.Run("Malformed MBID", func(t *testing.T) {
		t.Parallel()
		// No usecase runs: the mock fails the test on a call.
		ts := newTestFanNamesakeServer(t, usecasemocks.NewMockArtistUseCase(t), usecasemocks.NewMockCatalogArtistUseCase(t))

		_, err := choose(ts, &artistv1.ChooseNamesakeRequest{ArtistId: &entityv1.ArtistId{Value: namesakeArtistID}, Mbid: &entityv1.Mbid{Value: "0123456789"}})

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})

	t.Run("missing artist id", func(t *testing.T) {
		t.Parallel()
		ts := newTestFanNamesakeServer(t, usecasemocks.NewMockArtistUseCase(t), usecasemocks.NewMockCatalogArtistUseCase(t))

		_, err := choose(ts, &artistv1.ChooseNamesakeRequest{Mbid: &entityv1.Mbid{Value: namesakeLisaJP}})

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})

	t.Run("usecase errors are returned unchanged", func(t *testing.T) {
		t.Parallel()
		artistUC := usecasemocks.NewMockArtistUseCase(t)
		artistUC.EXPECT().ChooseNamesake(mock.Anything, namesakeArtistID, namesakeLisaJP).Return(nil, apperr.New(codes.FailedPrecondition, "not ambiguous")).Once()
		ts := newTestFanNamesakeServer(t, artistUC, usecasemocks.NewMockCatalogArtistUseCase(t))

		_, err := choose(ts, &artistv1.ChooseNamesakeRequest{ArtistId: &entityv1.ArtistId{Value: namesakeArtistID}, Mbid: &entityv1.Mbid{Value: namesakeLisaJP}})

		assert.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	})

	// @spec components/adapter/fan/api/rpc/artist "Ambiguous search result"
	t.Run("Ambiguous search result", func(t *testing.T) {
		t.Parallel()
		artistUC := usecasemocks.NewMockArtistUseCase(t)
		artistUC.EXPECT().Search(mock.Anything, "Lisa").Return([]*entity.Artist{
			{ID: namesakeArtistID, Name: "Lisa", MBID: "fde67432-278f-4a41-9e2f-0d1b35d8a3dc", MBIDStatus: entity.MBIDStatusAmbiguous},
		}, nil).Once()
		ts := newTestFanNamesakeServer(t, artistUC, usecasemocks.NewMockCatalogArtistUseCase(t))

		resp, err := artistv1connect.NewArtistServiceClient(connect.NewClient(connecthttp.NewTransport(ts.Client(), ts.URL))).
			Search(context.Background(), &artistv1.SearchRequest{Query: "Lisa"})

		require.NoError(t, err)
		require.Len(t, resp.GetArtists(), 1)
		assert.Equal(t, entityv1.ArtistMbidStatus_ARTIST_MBID_STATUS_AMBIGUOUS, resp.GetArtists()[0].GetMbidStatus())
	})
}

func TestFanServer_CatalogArtistListByArtist(t *testing.T) {
	t.Parallel()
	list := func(ts *httptest.Server, req *catalogartistv1.ListByArtistRequest) (*catalogartistv1.ListByArtistResponse, error) {
		return catalogartistv1connect.NewCatalogArtistServiceClient(connect.NewClient(connecthttp.NewTransport(ts.Client(), ts.URL))).ListByArtist(context.Background(), req)
	}

	// @spec components/adapter/fan/api/rpc/catalog-artist "Guest reads the namesakes"
	t.Run("Guest reads the namesakes", func(t *testing.T) {
		t.Parallel()
		catalogUC := usecasemocks.NewMockCatalogArtistUseCase(t)
		catalogUC.EXPECT().ListByArtist(mock.Anything, namesakeArtistID).Return([]*entity.CatalogArtist{
			{MBID: namesakeLisaJP, Name: "LiSA", LocalName: new("LiSA"), Description: new("日本の歌手")},
			{MBID: namesakeLisaBP, Name: "LISA", LocalName: new("リサ"), Description: new("BLACKPINKのメンバー")},
		}, nil).Once()
		ts := newTestFanNamesakeServer(t, usecasemocks.NewMockArtistUseCase(t), catalogUC)

		resp, err := list(ts, &catalogartistv1.ListByArtistRequest{ArtistId: &entityv1.ArtistId{Value: namesakeArtistID}})

		require.NoError(t, err)
		got := resp.GetCatalogArtists()
		require.Len(t, got, 2)
		assert.Equal(t, namesakeLisaJP, got[0].GetMbid().GetValue(), "in the recorded order")
		assert.Equal(t, "LiSA", got[0].GetLocalName().GetValue())
		assert.Equal(t, "日本の歌手", got[0].GetDescription().GetValue())
		assert.Equal(t, namesakeLisaBP, got[1].GetMbid().GetValue())
		assert.Equal(t, "BLACKPINKのメンバー", got[1].GetDescription().GetValue())
	})

	// @spec components/adapter/fan/api/rpc/catalog-artist "Unknown artist"
	t.Run("Unknown artist", func(t *testing.T) {
		t.Parallel()
		catalogUC := usecasemocks.NewMockCatalogArtistUseCase(t)
		catalogUC.EXPECT().ListByArtist(mock.Anything, namesakeArtistID).Return(nil, apperr.New(codes.NotFound, "no such artist")).Once()
		ts := newTestFanNamesakeServer(t, usecasemocks.NewMockArtistUseCase(t), catalogUC)

		_, err := list(ts, &catalogartistv1.ListByArtistRequest{ArtistId: &entityv1.ArtistId{Value: namesakeArtistID}})

		assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
	})

	// @spec components/adapter/fan/api/rpc/catalog-artist "Malformed artist id"
	t.Run("Malformed artist id", func(t *testing.T) {
		t.Parallel()
		ts := newTestFanNamesakeServer(t, usecasemocks.NewMockArtistUseCase(t), usecasemocks.NewMockCatalogArtistUseCase(t))

		_, err := list(ts, &catalogartistv1.ListByArtistRequest{ArtistId: &entityv1.ArtistId{Value: "not-a-uuid"}})

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})
}
