package musicbrainzdump

import (
	"archive/tar"
	"compress/bzip2"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/entity"
)

const (
	// schemaSequence is the dump format this release reads: the content of
	// the dump's SCHEMA_SEQUENCE file, which MusicBrainz raises with each
	// change of its database schema. Checked on the dump of 2026-11-28 and
	// the columns of CreateTables.sql of that schema.
	schemaSequence = 31

	// The MusicBrainz link types (their gids) that matter here.
	linkTypePartOf   = "de7cc874-8b1b-3a05-8272-f3834c968fb7" // area part of area
	linkTypeHomepage = "fe33d22f-c3b0-4d68-bd53-a856badf2b15" // artist official homepage url
	linkTypeWikidata = "689870a4-a1e4-4912-b17f-7b2664215698" // artist wikidata url

	// worldwideCountry is the code MusicBrainz gives a release published for
	// the whole world; it is no country.
	worldwideCountry = "XW"

	// maxAreaDepth bounds the walk up "part of" links from an area to the
	// country that contains it.
	maxAreaDepth = 10
)

// specialPurposeArtists are the MBIDs of the catalog's special-purpose
// artists, which stand for no real artist: Various Artists, [unknown],
// [anonymous], [no artist], [data], [traditional] and [dialogue].
var specialPurposeArtists = map[string]bool{
	"89ad4ac3-39f7-470e-963a-56509c546377": true, // Various Artists
	"125ec42a-7229-4250-afc5-e057484327fe": true, // [unknown]
	"f731ccc4-e22a-43af-a747-64213329e088": true, // [anonymous]
	"eec63d3c-3b81-4ad4-b1e4-7c147d4d2b61": true, // [no artist]
	"33cf029c-63b0-41a0-9855-be2a3665fb3b": true, // [data]
	"9be7f096-97ec-4615-8957-8d40b5dcbc41": true, // [traditional]
	"314e1c25-dde7-4e4d-b2f4-0a7b9f7c56dc": true, // [dialogue]
}

// errFormatVersion marks a dump in a format this release does not read, so
// ReadDump stops at once instead of downloading the rest.
var errFormatVersion = errors.New("dump format version not read by this release")

// ReadDump implements [entity.CatalogSource].
func (s *Source) ReadDump(ctx context.Context, dumpID string) (*entity.CatalogDump, error) {
	if !dumpIDPattern.MatchString(dumpID) {
		return nil, apperr.New(codes.InvalidArgument, "not a dump identifier", slog.String("dump_id", dumpID))
	}
	sums, err := s.get(ctx, dumpID+"/SHA256SUMS")
	if err != nil {
		return nil, err
	}
	want, ok := checksumOf(sums, coreArchive)
	if !ok {
		return nil, apperr.New(codes.NotFound, "the dump's checksum list does not name the core archive", slog.String("dump_id", dumpID))
	}

	resp, err := s.open(ctx, dumpID+"/"+coreArchive)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	hasher := sha256.New()
	body := &readError{r: resp.Body}
	stream := io.TeeReader(body, hasher)

	dump, parseErr := newDumpParser(s.logger).parse(ctx, stream)
	if errors.Is(parseErr, errFormatVersion) {
		return nil, apperr.Wrap(parseErr, codes.FailedPrecondition, "the dump is in a format this release does not read",
			slog.String("dump_id", dumpID), slog.Int("read_sequence", schemaSequence))
	}
	if body.err == nil {
		// Read the rest of the file, which the parser leaves (the archive's
		// padding, or everything after an error), so the digest covers it.
		_, _ = io.Copy(io.Discard, stream)
	}
	if body.err != nil {
		return nil, downloadFailure(body.err, dumpID)
	}
	if got := hex.EncodeToString(hasher.Sum(nil)); got != want {
		return nil, apperr.New(codes.Internal, "the downloaded dump does not match its published checksum",
			slog.String("dump_id", dumpID), slog.String("want", want), slog.String("got", got))
	}
	if parseErr != nil {
		return nil, parseErr
	}
	dump.ID = dumpID
	return dump, nil
}

// tableSpec names a table of the dump, the number of columns this release
// reads from it, and what it does with a row.
type tableSpec struct {
	columns int
	read    func(p *dumpParser, s *rowScanner) error
}

// tables are the members of mbdump.tar.bz2 that ReadDump reads; every other
// member is skipped.
var tables = map[string]tableSpec{
	"mbdump/iso_3166_1":          {2, (*dumpParser).isoRow},
	"mbdump/l_area_area":         {9, (*dumpParser).areaLinkRow},
	"mbdump/link_type":           {16, (*dumpParser).linkTypeRow},
	"mbdump/link":                {11, (*dumpParser).linkRow},
	"mbdump/artist":              {19, (*dumpParser).artistRow},
	"mbdump/artist_alias_type":   {6, (*dumpParser).aliasTypeRow},
	"mbdump/artist_alias":        {16, (*dumpParser).aliasRow},
	"mbdump/artist_gid_redirect": {3, (*dumpParser).redirectRow},
	"mbdump/artist_credit_name":  {5, (*dumpParser).creditNameRow},
	"mbdump/release":             {14, (*dumpParser).releaseRow},
	"mbdump/release_country":     {5, (*dumpParser).releaseCountryRow},
	"mbdump/l_artist_url":        {9, (*dumpParser).artistURLRow},
	"mbdump/url":                 {5, (*dumpParser).urlRow},
}

// artistRec is one artist while the dump is read: what its own row says, and
// the ids that later tables resolve.
type artistRec struct {
	art       entity.CatalogArtist
	area      int32
	beginArea int32
	// releaseCodes are the indexes (into dumpParser.codes) of the countries
	// of the artist's releases, each once.
	releaseCodes []uint16
}

type aliasRec struct {
	artist int32
	typeID int32
	alias  entity.CatalogAlias
}

type areaLink struct{ link, parent, child int32 }

type artistURLRec struct {
	artist, link, url, order int32
	credit                   string
	seq                      int32
}

type linkRec struct {
	typeID int32
	ended  bool
}

// dumpParser reads the tables of a dump in the order the archive has them and
// resolves what refers across tables once all are read. Tables that refer to
// a later one are held as integers.
type dumpParser struct {
	logger *logging.Logger

	seen map[string]bool

	isoArea   map[int32]string
	areaLinks []areaLink

	linkRoles map[int32]string // link type id -> its gid, for the three types read
	links     map[int32]linkRec

	artists   []artistRec
	artistIdx map[int32]int32

	aliasTypes map[int32]entity.CatalogAliasType
	aliases    []aliasRec

	redirects []struct {
		gid   string
		newID int32
	}

	creditFirst map[int32]int32
	creditMore  map[int32][]int32
	releaseOf   map[int32]int32 // release id -> artist credit id
	releaseRows [][2]int32      // release id, country area id

	artistURLs []artistURLRec
	urlsDone   bool // the links are resolved: which urls matter is known
	needURL    map[int32]struct{}
	urlText    map[int32]string
	hasKB      map[int32]bool // artist id -> has a Wikidata link
}

func newDumpParser(logger *logging.Logger) *dumpParser {
	return &dumpParser{
		logger:      logger,
		seen:        map[string]bool{},
		isoArea:     map[int32]string{},
		linkRoles:   map[int32]string{},
		links:       map[int32]linkRec{},
		artistIdx:   map[int32]int32{},
		aliasTypes:  map[int32]entity.CatalogAliasType{},
		creditFirst: map[int32]int32{},
		creditMore:  map[int32][]int32{},
		releaseOf:   map[int32]int32{},
		needURL:     map[int32]struct{}{},
		urlText:     map[int32]string{},
		hasKB:       map[int32]bool{},
	}
}

// parse reads the archive and returns what the dump holds.
func (p *dumpParser) parse(ctx context.Context, r io.Reader) (*entity.CatalogDump, error) {
	tr := tar.NewReader(bzip2.NewReader(r))
	sequenceChecked := false
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, apperr.Wrap(err, codes.Internal, "the dump archive is damaged")
		}
		if hdr.Name == "SCHEMA_SEQUENCE" {
			if err := checkSchemaSequence(tr); err != nil {
				return nil, err
			}
			sequenceChecked = true
			continue
		}
		spec, ok := tables[hdr.Name]
		if !ok {
			continue
		}
		if !sequenceChecked {
			return nil, fmt.Errorf("%w: no SCHEMA_SEQUENCE before %s", errFormatVersion, hdr.Name)
		}
		if err := p.readTable(ctx, hdr.Name, spec, tr); err != nil {
			return nil, err
		}
	}
	if err := p.checkAllTablesSeen(); err != nil {
		return nil, err
	}
	return p.finish(ctx)
}

// checkAllTablesSeen fails when the archive lacks a table this release reads.
func (p *dumpParser) checkAllTablesSeen() error {
	for name := range tables {
		if !p.seen[name] {
			return layoutError("the dump has no table %s", name)
		}
	}
	return nil
}

// checkSchemaSequence reads the SCHEMA_SEQUENCE member and refuses a dump
// whose format version this release does not read.
func checkSchemaSequence(r io.Reader) error {
	data, err := io.ReadAll(io.LimitReader(r, 64))
	if err != nil {
		return apperr.Wrap(err, codes.Internal, "the dump archive is damaged")
	}
	text := strings.TrimSpace(string(data))
	if got, err := strconv.Atoi(text); err != nil || got != schemaSequence {
		return fmt.Errorf("%w: sequence %q", errFormatVersion, text)
	}
	return nil
}

// readTable reads every row of one table.
func (p *dumpParser) readTable(ctx context.Context, name string, spec tableSpec, r io.Reader) error {
	if name == "mbdump/url" && !p.urlsDone {
		return layoutError("the dump holds %s before the tables that say which urls matter; this release cannot read that order", name)
	}
	s := newRowScanner(name, spec.columns, r)
	rows := 0
	for s.scan() {
		if err := spec.read(p, s); err != nil {
			return err
		}
		if s.err != nil {
			break
		}
		rows++
	}
	if s.err != nil {
		if _, ok := errors.AsType[*apperr.AppErr](s.err); ok {
			return s.err
		}
		return apperr.Wrap(s.err, codes.Internal, "the dump archive is damaged", slog.String("table", name))
	}
	p.seen[name] = true
	p.logger.Info(ctx, "read a dump table", slog.String("table", name), slog.Int("rows", rows))
	if p.seen["mbdump/l_artist_url"] && p.seen["mbdump/link"] && p.seen["mbdump/link_type"] && !p.urlsDone {
		p.resolveArtistURLs()
	}
	return nil
}

func (p *dumpParser) isoRow(s *rowScanner) error {
	if code := s.text(1); code != "" {
		p.isoArea[s.mustInt32(0)] = code
	}
	return nil
}

func (p *dumpParser) areaLinkRow(s *rowScanner) error {
	p.areaLinks = append(p.areaLinks, areaLink{link: s.mustInt32(1), parent: s.mustInt32(2), child: s.mustInt32(3)})
	return nil
}

func (p *dumpParser) linkTypeRow(s *rowScanner) error {
	switch gid := string(s.field(3)); gid {
	case linkTypePartOf, linkTypeHomepage, linkTypeWikidata:
		p.linkRoles[s.mustInt32(0)] = gid
	}
	return nil
}

func (p *dumpParser) linkRow(s *rowScanner) error {
	p.links[s.mustInt32(0)] = linkRec{typeID: s.mustInt32(1), ended: s.boolAt(10)}
	return nil
}

func (p *dumpParser) aliasTypeRow(s *rowScanner) error {
	switch strings.ToLower(s.text(1)) {
	case "artist name":
		p.aliasTypes[s.mustInt32(0)] = entity.CatalogAliasTypeArtistName
	case "legal name":
		p.aliasTypes[s.mustInt32(0)] = entity.CatalogAliasTypeLegalName
	case "search hint":
		p.aliasTypes[s.mustInt32(0)] = entity.CatalogAliasTypeSearchHint
	}
	return nil
}

func (p *dumpParser) artistRow(s *rowScanner) error {
	gid := string(s.field(1))
	if specialPurposeArtists[gid] {
		return nil
	}
	id := s.mustInt32(0)
	rec := artistRec{art: entity.CatalogArtist{
		MBID:           gid,
		Name:           s.text(2),
		Begin:          dateOf(s, 4),
		End:            dateOf(s, 7),
		ActivityEnded:  s.boolAt(16),
		Disambiguation: nonEmpty(s.text(13)),
	}}
	if a, ok := s.int32At(11); ok {
		rec.area = a
	}
	if a, ok := s.int32At(17); ok {
		rec.beginArea = a
	}
	p.artistIdx[id] = int32(len(p.artists))
	p.artists = append(p.artists, rec)
	return nil
}

// dateOf reads a partial date from the year, month and day columns starting
// at first; nil when there is no year.
func dateOf(s *rowScanner, first int) *entity.ActivityDate {
	year, ok := s.int32At(first)
	if !ok || year < 1 {
		return nil
	}
	d := &entity.ActivityDate{Year: int(year)}
	if m, ok := s.int32At(first + 1); ok && m >= 1 && m <= 12 {
		d.Month = int(m)
		if day, ok := s.int32At(first + 2); ok && day >= 1 && day <= 31 {
			d.Day = int(day)
		}
	}
	return d
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (p *dumpParser) aliasRow(s *rowScanner) error {
	typeID, _ := s.int32At(6)
	p.aliases = append(p.aliases, aliasRec{
		artist: s.mustInt32(1),
		typeID: typeID,
		alias: entity.CatalogAlias{
			Name:    s.text(2),
			Locale:  s.optText(3),
			Primary: s.boolAt(14),
		},
	})
	return nil
}

func (p *dumpParser) redirectRow(s *rowScanner) error {
	p.redirects = append(p.redirects, struct {
		gid   string
		newID int32
	}{string(s.field(0)), s.mustInt32(1)})
	return nil
}

func (p *dumpParser) creditNameRow(s *rowScanner) error {
	credit, artist := s.mustInt32(0), s.mustInt32(2)
	if _, ok := p.creditFirst[credit]; !ok {
		p.creditFirst[credit] = artist
		return nil
	}
	p.creditMore[credit] = append(p.creditMore[credit], artist)
	return nil
}

func (p *dumpParser) releaseRow(s *rowScanner) error {
	p.releaseOf[s.mustInt32(0)] = s.mustInt32(3)
	return nil
}

func (p *dumpParser) releaseCountryRow(s *rowScanner) error {
	p.releaseRows = append(p.releaseRows, [2]int32{s.mustInt32(0), s.mustInt32(1)})
	return nil
}

func (p *dumpParser) artistURLRow(s *rowScanner) error {
	rec := artistURLRec{
		link: s.mustInt32(1), artist: s.mustInt32(2), url: s.mustInt32(3), order: s.mustInt32(6),
		seq: int32(len(p.artistURLs)),
	}
	if !s.isNull(7) && len(s.field(7)) > 0 {
		rec.credit = s.text(7)
	}
	p.artistURLs = append(p.artistURLs, rec)
	return nil
}

func (p *dumpParser) urlRow(s *rowScanner) error {
	id, ok := s.int32At(0)
	if !ok {
		return nil
	}
	if _, need := p.needURL[id]; need {
		p.urlText[id] = s.text(2)
	}
	return nil
}

// resolveArtistURLs keeps the artist-url rows that are official homepages,
// notes the artists that have a Wikidata link, and records which urls the
// homepage rows point at, so the (large) url table is read for those only.
func (p *dumpParser) resolveArtistURLs() {
	kept := p.artistURLs[:0]
	for _, rec := range p.artistURLs {
		switch p.linkRoles[p.links[rec.link].typeID] {
		case linkTypeWikidata:
			p.hasKB[rec.artist] = true
		case linkTypeHomepage:
			kept = append(kept, rec)
			p.needURL[rec.url] = struct{}{}
		}
	}
	p.artistURLs = slices.Clip(kept)
	p.urlsDone = true
}

// finish resolves what refers across tables and returns the dump.
func (p *dumpParser) finish(ctx context.Context) (*entity.CatalogDump, error) {
	p.resolveCountries()
	p.attachAliases()
	p.resolveReleaseCountries()
	for id, has := range p.hasKB {
		if idx, ok := p.artistIdx[id]; ok && has {
			p.artists[idx].art.HasKnowledgeBaseEntry = true
		}
	}
	p.attachLinks()

	dump := &entity.CatalogDump{Artists: make([]*entity.CatalogArtist, len(p.artists))}
	for i := range p.artists {
		dump.Artists[i] = &p.artists[i].art
	}
	for _, r := range p.redirects {
		idx, ok := p.artistIdx[r.newID]
		if !ok {
			continue
		}
		dump.Redirects = append(dump.Redirects, entity.CatalogRedirect{MergedMBID: r.gid, MBID: p.artists[idx].art.MBID})
	}
	p.logger.Info(ctx, "resolved the dump", slog.Int("artists", len(dump.Artists)), slog.Int("redirects", len(dump.Redirects)))
	return dump, nil
}

// resolveCountries sets every artist's country from its area, or its begin
// area when the area lies in no country.
func (p *dumpParser) resolveCountries() {
	areaCountry := p.areaCountries()
	codePtr := map[string]*string{}
	pointerTo := func(code string) *string {
		if code == "" {
			return nil
		}
		ptr, ok := codePtr[code]
		if !ok {
			c := code
			ptr = &c
			codePtr[code] = ptr
		}
		return ptr
	}
	for i := range p.artists {
		rec := &p.artists[i]
		code := areaCountry(rec.area)
		if code == "" {
			code = areaCountry(rec.beginArea)
		}
		rec.art.Country = pointerTo(code)
	}
}

// attachAliases moves the alias rows onto their artists.
func (p *dumpParser) attachAliases() {
	for _, a := range p.aliases {
		idx, ok := p.artistIdx[a.artist]
		if !ok {
			continue
		}
		a.alias.Type = p.aliasTypes[a.typeID]
		p.artists[idx].art.Aliases = append(p.artists[idx].art.Aliases, a.alias)
	}
	p.aliases = nil
}

// resolveReleaseCountries gives every artist credited on a release the
// release's countries, except the worldwide one.
func (p *dumpParser) resolveReleaseCountries() {
	codeIndex := map[string]uint16{}
	var codeNames []string
	for _, rr := range p.releaseRows {
		code := p.isoArea[rr[1]]
		if code == "" || code == worldwideCountry {
			continue
		}
		credit, ok := p.releaseOf[rr[0]]
		if !ok {
			continue
		}
		ci, ok := codeIndex[code]
		if !ok {
			ci = uint16(len(codeNames))
			codeIndex[code] = ci
			codeNames = append(codeNames, code)
		}
		p.addReleaseCode(credit, ci)
	}
	p.releaseRows, p.releaseOf, p.creditFirst, p.creditMore = nil, nil, nil, nil
	for i := range p.artists {
		rec := &p.artists[i]
		if len(rec.releaseCodes) == 0 {
			continue
		}
		countries := make([]string, len(rec.releaseCodes))
		for j, ci := range rec.releaseCodes {
			countries[j] = codeNames[ci]
		}
		slices.Sort(countries)
		rec.art.ReleaseCountries = countries
		rec.releaseCodes = nil
	}
}

// attachLinks puts the homepage links on their artists in the catalog's
// order: by link order, then by their place in the table.
func (p *dumpParser) attachLinks() {
	sort.SliceStable(p.artistURLs, func(i, j int) bool {
		a, b := p.artistURLs[i], p.artistURLs[j]
		if a.artist != b.artist {
			return a.artist < b.artist
		}
		if a.order != b.order {
			return a.order < b.order
		}
		return a.seq < b.seq
	})
	for _, rec := range p.artistURLs {
		idx, ok := p.artistIdx[rec.artist]
		url, hasURL := p.urlText[rec.url]
		if !ok || !hasURL {
			continue
		}
		a := &p.artists[idx].art
		a.OfficialSiteLinks = append(a.OfficialSiteLinks, entity.OfficialSiteRelation{
			URL: url, SourceCredit: rec.credit, Ended: p.links[rec.link].ended,
		})
	}
}

// addReleaseCode adds the country to every artist credited with the credit.
func (p *dumpParser) addReleaseCode(credit int32, ci uint16) {
	add := func(artistID int32) {
		idx, ok := p.artistIdx[artistID]
		if !ok {
			return
		}
		rec := &p.artists[idx]
		if !slices.Contains(rec.releaseCodes, ci) {
			rec.releaseCodes = append(rec.releaseCodes, ci)
		}
	}
	if first, ok := p.creditFirst[credit]; ok {
		add(first)
	}
	for _, a := range p.creditMore[credit] {
		add(a)
	}
}

// areaCountries returns a function that gives the ISO code of the country an
// area is, or lies in by "part of" links; "" when it lies in none.
func (p *dumpParser) areaCountries() func(area int32) string {
	parents := map[int32][]int32{}
	for _, l := range p.areaLinks {
		if p.linkRoles[p.links[l.link].typeID] == linkTypePartOf {
			parents[l.child] = append(parents[l.child], l.parent)
		}
	}
	p.areaLinks = nil
	memo := map[int32]string{}
	var walk func(area int32, depth int) string
	walk = func(area int32, depth int) string {
		if area == 0 {
			return ""
		}
		if code, ok := p.isoArea[area]; ok {
			return code
		}
		if code, ok := memo[area]; ok {
			return code
		}
		code := ""
		if depth < maxAreaDepth {
			for _, parent := range parents[area] {
				if code = walk(parent, depth+1); code != "" {
					break
				}
			}
		}
		memo[area] = code
		return code
	}
	return func(area int32) string { return walk(area, 0) }
}
