// Package messaging records the announcements of domain events: each in the
// transaction of the change it announces, as a deliver-announcement workflow the
// workflow worker runs (AGENTS.md, "Announcements").
package messaging

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"google.golang.org/protobuf/proto"
)

// Announcement is one announcement to record: the entity after the change, and
// the id of the entity it is about when the receiver needs it named apart from
// the payload.
type Announcement struct {
	// Payload is the changed entity, or the entities of one type one operation
	// changed together. The Encoder turns it into its message.
	Payload any
	// Subject is the id of the entity the announcement is about; empty when the
	// payload names it.
	Subject string
}

// Encoder turns an announced entity into its entity/v1 message. The
// adapter that maps entities to Protobuf implements it (internal/adapter/pb),
// and internal/di passes it to [NewAnnouncer].
type Encoder interface {
	// Encode returns the message of payload, announced under subject.
	//
	// # Possible errors
	//
	//   - Internal: payload is of a type that cannot be announced.
	Encode(subject string, payload any) (proto.Message, error)
}

// Announcer records announcements in the transaction of the change they
// announce, each as one deliver-announcement workflow, which the workflow worker
// runs to start the receivers (usecase.AnnouncementDelivery).
type Announcer struct {
	encoder Encoder
	now     func() time.Time
}

// NewAnnouncer returns an Announcer that encodes each payload with encoder.
func NewAnnouncer(encoder Encoder) *Announcer {
	return &Announcer{encoder: encoder, now: time.Now}
}

// recordAnnouncementsQuery calls the only door to the workflow tables an
// announcing role has (migration 20261223150000_create_record_announcements.sql).
const recordAnnouncementsQuery = `SELECT app.record_announcements($1, $2, $3::jsonb, $4, $5, $6)`

// Record records one announcement of subject on tx, with a new UUIDv7 id. It is
// delivered only if tx commits.
//
// # Possible errors
//
//   - Internal: the Encoder cannot encode the payload.
//
// Any other error is a failure to record the announcement.
func (n *Announcer) Record(ctx context.Context, tx pgx.Tx, subject string, a Announcement) error {
	return n.RecordAll(ctx, tx, subject, []Announcement{a})
}

// RecordAll records announcements of one subject on tx, each with its own id,
// in one statement. Recording none does nothing. It fails as [Announcer.Record]
// does.
func (n *Announcer) RecordAll(ctx context.Context, tx pgx.Tx, subject string, as []Announcement) error {
	if len(as) == 0 {
		return nil
	}
	trace := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, trace)
	traceJSON, err := json.Marshal(trace)
	if err != nil {
		return fmt.Errorf("marshal the trace context: %w", err)
	}
	ids, abouts, payloads := make([]string, len(as)), make([]string, len(as)), make([]string, len(as))
	for i, a := range as {
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("new announcement id: %w", err)
		}
		m, err := n.encoder.Encode(subject, a.Payload)
		if err != nil {
			return apperr.Wrap(err, codes.Internal, "failed to encode the announcement", slog.String("subject", subject))
		}
		payload, err := proto.Marshal(m)
		if err != nil {
			return fmt.Errorf("marshal %s announcement: %w", subject, err)
		}
		ids[i], abouts[i], payloads[i] = id.String(), a.Subject, base64.StdEncoding.EncodeToString(payload)
	}
	if _, err := tx.Exec(ctx, recordAnnouncementsQuery, subject, n.now(), string(traceJSON), ids, abouts, payloads); err != nil {
		return fmt.Errorf("record %d %s announcements: %w", len(as), subject, err)
	}
	return nil
}
