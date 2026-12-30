package usecase

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"golang.org/x/sync/singleflight"

	"github.com/liverty-music/backend/internal/entity"
)

const (
	// TopArtistsReuse is how long ArtistUseCase.ListTop answers from one read.
	// The list is the same for every caller of a country, and its query is the
	// heaviest read of a guest's visit.
	TopArtistsReuse = 30 * time.Second
	// topArtistsReadTimeout bounds the read that callers share.
	topArtistsReadTimeout = 10 * time.Second
)

// topArtistsReads keeps the last read of the top artists for each country
// name ListTop recognizes, and one for none, so its size does not follow what
// callers send. The zero value is ready to use.
type topArtistsReads struct {
	reads singleflight.Group

	mu   sync.Mutex
	kept map[string]topArtistsRead
}

// topArtistsRead is one read and when it was sent.
type topArtistsRead struct {
	artists  []*entity.Artist
	sendTime time.Time
}

// of returns the artists of a read for country that was sent less than
// TopArtistsReuse ago, calling read when there is none. Calls made while a
// read is under way share it; a failed read is not kept. The read does not end
// with the call that started it, and a call whose own time ends stops waiting.
// The returned slice is shared: the caller must not write to it.
//
// # Possible errors
//
//   - DeadlineExceeded: ctx's time ended while the read went on.
//   - Any error of read.
func (t *topArtistsReads) of(ctx context.Context, country string, now Clock, read func(context.Context) ([]*entity.Artist, error)) ([]*entity.Artist, error) {
	if artists, ok := t.fresh(country, now()); ok {
		return artists, nil
	}

	done := t.reads.DoChan(country, func() (any, error) {
		// A read may have ended since the look above.
		if artists, ok := t.fresh(country, now()); ok {
			return artists, nil
		}
		// One caller's end must not fail the others sharing the read.
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), topArtistsReadTimeout)
		defer cancel()
		sendTime := now()
		artists, err := read(readCtx)
		if err != nil {
			return nil, err
		}
		t.keep(country, topArtistsRead{artists: artists, sendTime: sendTime})
		return artists, nil
	})

	select {
	case r := <-done:
		if r.Err != nil {
			return nil, r.Err
		}
		return r.Val.([]*entity.Artist), nil
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, apperr.Wrap(ctx.Err(), codes.DeadlineExceeded, "the call's time ended while the top artists were read")
		}
		// The RPC interceptor answers a caller that left (cf. rdb toAppErr).
		return nil, ctx.Err()
	}
}

func (t *topArtistsReads) fresh(country string, now time.Time) ([]*entity.Artist, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, ok := t.kept[country]
	if !ok || now.Sub(r.sendTime) >= TopArtistsReuse {
		return nil, false
	}
	return r.artists, true
}

func (t *topArtistsReads) keep(country string, r topArtistsRead) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.kept == nil {
		t.kept = make(map[string]topArtistsRead)
	}
	t.kept[country] = r
}
