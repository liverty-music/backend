package messaging

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/components/forwarder"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/jackc/pgx/v5"

	wsql "github.com/ThreeDotsLabs/watermill-sql/v4/pkg/sql"
)

// OutboxTopic is the watermill-sql topic on which the previous release records
// its announcements; its rows live in the table watermill_events_outbox. This
// release only delivers them.
const OutboxTopic = "events_outbox"

// outboxSchema is the watermill-sql layout of watermill_events_outbox,
// created by the Atlas migration 20261030130000_create_events_outbox.sql.
//
// The forwarder reads one row at a time. Of a batch, watermill-sql v4.1.5
// acknowledges every row it read once one of them was published, and
// DeleteOnAck then deletes the rows whose publishing failed or was never tried
// (Subscriber.query passes all of them to AckMessageQuery). With one row, what
// is acknowledged is what was published.
func outboxSchema() wsql.PostgreSQLQueueSchema {
	return wsql.PostgreSQLQueueSchema{SubscribeBatchSize: 1}
}

// NewForwarder returns the forwarder that delivers recorded announcements:
// it reads watermill_events_outbox through conn, publishes each row to its
// subject through pub (the NATS publisher, whose message id deduplicates a
// redelivery) and deletes the row once JetStream acknowledged it. A row whose
// envelope cannot be read never succeeds, so it is logged and deleted; any
// other failure keeps the row for the next attempt. Run it with Run and stop
// it with Close.
func NewForwarder(conn wsql.Conn, pub message.Publisher, logger watermill.LoggerAdapter) (*forwarder.Forwarder, error) {
	return newForwarder(conn, pub, logger, forwardAckDeadline)
}

// forwardAckDeadline is how long the forwarder keeps trying to publish a row
// before it ends the transaction that holds the row's lock and reads the
// outbox again.
const forwardAckDeadline = 30 * time.Second

// newForwarder is [NewForwarder] with the deadline as a parameter, so a test
// need not wait for the real one.
func newForwarder(conn wsql.Conn, pub message.Publisher, logger watermill.LoggerAdapter, ackDeadline time.Duration) (*forwarder.Forwarder, error) {
	sub, err := wsql.NewSubscriber(wsql.BeginnerFromPgx(conn), wsql.SubscriberConfig{
		SchemaAdapter:  outboxSchema(),
		OffsetsAdapter: wsql.PostgreSQLQueueOffsetsAdapter{DeleteOnAck: true},
		AckDeadline:    &ackDeadline,
	}, logger)
	if err != nil {
		return nil, fmt.Errorf("create outbox subscriber: %w", err)
	}
	fwd, err := forwarder.NewForwarder(sub, pub, logger, forwarder.Config{
		ForwarderTopic:      OutboxTopic,
		AckWhenCannotUnwrap: true,
	})
	if err != nil {
		return nil, fmt.Errorf("create outbox forwarder: %w", err)
	}
	return fwd, nil
}

// Undelivered is the oldest announcement still in the outbox.
type Undelivered struct {
	// Subject is the NATS subject it is recorded for.
	Subject string
	// RecordTime is when it was recorded.
	RecordTime time.Time
}

// oldestUndeliveredQuery reads the oldest row of the outbox with the subject
// in its envelope.
const oldestUndeliveredQuery = `
	SELECT payload->>'destination_topic', create_time
	FROM watermill_events_outbox
	ORDER BY "offset"
	LIMIT 1
`

// OldestUndelivered returns the oldest announcement not yet delivered, or
// false when every recorded announcement was delivered.
func OldestUndelivered(ctx context.Context, conn wsql.Conn) (Undelivered, bool, error) {
	rows, err := conn.Query(ctx, oldestUndeliveredQuery)
	if err != nil {
		return Undelivered{}, false, fmt.Errorf("read the oldest undelivered announcement: %w", err)
	}
	u, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (Undelivered, error) {
		var u Undelivered
		err := row.Scan(&u.Subject, &u.RecordTime)
		return u, err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Undelivered{}, false, nil
	}
	if err != nil {
		return Undelivered{}, false, fmt.Errorf("read the oldest undelivered announcement: %w", err)
	}
	return u, true, nil
}
