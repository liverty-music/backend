package rdb

import (
	"context"
	"errors"
	"log/slog"
	"slices"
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
	// pattern. Exact and prefix matches are read over every artist and alias;
	// partial matches only over the artists relevant to a configured market
	// (artist_search_terms) and the artists a registered Artist holds as its
	// mbid. Each artist keeps its best match, then the results are ordered:
	// match, registered, relevant to a market, knowledge-base entry, name, MBID.
	searchCatalogQuery = `
		WITH hits AS (
			SELECT mbid, 0 AS rank FROM musicbrainz.artists WHERE search_name = $1
			UNION ALL SELECT mbid, 0 FROM musicbrainz.artist_aliases WHERE search_name = $1
			UNION ALL SELECT mbid, 1 FROM musicbrainz.artists WHERE search_name LIKE $2
			UNION ALL SELECT mbid, 1 FROM musicbrainz.artist_aliases WHERE search_name LIKE $2
			UNION ALL SELECT mbid, 2 FROM app.artist_search_terms WHERE term LIKE $3
			UNION ALL SELECT a.mbid, 2 FROM musicbrainz.artists a
				JOIN app.artists r ON r.mbid = a.mbid WHERE a.search_name LIKE $3
			UNION ALL SELECT al.mbid, 2 FROM musicbrainz.artist_aliases al
				JOIN app.artists r ON r.mbid = al.mbid WHERE al.search_name LIKE $3
		), best AS (
			SELECT mbid, min(rank) AS rank FROM hits GROUP BY mbid
		)
		SELECT a.mbid, a.name, b.rank
		FROM best b
		JOIN musicbrainz.artists a ON a.mbid = b.mbid
		ORDER BY b.rank,
			EXISTS (SELECT 1 FROM app.artists r WHERE r.mbid = a.mbid) DESC,
			EXISTS (SELECT 1 FROM app.artist_markets m WHERE m.mbid = a.mbid) DESC,
			a.has_knowledge_base_entry DESC,
			a.name, a.mbid
		LIMIT 25`

	// searchNarrowQuery is searchCatalogQuery over the exact matches and the
	// prefix matches of the artists that are registered or relevant to a
	// market only ($1 and $2 as above), without partial matches. A short query
	// has tens of thousands of prefix matches, and ordering all of them by
	// name takes seconds; see [CatalogArtistRepository.Search] for why this
	// answer can stand in for the full one. Each prefix branch is a join: a
	// filter written as IN subqueries joined by OR was planned as one subquery
	// per row and took minutes.
	searchNarrowQuery = `
		WITH hits AS (
			SELECT mbid, 0 AS rank FROM musicbrainz.artists WHERE search_name = $1
			UNION ALL SELECT mbid, 0 FROM musicbrainz.artist_aliases WHERE search_name = $1
			UNION ALL SELECT a.mbid, 1 FROM musicbrainz.artists a
				JOIN app.artist_markets m ON m.mbid = a.mbid WHERE a.search_name LIKE $2
			UNION ALL SELECT a.mbid, 1 FROM musicbrainz.artists a
				JOIN app.artists r ON r.mbid = a.mbid WHERE a.search_name LIKE $2
			UNION ALL SELECT al.mbid, 1 FROM musicbrainz.artist_aliases al
				JOIN app.artist_markets m ON m.mbid = al.mbid WHERE al.search_name LIKE $2
			UNION ALL SELECT al.mbid, 1 FROM musicbrainz.artist_aliases al
				JOIN app.artists r ON r.mbid = al.mbid WHERE al.search_name LIKE $2
		), best AS (
			SELECT mbid, min(rank) AS rank FROM hits GROUP BY mbid
		)
		SELECT a.mbid, a.name, b.rank
		FROM best b
		JOIN musicbrainz.artists a ON a.mbid = b.mbid
		ORDER BY b.rank,
			EXISTS (SELECT 1 FROM app.artists r WHERE r.mbid = a.mbid) DESC,
			EXISTS (SELECT 1 FROM app.artist_markets m WHERE m.mbid = a.mbid) DESC,
			a.has_knowledge_base_entry DESC,
			a.name, a.mbid
		LIMIT 25`

	// listNamesakesQuery finds the artists whose name or alias has the search
	// name $1, with the aliases that have it. Go then keeps the names equal to
	// the given name ignoring letter case alone.
	listNamesakesQuery = `
		SELECT a.mbid, a.name, a.country, a.begin_date, a.end_date, a.activity_ended, a.disambiguation,
			COALESCE((SELECT array_agg(al.name ORDER BY al.position)
				FROM musicbrainz.artist_aliases al
				WHERE al.mbid = a.mbid AND al.search_name = $1), '{}') AS alias_names
		FROM musicbrainz.artists a
		WHERE a.search_name = $1
			OR EXISTS (SELECT 1 FROM musicbrainz.artist_aliases al WHERE al.mbid = a.mbid AND al.search_name = $1)
		ORDER BY EXISTS (SELECT 1 FROM app.artist_markets m WHERE m.mbid = a.mbid) DESC,
			a.has_knowledge_base_entry DESC,
			a.name, a.mbid`

	// canonicalArtistQuery reads the artist for an MBID, following the MBID
	// the catalog merged into another.
	canonicalArtistQuery = `
		SELECT mbid, name, activity_ended
		FROM musicbrainz.artists
		WHERE mbid = COALESCE((SELECT mbid FROM musicbrainz.artist_redirects WHERE merged_mbid = $1), $1)`

	artistAliasNamesQuery = `SELECT name FROM musicbrainz.artist_aliases WHERE mbid = $1 ORDER BY position`

	artistHomepageLinksQuery = `
		SELECT url, credit, ended FROM musicbrainz.artist_homepage_links WHERE mbid = $1 ORDER BY position`
)

// readCopy runs fn in a read-only transaction that sees one snapshot of the
// copy, so a Sync committing meanwhile cannot show a reader a mix of two dumps.
// It fails with Unavailable when no dump has been applied: a database without
// a first import fails loudly instead of answering "no match".
func (r *CatalogArtistRepository) readCopy(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := r.db.Pool.Raw().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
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

// escapeLike escapes the characters LIKE gives a meaning to.
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// Search implements [entity.ArtistSearcher].
//
// The results are ordered by match (exact, prefix, partial) and, within a
// match, registered artists, artists relevant to a market, artists with a
// knowledge-base entry, then name and MBID. A partial match is always an
// artist that is registered or relevant to a market, so the order is: every
// exact match, the prefix matches that are registered or relevant, the other
// prefix matches, the partial matches. A first query over the exact matches
// and the registered or relevant prefix matches (searchNarrowQuery) therefore
// gives the first 25 results of the full query whenever it finds 25 of them;
// only otherwise the full query runs. That keeps a one-character query, whose
// prefix matches number in the hundreds of thousands, from ordering them all.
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
			found, _, err = searchCopy(ctx, tx, searchCatalogQuery, name, pattern+"%", "%"+pattern+"%")
			if err != nil {
				return err
			}
		}
		artists = found
		return nil
	})
	if err != nil {
		return nil, err
	}
	return artists, nil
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

// ListNamesakes implements [entity.NamesakeCatalog].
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

		var byName, byAlias []*entity.CatalogArtist
		for rows.Next() {
			artist, foundByName, found, err := scanNamesake(rows, name)
			if err != nil {
				return err
			}
			switch {
			case !found:
			case foundByName:
				byName = append(byName, artist)
			default:
				byAlias = append(byAlias, artist)
			}
		}
		if err := rows.Err(); err != nil {
			return toAppErr(err, "failed to list the namesakes in the catalog copy")
		}
		namesakes = append(append(namesakes, byName...), byAlias...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return namesakes, nil
}

// scanNamesake reads one row of listNamesakesQuery. It reports whether the
// artist's name, or else one of the aliases the row lists, equals name ignoring
// letter case alone (the spec does not fold width or kana, so 「よるしか」 is no
// namesake of ヨルシカ), and found is false for an artist that only resembles it.
func scanNamesake(rows pgx.Rows, name string) (artist *entity.CatalogArtist, foundByName, found bool, err error) {
	var (
		a          entity.CatalogArtist
		begin, end *string
		aliasNames []string
	)
	if err := rows.Scan(&a.MBID, &a.Name, &a.Country, &begin, &end, &a.ActivityEnded, &a.Disambiguation, &aliasNames); err != nil {
		return nil, false, false, toAppErr(err, "failed to scan a namesake")
	}
	foundByName = strings.EqualFold(a.Name, name)
	foundByAlias := slices.ContainsFunc(aliasNames, func(alias string) bool { return strings.EqualFold(alias, name) })
	if !foundByName && !foundByAlias {
		return nil, false, false, nil
	}
	if begin != nil {
		a.Begin = entity.ParseActivityDate(*begin)
	}
	if end != nil {
		a.End = entity.ParseActivityDate(*end)
	}
	if err := a.Validate(); err != nil {
		return nil, false, false, apperr.Wrap(err, codes.Internal, "the catalog copy holds a malformed artist", slog.String("mbid", a.MBID))
	}
	return &a, foundByName, true, nil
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
