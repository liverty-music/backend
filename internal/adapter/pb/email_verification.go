package pb

import (
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/liverty-music/backend/internal/entity"
)

// FromEmailVerification maps an EmailVerification to its message, which
// carries neither its code nor its attempts.
func FromEmailVerification(v *entity.EmailVerification) *entityv1.EmailVerification {
	if v == nil {
		return nil
	}
	return &entityv1.EmailVerification{
		Email:      &entityv1.Email{Value: v.Email},
		CreateTime: timestamppb.New(v.CreateTime),
	}
}
