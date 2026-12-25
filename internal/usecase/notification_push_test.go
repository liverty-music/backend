package usecase_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
)

// pushRun is how one send-push workflow ended.
type pushRun struct {
	outcome usecase.PushSendOutcome
	err     error
}

// deliveryFlow runs the send-push workflows a deliver-notification run starts,
// at once and with the retries of the workflow runtime, and lets the run
// await their results.
type deliveryFlow struct {
	inlineFlow
	uc usecase.NotificationUseCase

	// retry runs a step again while it fails with Unavailable or
	// DeadlineExceeded, as the workflow runtime does.
	retry bool
	// startContexts are the contexts the starts were given.
	startContexts []context.Context

	mu   sync.Mutex
	runs map[string]pushRun
}

func (f *deliveryFlow) Step(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	for {
		out, err := f.inlineFlow.Step(ctx, name, fn, opts...)
		transient := errors.Is(err, apperr.ErrUnavailable) || errors.Is(err, apperr.ErrDeadlineExceeded)
		if !f.retry || !transient {
			return out, err
		}
	}
}

func (f *deliveryFlow) Transaction(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	return f.Step(ctx, name, fn, opts...)
}

func (f *deliveryFlow) Start(ctx context.Context, workflow, id string, input any, opts ...usecase.StartOption) error {
	f.startContexts = append(f.startContexts, ctx)
	if err := f.inlineFlow.Start(ctx, workflow, id, input, opts...); err != nil {
		return err
	}
	if workflow != usecase.WorkflowSendPush {
		return nil
	}
	outcome, err := f.uc.RunSendPush(ctx, &retryingFlow{}, input.(usecase.SendPushRequest))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[id] = pushRun{outcome: outcome, err: err}
	return nil
}

// delivering is a fan with browsers and the flow that delivers to them.
type delivering struct {
	*subjectFixture
	flow *deliveryFlow
	req  usecase.DeliverRequest
}

// newDelivering returns a fixture in which user-1 can be sent a new_concerts
// notification; the Notification is stored as notif-1.
func newDelivering(t *testing.T) *delivering {
	t.Helper()
	f, req := newConcertsFixture(t)
	d := &delivering{subjectFixture: f, req: req}
	d.flow = newDeliveryFlow(f)
	return d
}

func (d *delivering) deliver(ctx context.Context) (string, error) {
	return d.uc.RunDeliver(ctx, d.flow, d.req)
}

func (d *delivering) lastOutcome(t *testing.T) deliveryOutcomeCall {
	t.Helper()
	outcomes := d.outcomes()
	require.Len(t, outcomes, 1, "one outcome for the notification")
	return outcomes[0]
}

func sendTo(endpoint string) any {
	return mock.MatchedBy(func(s *entity.PushSubscription) bool { return s.Endpoint == endpoint })
}

func TestRunDeliver_PerBrowser(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/usecase/notification/deliver "One of two browsers accepts"
	// @spec components/usecase/notification/deliver "One send refused"
	t.Run("one of two browsers accepts", func(t *testing.T) {
		t.Parallel()
		d := newDelivering(t)
		d.recordsAs("notif-1")
		d.browsers("user-1", "https://push/1", "https://push/2")
		d.sender.EXPECT().Send(mock.Anything, mock.Anything, mock.Anything, sendTo("https://push/1")).Return(nil).Once()
		d.sender.EXPECT().Send(mock.Anything, mock.Anything, mock.Anything, sendTo("https://push/2")).
			Return(apperr.New(codes.Internal, "keys unusable")).Once()

		id, err := d.deliver(ctx)

		require.NoError(t, err, "a refused send does not fail the delivery")
		assert.Equal(t, "notif-1", id)
		assert.Equal(t, deliveryOutcomeCall{outcome: "delivered", reason: "none"}, d.lastOutcome(t))
		assert.Len(t, d.flow.starts, 2, "one send-push workflow for each browser")
		refused := d.flow.runs["send-push:notif-1:sub-https://push/2"]
		assert.ErrorIs(t, refused.err, apperr.ErrInternal, "the refused send's own run fails, so an admin is told")
	})

	// @spec components/usecase/notification/deliver "No browser registered"
	t.Run("no browser registered", func(t *testing.T) {
		t.Parallel()
		d := newDelivering(t)
		d.recordsAs("notif-1")
		d.browsers("user-1")

		id, err := d.deliver(ctx)

		require.NoError(t, err)
		assert.Equal(t, "notif-1", id, "the Notification is still recorded")
		assert.Equal(t, deliveryOutcomeCall{outcome: "failed", reason: "no_subscription"}, d.lastOutcome(t))
		assert.Contains(t, d.logs.String(), `"failure_detail":"no active push subscription"`)
		assert.Empty(t, d.flow.starts)
	})

	// @spec components/usecase/notification/deliver "Every send fails"
	// @spec components/usecase/notification/deliver "Delivery failed"
	t.Run("every send fails", func(t *testing.T) {
		t.Parallel()
		d := newDelivering(t)
		d.recordsAs("notif-1")
		d.browsers("user-1", "https://push/1", "https://push/2")
		d.sendFails("https://push/1", apperr.New(codes.Internal, "first rejected"))
		d.sendFails("https://push/2", apperr.New(codes.Internal, "last rejected"))

		_, err := d.deliver(ctx)

		require.NoError(t, err, "a Failed outcome does not fail the delivery")
		assert.Equal(t, deliveryOutcomeCall{outcome: "failed", reason: "send_error"}, d.lastOutcome(t))
		assert.Contains(t, d.logs.String(), "last rejected", "the reason is the last failure's")
		assert.NotContains(t, d.logs.String(), "first rejected")
		// The stored Notification is unchanged: Create is the only repository call.
		assert.Len(t, d.notifs.Calls, 1)
	})

	// @spec components/usecase/notification/deliver "Browser gone"
	t.Run("a browser that is gone is removed and the others keep theirs", func(t *testing.T) {
		t.Parallel()
		d := newDelivering(t)
		d.recordsAs("notif-1")
		d.browsers("user-1", "https://push/1", "https://push/2")
		d.sender.EXPECT().Send(mock.Anything, mock.Anything, mock.Anything, sendTo("https://push/1")).Return(apperr.New(codes.NotFound, "gone")).Once()
		d.sender.EXPECT().Send(mock.Anything, mock.Anything, mock.Anything, sendTo("https://push/2")).Return(nil).Once()
		d.pushSubs.EXPECT().DeleteGone(mock.Anything, "user-1", "https://push/1").Return(nil).Once()

		_, err := d.deliver(ctx)

		require.NoError(t, err)
		assert.Equal(t, deliveryOutcomeCall{outcome: "delivered", reason: "none"}, d.lastOutcome(t))
	})

	// @spec components/usecase/notification/deliver "Push service down for a minute"
	t.Run("a push service that is down is tried again until it accepts", func(t *testing.T) {
		t.Parallel()
		d := newDelivering(t)
		d.recordsAs("notif-1")
		d.browsers("user-1", "https://push/1")
		d.sender.EXPECT().Send(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Return(apperr.New(codes.Unavailable, "503")).Once()
		d.sender.EXPECT().Send(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()

		_, err := d.deliver(ctx)

		require.NoError(t, err)
		assert.Equal(t, deliveryOutcomeCall{outcome: "delivered", reason: "none"}, d.lastOutcome(t))
	})

	// @spec components/usecase/notification/deliver "The tag is passed on"
	t.Run("every send is given the tag of the Notification", func(t *testing.T) {
		t.Parallel()
		d := newDelivering(t)
		d.recordsAs("notif-1")
		d.browsers("user-1", "https://push/1", "https://push/2")
		var mu sync.Mutex
		var tags []string
		d.sender.EXPECT().Send(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			RunAndReturn(func(_ context.Context, raw []byte, tag string, _ *entity.PushSubscription) error {
				var payload entity.NotificationPayload
				require.NoError(t, json.Unmarshal(raw, &payload))
				mu.Lock()
				defer mu.Unlock()
				tags = append(tags, tag, payload.Tag)
				return nil
			}).Twice()

		_, err := d.deliver(ctx)

		require.NoError(t, err)
		assert.Equal(t, []string{"concert-artist-1", "concert-artist-1", "concert-artist-1", "concert-artist-1"}, tags)
	})

	// @spec components/usecase/notification/deliver "Cancelled before the sends start"
	t.Run("cancelled before the sends start", func(t *testing.T) {
		t.Parallel()
		d := newDelivering(t)
		d.recordsAs("notif-1")
		d.browsers("user-1", "https://push/1")
		cancelled, cancel := context.WithCancel(ctx)
		cancel()

		_, err := d.deliver(cancelled)

		require.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, d.flow.starts, "no send is made")
	})

	t.Run("a listing that fails for good is a failed delivery with its reason", func(t *testing.T) {
		t.Parallel()
		d := newDelivering(t)
		d.recordsAs("notif-1")
		d.pushSubs.EXPECT().ListByUserIDs(mock.Anything, []string{"user-1"}).Return(nil, apperr.New(codes.Internal, "query failed")).Once()

		_, err := d.deliver(ctx)

		require.NoError(t, err)
		assert.Equal(t, deliveryOutcomeCall{outcome: "failed", reason: "list_failed"}, d.lastOutcome(t))
		assert.Contains(t, d.logs.String(), "query failed")
	})

	t.Run("a browser removed after the listing is gone and nothing is sent", func(t *testing.T) {
		t.Parallel()
		d := newDelivering(t)
		gone := sub("user-1", "https://push/1")
		gone.ID = "sub-1"
		d.pushSubs.EXPECT().ListByUserIDs(mock.Anything, []string{"user-1"}).Return(nil, nil).Once()

		outcome, err := d.uc.RunSendPush(ctx, &inlineFlow{}, usecase.SendPushRequest{
			NotificationID: "notif-1", UserID: "user-1", SubscriptionID: gone.ID,
		})

		require.NoError(t, err)
		assert.Equal(t, usecase.PushSendGone, outcome)
	})

	// @spec components/usecase/notification/deliver "Recording fails"
	t.Run("a record that cannot be stored starts no send", func(t *testing.T) {
		t.Parallel()
		d := newDelivering(t)
		d.notifs.EXPECT().Create(mock.Anything, mock.Anything).Return(apperr.New(codes.Unavailable, "db down")).Once()

		_, err := d.deliver(ctx)

		assert.ErrorIs(t, err, apperr.ErrUnavailable, "the failed workflow is run again")
		assert.Empty(t, d.flow.starts)
	})

	// @spec components/usecase/notification/deliver "Subject deleted before delivery"
	t.Run("a subject that no longer exists records and sends nothing", func(t *testing.T) {
		t.Parallel()
		f := newSubjectFixture(t)
		f.fanReadable(renderedFan("fan-1", "ja"))
		f.orders.EXPECT().Get(mock.Anything, entity.OrderID("order-1")).Return(nil, apperr.New(codes.NotFound, "order not found")).Once()

		id, err := f.uc.RunDeliver(ctx, &inlineFlow{}, usecase.DeliverRequest{
			UserID: "fan-1", Type: entity.NotificationTypeConcertCancelled, Subject: entity.NotificationSubject{OrderID: "order-1"},
		})

		require.NoError(t, err)
		assert.Empty(t, id)
		assert.Equal(t, []deliveryOutcomeCall{{outcome: "failed", reason: "subject_gone"}}, f.outcomes())
		assert.Contains(t, f.logs.String(), `"failure_detail":"subject no longer exists"`)
	})
}

// newDeliveryFlow returns a flow that runs the send-push workflows of f.uc and
// makes f's Workflows answer their results.
func newDeliveryFlow(f *subjectFixture) *deliveryFlow {
	flow := &deliveryFlow{uc: f.uc, runs: map[string]pushRun{}}
	f.workflows.EXPECT().Await(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, id string, _ time.Duration, out any) error {
			flow.mu.Lock()
			run, ok := flow.runs[id]
			flow.mu.Unlock()
			switch {
			case !ok:
				return apperr.New(codes.NotFound, "no workflow "+id)
			case run.err != nil:
				return fmt.Errorf("workflow %s: %w: %w", id, usecase.ErrWorkflowFailed, run.err)
			}
			raw, err := json.Marshal(run.outcome)
			if err != nil {
				return err
			}
			return json.Unmarshal(raw, out)
		}).Maybe()
	return flow
}

// A browser that stays down for the whole day ends its own run, not the
// delivery that awaits it: the delivery's timeout is longer than the sends'.
func TestRunDeliver_SendsEndBeforeTheDelivery(t *testing.T) {
	t.Parallel()
	d := newDelivering(t)
	d.recordsAs("notif-1")
	d.browsers("user-1", "https://push/1")
	d.sender.EXPECT().Send(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()

	_, err := d.deliver(context.Background())

	require.NoError(t, err)
	require.Len(t, d.flow.starts, 1)
	assert.Equal(t, usecase.ExportedMessageTimeout, d.flow.starts[0].options.Timeout)
	assert.Greater(t, usecase.ExportedDeliverTimeout, usecase.ExportedMessageTimeout+time.Minute)
}

// The sends outlive the delivery: each is started with a context that its
// cancellation does not end.
//
// @spec components/usecase/notification/deliver "Cancelled after one accepted send"
func TestRunDeliver_SendsOutliveTheDelivery(t *testing.T) {
	t.Parallel()
	d := newDelivering(t)
	d.recordsAs("notif-1")
	d.browsers("user-1", "https://push/1", "https://push/2", "https://push/3")
	d.sender.EXPECT().Send(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Times(3)
	ctx, cancel := context.WithCancel(context.Background())

	_, err := d.deliver(ctx)
	cancel()

	require.NoError(t, err)
	require.Len(t, d.flow.startContexts, 3)
	for _, started := range d.flow.startContexts {
		assert.NoError(t, started.Err(), "a cancelled delivery does not cancel a send that started")
	}
}

// Each fan's notification is a workflow of its own: one whose record cannot be
// stored is tried again and delays no other.
//
// @spec components/usecase/notification/deliver "Recording fails for one request"
func TestRunDeliver_RecordingFailsForOneRequest(t *testing.T) {
	t.Parallel()
	f := newSubjectFixture(t)
	for _, fan := range []string{"fan-1", "fan-2", "fan-3"} {
		f.fanReadable(renderedFan(fan, "ja"))
		f.browsers(fan, "https://push/"+fan)
		f.sendAccepted("https://push/" + fan)
	}
	f.artists.EXPECT().Get(mock.Anything, "artist-1").Return(&entity.Artist{ID: "artist-1", Name: "Vaundy"}, nil).Maybe()
	f.concertsReadable(renderedConcert("event-1"))
	f.notifs.EXPECT().Create(mock.Anything, mock.MatchedBy(func(n *entity.Notification) bool { return n.UserID == "fan-2" })).
		Return(apperr.New(codes.Unavailable, "db down")).Once()
	f.notifs.EXPECT().Create(mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, n *entity.Notification) error { n.ID = "notif-" + n.UserID; return nil }).Times(3)

	for _, fan := range []string{"fan-1", "fan-2", "fan-3"} {
		flow := newDeliveryFlow(f)
		flow.retry = true
		id, err := f.uc.RunDeliver(context.Background(), flow, usecase.DeliverRequest{
			UserID:  fan,
			Type:    entity.NotificationTypeNewConcerts,
			Subject: entity.NotificationSubject{ArtistID: "artist-1", EventIDs: []string{"event-1"}},
		})
		require.NoError(t, err, fan)
		assert.Equal(t, "notif-"+fan, id)
	}
	assert.Len(t, f.outcomes(), 3)
}

// replayingDeliveryFlow is a deliveryFlow that, like the workflow engine,
// returns the recorded result of a step it ran before instead of running it
// again, and can be killed right after a step recorded its result.
type replayingDeliveryFlow struct {
	*deliveryFlow
	recorded map[string][]byte
	// killedAfter names the step after which the worker is killed once.
	killedAfter string
}

func (f *replayingDeliveryFlow) Step(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	if out, ok := f.recorded[name]; ok {
		return out, nil
	}
	out, err := f.deliveryFlow.Step(ctx, name, fn, opts...)
	if err != nil {
		return nil, err
	}
	f.recorded[name] = out
	if name == f.killedAfter {
		f.killedAfter = ""
		return nil, errStopped
	}
	return out, nil
}

func (f *replayingDeliveryFlow) Transaction(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	return f.Step(ctx, name, fn, opts...)
}

// @spec components/infrastructure/backend/process/durable-workflows "Worker killed after the Notification was stored"
func TestRunDeliver_WorkerKilledAfterTheNotificationWasStored(t *testing.T) {
	t.Parallel()
	d := newDelivering(t)
	d.recordsAs("notif-1") // expects one Create: a second Notification fails the test
	d.browsers("user-1", "https://push/1")
	d.sender.EXPECT().Send(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Once()
	flow := &replayingDeliveryFlow{deliveryFlow: d.flow, recorded: map[string][]byte{}, killedAfter: "record"}

	_, err := d.uc.RunDeliver(context.Background(), flow, d.req)
	require.ErrorIs(t, err, errStopped)
	id, err := d.uc.RunDeliver(context.Background(), flow, d.req)

	require.NoError(t, err)
	assert.Equal(t, "notif-1", id, "one Notification exists for the delivery")
	assert.Equal(t, "delivered", d.lastOutcome(t).outcome, "and the push is sent")
}
