package rdb_test

import (
	"context"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/testutil/dbproxy"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// topFixture builds the concerts ListTop counts: Verified artists, venues in
// Japan, Korea and Taiwan, and concerts of one discovered series, each on a
// day of its own so no two share a venue slot.
type topFixture struct {
	*visibilityFixture
	repo            *rdb.ArtistRepository
	series          string
	jp, kr, tw      string
	nextUpcomingDay int
}

func newTopFixture(t *testing.T, db *rdb.Database) *topFixture {
	t.Helper()
	f := newVisibilityFixture(t, db)
	return &topFixture{
		visibilityFixture: f,
		repo:              rdb.NewArtistRepository(db, testAnnouncer),
		series:            f.discoveredSeries(),
		jp:                f.venue("JP-13", nil, nil),
		kr:                f.venue("KR-11", nil, nil),
		tw:                f.venue("TW-TPE", nil, nil),
		nextUpcomingDay:   1,
	}
}

// offered inserts an artist offered to fans: Verified, activity not ended.
func (f *topFixture) offered() string {
	f.t.Helper()
	id := f.artist()
	f.exec(`UPDATE artists SET mbid_status = 'verified' WHERE id = $1`, id)
	return id
}

// upcoming adds n discovered concerts of the artist at the venue, each on a
// later day than every concert before it.
func (f *topFixture) upcoming(artistID, venueID string, n int) {
	f.t.Helper()
	for range n {
		f.event(f.series, venueID, f.nextUpcomingDay, "", artistID)
		f.nextUpcomingDay++
	}
}

func (f *topFixture) listTop(country string, limit int32) []string {
	f.t.Helper()
	artists, err := f.repo.ListTop(f.ctx, country, limit)
	require.NoError(f.t, err)
	ids := make([]string, len(artists))
	for i, a := range artists {
		ids[i] = a.ID
	}
	return ids
}

func TestArtistRepository_ListTop(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	t.Run("Country with concerts", func(t *testing.T) {
		// @spec components/entity/artist/list-top "Country with concerts"
		f := newTopFixture(t, db)
		a, b, c, d := f.offered(), f.offered(), f.offered(), f.offered()
		f.upcoming(a, f.jp, 4)
		f.upcoming(b, f.jp, 2)
		f.upcoming(c, f.jp, 1)
		f.upcoming(d, f.kr, 5)

		assert.Equal(t, []string{a, b, c}, f.listTop("Japan", 3))
	})

	t.Run("Country with too few artists", func(t *testing.T) {
		// @spec components/entity/artist/list-top "Country with too few artists"
		f := newTopFixture(t, db)
		a, d, e := f.offered(), f.offered(), f.offered()
		f.upcoming(a, f.jp, 1)
		f.upcoming(d, f.kr, 5)
		f.upcoming(e, f.tw, 2)

		assert.Equal(t, []string{a, d, e}, f.listTop("Japan", 3))
	})

	t.Run("Country not given", func(t *testing.T) {
		// @spec components/entity/artist/list-top "Country not given"
		f := newTopFixture(t, db)
		a, d, e := f.offered(), f.offered(), f.offered()
		f.upcoming(a, f.jp, 1)
		f.upcoming(d, f.kr, 5)
		f.upcoming(e, f.tw, 2)
		f.upcoming(e, f.jp, 1)

		assert.Equal(t, []string{d, e, a}, f.listTop("", 0))
	})

	t.Run("Country name that is not an ISO short name", func(t *testing.T) {
		// @spec components/entity/artist/list-top "Country name that is not an ISO short name"
		f := newTopFixture(t, db)
		a, d := f.offered(), f.offered()
		f.upcoming(a, f.jp, 3)
		f.upcoming(d, f.kr, 1)

		assert.Equal(t, []string{d, a}, f.listTop("South Korea", 0))
	})

	t.Run("Artists not offered to fans", func(t *testing.T) {
		// @spec components/entity/artist/list-top "Artists not offered to fans"
		f := newTopFixture(t, db)
		a, b, c, e := f.artist(), f.offered(), f.offered(), f.offered()
		f.exec(`UPDATE artists SET activity_ended = true WHERE id = $1`, b)
		f.upcoming(a, f.jp, 4)
		f.upcoming(b, f.jp, 3)
		f.upcoming(c, f.jp, 2)
		f.upcoming(e, f.jp, 1)

		assert.Equal(t, []string{c, e}, f.listTop("Japan", 2))
	})

	t.Run("Country not recognized", func(t *testing.T) {
		// @spec components/entity/artist/list-top "Country not recognized"
		f := newTopFixture(t, db)
		a, d, e := f.offered(), f.offered(), f.offered()
		f.upcoming(a, f.jp, 3)
		f.upcoming(d, f.kr, 2)
		f.upcoming(e, f.tw, 1)

		assert.Equal(t, f.listTop("", 0), f.listTop("Atlantis", 0))
		assert.Equal(t, []string{a, d, e}, f.listTop("Atlantis", 0))
	})

	t.Run("Past and cancelled concerts", func(t *testing.T) {
		// @spec components/entity/artist/list-top "Past and cancelled concerts"
		f := newTopFixture(t, db)
		x, y := f.offered(), f.offered()
		f.event(f.series, f.jp, -1, "", x)
		cancelled := f.firstPartySeries(entity.SeriesVisibilityPublic)
		f.event(cancelled, f.jp, 30, "CANCELLED", x)
		f.event(cancelled, f.jp, 31, "CANCELLED", x)
		f.upcoming(x, f.kr, 1)
		f.upcoming(y, f.jp, 1)

		assert.Equal(t, []string{y, x}, f.listTop("Japan", 0), "x has no upcoming concert in Japan")
	})

	t.Run("Draft event", func(t *testing.T) {
		// @spec components/entity/artist/list-top "Draft event"
		f := newTopFixture(t, db)
		x, y := f.offered(), f.offered()
		draft := f.firstPartySeries(entity.SeriesVisibilityPublic)
		f.event(draft, f.jp, 30, "DRAFT", x)
		f.event(draft, f.jp, 31, "DRAFT", x)
		f.upcoming(x, f.kr, 1)
		f.upcoming(y, f.jp, 1)

		assert.Equal(t, []string{y, x}, f.listTop("Japan", 0), "x has no concert in Japan")
	})

	t.Run("No concert at all", func(t *testing.T) {
		// @spec components/entity/artist/list-top "No concert at all"
		f := newTopFixture(t, db)
		f.offered()

		got, err := f.repo.ListTop(f.ctx, "Japan", 0)
		require.NoError(t, err)
		assert.NotNil(t, got)
		assert.Empty(t, got)
	})

	t.Run("A limit of 0 means 50", func(t *testing.T) {
		f := newTopFixture(t, db)
		for range 51 {
			f.upcoming(f.offered(), f.jp, 1)
		}

		assert.Len(t, f.listTop("Japan", 0), 50)
	})
}

// @spec components/entity/artist/list-top "Store unreachable"
func TestArtistRepository_ListTop_StoreUnreachable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clone := testutil.NewDatabase(t)

	proxy := dbproxy.Start(t, clone.Port)
	through := clone
	through.Port = proxy.Port()
	repo := rdb.NewArtistRepository(openTestDB(t, through, 2), testAnnouncer)
	_, err := repo.ListTop(ctx, "Japan", 0)
	require.NoError(t, err, "the store is reached through the proxy before it stops")

	proxy.Stop()

	// The first calls use the connections the stop broke; later ones fail to
	// connect.
	for range 4 {
		_, err = repo.ListTop(ctx, "Japan", 0)
		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	}
}
