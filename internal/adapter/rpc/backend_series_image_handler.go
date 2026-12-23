package rpc

import (
	"context"

	backendseriesimagev1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/backend/series_image/v1/series_imagev1connect"
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	backendseriesimagev1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/backend/series_image/v1"

	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/usecase"
)

// Compile-time assertion that BackendSeriesImageHandler satisfies the generated interface.
var _ backendseriesimagev1connect.SeriesImageServiceHandler = (*BackendSeriesImageHandler)(nil)

// BackendSeriesImageHandler implements the SeriesImageService of the series
// image process, which the workflow worker calls. The request is validated by
// the server's protovalidate interceptor.
type BackendSeriesImageHandler struct {
	variants usecase.SeriesImageVariantUseCase
}

// NewBackendSeriesImageHandler creates a new BackendSeriesImageHandler.
func NewBackendSeriesImageHandler(variants usecase.SeriesImageVariantUseCase) *BackendSeriesImageHandler {
	return &BackendSeriesImageHandler{variants: variants}
}

// RenderVariant makes one variant of the original in the request.
func (h *BackendSeriesImageHandler) RenderVariant(ctx context.Context, req *backendseriesimagev1.RenderVariantRequest) (*backendseriesimagev1.RenderVariantResponse, error) {
	file, err := h.variants.Render(ctx, req.GetOriginal().GetValue(), pb.SeriesImageVariantFromProto(req.GetVariant()))
	if err != nil {
		return nil, err
	}
	return &backendseriesimagev1.RenderVariantResponse{
		File: &entityv1.SeriesImageVariantFile{Value: file},
	}, nil
}
