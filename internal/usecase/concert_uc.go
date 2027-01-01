package usecase

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/liverty-music/backend/internal/entity"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

// ConcertUseCase defines the interface for concert-related business logic.
type ConcertUseCase interface {
	// ListMergeTargets returns the other Concerts on the Concert's local date
	// that are at its Venue or at which one of its Artists performs, once
	// each, earliest first and one without a start time last.
	//
	// # Possible errors
	//
	//  - InvalidArgument: no event id is given.
	//  - NotFound: no Concert has the id.
	ListMergeTargets(ctx context.Context, eventID string) ([]*entity.Concert, error)
	// Merge merges the source Concert into the target ([entity.ConcertRepository.Merge]).
	//
	// # Possible errors
	//
	//  - InvalidArgument: an id is missing.
	//  - Those of Concert.Merge, returned unchanged.
	Merge(ctx context.Context, sourceID, targetID string) error

	// ListByPlace returns the discovered Concerts, with their Series,
	// performers, listed venue name and times, at the Venue holding the place
	// id on the local date, earliest first and one without a start time last.
	// An event with an EventDraft, and a PUBLISHED or CANCELLED one, is left
	// out. A place no Venue holds gives an empty list.
	//
	// # Possible errors
	//
	//  - InvalidArgument: the place id or the date is missing.
	ListByPlace(ctx context.Context, placeID string, date time.Time) ([]*entity.Concert, error)

	// List returns every published concert (no audience filter), each carrying
	// its event id and performers, for catalog review and management.
	//
	// # Possible errors
	//
	//  - Internal: database query failure.
	List(ctx context.Context) ([]*entity.Concert, error)

	// ListPublished returns every Concert that has a public concert page
	// ([entity.Event.HasEventPage]: PUBLISHED or CANCELLED, of a PUBLIC
	// first-party Series), past and upcoming, from Concert.List. A catalog
	// with none gives an empty list.
	//
	// # Possible errors
	//
	// Those of Concert.List, returned unchanged:
	//
	//  - Internal: database query failure.
	ListPublished(ctx context.Context) ([]*entity.Concert, error)

	// ListCatalogByArtist returns every published concert the artist performs
	// in (no audience filter: CANCELLED and UNLISTED included), for an admin
	// to manage that artist's concerts.
	//
	// # Possible errors
	//
	//  - InvalidArgument: no artist is given.
	//  - Internal: database query failure.
	ListCatalogByArtist(ctx context.Context, artistID string) ([]*entity.Concert, error)

	// Delete permanently removes a published concert by its event id with the
	// records that depend only on it (see [entity.ConcertRepository.Delete]
	// for the exact set); nothing is recorded about its slot. It is idempotent: deleting an id that no longer exists succeeds.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If the event id is empty or malformed.
	//  - FailedPrecondition: If the event has a Paid Order, a Settlement that
	//    is not Reversed, or a purchase in progress.
	//  - Internal: If the delete fails.
	Delete(ctx context.Context, eventID string) error

	// ListByArtist returns the artist's Concerts of every date that are
	// visible to fans, the earliest first (Concert.ListByArtist), from a read
	// sent at most [ArtistConcertsReuse] ago. An artist with no Concerts, and
	// an artist that does not exist, give an empty list, not an error.
	//
	// # Possible errors
	//
	//  - InvalidArgument: no artist id is given.
	//  - DeadlineExceeded: ctx's time ended while the store was read.
	//  - Unavailable: the store cannot be reached, or the shared read ran
	//    over its time.
	//  - Internal: database query failure.
	ListByArtist(ctx context.Context, artistID string) ([]*entity.Concert, error)

	// ListFollowed returns the fan-visible Concerts of the artists the user
	// follows whose local date is on or after from (Concert.ListByFollower),
	// grouped by date and sorted into home, nearby and away lists by
	// proximity to home. A nil from means the current date onward. A user
	// who follows no artist, and a user that does not exist, give no groups,
	// not an error.
	//
	// # Possible errors
	//
	//  - Internal: database query failure.
	ListFollowed(ctx context.Context, userID string, home *entity.Home, from *time.Time) ([]*entity.ProximityGroup, error)

	// ListByArtists returns concerts for the specified artists, grouped by date
	// and classified by proximity to the given home. Each artist's concerts
	// come from a read sent at most [ArtistConcertsReuse] ago, shared with
	// ListByArtist.
	//
	// # Possible errors
	//
	//  - DeadlineExceeded: ctx's time ended while the store was read.
	//  - Unavailable: the store cannot be reached, or the shared read ran
	//    over its time.
	//  - Internal: database query failure.
	ListByArtists(ctx context.Context, artistIDs []string, home *entity.Home) ([]*entity.ProximityGroup, error)

	// ListByLocation returns all concerts in or near the first-level Area
	// whose local_event_date falls within [from, to], grouped by date and
	// classified by proximity to the Area and its reference point. Only HOME
	// and NEARBY concerts are returned; AWAY-only date groups are omitted
	// entirely. An Area without a reference point yields only its HOME
	// concerts.
	//
	// # Possible errors
	//
	//  - InvalidArgument: the date range exceeds the maximum window, or the
	//    area is no first-level Area.
	//  - Internal: database query failure.
	ListByLocation(ctx context.Context, area string, from, to time.Time) ([]*entity.ProximityGroup, error)

	// SearchNewConcerts starts a search for new concerts of the artist and
	// returns without waiting for it. Unless a rule skips the search (the
	// artist's activity has ended, an active organizer represents it, or no
	// search is due yet (entity.ConcertSearch.DueTime)), it records the
	// ConcertSearch as pending and starts the search-concerts workflow named
	// after the artist and that search time (RunSearch). It reports whether it
	// started one: a skipped artist is no failure.
	//
	// trigger names what started the search; it is reported with the search's
	// outcome when the external search is called.
	//
	// # Possible errors
	//
	//  - NotFound: If the artist does not exist.
	//  - Internal: If the artist is missing the name or MBID a search needs,
	//    or the database fails.
	//  - Unavailable: If the search cannot be started.
	SearchNewConcerts(ctx context.Context, artistID string, trigger SearchTrigger) (started bool, err error)

	// ListSearchDue returns, of the followed artists, those a search is due
	// for now, the one due longest first: an artist searched before is due
	// since entity.ConcertSearch.DueTime, one never searched since the create
	// time of its oldest present Follow. An artist whose activity has ended or
	// that an active organizer represents is left out. One whose representation
	// cannot be checked stays in, so that SearchNewConcerts reports the failure.
	//
	// # Possible errors
	//
	//  - Internal: If the concert searches cannot be read.
	ListSearchDue(ctx context.Context, followed []*entity.AnyFollowedArtist) ([]*SearchDue, error)

	// RunSearch is the search-concerts workflow, one attempt of a search that
	// SearchNewConcerts started. Only the workflow worker runs it.
	//
	// # Possible errors
	//
	//  - Internal: If the search or the artist cannot be read, or an attempt
	//    cannot be recorded.
	RunSearch(ctx context.Context, f Flow, in ConcertSearchAttempt) (struct{}, error)

	// SearchNewConcertsOnFirstFollow triggers concert discovery for an artist
	// the very first time it is followed by anyone, and is a no-op on every
	// later follow. It is the discovery trigger for the FOLLOW.created event:
	// the receiver decodes the announcement and calls this method so the
	// Follow use case never depends on concert discovery.
	//
	// "First follow" is determined by the absence of a ConcertSearch row
	// (ConcertSearch.GetByArtistID NotFound); once SearchNewConcerts marks the
	// artist as searched, subsequent calls for the same artist are a no-op
	// here. When several fans follow the same artist concurrently, each
	// publishes its own FOLLOW.created event and this method may run more
	// than once for the artist, but the search's own dedup (against
	// already-known concerts and pending concert candidates) and the DB natural key
	// on events guarantee any discovered concerts are stored only once.
	//
	// Once as many artists were searched in the last 24 hours as the limit on
	// searches on a follow, it starts none and succeeds: the artist stays never
	// searched, and a daily run takes it.
	//
	// # Possible errors
	//
	//  - Internal: concert search lookup failure, or the searches of the last
	//    24 hours cannot be counted; no search starts.
	//  - Any error of SearchNewConcerts.
	SearchNewConcertsOnFirstFollow(ctx context.Context, artistID string) error

	// Get returns the Concert of one Event when that Event has a concert page
	// (see [entity.Event.HasEventPage]). The returned Concert carries its own
	// publish state and its Series as every Concert read returns it, including
	// its description, cover image, visibility and publish state. No signed-in
	// caller is needed.
	//
	// # Possible errors
	//
	//  - NotFound: If no Concert has the id, or its Event has no concert page.
	//    The same error is returned in every case so a caller cannot learn
	//    whether a DRAFT or UNLISTED event exists.
	//  - Any other repository error, returned unchanged.
	Get(ctx context.Context, eventID string) (*entity.Concert, error)

	// ListBySeries returns every Concert of one Series that has a concert page,
	// ordered by local date and then by start time (as
	// ConcertRepository.ListEventsBySeries orders them). Each Concert carries
	// its Series as every Concert read returns it. No signed-in caller is
	// needed.
	//
	// # Possible errors
	//
	//  - NotFound: If no Series has the id, or the Series has no concert page.
	//  - Any other repository error, returned unchanged.
	ListBySeries(ctx context.Context, seriesID string) ([]*entity.Concert, error)
}

// errNoEventPage is the single NotFound returned by Get and ListBySeries for
// every miss, so the response never reveals why an event has no page.
func errNoEventPage() error {
	return apperr.New(codes.NotFound, "concert page not found")
}

// concertUseCase implements ConcertUseCase; concertCandidateUseCase builds on
// it, so concert read logic stays in one place.
type concertUseCase struct {
	artistRepo           entity.ArtistRepository
	concertRepo          entity.ConcertRepository
	venueRepo            entity.VenueRepository
	seriesRepo           entity.SeriesRepository
	organizerRepo        entity.OrganizerRepository
	concertSearchRepo    entity.ConcertSearchRepository
	concertCandidateRepo entity.ConcertCandidateRepository
	rejectedConcertRepo  entity.RejectedConcertRepository
	concertSearcher      entity.ConcertSearcher
	areas                entity.AreaRepository
	workflows            Workflows
	metrics              ConcertMetrics
	// analytics receives the concert.search.completed signal; nil sends none.
	analytics AnalyticsClient
	// freshness decides how long a search or a find suppresses the next
	// external search.
	freshness SearchFreshness
	// firstFollowLimit is how many artists may have been searched in the last
	// 24 hours for a follow still to start a search.
	firstFollowLimit int
	clock            Clock
	logger           *logging.Logger
	// artistConcerts keeps the fan-visible concerts of each artist read for
	// ListByArtist and ListByArtists.
	artistConcerts *recentReads[[]*entity.Concert]
}

// SearchFreshness holds the windows that decide whether SearchNewConcerts
// skips an Artist's external search. Each is configured per environment.
type SearchFreshness struct {
	// CacheTTL is how long a completed search is reused before a repeat
	// external call is allowed.
	CacheTTL time.Duration
	// DiscoveryWindow is how long after a successful discovery the external
	// search is skipped, since announcements arrive in batches then go quiet.
	DiscoveryWindow time.Duration
	// QuietAfter makes an Artist quiet when its last find is longer ago than
	// this, or when it was never found; zero makes no Artist quiet.
	QuietAfter time.Duration
	// QuietTTL replaces CacheTTL for a quiet Artist.
	QuietTTL time.Duration
}

// cacheTTL is how long the completed search s suppresses the next one:
// QuietTTL for a quiet Artist, CacheTTL otherwise.
func (f SearchFreshness) cacheTTL(s *entity.ConcertSearch, now time.Time) time.Duration {
	if f.QuietAfter > 0 && (s.LastFindTime.IsZero() || now.Sub(s.LastFindTime) > f.QuietAfter) {
		return f.QuietTTL
	}
	return f.CacheTTL
}

// dueTime is the time since when a search is due under the windows of f. The
// freshness window is the one of the artist at now.
func (f SearchFreshness) dueTime(s *entity.ConcertSearch, now time.Time) time.Time {
	return s.DueTime(f.cacheTTL(s, now), pendingTimeout, f.DiscoveryWindow)
}

// SearchDue is a followed artist a search is due for.
type SearchDue struct {
	// Artist is the followed artist.
	Artist *entity.Artist
	// DueTime is since when the search is due.
	DueTime time.Time
}

// firstFollowWindow is the time whose searched artists count against the limit
// on searches on a follow.
const firstFollowWindow = 24 * time.Hour

// pendingTimeout is the age up to which a pending concert search counts as in
// progress: the time its attempts may keep calling the external search. An
// older one is searched again (self-healing for a search that never ended).
const pendingTimeout = searchWindow

// statusUpdateTimeout is the context timeout for recording a search's find.
// Uses a fresh context.Background() to ensure updates succeed even when the
// parent context (Gemini API call) has expired.
const statusUpdateTimeout = 5 * time.Second

// Compile-time interface compliance check
var _ ConcertUseCase = (*concertUseCase)(nil)

// NewConcertUseCase creates a new concert use case.
// It orchestrates concert searching, retrieval, the hand-over of new concerts, and the
// admin approval/management operations (approve, reject, list, delete).
// callTimeout is the time the server gives a call, which the reads the calls of
// ListByArtist and ListByArtists share get too; a process that serves no calls
// passes 0 and does not call them. firstFollowLimit is the number of artists
// searched in 24 hours from which SearchNewConcertsOnFirstFollow starts no
// search; a process that does not call it passes 0.
func NewConcertUseCase(
	artistRepo entity.ArtistRepository,
	concertRepo entity.ConcertRepository,
	venueRepo entity.VenueRepository,
	seriesRepo entity.SeriesRepository,
	organizerRepo entity.OrganizerRepository,
	concertSearchRepo entity.ConcertSearchRepository,
	concertCandidateRepo entity.ConcertCandidateRepository,
	rejectedConcertRepo entity.RejectedConcertRepository,
	concertSearcher entity.ConcertSearcher,
	areas entity.AreaRepository,
	workflows Workflows,
	metrics ConcertMetrics,
	analytics AnalyticsClient,
	freshness SearchFreshness,
	callTimeout time.Duration,
	firstFollowLimit int,
	clock Clock,
	logger *logging.Logger,
) *concertUseCase {
	return &concertUseCase{
		artistRepo:           artistRepo,
		concertRepo:          concertRepo,
		venueRepo:            venueRepo,
		seriesRepo:           seriesRepo,
		organizerRepo:        organizerRepo,
		concertSearchRepo:    concertSearchRepo,
		concertCandidateRepo: concertCandidateRepo,
		rejectedConcertRepo:  rejectedConcertRepo,
		concertSearcher:      concertSearcher,
		areas:                areas,
		workflows:            workflows,
		metrics:              metrics,
		analytics:            analytics,
		freshness:            freshness,
		firstFollowLimit:     firstFollowLimit,
		clock:                clock,
		logger:               logger,
		artistConcerts:       newRecentReads(ArtistConcertsReuse, artistConcertsKept, callTimeout, func(c []*entity.Concert) int { return 1 + len(c) }, logger),
	}
}

const (
	// ArtistConcertsReuse is how long ConcertUseCase.ListByArtist and
	// ListByArtists answer from one read of an artist's concerts. They are the
	// same for every caller.
	ArtistConcertsReuse = 60 * time.Second
	// artistConcertsKept bounds the artists and concerts kept together, a few
	// kilobytes each, so that what callers ask for cannot exhaust the memory.
	artistConcertsKept = 10_000
)

// ListByArtist returns the artist's fan-visible concerts of every date, from a
// read sent at most [ArtistConcertsReuse] ago. The Concerts are shared with
// other callers: the caller must not write to them.
func (uc *concertUseCase) ListByArtist(ctx context.Context, artistID string) ([]*entity.Concert, error) {
	// An id is the same in upper case, and the database returns it in lower.
	key := strings.ToLower(artistID)
	reads, err := uc.artistConcerts.of(ctx, []string{key}, uc.clock, func(ctx context.Context, _ []string) (map[string][]*entity.Concert, error) {
		concerts, err := uc.concertRepo.ListByArtist(ctx, key)
		if err != nil {
			return nil, err
		}
		return map[string][]*entity.Concert{key: concerts}, nil
	})
	if err != nil {
		return nil, err
	}

	return slices.Clone(reads[key]), nil
}

// concertsByArtists returns, once each and by local date, the fan-visible
// concerts of the artists. It reads together the artists with no read sent at
// most [ArtistConcertsReuse] ago. The Concerts are shared with other callers.
func (uc *concertUseCase) concertsByArtists(ctx context.Context, artistIDs []string) ([]*entity.Concert, error) {
	keys := make([]string, len(artistIDs))
	for i, id := range artistIDs {
		keys[i] = strings.ToLower(id)
	}
	reads, err := uc.artistConcerts.of(ctx, keys, uc.clock, func(ctx context.Context, missing []string) (map[string][]*entity.Concert, error) {
		concerts, err := uc.concertRepo.ListByArtists(ctx, missing)
		if err != nil {
			return nil, err
		}
		return byPerformer(concerts, missing), nil
	})
	if err != nil {
		return nil, err
	}
	return onceEach(reads, keys), nil
}

// byPerformer lists, under each of the ids, the concerts it performs in, in
// their order.
func byPerformer(concerts []*entity.Concert, artistIDs []string) map[string][]*entity.Concert {
	byArtist := make(map[string][]*entity.Concert, len(artistIDs))
	for _, id := range artistIDs {
		byArtist[id] = nil
	}
	for _, c := range concerts {
		for _, a := range c.Artists {
			if of, ok := byArtist[a.ID]; ok {
				byArtist[a.ID] = append(of, c)
			}
		}
	}
	return byArtist
}

// onceEach returns the concerts listed under the ids, once each and by local
// date.
func onceEach(byArtist map[string][]*entity.Concert, artistIDs []string) []*entity.Concert {
	var concerts []*entity.Concert
	listed := make(map[string]bool)
	for _, id := range artistIDs {
		for _, c := range byArtist[id] {
			if !listed[c.ID] {
				listed[c.ID] = true
				concerts = append(concerts, c)
			}
		}
	}
	slices.SortFunc(concerts, func(a, b *entity.Concert) int {
		return cmp.Or(a.LocalDate.Compare(b.LocalDate), cmp.Compare(a.ID, b.ID))
	})
	return concerts
}

// Get returns the Concert of one Event when the Event has a concert page.
func (uc *concertUseCase) Get(ctx context.Context, eventID string) (*entity.Concert, error) {
	concerts, err := uc.concertRepo.ListByIDs(ctx, []string{eventID})
	if err != nil {
		return nil, err
	}
	if len(concerts) == 0 {
		return nil, errNoEventPage()
	}
	concert := concerts[0]
	if concert.Series == nil || !concert.HasEventPage(concert.Series) {
		return nil, errNoEventPage()
	}
	return concert, nil
}

// ListBySeries returns the Concerts of one Series that has a concert page, in
// ListEventsBySeries order.
func (uc *concertUseCase) ListBySeries(ctx context.Context, seriesID string) ([]*entity.Concert, error) {
	series, err := uc.seriesRepo.Get(ctx, seriesID)
	if err != nil {
		if errors.Is(err, apperr.ErrNotFound) {
			return nil, errNoEventPage()
		}
		return nil, err
	}

	// ListEventsBySeries leaves DRAFT events out, so a Series has a concert page
	// exactly when one of these events has one.
	events, err := uc.concertRepo.ListEventsBySeries(ctx, seriesID)
	if err != nil {
		return nil, err
	}
	if !series.HasAnyEventPage(events) {
		return nil, errNoEventPage()
	}

	ids := make([]string, len(events))
	for i, e := range events {
		ids[i] = e.ID
	}
	concerts, err := uc.concertRepo.ListByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}

	// ListByIDs orders by date only; restore the ListEventsBySeries order so
	// same-day shows are ordered by start time.
	byID := make(map[string]*entity.Concert, len(concerts))
	for _, c := range concerts {
		byID[c.ID] = c
	}
	ordered := make([]*entity.Concert, 0, len(concerts))
	for _, id := range ids {
		c, ok := byID[id]
		if !ok {
			continue
		}
		ordered = append(ordered, c)
	}
	return ordered, nil
}

// ListFollowed returns concerts for followed artists, grouped by date
// and classified into home/nearby/away lanes based on proximity to the user's home.
// A nil from defaults to today onward; a past from widens the range into the past.
func (uc *concertUseCase) ListFollowed(ctx context.Context, userID string, home *entity.Home, from *time.Time) ([]*entity.ProximityGroup, error) {
	concerts, err := uc.concertRepo.ListByFollower(ctx, userID, from)
	if err != nil {
		return nil, err
	}

	return entity.GroupByDateAndProximity(concerts, home), nil
}

// ListByArtists returns concerts for the specified artists, grouped by date
// and classified by proximity to the given home. The home's reference point
// is its Area's; a level 1 that resolves to no first-level Area, or to
// another one, leaves the home without one, so only its admin area is HOME.
func (uc *concertUseCase) ListByArtists(ctx context.Context, artistIDs []string, home *entity.Home) ([]*entity.ProximityGroup, error) {
	if home != nil {
		home.ReferencePoint = nil
		area, err := uc.areas.Resolve(ctx, home.Level1, nil)
		switch {
		case err == nil && area.Code == home.Level1:
			home.ReferencePoint = area.ReferencePoint
		case err != nil && !errors.Is(err, apperr.ErrNotFound) && !errors.Is(err, apperr.ErrInvalidArgument):
			return nil, err
		}
	}

	concerts, err := uc.concertsByArtists(ctx, artistIDs)
	if err != nil {
		return nil, fmt.Errorf("list concerts by artists: %w", err)
	}

	return entity.GroupByDateAndProximity(concerts, home), nil
}

// ListByLocation returns the concerts near the given reference point within
// [from, to], grouped by date, with only the HOME and NEARBY concerts of each
// date (entity.LocationQuery).
func (uc *concertUseCase) ListByLocation(ctx context.Context, area string, from, to time.Time) ([]*entity.ProximityGroup, error) {
	query := entity.LocationQuery{From: from, To: to}
	if err := query.Check(); err != nil {
		return nil, err
	}
	resolved, err := uc.areas.Resolve(ctx, area, nil)
	if errors.Is(err, apperr.ErrNotFound) || (err == nil && resolved.Code != area) {
		return nil, apperr.New(codes.InvalidArgument, "the area is no first-level Area", slog.String("area", area))
	}
	if err != nil {
		return nil, err
	}
	location := entity.LocationOf(resolved)
	query.Location = location

	concerts, err := uc.concertRepo.ListByLocation(ctx, location, from, to)
	if err != nil {
		return nil, fmt.Errorf("list concerts by location: %w", err)
	}
	return query.NearbyGroups(concerts), nil
}

// SearchTrigger names what started a SearchNewConcerts run, reported as the
// `trigger` of concert.search.completed.
type SearchTrigger string

const (
	// SearchTriggerDaily is the daily run over followed artists.
	SearchTriggerDaily SearchTrigger = "daily_run"
	// SearchTriggerFirstFollow is SearchNewConcertsOnFirstFollow.
	SearchTriggerFirstFollow SearchTrigger = "first_follow"
	// SearchTriggerManual is a run started by hand, outside the daily run.
	SearchTriggerManual SearchTrigger = "manual"
)

// Outcomes of the concert.search.completed signal.
const (
	concertSearchOutcomeFailed     = "failed"
	concertSearchOutcomeNothingNew = "nothing_new"
	concertSearchOutcomeFound      = "found"
)

// SearchNewConcerts records the search of the artist's new concerts and
// starts it; the search-concerts workflow does the rest.
func (uc *concertUseCase) SearchNewConcerts(ctx context.Context, artistID string, trigger SearchTrigger) (bool, error) {
	artist, err := uc.artistRepo.Get(ctx, artistID)
	if err != nil {
		return false, fmt.Errorf("failed to get artist: %w", err)
	}

	// An artist whose activity has ended (a dissolved group, a solo artist
	// who died) will not announce concerts: skip the external search. When
	// the catalog clears the end, the artist is searched again.
	if !artist.IsActive() {
		uc.logger.Debug(ctx, "skipping discovery for artist whose activity has ended",
			slog.String("artist_id", artistID),
		)
		return false, nil
	}

	skip, err := uc.skipSearch(ctx, artistID)
	if err != nil || skip {
		return false, err
	}

	// An artist row with an empty Name or MBID is a data-integrity problem
	// the search cannot recover from: both are required to search and to link
	// the concerts it finds. Fail before anything is recorded or spent; only
	// an admin's fix of the row helps, and the error keeps showing until then.
	if err := artist.CheckSearchable(); err != nil {
		return false, err
	}

	// Mark as pending. If this fails, abort: the search only runs for a
	// pending ConcertSearch.
	searchTime, err := uc.concertSearchRepo.Upsert(ctx, artistID, entity.ConcertSearchStatusPending)
	if err != nil {
		return false, fmt.Errorf("failed to mark search as pending: %w", err)
	}

	// No deadline: the engine counts one from the dequeue, so each attempt
	// checks the search window against the search time itself.
	first := ConcertSearchAttempt{ArtistID: artistID, SearchTime: searchTime, Trigger: trigger, Attempt: 1}
	if err := uc.workflows.Start(ctx, WorkflowSearchConcerts, searchAttemptID(artistID, searchTime, 1), first,
		WithQueue(ConcertSearchQueue), WithTimeout(messageTimeout)); err != nil {
		return false, fmt.Errorf("start the concert search: %w", err)
	}
	return true, nil
}

// ListSearchDue implements [ConcertUseCase].
func (uc *concertUseCase) ListSearchDue(ctx context.Context, followed []*entity.AnyFollowedArtist) ([]*SearchDue, error) {
	ids := make([]string, len(followed))
	for i, f := range followed {
		ids[i] = f.Artist.ID
	}
	searches, err := uc.concertSearchRepo.ListByArtists(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list concert searches: %w", err)
	}
	searchOf := make(map[string]*entity.ConcertSearch, len(searches))
	for _, s := range searches {
		searchOf[s.ArtistID] = s
	}

	now := uc.clock()
	due := make([]*SearchDue, 0, len(followed))
	for _, f := range followed {
		if !f.Artist.IsActive() {
			continue
		}
		since := f.OldestFollowCreateTime
		if s, ok := searchOf[f.Artist.ID]; ok {
			since = uc.freshness.dueTime(s, now)
		}
		if since.After(now) {
			continue
		}
		if represented, err := uc.isRepresented(ctx, f.Artist.ID); err == nil && represented {
			continue
		}
		due = append(due, &SearchDue{Artist: f.Artist, DueTime: since})
	}
	// The id breaks a tie, so that equal times give one order.
	slices.SortFunc(due, func(a, b *SearchDue) int {
		return cmp.Or(a.DueTime.Compare(b.DueTime), cmp.Compare(a.Artist.ID, b.Artist.ID))
	})
	return due, nil
}

// skipSearch reports whether no external search runs for the artist now, and
// logs why.
//
// Discovery exclusion: an artist whose concerts are managed directly by an
// active organizer is skipped. The organizer publishes their concerts via the
// authoring surface; a background re-discovery would only produce noisy
// duplicate-detection conflicts and consume external API quota for no net
// gain. When the organizer is deactivated, IsArtistRepresentedByActiveOrganizer
// returns false and discovery resumes automatically. A failure to check is an
// error: no search is made without knowing.
//
// Otherwise the stored concert search decides: skip until a search is due
// (entity.ConcertSearch.DueTime).
func (uc *concertUseCase) skipSearch(ctx context.Context, artistID string) (bool, error) {
	represented, err := uc.isRepresented(ctx, artistID)
	if err != nil || represented {
		return represented, err
	}

	concertSearch, err := uc.concertSearchRepo.GetByArtistID(ctx, artistID)
	if err != nil && !errors.Is(err, apperr.ErrNotFound) {
		return false, fmt.Errorf("failed to get concert search: %w", err)
	}
	if concertSearch == nil {
		return false, nil
	}
	now := uc.clock()
	// The same time orders the daily run, so the order and the skip cannot
	// disagree. A quiet Artist (no find in QuietAfter, or never) is searched
	// less often, and one with a recent find waits, since announcements arrive
	// in batches and then go quiet.
	if due := uc.freshness.dueTime(concertSearch, now); due.After(now) {
		uc.logger.Debug(ctx, "skipping external search, not due yet",
			slog.String("artist_id", artistID),
			slog.String("status", string(concertSearch.Status)),
			slog.Time("search_time", concertSearch.SearchTime),
			slog.Time("last_find_time", concertSearch.LastFindTime),
			slog.Time("due_time", due),
		)
		return true, nil
	}
	return false, nil
}

// isRepresented reports whether an active organizer represents the artist,
// and logs why discovery leaves it out.
func (uc *concertUseCase) isRepresented(ctx context.Context, artistID string) (bool, error) {
	if uc.organizerRepo == nil {
		return false, nil
	}
	represented, err := uc.organizerRepo.IsArtistRepresentedByActiveOrganizer(ctx, artistID)
	if err != nil {
		return false, fmt.Errorf("check organizer representation of artist %s: %w", artistID, err)
	}
	if represented {
		uc.logger.Debug(ctx, "skipping discovery for organizer-represented artist",
			slog.String("artist_id", artistID),
		)
	}
	return represented, nil
}

// SearchNewConcertsOnFirstFollow triggers concert discovery for an artist the
// first time it is followed by anyone (no ConcertSearch row exists yet), and is a
// no-op otherwise.
func (uc *concertUseCase) SearchNewConcertsOnFirstFollow(ctx context.Context, artistID string) error {
	_, err := uc.concertSearchRepo.GetByArtistID(ctx, artistID)
	if err == nil {
		// Concert search exists — artist has been searched before, skip.
		return nil
	}
	if !errors.Is(err, apperr.ErrNotFound) {
		return fmt.Errorf("check concert search for first-follow search: %w", err)
	}

	// No concert search: this is a first follow. The count is read without a
	// lock: follows at the same moment may all pass, which the limit leaves room
	// for.
	searched, err := uc.concertSearchRepo.CountSince(ctx, uc.clock().Add(-firstFollowWindow))
	if err != nil {
		return fmt.Errorf("count the recent concert searches: %w", err)
	}
	if searched >= uc.firstFollowLimit {
		uc.logger.Info(ctx, "first follow left to the daily run: too many artists were searched in the last 24 hours",
			slog.String("artist_id", artistID),
			slog.Int("searched_last_day", searched),
			slog.Int("limit", uc.firstFollowLimit),
		)
		return nil
	}

	uc.logger.Info(ctx, "first follow detected, triggering concert search",
		slog.String("artist_id", artistID),
	)
	if _, err := uc.SearchNewConcerts(ctx, artistID, SearchTriggerFirstFollow); err != nil {
		return fmt.Errorf("search new concerts for first follow: %w", err)
	}
	return nil
}

// markSearchFound records that the search discovered at least one new concert.
// The new concerts are already handed on; without the record, the Artist is
// searched again sooner than the discoveryWindow would otherwise allow.
func (uc *concertUseCase) markSearchFound(ctx context.Context, artistID string) error {
	updateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), statusUpdateTimeout)
	defer cancel()

	if err := uc.concertSearchRepo.MarkFound(updateCtx, artistID); err != nil {
		return fmt.Errorf("mark the concert search of artist %s as found: %w", artistID, err)
	}
	return nil
}

// List returns every published concert for admin catalog management. Read logic
// is shared with the consumer path through ConcertRepository; this method only
// strips the audience filter.
func (uc *concertUseCase) List(ctx context.Context) ([]*entity.Concert, error) {
	concerts, err := uc.concertRepo.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list published concerts: %w", err)
	}
	return concerts, nil
}

// ListPublished implements [ConcertUseCase].
func (uc *concertUseCase) ListPublished(ctx context.Context) ([]*entity.Concert, error) {
	concerts, err := uc.concertRepo.List(ctx)
	if err != nil {
		return nil, err
	}
	published := make([]*entity.Concert, 0, len(concerts))
	for _, c := range concerts {
		if c.Series != nil && c.HasEventPage(c.Series) {
			published = append(published, c)
		}
	}
	return published, nil
}

// ListCatalogByArtist implements [ConcertUseCase].
func (uc *concertUseCase) ListCatalogByArtist(ctx context.Context, artistID string) ([]*entity.Concert, error) {
	if artistID == "" {
		return nil, apperr.New(codes.InvalidArgument, "artist id must not be empty")
	}
	concerts, err := uc.concertRepo.ListCatalogByArtist(ctx, artistID)
	if err != nil {
		return nil, fmt.Errorf("list the artist's concerts: %w", err)
	}
	return concerts, nil
}

// Delete permanently removes a published concert by its event id, with the
// records that depend only on it (ConcertRepository.Delete). An empty id is
// rejected; deleting an absent id succeeds and changes nothing. A live
// purchase of the event fails it with the repository's FailedPrecondition,
// unchanged.
func (uc *concertUseCase) Delete(ctx context.Context, eventID string) error {
	if eventID == "" {
		return apperr.New(codes.InvalidArgument, "event id must not be empty")
	}
	if err := uc.concertRepo.Delete(ctx, eventID); err != nil {
		return fmt.Errorf("delete concert %q: %w", eventID, err)
	}
	return nil
}
