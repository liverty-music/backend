package rdb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
)

// CatalogArtistRepository implements entity.CatalogArtistRepository, and the
// ports that read the copy, over schema musicbrainz and the tables derived
// from it in schema app.
type CatalogArtistRepository struct {
	db *Database
	// chunkSize is the number of artists one transaction of a first import
	// writes.
	chunkSize int
}

var _ entity.CatalogArtistRepository = (*CatalogArtistRepository)(nil)

// NewCatalogArtistRepository creates the repository of the copy of the music
// catalog.
func NewCatalogArtistRepository(db *Database) *CatalogArtistRepository {
	return &CatalogArtistRepository{db: db, chunkSize: catalogFirstImportChunk}
}

const (
	// catalogSyncLockKey serialises Syncs: two runs of the import cannot
	// write the copy at the same time.
	catalogSyncLockKey = 7105336101

	// catalogFirstImportChunk is the number of artists one transaction of a
	// first import writes, with their rows in every table.
	catalogFirstImportChunk = 20000

	// catalogDeleteBatch is the number of artists one delete statement
	// removes, so a statement stays small on the shared core.
	catalogDeleteBatch = 5000

	getAppliedDumpQuery = `SELECT dump_id, markets, artist_count FROM musicbrainz.dump_state`

	catalogFingerprintsQuery = `SELECT mbid, fingerprint FROM musicbrainz.artists`
	catalogRedirectsQuery    = `SELECT merged_mbid, mbid FROM musicbrainz.artist_redirects`

	upsertDumpStateQuery = `
		INSERT INTO musicbrainz.dump_state (singleton, dump_id, markets, artist_count)
		VALUES (true, $1, $2, $3)
		ON CONFLICT (singleton) DO UPDATE
		SET dump_id = EXCLUDED.dump_id, markets = EXCLUDED.markets, artist_count = EXCLUDED.artist_count
	`
)

// GetAppliedDump implements [entity.CatalogArtistRepository].
func (r *CatalogArtistRepository) GetAppliedDump(ctx context.Context) (*entity.AppliedCatalogDump, error) {
	return appliedDumpOf(ctx, r.db.Pool)
}

// appliedDumpOf reads the applied dump through q; nil when none was applied.
func appliedDumpOf(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (*entity.AppliedCatalogDump, error) {
	var (
		id      string
		markets []string
		count   int64
	)
	err := q.QueryRow(ctx, getAppliedDumpQuery).Scan(&id, &markets, &count)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, toAppErr(err, "failed to read the applied dump")
	}
	parsed, err := entity.ParseMarkets(strings.Join(markets, ","))
	if err != nil {
		return nil, apperr.Wrap(err, codes.Internal, "the applied dump records unreadable markets")
	}
	return &entity.AppliedCatalogDump{ID: id, Markets: parsed, ArtistCount: count}, nil
}

// Sync implements [entity.CatalogArtistRepository].
//
// It reads the fingerprint of every artist in the copy and works out outside
// the database which artists are new, changed or gone. A copy that holds a
// dump is brought in line in one transaction (removes the changed and gone
// artists with their rows, copies in the new and changed ones), so MVCC gives a
// reader the copy before or after and nothing is renamed or swapped, which
// keeps a reader's prepared statements valid.
//
// A copy that holds no dump is filled in chunks, each a transaction of its
// own, and a last transaction records the dump: the shared database is too
// slow to write the whole catalog in one transaction (see the design of
// OpenSpec change mirror-musicbrainz-catalog, D2). A run that stops part way is
// continued by the next one, which finds the artists already written by their
// fingerprint.
func (r *CatalogArtistRepository) Sync(ctx context.Context, dumpID string, markets []entity.Market, artists []entity.MarketedCatalogArtist, redirects []entity.CatalogRedirect) (entity.CatalogSyncResult, error) {
	// One connection, with the lock of its session, serves the whole run: a
	// second run waits here and then diffs the copy as the first left it. The
	// same connection runs every transaction, because a first import takes
	// several and the pool of a job may hold one connection only.
	conn, err := r.db.Pool.Raw().Acquire(ctx)
	if err != nil {
		return entity.CatalogSyncResult{}, toAppErr(err, "failed to connect for the catalog sync")
	}
	defer releaseCatalogSyncConn(ctx, conn)
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, catalogSyncLockKey); err != nil {
		return entity.CatalogSyncResult{}, toAppErr(err, "failed to lock the catalog sync")
	}

	applied, err := appliedDumpOf(ctx, conn)
	if err != nil {
		return entity.CatalogSyncResult{}, err
	}
	finish := func(tx pgx.Tx, gone []string) error {
		return finishCatalogSync(ctx, tx, dumpID, markets, len(artists), gone, redirects)
	}
	if applied == nil {
		return r.syncFirstImport(ctx, conn, dumpID, artists, finish)
	}

	var result entity.CatalogSyncResult
	err = r.inTx(ctx, conn, dumpID, func(tx pgx.Tx) error {
		existing, err := readFingerprints(ctx, tx)
		if err != nil {
			return err
		}
		var writes []catalogWrite
		var gone []string
		writes, gone, result = diffCatalog(existing, artists)
		if err := writeCatalogArtists(ctx, tx, artists, writes); err != nil {
			return err
		}
		return finish(tx, gone)
	})
	if err != nil {
		return entity.CatalogSyncResult{}, err
	}
	return result, nil
}

// syncFirstImport fills a copy that holds no dump, chunk by chunk, and ends
// with the transaction that finish makes.
func (r *CatalogArtistRepository) syncFirstImport(ctx context.Context, conn *pgxpool.Conn, dumpID string, artists []entity.MarketedCatalogArtist, finish func(pgx.Tx, []string) error) (entity.CatalogSyncResult, error) {
	existing, err := readFingerprints(ctx, conn)
	if err != nil {
		return entity.CatalogSyncResult{}, err
	}
	writes, gone, result := diffCatalog(existing, artists)
	for chunk := range slices.Chunk(writes, r.chunkSize) {
		if err := r.inTx(ctx, conn, dumpID, func(tx pgx.Tx) error {
			return writeCatalogArtists(ctx, tx, artists, chunk)
		}); err != nil {
			return entity.CatalogSyncResult{}, err
		}
	}
	if err := r.inTx(ctx, conn, dumpID, func(tx pgx.Tx) error { return finish(tx, gone) }); err != nil {
		return entity.CatalogSyncResult{}, err
	}
	return result, nil
}

// inTx runs fn in a transaction on conn, whose session holds the lock of the
// catalog sync, refuses a dump older than the one the copy holds, and commits.
func (r *CatalogArtistRepository) inTx(ctx context.Context, conn *pgxpool.Conn, dumpID string, fn func(pgx.Tx) error) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin the catalog sync")
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := refuseOlderDump(ctx, tx, dumpID); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit the catalog sync")
	}
	return nil
}

// releaseCatalogSyncConn frees the lock of the session and returns the
// connection to the pool. A connection whose lock cannot be freed is closed
// instead, so a lock never outlives the run.
func releaseCatalogSyncConn(ctx context.Context, conn *pgxpool.Conn) {
	ctx = context.WithoutCancel(ctx)
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, catalogSyncLockKey); err != nil {
		_ = conn.Hijack().Close(ctx)
		return
	}
	conn.Release()
}

// catalogWrite is an artist to write: its place in the dump, its MBID, and
// whether the copy holds an older version of it that goes first.
type catalogWrite struct {
	index   int
	mbid    string
	replace bool
}

// writeCatalogArtists removes the older versions of the artists and copies in
// their rows, built here so that only one batch of rows is in memory.
func writeCatalogArtists(ctx context.Context, tx pgx.Tx, artists []entity.MarketedCatalogArtist, writes []catalogWrite) error {
	var stale []string
	rows := make([]catalogRows, len(writes))
	for i, w := range writes {
		if w.replace {
			stale = append(stale, w.mbid)
		}
		rows[i] = newCatalogRows(&artists[w.index])
	}
	if err := deleteCatalogArtists(ctx, tx, stale); err != nil {
		return err
	}
	return copyCatalogRows(ctx, tx, rows)
}

// deleteCatalogArtists removes the artists with their rows in every table.
// Each statement is written out, so the privileges the job needs can be read
// from its text.
func deleteCatalogArtists(ctx context.Context, tx pgx.Tx, mbids []string) error {
	const msg = "failed to remove artists from the catalog copy"
	for batch := range slices.Chunk(mbids, catalogDeleteBatch) {
		if _, err := tx.Exec(ctx, `DELETE FROM musicbrainz.artist_aliases WHERE mbid = ANY($1)`, batch); err != nil {
			return toAppErr(err, msg)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM musicbrainz.artist_homepage_links WHERE mbid = ANY($1)`, batch); err != nil {
			return toAppErr(err, msg)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM artist_markets WHERE mbid = ANY($1)`, batch); err != nil {
			return toAppErr(err, msg)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM artist_search_terms WHERE mbid = ANY($1)`, batch); err != nil {
			return toAppErr(err, msg)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM musicbrainz.artists WHERE mbid = ANY($1)`, batch); err != nil {
			return toAppErr(err, msg)
		}
	}
	return nil
}

// finishCatalogSync removes the artists the dump lacks, applies the redirect
// differences and records the dump as applied.
func finishCatalogSync(ctx context.Context, tx pgx.Tx, dumpID string, markets []entity.Market, artistCount int, gone []string, redirects []entity.CatalogRedirect) error {
	if err := deleteCatalogArtists(ctx, tx, gone); err != nil {
		return err
	}
	if err := syncRedirects(ctx, tx, redirects); err != nil {
		return err
	}
	marketNames := make([]string, len(markets))
	for i, m := range markets {
		marketNames[i] = m.String()
	}
	if _, err := tx.Exec(ctx, upsertDumpStateQuery, dumpID, marketNames, int64(artistCount)); err != nil {
		return toAppErr(err, "failed to record the applied dump")
	}
	return nil
}

// refuseOlderDump fails when the copy holds a newer dump than dumpID. A run
// that was slow to download may get the lock after a run of a newer dump; dump
// ids sort by their time, so the older one is refused.
func refuseOlderDump(ctx context.Context, tx pgx.Tx, dumpID string) error {
	var current string
	switch err := tx.QueryRow(ctx, `SELECT dump_id FROM musicbrainz.dump_state`).Scan(&current); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return toAppErr(err, "failed to read the applied dump")
	case current > dumpID:
		return apperr.New(codes.FailedPrecondition, "the catalog copy holds a newer dump",
			slog.String("applied_dump_id", current), slog.String("dump_id", dumpID))
	}
	return nil
}

// diffCatalog compares the dump's artists with the fingerprints in the copy.
// It returns the artists to write, the new and the changed ones, the MBIDs of
// the artists the dump no longer has, and the counts. It empties existing as it
// goes.
func diffCatalog(existing map[string][sha256.Size]byte, artists []entity.MarketedCatalogArtist) (writes []catalogWrite, gone []string, result entity.CatalogSyncResult) {
	for i := range artists {
		rows := newCatalogRows(&artists[i])
		old, found := existing[rows.mbid]
		delete(existing, rows.mbid)
		switch {
		case !found:
			result.Added++
			writes = append(writes, catalogWrite{index: i, mbid: rows.mbid})
		case old != rows.fingerprint:
			result.Changed++
			writes = append(writes, catalogWrite{index: i, mbid: rows.mbid, replace: true})
		}
	}
	for mbid := range existing {
		result.Removed++
		gone = append(gone, mbid)
	}
	return writes, gone, result
}

// readFingerprints returns the fingerprint of every artist in the copy.
func readFingerprints(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) (map[string][sha256.Size]byte, error) {
	rows, err := q.Query(ctx, catalogFingerprintsQuery)
	if err != nil {
		return nil, toAppErr(err, "failed to read the catalog fingerprints")
	}
	defer rows.Close()
	existing := make(map[string][sha256.Size]byte)
	for rows.Next() {
		var (
			mbid string
			fp   []byte
		)
		if err := rows.Scan(&mbid, &fp); err != nil {
			return nil, toAppErr(err, "failed to scan a catalog fingerprint")
		}
		existing[mbid] = [sha256.Size]byte(fp)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "failed to read the catalog fingerprints")
	}
	return existing, nil
}

// syncRedirects makes artist_redirects equal to the dump's merged MBIDs.
func syncRedirects(ctx context.Context, tx pgx.Tx, redirects []entity.CatalogRedirect) error {
	rows, err := tx.Query(ctx, catalogRedirectsQuery)
	if err != nil {
		return toAppErr(err, "failed to read the catalog redirects")
	}
	existing := make(map[string]string)
	for rows.Next() {
		var merged, mbid string
		if err := rows.Scan(&merged, &mbid); err != nil {
			rows.Close()
			return toAppErr(err, "failed to scan a catalog redirect")
		}
		existing[merged] = mbid
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return toAppErr(err, "failed to read the catalog redirects")
	}

	var write []entity.CatalogRedirect
	for _, red := range redirects {
		if old, ok := existing[red.MergedMBID]; ok && old == red.MBID {
			delete(existing, red.MergedMBID)
			continue
		}
		write = append(write, red)
	}
	// What is left of existing is gone from the dump, or changed its target
	// and is written again below.
	stale := make([]string, 0, len(existing))
	for merged := range existing {
		stale = append(stale, merged)
	}
	for batch := range slices.Chunk(stale, catalogDeleteBatch) {
		if _, err := tx.Exec(ctx, `DELETE FROM musicbrainz.artist_redirects WHERE merged_mbid = ANY($1)`, batch); err != nil {
			return toAppErr(err, "failed to remove catalog redirects")
		}
	}
	i := 0
	_, err = tx.CopyFrom(ctx, pgx.Identifier{"musicbrainz", "artist_redirects"}, []string{"merged_mbid", "mbid"},
		pgx.CopyFromFunc(func() ([]any, error) {
			if i == len(write) {
				return nil, nil
			}
			i++
			return []any{write[i-1].MergedMBID, write[i-1].MBID}, nil
		}))
	return toAppErr(err, "failed to copy catalog redirects")
}

// catalogRows are the rows of one artist in every table of the copy, ready to
// be copied in.
type catalogRows struct {
	mbid        string
	fingerprint [sha256.Size]byte
	artist      []any
	aliases     [][]any
	links       [][]any
	markets     [][]any
	terms       [][]any
}

// newCatalogRows builds the rows of one artist and their fingerprint.
func newCatalogRows(a *entity.MarketedCatalogArtist) catalogRows {
	searchName := entity.SearchName(a.Name)

	aliases := slices.Clone(a.Aliases)
	slices.SortFunc(aliases, compareAliases)

	begin, end := activityDateString(a.Begin), activityDateString(a.End)

	rows := catalogRows{mbid: a.MBID}

	termSet := map[string]struct{}{}
	if searchName != "" {
		termSet[searchName] = struct{}{}
	}
	for i, al := range aliases {
		sn := entity.SearchName(al.Name)
		var typ *string
		if al.Type != "" {
			s := string(al.Type)
			typ = &s
		}
		rows.aliases = append(rows.aliases, []any{a.MBID, int32(i), al.Name, sn, al.Locale, typ, al.Primary})
		if sn != "" {
			termSet[sn] = struct{}{}
		}
	}
	for i, l := range a.OfficialSiteLinks {
		rows.links = append(rows.links, []any{a.MBID, int32(i), l.URL, l.SourceCredit, l.Ended})
	}
	marketCountries := countriesOf(a.Markets)
	for _, c := range marketCountries {
		rows.markets = append(rows.markets, []any{a.MBID, c})
	}
	if len(marketCountries) > 0 {
		terms := make([]string, 0, len(termSet))
		for t := range termSet {
			terms = append(terms, t)
		}
		slices.Sort(terms)
		for _, t := range terms {
			rows.terms = append(rows.terms, []any{a.MBID, t})
		}
	}

	rows.fingerprint = fingerprintOf(a, searchName, begin, end, aliases, marketCountries)
	rows.artist = []any{
		a.MBID, a.Name, searchName, a.Disambiguation, a.Country, begin, end,
		a.ActivityEnded, a.HasKnowledgeBaseEntry, rows.fingerprint[:],
	}
	return rows
}

// activityDateString is the text form of an optional activity date.
func activityDateString(d *entity.ActivityDate) *string {
	if d == nil {
		return nil
	}
	s := d.String()
	return &s
}

// countriesOf returns the distinct countries of the markets, sorted.
func countriesOf(markets []entity.Market) []string {
	countries := make([]string, 0, len(markets))
	for _, m := range markets {
		countries = append(countries, m.Country)
	}
	slices.Sort(countries)
	return slices.Compact(countries)
}

// compareAliases orders aliases by name, locale, type and primary flag, so
// the same dump always gives the same positions.
func compareAliases(a, b entity.CatalogAlias) int {
	if c := strings.Compare(a.Name, b.Name); c != 0 {
		return c
	}
	if c := strings.Compare(derefString(a.Locale), derefString(b.Locale)); c != 0 {
		return c
	}
	if c := strings.Compare(string(a.Type), string(b.Type)); c != 0 {
		return c
	}
	switch {
	case a.Primary == b.Primary:
		return 0
	case b.Primary:
		return -1
	default:
		return 1
	}
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// fingerprintOf is the SHA-256 over everything the copy stores for an artist:
// its row, its sorted aliases, its links and its market countries. It includes
// the derived search names, so when a new dump is applied after a change of
// entity.SearchName the rows it affects are rewritten instead of left stale.
// The importer skips a dump the copy already holds, so such a change reaches
// the copy with the next dump, not before. Every field is length-prefixed so
// no two inputs share a byte stream.
func fingerprintOf(a *entity.MarketedCatalogArtist, searchName string, begin, end *string, aliases []entity.CatalogAlias, marketCountries []string) [sha256.Size]byte {
	var buf bytes.Buffer
	str := func(s string) {
		_ = binary.Write(&buf, binary.BigEndian, uint32(len(s)))
		buf.WriteString(s)
	}
	opt := func(s *string) {
		if s == nil {
			buf.WriteByte(0)
			return
		}
		buf.WriteByte(1)
		str(*s)
	}
	flag := func(b bool) {
		if b {
			buf.WriteByte(1)
		} else {
			buf.WriteByte(0)
		}
	}
	count := func(n int) { _ = binary.Write(&buf, binary.BigEndian, uint32(n)) }

	str(a.MBID)
	str(a.Name)
	str(searchName)
	opt(a.Disambiguation)
	opt(a.Country)
	opt(begin)
	opt(end)
	flag(a.ActivityEnded)
	flag(a.HasKnowledgeBaseEntry)
	count(len(aliases))
	for _, al := range aliases {
		str(al.Name)
		str(entity.SearchName(al.Name))
		opt(al.Locale)
		str(string(al.Type))
		flag(al.Primary)
	}
	count(len(a.OfficialSiteLinks))
	for _, l := range a.OfficialSiteLinks {
		str(l.URL)
		str(l.SourceCredit)
		flag(l.Ended)
	}
	count(len(marketCountries))
	for _, c := range marketCountries {
		str(c)
	}
	return sha256.Sum256(buf.Bytes())
}

// copyCatalogRows copies the rows of the artists into every table. Each call
// names its table where it copies, so the privileges the job needs can be read
// from the code.
func copyCatalogRows(ctx context.Context, tx pgx.Tx, written []catalogRows) error {
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"musicbrainz", "artists"},
		[]string{"mbid", "name", "search_name", "disambiguation", "country", "begin_date", "end_date", "activity_ended", "has_knowledge_base_entry", "fingerprint"},
		copySourceOf(written, func(r catalogRows) [][]any { return [][]any{r.artist} })); err != nil {
		return copyError(err, "musicbrainz.artists")
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"musicbrainz", "artist_aliases"},
		[]string{"mbid", "position", "name", "search_name", "locale", "type", "is_primary"},
		copySourceOf(written, func(r catalogRows) [][]any { return r.aliases })); err != nil {
		return copyError(err, "musicbrainz.artist_aliases")
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"musicbrainz", "artist_homepage_links"},
		[]string{"mbid", "position", "url", "credit", "ended"},
		copySourceOf(written, func(r catalogRows) [][]any { return r.links })); err != nil {
		return copyError(err, "musicbrainz.artist_homepage_links")
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"artist_markets"},
		[]string{"mbid", "market"},
		copySourceOf(written, func(r catalogRows) [][]any { return r.markets })); err != nil {
		return copyError(err, "artist_markets")
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"artist_search_terms"},
		[]string{"mbid", "term"},
		copySourceOf(written, func(r catalogRows) [][]any { return r.terms })); err != nil {
		return copyError(err, "artist_search_terms")
	}
	return nil
}

// copySourceOf streams the rows rowsOf takes from each artist, one artist at a
// time.
func copySourceOf(written []catalogRows, rowsOf func(catalogRows) [][]any) pgx.CopyFromSource {
	var (
		artist  int
		pending [][]any
	)
	return pgx.CopyFromFunc(func() ([]any, error) {
		for len(pending) == 0 {
			if artist == len(written) {
				return nil, nil
			}
			pending = rowsOf(written[artist])
			artist++
		}
		row := pending[0]
		pending = pending[1:]
		return row, nil
	})
}

func copyError(err error, table string) error {
	return toAppErr(err, "failed to copy rows into the catalog copy", slog.String("table", table))
}
