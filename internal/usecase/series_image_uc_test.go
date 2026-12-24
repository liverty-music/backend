package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// testOriginalsBucket is the internal bucket SetCoverImage checks uploads in.
const testOriginalsBucket = "originals"

// testVariantsBucket is the bucket the variants are served from.
const testVariantsBucket = "served"

// seriesImageDeps wires up a SeriesImageUseCase with mocks for every dependency.
type seriesImageDeps struct {
	seriesRepo      *entitymocks.MockSeriesRepository
	seriesImageRepo *entitymocks.MockSeriesImageRepository
	storer          *ucmocks.MockImageStorer
	uc              usecase.SeriesImageUseCase
	series          usecase.SeriesUseCase
}

func newSeriesImageDeps(t *testing.T) *seriesImageDeps {
	t.Helper()
	logger := newTestLogger(t)
	d := &seriesImageDeps{
		seriesRepo:      entitymocks.NewMockSeriesRepository(t),
		seriesImageRepo: entitymocks.NewMockSeriesImageRepository(t),
		storer:          ucmocks.NewMockImageStorer(t),
	}
	d.uc = usecase.NewSeriesImageUseCase(d.storer, logger)
	d.series = usecase.NewSeriesUseCase(d.seriesRepo, d.seriesImageRepo, nil, nil, nil, nil,
		d.storer, usecase.StorageBuckets{Internal: testOriginalsBucket, Served: testVariantsBucket}, runsAnyLock(t), logger, time.Now)
	return d
}

// uploaded makes the storer report whether the caller orgID uploaded an
// original for seriesImageID.
func (d *seriesImageDeps) uploaded(orgID, seriesImageID string, exists bool) {
	d.storer.EXPECT().OriginalExists(mock.Anything, testOriginalsBucket, orgID, seriesImageID).Return(exists, nil).Once()
}

// --- CreateUploadURL / SetCoverImage tests ---

// TestSeriesImageUseCase_CreateUploadURL_IssuesSignedURL verifies that a valid
// content type triggers a signed PUT URL and returns the series image id + max bytes.
func TestSeriesImageUseCase_CreateUploadURL_IssuesSignedURL(t *testing.T) {
	// t.Setenv requires sequential execution.
	t.Setenv("STORAGE_INTERNAL_BUCKET", "originals-bucket")
	ctx := context.Background()
	d := newSeriesImageDeps(t)

	const orgID = "org-1"
	var signedFor string
	d.storer.EXPECT().SignedPutURLForOriginal(mock.Anything, "originals-bucket", orgID, mock.Anything, "image/jpeg", int64(10*1024*1024), mock.Anything).
		RunAndReturn(func(_ context.Context, _, _, seriesImageID, _ string, _ int64, _ time.Duration) (string, error) {
			signedFor = seriesImageID
			return "https://signed", nil
		}).Once()

	out, err := d.uc.CreateUploadURL(ctx, orgID, usecase.CreateSeriesImageUploadURLInput{ContentType: "image/jpeg"})
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out.UploadURL, "https://signed"))
	assert.NotEmpty(t, out.SeriesImageID)
	assert.Equal(t, out.SeriesImageID, signedFor, "the URL is signed for the returned series image id")
	assert.Equal(t, int64(10*1024*1024), out.MaxBytes)
}

// TestSeriesImageUseCase_CreateUploadURL_RejectsInvalidType verifies that a
// non-allowlisted content type returns InvalidArgument before any GCS call.
func TestSeriesImageUseCase_CreateUploadURL_RejectsInvalidType(t *testing.T) {
	ctx := context.Background()
	d := newSeriesImageDeps(t)

	_, err := d.uc.CreateUploadURL(ctx, "org-1", usecase.CreateSeriesImageUploadURLInput{ContentType: "image/svg+xml"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, apperr.ErrInvalidArgument), "expected InvalidArgument, got %v", err)
}

// TestSeriesImageUseCase_CreateUploadURL_MissingBucket verifies a clear Internal
// error when STORAGE_INTERNAL_BUCKET is unset.
func TestSeriesImageUseCase_CreateUploadURL_MissingBucket(t *testing.T) {
	// t.Setenv requires sequential execution.
	t.Setenv("STORAGE_INTERNAL_BUCKET", "")
	ctx := context.Background()
	d := newSeriesImageDeps(t)

	_, err := d.uc.CreateUploadURL(ctx, "org-1", usecase.CreateSeriesImageUploadURLInput{ContentType: "image/png"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, apperr.ErrInternal), "expected Internal, got %v", err)
}

func TestSeriesUseCase_SetCoverImage(t *testing.T) {
	t.Parallel()

	const (
		orgID         = "org-1"
		otherOrgID    = "org-2"
		seriesID      = "series-1"
		seriesImageID = "image-1"
	)
	ownSeries := &entity.Series{ID: seriesID, OrganizerID: new(orgID)}

	type args struct {
		seriesImageID string
	}
	tests := []struct {
		name    string
		args    args
		setup   func(d *seriesImageDeps)
		wantErr error
	}{
		{
			// @spec components/usecase/series/set-cover-image "Missing series image id"
			name:    "rejects an empty series image id",
			args:    args{seriesImageID: ""},
			setup:   func(*seriesImageDeps) {},
			wantErr: apperr.ErrInvalidArgument,
		},
		{
			// @spec components/usecase/series/set-cover-image "Another Organizer's series"
			name: "denies a series owned by another organizer and records nothing",
			args: args{seriesImageID: seriesImageID},
			setup: func(d *seriesImageDeps) {
				// The storer is not asked: ownership is checked first.
				d.seriesRepo.EXPECT().Get(mock.Anything, seriesID).
					Return(&entity.Series{ID: seriesID, OrganizerID: new(otherOrgID)}, nil)
			},
			wantErr: apperr.ErrPermissionDenied,
		},
		{
			// @spec components/usecase/series/set-cover-image "Cover replaced later"
			name: "records the upload with its processing request without switching the cover",
			args: args{seriesImageID: seriesImageID},
			setup: func(d *seriesImageDeps) {
				d.seriesRepo.EXPECT().Get(mock.Anything, seriesID).Return(ownSeries, nil)
				d.uploaded(orgID, seriesImageID, true)
				d.seriesImageRepo.EXPECT().Create(mock.Anything, mock.MatchedBy(func(m *entity.SeriesImage) bool {
					return m.ID == seriesImageID && m.OrganizerID == orgID
				}), seriesID).Return(nil)
				// ReplaceCover is not expected: the cover switches only in RunProcess.
			},
		},
		{
			// @spec components/usecase/series/set-cover-image "Another Organizer's series image id"
			name: "denies a series image recorded for another organizer and records nothing",
			args: args{seriesImageID: seriesImageID},
			setup: func(d *seriesImageDeps) {
				// The original was uploaded under the other Organizer, so none
				// exists under the caller's.
				d.seriesRepo.EXPECT().Get(mock.Anything, seriesID).Return(ownSeries, nil)
				d.uploaded(orgID, seriesImageID, false)
				d.seriesImageRepo.EXPECT().Get(mock.Anything, seriesImageID).
					Return(&entity.SeriesImage{ID: seriesImageID, OrganizerID: otherOrgID}, nil)
			},
			wantErr: apperr.ErrPermissionDenied,
		},
		{
			// @spec components/usecase/series/set-cover-image "Nothing uploaded"
			name: "fails when no original was uploaded and records nothing",
			args: args{seriesImageID: seriesImageID},
			setup: func(d *seriesImageDeps) {
				d.seriesRepo.EXPECT().Get(mock.Anything, seriesID).Return(ownSeries, nil)
				d.uploaded(orgID, seriesImageID, false)
				d.seriesImageRepo.EXPECT().Get(mock.Anything, seriesImageID).
					Return(nil, apperr.New(codes.NotFound, "series image not found"))
			},
			wantErr: apperr.ErrFailedPrecondition,
		},
		{
			// @spec components/usecase/series/set-cover-image "Repeated attach after processing"
			name: "succeeds without announcing once the original was processed",
			args: args{seriesImageID: seriesImageID},
			setup: func(d *seriesImageDeps) {
				d.seriesRepo.EXPECT().Get(mock.Anything, seriesID).Return(ownSeries, nil)
				d.uploaded(orgID, seriesImageID, false)
				d.seriesImageRepo.EXPECT().Get(mock.Anything, seriesImageID).
					Return(&entity.SeriesImage{ID: seriesImageID, OrganizerID: orgID}, nil)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := newSeriesImageDeps(t)
			tt.setup(d)

			err := d.series.SetCoverImage(context.Background(), orgID, seriesID, tt.args.seriesImageID)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}
			assert.NoError(t, err)
		})
	}
}

// @spec components/usecase/series/set-cover-image "Repeated attach"
func TestSeriesUseCase_SetCoverImage_RepeatedAttach(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newSeriesImageDeps(t)

	const (
		orgID         = "org-1"
		seriesID      = "series-1"
		seriesImageID = "image-dup"
	)
	d.seriesRepo.EXPECT().Get(mock.Anything, seriesID).Return(&entity.Series{ID: seriesID, OrganizerID: new(orgID)}, nil).Times(2)
	d.storer.EXPECT().OriginalExists(mock.Anything, testOriginalsBucket, orgID, seriesImageID).Return(true, nil).Times(2)
	// Both calls record the same id; SeriesImage.Create stores and requests
	// processing only the first time.
	d.seriesImageRepo.EXPECT().Create(mock.Anything, mock.MatchedBy(func(m *entity.SeriesImage) bool {
		return m.ID == seriesImageID
	}), seriesID).Return(nil).Times(2)

	require.NoError(t, d.series.SetCoverImage(ctx, orgID, seriesID, seriesImageID))
	require.NoError(t, d.series.SetCoverImage(ctx, orgID, seriesID, seriesImageID))
}

// @spec components/usecase/series/set-cover-image "Announcement fails"
func TestSeriesUseCase_SetCoverImage_AnnouncementFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newSeriesImageDeps(t)

	const (
		orgID         = "org-1"
		seriesID      = "series-1"
		seriesImageID = "image-1"
	)
	d.seriesRepo.EXPECT().Get(mock.Anything, seriesID).Return(&entity.Series{ID: seriesID, OrganizerID: new(orgID)}, nil).Times(2)
	d.storer.EXPECT().OriginalExists(mock.Anything, testOriginalsBucket, orgID, seriesImageID).Return(true, nil).Times(2)
	d.seriesImageRepo.EXPECT().Create(mock.Anything, mock.Anything, seriesID).
		Return(apperr.New(codes.Unavailable, "failed to record the processing request")).Once()
	d.seriesImageRepo.EXPECT().Create(mock.Anything, mock.Anything, seriesID).Return(nil).Once()

	err := d.series.SetCoverImage(ctx, orgID, seriesID, seriesImageID)
	assert.ErrorIs(t, err, apperr.ErrUnavailable)

	// The repeat after the failure records the image and its request.
	require.NoError(t, d.series.SetCoverImage(ctx, orgID, seriesID, seriesImageID))
}
