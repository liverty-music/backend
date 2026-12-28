package rpc

import (
	"context"
	"time"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	rpc "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/follow_plan/v1"
	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
)

// FollowPlanHandler implements the FollowPlanService Connect interface. Every
// call acts for the signed-in caller; the request validation interceptor
// rejects a missing or undefined tier, LIVE_HOUSE for Subscribe and more than
// 100 or invalid artist ids before a method runs.
type FollowPlanHandler struct {
	followPlanUC usecase.FollowPlanUseCase
	userUC       usecase.UserUseCase
	logger       *logging.Logger
}

// NewFollowPlanHandler creates the FollowPlanService handler.
func NewFollowPlanHandler(followPlanUC usecase.FollowPlanUseCase, userUC usecase.UserUseCase, logger *logging.Logger) *FollowPlanHandler {
	return &FollowPlanHandler{followPlanUC: followPlanUC, userUC: userUC, logger: logger}
}

// caller resolves the signed-in caller to their stored User.
func (h *FollowPlanHandler) caller(ctx context.Context) (*entity.User, error) {
	providerUserID, err := pb.GetExternalUserID(ctx)
	if err != nil {
		return nil, err
	}
	return h.userUC.ResolveCaller(ctx, providerUserID)
}

// Get returns the caller's FollowPlan.
func (h *FollowPlanHandler) Get(ctx context.Context, _ *rpc.GetRequest) (*rpc.GetResponse, error) {
	user, err := h.caller(ctx)
	if err != nil {
		return nil, err
	}
	plan, err := h.followPlanUC.Get(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	return &rpc.GetResponse{FollowPlan: pb.FromFollowPlan(plan)}, nil
}

// Subscribe starts paying for a paid tier and returns the payment
// confirmation secret.
func (h *FollowPlanHandler) Subscribe(ctx context.Context, req *rpc.SubscribeRequest) (*rpc.SubscribeResponse, error) {
	user, err := h.caller(ctx)
	if err != nil {
		return nil, err
	}
	secret, err := h.followPlanUC.Subscribe(ctx, user.ID, pb.FollowPlanTierFromProto[req.GetTier()])
	if err != nil {
		return nil, err
	}
	return &rpc.SubscribeResponse{PaymentConfirmationSecret: &entityv1.PaymentConfirmationSecret{Value: secret}}, nil
}

// PreviewTier quotes what moving the paying caller to a bigger tier charges.
func (h *FollowPlanHandler) PreviewTier(ctx context.Context, req *rpc.PreviewTierRequest) (*rpc.PreviewTierResponse, error) {
	user, err := h.caller(ctx)
	if err != nil {
		return nil, err
	}
	quote, err := h.followPlanUC.PreviewTier(ctx, user.ID, pb.FollowPlanTierFromProto[req.GetTier()])
	if err != nil {
		return nil, err
	}
	return &rpc.PreviewTierResponse{Quote: pb.FromFollowPlanQuote(quote)}, nil
}

// SetTier changes the paying caller's tier and returns the stored FollowPlan,
// with the payment secret of an upgrade the fan still has to pay.
func (h *FollowPlanHandler) SetTier(ctx context.Context, req *rpc.SetTierRequest) (*rpc.SetTierResponse, error) {
	user, err := h.caller(ctx)
	if err != nil {
		return nil, err
	}
	var quoteTime *time.Time
	if req.GetQuoteTime() != nil {
		t := req.GetQuoteTime().AsTime()
		quoteTime = &t
	}
	plan, secret, err := h.followPlanUC.SetTier(ctx, user.ID, pb.FollowPlanTierFromProto[req.GetTier()], quoteTime)
	if err != nil {
		return nil, err
	}
	resp := &rpc.SetTierResponse{FollowPlan: pb.FromFollowPlan(plan)}
	if secret != "" {
		resp.PaymentConfirmationSecret = &entityv1.PaymentConfirmationSecret{Value: secret}
	}
	return resp, nil
}

// SetKeptArtists stores the artists the caller keeps when the limit drops.
func (h *FollowPlanHandler) SetKeptArtists(ctx context.Context, req *rpc.SetKeptArtistsRequest) (*rpc.SetKeptArtistsResponse, error) {
	user, err := h.caller(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(req.GetArtistIds()))
	for i, id := range req.GetArtistIds() {
		ids[i] = id.GetValue()
	}
	if err := h.followPlanUC.SetKeptArtists(ctx, user.ID, ids); err != nil {
		return nil, err
	}
	return &rpc.SetKeptArtistsResponse{}, nil
}

// OpenBillingPage returns a link to the payment provider's billing page.
func (h *FollowPlanHandler) OpenBillingPage(ctx context.Context, _ *rpc.OpenBillingPageRequest) (*rpc.OpenBillingPageResponse, error) {
	user, err := h.caller(ctx)
	if err != nil {
		return nil, err
	}
	link, err := h.followPlanUC.OpenBillingPage(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	return &rpc.OpenBillingPageResponse{Url: &entityv1.Url{Value: link}}, nil
}
