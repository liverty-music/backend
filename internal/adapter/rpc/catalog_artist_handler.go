package rpc

import (
	"context"

	catalogartistv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/catalog_artist/v1/catalog_artistv1connect"
	catalogartistv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/catalog_artist/v1"
	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/usecase"
)

// Compile-time assertion that CatalogArtistHandler satisfies the generated
// interface.
var _ catalogartistv1connect.CatalogArtistServiceHandler = (*CatalogArtistHandler)(nil)

// CatalogArtistHandler implements the fan CatalogArtistService Connect
// interface: the namesakes recorded for an Ambiguous Artist, among which a fan
// chooses whom to follow. It needs no sign-in, as the rest of discovery
// (auth.FanPublicProcedures), and requests are validated by the server's
// protovalidate interceptor before this runs.
type CatalogArtistHandler struct {
	catalogArtistUC usecase.CatalogArtistUseCase
}

// NewCatalogArtistHandler creates a new CatalogArtistHandler.
func NewCatalogArtistHandler(catalogArtistUC usecase.CatalogArtistUseCase) *CatalogArtistHandler {
	return &CatalogArtistHandler{catalogArtistUC: catalogArtistUC}
}

// ListByArtist returns the Artist's recorded namesakes in the usecase's order,
// each with its Japanese name and description. It reads no music catalog.
// Usecase errors (NotFound) are returned unchanged.
func (h *CatalogArtistHandler) ListByArtist(
	ctx context.Context,
	req *catalogartistv1.ListByArtistRequest,
) (*catalogartistv1.ListByArtistResponse, error) {
	namesakes, err := h.catalogArtistUC.ListByArtist(ctx, req.GetArtistId().GetValue())
	if err != nil {
		return nil, err
	}
	return &catalogartistv1.ListByArtistResponse{CatalogArtists: pb.FromCatalogArtists(namesakes)}, nil
}
