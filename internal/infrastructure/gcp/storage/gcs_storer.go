// Package storage provides a Google Cloud Storage implementation of the
// usecase.ImageStorer interface for persisting organizer-authored series images.
package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"cloud.google.com/go/storage"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
)

// OriginalObjectKey constructs the GCS object key in the originals (internal)
// bucket for the given organizer and series image id. The key is
// `{organizer_id}/{series_image_id}` — no cdn/ prefix because the originals bucket is
// not CDN-served.
func OriginalObjectKey(organizerID, seriesImageID string) string {
	return organizerID + "/" + seriesImageID
}

// VariantObjectKey constructs the GCS object key in the served (public) bucket
// for a specific variant of the given organizer series image. The key is
// `cdn/{organizer_id}/{series_image_id}/{variant}.webp`.
func VariantObjectKey(organizerID, seriesImageID, variant string) string {
	return "cdn/" + organizerID + "/" + seriesImageID + "/" + variant + ".webp"
}

// VariantObjectPrefix returns the key prefix covering all variants of a single
// image object in the served bucket: `cdn/{organizer_id}/{series_image_id}/`.
// Pass this to DeleteVariants to remove all variants in one sweep.
func VariantObjectPrefix(organizerID, seriesImageID string) string {
	return "cdn/" + organizerID + "/" + seriesImageID + "/"
}

// immutableCacheControl is set on every stored object. Object keys are
// version-addressed (the key embeds a per-upload series image id), so a given key
// never changes content and may be cached indefinitely; a replaced image is
// written under a new key. This makes served images CDN- and browser-cache
// friendly.
const immutableCacheControl = "public, max-age=31536000, immutable"

// GCSStorer stores image object in Google Cloud Storage using the default
// Application Default Credentials (Workload Identity in GKE).
type GCSStorer struct {
	client *storage.Client
	logger *logging.Logger
}

// NewGCSStorer creates a new GCSStorer. It establishes the GCS client using
// Application Default Credentials so the caller does not need to supply
// explicit credentials. The client is reused across all calls.
func NewGCSStorer(ctx context.Context, logger *logging.Logger) (*GCSStorer, error) {
	client, err := storage.NewClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("create gcs client: %w", err)
	}
	return &GCSStorer{client: client, logger: logger}, nil
}

// Close releases the GCS client resources.
func (s *GCSStorer) Close() error {
	return s.client.Close()
}

// unavailableOrInternal returns err as an apperr error: Unavailable when the
// storage could not be reached or answered that it cannot serve the request
// now (a network failure, a time limit, 429 or a 5xx status), Internal for any
// other failure.
func unavailableOrInternal(err error, msg string) error {
	var apiErr *googleapi.Error
	var netErr net.Error
	switch {
	case errors.As(err, &apiErr) && (apiErr.Code == 429 || apiErr.Code >= 500),
		errors.As(err, &netErr),
		errors.Is(err, context.DeadlineExceeded):
		return apperr.Wrap(err, codes.Unavailable, msg)
	default:
		return apperr.Wrap(err, codes.Internal, msg)
	}
}

// Put writes data to the given bucket under key with the supplied content type
// and cache-control header. A key that never changes content takes
// [immutableCacheControl]; one that is removed when its source goes takes a
// short lifetime. Objects are written under the cdn/ key prefix; the caller
// composes the served URL from the object key and CDN_BASE_URL.
func (s *GCSStorer) Put(ctx context.Context, bucket, key, contentType, cacheControl string, data []byte) error {
	wc := s.client.Bucket(bucket).Object(key).NewWriter(ctx)
	wc.ContentType = contentType
	wc.CacheControl = cacheControl

	if _, err := io.Copy(wc, bytes.NewReader(data)); err != nil {
		_ = wc.Close()
		return unavailableOrInternal(err, "write to gcs")
	}
	if err := wc.Close(); err != nil {
		return unavailableOrInternal(err, "close gcs writer")
	}
	return nil
}

// ReadObject downloads the object at key from bucket and returns its raw bytes.
// The series-image-consumer reads the uploaded original from the private originals
// bucket with this before transcoding. Satisfies the optional objectReader
// interface the consumer type-asserts on the ImageStorer (the base write/delete
// ImageStorer does not expose reads).
// A missing object fails with NotFound.
func (s *GCSStorer) ReadObject(ctx context.Context, bucket, key string) ([]byte, error) {
	rc, err := s.client.Bucket(bucket).Object(key).NewReader(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return nil, apperr.New(codes.NotFound, fmt.Sprintf("gcs object %s/%s does not exist", bucket, key))
	}
	if err != nil {
		return nil, apperr.New(codes.Internal, fmt.Sprintf("open gcs reader %s/%s: %v", bucket, key, err))
	}
	defer func() { _ = rc.Close() }()

	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, apperr.New(codes.Internal, fmt.Sprintf("read gcs object %s/%s: %v", bucket, key, err))
	}
	return data, nil
}

// Compile-time guard: the series-image-consumer type-asserts this optional read
// capability on the injected ImageStorer at runtime (readOriginal). Keep the
// signature in lock-step so a real GCSStorer always satisfies it — the base
// ImageStorer exposes only write/delete, so this cannot be caught there.
var _ interface {
	ReadObject(ctx context.Context, bucket, key string) ([]byte, error)
} = (*GCSStorer)(nil)

// Delete removes a single object by key. A missing object is treated as success
// so replace/cleanup paths are idempotent.
func (s *GCSStorer) Delete(ctx context.Context, bucket, key string) error {
	err := s.client.Bucket(bucket).Object(key).Delete(ctx)
	if err != nil && !errors.Is(err, storage.ErrObjectNotExist) {
		return apperr.New(codes.Internal, fmt.Sprintf("delete gcs object %q: %v", key, err))
	}
	return nil
}

// SignedPutURL returns a V4-signed GCS PUT URL for the given bucket and key.
// The URL is valid for ttl and enforces contentType and a content-length-range
// header condition ([0, maxBytes]) so the client cannot exceed the quota.
// Signing is keyless: the GCS client auto-detects the Workload Identity SA
// email via the GCE metadata service and signs using IAM credentials.Projects.
// ServiceAccounts.SignBlob, so no private key file is needed.
func (s *GCSStorer) SignedPutURL(ctx context.Context, bucket, key, contentType string, maxBytes int64, ttl time.Duration) (string, error) {
	url, err := s.client.Bucket(bucket).SignedURL(key, &storage.SignedURLOptions{
		Method:  "PUT",
		Expires: time.Now().Add(ttl),
		Scheme:  storage.SigningSchemeV4,
		// The client MUST supply both Content-Type and X-Goog-Content-Length-Range
		// headers on the PUT request exactly as specified here; GCS validates the
		// signed conditions and rejects requests that omit or alter them.
		ContentType: contentType,
		Headers: []string{
			fmt.Sprintf("x-goog-content-length-range:0,%d", maxBytes),
		},
	})
	if err != nil {
		return "", apperr.New(codes.Internal, fmt.Sprintf("sign put url for %q: %v", key, err))
	}
	return url, nil
}

// SignedPutURLForOriginal returns a V4-signed GCS PUT URL for uploading the
// ORIGINAL object of the given organizer/series image pair to bucket. It composes the
// originals-bucket key via OriginalObjectKey and delegates to SignedPutURL —
// see that method for the URL/condition semantics.
func (s *GCSStorer) SignedPutURLForOriginal(ctx context.Context, bucket, organizerID, seriesImageID, contentType string, maxBytes int64, ttl time.Duration) (string, error) {
	return s.SignedPutURL(ctx, bucket, OriginalObjectKey(organizerID, seriesImageID), contentType, maxBytes, ttl)
}

// ReadOriginal downloads the ORIGINAL object bytes for the given
// organizer/series image pair from bucket. It composes the originals-bucket key via
// OriginalObjectKey and delegates to ReadObject.
func (s *GCSStorer) ReadOriginal(ctx context.Context, bucket, organizerID, seriesImageID string) ([]byte, error) {
	return s.ReadObject(ctx, bucket, OriginalObjectKey(organizerID, seriesImageID))
}

// OriginalExists reports whether the ORIGINAL object for the given
// organizer/series image pair exists in bucket. It composes the
// originals-bucket key via OriginalObjectKey and reads only the object
// metadata; a missing object reports false.
func (s *GCSStorer) OriginalExists(ctx context.Context, bucket, organizerID, seriesImageID string) (bool, error) {
	key := OriginalObjectKey(organizerID, seriesImageID)
	_, err := s.client.Bucket(bucket).Object(key).Attrs(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return false, nil
	}
	if err != nil {
		return false, apperr.New(codes.Internal, fmt.Sprintf("read gcs object attrs %s/%s: %v", bucket, key, err))
	}
	return true, nil
}

// DeleteOriginal removes the ORIGINAL object for the given organizer/series image
// pair from bucket. It composes the originals-bucket key via OriginalObjectKey
// and delegates to Delete (idempotent: a missing object is not an error).
func (s *GCSStorer) DeleteOriginal(ctx context.Context, bucket, organizerID, seriesImageID string) error {
	return s.Delete(ctx, bucket, OriginalObjectKey(organizerID, seriesImageID))
}

// PutVariant writes a processed image variant (thumb or large) for the given
// organizer/series image pair to the served bucket. It composes the variant object
// key via VariantObjectKey and delegates to Put.
func (s *GCSStorer) PutVariant(ctx context.Context, bucket, organizerID, seriesImageID, variant, contentType string, data []byte) error {
	return s.Put(ctx, bucket, VariantObjectKey(organizerID, seriesImageID, variant), contentType, immutableCacheControl, data)
}

// DeleteVariants removes every variant object (thumb, large, ...) for the given
// organizer/series image pair from the served bucket. It composes the variant prefix
// via VariantObjectPrefix and delegates to DeletePrefix (idempotent).
func (s *GCSStorer) DeleteVariants(ctx context.Context, bucket, organizerID, seriesImageID string) error {
	return s.DeletePrefix(ctx, bucket, VariantObjectPrefix(organizerID, seriesImageID))
}

// DeletePrefix removes every object whose key begins with prefix from bucket.
// A missing prefix (no matching objects) is silently skipped. Used to reclaim
// all variant files of a replaced series image id in a single sweep.
func (s *GCSStorer) DeletePrefix(ctx context.Context, bucket, prefix string) error {
	if prefix == "" {
		return nil
	}
	it := s.client.Bucket(bucket).Objects(ctx, &storage.Query{Prefix: prefix})
	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return unavailableOrInternal(err, fmt.Sprintf("list gcs objects with prefix %q", prefix))
		}
		if delErr := s.client.Bucket(bucket).Object(attrs.Name).Delete(ctx); delErr != nil {
			if !errors.Is(delErr, storage.ErrObjectNotExist) {
				return unavailableOrInternal(delErr, fmt.Sprintf("delete gcs object %q", attrs.Name))
			}
		}
	}
	return nil
}
