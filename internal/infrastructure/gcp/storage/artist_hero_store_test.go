package storage_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	storage "github.com/liverty-music/backend/internal/infrastructure/gcp/storage"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testHeroArtistID = "0192f6a0-0000-7000-8000-000000000001"
	testHeroImageA   = "10361"
	testHeroImageB   = "10362"
)

func newHeroStore(t *testing.T, fake *fakeGCS) *storage.ArtistHeroStore {
	t.Helper()
	store := storage.NewArtistHeroStore(newFakeStorer(t, fake), testServedBucket)
	// Short enough for the unavailable case, which the client keeps retrying.
	store.SetTimeoutForTest(2 * time.Second)
	return store
}

func fourHeroImages() []entity.ArtistHeroImage {
	var images []entity.ArtistHeroImage
	for _, w := range entity.ArtistHeroWidths() {
		images = append(images, entity.ArtistHeroImage{Width: w, Data: []byte(fmt.Sprintf("webp-%d", w))})
	}
	return images
}

func TestArtistHeroStore_Store(t *testing.T) {
	t.Parallel()

	t.Run("serves every image afterwards", func(t *testing.T) {
		// @spec components/entity/artist-hero/store "Four images"
		t.Parallel()
		fake := newFakeGCS(nil)
		store := newHeroStore(t, fake)

		err := store.Store(context.Background(), entity.NewArtistHero(testHeroArtistID, testHeroImageA, fourHeroImages()))

		require.NoError(t, err)
		for _, w := range entity.ArtistHeroWidths() {
			key := fmt.Sprintf("cdn/artists/%s/%s/%d.webp", testHeroArtistID, testHeroImageA, w)
			obj, ok := fake.object(testServedBucket, key)
			require.True(t, ok, key)
			assert.Equal(t, "image/webp", obj.contentType)
			assert.NotEmpty(t, obj.data)
		}
	})

	t.Run("fails with InvalidArgument and stores nothing when two images have the same width", func(t *testing.T) {
		// @spec components/entity/artist-hero/store "Same width twice"
		t.Parallel()
		fake := newFakeGCS(nil)
		store := newHeroStore(t, fake)
		images := []entity.ArtistHeroImage{{Width: 960, Data: []byte("a")}, {Width: 960, Data: []byte("b")}}

		err := store.Store(context.Background(), entity.NewArtistHero(testHeroArtistID, testHeroImageA, images))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
		assert.Empty(t, fake.objects[testServedBucket])
	})

	t.Run("fails with InvalidArgument when no image is given", func(t *testing.T) {
		t.Parallel()
		store := newHeroStore(t, newFakeGCS(nil))

		err := store.Store(context.Background(), entity.NewArtistHero(testHeroArtistID, testHeroImageA, nil))

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("fails with Unavailable when the storage cannot be reached", func(t *testing.T) {
		// @spec components/entity/artist-hero/store "Storage unreachable"
		t.Parallel()
		fake := newFakeGCS(nil)
		fake.unavailableBuckets[testServedBucket] = true
		store := newHeroStore(t, fake)

		err := store.Store(context.Background(), entity.NewArtistHero(testHeroArtistID, testHeroImageA, fourHeroImages()))

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("fails with Internal for any other failure", func(t *testing.T) {
		t.Parallel()
		fake := newFakeGCS(nil)
		fake.failBuckets[testServedBucket] = true
		store := newHeroStore(t, fake)

		err := store.Store(context.Background(), entity.NewArtistHero(testHeroArtistID, testHeroImageA, fourHeroImages()))

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})

	t.Run("serves each image with a cache lifetime of 1 day", func(t *testing.T) {
		// @spec components/entity/artist-hero/store "Cache lifetime"
		t.Parallel()
		fake := newFakeGCS(nil)
		store := newHeroStore(t, fake)

		require.NoError(t, store.Store(context.Background(), entity.NewArtistHero(testHeroArtistID, testHeroImageA, fourHeroImages())))

		obj, ok := fake.object(testServedBucket, storage.ArtistHeroObjectKey(testHeroArtistID, testHeroImageA, 1280))
		require.True(t, ok)
		assert.Equal(t, "public, max-age=86400", obj.cacheControl)
	})

	t.Run("succeeds again with the same arguments and leaves each image once", func(t *testing.T) {
		// @spec components/entity/artist-hero/store "Repeated call"
		t.Parallel()
		fake := newFakeGCS(nil)
		store := newHeroStore(t, fake)
		hero := entity.NewArtistHero(testHeroArtistID, testHeroImageA, fourHeroImages())

		require.NoError(t, store.Store(context.Background(), hero))
		require.NoError(t, store.Store(context.Background(), hero))

		assert.Len(t, fake.objects[testServedBucket], 4)
	})
}

func TestArtistHeroStore_Delete(t *testing.T) {
	t.Parallel()

	keysOf := func(imageID string) []string {
		var keys []string
		for _, w := range entity.ArtistHeroWidths() {
			keys = append(keys, storage.ArtistHeroObjectKey(testHeroArtistID, imageID, w))
		}
		return keys
	}

	t.Run("removes every image of the hero", func(t *testing.T) {
		// @spec components/entity/artist-hero/delete "Served hero"
		t.Parallel()
		fake := newFakeGCS(map[string][]string{testServedBucket: keysOf(testHeroImageA)})
		store := newHeroStore(t, fake)

		require.NoError(t, store.Delete(context.Background(), testHeroArtistID, testHeroImageA))

		for _, key := range keysOf(testHeroImageA) {
			assert.False(t, fake.exists(testServedBucket, key), key)
		}
	})

	t.Run("succeeds when no image of the hero exists", func(t *testing.T) {
		// @spec components/entity/artist-hero/delete "Already removed"
		t.Parallel()
		store := newHeroStore(t, newFakeGCS(nil))

		assert.NoError(t, store.Delete(context.Background(), testHeroArtistID, testHeroImageA))
	})

	t.Run("keeps the hero made from another catalog image", func(t *testing.T) {
		// @spec components/entity/artist-hero/delete "Another hero of the artist"
		t.Parallel()
		// An id that starts with the deleted one must stay too.
		longer := testHeroImageA + "0"
		fake := newFakeGCS(map[string][]string{testServedBucket: append(append(keysOf(testHeroImageA), keysOf(testHeroImageB)...), keysOf(longer)...)})
		store := newHeroStore(t, fake)

		require.NoError(t, store.Delete(context.Background(), testHeroArtistID, testHeroImageA))

		for _, key := range append(keysOf(testHeroImageB), keysOf(longer)...) {
			assert.True(t, fake.exists(testServedBucket, key), key)
		}
	})

	t.Run("fails with Unavailable when the storage cannot be reached", func(t *testing.T) {
		// @spec components/entity/artist-hero/delete "Storage unreachable"
		t.Parallel()
		fake := newFakeGCS(map[string][]string{testServedBucket: keysOf(testHeroImageA)})
		fake.unavailableBuckets[testServedBucket] = true
		store := newHeroStore(t, fake)

		err := store.Delete(context.Background(), testHeroArtistID, testHeroImageA)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})

	t.Run("fails with Internal for any other failure", func(t *testing.T) {
		t.Parallel()
		fake := newFakeGCS(map[string][]string{testServedBucket: keysOf(testHeroImageA)})
		fake.failBuckets[testServedBucket] = true
		store := newHeroStore(t, fake)

		assert.ErrorIs(t, store.Delete(context.Background(), testHeroArtistID, testHeroImageA), apperr.ErrInternal)
	})

	t.Run("refuses an id that would widen the prefix", func(t *testing.T) {
		t.Parallel()
		fake := newFakeGCS(map[string][]string{testServedBucket: keysOf(testHeroImageA)})
		store := newHeroStore(t, fake)

		assert.ErrorIs(t, store.Delete(context.Background(), testHeroArtistID, ""), apperr.ErrInvalidArgument)
		assert.ErrorIs(t, store.Delete(context.Background(), "", testHeroImageA), apperr.ErrInvalidArgument)
		assert.ErrorIs(t, store.Delete(context.Background(), testHeroArtistID, "../x"), apperr.ErrInvalidArgument)
		assert.Len(t, fake.objects[testServedBucket], 4)
	})
}

func TestArtistHeroURLBuilder_ImageURL(t *testing.T) {
	t.Parallel()

	t.Run("composes the address from the CDN base and the object key", func(t *testing.T) {
		t.Parallel()
		got := storage.NewArtistHeroURLBuilder("https://cdn.example/").ImageURL(testHeroArtistID, testHeroImageA, 640)

		assert.Equal(t, "https://cdn.example/cdn/artists/"+testHeroArtistID+"/"+testHeroImageA+"/640.webp", got)
	})

	t.Run("returns an empty address when no CDN base is configured", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, storage.NewArtistHeroURLBuilder("").ImageURL(testHeroArtistID, testHeroImageA, 640))
		var nilBuilder *storage.ArtistHeroURLBuilder
		assert.Empty(t, nilBuilder.ImageURL(testHeroArtistID, testHeroImageA, 640))
	})
}
