package entity_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/liverty-music/backend/internal/entity"
)

// dumpBuilder makes a listening dump whose artists are named by short strings
// used as their MBIDs.
type dumpBuilder struct {
	dump    entity.ListeningDump
	artists map[string]int32
}

// listener adds a listener who played each artist as often as given, the
// artists in the order given, which is most played first.
func (b *dumpBuilder) listener(plays ...play) {
	var listener []entity.ArtistPlay
	for _, p := range plays {
		if b.artists == nil {
			b.artists = map[string]int32{}
		}
		i, ok := b.artists[p.artist]
		if !ok {
			i = int32(len(b.dump.ArtistMBIDs))
			b.artists[p.artist] = i
			b.dump.ArtistMBIDs = append(b.dump.ArtistMBIDs, p.artist)
		}
		listener = append(listener, entity.ArtistPlay{Artist: i, Plays: p.n})
	}
	b.dump.Listeners = append(b.dump.Listeners, listener)
}

// listeners adds n listeners who each played the artists 10 times.
func (b *dumpBuilder) listeners(n int, artists ...string) {
	plays := make([]play, len(artists))
	for i, a := range artists {
		plays[i] = play{artist: a, n: 10}
	}
	for range n {
		b.listener(plays...)
	}
}

type play struct {
	artist string
	n      int32
}

// similarOf returns the list of the artist, and whether it has one.
func similarOf(lists []entity.SimilarArtists, artist string) ([]string, bool) {
	i := slices.IndexFunc(lists, func(s entity.SimilarArtists) bool { return s.MBID == artist })
	if i < 0 {
		return nil, false
	}
	return lists[i].SimilarMBIDs, true
}

func TestRankSimilar(t *testing.T) {
	t.Parallel()

	// @spec components/entity/artist/rank-similar "Played four times"
	t.Run("Played four times", func(t *testing.T) {
		t.Parallel()
		var b dumpBuilder
		b.listeners(4, "x", "y")
		b.listener(play{"y", 10}, play{"x", 4})

		lists := entity.RankSimilar(&b.dump)

		_, listed := similarOf(lists, "x")
		assert.False(t, listed, "x has 4 listeners: the person who played it 4 times is not one")
		_, listed = similarOf(lists, "y")
		assert.True(t, listed, "y has 5 listeners")
	})

	t.Run("played five times", func(t *testing.T) {
		t.Parallel()
		var b dumpBuilder
		b.listeners(4, "x", "y")
		b.listener(play{"y", 10}, play{"x", 5})

		similar, listed := similarOf(entity.RankSimilar(&b.dump), "x")

		assert.True(t, listed)
		assert.Equal(t, []string{"y"}, similar)
	})

	// @spec components/entity/artist/rank-similar "Outside the most played"
	t.Run("Outside the most played", func(t *testing.T) {
		t.Parallel()
		var b dumpBuilder
		b.listeners(4, "x", "y")
		var plays []play
		for i := range 300 {
			plays = append(plays, play{fmt.Sprintf("other%03d", i), 100})
		}
		b.listener(append(plays, play{"x", 20})...)

		lists := entity.RankSimilar(&b.dump)

		_, listed := similarOf(lists, "x")
		assert.False(t, listed, "x has 4 listeners: it is the 301st artist of the fifth person")
		_, listed = similarOf(lists, "other000")
		assert.False(t, listed, "one listener is too few")
	})

	// @spec components/entity/artist/rank-similar "Close artist before a famous one"
	t.Run("Close artist before a famous one", func(t *testing.T) {
		t.Parallel()
		var b dumpBuilder
		// A has 169 listeners, B 27 of which 22 listen to A, C 19,025 of which
		// 83 listen to A.
		b.listeners(22, "a", "b")
		b.listeners(83, "a", "c")
		b.listeners(169-22-83, "a")
		b.listeners(27-22, "b")
		b.listeners(19025-83, "c")

		similar, _ := similarOf(entity.RankSimilar(&b.dump), "a")

		assert.Equal(t, []string{"b", "c"}, similar)
	})

	// @spec components/entity/artist/rank-similar "Few shared listeners"
	t.Run("Few shared listeners", func(t *testing.T) {
		t.Parallel()
		var b dumpBuilder
		b.listeners(2, "a", "b")
		b.listeners(3, "a")
		b.listeners(3, "b")

		lists := entity.RankSimilar(&b.dump)

		similar, listed := similarOf(lists, "a")
		assert.True(t, listed)
		assert.Empty(t, similar)
		similar, listed = similarOf(lists, "b")
		assert.True(t, listed)
		assert.Empty(t, similar)
	})

	// @spec components/entity/artist/rank-similar "Artist with few listeners"
	t.Run("Artist with few listeners", func(t *testing.T) {
		t.Parallel()
		var b dumpBuilder
		b.listeners(4, "rare", "common")
		b.listeners(1, "common")

		lists := entity.RankSimilar(&b.dump)

		_, listed := similarOf(lists, "rare")
		assert.False(t, listed)
		similar, _ := similarOf(lists, "common")
		assert.Equal(t, []string{"rare"}, similar, "an artist with few listeners can still be listed")
	})

	// @spec components/entity/artist/rank-similar "More than 100 similar artists"
	t.Run("More than 100 similar artists", func(t *testing.T) {
		t.Parallel()
		var b dumpBuilder
		// 140 artists share 3 listeners with "a"; the higher the number, the
		// more other listeners an artist has, so the lower its score.
		for i := range 140 {
			other := fmt.Sprintf("other%03d", i)
			b.listeners(3, "a", other)
			b.listeners(i, other)
		}

		similar, _ := similarOf(entity.RankSimilar(&b.dump), "a")

		want := make([]string, 100)
		for i := range want {
			want[i] = fmt.Sprintf("other%03d", i)
		}
		assert.Equal(t, want, similar)
	})

	t.Run("the 100 highest are kept whatever order they are met in", func(t *testing.T) {
		t.Parallel()
		var b dumpBuilder
		for i := range 140 {
			other := fmt.Sprintf("other%03d", i)
			b.listeners(3, "a", other)
			b.listeners(139-i, other)
		}

		similar, _ := similarOf(entity.RankSimilar(&b.dump), "a")

		want := make([]string, 100)
		for i := range want {
			want[i] = fmt.Sprintf("other%03d", 139-i)
		}
		assert.Equal(t, want, similar)
	})

	// @spec components/entity/artist/rank-similar "Equal scores"
	t.Run("Equal scores", func(t *testing.T) {
		t.Parallel()
		var b dumpBuilder
		// "a" has 10 listeners. "few" shares 3 of them and has 10 listeners:
		// 3 / (10 + 20) = 0.1. "many" shares 6 and has 160 listeners:
		// 6 / (40 + 20) = 0.1. "also" has the numbers of "few".
		b.listeners(3, "a", "few")
		b.listeners(3, "a", "also")
		b.listeners(4, "a")
		b.listeners(7, "few")
		b.listeners(7, "also")
		// "many" shares 6 of the 10 listeners of "a", all of them listeners
		// above.
		for i := range 6 {
			b.dump.Listeners[i] = append(b.dump.Listeners[i], entity.ArtistPlay{Artist: int32(len(b.dump.ArtistMBIDs)), Plays: 10})
		}
		b.dump.ArtistMBIDs = append(b.dump.ArtistMBIDs, "many")
		for range 154 {
			b.dump.Listeners = append(b.dump.Listeners, []entity.ArtistPlay{{Artist: int32(len(b.dump.ArtistMBIDs) - 1), Plays: 10}})
		}

		similar, _ := similarOf(entity.RankSimilar(&b.dump), "a")

		assert.Equal(t, []string{"many", "also", "few"}, similar, strings.Join(similar, " "))
	})

	t.Run("lists are ordered by MBID and never hold the artist itself", func(t *testing.T) {
		t.Parallel()
		var b dumpBuilder
		b.listeners(5, "c", "a", "b")

		lists := entity.RankSimilar(&b.dump)

		assert.Equal(t, []entity.SimilarArtists{
			{MBID: "a", SimilarMBIDs: []string{"b", "c"}},
			{MBID: "b", SimilarMBIDs: []string{"a", "c"}},
			{MBID: "c", SimilarMBIDs: []string{"a", "b"}},
		}, lists)
	})
}
