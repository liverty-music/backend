package pb

import (
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/liverty-music/backend/internal/entity"
)

// ArtistHeroURLs composes the public CDN URLs of an artist's hero copies. The
// object storage package implements it, because only it knows the object key a
// copy is stored under; it is wired in internal/di.
type ArtistHeroURLs interface {
	// ImageURL returns the public URL of the copy of the hero made from
	// fanartImageID, offered at width, or "" when no CDN base is configured.
	ImageURL(artistID, fanartImageID string, width int) string
}

// FromArtistWithHero maps an Artist like [FromArtist] and, when the artist has
// a hero, gives its Fanart the hero's four addresses (narrowest first). The
// Fanart is created when the artist has none: a stored hero is always
// returned. An artist without a hero, a nil urls and a builder with no CDN
// base all give no hero. Only the fan-facing handlers call it; the admin,
// organizer and event paths use [FromArtist], which carries none.
func FromArtistWithHero(urls ArtistHeroURLs, a *entity.Artist) *entityv1.Artist {
	proto := FromArtist(a)
	hero := artistHeroProto(urls, a)
	if proto == nil || hero == nil {
		return proto
	}
	if proto.Fanart == nil {
		proto.Fanart = &entityv1.Fanart{}
	}
	proto.Fanart.ArtistHero = hero
	return proto
}

// FromArtistsWithHero maps Artists with [FromArtistWithHero], in order.
func FromArtistsWithHero(urls ArtistHeroURLs, artists []*entity.Artist) []*entityv1.Artist {
	out := make([]*entityv1.Artist, 0, len(artists))
	for _, a := range artists {
		out = append(out, FromArtistWithHero(urls, a))
	}
	return out
}

// FromFollowedArtistsWithHero maps FollowedArtists like [FromFollowedArtists],
// each Artist with its hero.
func FromFollowedArtistsWithHero(urls ArtistHeroURLs, followed []*entity.FollowedArtist) []*entityv1.FollowedArtist {
	out := make([]*entityv1.FollowedArtist, 0, len(followed))
	for _, fa := range followed {
		msg := FromFollowedArtist(fa)
		if msg != nil && fa.Artist != nil {
			msg.Artist = FromArtistWithHero(urls, fa.Artist)
		}
		out = append(out, msg)
	}
	return out
}

// ReferencedArtistsWithHero returns every Artist the concerts refer to like
// [ReferencedArtists], each with its hero.
func ReferencedArtistsWithHero(urls ArtistHeroURLs, concerts []*entity.Concert) []*entityv1.Artist {
	seen := make(map[string]bool)
	out := make([]*entityv1.Artist, 0)
	for _, c := range concerts {
		if c == nil {
			continue
		}
		for _, a := range c.Artists {
			if a == nil || seen[a.ID] {
				continue
			}
			seen[a.ID] = true
			out = append(out, FromArtistWithHero(urls, a))
		}
	}
	return out
}

// artistHeroProto builds the hero message of an artist, or nil when the artist
// has none or an address cannot be composed.
func artistHeroProto(urls ArtistHeroURLs, a *entity.Artist) *entityv1.ArtistHero {
	if urls == nil || a == nil || a.HeroFanartImageID == nil {
		return nil
	}
	hero := &entityv1.ArtistHero{}
	for _, width := range entity.ArtistHeroWidths() {
		url := urls.ImageURL(a.ID, *a.HeroFanartImageID, width)
		if url == "" {
			return nil
		}
		hero.Images = append(hero.Images, &entityv1.ArtistHeroImage{Url: &entityv1.Url{Value: url}, Width: uint32(width)})
	}
	return hero
}
