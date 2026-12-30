package entity

import "context"

// CatalogRedirect records that the music catalog merged one MBID into another:
// a lookup of MergedMBID resolves to the artist MBID.
type CatalogRedirect struct {
	// MergedMBID is the MBID that no longer names an artist.
	MergedMBID string
	// MBID is the MBID of the artist it was merged into.
	MBID string
}

// CatalogDump is what Liverty Music keeps of one full dump of the music
// catalog: every [CatalogArtist] and every merged MBID.
type CatalogDump struct {
	// ID identifies the dump, the name of its directory such as
	// "20261202-002233".
	ID string
	// Artists are the dump's catalog artists, without the special-purpose
	// artists, each once.
	Artists []*CatalogArtist
	// Redirects are the dump's merged MBIDs.
	Redirects []CatalogRedirect
}

// AppliedCatalogDump is the dump Liverty Music's copy of the music catalog was
// last brought in line with.
type AppliedCatalogDump struct {
	// ID identifies the dump; see [CatalogDump.ID].
	ID string
	// Markets are the markets the dump was applied with, in configuration
	// order.
	Markets []Market
	// ArtistCount is the number of catalog artists the copy holds.
	ArtistCount int64
}

// MarketedCatalogArtist is a [CatalogArtist] with the configured markets it is
// relevant to (see [CatalogArtist.IsRelevantTo]).
type MarketedCatalogArtist struct {
	*CatalogArtist
	// Markets are the configured markets the artist is relevant to; none when
	// it is relevant to no market.
	Markets []Market
}

// CatalogSyncResult counts what [CatalogArtistRepository.Sync] changed in the
// copy.
type CatalogSyncResult struct {
	// Added, Changed and Removed count catalog artists the copy lacked,
	// held in a different form, or no longer holds.
	Added, Changed, Removed int
}

// CatalogSource is the music catalog's download site: where Liverty Music
// finds out which full dump the catalog published last and reads it.
type CatalogSource interface {
	// GetPublishedDump returns the identifier of the newest full dump the
	// catalog has published whose files are complete (its checksum list is
	// published). A dump whose checksum list is not published yet is passed
	// over for the one before it.
	//
	// # Possible errors
	//
	//   - NotFound: the site lists no complete dump.
	//   - Unavailable: the site cannot be reached or answers with a server
	//     error.
	GetPublishedDump(ctx context.Context) (string, error)

	// ReadDump downloads the dump and returns what Liverty Music keeps of it,
	// from the catalog's openly licensed core data only: every catalog artist
	// except the special-purpose ones, and every merged MBID.
	//
	// # Possible errors
	//
	//   - InvalidArgument: dumpID is not a dump identifier.
	//   - NotFound: the dump's checksum list does not name the core archive,
	//     or the site has no such dump.
	//   - FailedPrecondition: the dump is not in the layout this release
	//     reads: another format version, a table with another number of
	//     columns, a table missing, or a table read before the tables it
	//     depends on.
	//   - Internal: a file does not match the dump's published checksum, or
	//     the archive is damaged.
	//   - Unavailable: the site cannot be reached or stops answering.
	ReadDump(ctx context.Context, dumpID string) (*CatalogDump, error)
}

// CatalogArtistRepository is Liverty Music's copy of the music catalog as the
// import job writes it. The ports that read the copy are [ArtistSearcher],
// [NamesakeCatalog], [ArtistIdentityManager] and [OfficialSiteCatalog].
type CatalogArtistRepository interface {
	// GetAppliedDump returns the dump the last Sync applied, the markets it
	// was applied with and the number of catalog artists the copy holds; nil
	// when no dump was ever applied.
	//
	// # Possible errors
	//
	//   - Unavailable: the store cannot be reached.
	GetAppliedDump(ctx context.Context) (*AppliedCatalogDump, error)

	// Sync makes the copy hold exactly the dump's artists (each with its
	// markets) and merged MBIDs: it adds what the copy lacks, replaces what
	// differs and removes what the dump no longer has, aliases, links, merged
	// MBIDs and markets included, and records the dump as applied with
	// markets in the same transaction. A reader sees the copy before or
	// after, never between. No registered [Artist] is changed. A dump older
	// than the one the copy holds is refused, so a slow run cannot write an
	// older dump over a newer one that another run applied meanwhile.
	//
	// A dump that would add, change or remove more than maxChanges artists of
	// a copy that holds a dump is refused, because writing them would keep the
	// shared database busy. A first import has no such limit.
	//
	// A copy that holds no dump is filled in several transactions and the
	// dump is recorded only in the last one, so a Sync that fails part way
	// leaves the artists already written in the copy, records no dump, and a
	// Sync of the same dump continues from them. Until the dump is recorded
	// the copy counts as never filled.
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the copy holds a newer dump than dumpID, or the
	//     dump would make more than maxChanges changes; the copy is unchanged.
	//   - Unavailable: the store cannot be reached.
	//   - Internal: unexpected failure; a copy that holds a dump is unchanged.
	Sync(ctx context.Context, dumpID string, markets []Market, artists []MarketedCatalogArtist, redirects []CatalogRedirect, maxChanges int) (CatalogSyncResult, error)
}
