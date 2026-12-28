package entity

import "context"

// ListeningDump is what one listening dump, the listening service's published
// statistics of what each of its listeners played, says each listener played
// most over all time. It holds no listener id.
type ListeningDump struct {
	// ID identifies the dump, such as "20261215-000003".
	ID string
	// ArtistMBIDs are the MBIDs of the artists any listener played, each once
	// and in its canonical form.
	ArtistMBIDs []string
	// Listeners holds one entry for each listener of the dump: the artists
	// they played, most played first, each artist once. A listener whose
	// statistics name no artist with an MBID has an empty entry.
	Listeners [][]ArtistPlay
}

// ArtistPlay is how often one listener played one artist.
type ArtistPlay struct {
	// Artist is the artist's index in [ListeningDump.ArtistMBIDs].
	Artist int32
	// Plays is the number of plays.
	Plays int32
}

// AppliedListeningDump is the listening dump the stored similar artists were
// made from.
type AppliedListeningDump struct {
	// ID identifies the dump; see [ListeningDump.ID].
	ID string
	// ListenerCount is the number of listeners the dump had.
	ListenerCount int
}

// ListeningDumpSource is the listening service's download site: where Liverty
// Music finds out which listening dump the service published last and reads
// it.
type ListeningDumpSource interface {
	// GetPublishedListeningDump returns the identifier of the newest listening
	// dump the listening service has published completely (the checksum of its
	// statistics is published). An incomplete one is passed over for the one
	// before it.
	//
	// # Possible errors
	//
	//   - NotFound: the site lists no complete listening dump.
	//   - Unavailable: the site cannot be reached or answers with a server
	//     error.
	GetPublishedListeningDump(ctx context.Context) (string, error)

	// ReadListeningDump returns, for every listener in the dump, the artists
	// they played with the number of plays, most played first. An entry
	// without an MBID is left out, and an artist the statistics name more than
	// once for a listener is returned once with the sum of its plays. It reads
	// only the all-time artist statistics and stores nothing about a listener.
	//
	// # Possible errors
	//
	//   - InvalidArgument: dumpID is not a dump identifier.
	//   - NotFound: the site has no such dump.
	//   - FailedPrecondition: the dump does not hold the all-time artist
	//     statistics where this release reads them or holds them in a form it
	//     does not read, none of its entries naming an MBID included.
	//   - Unavailable: the site cannot be reached or stops answering before the
	//     statistics end.
	ReadListeningDump(ctx context.Context, dumpID string) (*ListeningDump, error)
}

// SimilarArtistRepository stores the similar artists of every artist, keyed by
// MBID, together with the listening dump they were made from.
type SimilarArtistRepository interface {
	// GetAppliedListeningDump returns the listening dump the last
	// ReplaceSimilar applied; nil when none was ever applied.
	//
	// # Possible errors
	//
	//   - Unavailable: the store cannot be reached.
	GetAppliedListeningDump(ctx context.Context) (*AppliedListeningDump, error)

	// ReplaceSimilar makes the store hold exactly the given lists and records
	// the dump as applied, in one step: every reader sees either all lists
	// from before or all lists from after, and a failure part way leaves both
	// the lists and the applied dump as they were. It changes no registered
	// [Artist].
	//
	// # Possible errors
	//
	//   - FailedPrecondition: the applied listening dump is newer than dumpID;
	//     nothing changes.
	//   - Unavailable: the store cannot be reached.
	//   - Internal: unexpected failure, such as an MBID that is not a UUID;
	//     nothing changes.
	ReplaceSimilar(ctx context.Context, dumpID string, listenerCount int, similar []SimilarArtists) error
}
