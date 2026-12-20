package messaging_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/ThreeDotsLabs/watermill/pubsub/gochannel"
	"github.com/liverty-music/backend/internal/infrastructure/messaging"
	"github.com/liverty-music/backend/pkg/eventmsg"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingPublisher records the topics it is asked to publish to.
type recordingPublisher struct {
	mu     sync.Mutex
	topics []string
}

func (p *recordingPublisher) Publish(topic string, _ ...*message.Message) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.topics = append(p.topics, topic)
	return nil
}

func (p *recordingPublisher) Close() error { return nil }

func (p *recordingPublisher) published() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.topics...)
}

func TestRedeliverLater(t *testing.T) {
	t.Parallel()

	t.Run("the router nacks it without in-process retries or the poison queue", func(t *testing.T) {
		t.Parallel()
		logger := watermill.NopLogger{}
		pubsub := gochannel.NewGoChannel(gochannel.Config{OutputChannelBuffer: 8}, logger)
		poison := &recordingPublisher{}
		router, err := messaging.NewRouter(logger, poison, "POISON.queue")
		require.NoError(t, err)

		var calls atomic.Int32
		done := make(chan struct{})
		router.AddConsumerHandler("redeliver-later", "TEST.subject", pubsub, func(msg *message.Message) error {
			if calls.Add(1) == 1 {
				return eventmsg.RedeliverLater(msg, errors.New("not yet"), time.Second)
			}
			close(done)
			return nil
		})
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(func() {
			cancel()
			_ = router.Close()
		})
		go func() { _ = router.Run(ctx) }()
		<-router.Running()

		require.NoError(t, pubsub.Publish("TEST.subject", message.NewMessage("m", []byte("{}"))))

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("the message was not delivered again")
		}
		// First delivery failed once with no in-process retry, the redelivery
		// succeeded, and nothing went to the poison queue.
		assert.Equal(t, int32(2), calls.Load())
		assert.Empty(t, poison.published())
	})

	t.Run("a handler that fails with Unavailable or DeadlineExceeded is delivered again after a minute", func(t *testing.T) {
		t.Parallel()
		// @spec components/infrastructure/backend/process/event-delivery "Handling times out"
		for name, failure := range map[string]error{
			"unavailable":       apperr.New(codes.Unavailable, "mail service down"),
			"deadline exceeded": fmt.Errorf("send: %w", apperr.New(codes.DeadlineExceeded, "too slow")),
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				logger := watermill.NopLogger{}
				pubsub := gochannel.NewGoChannel(gochannel.Config{OutputChannelBuffer: 8}, logger)
				poison := &recordingPublisher{}
				router, err := messaging.NewRouter(logger, poison, "POISON.queue")
				require.NoError(t, err)

				var calls atomic.Int32
				var first atomic.Pointer[message.Message]
				done := make(chan struct{})
				router.AddConsumerHandler("unavailable", "TEST.subject", pubsub, func(msg *message.Message) error {
					if calls.Add(1) == 1 {
						first.Store(msg)
						return failure
					}
					close(done)
					return nil
				})
				ctx, cancel := context.WithCancel(context.Background())
				t.Cleanup(func() {
					cancel()
					_ = router.Close()
				})
				go func() { _ = router.Run(ctx) }()
				<-router.Running()

				require.NoError(t, pubsub.Publish("TEST.subject", message.NewMessage("m", []byte("{}"))))

				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Fatal("the message was not delivered again")
				}
				assert.Equal(t, int32(2), calls.Load(), "no in-process retry")
				assert.Equal(t, time.Minute, eventmsg.RedeliveryDelay(first.Load()), "the delay the broker is asked for")
				assert.Empty(t, poison.published())
			})
		}
	})
}

// @spec components/infrastructure/backend/process/event-delivery "Announcement that cannot be read"
func TestRouter_SetsAsideWhatCannotBeRead(t *testing.T) {
	t.Parallel()
	logger := watermill.NopLogger{}
	pubsub := gochannel.NewGoChannel(gochannel.Config{OutputChannelBuffer: 8}, logger)
	poison := &recordingPublisher{}
	router, err := messaging.NewRouter(logger, poison, "POISON.queue")
	require.NoError(t, err)

	var calls atomic.Int32
	router.AddConsumerHandler("unreadable", "TEST.subject", pubsub, func(*message.Message) error {
		calls.Add(1)
		return errors.New("the announcement names no record")
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = router.Close()
	})
	go func() { _ = router.Run(ctx) }()
	<-router.Running()

	require.NoError(t, pubsub.Publish("TEST.subject", message.NewMessage("m", []byte("{}"))))

	require.Eventually(t, func() bool { return len(poison.published()) == 1 }, 10*time.Second, 50*time.Millisecond,
		"the announcement is set aside, where an admin is alerted (the poison consumer logs an error)")
	assert.Equal(t, []string{"POISON.queue"}, poison.published())
	assert.Equal(t, int32(4), calls.Load(), "tried 4 times in the process before it was set aside")
}
