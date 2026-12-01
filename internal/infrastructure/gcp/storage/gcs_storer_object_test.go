package storage_test

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	gcs "cloud.google.com/go/storage"
	storage "github.com/liverty-music/backend/internal/infrastructure/gcp/storage"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
)

// storedObject is what an upload to the fake left: the metadata the storer
// set and the bytes.
type storedObject struct {
	contentType  string
	cacheControl string
	data         []byte
}

// fakeGCS serves the subset of the GCS JSON API that the storer uses: reading
// one object's metadata, listing a bucket by prefix, uploading one object and
// deleting one object. Objects are kept in memory per bucket. A bucket named
// in failBuckets answers every request with 403, which the client does not
// retry; one named in unavailableBuckets answers 503.
type fakeGCS struct {
	mu                 sync.Mutex
	objects            map[string]map[string]bool
	uploaded           map[string]map[string]storedObject
	failBuckets        map[string]bool
	unavailableBuckets map[string]bool
}

func newFakeGCS(objects map[string][]string) *fakeGCS {
	f := &fakeGCS{
		objects:            map[string]map[string]bool{},
		uploaded:           map[string]map[string]storedObject{},
		failBuckets:        map[string]bool{},
		unavailableBuckets: map[string]bool{},
	}
	for bucket, names := range objects {
		f.objects[bucket] = map[string]bool{}
		for _, name := range names {
			f.objects[bucket][name] = true
		}
	}
	return f
}

// object returns what an upload left under name, and whether it exists.
func (f *fakeGCS) object(bucket, name string) (storedObject, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.uploaded[bucket][name]
	return o, ok && f.objects[bucket][name]
}

func (f *fakeGCS) exists(bucket, name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.objects[bucket][name]
}

func (f *fakeGCS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	// Paths look like /storage/v1/b/{bucket}/o[/{object}], and
	// /upload/storage/v1/b/{bucket}/o for an upload.
	upload := false
	rest, ok := strings.CutPrefix(r.URL.EscapedPath(), "/storage/v1/b/")
	if !ok {
		rest, ok = strings.CutPrefix(r.URL.EscapedPath(), "/upload/storage/v1/b/")
		upload = ok
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	bucket, objectPart, _ := strings.Cut(rest, "/o")
	if f.failBuckets[bucket] {
		http.Error(w, `{"error":{"code":403,"message":"forbidden"}}`, http.StatusForbidden)
		return
	}
	if f.unavailableBuckets[bucket] {
		http.Error(w, `{"error":{"code":503,"message":"backend error"}}`, http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if upload {
		f.serveUpload(w, r, bucket)
		return
	}

	switch {
	case r.Method == http.MethodGet && objectPart == "":
		prefix := r.URL.Query().Get("prefix")
		items := []map[string]string{}
		for name := range f.objects[bucket] {
			if strings.HasPrefix(name, prefix) {
				items = append(items, map[string]string{"kind": "storage#object", "bucket": bucket, "name": name})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": "storage#objects", "items": items})
	case r.Method == http.MethodGet:
		name, err := url.PathUnescape(strings.TrimPrefix(objectPart, "/"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !f.objects[bucket][name] {
			writeNoSuchObject(w)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"kind": "storage#object", "bucket": bucket, "name": name})
	case r.Method == http.MethodDelete:
		name, err := url.PathUnescape(strings.TrimPrefix(objectPart, "/"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !f.objects[bucket][name] {
			writeNoSuchObject(w)
			return
		}
		delete(f.objects[bucket], name)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "unsupported", http.StatusNotImplemented)
	}
}

// serveUpload handles a multipart upload: a JSON part with the object's name
// and metadata, then the bytes.
func (f *fakeGCS) serveUpload(w http.ResponseWriter, r *http.Request, bucket string) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	mr := multipart.NewReader(r.Body, params["boundary"])
	metaPart, err := mr.NextPart()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var meta struct {
		Name         string `json:"name"`
		ContentType  string `json:"contentType"`
		CacheControl string `json:"cacheControl"`
	}
	if err := json.NewDecoder(metaPart).Decode(&meta); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	dataPart, err := mr.NextPart()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	data, err := io.ReadAll(dataPart)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if f.objects[bucket] == nil {
		f.objects[bucket] = map[string]bool{}
	}
	if f.uploaded[bucket] == nil {
		f.uploaded[bucket] = map[string]storedObject{}
	}
	f.objects[bucket][meta.Name] = true
	f.uploaded[bucket][meta.Name] = storedObject{contentType: meta.ContentType, cacheControl: meta.CacheControl, data: data}
	_ = json.NewEncoder(w).Encode(map[string]string{"kind": "storage#object", "bucket": bucket, "name": meta.Name})
}

func writeNoSuchObject(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":{"code":404,"message":"No such object"}}`))
}

func newFakeStorer(t *testing.T, fake *fakeGCS) *storage.GCSStorer {
	t.Helper()
	ts := httptest.NewServer(fake)
	t.Cleanup(ts.Close)
	client, err := gcs.NewClient(context.Background(),
		option.WithEndpoint(ts.URL+"/storage/v1/"),
		option.WithoutAuthentication(),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	logger, err := logging.New()
	require.NoError(t, err)
	return storage.NewGCSStorerWithClient(client, logger)
}

const (
	testInternalBucket = "liverty-music-test-internal"
	testServedBucket   = "liverty-music-test"
	testOrganizerID    = "org-1"
	testSeriesImageID  = "image-1"
)

func TestGCSStorer_DeleteOriginal(t *testing.T) {
	t.Parallel()

	original := storage.OriginalObjectKey(testOrganizerID, testSeriesImageID)
	sibling := storage.OriginalObjectKey(testOrganizerID, "image-2")

	tests := []struct {
		name    string
		objects []string
		fail    bool
		wantErr error
	}{
		{
			// @spec components/entity/series-image/delete-original "Uploaded original"
			name:    "removes the uploaded original",
			objects: []string{original, sibling},
		},
		{
			// @spec components/entity/series-image/delete-original "Already removed"
			name:    "succeeds when the original does not exist",
			objects: []string{sibling},
		},
		{
			name:    "returns Internal when storage fails",
			objects: []string{original},
			fail:    true,
			wantErr: apperr.ErrInternal,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeGCS(map[string][]string{testInternalBucket: tt.objects})
			fake.failBuckets[testInternalBucket] = tt.fail
			s := newFakeStorer(t, fake)

			err := s.DeleteOriginal(context.Background(), testInternalBucket, testOrganizerID, testSeriesImageID)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.False(t, fake.exists(testInternalBucket, original))
			assert.True(t, fake.exists(testInternalBucket, sibling), "another image's original must remain")
		})
	}
}

func TestGCSStorer_DeleteVariants(t *testing.T) {
	t.Parallel()

	thumb := storage.VariantObjectKey(testOrganizerID, testSeriesImageID, "thumb")
	large := storage.VariantObjectKey(testOrganizerID, testSeriesImageID, "large")
	sibling := storage.VariantObjectKey(testOrganizerID, "image-2", "thumb")

	tests := []struct {
		name    string
		objects []string
		fail    bool
		wantErr error
	}{
		{
			// @spec components/entity/series-image/delete-variants "Served cover"
			name:    "removes the thumbnail and the large image",
			objects: []string{thumb, large, sibling},
		},
		{
			// @spec components/entity/series-image/delete-variants "Already removed"
			name:    "succeeds when no served size exists",
			objects: []string{sibling},
		},
		{
			name:    "returns Internal when storage fails",
			objects: []string{thumb},
			fail:    true,
			wantErr: apperr.ErrInternal,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeGCS(map[string][]string{testServedBucket: tt.objects})
			fake.failBuckets[testServedBucket] = tt.fail
			s := newFakeStorer(t, fake)

			err := s.DeleteVariants(context.Background(), testServedBucket, testOrganizerID, testSeriesImageID)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.False(t, fake.exists(testServedBucket, thumb))
			assert.False(t, fake.exists(testServedBucket, large))
			assert.True(t, fake.exists(testServedBucket, sibling), "another image's variants must remain")
		})
	}
}

func TestGCSStorer_OriginalExists(t *testing.T) {
	t.Parallel()

	original := storage.OriginalObjectKey(testOrganizerID, testSeriesImageID)
	otherOrganizers := storage.OriginalObjectKey("org-2", testSeriesImageID)

	tests := []struct {
		name    string
		objects []string
		fail    bool
		want    bool
		wantErr error
	}{
		{
			// @spec components/entity/series-image/original-exists "Uploaded original"
			name:    "reports true for the organizer that uploaded the original",
			objects: []string{original},
			want:    true,
		},
		{
			// @spec components/entity/series-image/original-exists "Another Organizer's upload"
			name:    "reports false when the original was uploaded under another organizer",
			objects: []string{otherOrganizers},
			want:    false,
		},
		{
			// @spec components/entity/series-image/original-exists "Nothing uploaded"
			name:    "reports false when no original exists",
			objects: []string{storage.OriginalObjectKey(testOrganizerID, "image-2")},
			want:    false,
		},
		{
			name:    "returns Internal when storage fails",
			objects: []string{original},
			fail:    true,
			wantErr: apperr.ErrInternal,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeGCS(map[string][]string{testInternalBucket: tt.objects})
			fake.failBuckets[testInternalBucket] = tt.fail
			s := newFakeStorer(t, fake)

			got, err := s.OriginalExists(context.Background(), testInternalBucket, testOrganizerID, testSeriesImageID)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestGCSStorer_ReadOriginal(t *testing.T) {
	t.Parallel()

	t.Run("a missing original is NotFound", func(t *testing.T) {
		t.Parallel()
		storer := newFakeStorer(t, newFakeGCS(nil))

		_, err := storer.ReadOriginal(context.Background(), testInternalBucket, testOrganizerID, testSeriesImageID)

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}
