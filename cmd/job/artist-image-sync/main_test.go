// Package main cannot be imported, so this test is in-package.
package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/di"
	"github.com/liverty-music/backend/internal/entity"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

func TestSyncImages_AskedToStop(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	logger, err := logging.New(logging.WithWriter(&logs), logging.WithFormat(logging.FormatJSON))
	require.NoError(t, err)
	ctx, stop := context.WithCancel(context.Background())
	images := ucmocks.NewMockArtistImageSyncUseCase(t)
	images.EXPECT().SyncArtistImage(mock.Anything, "a1", mock.Anything).
		RunAndReturn(func(ctx context.Context, _, _ string) error { stop(); return ctx.Err() }).Once()

	res := syncImages(ctx, &di.ImageSyncJobApp{ImageSyncUC: images, Logger: logger}, []*entity.Artist{{ID: "a1"}, {ID: "a2"}})

	assert.Equal(t, syncResult{}, res, "the artist the stop cut off is left to the next run")
	assert.Empty(t, logs.String())
}
