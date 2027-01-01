// Package entity defines core domain entities and business logic interfaces.
package entity

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"golang.org/x/text/unicode/norm"
)

// Artist represents a musical artist or group recorded in the system.
//
// Artist instances are tied to canonical MusicBrainz records via their [Artist.MBID].
// See [ArtistProto] for the wire representation.
//
// [ArtistProto]: https://github.com/liverty-music/specification/blob/main/proto/liverty_music/entity/v1/artist.proto
type Artist struct {
	// ID is the unique internal identifier for the artist (UUIDv7).
	ID string
	// Name is the display name of the artist or band.
	Name string
	// MBID is the artist's own identifier in the music catalog
	// (MusicBrainz), by which its similar artists are looked up. It differs
	// from ListeningMBID when the artist was first found under a namesake's
	// MBID and the MBID was corrected.
	MBID string
	// ListeningMBID is the MBID the artist was first found under (until
	// 2026-12 the former listening service's, which could name a namesake):
	// a later search or similar-artist result under it still resolves to the
	// artist. It equals MBID until the MBID is corrected, and never changes.
	// Nil for an artist registered from a fan's choice among an Ambiguous
	// artist's namesakes ([NewArtistFromNamesake]).
	ListeningMBID *string
	// MBIDStatus records whether MBID was checked against the music
	// catalog's artists of the same name.
	MBIDStatus MBIDStatus
	// MBIDCandidates are the well-known namesakes the MBID check recorded
	// when it marked the artist Ambiguous, in the order a fan and an admin are
	// shown them (the artist's own MBID first when it is well known), each
	// with the knowledge base's Japanese name and description. A fan who
	// follows the artist chooses among them. Nil unless MBIDStatus is
	// Ambiguous. [ArtistRepository.Get] and [ArtistRepository.ListByMBIDs]
	// fill it.
	MBIDCandidates []*CatalogArtist
	// Fanart holds cached community-curated images from fanart.tv.
	// nil when image data has not been fetched yet.
	Fanart *Fanart
	// FanartSyncTime is the timestamp of the last successful fanart.tv sync.
	// nil when no sync has occurred.
	FanartSyncTime *time.Time
	// HeroFanartImageID is the catalog id of the artist_background image the
	// artist's hero (the app's own copies, see [ArtistHero]) was made from.
	// nil when the artist has no hero. The artist's Fanart may no longer list
	// it. Only the artist-hero-mirror job changes it.
	HeroFanartImageID *string
	// OfficialSiteCheckTime is when the artist's official site was last
	// checked in MusicBrainz, whatever the check found.
	// nil when the official site has never been checked.
	OfficialSiteCheckTime *time.Time
	// ActivityEnded is true when the music catalog marks the artist's activity
	// as ended (a group dissolved, a solo artist died). It is false when the
	// catalog records no end, and before the artist is first read from the
	// catalog. A hiatus is not an ended activity.
	ActivityEnded bool
	// OrganizerID is the Organizer that represents the artist; nil when no
	// Organizer does. An artist has at most one.
	OrganizerID *string
	// KnownNames are the names the artist is found by: its name and every
	// alias the music catalog gives for it, each in the form [NormalizeName]
	// returns and each once. See [NewKnownNames].
	KnownNames []string
}

// NormalizeName returns the form of an artist name that known names are stored
// and looked up in: compatibility forms unified (Unicode NFKC), letters
// lowercased, surrounding white space removed and each inner run of white
// space made one space.
func NormalizeName(name string) string {
	return strings.Join(strings.Fields(strings.ToLower(norm.NFKC.String(name))), " ")
}

// NewKnownNames returns the known names of an artist with the given names (its
// name and aliases): each normalized and listed once, in the order first
// given. A name that normalizes to nothing is left out. The result is never
// nil.
func NewKnownNames(names ...string) []string {
	known := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		n := NormalizeName(name)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		known = append(known, n)
	}
	return known
}

// IsKnownAs reports whether the artist is known by name: whether the name's
// normalized form is among its known names.
func (a *Artist) IsKnownAs(name string) bool {
	return slices.Contains(a.KnownNames, NormalizeName(name))
}

// MBIDStatus records whether an artist's MBID was checked against the music
// catalog's artists of the same name.
type MBIDStatus string

const (
	// MBIDStatusUnverified is an MBID not checked yet. A new artist starts in it.
	MBIDStatusUnverified MBIDStatus = "unverified"
	// MBIDStatusVerified is an MBID checked, automatically or by an admin.
	MBIDStatusVerified MBIDStatus = "verified"
	// MBIDStatusAmbiguous is an MBID whose check found several well-known
	// namesakes it could not tell apart: a fan who follows the artist chooses
	// among them, and an admin can set the MBID.
	MBIDStatusAmbiguous MBIDStatus = "ambiguous"
)

// IsOffered reports whether the artist may be offered to fans in charts and
// similar artists: its MBID is verified and its activity has not ended.
func (a *Artist) IsOffered() bool {
	return a.MBIDStatus == MBIDStatusVerified && a.IsActive()
}

// IsOfferedInSearch reports whether the artist may be offered to fans in name
// search: when it is offered in charts ([Artist.IsOffered]), and also when its
// MBID is Ambiguous with at least one recorded namesake, whatever its activity
// status, since the fan then chooses which namesake they mean.
func (a *Artist) IsOfferedInSearch() bool {
	return a.IsOffered() || (a.MBIDStatus == MBIDStatusAmbiguous && len(a.MBIDCandidates) > 0)
}

// IsActive reports whether the artist is still active, so that it is suggested,
// searched for concerts and for ticket sales: its activity has not ended in the
// music catalog. An artist whose activity has ended (a dissolved group, a solo
// artist who died) will not announce anything new.
func (a *Artist) IsActive() bool {
	return !a.ActivityEnded
}

// CheckSearchable reports whether new concerts can be searched for the
// artist: the search needs its name and its MBID, which the concerts it finds
// are linked by. An artist without them is a data problem only an admin can
// fix, so the search must not run (and spend its quota) for it.
//
// # Possible errors
//
//   - Internal: the artist has no name or no MBID.
func (a *Artist) CheckSearchable() error {
	if a.Name == "" || a.MBID == "" {
		return apperr.New(codes.Internal, "artist is missing required fields for discovery",
			slog.String("artist_id", a.ID),
			slog.Bool("name_empty", a.Name == ""),
			slog.Bool("mbid_empty", a.MBID == ""),
		)
	}
	return nil
}

// FanartDueAt reports whether the artist's images are due for a sync at now:
// never synced, or last synced before now minus FanartStaleAge. A sync exactly
// at that instant is not yet due. It does not look at followers: the
// repository's due query also needs one for an artist that was synced before
// (an artist nobody follows keeps the images of its last sync), and the parity
// test checks both.
func (a *Artist) FanartDueAt(now time.Time) bool {
	return a.FanartSyncTime == nil || a.FanartSyncTime.Before(now.Add(-FanartStaleAge))
}

// Refresh cadences and failure stops of the catalog-backed refreshes. They are
// policy, so they live with the entity that the refreshes update.
const (
	// OfficialSiteRefreshAge is how old an official site check must be for the
	// artist to be checked again.
	OfficialSiteRefreshAge = 7 * 24 * time.Hour
	// OfficialSiteRefreshCycleDays is the number of daily runs over which every
	// followed artist is refreshed once; it sizes each run's batch.
	OfficialSiteRefreshCycleDays = 7
	// OfficialSiteRefreshMaxConsecutiveFailures stops a run after this many
	// artists fail in a row, treating it as a systemic catalog failure.
	OfficialSiteRefreshMaxConsecutiveFailures = 3
	// FanartStaleAge is how old a fanart sync must be for a followed artist's
	// images to be synced again.
	FanartStaleAge = 7 * 24 * time.Hour
	// ArtistRefreshSlots is the number of days in the artist refresh rotation:
	// each daily run reads one slot, so every artist is read once per cycle.
	ArtistRefreshSlots = 30
	// ArtistRefreshMaxConsecutiveFailures stops a refresh run after this many
	// artists fail in a row, treating it as a systemic catalog failure.
	ArtistRefreshMaxConsecutiveFailures = 3
)

// NewArtist creates a new Artist with an auto-generated UUIDv7 ID, found
// under mbid: mbid is both its MBID and its ListeningMBID, and its MBID is
// Unverified.
func NewArtist(name, mbid string) *Artist {
	return &Artist{
		ID:            NewID(),
		Name:          name,
		MBID:          mbid,
		ListeningMBID: &mbid,
		MBIDStatus:    MBIDStatusUnverified,
	}
}

// NewArtistFromNamesake creates the Artist a fan chose among an Ambiguous
// artist's recorded namesakes, with an auto-generated UUIDv7 ID: the
// namesake's name, its MBID, no listening MBID (it was not found under an
// MBID: the fan chose it), its MBID Verified (the fan named it among
// well-known namesakes), the recorded activity status and the namesake's name
// and aliases as known names.
func NewArtistFromNamesake(namesake *CatalogArtist) *Artist {
	names := []string{namesake.Name}
	for _, alias := range namesake.Aliases {
		names = append(names, alias.Name)
	}
	return &Artist{
		ID:            NewID(),
		Name:          namesake.Name,
		MBID:          namesake.MBID,
		MBIDStatus:    MBIDStatusVerified,
		ActivityEnded: namesake.ActivityEnded,
		KnownNames:    NewKnownNames(names...),
	}
}

// LookupMBID returns the MBID the artist is matched by among the listening
// service's results: its listening MBID, or its MBID when it has none.
func (a *Artist) LookupMBID() string {
	if a.ListeningMBID == nil {
		return a.MBID
	}
	return *a.ListeningMBID
}

// MBIDs returns the artist's listening MBID, when it has one, and its MBID
// when it differs: every MBID the artist is found under.
func (a *Artist) MBIDs() []string {
	if a.ListeningMBID == nil || *a.ListeningMBID == a.MBID {
		return []string{a.MBID}
	}
	return []string{*a.ListeningMBID, a.MBID}
}

// OfficialSite represents the verified official website or media link for an artist.
//
// Each artist is restricted to a single primary official site in the current version.
// See [OfficialSiteProto] for the wire representation.
//
// [OfficialSiteProto]: https://github.com/liverty-music/specification/blob/main/proto/liverty_music/entity/v1/artist.proto
type OfficialSite struct {
	// ID is the unique identifier for the official site record.
	ID string
	// ArtistID is the foreign key reference to the [Artist].
	ArtistID string
	// URL is the validated HTTPS address of the website.
	URL string
	// URLDecidedBy is who decided URL.
	URLDecidedBy OfficialSiteDecider
}

// OfficialSiteDecider is who decided the URL of an [OfficialSite].
type OfficialSiteDecider string

const (
	// OfficialSiteDecidedByCatalog is a URL read from the music catalog.
	OfficialSiteDecidedByCatalog OfficialSiteDecider = "catalog"
	// OfficialSiteDecidedByAdmin is a URL an admin gave.
	OfficialSiteDecidedByAdmin OfficialSiteDecider = "admin"
)

// ReplaceableBy reports whether a URL that by decided may replace the site's
// URL: the catalog never replaces an admin's.
func (s *OfficialSite) ReplaceableBy(by OfficialSiteDecider) bool {
	return by == OfficialSiteDecidedByAdmin || s.URLDecidedBy == OfficialSiteDecidedByCatalog
}

// maxOfficialSiteURLLength is the longest official site URL accepted, in characters.
const maxOfficialSiteURLLength = 2048

// ValidateOfficialSiteURL checks that raw is a valid official site URL: an
// absolute URI of 1 to 2048 characters. It mirrors the protovalidate
// constraint on liverty_music.entity.v1.Url. It fails with InvalidArgument,
// which callers return as it is.
func ValidateOfficialSiteURL(raw string) error {
	if raw == "" {
		return apperr.New(codes.InvalidArgument, "official site url must not be empty")
	}
	if n := utf8.RuneCountInString(raw); n > maxOfficialSiteURLLength {
		return apperr.New(codes.InvalidArgument, fmt.Sprintf("official site url must be at most %d characters, got %d", maxOfficialSiteURLLength, n))
	}
	u, err := url.Parse(raw)
	if err != nil {
		return apperr.Wrap(err, codes.InvalidArgument, "official site url is not a valid URI")
	}
	if u.Scheme == "" {
		return apperr.New(codes.InvalidArgument, fmt.Sprintf("official site url must be an absolute URI, got %q", raw))
	}
	return nil
}

// MergeArtistsByMBID returns the artists to register from the given ones: no
// two of them share an MBID, because one MBID is the MBID or the listening
// MBID of one artist, and of several given artists that share one (in either
// role) the first (its name and id) wins. Nil entries are skipped. An MBID
// that is already registered keeps its registered artist unchanged; the
// repository decides that.
//
// # Possible errors
//
//   - InvalidArgument: an artist has no MBID, or an MBID or a listening MBID
//     that is not 36 characters long. An artist without a listening MBID is
//     accepted.
func MergeArtistsByMBID(artists []*Artist) ([]*Artist, error) {
	seen := make(map[string]bool, len(artists))
	merged := make([]*Artist, 0, len(artists))
	for _, a := range artists {
		if a == nil {
			continue
		}
		if len(a.MBID) != mbidLength || (a.ListeningMBID != nil && len(*a.ListeningMBID) != mbidLength) {
			var listening string
			if a.ListeningMBID != nil {
				listening = *a.ListeningMBID
			}
			return nil, apperr.New(codes.InvalidArgument, "every artist needs an MBID, and a listening MBID when it has one, of 36 characters",
				slog.String("mbid", a.MBID), slog.String("listening_mbid", listening))
		}
		mbids := a.MBIDs()
		if slices.ContainsFunc(mbids, func(m string) bool { return seen[m] }) {
			continue
		}
		for _, m := range mbids {
			seen[m] = true
		}
		merged = append(merged, a)
	}
	return merged, nil
}

// mbidLength is the length of an MBID, a UUID in its 36-character form.
const mbidLength = 36

// ValidateMBID checks that mbid is an MBID: a UUID of 36 characters. It fails
// with InvalidArgument, which callers return as it is.
func ValidateMBID(mbid string) error {
	if len(mbid) != mbidLength {
		return apperr.New(codes.InvalidArgument, "mbid must be a UUID of 36 characters", slog.String("mbid", mbid))
	}
	return nil
}

// FilterArtistsByMBID removes artists with an empty MBID and deduplicates the
// remaining entries by MBID, keeping the first occurrence of each.
func FilterArtistsByMBID(artists []*Artist) []*Artist {
	seen := make(map[string]struct{})
	result := make([]*Artist, 0, len(artists))
	for _, a := range artists {
		if a.MBID == "" {
			continue
		}
		if _, ok := seen[a.MBID]; ok {
			continue
		}
		seen[a.MBID] = struct{}{}
		result = append(result, a)
	}
	return result
}

// NewOfficialSite creates a new OfficialSite for the given artist with an
// auto-generated UUIDv7 ID and the URL that by decided.
func NewOfficialSite(artistID, url string, by OfficialSiteDecider) *OfficialSite {
	return &OfficialSite{
		ID:           NewID(),
		ArtistID:     artistID,
		URL:          url,
		URLDecidedBy: by,
	}
}

// ArtistRepository defines the persistence layer operations for artist entities.
type ArtistRepository interface {
	// CountRegisteredSince returns how many artists were registered at or after
	// since, by the time in their ids, whoever or whatever registered them.
	//
	// # Possible errors:
	//
	//   - Internal: database query failure.
	CountRegisteredSince(ctx context.Context, since time.Time) (int, error)

	// Create registers every given artist none of whose MBIDs (MBID and, when
	// it has one, ListeningMBID) is the MBID or listening MBID of a registered artist, and
	// returns, for each given artist in input order, the registered artist
	// found under either of its MBIDs. An artist found under an MBID is
	// returned as registered, unchanged, and is not registered a second time.
	// A new artist keeps the id it was given, or gets a fresh id when it has
	// none, and is stored with its MBID, ListeningMBID, MBIDStatus and
	// ActivityEnded. All of the new artists are registered or none of them.
	// A new artist is stored with the known names it was given, with its name
	// added when missing; a registered artist keeps its known names.
	//
	// When neither MBID of a given artist is registered and the music catalog
	// merged its MBID into another, that other MBID stands for it: the artist
	// found under it is returned, and a new one is stored with it as its MBID,
	// keeping the given ListeningMBID.
	//
	// # Possible errors:
	//
	//   - InvalidArgument: an artist has no MBID, or an MBID or a listening
	//     MBID that is not 36 characters long. Nothing is registered. An
	//     artist without a listening MBID (one a fan chose among namesakes) is
	//     accepted.
	//   - Unavailable: an announcement could not be recorded; nothing is
	//     registered.
	//   - Internal: database connection or execution failure.
	//
	// # Announces
	//
	// ARTIST.created with each Artist this call inserted, together with the
	// insert. Nothing for an MBID already registered, also by a concurrent call.
	Create(ctx context.Context, artists ...*Artist) ([]*Artist, error)

	// List retrieves all registered artists. The order is unspecified.
	//
	// # Possible errors:
	//
	//   - Internal: database query failure.
	List(ctx context.Context) ([]*Artist, error)

	// Get retrieves a specific artist by their internal UUID, with its
	// MBIDCandidates.
	//
	// # Possible errors:
	//
	//   - NotFound: no artist exists with the provided ID.
	//   - Internal: database query failure.
	Get(ctx context.Context, id string) (*Artist, error)

	// GetByMBID retrieves an artist using their canonical MusicBrainz ID.
	//
	// # Possible errors:
	//
	//   - NotFound: no artist exists with the provided MBID.
	//   - Internal: database query failure.
	GetByMBID(ctx context.Context, mbid string) (*Artist, error)

	// ListByMBIDs retrieves artists matching the provided MusicBrainz IDs, an
	// MBID matching an artist's MBID or its ListeningMBID (an artist without a
	// ListeningMBID is found by its MBID only). Returns only artists that
	// exist in the database, each once, in the order of the first given MBID
	// that finds it, with their MBIDStatus, ActivityEnded and MBIDCandidates.
	// Unknown MBIDs are silently skipped.
	//
	// # Possible errors:
	//
	//   - Internal: database query failure.
	ListByMBIDs(ctx context.Context, mbids []string) ([]*Artist, error)

	// ListTop returns the registered artists that perform in at least one
	// upcoming concert: a concert visible to fans whose date at its venue is
	// today or later. First come the artists with an upcoming concert at a
	// venue in country, by their number of upcoming concerts there, most
	// first; then the other artists, by their number of upcoming concerts
	// anywhere. Ties keep a stable order, and each artist is listed once.
	// country is the English country name the fan app derives from the
	// device's time zone ("Japan", "United States", "South Korea"); when it is
	// empty or not a name ListTop recognizes, every artist is ordered by its
	// upcoming concerts anywhere. Artists not offered to fans
	// ([Artist.IsOffered]) are among them: the caller filters and cuts.
	//
	// # Possible errors:
	//
	//   - Unavailable: the store cannot be reached.
	//   - Internal: database query failure.
	ListTop(ctx context.Context, country string) ([]*Artist, error)

	// UpdateName sets the display name of the artist with the given id to
	// name, which was read for mbid, and reports whether it stored the name.
	// When the artist's MBID is no longer mbid (UpdateMBID replaced it after
	// the name was read), nothing changes and it succeeds with false, so
	// another person's name is never stored.
	//
	// # Possible errors:
	//
	//   - NotFound: no artist exists with the provided ID.
	//   - Internal: database execution failure.
	UpdateName(ctx context.Context, id, mbid, name string) (stored bool, err error)

	// UpdateActivityEnded sets whether the artist's activity has ended, as
	// read from the music catalog for mbid. Setting the value the artist
	// already has succeeds and changes nothing. When the artist's MBID is no
	// longer mbid, nothing changes and it succeeds.
	//
	// # Possible errors:
	//
	//   - NotFound: no artist exists with the provided ID.
	//   - Internal: database execution failure.
	UpdateActivityEnded(ctx context.Context, id, mbid string, ended bool) error

	// UpdateKnownNames replaces the known names of the artist with the given id
	// with names, which were read for mbid, each stored as [NewKnownNames]
	// returns it, and changes nothing else. When the artist's MBID is no
	// longer mbid, nothing changes and it succeeds.
	//
	// # Possible errors:
	//
	//   - NotFound: no artist exists with the provided ID.
	//   - Internal: database execution failure.
	//
	// # Announces
	//
	// Nothing.
	UpdateKnownNames(ctx context.Context, id, mbid string, names []string) error

	// UpdateMBID sets, in one change, the MBID of the artist with the given id
	// to mbid, its name to name, its activity status to activityEnded, its
	// known names to knownNames (those of the artist mbid names, with name
	// added when missing) and its MBIDStatus to Verified, keeping its ListeningMBID, so the listening
	// service's results still find the same artist. When the MBID changes, the
	// same change clears what was read from the replaced MBID's person: the
	// images and their sync time, the official site and the official site
	// check time. Either way it clears MBIDCandidates. Given the artist's own
	// MBID it sets the name, the activity status, the known names and the
	// MBIDStatus and clears nothing else. It checks and writes under
	// the lock Create shares, so a registration cannot take the MBID in
	// between.
	//
	// # Possible errors:
	//
	//   - InvalidArgument: mbid is not 36 characters long.
	//   - NotFound: no artist exists with the provided ID.
	//   - AlreadyExists: another artist has the MBID as its MBID or its
	//     listening MBID. Nothing changes.
	//   - Internal: database execution failure.
	//
	// # Announces
	//
	// Nothing.
	UpdateMBID(ctx context.Context, id, mbid, name string, activityEnded bool, knownNames []string) error

	// UpdateMergedMBID sets the MBID of the artist with the given id to into,
	// the MBID the music catalog merged merged into. Both name the same
	// performer, so unlike UpdateMBID it changes nothing else: the images, the
	// official site, the check times and the MBIDStatus stay. When the
	// artist's MBID is no longer merged, it changes nothing and succeeds. It
	// checks and writes under the lock Create and UpdateMBID share.
	//
	// # Possible errors:
	//
	//   - InvalidArgument: into is not 36 characters long.
	//   - NotFound: no artist exists with the provided ID.
	//   - AlreadyExists: another artist has into as its MBID or its listening
	//     MBID. Nothing changes.
	//   - Internal: database execution failure.
	//
	// # Announces
	//
	// Nothing.
	UpdateMergedMBID(ctx context.Context, id, merged, into string) error

	// VerifyMBID does what UpdateMBID does, only while the artist is
	// Unverified and its MBID is lookedUp, the one the decision was made for.
	// It reports whether it stored the decision: when an admin or another
	// check decided the MBID meanwhile, it changes nothing and succeeds.
	//
	// # Possible errors:
	//
	// Those of UpdateMBID. AlreadyExists only while the condition holds.
	//
	// # Announces
	//
	// Nothing.
	VerifyMBID(ctx context.Context, id, lookedUp, mbid, name string, activityEnded bool, knownNames []string) (bool, error)

	// MarkMBIDAmbiguous sets, in one change, the MBIDStatus of the artist with
	// the given id to Ambiguous and its MBIDCandidates to candidates (the
	// catalog artists the check compared, in the order to show them), and
	// changes nothing else. It does so only while the artist is Unverified and
	// its MBID is lookedUp, the one the decision was made for, and reports
	// whether it did: when an admin or another check decided the MBID
	// meanwhile, it changes nothing and succeeds.
	//
	// # Possible errors:
	//
	//   - NotFound: no artist exists with the provided ID.
	//   - Internal: database execution failure.
	//
	// # Announces
	//
	// Nothing.
	MarkMBIDAmbiguous(ctx context.Context, id, lookedUp string, candidates []*CatalogArtist) (bool, error)

	// ListByMBIDStatus returns every artist whose MBIDStatus is status, in the
	// order the artists were registered, oldest first. It is empty when no
	// artist is in the status.
	//
	// # Possible errors:
	//
	//   - Internal: database query failure.
	ListByMBIDStatus(ctx context.Context, status MBIDStatus) ([]*Artist, error)

	// ListRefreshDue returns every artist in one of slots equal shares of all
	// registered artists, followed or not, and every artist whose MBID the
	// music catalog merged, whatever its share, each once and ordered by id. An
	// artist's share is derived from its id alone, so it stays in the same slot
	// on every call with the same slots. slot runs from 0 to slots-1.
	//
	// # Possible errors:
	//
	//   - InvalidArgument: slots is not positive, or slot is outside 0 to slots-1.
	//   - Internal: database query failure.
	ListRefreshDue(ctx context.Context, slots, slot int) ([]*Artist, error)

	// Official Site operations

	// CreateOfficialSite registers a new website link for an artist.
	//
	// # Possible errors:
	//
	//   - InvalidArgument: the URL is malformed or empty.
	//   - AlreadyExists: the artist already has an official site record.
	//   - Internal: database execution failure.
	CreateOfficialSite(ctx context.Context, site *OfficialSite) error

	// GetOfficialSite retrieves the verified website for a specific artist.
	//
	// # Possible errors:
	//
	//   - NotFound: the artist exists but has no official site registered.
	//   - Internal: database query failure.
	GetOfficialSite(ctx context.Context, artistID string) (*OfficialSite, error)

	// Fanart operations

	// UpdateFanart replaces the artist's fanart with the given fanart, which
	// was resolved for mbid, and sets the time of the image check to
	// syncTime. When fanart is nil, the artist is left with no fanart,
	// removing any earlier images, and the check time is still set. When the
	// artist's MBID is no longer mbid (it was corrected after the images were
	// resolved), nothing changes and it succeeds, so another person's images
	// are never stored. It never changes HeroFanartImageID.
	//
	// # Possible errors:
	//
	//   - NotFound: no artist exists with the provided ID.
	//   - Internal: database execution failure.
	UpdateFanart(ctx context.Context, id, mbid string, fanart *Fanart, syncTime time.Time) error

	// Hero operations

	// ListHeroCandidates returns every artist that has at least one
	// artist_background image or a HeroFanartImageID, each once, with its
	// Fanart and HeroFanartImageID, so the hero of each can be made, replaced
	// or removed. No order is promised; the result is empty, without error,
	// when no artist qualifies. The artists carry no OrganizerID: the query
	// reads only the artists table, the one table the job's database role may
	// read.
	//
	// # Possible errors:
	//
	//   - Internal: database query failure.
	ListHeroCandidates(ctx context.Context) ([]*Artist, error)

	// UpdateHero records fanartImageID as the catalog image id the artist's
	// hero was made from, or removes it when fanartImageID is nil. It changes
	// no other attribute, Fanart and FanartSyncTime included.
	//
	// # Possible errors:
	//
	//   - NotFound: no artist exists with the provided ID.
	//   - Internal: database execution failure.
	UpdateHero(ctx context.Context, id string, fanartImageID *string) error

	// ListStaleOrMissingFanart returns the artists whose images are due for a
	// check at now: artists never checked, whoever registered them, and
	// artists followed by at least one user whose last check is older than
	// staleAge. An artist nobody follows keeps the images of its last
	// check. Artists are returned never-checked first and then oldest check
	// first, each at most once, and at most limit artists.
	//
	// # Possible errors:
	//
	//   - Internal: database query failure.
	ListStaleOrMissingFanart(ctx context.Context, now time.Time, staleAge time.Duration, limit int) ([]*Artist, error)

	// Official site refresh operations

	// ListStaleOfficialSite returns the artists followed by at least one user
	// whose official site is due for a check at now: never checked, or last
	// checked longer ago than age. Artists are returned whether or not they have an
	// official site, never-checked first and then oldest check first, each at
	// most once, and at most limit artists.
	//
	// # Possible errors:
	//
	//   - Internal: database query failure.
	ListStaleOfficialSite(ctx context.Context, now time.Time, age time.Duration, limit int) ([]*Artist, error)

	// UpdateOfficialSiteURL replaces the URL of the official site stored for
	// the artist and records that by decided it, keeping the site's id. The stored site is unchanged on failure.
	//
	// # Possible errors:
	//
	//   - InvalidArgument: the URL is not a valid official site URL.
	//   - NotFound: the artist has no official site, or no artist has the id.
	//   - Internal: database execution failure.
	UpdateOfficialSiteURL(ctx context.Context, artistID, url string, by OfficialSiteDecider) error

	// MarkOfficialSiteChecked records checkTime as the artist's official site
	// check time, whether or not the artist has an official site.
	//
	// # Possible errors:
	//
	//   - NotFound: no artist exists with the provided ID.
	//   - Internal: database execution failure.
	MarkOfficialSiteChecked(ctx context.Context, artistID string, checkTime time.Time) error
}

// ArtistSearcher finds artists by name in the music catalog (MusicBrainz).
type ArtistSearcher interface {
	// Search returns the artists the music catalog matches to the query, by
	// name or alias, in the catalog's order of relevance, each with a name
	// and, when the catalog knows it, an MBID. The results are not registered
	// artists. It is empty when the catalog matches nothing.
	//
	// # Possible errors:
	//
	//   - Unavailable: the catalog cannot be reached or is rate-limiting
	//     after retries.
	//   - DeadlineExceeded: the catalog did not answer in time.
	//   - Internal: unexpected catalog response.
	Search(ctx context.Context, query string) ([]*Artist, error)
}

// SimilarArtistLister lists the artists similar to an artist, as the lists
// [SimilarArtistRepository] ReplaceSimilar stored have them.
type SimilarArtistLister interface {
	// ListSimilar returns the artists stored as similar to the artist, found
	// by its MBID (never its ListeningMBID) or, when no list is stored under
	// it, by the MBID the music catalog merged it into or, when none is stored
	// under that either, by an MBID the catalog merged into it (the longest
	// such list, among equally long ones the one of the smallest MBID), in the
	// stored order. A stored artist that is registered, under its MBID or
	// ListeningMBID, is returned as registered; one that is not is returned
	// with the music catalog's name and MBID and without an ID, Unverified. It
	// leaves out, before it applies the limit, a registered artist whose
	// activity has ended, an unregistered one the catalog does not know or
	// marks as ended, and the artist itself; a merged MBID stands for the
	// artist it was merged into. An artist is listed once, at its first
	// position. A limit greater than zero returns at most that many; zero
	// returns all. An artist without a list has an empty result.
	//
	// # Possible errors:
	//
	//   - Unavailable: the store cannot be reached, no listening dump was ever
	//     applied, or the copy of the music catalog was never filled.
	//   - Canceled, DeadlineExceeded: the caller's context ended first.
	//   - Internal: database query failure.
	ListSimilar(ctx context.Context, artist *Artist, limit int32) ([]*Artist, error)
}

// ArtistIdentityManager handles canonical identity resolution for artists.
type ArtistIdentityManager interface {
	// GetArtist resolves an MBID into the canonical artist: its name, MBID,
	// activity status and, as KnownNames, the catalog's name and every alias
	// the catalog lists for it.
	//
	// # Possible errors:
	//
	//   - NotFound: the MBID does not correspond to a valid artist record.
	//   - Unavailable: identity provider service is down.
	GetArtist(ctx context.Context, mbid string) (*Artist, error)
}

// NamesakeCatalog finds the music catalog's artists of one name.
type NamesakeCatalog interface {
	// ListNamesakes returns the catalog's artists that are namesakes of name
	// ([CatalogArtist.NamesakeOf]), each once and without OfficialSiteURL, in
	// the order [OrderNamesakes] gives: those by their name first, then those
	// only by an alias, each group in the catalog's order (artists relevant to
	// a market, then those with a knowledge-base entry, then the rest, each by
	// name and MBID). It is empty when the catalog has no such artist.
	//
	// # Possible errors:
	//
	//   - Unavailable: the catalog cannot be reached or is rate-limiting
	//     after retries.
	//   - Internal: unexpected catalog response.
	ListNamesakes(ctx context.Context, name string) ([]*CatalogArtist, error)
}

// OfficialSiteCatalog reads what an external catalog records about an
// artist's official homepages. [SelectOfficialSite] picks the official site
// among them.
type OfficialSiteCatalog interface {
	// ListOfficialSiteRelations returns the artist's name and official
	// homepage links in the catalog, for the artist identified by the given
	// MBID. Relations is empty when the catalog records no official homepage.
	//
	// # Possible errors:
	//
	//   - NotFound: the catalog has no artist with the MBID.
	//   - Unavailable: the external catalog service is down or rate-limited.
	//   - Internal: unexpected failure while reading the catalog.
	ListOfficialSiteRelations(ctx context.Context, mbid string) (*OfficialSiteRelations, error)
}

// NamesakeDescription is what the knowledge base says about one MBID it has
// an entry for: the entry marks the namesake as well known, and its Japanese
// name and description tell a fan which namesake it is.
type NamesakeDescription struct {
	// MBID is the music catalog's identifier the entry is linked to.
	MBID string
	// LocalName is the entry's name in Japanese; nil when it has none.
	LocalName *string
	// Description is the entry's short description in Japanese; nil when it
	// has none.
	Description *string
}

// NamesakeDescriber asks the knowledge base, an encyclopedia whose entries
// link to the music catalog's MBIDs, which namesakes it has an entry for
// (components/entity/artist/describe-namesakes).
type NamesakeDescriber interface {
	// DescribeNamesakes returns a description of each given MBID that an
	// entry of the knowledge base is linked to, in no particular order, and
	// leaves out the MBIDs no entry is linked to. It describes every given
	// MBID however many are given, and returns an empty list without asking
	// when none is given.
	//
	// # Possible errors:
	//
	//   - Unavailable: the knowledge base cannot be reached or answers with a
	//     server error.
	//   - DeadlineExceeded: the knowledge base does not answer in time.
	//   - Internal: unexpected knowledge-base response.
	DescribeNamesakes(ctx context.Context, mbids []string) ([]*NamesakeDescription, error)
}
