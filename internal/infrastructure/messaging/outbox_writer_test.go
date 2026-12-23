package messaging

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/components/forwarder"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/pkg/eventmsg"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"google.golang.org/protobuf/proto"

	wsql "github.com/ThreeDotsLabs/watermill-sql/v4/pkg/sql"
)

// The writer of the previous release, unchanged: the forwarder tests record with
// it what that release may leave in the outbox.

// outboxChunkSize bounds the rows of one INSERT: PostgreSQL takes at most
// 65,535 parameters and each row uses three.
const outboxChunkSize = 5000

// Outbox records announcements in the transaction of the change they
// announce. A forwarder in workflow-worker delivers each recorded row to its
// NATS subject and deletes it (see NewForwarder).
type Outbox struct {
	logger  watermill.LoggerAdapter
	encoder Encoder
	now     func() time.Time
}

// NewOutbox returns an Outbox that encodes each payload with encoder.
func NewOutbox(logger watermill.LoggerAdapter, encoder Encoder) *Outbox {
	return &Outbox{logger: logger, encoder: encoder, now: time.Now}
}

// Record records one announcement of subject on tx. The announcement gets a
// new UUIDv7 id, used as its CloudEvents id and its message UUID, so every
// delivery of it carries the same id. It is delivered only if tx commits.
//
// # Possible errors
//
//   - Internal: the Encoder cannot encode the payload.
//
// Any other error is a failure to record the announcement.
func (o *Outbox) Record(ctx context.Context, tx pgx.Tx, subject string, a Announcement) error {
	return o.RecordAll(ctx, tx, subject, []Announcement{a})
}

// RecordAll records announcements of one subject on tx, each with its own id,
// in one multi-row INSERT per 5,000 announcements. Recording none does
// nothing. It fails as [Outbox.Record] does.
func (o *Outbox) RecordAll(ctx context.Context, tx pgx.Tx, subject string, as []Announcement) error {
	if len(as) == 0 {
		return nil
	}
	sqlPub, err := wsql.NewPublisher(wsql.TxFromPgx(tx), wsql.PublisherConfig{SchemaAdapter: outboxSchema()}, o.logger)
	if err != nil {
		return fmt.Errorf("create outbox publisher: %w", err)
	}
	pub := forwarder.NewPublisher(sqlPub, forwarder.PublisherConfig{ForwarderTopic: OutboxTopic})

	for start := 0; start < len(as); start += outboxChunkSize {
		end := min(start+outboxChunkSize, len(as))
		msgs := make([]*message.Message, 0, end-start)
		for _, a := range as[start:end] {
			msg, err := o.newMessage(ctx, subject, a)
			if err != nil {
				return err
			}
			msgs = append(msgs, msg)
		}
		if err := pub.Publish(subject, msgs...); err != nil {
			return fmt.Errorf("record %d %s announcements: %w", len(msgs), subject, err)
		}
	}
	return nil
}

// newMessage builds the message of one announcement: the binary protobuf
// payload, the CloudEvents attributes and the caller's trace context.
func (o *Outbox) newMessage(ctx context.Context, subject string, a Announcement) (*message.Message, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("new announcement id: %w", err)
	}
	m, err := o.encoder.Encode(subject, a.Payload)
	if err != nil {
		return nil, apperr.Wrap(err, codes.Internal, "failed to encode the announcement", slog.String("subject", subject))
	}
	payload, err := proto.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("marshal %s announcement: %w", subject, err)
	}

	msg := message.NewMessage(id.String(), payload)
	msg.SetContext(ctx)
	msg.Metadata.Set("ce_specversion", specVersion)
	msg.Metadata.Set("ce_source", source)
	msg.Metadata.Set("ce_id", id.String())
	msg.Metadata.Set("ce_type", subject)
	msg.Metadata.Set("ce_time", o.now().UTC().Format(time.RFC3339Nano))
	msg.Metadata.Set("ce_datacontenttype", eventmsg.ContentTypeProtobuf)
	if a.Subject != "" {
		msg.Metadata.Set("ce_subject", a.Subject)
	}
	otel.GetTextMapPropagator().Inject(ctx, propagation.MapCarrier(msg.Metadata))
	return msg, nil
}
