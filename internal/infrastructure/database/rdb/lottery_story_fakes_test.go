package rdb_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/jackc/pgx/v5"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
)

// fakeCards is an in-memory payment provider for the lottery stories: card
// authorizations are opened Pending, the fan's card authentication makes
// them Authorized, and each is captured or released at most once, as a
// PaymentIntent is. It counts the charges of each card authorization.
type fakeCards struct {
	// db is the database of the test.
	db      *rdb.Database
	mu      sync.Mutex
	byID    map[string]*entity.CardAuthorization
	charges map[string]int
	closed  map[string]bool
	// afterCharge, when set, runs after a capture charged the card and before
	// Capture returns, so a story can stop the worker there.
	afterCharge func(ctx context.Context, id string) error
}

var _ rdb.CardAuthorizationProvider = (*fakeCards)(nil)

// fakeProviderPrefix starts the payment provider's ID of a fake card
// authorization: "pi_fake_" followed by its platform id.
const fakeProviderPrefix = "pi_fake_"

// fakeExpireTime is when a fake card authorization the fan authenticated can
// no longer be charged.
var fakeExpireTime = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

// fakeKey returns the key of a fake card authorization from its payment
// provider's ID, or from its platform id through its card_authorizations
// record.
func fakeKey(db *rdb.Database, id string) string {
	if !strings.HasPrefix(id, fakeProviderPrefix) {
		var providerID string
		if err := db.Pool.QueryRow(context.Background(),
			`SELECT provider_card_authorization_id FROM card_authorizations WHERE id::text = $1`, id).Scan(&providerID); err == nil {
			id = providerID
		}
	}
	return strings.TrimPrefix(id, fakeProviderPrefix)
}

func newFakeCards(db *rdb.Database) *fakeCards {
	return &fakeCards{db: db, byID: map[string]*entity.CardAuthorization{}, charges: map[string]int{}, closed: map[string]bool{}}
}

// Create opens a Pending card authorization for the purchase.
func (c *fakeCards) Create(_ context.Context, purchase entity.CardAuthorizationPurchase, amountJPY int64) (*entity.CardAuthorization, error) {
	if amountJPY <= 0 {
		return nil, apperr.New(codes.InvalidArgument, "amount must be positive")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	a := &entity.CardAuthorization{
		ProviderID: fakeProviderPrefix + entity.NewID(), Amount: amountJPY, Status: entity.CardAuthorizationStatusPending, Purchase: purchase,
	}
	c.byID[fakeKey(c.db, a.ProviderID)] = a
	copied := *a
	copied.Secret = a.ProviderID + "_secret"
	return &copied, nil
}

// authenticate completes the fan's card authentication with a Visa card.
func (c *fakeCards) authenticate(t *testing.T, id string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.byID[fakeKey(c.db, id)]
	require.True(t, ok, "card authorization %s", id)
	require.Equal(t, entity.CardAuthorizationStatusPending, a.Status)
	a.Status, a.CardBrand = entity.CardAuthorizationStatusAuthorized, "visa"
	expire := fakeExpireTime
	a.ExpireTime = &expire
}

// closeCard closes the card behind the card authorization: it can no longer
// be charged.
func (c *fakeCards) closeCard(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed[fakeKey(c.db, id)] = true
}

// Get returns the card authorization.
func (c *fakeCards) Get(_ context.Context, id string) (*entity.CardAuthorization, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.byID[fakeKey(c.db, id)]
	if !ok {
		return nil, apperr.New(codes.NotFound, "no card authorization has the id")
	}
	copied := *a
	return &copied, nil
}

// Capture charges an Authorized card authorization once.
func (c *fakeCards) Capture(ctx context.Context, id string) error {
	c.mu.Lock()
	a, ok := c.byID[fakeKey(c.db, id)]
	switch {
	case !ok:
		c.mu.Unlock()
		return apperr.New(codes.NotFound, "no card authorization has the id")
	case a.Status == entity.CardAuthorizationStatusCaptured:
		c.mu.Unlock()
		return nil
	case a.Status != entity.CardAuthorizationStatusAuthorized || c.closed[fakeKey(c.db, id)]:
		c.mu.Unlock()
		return apperr.New(codes.FailedPrecondition, "the card authorization can no longer be charged")
	}
	a.Status = entity.CardAuthorizationStatusCaptured
	a.CapturedPayment = &entity.CapturedPayment{
		Provider: entity.PaymentProviderStripe, ProviderPaymentID: a.ProviderID, AmountJPY: a.Amount, Currency: "JPY",
		CardBrand: string(a.CardBrand), CardLast4: "4242",
	}
	c.charges[fakeKey(c.db, id)]++
	hook := c.afterCharge
	c.mu.Unlock()
	if hook != nil {
		return hook(ctx, id)
	}
	return nil
}

// Release gives back a Pending or Authorized card authorization.
func (c *fakeCards) Release(_ context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.byID[fakeKey(c.db, id)]
	switch {
	case !ok:
		return apperr.New(codes.NotFound, "no card authorization has the id")
	case a.Status == entity.CardAuthorizationStatusCaptured:
		return apperr.New(codes.FailedPrecondition, "the card authorization was captured")
	}
	a.Status = entity.CardAuthorizationStatusReleased
	return nil
}

// status returns the card authorization's status.
func (c *fakeCards) status(id string) entity.CardAuthorizationStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.byID[fakeKey(c.db, id)].Status
}

// charged returns how many times the card authorization was charged.
func (c *fakeCards) charged(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.charges[fakeKey(c.db, id)]
}

// sentEmail is one email a storyMailer sent.
type sentEmail struct {
	emailID, to, subject, body string
}

// storyMailer sends the stories' emails into memory. Like the Postmark
// senders it only sends, carrying the Email id; like Postmark's search it
// finds a message by that id.
type storyMailer struct {
	mu   sync.Mutex
	sent []sentEmail
}

var (
	_ entity.OrderMailer                  = (*storyMailer)(nil)
	_ entity.ResaleListingSoldEmailSender = (*storyMailer)(nil)
	_ entity.ResaleEntryEndedEmailSender  = (*storyMailer)(nil)
	_ entity.LotteryLossEmailSender       = (*storyMailer)(nil)
	_ entity.EmailFinder                  = (*storyMailer)(nil)
)

func (m *storyMailer) SendConfirmationEmail(_ context.Context, emailID string, _ entity.OrderID, to string, msg entity.OrderConfirmationEmail) (string, error) {
	return m.record(emailID, to, msg.Subject, msg.TextBody), nil
}

func (m *storyMailer) SendCancellationEmail(_ context.Context, emailID string, _ entity.OrderID, to string, msg entity.OrderEmail) (string, error) {
	return m.record(emailID, to, msg.Subject, msg.TextBody), nil
}

func (m *storyMailer) SendRefundEmail(_ context.Context, emailID string, _ entity.OrderID, to string, msg entity.OrderEmail) (string, error) {
	return m.record(emailID, to, msg.Subject, msg.TextBody), nil
}

func (m *storyMailer) SendLossEmail(_ context.Context, emailID string, _ entity.LotteryEntryID, to string, msg entity.LotteryLossEmail) (string, error) {
	return m.record(emailID, to, msg.Subject, msg.TextBody), nil
}

func (m *storyMailer) SendSoldEmail(_ context.Context, emailID string, _ entity.ResaleListingID, to string, msg entity.ResaleListingSoldEmail) (string, error) {
	return m.record(emailID, to, msg.Subject, msg.TextBody), nil
}

func (m *storyMailer) SendEndedEmail(_ context.Context, emailID string, _ entity.ResaleEntryID, to string, msg entity.ResaleEntryEndedEmail) (string, error) {
	return m.record(emailID, to, msg.Subject, msg.TextBody), nil
}

func (m *storyMailer) record(emailID, to, subject, body string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, sentEmail{emailID: emailID, to: to, subject: subject, body: body})
	return "msg-" + emailID
}

// Find implements [entity.EmailFinder] over the emails sent so far.
func (m *storyMailer) Find(_ context.Context, emailID string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.sent {
		if e.emailID == emailID {
			return "msg-" + emailID, true, nil
		}
	}
	return "", false, nil
}

// to returns the emails sent to the address.
func (m *storyMailer) to(address string) []sentEmail {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sentEmail
	for _, e := range m.sent {
		if e.to == address {
			out = append(out, e)
		}
	}
	return out
}

// pushStarts is the workflow engine of the stories that run the notification
// workflows in the test's goroutine: it runs each send-* workflow once per id,
// as the runtime does, and records every other start (the stories' push
// notifications; the fans register no browser).
type pushStarts struct {
	mu  sync.Mutex
	ids map[string]bool
	// notifications runs the send-* workflows.
	notifications usecase.NotificationUseCase
}

var _ usecase.Workflows = (*pushStarts)(nil)

func (p *pushStarts) Start(ctx context.Context, workflow, id string, input any, _ ...usecase.StartOption) error {
	p.mu.Lock()
	seen := p.ids[id]
	if p.ids == nil {
		p.ids = map[string]bool{}
	}
	p.ids[id] = true
	p.mu.Unlock()
	if seen {
		return nil
	}
	flow := &storyFlow{starts: p}
	switch workflow {
	case usecase.WorkflowSendOrderConfirmation:
		_, err := p.notifications.RunSendOrderConfirmation(ctx, flow, input.(usecase.OrderConfirmationRequest))
		return err
	case usecase.WorkflowSendLotteryLoss:
		_, err := p.notifications.RunSendLotteryLoss(ctx, flow, input.(usecase.LotteryLossRequest))
		return err
	case usecase.WorkflowSendResaleEntryEnded:
		_, err := p.notifications.RunSendResaleEntryEnded(ctx, flow, input.(usecase.ResaleEntryEndedRequest))
		return err
	case usecase.WorkflowSendResaleSold:
		_, err := p.notifications.RunSendResaleSold(ctx, flow, input.(usecase.ResaleSoldRequest))
		return err
	}
	return nil
}

// storyFlow runs a workflow's steps at once, in the test's goroutine, and
// hands the workflows it starts to the stories' engine.
type storyFlow struct {
	starts *pushStarts
}

var _ usecase.Flow = (*storyFlow)(nil)

func (f *storyFlow) Step(ctx context.Context, _ string, fn func(context.Context) ([]byte, error), _ ...usecase.StepOption) ([]byte, error) {
	return fn(ctx)
}

func (f *storyFlow) Transaction(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	return f.Step(ctx, name, fn, opts...)
}

func (f *storyFlow) Start(ctx context.Context, workflow, id string, input any, opts ...usecase.StartOption) error {
	return f.starts.Start(ctx, workflow, id, input, opts...)
}

func (f *storyFlow) Recv(context.Context, string, time.Duration) ([]byte, bool, error) {
	return nil, false, nil
}

func (f *storyFlow) Patched(context.Context, string) (bool, error) { return true, nil }

func (f *storyFlow) DeprecatePatch(context.Context, string) error { return nil }

func (f *storyFlow) Resumed() bool { return false }

func (p *pushStarts) Send(context.Context, string, string, any) error { return nil }

func (p *pushStarts) Await(context.Context, string, time.Duration, any) error { return nil }

func (p *pushStarts) Cancel(context.Context, string) (bool, error) { return false, nil }

// announcedMessages returns the announcements of the subjects recorded after
// mark, in the order they were recorded, as the messages a durable consumer
// of those subjects receives: the protobuf payload with the CloudEvents
// metadata.
func announcedMessages(t *testing.T, db *rdb.Database, mark int64, subjects ...string) []*message.Message {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(),
		`SELECT payload FROM watermill_events_outbox WHERE "offset" > $1 AND payload->>'destination_topic' = ANY($2) ORDER BY "offset"`,
		mark, subjects)
	require.NoError(t, err)
	raws, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	require.NoError(t, err)
	out := make([]*message.Message, 0, len(raws))
	for _, raw := range raws {
		var a recordedAnnouncement
		require.NoError(t, json.Unmarshal(raw, &a))
		msg := message.NewMessage(a.ID, a.Payload)
		for k, v := range a.Metadata {
			msg.Metadata.Set(k, v)
		}
		out = append(out, msg)
	}
	return out
}

// routedCards captures, releases and reads a card authorization with the
// in-memory provider when it opened it, and with other otherwise: the worker
// of a first-come story charges both a presale's and a checkout's Orders.
type routedCards struct {
	fake  *fakeCards
	other rdb.CardAuthorizationProvider

	// mu guards afterCapture.
	mu sync.Mutex
	// afterCapture, when set, runs after a capture succeeds, as what happens
	// between the charge and the issue of an Order.
	afterCapture func(ctx context.Context)
}

// onCapture sets what runs after the next captures; nil runs nothing.
func (r *routedCards) onCapture(fn func(ctx context.Context)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.afterCapture = fn
}

var _ rdb.CardAuthorizationProvider = (*routedCards)(nil)

// pick returns the provider that holds the card authorization with the
// payment provider's ID.
func (r *routedCards) pick(id string) rdb.CardAuthorizationProvider {
	if strings.HasPrefix(id, fakeProviderPrefix) || r.other == nil {
		return r.fake
	}
	return r.other
}

// Create opens a card authorization with the in-memory provider.
func (r *routedCards) Create(ctx context.Context, purchase entity.CardAuthorizationPurchase, amountJPY int64) (*entity.CardAuthorization, error) {
	return r.fake.Create(ctx, purchase, amountJPY)
}

// Get reads the card authorization from the provider that holds it.
func (r *routedCards) Get(ctx context.Context, id string) (*entity.CardAuthorization, error) {
	return r.pick(id).Get(ctx, id)
}

// Capture charges the card authorization at the provider that holds it.
func (r *routedCards) Capture(ctx context.Context, id string) error {
	if err := r.pick(id).Capture(ctx, id); err != nil {
		return err
	}
	r.mu.Lock()
	after := r.afterCapture
	r.mu.Unlock()
	if after != nil {
		after(ctx)
	}
	return nil
}

// Release gives the card authorization back at the provider that holds it.
func (r *routedCards) Release(ctx context.Context, id string) error {
	return r.pick(id).Release(ctx, id)
}
