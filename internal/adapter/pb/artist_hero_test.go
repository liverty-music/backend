package pb_test

import (
	"testing"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/gcp/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const heroTestArtistID = "0192f6a0-0000-7000-8000-000000000001"

func heroTestArtist(heroID *string) *entity.Artist {
	return &entity.Artist{
		ID: heroTestArtistID, Name: "Yorushika", MBID: "mbid-123", HeroFanartImageID: heroID,
		Fanart: &entity.Fanart{ArtistBackground: []entity.FanartImage{{ID: "10361", URL: "https://assets.fanart.tv/b.jpg", Likes: 3}}},
	}
}

func TestFromArtistWithHero(t *testing.T) {
	t.Parallel()
	urls := storage.NewArtistHeroURLBuilder("https://cdn.example")

	t.Run("gives an artist with a hero its four addresses, narrowest first", func(t *testing.T) {
		t.Parallel()
		got := pb.FromArtistWithHero(urls, heroTestArtist(new("10361")))

		require.NotNil(t, got.GetFanart().GetArtistHero())
		images := got.GetFanart().GetArtistHero().GetImages()
		require.Len(t, images, 4)
		for i, width := range []uint32{640, 960, 1280, 1920} {
			assert.Equal(t, width, images[i].GetWidth())
		}
		assert.Equal(t, "https://cdn.example/cdn/artists/"+heroTestArtistID+"/10361/640.webp", images[0].GetUrl().GetValue())
		assert.Equal(t, "https://cdn.example/cdn/artists/"+heroTestArtistID+"/10361/1920.webp", images[3].GetUrl().GetValue())
		// The catalog's own address keeps being returned.
		assert.Equal(t, "https://assets.fanart.tv/b.jpg", got.GetFanart().GetArtistBackground().GetValue())
	})

	t.Run("gives an artist without a hero none, whatever its background", func(t *testing.T) {
		t.Parallel()
		got := pb.FromArtistWithHero(urls, heroTestArtist(nil))

		assert.Nil(t, got.GetFanart().GetArtistHero())
		assert.Equal(t, "https://assets.fanart.tv/b.jpg", got.GetFanart().GetArtistBackground().GetValue())
	})

	t.Run("returns the hero in a Fanart of its own when the artist's fanart is gone", func(t *testing.T) {
		// @spec components/adapter/fan/api/rpc/artist "Hero without catalog images"
		t.Parallel()
		a := heroTestArtist(new("10361"))
		a.Fanart = nil

		got := pb.FromArtistWithHero(urls, a)

		require.NotNil(t, got.GetFanart())
		assert.Len(t, got.GetFanart().GetArtistHero().GetImages(), 4)
		assert.Nil(t, got.GetFanart().ArtistBackground)
	})

	t.Run("gives no hero when no CDN base is configured", func(t *testing.T) {
		t.Parallel()
		got := pb.FromArtistWithHero(storage.NewArtistHeroURLBuilder(""), heroTestArtist(new("10361")))

		assert.Nil(t, got.GetFanart().GetArtistHero())
	})

	t.Run("gives no hero without a builder", func(t *testing.T) {
		t.Parallel()
		got := pb.FromArtistWithHero(nil, heroTestArtist(new("10361")))

		assert.Nil(t, got.GetFanart().GetArtistHero())
		var typedNil *storage.ArtistHeroURLBuilder
		assert.Nil(t, pb.FromArtistWithHero(typedNil, heroTestArtist(new("10361"))).GetFanart().GetArtistHero())
	})

	t.Run("maps a nil artist to nil", func(t *testing.T) {
		t.Parallel()
		assert.Nil(t, pb.FromArtistWithHero(urls, nil))
	})

	t.Run("an artist with no fanart and no hero keeps no fanart", func(t *testing.T) {
		t.Parallel()
		got := pb.FromArtistWithHero(urls, &entity.Artist{ID: heroTestArtistID, Name: "n", MBID: "m"})

		assert.Nil(t, got.Fanart)
	})
}

// The paths that do not use the fan-facing mappers carry no hero.
func TestArtistMappersWithoutHero(t *testing.T) {
	t.Parallel()
	artist := heroTestArtist(new("10361"))

	t.Run("FromArtist carries no hero", func(t *testing.T) {
		t.Parallel()
		assert.Nil(t, pb.FromArtist(artist).GetFanart().GetArtistHero())
	})

	t.Run("ReferencedArtists carries no hero", func(t *testing.T) {
		t.Parallel()
		got := pb.ReferencedArtists([]*entity.Concert{{Artists: []*entity.Artist{artist}}})

		require.Len(t, got, 1)
		assert.Nil(t, got[0].GetFanart().GetArtistHero())
	})
}

func TestReferencedArtistsWithHero(t *testing.T) {
	t.Parallel()
	urls := storage.NewArtistHeroURLBuilder("https://cdn.example")
	a, b := heroTestArtist(new("10361")), heroTestArtist(nil)
	b.ID = "other"

	got := pb.ReferencedArtistsWithHero(urls, []*entity.Concert{{Artists: []*entity.Artist{a, b}}, nil, {Artists: []*entity.Artist{a}}})

	require.Len(t, got, 2, "each artist once, in order")
	assert.Len(t, got[0].GetFanart().GetArtistHero().GetImages(), 4)
	assert.Nil(t, got[1].GetFanart().GetArtistHero())
}

func TestFromFollowedArtistsWithHero(t *testing.T) {
	t.Parallel()
	urls := storage.NewArtistHeroURLBuilder("https://cdn.example")

	got := pb.FromFollowedArtistsWithHero(urls, []*entity.FollowedArtist{{Artist: heroTestArtist(new("10361")), Hype: entity.HypeHome}})

	require.Len(t, got, 1)
	assert.Equal(t, entityv1.HypeType_HYPE_TYPE_HOME, got[0].GetHype())
	assert.Len(t, got[0].GetArtist().GetFanart().GetArtistHero().GetImages(), 4)
}
