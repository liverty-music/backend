package listenbrainzdump

import (
	"archive/tar"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
)

const (
	// statisticsMember is where the all-time artist statistics are in the
	// statistics archive, below its top directory: one JSON document a line,
	// one line a listener.
	statisticsMember = "/lbdump/statistics/artists_all_time.jsonl"

	// maxWindow is the largest zstd window the archive may ask for; the dumps
	// use 4 MiB.
	maxWindow = 128 << 20
)

// errStalled is the cause of a download cancelled because the site sent
// nothing for too long.
var errStalled = errors.New("the download site stopped sending")

// statisticsLine is one line of the all-time artist statistics. It holds more
// than is read here, the listener's id included, which is deliberately not
// decoded.
type statisticsLine struct {
	Data []statisticsEntry `json:"data"`
}

// statisticsEntry is one artist a listener played.
type statisticsEntry struct {
	// ArtistMBID is empty when the service could not match the artist.
	ArtistMBID  string `json:"artist_mbid"`
	ListenCount int64  `json:"listen_count"`
}

// stallReader cancels the download when one read of the body waits longer than
// the timeout. The time between reads, spent on parsing, does not count.
type stallReader struct {
	r       io.Reader
	timer   *time.Timer
	timeout time.Duration
}

func (r *stallReader) Read(p []byte) (int, error) {
	r.timer.Reset(r.timeout)
	defer r.timer.Stop()
	return r.r.Read(p)
}

// ReadListeningDump implements [entity.ListeningDumpSource].
func (s *Source) ReadListeningDump(ctx context.Context, dumpID string) (*entity.ListeningDump, error) {
	if !dumpIDPattern.MatchString(dumpID) {
		return nil, apperr.New(codes.InvalidArgument, "not a listening dump identifier", slog.String("dump_id", dumpID))
	}
	dirs, err := s.listDumps(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(dirs, func(d dumpDir) bool { return d.dumpID == dumpID })
	if i < 0 {
		return nil, apperr.New(codes.NotFound, "the listening service lists no such listening dump", slog.String("dump_id", dumpID))
	}

	// The download is cancelled, which closes its stream, as soon as the
	// statistics end: the rest of the archive is never asked for.
	downloadCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(s.stallTimeout, func() { cancel(errStalled) })
	defer timer.Stop()

	resp, err := s.open(downloadCtx, dirs[i].name+"/"+statisticsArchive(dumpID))
	if err != nil {
		if errors.Is(context.Cause(downloadCtx), errStalled) {
			return nil, downloadFailure(errStalled, dumpID)
		}
		return nil, err
	}
	timer.Stop()
	defer func() {
		cancel(nil)
		_ = resp.Body.Close()
		s.client.CloseIdleConnections()
	}()

	body := &readError{r: &stallReader{r: resp.Body, timer: timer, timeout: s.stallTimeout}}
	dump, err := readStatistics(body, dumpID)
	if err == nil {
		return dump, nil
	}
	// Whatever the parser saw, a download that stopped is why it failed.
	switch {
	case ctx.Err() != nil:
		return nil, downloadFailure(ctx.Err(), dumpID)
	case errors.Is(context.Cause(downloadCtx), errStalled):
		return nil, downloadFailure(errStalled, dumpID)
	case body.err != nil:
		return nil, downloadFailure(body.err, dumpID)
	case errors.Is(err, io.ErrUnexpectedEOF):
		return nil, downloadFailure(err, dumpID)
	}
	return nil, apperr.Wrap(err, codes.FailedPrecondition,
		"the listening dump is not in the form this release reads", slog.String("dump_id", dumpID))
}

// readStatistics reads the statistics archive up to the end of the all-time
// artist statistics.
func readStatistics(r io.Reader, dumpID string) (*entity.ListeningDump, error) {
	// One decoder without read-ahead goroutines: the download stops where the
	// parser stops.
	decoder, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(maxWindow))
	if err != nil {
		return nil, err
	}
	defer decoder.Close()

	archive := tar.NewReader(decoder)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the archive holds no all-time artist statistics")
		}
		if err != nil {
			return nil, err
		}
		if header.Typeflag == tar.TypeReg && strings.HasSuffix(header.Name, statisticsMember) {
			// The tar reader fails with io.ErrUnexpectedEOF when the member is
			// shorter than its header announces.
			return parseStatistics(archive, dumpID)
		}
	}
}

// parseStatistics reads the lines of the all-time artist statistics.
func parseStatistics(r io.Reader, dumpID string) (*entity.ListeningDump, error) {
	p := newDumpBuilder(dumpID)
	lines := bufio.NewReaderSize(r, 1<<20)
	var long []byte
	for {
		chunk, err := lines.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			long = append(long, chunk...)
			continue
		}
		// A line cut off by a failed read is not parsed: the failure is what
		// is reported.
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		line := chunk
		if len(long) > 0 {
			long = append(long, chunk...)
			line = long
		}
		if len(line) > 0 {
			if perr := p.add(line); perr != nil {
				return nil, perr
			}
		}
		long = long[:0]
		if err != nil {
			return p.build()
		}
	}
}

// dumpBuilder collects the listeners of a dump.
type dumpBuilder struct {
	dump *entity.ListeningDump
	// artists maps a canonical MBID to its index in dump.ArtistMBIDs.
	artists map[string]int32
	// position holds, for each artist, one more than its place in plays; 0
	// when the listener being read has not played it.
	position []int32
	plays    []entity.ArtistPlay
}

func newDumpBuilder(dumpID string) *dumpBuilder {
	return &dumpBuilder{
		dump:    &entity.ListeningDump{ID: dumpID},
		artists: map[string]int32{},
	}
}

// add reads one listener's line.
func (b *dumpBuilder) add(line []byte) error {
	var listener statisticsLine
	if err := json.Unmarshal(line, &listener); err != nil {
		return err
	}
	if listener.Data == nil {
		return errors.New("a line has no data")
	}

	b.plays = b.plays[:0]
	for _, e := range listener.Data {
		if e.ListenCount < 1 {
			return errors.New("an entry has no listen_count")
		}
		if e.ArtistMBID == "" {
			continue
		}
		artist, err := b.artist(e.ArtistMBID)
		if err != nil {
			return err
		}
		if at := b.position[artist]; at > 0 {
			b.plays[at-1].Plays = addPlays(b.plays[at-1].Plays, e.ListenCount)
			continue
		}
		b.plays = append(b.plays, entity.ArtistPlay{Artist: artist, Plays: addPlays(0, e.ListenCount)})
		b.position[artist] = int32(len(b.plays))
	}
	for _, p := range b.plays {
		b.position[p.Artist] = 0
	}

	mostFirst := func(x, y entity.ArtistPlay) int { return int(y.Plays) - int(x.Plays) }
	if !slices.IsSortedFunc(b.plays, mostFirst) {
		slices.SortStableFunc(b.plays, mostFirst)
	}
	b.dump.Listeners = append(b.dump.Listeners, slices.Clone(b.plays))
	return nil
}

// artist returns the index of the artist with the MBID.
func (b *dumpBuilder) artist(mbid string) (int32, error) {
	if i, ok := b.artists[mbid]; ok {
		return i, nil
	}
	id, err := uuid.Parse(mbid)
	if err != nil {
		return 0, errors.New("an artist_mbid is not a UUID")
	}
	canonical := id.String()
	if i, ok := b.artists[canonical]; ok {
		return i, nil
	}
	i := int32(len(b.dump.ArtistMBIDs))
	b.artists[canonical] = i
	b.dump.ArtistMBIDs = append(b.dump.ArtistMBIDs, canonical)
	b.position = append(b.position, 0)
	return i, nil
}

// build returns the dump read. Statistics that name no artist by MBID at all
// are in another form, such as with the field renamed.
func (b *dumpBuilder) build() (*entity.ListeningDump, error) {
	if len(b.dump.ArtistMBIDs) == 0 {
		return nil, errors.New("the statistics name no artist by MBID")
	}
	return b.dump, nil
}

// addPlays adds n plays to have, stopping at the largest number held.
func addPlays(have int32, n int64) int32 {
	return int32(min(int64(have)+min(n, math.MaxInt32), math.MaxInt32))
}
