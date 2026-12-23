// Package seriesimage calls the series image process, the only backend process
// that decodes an uploaded image.
package seriesimage

import (
	"context"

	backendseriesimagev1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/backend/series_image/v1/series_imagev1connect"
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	backendseriesimagev1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/backend/series_image/v1"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/backendrpc"
)

// variantMaxBytes is the greatest answer the client reads: the greatest file
// the schema allows for a variant, with room for the message around it.
const variantMaxBytes = 10<<20 + 64<<10

// Renderer makes the variants of a SeriesImage in the series image process.
type Renderer struct {
	client backendseriesimagev1connect.SeriesImageServiceClient
}

var _ entity.SeriesImageRenderer = (*Renderer)(nil)

// NewRenderer creates a Renderer for the series image process at baseURL.
func NewRenderer(baseURL string) *Renderer {
	return &Renderer{client: backendseriesimagev1connect.NewSeriesImageServiceClient(
		backendrpc.NewClient(baseURL, connecthttp.WithReadMaxBytes(variantMaxBytes)))}
}

// RenderVariant implements [entity.SeriesImageRenderer]. Besides the errors
// documented there, it fails with Unavailable when the process cannot be
// reached and with DeadlineExceeded when it does not answer before the deadline
// of ctx; the same call can then succeed later.
func (r *Renderer) RenderVariant(ctx context.Context, original []byte, variant entity.SeriesImageVariant) ([]byte, error) {
	res, err := r.client.RenderVariant(ctx, &backendseriesimagev1.RenderVariantRequest{
		Original: &entityv1.SeriesImageOriginal{Value: original},
		Variant:  variantToProto(variant),
	})
	if err != nil {
		return nil, backendrpc.ToAppErr(err, "the series image process did not make the variant "+string(variant))
	}
	return res.GetFile().GetValue(), nil
}

// variantToProto maps a variant to the schema; a value the entity
// does not name becomes UNSPECIFIED, which the called process refuses.
func variantToProto(v entity.SeriesImageVariant) entityv1.SeriesImageVariant {
	switch v {
	case entity.SeriesImageVariantThumb:
		return entityv1.SeriesImageVariant_SERIES_IMAGE_VARIANT_THUMB
	case entity.SeriesImageVariantLarge:
		return entityv1.SeriesImageVariant_SERIES_IMAGE_VARIANT_LARGE
	default:
		return entityv1.SeriesImageVariant_SERIES_IMAGE_VARIANT_UNSPECIFIED
	}
}
