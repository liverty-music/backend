package usecase

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

// seriesImageUploadMaxBytes is the maximum accepted upload size for a series image
// (10 MiB). This value is returned to the client as max_bytes in
// CreateUploadUrlResponse and is enforced by the signed-URL condition
// x-goog-content-length-range:0,<max_bytes>.
const seriesImageUploadMaxBytes int64 = 10 * 1024 * 1024

// signedURLTTL is the lifetime of a signed PUT URL returned by
// CreateUploadURL. 15 minutes gives a reasonable upload window while
// limiting the exposure of a leaked URL.
const signedURLTTL = 15 * time.Minute

// storageInternalBucketEnv is the environment variable name for the GCS bucket
// that holds raw originals uploaded by organizers.
const storageInternalBucketEnv = "STORAGE_INTERNAL_BUCKET"

// allowedImageContentTypes is the set of accepted MIME types for organizer
// image upload. Only image/* types are allowed at MVP; SVG is explicitly
// excluded because it cannot be safely decoded by libvips without SVG-specific
// handling and is a common vector for XXE/SSRF attacks.
var allowedImageContentTypes = map[string]struct{}{
	"image/jpeg": {},
	"image/png":  {},
	"image/webp": {},
}

// storageInternalBucket returns the originals-bucket name from the environment.
func storageInternalBucket() string {
	return os.Getenv(storageInternalBucketEnv)
}

// CreateSeriesImageUploadURLInput carries the parameters for CreateUploadURL.
type CreateSeriesImageUploadURLInput struct {
	// ContentType is the MIME type declared by the client. Validated against
	// the allowed-types allowlist before the signed URL is issued.
	ContentType string
}

// CreateSeriesImageUploadURLOutput is the result of CreateUploadURL.
type CreateSeriesImageUploadURLOutput struct {
	// UploadURL is the V4-signed GCS PUT URL. The client must PUT the file to
	// this URL exactly as described: Content-Type and
	// x-goog-content-length-range headers must match what was signed.
	UploadURL string
	// SeriesImageID is the server-minted UUIDv7 identifier. The client passes it
	// back to SetCoverImage after the upload completes.
	SeriesImageID string
	// MaxBytes is the maximum upload size enforced by the signed URL condition.
	MaxBytes int64
}

// SeriesImageUseCase defines the organizer series image surface for the
// two-step direct-to-storage upload flow (CreateUploadURL → upload to
// GCS → SetCoverImage).
type SeriesImageUseCase interface {
	// CreateUploadURL validates the content type, mints a new series image id
	// (UUIDv7), and returns a V4-signed GCS PUT URL for the ORIGINALS bucket
	// together with the series image id and the maximum allowed bytes. The caller's
	// organizer id is the per-Organizer segment of the object key; no series is
	// referenced at this stage.
	//
	// # Possible errors
	//
	//  - InvalidArgument: if the content type is not accepted.
	//  - Internal: if STORAGE_INTERNAL_BUCKET is unset or signing fails.
	CreateUploadURL(ctx context.Context, callerOrgID string, in CreateSeriesImageUploadURLInput) (*CreateSeriesImageUploadURLOutput, error)
}

// seriesImageUseCase implements SeriesImageUseCase.
type seriesImageUseCase struct {
	imageStorer ImageStorer
	logger      *logging.Logger
}

// Compile-time interface check.
var _ SeriesImageUseCase = (*seriesImageUseCase)(nil)

// NewSeriesImageUseCase creates a new SeriesImageUseCase. imageStorer may be nil in local
// development; CreateUploadURL returns Internal in that case rather than
// panicking at boot.
func NewSeriesImageUseCase(imageStorer ImageStorer, logger *logging.Logger) SeriesImageUseCase {
	return &seriesImageUseCase{imageStorer: imageStorer, logger: logger}
}

// CreateUploadURL validates the content type, mints a UUIDv7 series image id,
// and returns a V4-signed PUT URL for the originals bucket.
func (uc *seriesImageUseCase) CreateUploadURL(ctx context.Context, callerOrgID string, in CreateSeriesImageUploadURLInput) (*CreateSeriesImageUploadURLOutput, error) {
	ct := strings.ToLower(strings.TrimSpace(in.ContentType))
	if _, ok := allowedImageContentTypes[ct]; !ok {
		return nil, apperr.New(codes.InvalidArgument,
			fmt.Sprintf("unsupported content type %q; accepted: image/jpeg, image/png, image/webp", in.ContentType),
		)
	}

	if uc.imageStorer == nil {
		return nil, apperr.New(codes.Internal, "image storage is not configured")
	}

	bucket := storageInternalBucket()
	if bucket == "" {
		return nil, apperr.New(codes.Internal, "STORAGE_INTERNAL_BUCKET is not set")
	}

	// Mint the series image id now so it is the unique key for both the signed URL
	// and the later SetCoverImage call. UUIDv7 provides monotone ordering and
	// an embedded creation timestamp.
	seriesImageID := entity.NewID()

	uploadURL, err := uc.imageStorer.SignedPutURLForOriginal(ctx, bucket, callerOrgID, seriesImageID, ct, seriesImageUploadMaxBytes, signedURLTTL)
	if err != nil {
		return nil, fmt.Errorf("sign put url: %w", err)
	}

	uc.logger.Info(ctx, "image upload URL issued",
		slog.String("organizer_id", callerOrgID),
		slog.String("series_image_id", seriesImageID),
		slog.String("content_type", ct),
	)

	return &CreateSeriesImageUploadURLOutput{
		UploadURL:     uploadURL,
		SeriesImageID: seriesImageID,
		MaxBytes:      seriesImageUploadMaxBytes,
	}, nil
}
