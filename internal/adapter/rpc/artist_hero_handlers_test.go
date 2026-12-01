package rpc_test

import (
	"context"
	"testing"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	adminartistv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/admin/artist/v1"
	artistv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/artist/v1"
	concertv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/concert/v1"
	followv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/follow/v1"
	organizerartistv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/organizer/artist/v1"
	handler "github.com/liverty-music/backend/internal/adapter/rpc"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/gcp/storage"
	"github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const heroHandlerArtistID = "0192f6a0-0000-7000-8000-000000000001"

func heroHandlerArtist(heroID *string) *entity.Artist {
	return &entity.Artist{
		ID: heroHandlerArtistID, Name: "Yorushika", MBID: "mbid-123", HeroFanartImageID: heroID,
		Fanart: &entity.Fanart{ArtistBackground: []entity.FanartImage{{ID: "10361", URL: "https://assets.fanart.tv/b.jpg", Likes: 3}}},
	}
}

func heroURLs() *storage.ArtistHeroURLBuilder {
	return storage.NewArtistHeroURLBuilder("https://cdn.example")
}

func assertFourHeroImages(t *testing.T, a *entityv1.Artist) {
	t.Helper()
	images := a.GetFanart().GetArtistHero().GetImages()
	require.Len(t, images, 4)
	for i, width := range []uint32{640, 960, 1280, 1920} {
		assert.Equal(t, width, images[i].GetWidth())
		assert.NotEmpty(t, images[i].GetUrl().GetValue())
	}
}

func TestFanArtistResponsesCarryTheHero(t *testing.T) {
	t.Parallel()
	logger, err := logging.New()
	require.NoError(t, err)

	t.Run("an artist with a hero carries its four images in every artist response", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/artist "Artist with a hero"
		t.Parallel()
		artists := []*entity.Artist{heroHandlerArtist(new("10361"))}
		uc := mocks.NewMockArtistUseCase(t)
		uc.EXPECT().Search(mock.Anything, "yoru").Return(artists, nil).Once()
		uc.EXPECT().List(mock.Anything).Return(artists, nil).Once()
		uc.EXPECT().ListTop(mock.Anything, "", "", int32(0)).Return(artists, nil).Once()
		uc.EXPECT().ListSimilar(mock.Anything, "x", int32(0)).Return(artists, nil).Once()
		uc.EXPECT().ChooseNamesake(mock.Anything, "x", "y").Return(artists[0], nil).Once()
		h := handler.NewArtistHandler(uc, heroURLs(), logger)
		ctx := context.Background()

		search, err := h.Search(ctx, &artistv1.SearchRequest{Query: "yoru"})
		require.NoError(t, err)
		list, err := h.List(ctx, &artistv1.ListRequest{})
		require.NoError(t, err)
		top, err := h.ListTop(ctx, &artistv1.ListTopRequest{})
		require.NoError(t, err)
		similar, err := h.ListSimilar(ctx, &artistv1.ListSimilarRequest{ArtistId: &entityv1.ArtistId{Value: "x"}})
		require.NoError(t, err)
		chosen, err := h.ChooseNamesake(ctx, &artistv1.ChooseNamesakeRequest{ArtistId: &entityv1.ArtistId{Value: "x"}, Mbid: &entityv1.Mbid{Value: "y"}})
		require.NoError(t, err)

		for _, a := range []*entityv1.Artist{search.GetArtists()[0], list.GetArtists()[0], top.GetArtists()[0], similar.GetArtists()[0], chosen.GetArtist()} {
			assertFourHeroImages(t, a)
		}
	})

	t.Run("an artist without a hero carries none, though it has a background", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/artist "Artist without a hero"
		t.Parallel()
		uc := mocks.NewMockArtistUseCase(t)
		uc.EXPECT().Search(mock.Anything, "yoru").Return([]*entity.Artist{heroHandlerArtist(nil)}, nil).Once()
		h := handler.NewArtistHandler(uc, heroURLs(), logger)

		resp, err := h.Search(context.Background(), &artistv1.SearchRequest{Query: "yoru"})

		require.NoError(t, err)
		assert.Nil(t, resp.GetArtists()[0].GetFanart().GetArtistHero())
		assert.NotNil(t, resp.GetArtists()[0].GetFanart().GetArtistBackground())
	})

	t.Run("the admin server's ArtistService carries no hero", func(t *testing.T) {
		t.Parallel()
		uc := mocks.NewMockArtistUseCase(t)
		uc.EXPECT().Search(mock.Anything, "yoru").Return([]*entity.Artist{heroHandlerArtist(new("10361"))}, nil).Once()
		h := handler.NewArtistHandler(uc, nil, logger)

		resp, err := h.Search(context.Background(), &artistv1.SearchRequest{Query: "yoru"})

		require.NoError(t, err)
		assert.Nil(t, resp.GetArtists()[0].GetFanart().GetArtistHero())
	})

	t.Run("a builder with no CDN base returns no hero", func(t *testing.T) {
		t.Parallel()
		uc := mocks.NewMockArtistUseCase(t)
		uc.EXPECT().Search(mock.Anything, "yoru").Return([]*entity.Artist{heroHandlerArtist(new("10361"))}, nil).Once()
		h := handler.NewArtistHandler(uc, storage.NewArtistHeroURLBuilder(""), logger)

		resp, err := h.Search(context.Background(), &artistv1.SearchRequest{Query: "yoru"})

		require.NoError(t, err)
		assert.Nil(t, resp.GetArtists()[0].GetFanart().GetArtistHero())
	})

	t.Run("the artists a concert response refers to carry the hero", func(t *testing.T) {
		t.Parallel()
		concertUC := mocks.NewMockConcertUseCase(t)
		concertUC.EXPECT().ListByArtist(mock.Anything, heroHandlerArtistID).Return([]*entity.Concert{
			{ID: "c1", SeriesID: "s1", VenueID: "v1", Series: &entity.Series{ID: "s1", Title: "Tour"}, Artists: []*entity.Artist{heroHandlerArtist(new("10361"))}},
		}, nil).Once()
		h := handler.NewConcertHandler(concertUC, mocks.NewMockUserUseCase(t), cdnURLs(t), heroURLs(), logger)

		resp, err := h.ListByArtist(context.Background(), &concertv1.ListByArtistRequest{ArtistId: &entityv1.ArtistId{Value: heroHandlerArtistID}})

		require.NoError(t, err)
		require.Len(t, resp.GetArtists(), 1)
		assertFourHeroImages(t, resp.GetArtists()[0])
	})

	t.Run("a fan's followed artists carry the hero", func(t *testing.T) {
		t.Parallel()
		followUC := mocks.NewMockFollowUseCase(t)
		userUC := mocks.NewMockUserUseCase(t)
		userUC.EXPECT().ResolveCaller(mock.Anything, "ext-user-1").Return(&entity.User{ID: "user-1"}, nil).Once()
		followUC.EXPECT().List(mock.Anything, "user-1").Return([]*entity.FollowedArtist{
			{Artist: heroHandlerArtist(new("10361")), Hype: entity.HypeHome},
		}, nil).Once()
		h := handler.NewFollowHandler(followUC, userUC, heroURLs(), logger)

		resp, err := h.List(followAuthedCtx("ext-user-1"), &followv1.ListRequest{})

		require.NoError(t, err)
		require.Len(t, resp.GetArtists(), 1)
		assertFourHeroImages(t, resp.GetArtists()[0].GetArtist())
	})
}

// The admin and organizer responses use the plain mapper, which carries no
// hero, whatever the artist has.
func TestAdminAndOrganizerArtistResponsesCarryNoHero(t *testing.T) {
	t.Parallel()
	withHero := heroHandlerArtist(new("10361"))

	t.Run("admin ArtistService.Get", func(t *testing.T) {
		t.Parallel()
		uc := mocks.NewMockArtistUseCase(t)
		uc.EXPECT().Get(mock.Anything, heroHandlerArtistID).Return(withHero, nil).Once()

		resp, err := newAdminArtistHandler(t, uc).Get(context.Background(), &adminartistv1.GetRequest{ArtistId: &entityv1.ArtistId{Value: heroHandlerArtistID}})

		require.NoError(t, err)
		assert.Nil(t, resp.GetArtist().GetFanart().GetArtistHero())
		assert.NotNil(t, resp.GetArtist().GetFanart().GetArtistBackground(), "the rest of the fanart is as before")
	})

	t.Run("organizer ArtistService.List", func(t *testing.T) {
		t.Parallel()
		organizerUC := mocks.NewMockOrganizerUseCase(t)
		artistUC := mocks.NewMockArtistUseCase(t)
		organizerUC.EXPECT().ResolveCaller(mock.Anything, testProviderOrganizerID).Return(activeOrganizer(), nil).Once()
		artistUC.EXPECT().ListByOrganizer(mock.Anything, testOrganizerID).Return([]*entity.Artist{withHero}, nil).Once()

		resp, err := newOrganizerArtistHandler(t, organizerUC, artistUC).List(orgCtx(testProviderOrganizerID), &organizerartistv1.ListRequest{})

		require.NoError(t, err)
		require.Len(t, resp.GetArtists(), 1)
		assert.Nil(t, resp.GetArtists()[0].GetFanart().GetArtistHero())
	})
}
