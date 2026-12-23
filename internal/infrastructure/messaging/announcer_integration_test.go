package messaging_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/messaging"
	"github.com/liverty-music/backend/internal/infrastructure/messaging/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/usecase"
)

// queryCounter counts the calls of the recording function a connection makes.
type queryCounter struct{ n atomic.Int64 }

func (c *queryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "record_announcements") {
		c.n.Add(1)
	}
	return ctx
}

func (c *queryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// connectTestDB connects to a database of the test's own (see
// [testutil.NewDatabase]) with the app search path, so the rows the test
// reads are only the rows it recorded.
func connectTestDB(t *testing.T, tracer pgx.QueryTracer) *pgx.Conn {
	t.Helper()
	cfg, err := pgx.ParseConfig(testutil.NewDatabase(t).URL("app,public"))
	require.NoError(t, err)
	cfg.Tracer = tracer
	conn, err := pgx.ConnectConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// recorded returns the announcements of subject visible to q, in the order they
// were recorded, as the workflow worker gets them.
func recorded(t *testing.T, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, subject string) []entity.Announcement {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		SELECT inputs::jsonb->'positionalArgs'->0 FROM dbos.workflow_input
		WHERE workflow_uuid LIKE 'deliver-announcement:%' AND inputs::jsonb->'positionalArgs'->0->>'subject' = $1 ORDER BY workflow_uuid`, subject)
	require.NoError(t, err)
	out, err := pgx.CollectRows(rows, pgx.RowTo[entity.Announcement])
	require.NoError(t, err)
	return out
}

// protoEncoder returns an Encoder that passes through payloads that are
// already Protobuf messages, as the tests announce them.
func protoEncoder(t *testing.T) *mocks.MockEncoder {
	t.Helper()
	enc := mocks.NewMockEncoder(t)
	enc.EXPECT().Encode(mock.Anything, mock.Anything).RunAndReturn(func(_ string, p any) (proto.Message, error) {
		return p.(proto.Message), nil
	}).Maybe()
	return enc
}

func follow(user string) messaging.Announcement {
	return messaging.Announcement{Payload: &entityv1.Follow{
		UserId:   &entityv1.UserId{Value: user},
		ArtistId: &entityv1.ArtistId{Value: "a"},
		Hype:     entityv1.HypeType_HYPE_TYPE_WATCH,
	}}
}

// @spec components/infrastructure/backend/process/event-delivery "Announcement of a list"
func TestAnnouncer_Record(t *testing.T) {
	ctx := context.Background()
	announcer := messaging.NewAnnouncer(protoEncoder(t))

	t.Run("one announcement per call with an id of its own", func(t *testing.T) {
		subject := "TEST." + uuid.NewString()
		tx, err := connectTestDB(t, nil).Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		before := time.Now()

		require.NoError(t, announcer.Record(ctx, tx, subject, messaging.Announcement{Payload: follow("u1").Payload, Subject: "a"}))
		require.NoError(t, announcer.Record(ctx, tx, subject, follow("u2")))

		got := recorded(t, tx, subject)
		require.Len(t, got, 2)
		first := got[0]
		id, err := uuid.Parse(first.ID)
		require.NoError(t, err)
		assert.Equal(t, uuid.Version(7), id.Version())
		assert.NotEqual(t, first.ID, got[1].ID)
		assert.Equal(t, subject, first.Subject)
		assert.Equal(t, "a", first.About)
		assert.Empty(t, got[1].About)
		assert.WithinDuration(t, before, first.Time, time.Minute)
		assert.Equal(t, uint(1), first.Position)
		assert.Equal(t, uint(1), got[1].Position, "each was announced alone")

		var decoded entityv1.Follow
		require.NoError(t, proto.Unmarshal(first.Payload, &decoded))
		assert.Equal(t, "u1", decoded.GetUserId().GetValue())
	})

	t.Run("a list is recorded by one call, each at its position", func(t *testing.T) {
		subject := "TEST." + uuid.NewString()
		counter := &queryCounter{}
		tx, err := connectTestDB(t, counter).Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()

		require.NoError(t, announcer.RecordAll(ctx, tx, subject, []messaging.Announcement{follow("u1"), follow("u2"), follow("u3")}))

		assert.Equal(t, int64(1), counter.n.Load())
		got := recorded(t, tx, subject)
		require.Len(t, got, 3)
		for i, a := range got {
			assert.Equal(t, uint(i+1), a.Position)
		}
	})

	t.Run("a payload the encoder rejects is Internal and records nothing", func(t *testing.T) {
		subject := "TEST." + uuid.NewString()
		tx, err := connectTestDB(t, nil).Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		enc := mocks.NewMockEncoder(t)
		enc.EXPECT().Encode(subject, "not an entity").Return(nil, errors.New("unknown type"))

		err = messaging.NewAnnouncer(enc).Record(ctx, tx, subject, messaging.Announcement{Payload: "not an entity"})

		assert.ErrorIs(t, err, apperr.ErrInternal)
		assert.Empty(t, recorded(t, tx, subject))
	})

	t.Run("nothing is recorded when the transaction rolls back", func(t *testing.T) {
		subject := "TEST." + uuid.NewString()
		conn := connectTestDB(t, nil)
		tx, err := conn.Begin(ctx)
		require.NoError(t, err)
		require.NoError(t, announcer.Record(ctx, tx, subject, follow("u1")))
		require.NoError(t, tx.Rollback(ctx))

		assert.Empty(t, recorded(t, conn, subject))
	})
}

// The function fixes in SQL what the workflow worker registers in Go.
func TestRecordAnnouncements_NamesTheWorkflowTheWorkerRuns(t *testing.T) {
	ctx := context.Background()
	conn := connectTestDB(t, nil)
	tx, err := conn.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, messaging.NewAnnouncer(protoEncoder(t)).RecordAll(ctx, tx, "TEST.one", []messaging.Announcement{follow("u1"), follow("u2")}))
	announced := recorded(t, tx, "TEST.one")
	require.Len(t, announced, 2)

	for i, a := range announced {
		var name, config, queue, version, application string
		var priority, timeout int64
		require.NoError(t, tx.QueryRow(ctx, `
			SELECT name, config_name, queue_name, application_version, application_name, priority, workflow_timeout_ms
			FROM dbos.workflow_status WHERE workflow_uuid = $1`, usecase.WorkflowDeliverAnnouncement+":"+a.ID).
			Scan(&name, &config, &queue, &version, &application, &priority, &timeout))
		assert.Equal(t, usecase.WorkflowDeliverAnnouncement, name)
		assert.Equal(t, usecase.WorkflowDeliverAnnouncement, config)
		assert.Equal(t, usecase.AnnouncementQueue, queue)
		assert.Equal(t, workflow.ApplicationVersion, version)
		assert.Equal(t, workflow.AppName, application)
		assert.Equal(t, usecase.DeliveryTimeout.Milliseconds(), timeout)
		assert.Equal(t, int64(i+1), priority)
	}
}
