package rdb_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/testutil/patientworkflows"
	"github.com/liverty-music/backend/internal/usecase"
)

// TestLotteryEntryConfirm_FanAndNoticeAtTheSameTime runs the fan's Confirm and
// the payment provider's notice at the same time, many times with a growing
// offset between them, against PostgreSQL and the workflow engine. The 3
// tickets of each card authorization fit the event's per-account limit of 4
// once, so a second decision would refuse the entry the first one made and
// release its card authorization.
func TestLotteryEntryConfirm_FanAndNoticeAtTheSameTime(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// @spec components/usecase/lottery-entry/confirm "Fan and notice at the same time"

	const fans, atOnce = 120, 4
	ctx := context.Background()
	logger, err := logging.New()
	require.NoError(t, err)
	f := seedStock(t, db, entity.TicketSaleMethodLottery, 100, 4)
	setSaleEndByDatabaseClock(t, db, f.SaleID, 10*time.Minute)

	type attempt struct {
		fan entity.UserID
		id  string
	}
	attempts := make([]attempt, fans)
	cards := entitymocks.NewMockCardAuthorizationRepository(t)
	for n := range attempts {
		a := attempt{entity.UserID(seedUser(t, db, uuid.NewV7().String()+"@example.test", uuid.NewV7().String())), newCardAuthorizationID(db)}
		attempts[n] = a
		cards.EXPECT().Get(mock.Anything, a.id).Return(&entity.CardAuthorization{
			ID: a.id, Amount: f.SeatType.AmountFor(3), CardBrand: "visa", Status: entity.CardAuthorizationStatusAuthorized,
			Purchase: entity.CardAuthorizationPurchase{
				Purpose: entity.CardAuthorizationPurposeLotteryEntry, UserID: a.fan, TicketSaleID: f.SaleID,
				TicketStockID: f.ID, EventID: f.EventID, TicketCount: 3,
			},
		}, nil)
	}
	var released atomic.Int32
	cards.EXPECT().Release(mock.Anything, mock.Anything).RunAndReturn(func(context.Context, string) error {
		released.Add(1)
		return nil
	}).Maybe()

	deps := lotteryEntryDeps(t, db, cards, time.Now, logger)
	rt, err := workflow.NewRuntime(ctx, storyPool(t, db), logger)
	require.NoError(t, err)
	t.Cleanup(func() { _ = rt.Close() })
	require.NoError(t, rt.RegisterQueue(usecase.CheckoutQueue, atOnce))
	workflow.Register(rt, usecase.WorkflowConfirmLotteryEntry, usecase.NewLotteryEntryUseCase(deps).RunConfirm)
	require.NoError(t, rt.Launch())
	client, err := workflow.NewClient(ctx, storyPool(t, db), logger)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	deps.Workflows = patientworkflows.New(client)
	uc := usecase.NewLotteryEntryUseCase(deps)

	entries := rdb.NewLotteryEntryRepository(db, testAnnouncer)
	slots := make(chan struct{}, atOnce)
	var all sync.WaitGroup
	for n, a := range attempts {
		all.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			var notice sync.WaitGroup
			notice.Go(func() {
				time.Sleep(time.Duration(n%40) * 500 * time.Microsecond)
				assert.NoError(t, uc.StartConfirm(ctx, a.id))
			})
			got, err := uc.Confirm(ctx, a.id, a.fan)
			notice.Wait()
			if !assert.NoError(t, err) {
				return
			}
			stored, err := entries.ListByTicketSaleAndUser(ctx, f.SaleID, a.fan)
			if !assert.NoError(t, err) || !assert.Len(t, stored, 1, "one entry is made") {
				return
			}
			assert.Equal(t, got.ID, stored[0].ID)
			assert.Equal(t, a.id, stored[0].Order.CardAuthorizationID)
			assert.Equal(t, entity.LotteryEntryStateEntered, stored[0].State)
			assert.Equal(t, entity.OrderStatusPending, stored[0].Order.Status)
		})
	}
	all.Wait()
	assert.Zero(t, released.Load(), "no card authorization an Order holds is released")
}
