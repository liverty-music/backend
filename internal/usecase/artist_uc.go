package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/analyticslog"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
)

// ArtistUseCase defines the interface for artist-related business logic and orchestration.
type ArtistUseCase interface {
	// Create registers an artist under the music catalog's name for its MBID
	// (the given name when the catalog lookup fails), with the MBID as both
	// its MBID and its listening MBID, its MBID Verified (the caller, an
	// admin, names it) and the activity status the lookup returned (false
	// when it failed). It returns the registered artist, which is the already
	// registered one when the MBID is known. An MBID the catalog merged is
	// registered under the surviving one (Artist.Create).
	//
	// # Possible errors:
	//
	//   - InvalidArgument: the MBID is not 36 characters long.
	//   - Internal: unexpected failure during creation.
	Create(ctx context.Context, artist *entity.Artist) (*entity.Artist, error)

	// List retrieves all artists registered in the system database.
	//
	// # Possible errors:
	//
	//   - Internal: database query failure.
	List(ctx context.Context) ([]*entity.Artist, error)

	// Get returns one artist by its id.
	//
	// # Possible errors:
	//
	//   - InvalidArgument: the id is not a UUID.
	//   - NotFound: no artist has the id.
	//   - Internal: database query failure.
	Get(ctx context.Context, id string) (*entity.Artist, error)

	// GetOfficialSite retrieves the primary official website for an artist.
	//
	// # Possible errors:
	//
	//   - NotFound: the artist exists but has no official site.
	//   - Internal: query failure.
	GetOfficialSite(ctx context.Context, artistID string) (*entity.OfficialSite, error)

	// Search finds the music catalog's matches for the query and returns
	// them as registered artists, only the ones offered in name search
	// (Verified with an activity that has not ended, or Ambiguous with
	// recorded namesakes, among which the fan chooses with ChooseNamesake). A
	// match not registered yet is registered Unverified and not returned; its
	// announcement runs RunVerifyMBID, and a later search returns it once it is
	// decided.
	//
	// # Possible errors:
	//
	//   - NotFound: no matching artists found.
	//   - Unavailable: external discovery service failure.
	//   - ResourceExhausted: external discovery service rate limit exceeded.
	//   - DeadlineExceeded: external discovery service request timed out.
	//   - Internal: unexpected failure while persisting discovered artists.
	Search(ctx context.Context, query string) ([]*entity.Artist, error)

	// ListSimilar returns the artists stored as similar to the target artist
	// (Artist.ListSimilar), only the ones offered to fans, in the stored
	// order. When limit is greater than zero, the result is capped to that
	// many entries; otherwise every offered artist of the 50 read is returned.
	// Similar artists not registered yet are registered Unverified.
	//
	// # Possible errors:
	//
	//   - NotFound: no artist has the target artist id.
	//   - Unavailable: the store cannot be reached, no listening dump was ever
	//     applied, or the music catalog was never filled.
	//   - Internal: service failure.
	ListSimilar(ctx context.Context, artistID string, limit int32) ([]*entity.Artist, error)

	// ListTop returns the artists offered to fans that have an upcoming
	// concert, those with one in country first, as Artist.ListTop lists them
	// ([entity.ArtistRepository.ListTop]). It ignores tag, registers no
	// artist and calls no external service. A limit of 0 means 50.
	//
	// It answers from a read at most [TopArtistsReuse] old, which every call
	// of the same country shares; names ListTop does not recognize count as no
	// country.
	//
	// # Possible errors:
	//
	//   - DeadlineExceeded: ctx's time ended while the store was read.
	//   - Unavailable: the store cannot be reached, or the shared read ran
	//     over its time.
	//   - Internal: database query failure.
	ListTop(ctx context.Context, country string, tag string, limit int32) ([]*entity.Artist, error)

	// ListByOrganizer returns the Artists the Organizer currently represents,
	// whatever its status. It checks no ownership: the admin names any
	// Organizer, and the organizer console passes the caller's own.
	//
	// # Possible errors
	//
	//   - NotFound: no Organizer has the id.
	ListByOrganizer(ctx context.Context, organizerID string) ([]*entity.Artist, error)

	// Refresh reads the artist again from the music catalog by its MBID. It
	// adopts the catalog's name when it is not empty and differs from
	// currentName, and then stores the catalog's known names of the artist and
	// whether it marks the artist's activity as ended. These are stored only
	// while the artist still has that MBID. An MBID the catalog does not know
	// changes nothing and succeeds, since reading it again cannot succeed.
	//
	// The catalog answers a merged MBID with the surviving artist. Refresh
	// then stores, last, that MBID (Artist.UpdateMergedMBID), so a refresh that
	// failed before is repeated on the next run. When another registered artist
	// has the surviving MBID, the artist keeps its own, a warning names both
	// MBIDs and Refresh succeeds.
	//
	// # Possible errors:
	//
	//   - Unavailable: the catalog is down or rate-limited.
	//   - NotFound: the artist does not exist.
	//   - Internal: unexpected failure.
	Refresh(ctx context.Context, artistID, mbid, currentName string) error

	// CorrectMBID gives an artist the MBID an admin chose: it looks the MBID
	// up in the music catalog and stores, with one write, the canonical MBID
	// the catalog returns for it with the catalog's name (the current name
	// when the catalog gives none) and activity status, marking the MBID
	// Verified and keeping the listening MBID. It returns the corrected
	// artist. It reads the catalog before storing anything, so every failure
	// leaves the artist unchanged.
	//
	// # Possible errors:
	//
	//   - InvalidArgument: mbid is not 36 characters long.
	//   - NotFound: the artist does not exist, or the catalog knows no artist
	//     with the MBID.
	//   - AlreadyExists: another artist has the MBID.
	//   - Unavailable: the catalog is down or rate-limited.
	//   - Internal: unexpected failure.
	CorrectMBID(ctx context.Context, artistID, mbid string) (*entity.Artist, error)

	// RunVerifyMBID checks an Unverified artist's MBID against the music
	// catalog's artists of the same name or alias and the knowledge base's
	// entries for them (components/usecase/artist/verify-mbid): with no
	// well-known namesake it marks the artist Verified with the catalog's name
	// and activity status, with one it corrects the artist to that one, and
	// with several it marks it Ambiguous with the well-known ones recorded,
	// among which a fan chooses. Only an Ambiguous artist with no namesake to
	// choose is logged as an error, which alerts an admin. An artist that is
	// not Unverified is left unchanged. A failed read leaves the artist
	// Unverified and unchanged. One step of the workflow f asks the catalog and
	// the knowledge base, the next stores the decision, so a run that is taken
	// up again after a stop does not ask twice.
	//
	// # Possible errors:
	//
	//   - NotFound: the artist does not exist.
	//   - Unavailable: the catalog or the knowledge base is down or
	//     rate-limited.
	//   - DeadlineExceeded: the knowledge base did not answer in time.
	//   - Internal: unexpected failure.
	RunVerifyMBID(ctx context.Context, f Flow, artistID string) error

	// ChooseNamesake returns the artist a fan means among the recorded
	// namesakes of the Ambiguous artist with the given id
	// (components/usecase/artist/choose-namesake): the registered artist whose
	// MBID or listening MBID is mbid, unchanged (the Ambiguous artist itself
	// for its own MBID, or one a concurrent call registered first), otherwise
	// the namesake newly registered from its recorded name and activity
	// status, Verified and without a listening MBID. It reads no music
	// catalog. A newly registered artist is announced, so its images are
	// looked up as for any new artist.
	//
	// # Possible errors:
	//
	//   - NotFound: no artist has the id.
	//   - FailedPrecondition: the artist's MBID is not Ambiguous.
	//   - InvalidArgument: mbid is not one of the artist's recorded namesakes.
	//   - Unavailable: the registration's announcement could not be recorded.
	//   - Internal: unexpected failure.
	ChooseNamesake(ctx context.Context, artistID, mbid string) (*entity.Artist, error)

	// ListByMBIDStatus returns the artists whose MBID is in the status, the
	// one registered first listed first.
	//
	// # Possible errors:
	//
	//   - Internal: database query failure.
	ListByMBIDStatus(ctx context.Context, status entity.MBIDStatus) ([]*entity.Artist, error)

	// RefreshDue runs one daily refresh. It first refreshes, one at a time,
	// every Verified artist in today's slot of a 30-day rotation (the days
	// from 1970-01-01 to today in Japan time, modulo 30), so every Verified
	// artist is read again once every 30 days, and those of the other slots
	// whose MBID the catalog merged. An artist whose MBID is not
	// Verified is left out, so that it is not renamed before its MBID is
	// checked or corrected, and still counts in the summary's Listed. Then
	// it verifies, one at a time and oldest
	// first, the MBID of every Unverified artist. A failed artist does not
	// stop either part, except that each part stops after 3 consecutive
	// failures. When ctx is done the run stops where it is and ends without
	// an error; the artists not reached stay for the next run.
	//
	// # Possible errors:
	//
	//   - Internal: listing the Unverified artists or the slot's artists failed.
	RefreshDue(ctx context.Context) (ArtistRefreshSummary, error)
}

// ArtistRefreshSummary reports what one daily RefreshDue run did.
type ArtistRefreshSummary struct {
	// Unverified is the number of Unverified artists listed for verification.
	Unverified int
	// VerifyAttempted is the number of artists the run tried to verify.
	VerifyAttempted int
	// Verified is the number of artists the run left Verified.
	Verified int
	// Ambiguous is the number of artists the run left Ambiguous.
	Ambiguous int
	// VerifyFailed is the number of artists whose verification failed; they
	// stay Unverified.
	VerifyFailed int
	// VerifyCircuitBroken reports whether verification stopped after
	// consecutive failures.
	VerifyCircuitBroken bool
	// Slot is the rotation slot the run refreshed.
	Slot int
	// Listed is the number of artists listed for the refresh: those of the
	// slot and those whose MBID the catalog merged.
	Listed int
	// Attempted is the number of artists the run tried to refresh; an artist
	// whose MBID is not Verified is listed but not attempted.
	Attempted int
	// Ended is the number of refreshed artists the catalog marks as ended.
	Ended int
	// Renamed is the number of refreshed artists whose name changed.
	Renamed int
	// Failed is the number of attempted artists whose refresh failed.
	Failed int
	// CircuitBroken reports whether the run stopped after consecutive failures.
	CircuitBroken bool
}

// LogNewArtistLimitReached is the message of the error line that tells an admin
// that new artists are no longer registered, so fans cannot find artists that
// are new to the product.
const LogNewArtistLimitReached = "no new artist is registered: too many were registered in the last 60 minutes"

// ArtistCacheTTL is how long ArtistUseCase reuses a Search result before
// consulting the catalog again. Catalog matches do not change materially
// within hours.
const ArtistCacheTTL = 6 * time.Hour

// newArtistsWindow is the time whose new artists count against the limit on
// registrations.
const newArtistsWindow = time.Hour

// similarLookupLimit is the number of similar artists ListSimilar reads,
// whatever limit the caller requested: more than the caller asked for are
// registered and offered once verified, and the limit is applied to those
// offered to fans.
const similarLookupLimit = 50

// TopArtistsReuse is how long ArtistUseCase.ListTop answers from one read. The
// list is the same for every caller of a country, and its query is heavy.
const TopArtistsReuse = 30 * time.Second

// topArtistsKept is more reads than there are countries ListTop recognizes, so
// none is dropped before it is too old.
const topArtistsKept = 100

// artistUseCase implements the ArtistUseCase interface.
type artistUseCase struct {
	artistRepo     entity.ArtistRepository
	organizerRepo  entity.OrganizerRepository
	artistSearcher entity.ArtistSearcher
	similarLister  entity.SimilarArtistLister
	idManager      entity.ArtistIdentityManager
	describer      entity.NamesakeDescriber
	namesakes      entity.NamesakeCatalog
	cache          entity.Cache
	// topArtists keeps the last read of the top artists for each country name
	// ListTop recognizes, and one for none, so its size does not follow what
	// callers send.
	topArtists *recentReads[[]*entity.Artist]
	// maxNewPerHour is how many artists may be registered in newArtistsWindow
	// before Search and ListSimilar register no more.
	maxNewPerHour int
	clock         Clock
	logger        *logging.Logger
}

// Compile-time interface compliance check
var _ ArtistUseCase = (*artistUseCase)(nil)

// NewArtistUseCase creates a new instance of the artist business logic handler.
// artistSearcher (the music catalog's name search) serves Search and
// similarLister (the stored similar artists) ListSimilar; ListTop reads
// artistRepo.
// namesakes (the music catalog's artists of a name) and describer (the
// knowledge base's entries for them) are what RunVerifyMBID decides MBIDs with;
// clock gives the day RefreshDue refreshes. callTimeout is the time the server
// gives a call, which the read ListTop's calls share gets too; a process that
// serves no calls passes 0 and does not call ListTop. maxNewPerHour is the limit
// on the artists Search and ListSimilar register: none once that many were
// registered in the last 60 minutes; a process that calls neither passes 0.
func NewArtistUseCase(
	artistRepo entity.ArtistRepository,
	organizerRepo entity.OrganizerRepository,
	artistSearcher entity.ArtistSearcher,
	similarLister entity.SimilarArtistLister,
	idManager entity.ArtistIdentityManager,
	namesakes entity.NamesakeCatalog,
	describer entity.NamesakeDescriber,
	cache entity.Cache,
	callTimeout time.Duration,
	maxNewPerHour int,
	clock Clock,
	logger *logging.Logger,
) ArtistUseCase {
	return &artistUseCase{
		artistRepo:     artistRepo,
		organizerRepo:  organizerRepo,
		artistSearcher: artistSearcher,
		similarLister:  similarLister,
		idManager:      idManager,
		namesakes:      namesakes,
		describer:      describer,
		cache:          cache,
		topArtists:     newRecentReads(TopArtistsReuse, topArtistsKept, callTimeout, func([]*entity.Artist) int { return 1 }, logger),
		maxNewPerHour:  maxNewPerHour,
		clock:          clock,
		logger:         logger,
	}
}

// Create creates a new artist.
func (uc *artistUseCase) Create(ctx context.Context, artist *entity.Artist) (*entity.Artist, error) {
	if err := entity.ValidateMBID(artist.MBID); err != nil {
		return nil, err
	}
	// Normalize artist name using MBID
	artist.ActivityEnded = false
	// Without the catalog's names the artist is known by its name only, which
	// Artist.Create adds.
	artist.KnownNames = nil
	mbArtist, err := uc.idManager.GetArtist(ctx, artist.MBID)
	if err != nil {
		// Log warning but proceed with provided name if normalization fails
		uc.logger.Warn(ctx, "failed to normalize artist name from MBID", slog.String("mbid", artist.MBID), slog.Any("error", err))
	} else {
		artist.ActivityEnded = mbArtist.ActivityEnded
		artist.KnownNames = mbArtist.KnownNames
		if artist.Name != mbArtist.Name {
			// Update name to canonical name from MusicBrainz
			artist.Name = mbArtist.Name
			artist.MBID = mbArtist.MBID // Ensure MBID is set from canonical source
		}
	}

	// The caller (an admin, the only one offered Create) names the MBID, so
	// it is not checked against namesakes; its announcement verifies nothing.
	artist.ListeningMBID = &artist.MBID
	artist.MBIDStatus = entity.MBIDStatusVerified

	created, err := uc.artistRepo.Create(ctx, artist)
	if err != nil {
		return nil, err
	}

	if len(created) == 0 {
		return nil, apperr.New(codes.Internal, "artist creation returned no results")
	}

	uc.logger.Info(ctx, "Artist created successfully", slog.String("artist_id", created[0].ID), slog.String("mbid", created[0].MBID))

	return created[0], nil
}

// List returns all artists.
func (uc *artistUseCase) List(ctx context.Context) ([]*entity.Artist, error) {
	artists, err := uc.artistRepo.List(ctx)
	if err != nil {
		return nil, err
	}

	return artists, nil
}

// GetOfficialSite retrieves the official site for an artist.
func (uc *artistUseCase) GetOfficialSite(ctx context.Context, artistID string) (*entity.OfficialSite, error) {
	site, err := uc.artistRepo.GetOfficialSite(ctx, artistID)
	if err != nil {
		return nil, err
	}

	return site, nil
}

// Search finds artists matching the query using the primary external discovery service.
// Results are cached to reduce external API calls.
func (uc *artistUseCase) Search(ctx context.Context, query string) ([]*entity.Artist, error) {
	// Check cache first
	cacheKey := fmt.Sprintf("search:%s", hashString(query))
	if cached := uc.cache.Get(cacheKey); cached != nil {
		if artists, ok := cached.([]*entity.Artist); ok {
			return uc.offeredNow(ctx, artists, (*entity.Artist).IsOfferedInSearch)
		}
	}

	// Cache miss - fetch from external API. Propagate the port's error as-is
	// (mirroring ListSimilar) so its code (NotFound, Unavailable,
	// ResourceExhausted, DeadlineExceeded, ...) survives to the caller instead
	// of being collapsed into Internal.
	artists, err := uc.artistSearcher.Search(ctx, query)
	if err != nil {
		return nil, err
	}

	// Filter out entries with empty MBID and dedup by MBID keeping first occurrence.
	filtered := entity.FilterArtistsByMBID(artists)

	if len(filtered) == 0 {
		return nil, apperr.New(codes.NotFound, "no artists found")
	}

	// Persist artists to ensure stable database IDs. A new match is
	// registered Unverified and its ARTIST.created announcement verifies its
	// MBID: deciding it here took longer than a fan waits for the answer.
	persisted, heldBack, err := uc.persistArtists(ctx, filtered)
	if err != nil {
		return nil, err
	}

	// The cache keeps the artists not offered to fans: a later call reads
	// their status again. A result with matches held back by the limit on new
	// artists is not kept, so a later call registers them.
	if !heldBack {
		uc.cache.Set(cacheKey, persisted)
	}

	return offered(persisted, (*entity.Artist).IsOfferedInSearch), nil
}

// ListSimilar returns the artists similar to the artist that are offered to
// fans: the first limit of them, or all when limit is 0. It reads
// similarLookupLimit similar artists whatever the limit and registers those not
// registered yet, Unverified, so a later call offers them once verified. When
// every one is registered, it reads nothing more than Artist.ListSimilar did.
func (uc *artistUseCase) ListSimilar(ctx context.Context, artistID string, limit int32) ([]*entity.Artist, error) {
	artist, err := uc.artistRepo.Get(ctx, artistID)
	if err != nil {
		return nil, err
	}

	similar, err := uc.similarLister.ListSimilar(ctx, artist, similarLookupLimit)
	if err != nil {
		return nil, err
	}

	// Collected before registering: Create gives a new artist its id on the
	// object it is given.
	var unregistered []*entity.Artist
	isUnregistered := make(map[*entity.Artist]bool)
	for _, a := range similar {
		if a.ID == "" {
			unregistered = append(unregistered, a)
			isUnregistered[a] = true
		}
	}
	byMBID, _, err := uc.registerArtists(ctx, unregistered)
	if err != nil {
		return nil, err
	}
	registered := listedOnce(similar, func(a *entity.Artist) *entity.Artist {
		if isUnregistered[a] {
			return registeredAs(byMBID, a)
		}
		return a
	})

	return firstN(offered(registered, (*entity.Artist).IsOffered), limit), nil
}

// cannot write into the cached backing array.
func firstN(artists []*entity.Artist, n int32) []*entity.Artist {
	if n <= 0 || int(n) >= len(artists) {
		return artists[:len(artists):len(artists)]
	}
	return artists[:n:n]
}

// ListTop returns, of the artists Artist.ListTop lists for the country, those
// offered to fans when they were read, at most [TopArtistsReuse] ago: the first
// limit of them, 50 when limit is 0. tag is ignored.
func (uc *artistUseCase) ListTop(ctx context.Context, country string, _ string, limit int32) ([]*entity.Artist, error) {
	if _, ok := entity.TopCountryCode(country); !ok {
		country = ""
	}
	if limit <= 0 {
		limit = entity.DefaultTopLimit
	}
	// The read keeps as many offered artists as the largest limit asks for, so
	// one read serves every limit: the order is total, so a smaller list is its
	// first entries.
	reads, err := uc.topArtists.of(ctx, []string{country}, uc.clock, func(ctx context.Context, _ []string) (map[string][]*entity.Artist, error) {
		listed, err := uc.artistRepo.ListTop(ctx, country)
		if err != nil {
			return nil, err
		}
		return map[string][]*entity.Artist{country: firstN(offered(listed, (*entity.Artist).IsOffered), entity.MaxTopLimit)}, nil
	})
	if err != nil {
		return nil, err
	}
	return firstN(reads[country], limit), nil
}

// offered returns the artists isOffered accepts, in order:
// [entity.Artist.IsOffered] for similar and top artists,
// [entity.Artist.IsOfferedInSearch] for name search.
func offered(artists []*entity.Artist, isOffered func(*entity.Artist) bool) []*entity.Artist {
	result := make([]*entity.Artist, 0, len(artists))
	for _, a := range artists {
		if isOffered(a) {
			result = append(result, a)
		}
	}
	return result
}

// offeredNow returns the artists of an earlier result that isOffered accepts
// by now, in order, as they are now: it reads them again with one ListByMBIDs
// call by their lookup MBIDs (the listening MBID, which never changes, or the
// MBID of an artist without one).
func (uc *artistUseCase) offeredNow(ctx context.Context, artists []*entity.Artist, isOffered func(*entity.Artist) bool) ([]*entity.Artist, error) {
	if len(artists) == 0 {
		return []*entity.Artist{}, nil
	}
	mbids := make([]string, len(artists))
	for i, a := range artists {
		mbids[i] = a.LookupMBID()
	}
	current, err := uc.artistRepo.ListByMBIDs(ctx, mbids)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*entity.Artist, len(current))
	for _, a := range current {
		byID[a.ID] = a
	}
	result := make([]*entity.Artist, 0, len(artists))
	for _, a := range artists {
		if now, ok := byID[a.ID]; ok && isOffered(now) {
			result = append(result, now)
		}
	}
	return result, nil
}

// persistArtists registers the artists as registerArtists does and returns the
// registered artists in the original input order, each once, and whether the
// limit on new artists held some back.
func (uc *artistUseCase) persistArtists(ctx context.Context, artists []*entity.Artist) ([]*entity.Artist, bool, error) {
	byMBID, heldBack, err := uc.registerArtists(ctx, artists)
	if err != nil {
		return nil, false, err
	}
	return listedOnce(artists, func(a *entity.Artist) *entity.Artist {
		return registeredAs(byMBID, a)
	}), heldBack, nil
}

// registerArtists looks up existing artists by MBID (an artist's MBID or its
// listening MBID), creates only missing ones, and returns the registered
// artists indexed by their MBIDs. New artists are registered as given
// (Unverified), unless maxNewPerHour or more artists were registered in the
// last 60 minutes: then it registers none, reports that it held some back and
// logs an error, which alerts an admin. All input
// artists must have a non-empty listening MBID (caller responsibility).
func (uc *artistUseCase) registerArtists(ctx context.Context, artists []*entity.Artist) (map[string]*entity.Artist, bool, error) {
	if len(artists) == 0 {
		return map[string]*entity.Artist{}, false, nil
	}

	ctx, span := otel.Tracer("usecase/artist").Start(ctx, "PersistArtists")
	defer span.End()
	span.SetAttributes(attribute.Int("persist.input_count", len(artists)))

	// Step 1: Collect MBIDs.
	// A match is keyed by its listening MBID, the MBID it was found under,
	// which deciding its MBID does not change.
	mbids := make([]string, len(artists))
	for i, a := range artists {
		mbids[i] = a.LookupMBID()
	}

	// Step 2: Read existing.
	existing, err := uc.artistRepo.ListByMBIDs(ctx, mbids)
	if err != nil {
		return nil, false, err
	}

	existingSet := make(map[string]*entity.Artist, len(existing))
	indexByMBIDs(existingSet, existing)

	// Step 3: Determine missing.
	var missing []*entity.Artist
	for _, a := range artists {
		if _, ok := existingSet[a.LookupMBID()]; !ok {
			missing = append(missing, a)
		}
	}

	// Step 4: Create missing, unless too many artists are new already. The
	// count is read without a lock: calls at the same moment may all pass, which
	// the limit leaves room for.
	if len(missing) > 0 {
		recent, err := uc.artistRepo.CountRegisteredSince(ctx, uc.clock().Add(-newArtistsWindow))
		if err != nil {
			return nil, false, err
		}
		if recent >= uc.maxNewPerHour {
			uc.logger.Error(ctx, LogNewArtistLimitReached, nil,
				slog.Int("registered_last_hour", recent),
				slog.Int("limit", uc.maxNewPerHour),
				slog.Int("held_back", len(missing)),
			)
			return existingSet, true, nil
		}
		created, err := uc.artistRepo.Create(ctx, missing...)
		if err != nil {
			return nil, false, err
		}
		// Artist.Create announces each artist it registered (ARTIST.created).
		indexByMBIDs(existingSet, created)
	}

	span.SetAttributes(attribute.Int("persist.created_count", len(missing)))

	return existingSet, false, nil
}

// registeredAs returns the registered artist a match stands for in index, or
// nil. A match whose MBID was corrected to one another artist already holds is
// that artist: Create returned it, indexed under its own MBIDs.
func registeredAs(index map[string]*entity.Artist, match *entity.Artist) *entity.Artist {
	if a, ok := index[match.LookupMBID()]; ok {
		return a
	}
	return index[match.MBID]
}

// listedOnce returns the artist resolve gives for each result, in the results'
// order. A result it gives none for is left out, and an artist is listed once,
// at its first position, even when several results resolve to it.
func listedOnce(results []*entity.Artist, resolve func(*entity.Artist) *entity.Artist) []*entity.Artist {
	artists := make([]*entity.Artist, 0, len(results))
	listed := make(map[string]bool, len(results))
	for _, r := range results {
		a := resolve(r)
		if a != nil && !listed[a.ID] {
			listed[a.ID] = true
			artists = append(artists, a)
		}
	}
	return artists
}

// indexByMBIDs adds each artist to index under its MBID and its listening
// MBID, so a match under either finds it.
func indexByMBIDs(index map[string]*entity.Artist, artists []*entity.Artist) {
	for _, a := range artists {
		for _, mbid := range a.MBIDs() {
			index[mbid] = a
		}
	}
}

// hashString creates a simple hash of a string for cache key consistency.
func hashString(s string) string {
	h := sha256.New()
	h.Write([]byte(s))
	return hex.EncodeToString(h.Sum(nil))
}

// Get implements [ArtistUseCase].
func (uc *artistUseCase) Get(ctx context.Context, id string) (*entity.Artist, error) {
	return uc.artistRepo.Get(ctx, id)
}

// ListByOrganizer implements [ArtistUseCase].
func (uc *artistUseCase) ListByOrganizer(ctx context.Context, organizerID string) ([]*entity.Artist, error) {
	if _, err := uc.organizerRepo.Get(ctx, organizerID); err != nil {
		return nil, err
	}
	return uc.organizerRepo.ListArtists(ctx, organizerID)
}

// artistRefreshOutcome is what one Refresh changed.
type artistRefreshOutcome struct {
	renamed bool
	ended   bool
}

// CorrectMBID implements [ArtistUseCase].
func (uc *artistUseCase) CorrectMBID(ctx context.Context, artistID, mbid string) (*entity.Artist, error) {
	if err := entity.ValidateMBID(mbid); err != nil {
		return nil, err
	}
	artist, err := uc.artistRepo.Get(ctx, artistID)
	if err != nil {
		return nil, err
	}
	// Look the MBID up before changing anything, so a mistyped MBID stores
	// nothing. The catalog answers a merged MBID with the surviving one; that
	// canonical MBID is what a later lookup returns, so it is the one stored.
	catalog, err := uc.idManager.GetArtist(ctx, mbid)
	if err != nil {
		return nil, err
	}
	if catalog.MBID == "" {
		return nil, apperr.New(codes.Internal, "the catalog returned no MBID", slog.String("mbid", mbid))
	}
	canonical := catalog.MBID
	name := catalog.Name
	if name == "" {
		name = artist.Name
	}
	if err := uc.artistRepo.UpdateMBID(ctx, artistID, canonical, name, catalog.ActivityEnded, catalog.KnownNames); err != nil {
		return nil, err
	}
	uc.logger.Info(ctx, "artist mbid corrected",
		slog.String("artist_id", artistID),
		slog.String("old_mbid", artist.MBID),
		slog.String("new_mbid", canonical),
	)
	return uc.artistRepo.Get(ctx, artistID)
}

// Refresh implements [ArtistUseCase].
func (uc *artistUseCase) Refresh(ctx context.Context, artistID, mbid, currentName string) error {
	_, err := uc.refresh(ctx, artistID, mbid, currentName)
	return err
}

// refresh reads the artist from the catalog and stores its name, known names
// and activity status, and the surviving MBID when the catalog merged the
// artist's, reporting what it found. Every write names the MBID it
// looked up, so it changes nothing when the MBID was replaced in the meantime.
func (uc *artistUseCase) refresh(ctx context.Context, artistID, mbid, currentName string) (artistRefreshOutcome, error) {
	var outcome artistRefreshOutcome

	catalog, err := uc.idManager.GetArtist(ctx, mbid)
	switch {
	case errors.Is(err, apperr.ErrNotFound):
		uc.logger.Warn(ctx, "catalog has no artist for the MBID; leaving the artist unchanged", analyticslog.Attrs(analyticslog.TopicCatalogSync,
			slog.String("artist_id", artistID),
			slog.String("mbid", mbid),
		)...)
		return outcome, nil
	case err != nil:
		return outcome, fmt.Errorf("get artist %s from the catalog: %w", artistID, err)
	}

	name := currentName
	switch {
	case catalog.Name == "":
		uc.logger.Warn(ctx, "catalog returned an empty name; keeping the current name",
			slog.String("artist_id", artistID),
			slog.String("mbid", mbid),
		)
	case catalog.Name != currentName:
		stored, err := uc.artistRepo.UpdateName(ctx, artistID, mbid, catalog.Name)
		if err != nil {
			return outcome, fmt.Errorf("update name of artist %s: %w", artistID, err)
		}
		name = catalog.Name
		// Not stored when the MBID was replaced since it was looked up.
		if stored {
			outcome.renamed = true
			uc.logger.Info(ctx, "artist name updated to canonical", analyticslog.Attrs(analyticslog.TopicCatalogSync,
				slog.String("artist_id", artistID),
				slog.String("old_name", currentName),
				slog.String("new_name", catalog.Name),
			)...)
		}
	}

	// Aliases change on their own, so the known names are stored also when the
	// name is unchanged.
	knownNames := entity.NewKnownNames(append([]string{name}, catalog.KnownNames...)...)
	if err := uc.artistRepo.UpdateKnownNames(ctx, artistID, mbid, knownNames); err != nil {
		return outcome, fmt.Errorf("update known names of artist %s: %w", artistID, err)
	}

	if err := uc.artistRepo.UpdateActivityEnded(ctx, artistID, mbid, catalog.ActivityEnded); err != nil {
		return outcome, fmt.Errorf("update activity status of artist %s: %w", artistID, err)
	}
	outcome.ended = catalog.ActivityEnded

	// Last, because the writes above name the old MBID: when one of them fails,
	// the artist keeps the merged MBID and is due again on the next run.
	if catalog.MBID == mbid {
		return outcome, nil
	}
	return outcome, uc.followMerge(ctx, artistID, mbid, catalog.MBID)
}

// followMerge gives the artist the MBID the catalog merged its MBID into. When
// another registered artist has that MBID, both stay as they are.
func (uc *artistUseCase) followMerge(ctx context.Context, artistID, merged, into string) error {
	err := uc.artistRepo.UpdateMergedMBID(ctx, artistID, merged, into)
	switch {
	case errors.Is(err, apperr.ErrAlreadyExists):
		// A warning, not an error: nothing combines two artists yet, so an
		// alert every day would have nothing to do.
		uc.logger.Warn(ctx, "another artist has the MBID the catalog merged this one into; leaving both apart", analyticslog.Attrs(analyticslog.TopicCatalogSync,
			slog.String("artist_id", artistID),
			slog.String("mbid", merged),
			slog.String("merged_into_mbid", into),
		)...)
	case err != nil:
		return fmt.Errorf("update merged mbid of artist %s: %w", artistID, err)
	}
	return nil
}

// verifyUnverified verifies, one at a time and oldest first, every Unverified
// artist, recording the outcome in summary. It stops after
// entity.ArtistRefreshMaxConsecutiveFailures failures in a row and when ctx is
// done; a failed artist stays Unverified for the next run.
func (uc *artistUseCase) verifyUnverified(ctx context.Context, summary *ArtistRefreshSummary) error {
	artists, err := uc.artistRepo.ListByMBIDStatus(ctx, entity.MBIDStatusUnverified)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("list unverified artists: %w", err)
	}
	summary.Unverified = len(artists)

	var consecutiveFailures int
	for _, artist := range artists {
		if ctx.Err() != nil {
			return nil
		}
		summary.VerifyAttempted++
		status, err := uc.verifyMBID(ctx, artist.ID)
		if err != nil && ctx.Err() != nil {
			// Asked to stop: the artist stays Unverified for the next run, and
			// a stopped run is not a failure.
			summary.VerifyAttempted--
			return nil
		}
		if err != nil {
			summary.VerifyFailed++
			consecutiveFailures++
			uc.logger.Error(ctx, "failed to verify artist MBID", err,
				slog.String("artist_id", artist.ID),
				slog.String("artist_name", artist.Name),
			)
			if consecutiveFailures >= entity.ArtistRefreshMaxConsecutiveFailures {
				summary.VerifyCircuitBroken = true
				uc.logger.Error(ctx, "circuit breaker activated: stopping MBID verification after consecutive failures", nil,
					slog.Int("consecutive_failures", consecutiveFailures),
				)
				return nil
			}
			continue
		}
		consecutiveFailures = 0
		switch status {
		case entity.MBIDStatusVerified:
			summary.Verified++
		case entity.MBIDStatusAmbiguous:
			summary.Ambiguous++
		}
	}
	return nil
}

// artistRefreshSlot returns the rotation slot of the day of now in Japan time:
// the whole days from 1970-01-01 to that day, modulo entity.ArtistRefreshSlots.
func artistRefreshSlot(now time.Time) int {
	japan, err := entity.LoadZone("Asia/Tokyo")
	if err != nil {
		panic(err) // the zone is embedded, so this cannot happen
	}
	days := entity.LocalDateIn(now, japan).Unix() / (24 * 60 * 60)
	return int(days % entity.ArtistRefreshSlots)
}

// RefreshDue implements [ArtistUseCase].
func (uc *artistUseCase) RefreshDue(ctx context.Context) (ArtistRefreshSummary, error) {
	summary := ArtistRefreshSummary{Slot: artistRefreshSlot(uc.clock())}

	// The slot first: it takes minutes, while verifying a backlog of
	// Unverified artists can take hours, and a run stopped on the way (a node
	// scale-down evicts the Pod) must not skip the refresh.
	if err := uc.refreshSlot(ctx, &summary); err != nil {
		return summary, err
	}
	if ctx.Err() != nil {
		return summary, nil
	}
	if err := uc.verifyUnverified(ctx, &summary); err != nil {
		return summary, err
	}
	return summary, nil
}

// refreshSlot refreshes, one at a time, every Verified artist due in the
// summary's slot (Artist.ListRefreshDue), recording the outcome in summary. It stops after
// entity.ArtistRefreshMaxConsecutiveFailures failures in a row, and when ctx is
// done it stops without counting or logging the interrupted artist.
func (uc *artistUseCase) refreshSlot(ctx context.Context, summary *ArtistRefreshSummary) error {
	artists, err := uc.artistRepo.ListRefreshDue(ctx, entity.ArtistRefreshSlots, summary.Slot)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("list artists of refresh slot %d: %w", summary.Slot, err)
	}
	summary.Listed = len(artists)

	var consecutiveFailures int
	for _, artist := range artists {
		if ctx.Err() != nil {
			break
		}
		// An artist whose MBID is not Verified may carry a namesake's MBID:
		// adopting that namesake's name would change the name its namesakes
		// are looked up by. It is not offered to fans either.
		if artist.MBIDStatus != entity.MBIDStatusVerified {
			continue
		}

		summary.Attempted++
		outcome, err := uc.refresh(ctx, artist.ID, artist.MBID, artist.Name)
		if err != nil && ctx.Err() != nil {
			// Asked to stop: not a failure; the artist is read again on the
			// slot's next turn.
			summary.Attempted--
			return nil
		}
		if err != nil {
			summary.Failed++
			consecutiveFailures++
			uc.logger.Error(ctx, "failed to refresh artist", err,
				slog.String("artist_id", artist.ID),
				slog.String("artist_name", artist.Name),
			)
			if consecutiveFailures >= entity.ArtistRefreshMaxConsecutiveFailures {
				summary.CircuitBroken = true
				uc.logger.Error(ctx, "circuit breaker activated: stopping after consecutive failures", nil,
					slog.Int("consecutive_failures", consecutiveFailures),
				)
				break
			}
			continue
		}
		consecutiveFailures = 0
		if outcome.renamed {
			summary.Renamed++
		}
		if outcome.ended {
			summary.Ended++
		}
	}
	return nil
}
