package pb

import (
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/liverty-music/backend/internal/entity"
)

// followPlanTierToProto maps a domain FollowPlanTier to its Protobuf enum value.
var followPlanTierToProto = map[entity.FollowPlanTier]entityv1.FollowPlanTier{
	entity.FollowPlanTierLiveHouse: entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_LIVE_HOUSE,
	entity.FollowPlanTierHall:      entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_HALL,
	entity.FollowPlanTierArena:     entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_ARENA,
}

// FollowPlanTierFromProto maps a Protobuf FollowPlanTier to its domain value.
// UNSPECIFIED and unknown values are absent; the request validation rejects
// them before a handler runs.
var FollowPlanTierFromProto = map[entityv1.FollowPlanTier]entity.FollowPlanTier{
	entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_LIVE_HOUSE: entity.FollowPlanTierLiveHouse,
	entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_HALL:       entity.FollowPlanTierHall,
	entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_ARENA:      entity.FollowPlanTierArena,
}

var followPlanStatusToProto = map[entity.FollowPlanStatus]entityv1.FollowPlanStatus{
	entity.FollowPlanStatusActive:        entityv1.FollowPlanStatus_FOLLOW_PLAN_STATUS_ACTIVE,
	entity.FollowPlanStatusPaymentFailed: entityv1.FollowPlanStatus_FOLLOW_PLAN_STATUS_PAYMENT_FAILED,
}

// FollowPlanStatusFromProto maps a Protobuf FollowPlanStatus to its domain
// value. UNSPECIFIED and unknown values are absent.
var FollowPlanStatusFromProto = map[entityv1.FollowPlanStatus]entity.FollowPlanStatus{
	entityv1.FollowPlanStatus_FOLLOW_PLAN_STATUS_ACTIVE:         entity.FollowPlanStatusActive,
	entityv1.FollowPlanStatus_FOLLOW_PLAN_STATUS_PAYMENT_FAILED: entity.FollowPlanStatusPaymentFailed,
}

// FromFollowPlan maps a domain FollowPlan to its Protobuf wire
// representation. The provider customer and subscription ids are never
// carried: the fan does not see them.
func FromFollowPlan(p *entity.FollowPlan) *entityv1.FollowPlan {
	if p == nil {
		return nil
	}
	out := &entityv1.FollowPlan{
		Tier:                 followPlanTierToProto[p.Tier],
		Status:               followPlanStatusToProto[p.Status],
		KeptArtistIds:        make([]*entityv1.ArtistId, len(p.KeptArtistIDs)),
		BillingPageAvailable: p.BillingPageAvailable(),
	}
	if p.NextTier != nil {
		out.NextTier = followPlanTierToProto[*p.NextTier]
	}
	if p.PeriodEndTime != nil {
		out.PeriodEndTime = timestamppb.New(*p.PeriodEndTime)
	}
	for i, id := range p.KeptArtistIDs {
		out.KeptArtistIds[i] = &entityv1.ArtistId{Value: id}
	}
	return out
}

// FromFollowPlanQuote converts the price of an upgrade.
func FromFollowPlanQuote(q *entity.FollowPlanQuote) *entityv1.FollowPlanQuote {
	return &entityv1.FollowPlanQuote{
		ChargeAmount:     q.ChargeAmount,
		NextChargeAmount: q.NextChargeAmount,
		NextChargeTime:   timestamppb.New(q.NextChargeTime),
		QuoteTime:        timestamppb.New(q.QuoteTime),
	}
}
