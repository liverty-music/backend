package entity

import (
	"cmp"
	"context"
	"slices"
)

// Fanart holds community-curated artist images sourced from fanart.tv.
// The struct mirrors the fanart.tv API response structure so that JSON
// marshalling/unmarshalling works directly with both the API and the
// database JSONB column.
type Fanart struct {
	// ArtistThumb contains square portrait photos of the artist (1000x1000).
	ArtistThumb []FanartImage `json:"artistthumb"`
	// ArtistBackground contains high-resolution backdrop images (1920x1080).
	ArtistBackground []FanartImage `json:"artistbackground"`
	// MusicBanner contains wide banner images (1000x185).
	MusicBanner []FanartImage `json:"musicbanner"`
}

// FanartImage represents a single community-curated image from fanart.tv.
type FanartImage struct {
	// ID is the fanart.tv internal image identifier.
	ID string `json:"id"`
	// URL is the fully qualified URL to the hosted image.
	URL string `json:"url"`
	// Likes is the number of community votes for this image.
	Likes int `json:"likes,string"`
	// Lang is the ISO 639 language code associated with the image.
	Lang string `json:"lang"`
}

// BestImage returns the image with the highest community vote count from the
// given slice, the one listed first when several share the highest count.
// ok is false when the slice is empty.
func BestImage(images []FanartImage) (best FanartImage, ok bool) {
	if len(images) == 0 {
		return FanartImage{}, false
	}
	return slices.MaxFunc(images, func(a, b FanartImage) int {
		return cmp.Compare(a.Likes, b.Likes)
	}), true
}

// BestByLikes returns the URL of the image with the highest community vote
// count from the given slice. Returns an empty string when the slice is empty.
func BestByLikes(images []FanartImage) string {
	best, _ := BestImage(images)
	return best.URL
}

// BestBackground returns the artist's best artist_background image; ok is
// false when there is none (also on a nil Fanart).
func (f *Fanart) BestBackground() (FanartImage, bool) {
	if f == nil {
		return FanartImage{}, false
	}
	return BestImage(f.ArtistBackground)
}

// ListsBackground reports whether an artist_background image has the given
// catalog id (false on a nil Fanart).
func (f *Fanart) ListsBackground(id string) bool {
	if f == nil {
		return false
	}
	return slices.ContainsFunc(f.ArtistBackground, func(img FanartImage) bool { return img.ID == id })
}

// ArtistImageResolver fetches artist image data from an external provider.
type ArtistImageResolver interface {
	// ResolveImages fetches image data for the artist identified by the given
	// MusicBrainz ID. Returns nil without error when no images are found.
	//
	// # Possible errors:
	//
	//   - Unavailable: the external image service is down or rate-limited.
	//   - Internal: unexpected failure during resolution.
	ResolveImages(ctx context.Context, mbid string) (*Fanart, error)
}
