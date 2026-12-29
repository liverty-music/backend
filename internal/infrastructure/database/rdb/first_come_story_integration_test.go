package rdb_test

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/payment"
	"github.com/liverty-music/backend/internal/infrastructure/repository"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	stripe "github.com/stripe/stripe-go/v87"
	"uuid"
)

// The story tests of stories/buy-tickets-first-come run the fan's first-come
// purchase against a real local Postgres and the real Stripe test API: the
// Organizer stocks a SeatType for the event and creates a FirstCome sale
// naming it, the fan holds tickets with CheckoutUseCase.Start, authorizes
// their card with CheckoutUseCase.AuthorizeCard (card authentication stands
// in as a server-side confirmation with a non-3DS test card), and places the
// order with OrderUseCase.Place, which has the workflow worker run
// OrderUseCase.Issue for the Checkout; Order.Issue announces ORDER.paid,
// which the ticket journey and the confirmation email consume, and Stripe's
// payment_intent.succeeded changes nothing. A lapsed hold is ended by
// CheckoutUseCase.Expire and its card authorization released by
// OrderUseCase.ReleaseCardAuthorization, started from the Checkout's
// announcements. They build on the lottery story's wiring, so a presale and a
// general sale of one event share one stock.

// firstComeStory adds the first-come checkout and the resale listings to the
// lottery story's use cases, over the same repositories and clock. Its
// checkouts are charged through the real Stripe test API; a lottery presale
// of the story still runs on the lottery story's in-memory provider.
type firstComeStory struct {
	*lotteryStory

	key       string
	checkouts usecase.CheckoutUseCase
	resale    usecase.ResaleListingUseCase
	// issuance places a checkout's order, as the fan API does.
	issuance  usecase.OrderUseCase
	stockRepo *rdb.TicketStockRepository
}

// boughtOrders returns the fan's Paid and Refunded orders of the story's event.
func (s *firstComeStory) boughtOrders(fan entity.UserID) []*entity.Order {
	s.t.Helper()
	all, err := s.orderRepo.ListByEvent(s.ctx, s.eventID)
	require.NoError(s.t, err)
	var out []*entity.Order
	for _, o := range all {
		if o.UserID == fan {
			out = append(out, o)
		}
	}
	return out
}

// newFirstComeStory skips unless the Stripe test API is available, and seeds the Organizer's event as newLotteryStory does.
func newFirstComeStory(t *testing.T, db *rdb.Database) *firstComeStory {
	t.Helper()
	if os.Getenv("STRIPE_INTEGRATION_TEST") != "1" {
		t.Skip("opt-in: set STRIPE_INTEGRATION_TEST=1 and STRIPE_SECRET_KEY=sk_test_… to run")
	}
	key := os.Getenv("STRIPE_SECRET_KEY")
	if !strings.HasPrefix(key, "sk_test_") && !strings.HasPrefix(key, "rk_test_") {
		t.Skip("STRIPE_SECRET_KEY must be a test-mode key (sk_test_… or rk_test_…)")
	}
	s := &firstComeStory{lotteryStory: newLotteryStory(t, db), key: key, stockRepo: rdb.NewTicketStockRepository(db)}
	logger, err := logging.New()
	require.NoError(t, err)
	clock := usecase.Clock(func() time.Time { return s.now })
	eventState := rdb.NewEventPublishStateRepository(db)
	eventRepo := rdb.NewEventRepository(db)
	stripeCards := payment.NewStripeCardAuthorizationProvider(key, payment.CheckoutCardAuthorizationPolicy, logger)
	// The worker captures and releases the checkouts' card authorizations
	// through the Stripe test API.
	s.checkoutCards.other = stripeCards
	checkoutCards := rdb.NewCardAuthorizationRepository(db, stripeCards)
	s.issuance = usecase.NewOrderUseCase(usecase.OrderDeps{
		OrderRepo:                s.orderRepo,
		IdentityVerificationRepo: rdb.NewIdentityVerificationRepository(db),
		CheckoutRepo:             rdb.NewCheckoutRepository(db, testAnnouncer),
		TicketSaleRepo:           rdb.NewTicketSaleRepository(db, testAnnouncer),
		StockRepo:                s.stockRepo,
		EventState:               eventState,
		CardAuthorizations:       checkoutCards,
		Workflows:                s.client,
		Clock:                    clock,
		Logger:                   logger,
	})
	s.refundWorker = s.cancellationRefunds(nil)
	s.checkouts = usecase.NewCheckoutUseCase(usecase.CheckoutDeps{
		CheckoutRepo:             rdb.NewCheckoutRepository(db, testAnnouncer),
		SaleRepo:                 rdb.NewTicketSaleRepository(db, testAnnouncer),
		StockRepo:                s.stockRepo,
		EntryRepo:                rdb.NewLotteryEntryRepository(db, testAnnouncer),
		OrderRepo:                s.orderRepo,
		UserRepo:                 s.userRepo,
		IdentityVerificationRepo: rdb.NewIdentityVerificationRepository(db),
		EventState:               eventState,
		EventRepo:                eventRepo,
		CardAuthorizations:       checkoutCards,
		Clock:                    clock,
		Logger:                   logger,
	})
	s.resale = usecase.NewResaleListingUseCase(usecase.ResaleListingDeps{
		Listings:   rdb.NewResaleListingRepository(db, testAnnouncer),
		Tickets:    rdb.NewTicketRepository(db, testAnnouncer),
		Orders:     s.orderRepo,
		Stocks:     s.stockRepo,
		EventState: eventState,
		Events:     eventRepo,
		Clock:      clock,
		Logger:     logger,
	})
	return s
}

// cancellationRefunds is the OrderUseCase of an admin's refund, refunding at
// the Stripe test API: the admin API's when it is given workflows to start.
func (s *firstComeStory) cancellationRefunds(workflows usecase.Workflows) usecase.OrderUseCase {
	return usecase.NewOrderUseCase(usecase.OrderDeps{
		OrderRepo:         repository.NewOrderRepository(rdb.NewOrderRepository(s.db), payment.NewStripeOrderPayments(s.key, s.logger)),
		TicketRepo:        rdb.NewTicketRepository(s.db, testAnnouncer),
		EventRepo:         rdb.NewEventRepository(s.db),
		RefundRepo:        rdb.NewRefundRepository(s.db, testAnnouncer),
		DisputeRepo:       rdb.NewDisputeRepository(s.db, nil),
		SettlementRepo:    repository.NewSettlementRepository(rdb.NewSettlementRepository(s.db), payment.NewNoopSettlementPayouts(s.logger)),
		ResaleListingRepo: rdb.NewResaleListingRepository(s.db, testAnnouncer),
		Workflows:         workflows,
		Clock:             func() time.Time { return s.now },
		Logger:            s.logger,
	})
}

// paymentIntent reads a PaymentIntent from the Stripe test API.
func (s *firstComeStory) paymentIntent(cardAuthorizationID string) *stripe.PaymentIntent {
	s.t.Helper()
	pi, err := stripe.NewClient(s.key).V1PaymentIntents.Retrieve(s.ctx, providerCardAuthorizationID(s.t, s.db, cardAuthorizationID), nil)
	require.NoError(s.t, err)
	return pi
}

// createFirstCome has the Organizer create a FirstCome sale naming the event,
// open from start to end, and returns it.
func (s *firstComeStory) createFirstCome(name string, start, end time.Time) entity.TicketSaleID {
	s.t.Helper()
	sale, err := s.sales.Create(s.ctx, s.organizerID, usecase.CreateTicketSaleInput{
		TimeZone:  "Asia/Tokyo",
		SeriesID:  s.seriesID,
		Name:      name,
		Method:    entity.TicketSaleMethodFirstCome,
		SaleStart: start,
		SaleEnd:   end,
		EventIDs:  []string{s.eventID},
	})
	require.NoError(s.t, err)
	return sale.ID
}

// openFirstCome has the Organizer create a FirstCome sale opening at
// storyWindowStart for 7 days, and moves the clock an hour into it.
func (s *firstComeStory) openFirstCome() entity.TicketSaleID {
	s.t.Helper()
	sale := s.createFirstCome("一般発売", storyWindowStart, storyWindowStart.Add(7*24*time.Hour))
	s.setNow(storyWindowStart.Add(time.Hour))
	return sale
}

// hold starts the fan's checkout for count tickets of the stock.
func (s *firstComeStory) hold(stockID entity.TicketStockID, fan entity.UserID, count int, code *entity.ReferralCode) *entity.Checkout {
	s.t.Helper()
	checkout, err := s.checkouts.Start(s.ctx, fan, stockID, count, code)
	require.NoError(s.t, err)
	return checkout
}

// authorizeCheckout gives the fan's name and phone number, opens the card
// authorization of the checkout's Order, completes card authentication and
// returns the card authorization's id.
func (s *firstComeStory) authorizeCheckout(checkout *entity.Checkout, fan entity.UserID) string {
	s.t.Helper()
	secret, err := s.checkouts.AuthorizeCard(s.ctx, fan, checkout.ID, storyFanName, storyFanPhone)
	require.NoError(s.t, err)
	require.NotEmpty(s.t, secret)
	got, err := s.checkouts.Get(s.ctx, fan, checkout.ID)
	require.NoError(s.t, err)
	id := got.Order.CardAuthorizationID
	require.NotEmpty(s.t, id)
	confirmCardAuthorization(s.t, s.db, s.key, id, "pm_card_visa")
	return id
}

// place places the order of the authorized checkout, delivers Stripe's
// payment_intent.succeeded for its charge, and hands every ORDER.paid
// announcement to the ticket journey as its consumer does. It returns the
// Order and the ORDER.paid announcements made for it.
func (s *firstComeStory) place(checkout *entity.Checkout, fan entity.UserID, cardAuthorizationID string) (*entity.Order, []entity.OrderPaidData) {
	s.t.Helper()
	order, err := s.issuance.Place(s.ctx, checkout.ID, fan, s.now)
	require.NoError(s.t, err)
	require.NoError(s.t, s.webhooks.HandleEvent(s.ctx, usecase.StripeWebhookEvent{
		ProviderEventID:   "evt_" + uuid.NewV7().String(),
		Type:              usecase.StripeEventPaymentIntentSucceeded,
		ProviderPaymentID: cardAuthorizationID,
	}))
	var announced []entity.OrderPaidData
	for _, paid := range s.takePaid() {
		require.NoError(s.t, s.journeys.MarkPaid(s.ctx, paid))
		if paid.OrderID == string(order.ID) {
			announced = append(announced, paid)
		}
	}
	return order, announced
}

// buy runs the fan's whole first-come purchase of count tickets of the stock:
// hold, card authorization and placing the order.
func (s *firstComeStory) buy(stockID entity.TicketStockID, fan entity.UserID, count int, code *entity.ReferralCode) *entity.Order {
	s.t.Helper()
	checkout := s.hold(stockID, fan, count, code)
	order, _ := s.place(checkout, fan, s.authorizeCheckout(checkout, fan))
	return order
}

// stockAt returns the stock with its sold and held counts at the story's clock.
func (s *firstComeStory) stockAt(id entity.TicketStockID) *entity.TicketStock {
	s.t.Helper()
	stock, err := s.stockRepo.Get(s.ctx, id, s.now)
	require.NoError(s.t, err)
	return stock
}

// assertTicketsOf asserts the fan holds count Issued Tickets for the event,
// all of the stock.
func (s *firstComeStory) assertTicketsOf(fan entity.UserID, stockID entity.TicketStockID, count int) {
	s.t.Helper()
	tickets := s.eventTickets(fan)
	require.Len(s.t, tickets, count)
	for _, tk := range tickets {
		assert.Equal(s.t, entity.TicketStatusIssued, tk.Status)
		order, err := s.orderRepo.Get(s.ctx, tk.OrderID)
		require.NoError(s.t, err)
		assert.Equal(s.t, stockID, order.TicketStockID)
	}
}

func TestFirstComeStory_TwoTicketsBought(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// @spec stories/buy-tickets-first-come "Two tickets bought"
	// @spec stories/buy-tickets-first-come "Holding, authorizing and placing"
	s := newFirstComeStory(t, db)
	stock := s.stock("S席", 3000, 150)
	s.openFirstCome()

	fan := s.newFan()
	checkout := s.hold(stock.ID, fan, 2, nil)
	authorization := s.authorizeCheckout(checkout, fan)
	order, announced := s.place(checkout, fan, authorization)

	// -- charged 6000 yen --
	pi := s.paymentIntent(authorization)
	assert.Equal(t, stripe.PaymentIntentStatusSucceeded, pi.Status)
	assert.Equal(t, int64(6000), pi.AmountReceived, "6000 yen is charged")
	assert.Equal(t, entity.OrderStatusPaid, order.Status)
	assert.Equal(t, int64(6000), order.Amount)

	// -- 2 Issued Tickets of that SeatType for the event --
	s.assertTicketsOf(fan, stock.ID, 2)
	assert.Equal(t, stock.SeatTypeID, s.stockAt(stock.ID).SeatTypeID)

	// -- the ticket journey is Paid --
	journey, err := s.journeyRepo.Get(s.ctx, string(fan), s.eventID)
	require.NoError(t, err)
	assert.Equal(t, entity.TicketJourneyStatusPaid, journey.Status)

	// -- one confirmation email: the Order is announced as paid once, and the
	//    consumer sends the email at most once per Order --
	assert.Len(t, announced, 1, "the Order is announced as paid once")
}

// The refund an admin makes after the event is cancelled, through the workflow
// and the Stripe test API.
func TestFirstComeStory_CancelledAfterThePurchase(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// @spec components/usecase/order/refund "Concurrent refund"
	s := newFirstComeStory(t, db)
	stock := s.stock("S席", 3000, 150)
	s.openFirstCome()
	fan := s.newFan()
	order := s.buy(stock.ID, fan, 2, nil)
	require.NoError(t, s.series.Cancel(s.ctx, s.organizerID, s.seriesID, []string{s.eventID}))
	admin := s.cancellationRefunds(s.client)

	// The admin presses Refund twice at once.
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := admin.Refund(s.ctx, order.ID, usecase.RefundReasonCancellation)
			errs <- err
		}()
	}
	require.NoError(t, <-errs)
	require.NoError(t, <-errs)

	refunded, err := s.orderRepo.Get(s.ctx, order.ID)
	require.NoError(t, err)
	assert.Equal(t, entity.OrderStatusRefunded, refunded.Status)
	made := 0
	for refund, err := range stripe.NewClient(s.key).V1Refunds.List(s.ctx, &stripe.RefundListParams{
		PaymentIntent: stripe.String(order.Payment.ProviderPaymentID),
	}).All(s.ctx) {
		require.NoError(t, err)
		assert.Equal(t, int64(6000), refund.Amount)
		made++
	}
	assert.Equal(t, 1, made, "the fan is refunded once")
}

func TestFirstComeStory_LastTicketTwoFans(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// @spec stories/buy-tickets-first-come "Last ticket, two fans"
	s := newFirstComeStory(t, db)
	stock := s.stock("S席", 3000, 1)
	s.openFirstCome()

	fans := [2]entity.UserID{s.newFan(), s.newFan()}
	var (
		wg        sync.WaitGroup
		checkouts [2]*entity.Checkout
		errs      [2]error
	)
	for i := range fans {
		wg.Go(func() {
			checkouts[i], errs[i] = s.checkouts.Start(s.ctx, fans[i], stock.ID, 1, nil)
		})
	}
	wg.Wait()

	winner, loser := 0, 1
	if errs[0] != nil {
		winner, loser = 1, 0
	}
	require.NoError(t, errs[winner], "one fan holds the last ticket")
	assert.ErrorIs(t, errs[loser], apperr.ErrResourceExhausted, "the other is told it is sold out for now")

	// -- the fan holding it buys it --
	authorization := s.authorizeCheckout(checkouts[winner], fans[winner])
	s.place(checkouts[winner], fans[winner], authorization)
	s.assertTicketsOf(fans[winner], stock.ID, 1)
	assert.Equal(t, int64(3000), s.paymentIntent(authorization).AmountReceived)

	// -- the other fan is not charged: no Order, no Ticket, nothing held --
	assert.Empty(t, s.boughtOrders(fans[loser]), "the other fan has no Order to charge")
	assert.Empty(t, s.eventTickets(fans[loser]))
	_, err := s.checkouts.Start(s.ctx, fans[loser], stock.ID, 1, nil)
	assert.ErrorIs(t, err, apperr.ErrResourceExhausted, "the stock stays sold out")
}

func TestFirstComeStory_PresaleWinnersLeaveTheRest(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// @spec stories/buy-tickets-first-come "Presale winners leave the rest"
	s := newFirstComeStory(t, db)
	stock := s.stock("S席", 3000, 150)

	// -- a lottery presale of the event in which 120 tickets were won: Paid
	//    Orders of Won entries stand in for the drawn and issued wins --
	presaleEnd := storyWindowStart.Add(2 * 24 * time.Hour)
	presale := s.createLottery("先行抽選", storyWindowStart, presaleEnd)
	setStockSold(t, db, &stockFixture{ID: stock.ID, SaleID: presale, EventID: s.eventID,
		SeatType: &entity.SeatType{ID: stock.SeatTypeID, Price: 3000}, Quantity: 150}, 120)

	// -- the first-come general sale opens a day after the presale --
	generalStart := presaleEnd.Add(24 * time.Hour)
	s.createFirstCome("一般発売", generalStart, generalStart.Add(7*24*time.Hour))
	s.setNow(generalStart.Add(time.Hour))

	// 30 tickets are held by 8 fans within the per-account limit of 4 ...
	type held struct {
		fan      entity.UserID
		checkout *entity.Checkout
	}
	var holds []held
	for _, n := range []int{4, 4, 4, 4, 4, 4, 4, 2} {
		fan := s.newFan()
		holds = append(holds, held{fan: fan, checkout: s.hold(stock.ID, fan, n, nil)})
	}
	// ... and the 31st ticket is refused.
	_, err := s.checkouts.Start(s.ctx, s.newFan(), stock.ID, 1, nil)
	assert.ErrorIs(t, err, apperr.ErrResourceExhausted, "the general sale sells at most 30 tickets")

	// One holder buys: the stock never passes its quantity.
	first := holds[0]
	s.place(first.checkout, first.fan, s.authorizeCheckout(first.checkout, first.fan))
	got := s.stockAt(stock.ID)
	assert.Equal(t, 124, got.SoldCount)
	assert.Equal(t, 26, got.HeldCount)
	assert.Zero(t, got.Remaining())
	_, err = s.checkouts.Start(s.ctx, s.newFan(), stock.ID, 1, nil)
	assert.ErrorIs(t, err, apperr.ErrResourceExhausted)
}

func TestFirstComeStory_HoldRanOut(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// @spec stories/buy-tickets-first-come "Hold ran out"
	s := newFirstComeStory(t, db)
	stock := s.stock("S席", 3000, 150)
	s.openFirstCome()

	fan := s.newFan()
	checkout := s.hold(stock.ID, fan, 2, nil)
	authorization := s.authorizeCheckout(checkout, fan)

	// -- the fan places the order 1 minute after the hold expired --
	s.setNow(checkout.HoldExpireTime.Add(time.Minute))
	_, err := s.issuance.Place(s.ctx, checkout.ID, fan, s.now)
	assert.ErrorIs(t, err, apperr.ErrFailedPrecondition, "the purchase is refused")
	pi := s.paymentIntent(authorization)
	assert.Equal(t, stripe.PaymentIntentStatusRequiresCapture, pi.Status, "nothing is charged")
	assert.Zero(t, pi.AmountReceived)

	// -- the hold's expiry ends it and the card authorization is released --
	s.endLapsedHolds()
	pi = s.paymentIntent(authorization)
	assert.Equal(t, stripe.PaymentIntentStatusCanceled, pi.Status, "the card authorization is released")
	assert.Zero(t, pi.AmountReceived, "the fan is not charged")
	assert.Equal(t, entity.OrderStatusVoid, orderStatusOf(t, db, checkout.OrderID))
	assert.Empty(t, s.eventTickets(fan))
}

func TestFirstComeStory_DoubleTapEverywhere(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// @spec stories/buy-tickets-first-come "Double tap everywhere"
	// @spec components/usecase/order/issue "Placed checkout"
	s := newFirstComeStory(t, db)
	stock := s.stock("S席", 3000, 150)
	s.openFirstCome()

	// -- continue tapped twice: one hold --
	fan := s.newFan()
	first := s.hold(stock.ID, fan, 2, nil)
	second := s.hold(stock.ID, fan, 2, nil)
	assert.Equal(t, first.ID, second.ID, "the second tap resumes the hold")
	assert.Equal(t, 2, s.stockAt(stock.ID).HeldCount, "the tickets are held once")

	// The card step repeated (a reload) opens the same card authorization.
	authorization := s.authorizeCheckout(first, fan)
	_, err := s.checkouts.AuthorizeCard(s.ctx, fan, first.ID, storyFanName, storyFanPhone)
	require.NoError(t, err)
	got, err := s.checkouts.Get(s.ctx, fan, first.ID)
	require.NoError(t, err)
	assert.Equal(t, authorization, got.Order.CardAuthorizationID, "one card authorization")

	// -- place order tapped twice at once: one charge, one Order --
	var (
		wg     sync.WaitGroup
		orders [2]*entity.Order
		errs   [2]error
	)
	for i := range orders {
		wg.Go(func() {
			orders[i], errs[i] = s.issuance.Place(s.ctx, first.ID, fan, s.now)
		})
	}
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	assert.Equal(t, orders[0].ID, orders[1].ID, "both taps return the same Order")
	_, announced := s.place(first, fan, authorization) // the webhook, and a third tap
	assert.Len(t, announced, 1, "the Order is announced as paid once")

	pi := s.paymentIntent(authorization)
	assert.Equal(t, int64(6000), pi.AmountReceived, "charged once")
	all := s.boughtOrders(fan)
	require.Len(t, all, 1, "one Order")
	assert.Equal(t, entity.OrderStatusPaid, all[0].Status)
	s.assertTicketsOf(fan, stock.ID, 2)
}

func TestFirstComeStory_FanClosesTheTab(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// @spec stories/buy-tickets-first-come "Fan closes the tab"
	// @spec components/usecase/checkout/expire "Fan walked away"
	// @spec components/usecase/order/release-card-authorization "Hold expired"
	s := newFirstComeStory(t, db)
	stock := s.stock("S席", 3000, 150)
	s.openFirstCome()

	// -- 18:00: the fan holds 2 tickets, authorizes their card and leaves --
	s.setNow(storyWindowStart.Add(9 * time.Hour)) // the story's 18:00
	fan := s.newFan()
	checkout := s.hold(stock.ID, fan, 2, nil)
	authorization := s.authorizeCheckout(checkout, fan)
	assert.Equal(t, 148, s.stockAt(stock.ID).Remaining())
	holdTime := s.now

	// -- at 18:15 the hold's expiry ends it: the 2 tickets are on sale again
	//    and the card authorization is released --
	s.setNow(holdTime.Add(16 * time.Minute))
	s.endLapsedHolds()
	assert.Equal(t, 150, s.stockAt(stock.ID).Remaining(), "the tickets are on sale again")
	expired, err := s.checkouts.Get(s.ctx, fan, checkout.ID)
	require.NoError(t, err)
	assert.Equal(t, entity.CheckoutStatusExpired, expired.Status)
	assert.Equal(t, entity.OrderStatusVoid, orderStatusOf(t, db, checkout.OrderID))
	pi := s.paymentIntent(authorization)
	assert.Equal(t, stripe.PaymentIntentStatusCanceled, pi.Status, "the card authorization is released")
	assert.Zero(t, pi.AmountReceived)
}

func TestFirstComeStory_CountChangedAfterAuthorizing(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// @spec components/usecase/order/release-card-authorization "Count changed after authorizing"
	s := newFirstComeStory(t, db)
	stock := s.stock("S席", 3000, 150)
	s.openFirstCome()

	// -- the fan authorizes their card for 2 tickets, then starts again for 3 --
	fan := s.newFan()
	two := s.hold(stock.ID, fan, 2, nil)
	authorization := s.authorizeCheckout(two, fan)
	three := s.hold(stock.ID, fan, 3, nil)
	require.NotEqual(t, two.ID, three.ID)

	// -- the 2-ticket Checkout's card authorization is released --
	s.releaseEndedCheckouts()
	pi := s.paymentIntent(authorization)
	assert.Equal(t, stripe.PaymentIntentStatusCanceled, pi.Status, "the card authorization is released")
	assert.Zero(t, pi.AmountReceived)
	assert.Equal(t, entity.OrderStatusVoid, orderStatusOf(t, db, two.OrderID))
	got, err := s.checkouts.Get(s.ctx, fan, three.ID)
	require.NoError(t, err)
	assert.Equal(t, entity.CheckoutStatusHeld, got.Status, "the new hold lasts")
}

// TestFirstComeStory_PresaleWinnerTopsUpInTheGeneralSale checks the
// first-come side of "A presale and a general sale share the per-account
// limit" (stories/win-tickets-in-a-lottery): a fan who won 2 S席 tickets in
// the lottery presale buys 2 more S席 tickets first come in the general sale,
// up to the event's limit of 4, and a fifth is refused.
func TestFirstComeStory_PresaleWinnerTopsUpInTheGeneralSale(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	s := newFirstComeStory(t, db)
	stock := s.stock("S席", 3000, 150)
	fan := s.newFan()
	presaleEnd := s.winPresale(stock, fan, 2)

	generalStart := presaleEnd.Add(24 * time.Hour)
	s.createFirstCome("一般発売", generalStart, generalStart.Add(7*24*time.Hour))
	s.setNow(generalStart.Add(time.Hour))

	// -- 3 more would pass the limit of 4 --
	_, err := s.checkouts.Start(s.ctx, fan, stock.ID, 3, nil)
	assert.ErrorIs(t, err, apperr.ErrFailedPrecondition, "the hold over the limit is refused")

	// -- 2 more are bought --
	order := s.buy(stock.ID, fan, 2, nil)
	assert.Equal(t, entity.OrderStatusPaid, order.Status)
	assert.Equal(t, int64(6000), order.Amount)
	s.assertTicketsOf(fan, stock.ID, 4)

	// -- at the limit nothing more is held --
	_, err = s.checkouts.Start(s.ctx, fan, stock.ID, 1, nil)
	assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	assert.Equal(t, 4, s.stockAt(stock.ID).SoldCount, "the presale win and the purchase are sold")
}

// TestFirstComeStory_SecondSeatTypeRefused checks the first-come side of "One
// seat type per account and event" (stories/win-tickets-in-a-lottery): a fan
// who bought S席 first come cannot hold A席 of the same event, while another
// fan can.
func TestFirstComeStory_SecondSeatTypeRefused(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	s := newFirstComeStory(t, db)
	sSeat := s.stock("S席", 5000, 150)
	aSeat := s.stock("A席", 3000, 150)
	s.openFirstCome()

	fan := s.newFan()
	s.buy(sSeat.ID, fan, 2, nil)

	_, err := s.checkouts.Start(s.ctx, fan, aSeat.ID, 1, nil)
	assert.ErrorIs(t, err, apperr.ErrFailedPrecondition, "the hold of A席 is refused")
	assert.Zero(t, s.stockAt(aSeat.ID).HeldCount, "nothing of A席 is held")
	s.assertTicketsOf(fan, sSeat.ID, 2)

	// More of the same seat type is still allowed.
	s.hold(sSeat.ID, fan, 2, nil)
	// Another fan picks A席.
	s.hold(aSeat.ID, s.newFan(), 1, nil)
}
