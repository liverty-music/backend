package pb

import (
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"

	"github.com/liverty-music/backend/internal/entity"
)

// SeriesImageVariantFromProto maps a variant to the entity; a value the entity
// does not name becomes the empty variant, which no renderer accepts.
func SeriesImageVariantFromProto(v entityv1.SeriesImageVariant) entity.SeriesImageVariant {
	switch v {
	case entityv1.SeriesImageVariant_SERIES_IMAGE_VARIANT_THUMB:
		return entity.SeriesImageVariantThumb
	case entityv1.SeriesImageVariant_SERIES_IMAGE_VARIANT_LARGE:
		return entity.SeriesImageVariantLarge
	default:
		return ""
	}
}
