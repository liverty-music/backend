package messaging

import (
	"errors"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/ThreeDotsLabs/watermill/message/router/middleware"
	"github.com/liverty-music/backend/pkg/eventmsg"
	"github.com/pannpers/go-apperr/apperr"
	wotel "github.com/voi-oss/watermill-opentelemetry/pkg/opentelemetry"
)

// NewRouter creates a Watermill Router with standard middleware.
// The router manages message handlers and provides retry, poison queue,
// and logging middleware.
func NewRouter(wmLogger watermill.LoggerAdapter, poisonQueuePub message.Publisher, poisonQueueTopic string) (*message.Router, error) {
	router, err := message.NewRouter(message.RouterConfig{
		// CloseTimeout bounds how long Router.Close() waits for in-flight
		// handlers. The consumer shares a single deadline between Router
		// drain and shutdown phases, so this value caps the worst-case
		// drain duration. The remaining budget flows to shutdown phases.
		CloseTimeout: 30 * time.Second,
	}, wmLogger)
	if err != nil {
		return nil, err
	}

	// Poison queue: move messages that exceed max retries. A failure the
	// handler marked with RedeliverLater is nacked for a delayed redelivery
	// instead.
	pq, err := middleware.PoisonQueueWithFilter(poisonQueuePub, poisonQueueTopic,
		func(err error) bool { return !eventmsg.IsRedeliverLater(err) })
	if err != nil {
		return nil, err
	}
	router.AddMiddleware(pq)

	// Retry failed handler invocations with exponential backoff.
	router.AddMiddleware(middleware.Retry{
		MaxRetries:      3,
		InitialInterval: 500 * time.Millisecond,
		Multiplier:      2.0,
		// A RedeliverLater failure waits for the broker's delayed redelivery.
		ShouldRetry: func(params middleware.RetryParams) bool { return !eventmsg.IsRedeliverLater(params.Err) },
		Logger:      wmLogger,
	}.Middleware)

	// Recoverer: catch panics and nack the message.
	router.AddMiddleware(middleware.Recoverer)

	// OpenTelemetry: restore the publisher's trace context from the message
	// metadata, then start the consumer span as its child. Both run inside
	// the retry middleware, so every attempt is a span in the trace the
	// message carries.
	router.AddMiddleware(extractTraceContext)
	router.AddMiddleware(wotel.Trace())

	// Innermost, so the retry and poison queue middleware see its result: a
	// handler that fails because the database or a service it calls is
	// unavailable is delivered again later, not retried at once and not moved
	// to the poison queue.
	router.AddMiddleware(redeliverUnavailable)

	return router, nil
}

// unavailableRedeliveryDelay is how long a message whose handler failed with
// Unavailable or DeadlineExceeded waits for the next delivery.
const unavailableRedeliveryDelay = time.Minute

// redeliverUnavailable asks for a delivery after [unavailableRedeliveryDelay]
// of a message whose handler fails with Unavailable or DeadlineExceeded, as
// often as it takes: the failure is temporary, so the message is not lost to
// the poison queue. A receiver whose work is not safe to repeat guards it
// itself (backend/AGENTS.md, "Announcements").
func redeliverUnavailable(h message.HandlerFunc) message.HandlerFunc {
	return func(msg *message.Message) ([]*message.Message, error) {
		out, err := h(msg)
		if err != nil && !eventmsg.IsRedeliverLater(err) &&
			(errors.Is(err, apperr.ErrUnavailable) || errors.Is(err, apperr.ErrDeadlineExceeded)) {
			return out, eventmsg.RedeliverLater(msg, err, unavailableRedeliveryDelay)
		}
		return out, err
	}
}
