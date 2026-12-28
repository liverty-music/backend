package rdb

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
)

var (
	_ entity.ArtistSearcher        = (*CatalogArtistRepository)(nil)
	_ entity.NamesakeCatalog       = (*CatalogArtistRepository)(nil)
	_ entity.ArtistIdentityManager = (*CatalogArtistRepository)(nil)
	_ entity.OfficialSiteCatalog   = (*CatalogArtistRepository)(nil)
)

const (
	// catalogSearchLimit is the most artists Search returns.
	catalogSearchLimit = 25

	// searchCatalogQuery finds the catalog artists a query matches. $1 is the
	// search name of the query, $2 its prefix pattern and $3 its containment
	// pattern; $4 and $5 are the katakana and the hiragana they fold to
	// ([entity.KatakanaFold]). Exact and prefix matches are read over every
	// artist and alias; partial matches only over the artists relevant to a
	// configured market (artist_search_terms) and the registered artists, by
	// the names each is known by (app.artists.known_names: its catalog name and
	// aliases as of its last refresh, which comes every ArtistRefreshSlots days
	// after the backfill of 20261206050000; folded here like the search names; the
	// names are joined by a line feed, which no name or pattern holds, so one
	// LIKE tests them all).
	// Reading the catalog's names of the registered artists instead cost a
	// sequential scan of every alias, or one primary-key lookup per registered
	// artist, on each search that the cheaper first query could not answer; the
	// registered artists are the table's few thousand rows. Each artist keeps
	// its best match, then the results are ordered:
	// match, a match by the artist's own name before one only by an alias,
	// from a market's own country, relevant to a market, knowledge-base entry,
	// name, MBID.
	searchCatalogQuery = `
		WITH hits AS (
			SELECT mbid, 0 AS rank FROM musicbrainz.artists WHERE search_name = $1
			UNION ALL SELECT mbid, 0 FROM musicbrainz.artist_aliases WHERE search_name = $1
			UNION ALL SELECT mbid, 1 FROM musicbrainz.artists WHERE search_name LIKE $2
			UNION ALL SELECT mbid, 1 FROM musicbrainz.artist_aliases WHERE search_name LIKE $2
			UNION ALL SELECT mbid, 2 FROM app.artist_search_terms WHERE term LIKE $3
			UNION ALL SELECT r.mbid, 2 FROM app.artists r
				WHERE r.mbid IS NOT NULL
					AND translate(array_to_string(r.known_names, chr(10)), $4, $5) LIKE $3
		), best AS (
			SELECT mbid, min(rank) AS rank FROM hits GROUP BY mbid
		)
		SELECT a.mbid, a.name, b.rank
		FROM best b
		JOIN musicbrainz.artists a ON a.mbid = b.mbid
		ORDER BY b.rank,
			CASE b.rank WHEN 0 THEN a.search_name = $1 WHEN 1 THEN a.search_name LIKE $2
				ELSE a.search_name LIKE $3 END DESC,
			EXISTS (SELECT 1 FROM app.artist_markets m WHERE m.mbid = a.mbid AND m.market = a.country) DESC,
			EXISTS (SELECT 1 FROM app.artist_markets m WHERE m.mbid = a.mbid) DESC,
			a.has_knowledge_base_entry DESC,
			a.name, a.mbid
		LIMIT 25`

	// searchNarrowQuery is searchCatalogQuery over the exact matches and the
	// prefix matches by name of the artists relevant to a market only ($1 and
	// $2 as above), without the other matches. A short query has tens of
	// thousands of prefix matches, and ordering all of them by name takes
	// seconds; see [CatalogArtistRepository.Search] for why this answer can
	// stand in for the full one. The prefix branch is a join: a filter written
	// as IN subqueries joined by OR was planned as one subquery per row and
	// took minutes.
	searchNarrowQuery = `
		WITH hits AS (
			SELECT mbid, 0 AS rank FROM musicbrainz.artists WHERE search_name = $1
			UNION ALL SELECT mbid, 0 FROM musicbrainz.artist_aliases WHERE search_name = $1
			UNION ALL SELECT a.mbid, 1 FROM musicbrainz.artists a
				JOIN app.artist_markets m ON m.mbid = a.mbid WHERE a.search_name LIKE $2
		), best AS (
			SELECT mbid, min(rank) AS rank FROM hits GROUP BY mbid
		)
		SELECT a.mbid, a.name, b.rank
		FROM best b
		JOIN musicbrainz.artists a ON a.mbid = b.mbid
		ORDER BY b.rank,
			CASE b.rank WHEN 0 THEN a.search_name = $1 ELSE true END DESC,
			EXISTS (SELECT 1 FROM app.artist_markets m WHERE m.mbid = a.mbid AND m.market = a.country) DESC,
			EXISTS (SELECT 1 FROM app.artist_markets m WHERE m.mbid = a.mbid) DESC,
			a.has_knowledge_base_entry DESC,
			a.name, a.mbid
		LIMIT 25`

	// listNamesakesQuery reads the candidates for namesakes of a name: the
	// artists whose name or one of whose aliases has the search name $1, with
	// all their aliases, artists relevant to a market first, then those with a
	// knowledge-base entry, then by name and MBID. Which of them are namesakes,
	// and in which order, is the entity's rule ([entity.OrderNamesakes]). The
	// candidates are found through the two search_name indexes and joined
	// back: the same test written as an OR with an EXISTS scanned all 3 M
	// artists (2 s per call on the full copy).
	listNamesakesQuery = `
		SELECT a.mbid, a.name, a.country, a.begin_date, a.end_date, a.activity_ended, a.disambiguation,
			COALESCE(al.names, '{}'), COALESCE(al.locales, '{}'), COALESCE(al.types, '{}'), COALESCE(al.primaries, '{}')
		FROM musicbrainz.artists a
		LEFT JOIN LATERAL (
			SELECT array_agg(name ORDER BY position) AS names, array_agg(locale ORDER BY position) AS locales,
				array_agg(type ORDER BY position) AS types, array_agg(is_primary ORDER BY position) AS primaries
			FROM musicbrainz.artist_aliases WHERE mbid = a.mbid
		) al ON true
		WHERE a.mbid IN (
			SELECT mbid FROM musicbrainz.artists WHERE search_name = $1
			UNION SELECT mbid FROM musicbrainz.artist_aliases WHERE search_name = $1)
		ORDER BY EXISTS (SELECT 1 FROM app.artist_markets m WHERE m.mbid = a.mbid) DESC,
			a.has_knowledge_base_entry DESC,
			a.name, a.mbid`

	// canonicalArtistQuery reads the artist for an MBID, following the MBID
	// the catalog merged into another.
	canonicalArtistQuery = `
		SELECT mbid, name, activity_ended
		FROM musicbrainz.artists
		WHERE mbid = COALESCE((SELECT mbid FROM musicbrainz.artist_redirects WHERE merged_mbid = $1), $1)`

	// artistsAliasNamesQuery reads the aliases of the artists with the MBIDs in
	// $1, each artist's in position order.
	artistsAliasNamesQuery = `SELECT mbid, name FROM musicbrainz.artist_aliases WHERE mbid = ANY($1) ORDER BY mbid, position`
	artistAliasNamesQuery  = `SELECT name FROM musicbrainz.artist_aliases WHERE mbid = $1 ORDER BY position`

	artistHomepageLinksQuery = `
		SELECT url, credit, ended FROM musicbrainz.artist_homepage_links WHERE mbid = $1 ORDER BY position`
)

// readCopy runs fn in a read-only transaction that sees one snapshot of the
// copy, so a Sync committing meanwhile cannot show a reader a mix of two dumps.
// It fails with Unavailable when no dump has been applied: a database without
// a first import fails loudly instead of answering "no match".
func (r *CatalogArtistRepository) readCopy(ctx context.Context, fn func(pgx.Tx) error) error {
	return readCatalogCopy(ctx, r.db, fn)
}

// readCatalogCopy is [CatalogArtistRepository.readCopy] for every repository
// that reads the copy.
func readCatalogCopy(ctx context.Context, db *Database, fn func(pgx.Tx) error) error {
	tx, err := db.Pool.Raw().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return toAppErr(err, "failed to begin reading the catalog copy")
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var filled bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM musicbrainz.dump_state)`).Scan(&filled); err != nil {
		return toAppErr(err, "failed to read the applied dump")
	}
	if !filled {
		return apperr.New(codes.Unavailable, "no dump has been applied to the catalog copy yet")
	}
	return fn(tx)
}

// katakana and hiragana are the fold [searchCatalogQuery] applies to the known
// names of the registered artists.
var katakana, hiragana = entity.KatakanaFold()

// escapeLike escapes the characters LIKE gives a meaning to.
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// Search implements [entity.ArtistSearcher].
//
// The results are ordered by match (exact, prefix, partial) and, within a
// match, artists matched by their own name before those matched only by an
// alias, then artists from a market's own country, then the other artists
// relevant to a market, then artists with a knowledge-base entry, then name
// and MBID. So the full order begins with
// every exact match, then the prefix matches by name of artists relevant to a
// market. A first query over just those (searchNarrowQuery) therefore gives
// the first 25 results of the full query whenever it finds 25 of them; only
// otherwise the full query runs. That keeps a short query, whose prefix
// matches number in the tens of thousands, from ordering them all.
func (r *CatalogArtistRepository) Search(ctx context.Context, query string) ([]*entity.Artist, error) {
	name := entity.SearchName(query)
	artists := []*entity.Artist{}
	err := r.readCopy(ctx, func(tx pgx.Tx) error {
		if name == "" {
			return nil // a query of white space matches nothing
		}
		pattern := escapeLike(name)
		found, exactOrPrefix, err := searchCopy(ctx, tx, searchNarrowQuery, name, pattern+"%")
		if err != nil {
			return err
		}
		if exactOrPrefix < catalogSearchLimit {
			found, _, err = searchCopy(ctx, tx, searchCatalogQuery, name, pattern+"%", "%"+pattern+"%", katakana, hiragana)
			if err != nil {
				return err
			}
		}
		if err := addKnownNames(ctx, tx, found); err != nil {
			return err
		}
		artists = found
		return nil
	})
	if err != nil {
		return nil, err
	}
	return artists, nil
}

// addKnownNames sets the known names of the found artists to their catalog
// name and aliases, as GetArtist reads them: the search registers the artists
// it returns, and an artist registered with its name alone would not be found
// by an alias in a partial match until its refresh slot.
func addKnownNames(ctx context.Context, tx pgx.Tx, artists []*entity.Artist) error {
	if len(artists) == 0 {
		return nil
	}
	mbids := make([]string, len(artists))
	for i, a := range artists {
		mbids[i] = a.MBID
	}
	rows, err := tx.Query(ctx, artistsAliasNamesQuery, mbids)
	if err != nil {
		return toAppErr(err, "failed to read the aliases from the catalog copy")
	}
	defer rows.Close()
	names := make(map[string][]string, len(artists))
	for rows.Next() {
		var mbid, alias string
		if err := rows.Scan(&mbid, &alias); err != nil {
			return toAppErr(err, "failed to scan an alias")
		}
		names[mbid] = append(names[mbid], alias)
	}
	if err := rows.Err(); err != nil {
		return toAppErr(err, "failed to read the aliases from the catalog copy")
	}
	for _, a := range artists {
		a.KnownNames = entity.NewKnownNames(append([]string{a.Name}, names[a.MBID]...)...)
	}
	return nil
}

// searchCopy runs the search query and returns its artists and how many of
// them are exact or prefix matches.
func searchCopy(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]*entity.Artist, int, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, toAppErr(err, "failed to search the catalog copy")
	}
	defer rows.Close()
	artists := []*entity.Artist{}
	exactOrPrefix := 0
	for rows.Next() {
		var (
			mbid, artistName string
			rank             int
		)
		if err := rows.Scan(&mbid, &artistName, &rank); err != nil {
			return nil, 0, toAppErr(err, "failed to scan a catalog search result")
		}
		if rank < 2 {
			exactOrPrefix++
		}
		artists = append(artists, entity.NewArtist(artistName, mbid))
	}
	if err := rows.Err(); err != nil {
		return nil, 0, toAppErr(err, "failed to search the catalog copy")
	}
	return artists, exactOrPrefix, nil
}

// ListNamesakes implements [entity.NamesakeCatalog]. It reads the candidates
// whose name or alias has the name's search name and leaves to the entity
// which of them are namesakes and in which order.
func (r *CatalogArtistRepository) ListNamesakes(ctx context.Context, name string) ([]*entity.CatalogArtist, error) {
	searchName := entity.SearchName(name)
	namesakes := []*entity.CatalogArtist{}
	err := r.readCopy(ctx, func(tx pgx.Tx) error {
		if searchName == "" {
			return nil
		}
		rows, err := tx.Query(ctx, listNamesakesQuery, searchName)
		if err != nil {
			return toAppErr(err, "failed to list the namesakes in the catalog copy")
		}
		defer rows.Close()
		var candidates []*entity.CatalogArtist
		for rows.Next() {
			candidate, err := scanNamesakeCandidate(rows)
			if err != nil {
				return err
			}
			candidates = append(candidates, candidate)
		}
		if err := rows.Err(); err != nil {
			return toAppErr(err, "failed to list the namesakes in the catalog copy")
		}
		namesakes = append(namesakes, entity.OrderNamesakes(name, candidates)...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return namesakes, nil
}

// scanNamesakeCandidate reads one row of listNamesakesQuery into a
// CatalogArtist with its aliases.
func scanNamesakeCandidate(rows pgx.Rows) (*entity.CatalogArtist, error) {
	var (
		a          entity.CatalogArtist
		begin, end *string
		names      []string
		locales    []*string
		types      []*string
		primaries  []bool
	)
	if err := rows.Scan(&a.MBID, &a.Name, &a.Country, &begin, &end, &a.ActivityEnded, &a.Disambiguation,
		&names, &locales, &types, &primaries); err != nil {
		return nil, toAppErr(err, "failed to scan a namesake")
	}
	if begin != nil {
		a.Begin = entity.ParseActivityDate(*begin)
	}
	if end != nil {
		a.End = entity.ParseActivityDate(*end)
	}
	for i, n := range names {
		alias := entity.CatalogAlias{Name: n, Locale: locales[i], Primary: primaries[i]}
		if types[i] != nil {
			alias.Type = entity.CatalogAliasType(*types[i])
		}
		a.Aliases = append(a.Aliases, alias)
	}
	if err := a.Validate(); err != nil {
		return nil, apperr.Wrap(err, codes.Internal, "the catalog copy holds a malformed artist", slog.String("mbid", a.MBID))
	}
	return &a, nil
}

// canonicalArtist reads the artist for the MBID in tx, following a merged MBID.
func canonicalArtist(ctx context.Context, tx pgx.Tx, mbid string) (id, name string, ended bool, err error) {
	err = tx.QueryRow(ctx, canonicalArtistQuery, mbid).Scan(&id, &name, &ended)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", false, apperr.New(codes.NotFound, "the catalog copy has no artist for the MBID", slog.String("mbid", mbid))
		}
		return "", "", false, toAppErr(err, "failed to read the artist from the catalog copy")
	}
	return id, name, ended, nil
}

// GetArtist implements [entity.ArtistIdentityManager].
func (r *CatalogArtistRepository) GetArtist(ctx context.Context, mbid string) (*entity.Artist, error) {
	var artist *entity.Artist
	err := r.readCopy(ctx, func(tx pgx.Tx) error {
		id, name, ended, err := canonicalArtist(ctx, tx, mbid)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, artistAliasNamesQuery, id)
		if err != nil {
			return toAppErr(err, "failed to read the aliases from the catalog copy")
		}
		defer rows.Close()
		names := []string{name}
		for rows.Next() {
			var alias string
			if err := rows.Scan(&alias); err != nil {
				return toAppErr(err, "failed to scan an alias")
			}
			names = append(names, alias)
		}
		if err := rows.Err(); err != nil {
			return toAppErr(err, "failed to read the aliases from the catalog copy")
		}
		artist = entity.NewArtist(name, id)
		artist.ActivityEnded = ended
		artist.KnownNames = entity.NewKnownNames(names...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return artist, nil
}

// ListOfficialSiteRelations implements [entity.OfficialSiteCatalog].
func (r *CatalogArtistRepository) ListOfficialSiteRelations(ctx context.Context, mbid string) (*entity.OfficialSiteRelations, error) {
	var relations *entity.OfficialSiteRelations
	err := r.readCopy(ctx, func(tx pgx.Tx) error {
		id, name, _, err := canonicalArtist(ctx, tx, mbid)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, artistHomepageLinksQuery, id)
		if err != nil {
			return toAppErr(err, "failed to read the homepage links from the catalog copy")
		}
		defer rows.Close()
		result := &entity.OfficialSiteRelations{ArtistName: name}
		for rows.Next() {
			var (
				link   entity.OfficialSiteRelation
				credit *string
			)
			if err := rows.Scan(&link.URL, &credit, &link.Ended); err != nil {
				return toAppErr(err, "failed to scan a homepage link")
			}
			if credit != nil {
				link.SourceCredit = *credit
			}
			result.Relations = append(result.Relations, link)
		}
		if err := rows.Err(); err != nil {
			return toAppErr(err, "failed to read the homepage links from the catalog copy")
		}
		relations = result
		return nil
	})
	if err != nil {
		return nil, err
	}
	return relations, nil
}
