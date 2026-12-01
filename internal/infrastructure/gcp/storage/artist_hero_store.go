package storage

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// ArtistHeroObjectKey returns the key, in the served bucket, of the copy of an
// artist's hero offered at width: cdn/artists/{artist_id}/{fanart_image_id}/{width}.webp.
// The CDN serves the bucket as is, so the copy's URL is the CDN base followed
// by this key. The catalog image id is in the key, so a key never changes
// content and a replacement needs no invalidation.
func ArtistHeroObjectKey(artistID, fanartImageID string, width int) string {
	return ArtistHeroObjectPrefix(artistID, fanartImageID) + strconv.Itoa(width) + ".webp"
}

// ArtistHeroObjectPrefix returns the key prefix of every copy of the hero made
// for an artist from one catalog image: cdn/artists/{artist_id}/{fanart_image_id}/.
// The trailing slash keeps one image id from matching another that starts with it.
func ArtistHeroObjectPrefix(artistID, fanartImageID string) string {
	return "cdn/artists/" + artistID + "/" + fanartImageID + "/"
}

// artistHeroCacheControl is the cache lifetime of a hero copy: 1 day, so that
// after a removal no CDN or browser cache serves the image for longer. The
// series covers' immutable lifetime would keep a removed image for a year.
const artistHeroCacheControl = "public, max-age=86400"

// artistHeroTimeout bounds one Store or Delete call; the GCS client otherwise
// retries an unreachable storage until the context ends.
const artistHeroTimeout = 2 * time.Minute

// ArtistHeroStore implements entity.ArtistHeroStore over the served bucket.
type ArtistHeroStore struct {
	storer  *GCSStorer
	bucket  string
	timeout time.Duration
}

var _ entity.ArtistHeroStore = (*ArtistHeroStore)(nil)

// NewArtistHeroStore returns a store that writes hero copies to the served
// bucket through storer.
func NewArtistHeroStore(storer *GCSStorer, bucket string) *ArtistHeroStore {
	return &ArtistHeroStore{storer: storer, bucket: bucket, timeout: artistHeroTimeout}
}

// Store writes every image of the hero, each as image/webp with a cache
// lifetime of 1 day, under its own key. Writing the same hero again replaces
// the objects with identical content.
func (s *ArtistHeroStore) Store(ctx context.Context, hero *entity.ArtistHero) error {
	if err := hero.Validate(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	for _, img := range hero.Images {
		key := ArtistHeroObjectKey(hero.ArtistID, hero.FanartImageID, img.Width)
		if err := s.storer.Put(ctx, s.bucket, key, "image/webp", artistHeroCacheControl, img.Data); err != nil {
			return err
		}
	}
	return nil
}

// Delete removes every object under the hero's prefix; none left counts as
// removed.
func (s *ArtistHeroStore) Delete(ctx context.Context, artistID, fanartImageID string) error {
	// An empty artist id or an unsafe image id would widen the prefix.
	if artistID == "" || !entity.IsValidFanartImageID(fanartImageID) {
		return apperr.New(codes.InvalidArgument, "artist hero delete needs an artist id and a safe catalog image id")
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	return s.storer.DeletePrefix(ctx, s.bucket, ArtistHeroObjectPrefix(artistID, fanartImageID))
}

// ArtistHeroURLBuilder composes the public CDN URLs of an artist's hero
// copies. Like [SeriesImageURLBuilder] it lives next to the object keys it
// maps: the CDN serves the bucket as is.
type ArtistHeroURLBuilder struct {
	cdnBase string
}

// NewArtistHeroURLBuilder creates an ArtistHeroURLBuilder for the given CDN
// base URL. Trailing slashes are trimmed so URLs never contain a double slash.
func NewArtistHeroURLBuilder(cdnBase string) *ArtistHeroURLBuilder {
	return &ArtistHeroURLBuilder{cdnBase: strings.TrimRight(cdnBase, "/")}
}

// ImageURL returns the public CDN URL of the copy of the hero made from
// fanartImageID, offered at width: {cdnBase}/{ArtistHeroObjectKey}. Returns ""
// when no CDN base is configured, so callers never emit a malformed relative URL.
func (b *ArtistHeroURLBuilder) ImageURL(artistID, fanartImageID string, width int) string {
	if b == nil || b.cdnBase == "" {
		return ""
	}
	return b.cdnBase + "/" + ArtistHeroObjectKey(artistID, fanartImageID, width)
}
