// Package rdb provides PostgreSQL database implementations of repository interfaces.
package rdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// ArtistRepository implements entity.ArtistRepository interface for PostgreSQL.
type ArtistRepository struct {
	db        *Database
	announcer Announcer
}

const (
	// Artists: an artist is inserted only when neither of its MBIDs is the
	// mbid or listening_mbid of a registered artist. The check runs under
	// artistMBIDLockQuery; ON CONFLICT is the unique indexes' backstop.
	insertArtistsWithMBIDUnnestQuery = `
		INSERT INTO artists (id, name, mbid, listening_mbid, mbid_status, activity_ended, known_names)
		SELECT t.id, t.name, t.mbid, t.listening_mbid, t.mbid_status, t.activity_ended,
			ARRAY(SELECT jsonb_array_elements_text(t.known_names))
		FROM unnest($1::uuid[], $2::text[], $3::text[], $4::text[], $5::text[], $6::bool[], $7::jsonb[])
			AS t(id, name, mbid, listening_mbid, mbid_status, activity_ended, known_names)
		WHERE NOT EXISTS (
			SELECT 1 FROM artists x
			WHERE x.mbid IN (t.mbid, t.listening_mbid) OR x.listening_mbid IN (t.mbid, t.listening_mbid)
		)
		ON CONFLICT DO NOTHING
		RETURNING id
	`
	// artistMBIDLockQuery takes the lock Create, UpdateMBID and
	// UpdateMergedMBID share, so a registration cannot slip an MBID in between
	// another's check and its write. It is held to the end of the transaction.
	artistMBIDLockQuery = `SELECT pg_advisory_xact_lock(hashtextextended('artists.mbid', 0))`
	// selectUnregisteredArtistsQuery reads, of the given artists (their MBIDs
	// $1 and listening MBIDs $2, NULL for none), those neither of whose MBIDs
	// is the mbid or listening_mbid of a registered artist: the position of
	// each, from 1, and the MBID the catalog merged its MBID into, NULL when it
	// did not.
	selectUnregisteredArtistsQuery = `
		SELECT t.ord, r.mbid
		FROM unnest($1::text[], $2::text[]) WITH ORDINALITY AS t(mbid, listening_mbid, ord)
		LEFT JOIN musicbrainz.artist_redirects r ON r.merged_mbid = t.mbid
		WHERE NOT EXISTS (
			SELECT 1 FROM artists x
			WHERE x.mbid IN (t.mbid, t.listening_mbid) OR x.listening_mbid IN (t.mbid, t.listening_mbid)
		)
		ORDER BY t.ord
	`
	// Fetch back the artists of the given MBIDs, an MBID matching the artist's
	// mbid or its listening_mbid (NULL matches nothing), once per artist in
	// the order of the first given MBID that finds it (WITH ORDINALITY), with
	// their mbid_candidates. The lookup starts from the given MBIDs, so it reads
	// the two MBID indexes instead of every artist.
	selectArtistsByMBIDsQuery = `
		SELECT a.id, a.name, a.mbid, a.fanart, a.fanart_sync_time, a.hero_fanart_image_id, a.official_site_check_time, a.activity_ended, a.listening_mbid, a.mbid_status, a.known_names, ` + artistOrganizerColumn + `, a.mbid_candidates
		FROM (
			SELECT x.id, min(t.ord) AS ord
			FROM unnest($1::text[]) WITH ORDINALITY AS t(mbid, ord)
			JOIN artists x ON x.mbid = t.mbid OR x.listening_mbid = t.mbid
			GROUP BY x.id
		) m
		JOIN artists a ON a.id = m.id
		ORDER BY m.ord
	`
	listArtistsQuery = `
		SELECT a.id, a.name, a.mbid, a.fanart, a.fanart_sync_time, a.hero_fanart_image_id, a.official_site_check_time, a.activity_ended, a.listening_mbid, a.mbid_status, a.known_names, ` + artistOrganizerColumn + `
		FROM artists a
	`
	getArtistQuery = `
		SELECT a.id, a.name, a.mbid, a.fanart, a.fanart_sync_time, a.hero_fanart_image_id, a.official_site_check_time, a.activity_ended, a.listening_mbid, a.mbid_status, a.known_names, ` + artistOrganizerColumn + `
		FROM artists a
		WHERE a.id = $1
	`
	// getArtistWithCandidatesQuery is getArtistQuery with mbid_candidates as
	// one more column; only ArtistRepository.Get reads it.
	getArtistWithCandidatesQuery = `
		SELECT a.id, a.name, a.mbid, a.fanart, a.fanart_sync_time, a.hero_fanart_image_id, a.official_site_check_time, a.activity_ended, a.listening_mbid, a.mbid_status, a.known_names, ` + artistOrganizerColumn + `, a.mbid_candidates
		FROM artists a
		WHERE a.id = $1
	`
	getArtistByMBIDQuery = `
		SELECT a.id, a.name, a.mbid, a.fanart, a.fanart_sync_time, a.hero_fanart_image_id, a.official_site_check_time, a.activity_ended, a.listening_mbid, a.mbid_status, a.known_names, ` + artistOrganizerColumn + `
		FROM artists a
		WHERE a.mbid = $1
	`
	updateFanartQuery = `
		UPDATE artists SET fanart = $2, fanart_sync_time = $3 WHERE id = $1 AND mbid = $4
	`
	// An artist qualifies with a hero or with an artist_background image.
	// The containment test is true for an array holding any object, and false
	// for a missing key, an empty array and the JSON null that an artist
	// whose fanart has no backgrounds stores (a nil slice marshals to null).
	// The artist-hero-mirror job's database role may read only artists, so the
	// Organizer column other queries select (it reads organizer_artists) is a
	// NULL here; the candidates carry no OrganizerID.
	listHeroCandidatesQuery = `
		SELECT a.id, a.name, a.mbid, a.fanart, a.fanart_sync_time, a.hero_fanart_image_id, a.official_site_check_time, a.activity_ended, a.listening_mbid, a.mbid_status, a.known_names, NULL::uuid
		FROM artists a
		WHERE a.hero_fanart_image_id IS NOT NULL
		   OR a.fanart->'artistbackground' @> '[{}]'::jsonb
		ORDER BY a.id
	`
	updateArtistHeroQuery = `
		UPDATE artists SET hero_fanart_image_id = $2 WHERE id = $1
	`
	artistExistsQuery = `
		SELECT EXISTS (SELECT 1 FROM artists WHERE id = $1)
	`
	listStaleOrMissingFanartQuery = `
		SELECT a.id, a.name, a.mbid, a.fanart, a.fanart_sync_time, a.hero_fanart_image_id, a.official_site_check_time, a.activity_ended, a.listening_mbid, a.mbid_status, a.known_names, ` + artistOrganizerColumn + `
		FROM artists a
		WHERE a.fanart_sync_time IS NULL
		   OR (a.fanart_sync_time < $1
		       AND EXISTS (SELECT 1 FROM followed_artists f WHERE f.artist_id = a.id))
		ORDER BY a.fanart_sync_time ASC NULLS FIRST, a.id ASC
		LIMIT $2
	`
	getOfficialSiteQuery = `
		SELECT id, artist_id, url, url_decided_by
		FROM artist_official_site
		WHERE artist_id = $1
	`
	insertOfficialSiteQuery = `
		INSERT INTO artist_official_site (id, artist_id, url, url_decided_by)
		VALUES ($1, $2, $3, $4)
	`
	// A value read from the catalog for an MBID is stored only while the
	// artist still has that MBID.
	updateArtistNameQuery = `
		UPDATE artists SET name = $3 WHERE id = $1 AND mbid = $2
	`
	updateArtistActivityEndedQuery = `
		UPDATE artists SET activity_ended = $3 WHERE id = $1 AND mbid = $2
	`
	updateArtistKnownNamesQuery = `
		UPDATE artists SET known_names = $3 WHERE id = $1 AND mbid = $2
	`
	// The slot comes from the UUID's last two bytes, which UUIDv7 fills with
	// random bits, so artists spread evenly and an artist never changes slot.
	// An artist whose MBID the catalog merged is due on every slot, so it takes
	// the surviving MBID the next day; it then has no redirect and is back in
	// its own slot only.
	listArtistsRefreshDueQuery = `
		SELECT a.id, a.name, a.mbid, a.fanart, a.fanart_sync_time, a.hero_fanart_image_id, a.official_site_check_time, a.activity_ended, a.listening_mbid, a.mbid_status, a.known_names, ` + artistOrganizerColumn + `
		FROM artists a
		WHERE ((get_byte(uuid_send(a.id), 14) << 8) | get_byte(uuid_send(a.id), 15)) % $1 = $2
		   OR EXISTS (SELECT 1 FROM musicbrainz.artist_redirects r WHERE r.merged_mbid = a.mbid)
		ORDER BY a.id
	`
	listStaleOfficialSiteQuery = `
		SELECT a.id, a.name, a.mbid, a.fanart, a.fanart_sync_time, a.hero_fanart_image_id, a.official_site_check_time, a.activity_ended, a.listening_mbid, a.mbid_status, a.known_names, ` + artistOrganizerColumn + `
		FROM artists a
		WHERE EXISTS (SELECT 1 FROM followed_artists f WHERE f.artist_id = a.id)
		  AND (a.official_site_check_time IS NULL OR a.official_site_check_time < $1)
		ORDER BY a.official_site_check_time ASC NULLS FIRST, a.id ASC
		LIMIT $2
	`
	updateOfficialSiteURLQuery = `
		UPDATE artist_official_site SET url = $2, url_decided_by = $3 WHERE artist_id = $1
	`
	listArtistsByMBIDStatusQuery = `
		SELECT a.id, a.name, a.mbid, a.fanart, a.fanart_sync_time, a.hero_fanart_image_id, a.official_site_check_time, a.activity_ended, a.listening_mbid, a.mbid_status, a.known_names, ` + artistOrganizerColumn + `
		FROM artists a
		WHERE a.mbid_status = $1
		ORDER BY a.id
	`
	markArtistMBIDAmbiguousQuery = `
		UPDATE artists SET mbid_status = 'ambiguous', mbid_candidates = $3
		WHERE id = $1 AND mbid = $2 AND mbid_status = 'unverified'
	`
	lockArtistForMBIDUpdateQuery = `
		SELECT mbid, mbid_status FROM artists WHERE id = $1 FOR UPDATE
	`
	artistMBIDTakenQuery = `
		SELECT EXISTS (
			SELECT 1 FROM artists
			WHERE id <> $1 AND (mbid = $2 OR listening_mbid = $2)
		)
	`
	// The merged and the surviving MBID name one performer, so nothing else
	// about the artist changes.
	updateArtistMergedMBIDQuery = `
		UPDATE artists SET mbid = $2 WHERE id = $1
	`
	// What was read from the replaced MBID's person is cleared with it;
	// listening_mbid is kept.
	updateArtistMBIDQuery = `
		UPDATE artists
		SET mbid = $2,
		    name = $3,
		    activity_ended = $4,
		    mbid_status = 'verified',
		    mbid_candidates = NULL,
		    known_names = $5,
		    fanart = NULL,
		    fanart_sync_time = NULL,
		    official_site_check_time = NULL
		WHERE id = $1
	`
	verifyArtistMBIDQuery = `
		UPDATE artists SET name = $2, activity_ended = $3, known_names = $4, mbid_status = 'verified', mbid_candidates = NULL WHERE id = $1
	`
	deleteArtistOfficialSiteQuery = `
		DELETE FROM artist_official_site WHERE artist_id = $1
	`
	markOfficialSiteCheckedQuery = `
		UPDATE artists SET official_site_check_time = $2 WHERE id = $1
	`
)

// NewArtistRepository creates a new artist repository instance.
func NewArtistRepository(db *Database, announcer Announcer) *ArtistRepository {
	return &ArtistRepository{db: db, announcer: announcer}
}

// artistOrganizerColumn selects, for an artist aliased a, the Organizer that
// represents it (NULL when none), in the last column scanArtist expects.
const artistOrganizerColumn = `(SELECT oa.organizer_id FROM organizer_artists oa WHERE oa.artist_id = a.id)`

// scanArtist scans a row into an Artist entity including nullable fanart and
// official site check columns. The row selects id, name, mbid, fanart,
// fanart_sync_time, hero_fanart_image_id, official_site_check_time, activity_ended, listening_mbid,
// mbid_status, known_names and artistOrganizerColumn, in that order, then the
// columns extra scans into (Get adds mbid_candidates).
func scanArtist(scan func(dest ...any) error, extra ...any) (*entity.Artist, error) {
	var a entity.Artist
	var fanartJSON []byte
	var syncedAt *time.Time
	var heroFanartImageID sql.NullString
	var officialSiteCheckedAt sql.NullTime
	var listeningMBID sql.NullString

	dest := append([]any{&a.ID, &a.Name, &a.MBID, &fanartJSON, &syncedAt, &heroFanartImageID, &officialSiteCheckedAt, &a.ActivityEnded, &listeningMBID, &a.MBIDStatus, &a.KnownNames, &a.OrganizerID}, extra...)
	if err := scan(dest...); err != nil {
		return nil, err
	}
	if listeningMBID.Valid {
		a.ListeningMBID = &listeningMBID.String
	}
	if heroFanartImageID.Valid {
		a.HeroFanartImageID = &heroFanartImageID.String
	}
	if officialSiteCheckedAt.Valid {
		a.OfficialSiteCheckTime = &officialSiteCheckedAt.Time
	}

	if len(fanartJSON) > 0 {
		var f entity.Fanart
		if err := json.Unmarshal(fanartJSON, &f); err != nil {
			return nil, err
		}
		a.Fanart = &f
	}
	a.FanartSyncTime = syncedAt

	return &a, nil
}

// countArtistsRegisteredSinceQuery counts by the primary key: a UUIDv7 id
// starts with the time it was made.
const countArtistsRegisteredSinceQuery = `SELECT count(*) FROM artists WHERE id >= $1`

// CountRegisteredSince implements [entity.ArtistRepository].
func (r *ArtistRepository) CountRegisteredSince(ctx context.Context, since time.Time) (int, error) {
	var count int
	if err := r.db.Pool.QueryRow(ctx, countArtistsRegisteredSinceQuery, entity.FirstIDAt(since)).Scan(&count); err != nil {
		return 0, toAppErr(err, "failed to count the new artists")
	}
	return count, nil
}

// Create registers the given artists neither of whose MBIDs is the mbid or
// listening_mbid of a registered artist, with an unnest bulk insert, under the
// lock UpdateMBID and UpdateMergedMBID share. An MBID of such an artist that
// the catalog merged is first replaced with the surviving one, and of the
// artists then sharing an MBID only the one entity.MergeArtistsByMBID keeps is
// inserted. It returns, for each given artist in input order, the registered
// artist found under either of its MBIDs. The given artists are not changed
// apart from the id a new one without an id gets.
//
// # Announces
//
// ARTIST.created with each Artist this call inserted, in the transaction of
// the insert. Nothing for an MBID already registered, also when a concurrent
// call registered it first.
func (r *ArtistRepository) Create(ctx context.Context, artists ...*entity.Artist) ([]*entity.Artist, error) {
	if len(artists) == 0 {
		return []*entity.Artist{}, nil
	}

	// Every given artist is checked, also one that turns out to be registered.
	if _, err := entity.MergeArtistsByMBID(artists); err != nil {
		return nil, err
	}

	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return nil, toAppErr(err, "failed to begin artist create transaction")
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, artistMBIDLockQuery); err != nil {
		return nil, toAppErr(err, "failed to lock artist mbids")
	}

	given, unregistered, err := resolveUnregistered(ctx, tx, artists)
	if err != nil {
		return nil, err
	}
	merged, err := entity.MergeArtistsByMBID(unregistered)
	if err != nil {
		return nil, err
	}
	cols, err := newArtistColumns(merged)
	if err != nil {
		return nil, err
	}
	inserted, err := insertArtists(ctx, tx, cols)
	if err != nil {
		return nil, err
	}

	// Fetch back all registered artists (new and pre-existing) by MBID.
	byMBID, created, err := fetchRegistered(ctx, tx, givenMBIDs(given), inserted)
	if err != nil {
		return nil, err
	}
	if err := announceAll(ctx, r.announcer, tx, entity.SubjectArtistCreated, created); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, toAppErr(err, "failed to commit artist create transaction")
	}

	result := registeredInInputOrder(given, byMBID)

	r.db.logger.Info(ctx, "artists created",
		slog.String("entityType", "artist"),
		slog.Int("count", len(result)),
	)

	return result, nil
}

// resolveUnregistered returns the given artists (nil ones skipped) as given,
// in input order, and those of them neither of whose MBIDs is registered. In
// both, an unregistered artist whose MBID the catalog merged is a copy with the
// surviving MBID; its listening MBID stays as given. It runs under the artist
// MBID lock, so the answer holds until the transaction ends.
func resolveUnregistered(ctx context.Context, tx pgx.Tx, artists []*entity.Artist) (given, unregistered []*entity.Artist, err error) {
	given = make([]*entity.Artist, 0, len(artists))
	mbids := make([]string, 0, len(artists))
	listeningMBIDs := make([]*string, 0, len(artists))
	for _, a := range artists {
		if a == nil {
			continue
		}
		given = append(given, a)
		mbids = append(mbids, a.MBID)
		listeningMBIDs = append(listeningMBIDs, a.ListeningMBID)
	}

	rows, err := tx.Query(ctx, selectUnregisteredArtistsQuery, mbids, listeningMBIDs)
	if err != nil {
		return nil, nil, toAppErr(err, "failed to select the unregistered artists")
	}
	var (
		position  int
		surviving *string
	)
	_, err = pgx.ForEachRow(rows, []any{&position, &surviving}, func() error {
		a := given[position-1]
		if surviving != nil {
			resolved := *a
			resolved.MBID = *surviving
			// An artist without an id gets one on the copy that is inserted.
			a = &resolved
			given[position-1] = a
		}
		unregistered = append(unregistered, a)
		return nil
	})
	if err != nil {
		return nil, nil, toAppErr(err, "failed to scan the unregistered artists")
	}
	return given, unregistered, nil
}

// fetchRegistered reads the artists of the given MBIDs, an MBID matching an
// artist's mbid or listening_mbid. It returns them keyed by both MBIDs, and
// the ones whose ids are in inserted, in read order.
func fetchRegistered(ctx context.Context, tx pgx.Tx, mbids []string, inserted map[string]bool) (map[string]*entity.Artist, []*entity.Artist, error) {
	rows, err := tx.Query(ctx, selectArtistsByMBIDsQuery, mbids)
	if err != nil {
		return nil, nil, toAppErr(err, "failed to select artists by mbids")
	}
	registered, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*entity.Artist, error) {
		return scanArtistWithCandidates(row.Scan)
	})
	if err != nil {
		return nil, nil, toAppErr(err, "failed to scan artists by mbids")
	}

	byMBID := make(map[string]*entity.Artist, len(registered))
	var created []*entity.Artist
	for _, a := range registered {
		for _, mbid := range a.MBIDs() {
			byMBID[mbid] = a
		}
		if inserted[a.ID] {
			created = append(created, a)
		}
	}
	return byMBID, created, nil
}

// artistColumns are the parallel columns of the bulk insert.
type artistColumns struct {
	ids, names, mbids, statuses []string
	// listeningMBIDs holds nil for an artist without a listening MBID.
	listeningMBIDs []*string
	activityEnded  []bool
	// knownNames holds each artist's known names as a JSON array: unnest
	// cannot take one array per row.
	knownNames []string
}

// newArtistColumns returns the artists as the parallel columns of the bulk
// insert, giving an artist with no id a new one and an artist with no
// MBIDStatus Unverified. Each artist's known names are its given ones and its
// name.
func newArtistColumns(artists []*entity.Artist) (artistColumns, error) {
	var c artistColumns
	for _, a := range artists {
		if a.ID == "" {
			a.ID = entity.NewID()
		}
		status := a.MBIDStatus
		if status == "" {
			status = entity.MBIDStatusUnverified
		}
		c.ids = append(c.ids, a.ID)
		c.names = append(c.names, a.Name)
		c.mbids = append(c.mbids, a.MBID)
		c.listeningMBIDs = append(c.listeningMBIDs, a.ListeningMBID)
		c.statuses = append(c.statuses, string(status))
		c.activityEnded = append(c.activityEnded, a.ActivityEnded)
		known, err := json.Marshal(knownNamesWith(a.Name, a.KnownNames))
		if err != nil {
			return artistColumns{}, apperr.Wrap(err, codes.Internal, "failed to marshal known names")
		}
		c.knownNames = append(c.knownNames, string(known))
	}
	return c, nil
}

// knownNamesWith returns the known names to store for an artist of the given
// name: the given known names, with the name added when missing.
func knownNamesWith(name string, knownNames []string) []string {
	return entity.NewKnownNames(append([]string{name}, knownNames...)...)
}

// givenMBIDs returns every MBID and listening MBID of the given artists (nil
// ones skipped).
func givenMBIDs(artists []*entity.Artist) []string {
	mbids := make([]string, 0, 2*len(artists))
	for _, a := range artists {
		if a != nil {
			mbids = append(mbids, a.MBIDs()...)
		}
	}
	return mbids
}

// registeredInInputOrder gives each given artist (nil ones skipped) the
// registered artist found under its listening MBID or its MBID, in input
// order.
func registeredInInputOrder(artists []*entity.Artist, byMBID map[string]*entity.Artist) []*entity.Artist {
	result := make([]*entity.Artist, 0, len(artists))
	for _, a := range artists {
		if a == nil {
			continue
		}
		for _, mbid := range a.MBIDs() {
			if reg, ok := byMBID[mbid]; ok {
				result = append(result, reg)
				break
			}
		}
	}
	return result
}

// insertArtists bulk-inserts the artists and returns the ids this call
// inserted: RETURNING yields only those, since an artist found under a
// registered MBID, also one a concurrent call inserted first, inserts nothing.
func insertArtists(ctx context.Context, tx pgx.Tx, c artistColumns) (map[string]bool, error) {
	inserted := map[string]bool{}
	if len(c.ids) == 0 {
		return inserted, nil
	}
	insRows, err := tx.Query(ctx, insertArtistsWithMBIDUnnestQuery, c.ids, c.names, c.mbids, c.listeningMBIDs, c.statuses, c.activityEnded, c.knownNames)
	if err != nil {
		return nil, toAppErr(err, "failed to bulk insert artists with MBID", slog.Int("count", len(c.ids)))
	}
	newIDs, err := pgx.CollectRows(insRows, pgx.RowTo[string])
	if err != nil {
		return nil, toAppErr(err, "failed to bulk insert artists with MBID", slog.Int("count", len(c.ids)))
	}
	for _, id := range newIDs {
		inserted[id] = true
	}
	return inserted, nil
}

// ListByMBIDs retrieves artists matching the provided MusicBrainz IDs.
// The result order matches the input mbids order. Unknown MBIDs are silently skipped.
func (r *ArtistRepository) ListByMBIDs(ctx context.Context, mbids []string) ([]*entity.Artist, error) {
	if len(mbids) == 0 {
		return []*entity.Artist{}, nil
	}

	rows, err := r.db.Pool.Query(ctx, selectArtistsByMBIDsQuery, mbids)
	if err != nil {
		return nil, toAppErr(err, "failed to list artists by mbids", slog.Int("count", len(mbids)))
	}
	defer rows.Close()

	var artists []*entity.Artist
	for rows.Next() {
		a, err := scanArtistWithCandidates(rows.Scan)
		if err != nil {
			return nil, toAppErr(err, "failed to scan artist")
		}
		artists = append(artists, a)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "error iterating artist rows by mbids")
	}
	return artists, nil
}

// List retrieves all artists from the database.
func (r *ArtistRepository) List(ctx context.Context) ([]*entity.Artist, error) {
	rows, err := r.db.Pool.Query(ctx, listArtistsQuery)
	if err != nil {
		return nil, toAppErr(err, "failed to list artists")
	}
	defer rows.Close()

	var artists []*entity.Artist
	for rows.Next() {
		a, err := scanArtist(rows.Scan)
		if err != nil {
			return nil, toAppErr(err, "failed to scan artist")
		}
		artists = append(artists, a)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "error iterating artist rows")
	}
	return artists, nil
}

// Get retrieves an artist by ID.
func (r *ArtistRepository) Get(ctx context.Context, id string) (*entity.Artist, error) {
	a, err := scanArtistWithCandidates(r.db.Pool.QueryRow(ctx, getArtistWithCandidatesQuery, id).Scan)
	if err != nil {
		return nil, toAppErr(err, "failed to get artist", slog.String("id", id))
	}
	return a, nil
}

// scanArtistWithCandidates scans a row of scanArtist's columns followed by
// mbid_candidates.
func scanArtistWithCandidates(scan func(dest ...any) error) (*entity.Artist, error) {
	var candidatesJSON []byte
	a, err := scanArtist(scan, &candidatesJSON)
	if err != nil {
		return nil, err
	}
	if a.MBIDCandidates, err = decodeMBIDCandidates(candidatesJSON); err != nil {
		return nil, err
	}
	return a, nil
}

// GetByMBID retrieves an artist by MusicBrainz ID.
func (r *ArtistRepository) GetByMBID(ctx context.Context, mbid string) (*entity.Artist, error) {
	row := r.db.Pool.QueryRow(ctx, getArtistByMBIDQuery, mbid)
	a, err := scanArtist(row.Scan)
	if err != nil {
		return nil, toAppErr(err, "failed to get artist by mbid", slog.String("mbid", mbid))
	}
	return a, nil
}

// UpdateName sets the display name read for mbid, only while the artist still
// has that MBID: UpdateMBID may have replaced it since.
func (r *ArtistRepository) UpdateName(ctx context.Context, id, mbid, name string) (bool, error) {
	stored, err := r.execWhileMBID(ctx, updateArtistNameQuery, "name", id, mbid, name)
	if err != nil || !stored {
		return false, err
	}

	r.db.logger.Info(ctx, "artist name updated",
		slog.String("entityType", "artist"),
		slog.String("id", id),
		slog.String("name", name),
	)
	return true, nil
}

// UpdateKnownNames replaces the known names read for mbid, only while the
// artist still has that MBID.
//
// # Announces
//
// Nothing.
func (r *ArtistRepository) UpdateKnownNames(ctx context.Context, id, mbid string, names []string) error {
	_, err := r.execWhileMBID(ctx, updateArtistKnownNamesQuery, "known names", id, mbid, entity.NewKnownNames(names...))
	return err
}

// execWhileMBID runs query, an update of one value of the artist with the id $1
// that applies only while its mbid is $2 (and whatever else query checks), and
// reports whether it stored the value. It stores nothing and succeeds when the
// artist was changed meanwhile, and fails with NotFound when no artist has the id. what names the value
// in errors and logs.
func (r *ArtistRepository) execWhileMBID(ctx context.Context, query, what, id, mbid string, value any) (bool, error) {
	tag, err := r.db.Pool.Exec(ctx, query, id, mbid, value)
	if err != nil {
		return false, toAppErr(err, "failed to update artist "+what, slog.String("id", id))
	}
	if tag.RowsAffected() > 0 {
		return true, nil
	}

	var exists bool
	if err := r.db.Pool.QueryRow(ctx, artistExistsQuery, id).Scan(&exists); err != nil {
		return false, toAppErr(err, "failed to check the artist", slog.String("id", id))
	}
	if !exists {
		return false, apperr.New(codes.NotFound, "artist not found", slog.String("id", id))
	}
	r.db.logger.Info(ctx, "artist "+what+" not stored: the artist's MBID or its status changed after it was read",
		slog.String("id", id),
		slog.String("mbid", mbid),
	)
	return false, nil
}

// UpdateMBID sets the artist's MBID, name, activity status and known names and
// marks its MBID Verified, keeping its listening_mbid; a changed MBID also clears what
// was read from the replaced MBID's person (images, official site, check
// time). It runs in one transaction under the lock Create shares and the
// artist's row lock.
//
// # Announces
//
// Nothing.
func (r *ArtistRepository) UpdateMBID(ctx context.Context, id, mbid, name string, activityEnded bool, knownNames []string) error {
	_, err := r.updateMBID(ctx, id, nil, mbid, name, activityEnded, knownNames)
	return err
}

// VerifyMBID runs UpdateMBID only while the artist is Unverified with the MBID
// lookedUp, checked under the artist's row lock, and reports whether it did.
//
// # Announces
//
// Nothing.
func (r *ArtistRepository) VerifyMBID(ctx context.Context, id, lookedUp, mbid, name string, activityEnded bool, knownNames []string) (bool, error) {
	return r.updateMBID(ctx, id, &lookedUp, mbid, name, activityEnded, knownNames)
}

// updateMBID is UpdateMBID, and VerifyMBID when lookedUp is given.
func (r *ArtistRepository) updateMBID(ctx context.Context, id string, lookedUp *string, mbid, name string, activityEnded bool, knownNames []string) (bool, error) {
	if err := entity.ValidateMBID(mbid); err != nil {
		return false, err
	}

	known := knownNamesWith(name, knownNames)

	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return false, toAppErr(err, "failed to begin artist mbid update transaction")
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(ctx) }()

	current, status, err := lockForMBIDUpdate(ctx, tx, id)
	if err != nil {
		return false, err
	}
	if lookedUp != nil && (status != entity.MBIDStatusUnverified || current != *lookedUp) {
		return false, nil
	}
	if current == mbid {
		if _, err := tx.Exec(ctx, verifyArtistMBIDQuery, id, name, activityEnded, known); err != nil {
			return false, toAppErr(err, "failed to verify artist mbid", slog.String("id", id))
		}
		if err := tx.Commit(ctx); err != nil {
			return false, toAppErr(err, "failed to commit artist mbid update transaction")
		}
		return true, nil
	}

	if err := replaceMBID(ctx, tx, id, mbid, name, activityEnded, known); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, toAppErr(err, "failed to commit artist mbid update transaction")
	}

	r.db.logger.Info(ctx, "artist mbid replaced",
		slog.String("entityType", "artist"),
		slog.String("id", id),
		slog.String("old_mbid", current),
		slog.String("new_mbid", mbid),
	)
	return true, nil
}

// UpdateMergedMBID gives the artist the MBID the catalog merged its MBID
// into, changing no other column, only while its mbid is still merged. It runs
// in one transaction under the lock Create and UpdateMBID share and the
// artist's row lock.
//
// # Announces
//
// Nothing.
func (r *ArtistRepository) UpdateMergedMBID(ctx context.Context, id, merged, into string) error {
	if err := entity.ValidateMBID(into); err != nil {
		return err
	}

	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return toAppErr(err, "failed to begin artist merged mbid transaction")
	}
	// Rollback is a no-op after a successful Commit.
	defer func() { _ = tx.Rollback(ctx) }()

	current, _, err := lockForMBIDUpdate(ctx, tx, id)
	if err != nil {
		return err
	}
	// An admin corrected the MBID after it was read: their choice stays.
	if current != merged {
		return nil
	}
	if err := requireMBIDFree(ctx, tx, id, into); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, updateArtistMergedMBIDQuery, id, into); err != nil {
		return toAppErr(err, "failed to update artist merged mbid", slog.String("id", id))
	}
	if err := tx.Commit(ctx); err != nil {
		return toAppErr(err, "failed to commit artist merged mbid transaction")
	}

	r.db.logger.Info(ctx, "artist mbid followed a catalog merge",
		slog.String("entityType", "artist"),
		slog.String("id", id),
		slog.String("old_mbid", merged),
		slog.String("new_mbid", into),
	)
	return nil
}

// lockForMBIDUpdate takes the lock Create shares and the artist's row lock,
// and returns the artist's MBID and MBIDStatus.
func lockForMBIDUpdate(ctx context.Context, tx pgx.Tx, id string) (mbid string, status entity.MBIDStatus, err error) {
	if _, err := tx.Exec(ctx, artistMBIDLockQuery); err != nil {
		return "", "", toAppErr(err, "failed to lock artist mbids")
	}
	if err := tx.QueryRow(ctx, lockArtistForMBIDUpdateQuery, id).Scan(&mbid, &status); err != nil {
		return "", "", toAppErr(err, "failed to lock artist for mbid update", slog.String("id", id))
	}
	return mbid, status, nil
}

// requireMBIDFree fails with AlreadyExists when an artist other than id has
// mbid as its mbid or listening_mbid.
func requireMBIDFree(ctx context.Context, tx pgx.Tx, id, mbid string) error {
	var taken bool
	if err := tx.QueryRow(ctx, artistMBIDTakenQuery, id, mbid).Scan(&taken); err != nil {
		return toAppErr(err, "failed to check whether the mbid belongs to another artist", slog.String("id", id))
	}
	if taken {
		return apperr.New(codes.AlreadyExists, "another artist has the mbid", slog.String("id", id), slog.String("mbid", mbid))
	}
	return nil
}

// replaceMBID gives the locked artist another MBID and removes the official
// site of the replaced one.
func replaceMBID(ctx context.Context, tx pgx.Tx, id, mbid, name string, activityEnded bool, known []string) error {
	if err := requireMBIDFree(ctx, tx, id, mbid); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, updateArtistMBIDQuery, id, mbid, name, activityEnded, known); err != nil {
		return toAppErr(err, "failed to update artist mbid", slog.String("id", id))
	}
	if _, err := tx.Exec(ctx, deleteArtistOfficialSiteQuery, id); err != nil {
		return toAppErr(err, "failed to remove the official site of the replaced mbid", slog.String("id", id))
	}
	return nil
}

// MarkMBIDAmbiguous sets the artist's MBID status to ambiguous and records the
// catalog artists that were compared, in one UPDATE that applies only while the
// artist is Unverified with the MBID lookedUp.
//
// # Announces
//
// Nothing.
func (r *ArtistRepository) MarkMBIDAmbiguous(ctx context.Context, id, lookedUp string, candidates []*entity.CatalogArtist) (bool, error) {
	encoded, err := encodeMBIDCandidates(candidates)
	if err != nil {
		return false, toAppErr(err, "failed to encode the mbid candidates", slog.String("id", id))
	}
	return r.execWhileMBID(ctx, markArtistMBIDAmbiguousQuery, "mbid status", id, lookedUp, encoded)
}

// ListByMBIDStatus returns the artists in the MBID status, oldest first: ids
// are UUIDv7, so id order is registration order.
func (r *ArtistRepository) ListByMBIDStatus(ctx context.Context, status entity.MBIDStatus) ([]*entity.Artist, error) {
	rows, err := r.db.Pool.Query(ctx, listArtistsByMBIDStatusQuery, string(status))
	if err != nil {
		return nil, toAppErr(err, "failed to list artists by mbid status", slog.String("mbid_status", string(status)))
	}
	artists, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*entity.Artist, error) {
		return scanArtist(row.Scan)
	})
	if err != nil {
		return nil, toAppErr(err, "failed to scan artists by mbid status")
	}
	if artists == nil {
		artists = []*entity.Artist{}
	}
	return artists, nil
}

// UpdateActivityEnded sets whether the artist's activity has ended, as read for
// mbid, only while the artist still has that MBID.
func (r *ArtistRepository) UpdateActivityEnded(ctx context.Context, id, mbid string, ended bool) error {
	_, err := r.execWhileMBID(ctx, updateArtistActivityEndedQuery, "activity ended", id, mbid, ended)
	return err
}

// ListRefreshDue returns the artists in the given slot out of slots, ordered by id.
func (r *ArtistRepository) ListRefreshDue(ctx context.Context, slots, slot int) ([]*entity.Artist, error) {
	if slots <= 0 || slot < 0 || slot >= slots {
		return nil, apperr.New(codes.InvalidArgument, "slot must be in [0, slots)",
			slog.Int("slots", slots), slog.Int("slot", slot))
	}

	rows, err := r.db.Pool.Query(ctx, listArtistsRefreshDueQuery, slots, slot)
	if err != nil {
		return nil, toAppErr(err, "failed to list refresh-due artists", slog.Int("slot", slot))
	}
	defer rows.Close()

	artists := []*entity.Artist{}
	for rows.Next() {
		a, err := scanArtist(rows.Scan)
		if err != nil {
			return nil, toAppErr(err, "failed to scan artist")
		}
		artists = append(artists, a)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "error iterating refresh-due artist rows")
	}
	return artists, nil
}

// CreateOfficialSite saves the official site for an artist.
func (r *ArtistRepository) CreateOfficialSite(ctx context.Context, site *entity.OfficialSite) error {
	_, err := r.db.Pool.Exec(ctx, insertOfficialSiteQuery, site.ID, site.ArtistID, site.URL, string(site.URLDecidedBy))
	if err != nil {
		return toAppErr(err, "failed to create official site", slog.String("artist_id", site.ArtistID))
	}

	r.db.logger.Info(ctx, "official site created",
		slog.String("entityType", "artist_official_site"),
		slog.String("artistID", site.ArtistID),
	)
	return nil
}

// GetOfficialSite retrieves the official site for an artist.
func (r *ArtistRepository) GetOfficialSite(ctx context.Context, artistID string) (*entity.OfficialSite, error) {
	var s entity.OfficialSite
	err := r.db.Pool.QueryRow(ctx, getOfficialSiteQuery, artistID).Scan(
		&s.ID, &s.ArtistID, &s.URL, &s.URLDecidedBy,
	)
	if err != nil {
		return nil, toAppErr(err, "failed to get official site", slog.String("artist_id", artistID))
	}
	return &s, nil
}

// UpdateFanart replaces the cached fanart.tv data for an artist, only while
// the artist still has the MBID the images were resolved for: UpdateMBID may
// have replaced it since.
func (r *ArtistRepository) UpdateFanart(ctx context.Context, id, mbid string, fanart *entity.Fanart, syncTime time.Time) error {
	var fanartJSON []byte
	if fanart != nil {
		var err error
		fanartJSON, err = json.Marshal(fanart)
		if err != nil {
			return apperr.Wrap(err, codes.Internal, "failed to marshal fanart data")
		}
	}

	tag, err := r.db.Pool.Exec(ctx, updateFanartQuery, id, fanartJSON, syncTime, mbid)
	if err != nil {
		return toAppErr(err, "failed to update fanart", slog.String("id", id))
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := r.db.Pool.QueryRow(ctx, artistExistsQuery, id).Scan(&exists); err != nil {
			return toAppErr(err, "failed to check the artist", slog.String("id", id))
		}
		if !exists {
			return apperr.New(codes.NotFound, "artist not found")
		}
		r.db.logger.Info(ctx, "artist fanart not stored: the artist's MBID changed after the images were resolved",
			slog.String("id", id),
			slog.String("mbid", mbid),
		)
		return nil
	}

	r.db.logger.Info(ctx, "artist fanart updated",
		slog.String("entityType", "artist"),
		slog.String("id", id),
	)
	return nil
}

// ListHeroCandidates returns every artist that has an artist_background image
// or a hero_fanart_image_id, ordered by id, without its OrganizerID: the
// query reads only the artists table.
func (r *ArtistRepository) ListHeroCandidates(ctx context.Context) ([]*entity.Artist, error) {
	rows, err := r.db.Pool.Query(ctx, listHeroCandidatesQuery)
	if err != nil {
		return nil, toAppErr(err, "failed to list artists for hero mirroring")
	}
	artists, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*entity.Artist, error) {
		return scanArtist(row.Scan)
	})
	if err != nil {
		return nil, toAppErr(err, "failed to scan artists for hero mirroring")
	}
	return artists, nil
}

// UpdateHero records the catalog image id the artist's hero was made from, or
// removes it when fanartImageID is nil. It changes no other column.
func (r *ArtistRepository) UpdateHero(ctx context.Context, id string, fanartImageID *string) error {
	tag, err := r.db.Pool.Exec(ctx, updateArtistHeroQuery, id, fanartImageID)
	if err != nil {
		return toAppErr(err, "failed to update artist hero", slog.String("id", id))
	}
	if tag.RowsAffected() == 0 {
		return apperr.New(codes.NotFound, "artist not found")
	}
	return nil
}

// ListStaleOrMissingFanart returns artists whose images are due for a check at
// now: never checked, or followed by at least one user and last checked longer
// ago than staleAge. Never-checked artists come first, then the oldest checks.
func (r *ArtistRepository) ListStaleOrMissingFanart(ctx context.Context, now time.Time, staleAge time.Duration, limit int) ([]*entity.Artist, error) {
	staleThreshold := now.Add(-staleAge)

	rows, err := r.db.Pool.Query(ctx, listStaleOrMissingFanartQuery, staleThreshold, limit)
	if err != nil {
		return nil, toAppErr(err, "failed to list stale or missing fanart")
	}
	defer rows.Close()

	var artists []*entity.Artist
	for rows.Next() {
		a, err := scanArtist(rows.Scan)
		if err != nil {
			return nil, toAppErr(err, "failed to scan artist")
		}
		artists = append(artists, a)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "error iterating stale fanart rows")
	}
	return artists, nil
}

// ListStaleOfficialSite returns followed artists whose official site is due
// for a check. Never-checked artists come first, then the oldest checks.
func (r *ArtistRepository) ListStaleOfficialSite(ctx context.Context, now time.Time, age time.Duration, limit int) ([]*entity.Artist, error) {
	staleThreshold := now.Add(-age)

	rows, err := r.db.Pool.Query(ctx, listStaleOfficialSiteQuery, staleThreshold, limit)
	if err != nil {
		return nil, toAppErr(err, "failed to list stale official sites")
	}
	defer rows.Close()

	artists := []*entity.Artist{}
	for rows.Next() {
		a, err := scanArtist(rows.Scan)
		if err != nil {
			return nil, toAppErr(err, "failed to scan artist")
		}
		artists = append(artists, a)
	}
	if err := rows.Err(); err != nil {
		return nil, toAppErr(err, "error iterating stale official site rows")
	}
	return artists, nil
}

// UpdateOfficialSiteURL replaces the URL of the artist's official site and who
// decided it, keeping the site's id.
func (r *ArtistRepository) UpdateOfficialSiteURL(ctx context.Context, artistID, url string, by entity.OfficialSiteDecider) error {
	if err := entity.ValidateOfficialSiteURL(url); err != nil {
		return err
	}

	tag, err := r.db.Pool.Exec(ctx, updateOfficialSiteURLQuery, artistID, url, string(by))
	if err != nil {
		return toAppErr(err, "failed to update official site url", slog.String("artist_id", artistID))
	}
	if tag.RowsAffected() == 0 {
		return apperr.New(codes.NotFound, "official site not found")
	}

	r.db.logger.Info(ctx, "official site url updated",
		slog.String("entityType", "artist_official_site"),
		slog.String("artistID", artistID),
	)
	return nil
}

// MarkOfficialSiteChecked records when the artist's official site was last checked.
func (r *ArtistRepository) MarkOfficialSiteChecked(ctx context.Context, artistID string, checkTime time.Time) error {
	tag, err := r.db.Pool.Exec(ctx, markOfficialSiteCheckedQuery, artistID, checkTime)
	if err != nil {
		return toAppErr(err, "failed to mark official site checked", slog.String("artist_id", artistID))
	}
	if tag.RowsAffected() == 0 {
		return apperr.New(codes.NotFound, "artist not found")
	}
	return nil
}
