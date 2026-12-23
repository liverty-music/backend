package event_test

import (
	"context"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// makeAnnouncementMsg builds an announcement as the outbox records it: the
// binary protobuf payload, the announcement id as its message UUID and
// ce_id, and about as ce_subject when it is not empty.
func makeAnnouncementMsg(t *testing.T, id, about string, payload proto.Message) entity.Announcement {
	t.Helper()
	raw, err := proto.Marshal(payload)
	require.NoError(t, err)
	return entity.Announcement{ID: id, Time: time.Date(2026, 10, 31, 3, 0, 0, 0, time.UTC), About: about, Payload: raw}
}

// malformedMsg builds an announcement whose payload is not protobuf.
func malformedMsg() entity.Announcement {
	return entity.Announcement{ID: "malformed-1", Payload: []byte("not protobuf")}
}

// attempts is a Transactor whose Attempt runs fn at once; the database tests
// cover what it undoes.
type attempts struct{ usecase.Transactor }

func (attempts) Attempt(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }
