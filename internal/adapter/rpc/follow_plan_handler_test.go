package rpc_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	follow_planv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/follow_plan/v1/follow_planv1connect"
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	follow_planv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/follow_plan/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	handler "github.com/liverty-music/backend/internal/adapter/rpc"
	"github.com/liverty-music/backend/internal/entity"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

func TestFollowPlanHandler(t *testing.T) {
	t.Parallel()

	newClient := func(t *testing.T, planUC *ucmocks.MockFollowPlanUseCase, userUC *ucmocks.MockUserUseCase) follow_planv1connect.FollowPlanServiceClient {
		t.Helper()
		logger, err := logging.New()
		require.NoError(t, err)
		h := handler.NewFollowPlanHandler(planUC, userUC, logger)
		srv := newFanBoundaryServer(t, func(s *connect.Server) {
			follow_planv1connect.RegisterFollowPlanServiceHandler(s, h)
		})
		return follow_planv1connect.NewFollowPlanServiceClient(connect.NewClient(connecthttp.NewTransport(srv.Client(), srv.URL)))
	}
	signedIn := func(userUC *ucmocks.MockUserUseCase) {
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(callerUser(), nil).Once()
	}
	periodEnd := time.Date(2027, 1, 7, 0, 0, 0, 0, time.UTC)
	customer, subscription := "cus_secret", "sub_secret"
	hall := &entity.FollowPlan{
		UserID: testCallerUserID, Tier: entity.FollowPlanTierHall, Status: entity.FollowPlanStatusActive,
		PeriodEndTime: &periodEnd, KeptArtistIDs: []string{},
		ProviderCustomerID: &customer, ProviderSubscriptionID: &subscription,
	}

	t.Run("signed-in fan reads the plan", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/rpc/follow-plan "Signed-in fan reads the plan"
		// @spec components/adapter/fan/api/rpc/follow-plan "Paying fan reads the plan"
		planUC, userUC := ucmocks.NewMockFollowPlanUseCase(t), ucmocks.NewMockUserUseCase(t)
		signedIn(userUC)
		planUC.EXPECT().Get(mock.Anything, testCallerUserID).Return(hall, nil).Once()

		resp, err := newClient(t, planUC, userUC).Get(withFanToken(&follow_planv1.GetRequest{}))

		require.NoError(t, err)
		plan := resp.GetFollowPlan()
		assert.Equal(t, entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_HALL, plan.GetTier())
		assert.Equal(t, entityv1.FollowPlanStatus_FOLLOW_PLAN_STATUS_ACTIVE, plan.GetStatus())
		assert.True(t, periodEnd.Equal(plan.GetPeriodEndTime().AsTime()))
		assert.True(t, plan.GetBillingPageAvailable())
		wire, err := protojson.Marshal(resp)
		require.NoError(t, err)
		assert.NotContains(t, string(wire), customer)
		assert.NotContains(t, string(wire), subscription)
	})

	t.Run("fan back on LiveHouse reads the plan", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/rpc/follow-plan "Fan back on LiveHouse reads the plan"
		planUC, userUC := ucmocks.NewMockFollowPlanUseCase(t), ucmocks.NewMockUserUseCase(t)
		signedIn(userUC)
		ended := entity.NewFollowPlan(testCallerUserID)
		ended.ProviderCustomerID = &customer
		planUC.EXPECT().Get(mock.Anything, testCallerUserID).Return(ended, nil).Once()

		resp, err := newClient(t, planUC, userUC).Get(withFanToken(&follow_planv1.GetRequest{}))

		require.NoError(t, err)
		assert.Equal(t, entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_LIVE_HOUSE, resp.GetFollowPlan().GetTier())
		assert.True(t, resp.GetFollowPlan().GetBillingPageAvailable())
		wire, err := protojson.Marshal(resp)
		require.NoError(t, err)
		assert.NotContains(t, string(wire), customer)
	})

	t.Run("guest", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/rpc/follow-plan "Guest"
		// The strict mocks fail the test if any usecase runs.
		client := newClient(t, ucmocks.NewMockFollowPlanUseCase(t), ucmocks.NewMockUserUseCase(t))
		ctx := context.Background()

		_, getErr := client.Get(ctx, &follow_planv1.GetRequest{})
		_, subErr := client.Subscribe(ctx, &follow_planv1.SubscribeRequest{Tier: entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_HALL})
		_, tierErr := client.SetTier(ctx, &follow_planv1.SetTierRequest{Tier: entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_ARENA})
		_, keptErr := client.SetKeptArtists(ctx, &follow_planv1.SetKeptArtistsRequest{})
		_, billErr := client.OpenBillingPage(ctx, &follow_planv1.OpenBillingPageRequest{})

		for _, err := range []error{getErr, subErr, tierErr, keptErr, billErr} {
			assert.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
		}
	})

	t.Run("caller has no account", func(t *testing.T) {
		t.Parallel()
		planUC, userUC := ucmocks.NewMockFollowPlanUseCase(t), ucmocks.NewMockUserUseCase(t)
		userUC.EXPECT().ResolveCaller(mock.Anything, testCallerExtID).Return(nil, apperr.ErrNotFound).Once()

		// The strict plan mock fails the test if the usecase runs. The error
		// mapping interceptor of the server, which turns NotFound into the
		// Connect code, is not part of this boundary server.
		_, err := newClient(t, planUC, userUC).Get(withFanToken(&follow_planv1.GetRequest{}))

		require.Error(t, err)
	})

	t.Run("subscribe to the free tier", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/rpc/follow-plan "Subscribe to the free tier"
		client := newClient(t, ucmocks.NewMockFollowPlanUseCase(t), ucmocks.NewMockUserUseCase(t))

		_, freeErr := client.Subscribe(withFanToken(&follow_planv1.SubscribeRequest{Tier: entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_LIVE_HOUSE}))
		_, noTierErr := client.Subscribe(withFanToken(&follow_planv1.SubscribeRequest{}))
		_, setNoTierErr := client.SetTier(withFanToken(&follow_planv1.SetTierRequest{}))
		_, setUndefinedErr := client.SetTier(withFanToken(&follow_planv1.SetTierRequest{Tier: entityv1.FollowPlanTier(9)}))

		_, previewFreeErr := client.PreviewTier(withFanToken(&follow_planv1.PreviewTierRequest{Tier: entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_LIVE_HOUSE}))
		_, previewNoTierErr := client.PreviewTier(withFanToken(&follow_planv1.PreviewTierRequest{}))

		for _, err := range []error{freeErr, noTierErr, setNoTierErr, setUndefinedErr, previewFreeErr, previewNoTierErr} {
			assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
		}
	})

	t.Run("too many picks", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/rpc/follow-plan "Too many picks"
		client := newClient(t, ucmocks.NewMockFollowPlanUseCase(t), ucmocks.NewMockUserUseCase(t))
		ids := make([]*entityv1.ArtistId, 101)
		for i := range ids {
			ids[i] = &entityv1.ArtistId{Value: fmt.Sprintf("0193b5c0-0000-7000-8000-%012d", i)}
		}

		_, tooManyErr := client.SetKeptArtists(withFanToken(&follow_planv1.SetKeptArtistsRequest{ArtistIds: ids}))
		_, badIDErr := client.SetKeptArtists(withFanToken(&follow_planv1.SetKeptArtistsRequest{
			ArtistIds: []*entityv1.ArtistId{{Value: "not-a-uuid"}},
		}))

		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(tooManyErr))
		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(badIDErr))
	})

	t.Run("subscribe returns only the payment secret", func(t *testing.T) {
		t.Parallel()
		planUC, userUC := ucmocks.NewMockFollowPlanUseCase(t), ucmocks.NewMockUserUseCase(t)
		signedIn(userUC)
		planUC.EXPECT().Subscribe(mock.Anything, testCallerUserID, entity.FollowPlanTierArena).Return("pi_secret_x", nil).Once()

		resp, err := newClient(t, planUC, userUC).Subscribe(withFanToken(&follow_planv1.SubscribeRequest{Tier: entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_ARENA}))

		require.NoError(t, err)
		assert.Equal(t, "pi_secret_x", resp.GetPaymentConfirmationSecret().GetValue())
	})

	t.Run("set tier returns the stored plan", func(t *testing.T) {
		t.Parallel()
		planUC, userUC := ucmocks.NewMockFollowPlanUseCase(t), ucmocks.NewMockUserUseCase(t)
		signedIn(userUC)
		next := entity.FollowPlanTierLiveHouse
		scheduled := *hall
		scheduled.NextTier = &next
		planUC.EXPECT().SetTier(mock.Anything, testCallerUserID, entity.FollowPlanTierLiveHouse, (*time.Time)(nil)).Return(&scheduled, "", nil).Once()

		resp, err := newClient(t, planUC, userUC).SetTier(withFanToken(&follow_planv1.SetTierRequest{Tier: entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_LIVE_HOUSE}))

		require.NoError(t, err)
		assert.Equal(t, entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_HALL, resp.GetFollowPlan().GetTier())
		assert.Equal(t, entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_LIVE_HOUSE, resp.GetFollowPlan().GetNextTier())
		assert.Nil(t, resp.GetPaymentConfirmationSecret())
	})

	t.Run("set tier returns the payment secret of an upgrade still to pay", func(t *testing.T) {
		t.Parallel()
		// @spec components/adapter/fan/api/rpc/follow-plan "Upgrade the fan still has to pay"
		planUC, userUC := ucmocks.NewMockFollowPlanUseCase(t), ucmocks.NewMockUserUseCase(t)
		signedIn(userUC)
		hall := &entity.FollowPlan{
			UserID: testCallerUserID, Tier: entity.FollowPlanTierHall, Status: entity.FollowPlanStatusActive,
			ProviderCustomerID: new("cus_1"), ProviderSubscriptionID: new("sub_1"),
		}
		planUC.EXPECT().SetTier(mock.Anything, testCallerUserID, entity.FollowPlanTierArena, (*time.Time)(nil)).Return(hall, "pi_secret_x", nil).Once()

		resp, err := newClient(t, planUC, userUC).SetTier(withFanToken(&follow_planv1.SetTierRequest{Tier: entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_ARENA}))

		require.NoError(t, err)
		assert.Equal(t, entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_HALL, resp.GetFollowPlan().GetTier())
		assert.Equal(t, "pi_secret_x", resp.GetPaymentConfirmationSecret().GetValue())
		body, err := protojson.Marshal(resp)
		require.NoError(t, err)
		assert.NotContains(t, string(body), "cus_1")
		assert.NotContains(t, string(body), "sub_1")
	})

	t.Run("preview tier returns the quote", func(t *testing.T) {
		t.Parallel()
		planUC, userUC := ucmocks.NewMockFollowPlanUseCase(t), ucmocks.NewMockUserUseCase(t)
		signedIn(userUC)
		quoteTime := time.Date(2026, 12, 22, 3, 4, 5, 0, time.UTC)
		nextChargeTime := time.Date(2027, 1, 7, 0, 0, 0, 0, time.UTC)
		planUC.EXPECT().PreviewTier(mock.Anything, testCallerUserID, entity.FollowPlanTierArena).
			Return(&entity.FollowPlanQuote{ChargeAmount: 200, NextChargeAmount: 700, NextChargeTime: nextChargeTime, QuoteTime: quoteTime}, nil).Once()

		resp, err := newClient(t, planUC, userUC).PreviewTier(withFanToken(&follow_planv1.PreviewTierRequest{Tier: entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_ARENA}))

		require.NoError(t, err)
		assert.Equal(t, int64(200), resp.GetQuote().GetChargeAmount())
		assert.Equal(t, int64(700), resp.GetQuote().GetNextChargeAmount())
		assert.Equal(t, nextChargeTime, resp.GetQuote().GetNextChargeTime().AsTime())
		assert.Equal(t, quoteTime, resp.GetQuote().GetQuoteTime().AsTime())
	})

	t.Run("set tier passes the quote time", func(t *testing.T) {
		t.Parallel()
		planUC, userUC := ucmocks.NewMockFollowPlanUseCase(t), ucmocks.NewMockUserUseCase(t)
		signedIn(userUC)
		quoteTime := time.Date(2026, 12, 22, 3, 4, 5, 0, time.UTC)
		planUC.EXPECT().SetTier(mock.Anything, testCallerUserID, entity.FollowPlanTierArena, &quoteTime).Return(hall, "", nil).Once()

		_, err := newClient(t, planUC, userUC).SetTier(withFanToken(&follow_planv1.SetTierRequest{
			Tier: entityv1.FollowPlanTier_FOLLOW_PLAN_TIER_ARENA, QuoteTime: timestamppb.New(quoteTime),
		}))

		require.NoError(t, err)
	})

	t.Run("set kept artists passes the ids", func(t *testing.T) {
		t.Parallel()
		planUC, userUC := ucmocks.NewMockFollowPlanUseCase(t), ucmocks.NewMockUserUseCase(t)
		signedIn(userUC)
		id := "0193b5c0-0000-7000-8000-000000000001"
		planUC.EXPECT().SetKeptArtists(mock.Anything, testCallerUserID, []string{id}).Return(nil).Once()

		_, err := newClient(t, planUC, userUC).SetKeptArtists(withFanToken(&follow_planv1.SetKeptArtistsRequest{
			ArtistIds: []*entityv1.ArtistId{{Value: id}},
		}))

		require.NoError(t, err)
	})

	t.Run("open billing page returns only the link", func(t *testing.T) {
		t.Parallel()
		planUC, userUC := ucmocks.NewMockFollowPlanUseCase(t), ucmocks.NewMockUserUseCase(t)
		signedIn(userUC)
		planUC.EXPECT().OpenBillingPage(mock.Anything, testCallerUserID).Return("https://billing.stripe.com/p/session/x", nil).Once()

		resp, err := newClient(t, planUC, userUC).OpenBillingPage(withFanToken(&follow_planv1.OpenBillingPageRequest{}))

		require.NoError(t, err)
		assert.Equal(t, "https://billing.stripe.com/p/session/x", resp.GetUrl().GetValue())
	})
}
