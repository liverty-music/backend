package entity

import (
	"cmp"
	"math"
	"slices"
	"strings"
)

// The rules of [RankSimilar]. A change of one takes effect with the next
// listening dump.
const (
	// similarMinPlays is how often a person must have played an artist to
	// count as its listener.
	similarMinPlays = 5
	// similarMostPlayed is how many of a person's most played artists count.
	similarMostPlayed = 300
	// similarMinListeners is how many listeners an artist needs to get a list.
	similarMinListeners = 5
	// similarMinShared is how many listeners two artists must share to be
	// similar.
	similarMinShared = 3
	// similarSmoothing keeps two artists with a handful of common listeners
	// from scoring high.
	similarSmoothing = 20
	// similarMaxListed is the length of the longest list.
	similarMaxListed = 100
)

// SimilarArtists are the artists similar to one artist.
type SimilarArtists struct {
	// MBID is the artist's MBID.
	MBID string
	// SimilarMBIDs are the MBIDs of its similar artists, most similar first.
	SimilarMBIDs []string
}

// similarCandidate is one artist that may be listed for another.
type similarCandidate struct {
	artist int32
	shared int32
	score  float64
}

// RankSimilar works out which artists are similar to each artist of the dump:
// two artists are similar when the same people listen to both, and an artist
// everybody listens to counts for less.
//
// A person is a listener of an artist when they played it at least 5 times and
// it is among the 300 artists they played most. Every artist with at least 5
// listeners gets a list of the artists that share at least 3 listeners with
// it, highest score first, at most 100, never the artist itself; an artist
// with fewer listeners gets none. The score of B for A is the number of
// listeners A and B share divided by sqrt(listeners of A × listeners of B)
// plus 20; equal scores are ordered by more shared listeners, then by MBID.
//
// The result is ordered by MBID.
func RankSimilar(dump *ListeningDump) []SimilarArtists {
	r := newSimilarRanking(dump)
	var listed []int32
	for a := range dump.ArtistMBIDs {
		if r.listenerCount(int32(a)) >= similarMinListeners {
			listed = append(listed, int32(a))
		}
	}
	slices.SortFunc(listed, func(a, b int32) int {
		return strings.Compare(dump.ArtistMBIDs[a], dump.ArtistMBIDs[b])
	})

	result := make([]SimilarArtists, len(listed))
	for i, a := range listed {
		result[i] = SimilarArtists{MBID: dump.ArtistMBIDs[a], SimilarMBIDs: r.similarTo(a)}
	}
	return result
}

// similarRanking is who listens to what under the rule of [RankSimilar], in
// both directions, and the space one list is worked out in.
type similarRanking struct {
	mbids []string
	// kept holds, for each listener, the artists they are a listener of.
	kept [][]ArtistPlay
	// listeners[starts[a]:starts[a+1]] are the listeners of artist a.
	listeners []int32
	starts    []int

	// shared counts, for each artist, the listeners it shares with the artist
	// being ranked; touched are the artists counted.
	shared     []int32
	touched    []int32
	candidates []similarCandidate
}

func newSimilarRanking(dump *ListeningDump) *similarRanking {
	r := &similarRanking{
		mbids:  dump.ArtistMBIDs,
		kept:   make([][]ArtistPlay, len(dump.Listeners)),
		starts: make([]int, len(dump.ArtistMBIDs)+1),
		shared: make([]int32, len(dump.ArtistMBIDs)),
	}
	for i, plays := range dump.Listeners {
		r.kept[i] = listenedEnough(plays)
		for _, p := range r.kept[i] {
			r.starts[p.Artist+1]++
		}
	}
	for a := range dump.ArtistMBIDs {
		r.starts[a+1] += r.starts[a]
	}
	r.listeners = make([]int32, r.starts[len(dump.ArtistMBIDs)])
	next := slices.Clone(r.starts)
	for i, plays := range r.kept {
		for _, p := range plays {
			r.listeners[next[p.Artist]] = int32(i)
			next[p.Artist]++
		}
	}
	return r
}

// listenedEnough returns the plays that make a person a listener: a prefix of
// their plays, which are most played first.
func listenedEnough(plays []ArtistPlay) []ArtistPlay {
	top := plays[:min(len(plays), similarMostPlayed)]
	n := 0
	for n < len(top) && top[n].Plays >= similarMinPlays {
		n++
	}
	return top[:n]
}

// listenerCount is the number of listeners of artist a.
func (r *similarRanking) listenerCount(a int32) int {
	return r.starts[a+1] - r.starts[a]
}

// similarTo returns the MBIDs of the artists similar to artist a, most similar
// first.
func (r *similarRanking) similarTo(a int32) []string {
	r.touched = r.touched[:0]
	for _, l := range r.listeners[r.starts[a]:r.starts[a+1]] {
		for _, p := range r.kept[l] {
			if r.shared[p.Artist] == 0 {
				r.touched = append(r.touched, p.Artist)
			}
			r.shared[p.Artist]++
		}
	}

	r.candidates = r.candidates[:0]
	for _, b := range r.touched {
		n := r.shared[b]
		r.shared[b] = 0
		if b == a || n < similarMinShared {
			continue
		}
		c := similarCandidate{
			artist: b,
			shared: n,
			score:  float64(n) / (math.Sqrt(float64(r.listenerCount(a))*float64(r.listenerCount(b))) + similarSmoothing),
		}
		r.candidates = keepBest(r.candidates, c, similarMaxListed, r.compare)
	}
	slices.SortFunc(r.candidates, r.compare)

	similar := make([]string, len(r.candidates))
	for i, c := range r.candidates {
		similar[i] = r.mbids[c.artist]
	}
	return similar
}

// compare orders two candidates, the more similar one first.
func (r *similarRanking) compare(x, y similarCandidate) int {
	if c := cmp.Compare(y.score, x.score); c != 0 {
		return c
	}
	if c := cmp.Compare(y.shared, x.shared); c != 0 {
		return c
	}
	return strings.Compare(r.mbids[x.artist], r.mbids[y.artist])
}

// keepBest adds c to best, which holds the at most limit best candidates seen
// so far as a heap with the worst of them first, so that the many candidates
// of a famous artist need not all be sorted.
func keepBest(best []similarCandidate, c similarCandidate, limit int, better func(x, y similarCandidate) int) []similarCandidate {
	if len(best) < limit {
		best = append(best, c)
		for i := len(best) - 1; i > 0; {
			parent := (i - 1) / 2
			if better(best[i], best[parent]) <= 0 {
				break
			}
			best[i], best[parent] = best[parent], best[i]
			i = parent
		}
		return best
	}
	if better(c, best[0]) >= 0 {
		return best
	}
	best[0] = c
	for i := 0; ; {
		worst := i
		for _, child := range [2]int{2*i + 1, 2*i + 2} {
			if child < len(best) && better(best[child], best[worst]) > 0 {
				worst = child
			}
		}
		if worst == i {
			return best
		}
		best[i], best[worst] = best[worst], best[i]
		i = worst
	}
}
