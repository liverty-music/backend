package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/analyticslog"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

// ConcertCandidateReview pairs a concert candidate with its resolved performer
// for presentation in the admin review queue.
type ConcertCandidateReview struct {
	// ConcertCandidate is the concert candidate row awaiting approval.
	ConcertCandidate *entity.ConcertCandidate
	// Performer is the artist who will perform at the concert.
	Performer *entity.Artist
}

// ApproveResolution selects how Approve reconciles a concert candidate that
// duplicates an already-published event. It mirrors the admin Approve RPC's
// Resolution enum but is defined in the usecase layer so the business logic does
// not depend on the generated proto types.
type ApproveResolution int

const (
	// ApproveResolutionUnspecified makes Approve return a DuplicateConflict
	// (without mutating state) when it detects a duplicate; otherwise it publishes.
	ApproveResolutionUnspecified ApproveResolution = iota
	// ApproveResolutionKeepExisting logs the concert candidate to the rejection
	// log with a duplicate reason, keeps its listed venue name among the
	// existing event's other listed venue names, makes its Artist a performer
	// of the event (unless it is an Organizer's event) and clears it, leaving
	// the event's listed venue name, Venue and times unchanged.
	ApproveResolutionKeepExisting
	// ApproveResolutionAdoptCandidate replaces the existing event's listed
	// venue name with the concert candidate's, keeping the replaced one among
	// its other listed venue names, fills its unknown start and open time,
	// makes the candidate's Artist a performer of the event (unless it is an
	// Organizer's event) and clears the concert candidate.
	ApproveResolutionAdoptCandidate
	// ApproveResolutionPublishSeparately publishes the candidate as another
	// show beside the event it collides with.
	ApproveResolutionPublishSeparately
)

// ApproveResult is the outcome of an approval attempt. A nil Conflict means the
// concert was published (or reconciled) and the concert candidate cleared. A non-nil
// Conflict means a duplicate was detected with no resolution chosen: no state was
// mutated and the caller must re-invoke Approve with a resolution.
type ApproveResult struct {
	// Conflict is set only on an unresolved duplicate; nil otherwise.
	Conflict *DuplicateConflict
}

// DuplicateConflict describes a concert candidate that maps onto an already-published
// event, carrying both records so the reviewer can choose a resolution.
type DuplicateConflict struct {
	// Existing is the already-published event's display-field preview.
	Existing *ExistingEventDisplay
	// ConcertCandidate is the concert candidate the reviewer proposed to publish.
	ConcertCandidate *entity.ConcertCandidate
	// ConcertCandidatePerformer is the artist the concert candidate was discovered for.
	ConcertCandidatePerformer *entity.Artist
	// SeparateShowPossible reports whether a second Event could exist beside
	// the existing one.
	SeparateShowPossible bool
}

// ExistingEventDisplay is the display-field preview of an already-published event
// that a concert candidate collides with. Venue identity is intentionally omitted —
// reconciliation never changes it.
type ExistingEventDisplay struct {
	// EventID is the unique identifier of the already-published event.
	EventID string
	// Title is the descriptive title of the existing event (from its series).
	Title string
	// ListedVenueName is the venue name currently stored on the existing event.
	ListedVenueName string
	// LocalDate is the local calendar date of the existing event.
	LocalDate time.Time
	// StartTime is the existing event's wall-clock start time at its venue; nil
	// when unknown.
	StartTime *entity.TimeOfDay
	// OpenTime is the existing event's wall-clock door-open time; nil when
	// unknown.
	OpenTime *entity.TimeOfDay
}

// ConcertCandidateUseCase is the admin-console approval gate over
// AI-discovered concerts: the review queue of ConcertCandidates, approving one
// into a published event, or rejecting it into the RejectedConcert record.
type ConcertCandidateUseCase interface {
	// List returns all concert candidates currently awaiting review, each
	// paired with the performing artist resolved per row. Results are ordered
	// oldest-first (review-queue order).
	//
	// # Possible errors
	//
	//  - Internal: If the repository query or a per-row artist lookup fails.
	List(ctx context.Context) ([]*ConcertCandidateReview, error)

	// Approve promotes a pending concert candidate to a published event. It resolves
	// or creates the venues row, and — when the concert candidate does not duplicate
	// an existing event — builds the Concert/Series/Event entities, inserts them
	// (Concert.Create announces CONCERT.created), and deletes the concert
	// candidate. The operation is
	// idempotent: if the concert candidate is already gone (e.g. double-click) the method
	// returns a non-conflict success without duplicating.
	//
	// The candidate collides with every Event at the resolved Venue and date
	// and every Event of its Artist on the date, except that the Artist's only
	// event there without a start time and publish state is filled. A
	// candidate that does not collide is filled in or published under its
	// Series. A colliding one depends on resolution:
	//   - ApproveResolutionUnspecified: returns an ApproveResult whose Conflict
	//     carries the existing event, the candidate and whether a second event
	//     could exist; nothing changes.
	//   - ApproveResolutionKeepExisting: records the candidate as rejected
	//     (attributed to reviewerID), keeps its listed venue name among the
	//     event's other ones and makes its Artist a performer of the event.
	//   - ApproveResolutionAdoptCandidate: gives the event the candidate's
	//     Venue, listed venue name and known times, records a replaced start
	//     time's listing as rejected and makes the Artist a performer. An
	//     Organizer's event is not changed: FailedPrecondition.
	//   - ApproveResolutionPublishSeparately: publishes the candidate beside
	//     the event; FailedPrecondition when the identity rule leaves no room.
	// An event only its Organizer knows takes the candidate under keep
	// existing and adopt alike.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If no Area or no time zone can be decided, or the
	//    given time zone is not one a Venue in that Area may have.
	//  - FailedPrecondition: If adopt the candidate is chosen against an
	//    Organizer's event.
	//  - Unavailable: If the map catalog cannot be reached for a new Venue's
	//    coordinates.
	//  - Internal: If the venue, series, or event mutation fails.
	Approve(ctx context.Context, concertCandidateID string, resolution ApproveResolution, area, timeZone *string, reviewerID string) (*ApproveResult, error)

	// Reject records the concert candidate in the rejection log and deletes the
	// concert candidate. It is idempotent: if the concert candidate is already gone, the
	// method returns success without creating a duplicate log entry.
	//
	// # Possible errors
	//
	//  - NotFound: If the concert candidate does not exist (idempotent — treated as
	//    success internally).
	//  - Internal: If the log append or delete fails.
	Reject(ctx context.Context, concertCandidateID string, reason string, reviewedBy string) error
}

// concertCandidateUseCase implements [ConcertCandidateUseCase] over the
// concert use case's repositories and venue/duplicate helpers.
type concertCandidateUseCase struct {
	*concertUseCase
	// places reads a new Venue's coordinates by its place id.
	places     entity.VenueMapCatalog
	transactor Transactor
}

var _ ConcertCandidateUseCase = (*concertCandidateUseCase)(nil)

// NewConcertCandidateUseCase creates the ConcertCandidate review use case on
// the dependencies of concerts and the map catalog that gives a new Venue
// its coordinates.
func NewConcertCandidateUseCase(concerts *concertUseCase, places entity.VenueMapCatalog, transactor Transactor) ConcertCandidateUseCase {
	return &concertCandidateUseCase{concertUseCase: concerts, places: places, transactor: transactor}
}

// List returns all concert candidates awaiting review, each paired with
// the resolved performing artist.
func (uc *concertCandidateUseCase) List(ctx context.Context) ([]*ConcertCandidateReview, error) {
	candidate, err := uc.concertCandidateRepo.ListPending(ctx)
	if err != nil {
		return nil, fmt.Errorf("list pending concert candidates: %w", err)
	}

	reviews := make([]*ConcertCandidateReview, 0, len(candidate))
	for _, sc := range candidate {
		artist, err := uc.artistRepo.Get(ctx, sc.ArtistID)
		if err != nil {
			return nil, fmt.Errorf("get artist %q for concert candidate %q: %w", sc.ArtistID, sc.ID, err)
		}
		reviews = append(reviews, &ConcertCandidateReview{
			ConcertCandidate: sc,
			Performer:        artist,
		})
	}

	return reviews, nil
}

// dropSkippedTimes returns the candidate without a start or open time that
// does not exist on its date at the Venue it is approved at, because the
// clocks skip it there: such a discovered time is unknown. The zone the
// candidate was discovered with may be missing or another one, so this is
// checked once the Venue is decided.
func (uc *concertCandidateUseCase) dropSkippedTimes(ctx context.Context, sc *entity.ConcertCandidate, venueID string) (*entity.ConcertCandidate, error) {
	if sc.StartTime == nil && sc.OpenTime == nil {
		return sc, nil
	}
	venue, err := uc.venueRepo.Get(ctx, venueID)
	if err != nil {
		return nil, fmt.Errorf("get venue %s: %w", venueID, err)
	}
	loc := venue.Location()
	if loc == nil {
		return sc, nil
	}
	kept := *sc
	for _, t := range []**entity.TimeOfDay{&kept.StartTime, &kept.OpenTime} {
		if *t == nil {
			continue
		}
		if _, err := entity.LocalInstant(kept.LocalDate, **t, loc); err != nil {
			uc.logger.Warn(ctx, "approve: a time does not exist at the venue, publishing it as unknown",
				slog.String("concert_candidate_id", kept.ID), slog.String("time", (*t).String()),
				slog.String("time_zone", loc.String()))
			*t = nil
		}
	}
	return &kept, nil
}

// lockCandidate locks the candidate and runs fn with it, read under the lock.
// It reports false, without running fn, when the candidate is gone: it was
// already approved or rejected.
func (uc *concertCandidateUseCase) lockCandidate(ctx context.Context, id string, fn func(ctx context.Context, current *entity.ConcertCandidate) error) (bool, error) {
	found := false
	err := uc.transactor.LockConcertCandidate(ctx, id, func(ctx context.Context) error {
		current, err := uc.concertCandidateRepo.GetByID(ctx, id)
		if err != nil {
			return fmt.Errorf("get concert candidate: %w", err)
		}
		found = true
		return fn(ctx, current)
	})
	// A NotFound after found is one of fn's own and is returned.
	if !found && errors.Is(err, apperr.ErrNotFound) {
		return false, nil
	}
	return found, err
}

// Approve promotes a pending concert candidate to a published event, reconciling a
// duplicate existing event per the resolution when one is detected. The Venue
// is decided and stored first, because a new one asks the map catalog; what
// follows runs under the candidate's lock.
func (uc *concertCandidateUseCase) Approve(ctx context.Context, concertCandidateID string, resolution ApproveResolution, area, timeZone *string, reviewerID string) (*ApproveResult, error) {
	sc, err := uc.concertCandidateRepo.GetByID(ctx, concertCandidateID)
	if err != nil {
		if errors.Is(err, apperr.ErrNotFound) {
			// Idempotent: concert candidate already gone (already approved or rejected).
			// This also covers the second phase of a two-call reconcile where the
			// first call already cleared the row.
			uc.logger.Info(ctx, "approve: concert candidate already gone — treating as success",
				slog.String("concert_candidate_id", concertCandidateID),
			)
			return &ApproveResult{}, nil
		}
		return nil, fmt.Errorf("get concert candidate: %w", err)
	}

	spec, err := uc.decideVenue(ctx, sc, area, timeZone)
	if err != nil {
		return nil, err
	}
	named, err := venueByListedName(ctx, uc.venueRepo, spec.listedName, spec.adminArea)
	if err != nil {
		return nil, fmt.Errorf("find the venue of concert candidate %q: %w", concertCandidateID, err)
	}
	venueID, _, err := findOrCreateVenue(ctx, spec, named, uc.venueRepo, uc.logger)
	if err != nil {
		return nil, fmt.Errorf("resolve or create venue for concert candidate %q: %w", concertCandidateID, err)
	}

	// report logs the decision, once it is committed.
	var (
		result *ApproveResult
		report func()
	)
	found, err := uc.lockCandidate(ctx, concertCandidateID, func(ctx context.Context, current *entity.ConcertCandidate) error {
		// Discovery may have refreshed the candidate since it was read. The
		// details read then are the ones approved, so they are published, and
		// the refreshed candidate stays for another decision.
		refreshed := !reflect.DeepEqual(sc, current)
		var err error
		result, report, err = uc.approveAt(ctx, sc, venueID, refreshed, resolution, reviewerID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if !found {
		uc.logger.Info(ctx, "approve: concert candidate decided meanwhile — treating as success",
			slog.String("concert_candidate_id", concertCandidateID))
		return &ApproveResult{}, nil
	}
	report()
	return result, nil
}

// approveAt approves the candidate at the Venue, under the candidate's lock.
// keep leaves the candidate in place. The returned func logs the outcome; the
// caller calls it once the transaction is committed.
func (uc *concertCandidateUseCase) approveAt(ctx context.Context, sc *entity.ConcertCandidate, venueID string, keep bool, resolution ApproveResolution, reviewerID string) (*ApproveResult, func(), error) {
	sc, err := uc.dropSkippedTimes(ctx, sc, venueID)
	if err != nil {
		return nil, nil, err
	}

	venueEvents, err := uc.concertRepo.FindEventsByVenueAndDate(ctx, []string{venueID}, []time.Time{sc.LocalDate})
	if err != nil {
		return nil, nil, fmt.Errorf("find events at the venue of concert candidate %q: %w", sc.ID, err)
	}
	artistEvents, err := uc.concertRepo.FindEventsByArtistAndDate(ctx, sc.ArtistID, []time.Time{sc.LocalDate})
	if err != nil {
		return nil, nil, fmt.Errorf("find events of the artist of concert candidate %q: %w", sc.ID, err)
	}

	// Decided on every call, so a two-phase reconcile re-validates. Nothing
	// changes before a conflict is returned.
	fill, existing := detectCollision(sc, venueID, venueEvents, artistEvents)
	if existing == nil {
		return uc.publishCandidate(ctx, sc, venueID, keep, fill)
	}
	return uc.reconcileDuplicate(ctx, sc, existing, venueID, keep, resolution, reviewerID)
}

// detectCollision returns the event the candidate at the Venue collides with,
// or none; the candidate collides with every Event at the Venue and date and
// every Event of its Artist on the date, because only the admin can tell a
// second concert of the day from the same concert listed differently. The one
// exception is returned as fill: the Artist's own event at the Venue without a
// start time and publish state, when it is the only one and the candidate
// brings a start time.
func detectCollision(sc *entity.ConcertCandidate, venueID string, venueEvents, artistEvents []*entity.Concert) (fill, existing *entity.Concert) {
	seen := make(map[string]bool, len(venueEvents)+len(artistEvents))
	var all []*entity.Concert
	for _, e := range append(slices.Clone(venueEvents), artistEvents...) {
		if !seen[e.ID] {
			seen[e.ID] = true
			all = append(all, e)
		}
	}
	if len(all) == 0 {
		return nil, nil
	}
	if e := all[0]; len(all) == 1 && sc.StartTime != nil && e.VenueID == venueID && e.HasPerformer(sc.ArtistID) && e.StartTime == nil && e.PublishState == nil {
		return e, nil
	}
	atVenue := func(match func(*entity.Concert) bool) *entity.Concert {
		return firstOf(all, func(e *entity.Concert) bool { return e.VenueID == venueID && match(e) })
	}
	for _, match := range []func(*entity.Concert) bool{
		func(e *entity.Concert) bool { return e.HasStartTime(sc.StartTime) },
		func(e *entity.Concert) bool { return e.StartTime == nil || sc.StartTime == nil },
		func(*entity.Concert) bool { return true },
	} {
		if e := atVenue(match); e != nil {
			return nil, e
		}
	}
	return nil, all[0]
}

// secondEventPossible reports whether the identity rule leaves room for the
// candidate at the Venue beside existing.
func secondEventPossible(sc *entity.ConcertCandidate, venueID string, existing *entity.Concert) bool {
	return existing.VenueID != venueID ||
		(sc.StartTime != nil && existing.StartTime != nil && !existing.HasStartTime(sc.StartTime))
}

// publishCandidate stores a candidate that collides with nothing, or that the
// admin publishes as another show: it fills fill when there is one, or adds
// the candidate as a Concert under its Series (Concert.Create, which announces
// it), never creating a Series. It then removes the candidate.
func (uc *concertCandidateUseCase) publishCandidate(ctx context.Context, sc *entity.ConcertCandidate, venueID string, keep bool, fill *entity.Concert) (*ApproveResult, func(), error) {
	var insertedIDs []string
	if fill != nil {
		if err := uc.concertRepo.FillEventStartTimes(ctx, []string{fill.ID}, []*entity.TimeOfDay{sc.StartTime}, []*entity.TimeOfDay{sc.OpenTime}); err != nil {
			return nil, nil, fmt.Errorf("fill event start times for concert candidate %q: %w", sc.ID, err)
		}
	} else {
		ids, err := uc.concertRepo.Create(ctx, candidateToEvent(sc).ToConcertUnderSeries(sc.ArtistID, sc.SeriesID, entity.NewID(), venueID))
		if err != nil {
			return nil, nil, fmt.Errorf("create concert for concert candidate %q: %w", sc.ID, err)
		}
		insertedIDs = ids
	}

	if err := uc.removeDecided(ctx, sc, keep); err != nil {
		return nil, nil, err
	}
	// A series a fill-only approval leaves empty is removed by
	// RemoveEmptyDiscoveredSeries a day later.
	return &ApproveResult{}, func() {
		uc.logger.Info(ctx, "concert candidate approved and published", analyticslog.Attrs(analyticslog.TopicCatalogReview,
			slog.String("artist_id", sc.ArtistID),
			slog.String("series_id", sc.SeriesID),
			slog.String("concert_candidate_id", sc.ID),
			slog.Int("inserted", len(insertedIDs)),
		)...)
	}, nil
}

// removeDecided deletes the approved candidate, unless keep says that discovery
// refreshed it meanwhile.
func (uc *concertCandidateUseCase) removeDecided(ctx context.Context, sc *entity.ConcertCandidate, keep bool) error {
	if keep {
		uc.logger.Info(ctx, "approve: discovery refreshed the concert candidate meanwhile; it stays for review",
			slog.String("concert_candidate_id", sc.ID))
		return nil
	}
	if err := uc.concertCandidateRepo.Delete(ctx, sc.ID); err != nil {
		return fmt.Errorf("delete concert candidate after approval: %w", err)
	}
	return nil
}

// decideVenue decides, before any change, the first-level Area and time zone
// of the candidate's Venue (see Approve) and returns what the Venue is found
// by or created with.
func (uc *concertCandidateUseCase) decideVenue(ctx context.Context, sc *entity.ConcertCandidate, area, timeZone *string) (venueSpec, error) {
	text := sc.AdminArea
	if area != nil {
		text = area
	}
	if text == nil {
		return venueSpec{}, apperr.New(codes.InvalidArgument, "the concert candidate has no admin area; give one",
			slog.String("concert_candidate_id", sc.ID))
	}
	resolved, err := uc.areas.Resolve(ctx, *text, nil)
	if errors.Is(err, apperr.ErrNotFound) || errors.Is(err, apperr.ErrInvalidArgument) {
		return venueSpec{}, apperr.New(codes.InvalidArgument, "the admin area is no first-level Area",
			slog.String("concert_candidate_id", sc.ID), slog.String("admin_area", *text))
	}
	if err != nil {
		return venueSpec{}, fmt.Errorf("resolve the admin area: %w", err)
	}
	country, err := uc.areas.ListByCountry(ctx, resolved.CountryCode)
	if err != nil {
		return venueSpec{}, fmt.Errorf("list the time zones of %s: %w", resolved.CountryCode, err)
	}
	zones := make([]string, 0, len(country.TimeZones))
	for _, z := range country.TimeZones {
		zones = append(zones, z.Name)
	}

	zone := decideZone(timeZone, resolved, sc.TimeZone, zones)
	if zone == nil {
		return venueSpec{}, apperr.New(codes.InvalidArgument, "the venue's time zone is unknown; give one",
			slog.String("concert_candidate_id", sc.ID), slog.String("admin_area", resolved.Code))
	}
	venue := &entity.Venue{AdminArea: &resolved.Code, TimeZone: zone}
	if err := venue.CheckArea(resolved, zones); err != nil {
		return venueSpec{}, err
	}

	spec := venueSpec{listedName: sc.ListedVenueName, adminArea: resolved.Code, timeZone: *zone, placeID: sc.ResolvedPlaceID}
	if sc.ResolvedPlaceID != nil {
		spec.coordinates = uc.placeCoordinates(*sc.ResolvedPlaceID)
	}
	return spec, nil
}

// decideZone is the admin's zone when given, else the Area's own, else the
// candidate's when it is one of the country's zones; nil when none applies.
func decideZone(given *string, area *entity.Area, discovered *string, zones []string) *string {
	switch {
	case given != nil:
		return given
	case area.TimeZone != nil:
		return area.TimeZone
	case discovered != nil && slices.Contains(zones, *discovered):
		return discovered
	}
	return nil
}

// placeCoordinates reads a place's coordinates from the map catalog; a place
// the catalog no longer has gives none.
func (uc *concertCandidateUseCase) placeCoordinates(placeID string) func(context.Context) (*entity.PlaceCoordinates, error) {
	return func(ctx context.Context) (*entity.PlaceCoordinates, error) {
		c, err := uc.places.GetPlaceCoordinates(ctx, placeID)
		if errors.Is(err, apperr.ErrNotFound) {
			return nil, nil
		}
		return c, err
	}
}

// reconcileDuplicate applies the reviewer's resolution to a candidate at the
// Venue that collides with existing.
func (uc *concertCandidateUseCase) reconcileDuplicate(ctx context.Context, sc *entity.ConcertCandidate, existing *entity.Concert, venueID string, keep bool, resolution ApproveResolution, reviewerID string) (*ApproveResult, func(), error) {
	switch resolution {
	case ApproveResolutionPublishSeparately:
		if !secondEventPossible(sc, venueID, existing) {
			return nil, nil, apperr.New(codes.FailedPrecondition, "no second event fits beside the existing one: same start time, or one without",
				slog.String("concert_candidate_id", sc.ID), slog.String("existing_event_id", existing.ID))
		}
		return uc.publishCandidate(ctx, sc, venueID, keep, nil)
	case ApproveResolutionKeepExisting, ApproveResolutionAdoptCandidate:
		apply := uc.keepExisting
		if resolution == ApproveResolutionAdoptCandidate {
			apply = uc.adoptCandidate
		}
		// Fans see nothing of an event only its Organizer knows, so either
		// choice stores the candidate in it.
		if !existing.IsInCatalog() {
			apply = uc.storeInPrepared
			if resolution == ApproveResolutionAdoptCandidate && existing.VenueID != venueID {
				return nil, nil, apperr.New(codes.FailedPrecondition, "the venue of an event being prepared cannot change",
					slog.String("concert_candidate_id", sc.ID), slog.String("existing_event_id", existing.ID))
			}
		}
		if err := apply(ctx, sc, existing, venueID, reviewerID); err != nil {
			return nil, nil, err
		}
	default:
		// Unspecified: surface the conflict for reviewer choice; do not mutate.
		conflict, err := uc.buildDuplicateConflict(ctx, sc, &existing.Event)
		if err != nil {
			return nil, nil, err
		}
		conflict.SeparateShowPossible = secondEventPossible(sc, venueID, existing)
		return &ApproveResult{Conflict: conflict}, func() {
			uc.logger.Info(ctx, "approve: duplicate event detected — returning conflict for reviewer choice",
				slog.String("concert_candidate_id", sc.ID),
				slog.String("existing_event_id", existing.ID),
			)
		}, nil
	}

	if err := uc.removeDecided(ctx, sc, keep); err != nil {
		return nil, nil, err
	}
	return &ApproveResult{}, func() {
		uc.logger.Info(ctx, "duplicate reconciled", analyticslog.Attrs(analyticslog.TopicCatalogReview,
			slog.String("concert_candidate_id", sc.ID),
			slog.String("existing_event_id", existing.ID),
			slog.Int("resolution", int(resolution)),
		)...)
	}, nil
}

// storeInPrepared stores the candidate in an event only its Organizer knows,
// at the event's Venue, which brings it into the catalog. Its EventDraft stays.
func (uc *concertCandidateUseCase) storeInPrepared(ctx context.Context, sc *entity.ConcertCandidate, existing *entity.Concert, _, _ string) error {
	c := candidateToEvent(sc).ToConcertUnderSeries(sc.ArtistID, sc.SeriesID, entity.NewID(), existing.VenueID)
	c.NamedEventID = existing.ID
	if _, err := uc.concertRepo.Create(ctx, c); err != nil {
		return fmt.Errorf("store the candidate in event %s: %w", existing.ID, err)
	}
	return nil
}

// keepExisting logs the candidate as rejected, keeps its listed venue name on
// the event and makes its Artist a performer there.
func (uc *concertCandidateUseCase) keepExisting(ctx context.Context, sc *entity.ConcertCandidate, existing *entity.Concert, _, reviewerID string) error {
	reason := fmt.Sprintf("duplicate of existing event %s", existing.ID)
	if err := uc.appendRejectionLog(ctx, sc, reason, reviewerID); err != nil {
		return fmt.Errorf("keep-existing: append rejection log: %w", err)
	}
	if err := uc.concertRepo.AddOtherListedVenueName(ctx, existing.ID, sc.ListedVenueName); err != nil {
		return fmt.Errorf("keep-existing: add other listed venue name: %w", err)
	}
	return uc.joinAsPerformer(ctx, sc, existing)
}

// adoptCandidate gives the event the candidate's Venue, listed venue name and
// known times, and records a listing with a replaced start time as rejected,
// so that a source that still shows it stages nothing.
func (uc *concertCandidateUseCase) adoptCandidate(ctx context.Context, sc *entity.ConcertCandidate, existing *entity.Concert, venueID, reviewerID string) error {
	if existing.PublishState != nil {
		return apperr.New(codes.FailedPrecondition, "an Organizer's event keeps its listed venue name and times; keep it or reject the candidate",
			slog.String("concert_candidate_id", sc.ID), slog.String("existing_event_id", existing.ID))
	}
	if err := uc.concertRepo.SetEventVenueAndTimes(ctx, existing.ID, venueID, sc.StartTime, sc.OpenTime); err != nil {
		return fmt.Errorf("adopt-candidate: set venue and times: %w", err)
	}
	if err := uc.concertRepo.UpdateEventListedVenueName(ctx, existing.ID, sc.ListedVenueName); err != nil {
		return fmt.Errorf("adopt-candidate: update listed venue name: %w", err)
	}
	// Only a start time fans saw was listed to them; one only the EventDraft
	// knows was not.
	replaced := sc.StartTime != nil && existing.OwnStartTime != nil && !entity.SameTimeOfDay(existing.OwnStartTime, sc.StartTime)
	if replaced {
		if err := uc.recordReplacedListing(ctx, sc, existing, reviewerID); err != nil {
			return fmt.Errorf("adopt-candidate: record the replaced listing: %w", err)
		}
	}
	moved := *existing
	moved.VenueID = venueID
	return uc.joinAsPerformer(ctx, sc, &moved)
}

// recordReplacedListing appends the event's former listing to the
// RejectedConcert for each Artist performing at it.
func (uc *concertCandidateUseCase) recordReplacedListing(ctx context.Context, sc *entity.ConcertCandidate, existing *entity.Concert, reviewerID string) error {
	series, err := uc.seriesRepo.Get(ctx, existing.SeriesID)
	if err != nil {
		return fmt.Errorf("get series of event %s: %w", existing.ID, err)
	}
	listed := *sc
	listed.Title, listed.StartTime, listed.OpenTime = series.Title, existing.OwnStartTime, existing.OpenTime
	if existing.ListedVenueName != nil {
		listed.ListedVenueName = *existing.ListedVenueName
	}
	for _, artistID := range existing.ArtistIDs() {
		listed.ArtistID = artistID
		if err := uc.appendRejectionLog(ctx, &listed, fmt.Sprintf("corrected listing %s", existing.ID), reviewerID); err != nil {
			return err
		}
	}
	return nil
}

// joinAsPerformer makes the candidate's Artist a performer of existing when
// the Artist does not perform there and it has no publish state. The Concert
// carries no times, so that they stay as the resolution leaves them.
func (uc *concertCandidateUseCase) joinAsPerformer(ctx context.Context, sc *entity.ConcertCandidate, existing *entity.Concert) error {
	if existing.HasPerformer(sc.ArtistID) || existing.PublishState != nil {
		return nil
	}
	c := candidateToEvent(sc).ToConcertUnderSeries(sc.ArtistID, existing.SeriesID, entity.NewID(), existing.VenueID)
	c.NamedEventID = existing.ID
	c.StartTime, c.OpenTime = nil, nil
	if _, err := uc.concertRepo.Create(ctx, c); err != nil {
		return fmt.Errorf("add the artist to event %s: %w", existing.ID, err)
	}
	return nil
}

// buildDuplicateConflict assembles the conflict DTO: the existing event's display
// fields (its title resolved from the shared series) plus the candidate preview and
// its performer.
func (uc *concertCandidateUseCase) buildDuplicateConflict(ctx context.Context, sc *entity.ConcertCandidate, existing *entity.Event) (*DuplicateConflict, error) {
	series, err := uc.seriesRepo.Get(ctx, existing.SeriesID)
	if err != nil {
		return nil, fmt.Errorf("get series for duplicate conflict: %w", err)
	}
	performer, err := uc.artistRepo.Get(ctx, sc.ArtistID)
	if err != nil {
		return nil, fmt.Errorf("get performer for duplicate conflict: %w", err)
	}

	listedName := ""
	if existing.ListedVenueName != nil {
		listedName = *existing.ListedVenueName
	}

	return &DuplicateConflict{
		Existing: &ExistingEventDisplay{
			EventID:         existing.ID,
			Title:           series.Title,
			ListedVenueName: listedName,
			LocalDate:       existing.LocalDate,
			StartTime:       existing.StartTime,
			OpenTime:        existing.OpenTime,
		},
		ConcertCandidate:          sc,
		ConcertCandidatePerformer: performer,
	}, nil
}

// Reject records the concert candidate in the rejection log and deletes the
// concert candidate.
func (uc *concertCandidateUseCase) Reject(ctx context.Context, concertCandidateID string, reason string, reviewedBy string) error {
	var sc *entity.ConcertCandidate
	found, err := uc.lockCandidate(ctx, concertCandidateID, func(ctx context.Context, current *entity.ConcertCandidate) error {
		sc = current
		if err := uc.appendRejectionLog(ctx, current, reason, reviewedBy); err != nil {
			return err
		}
		if err := uc.concertCandidateRepo.Delete(ctx, concertCandidateID); err != nil {
			return fmt.Errorf("delete concert candidate after rejection: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !found {
		// Idempotent: concert candidate already gone.
		uc.logger.Info(ctx, "reject: concert candidate already gone — treating as success",
			slog.String("concert_candidate_id", concertCandidateID),
		)
		return nil
	}

	// A series this rejection leaves empty is removed by
	// RemoveEmptyDiscoveredSeries a day later.

	uc.logger.Info(ctx, "concert candidate rejected and logged", analyticslog.Attrs(analyticslog.TopicCatalogReview,
		slog.String("artist_id", sc.ArtistID),
		slog.String("concert_candidate_id", concertCandidateID),
		slog.String("reason", reason),
	)...)

	return nil
}

// appendRejectionLog captures a concert candidate in the rejection log with the
// given reason and reviewer identity. The artist name is snapshotted at write
// time for readability even if the artist is later deleted. Shared by Reject and
// the approval keep-existing reconciliation.
func (uc *concertCandidateUseCase) appendRejectionLog(ctx context.Context, sc *entity.ConcertCandidate, reason, reviewedBy string) error {
	artist, err := uc.artistRepo.Get(ctx, sc.ArtistID)
	if err != nil {
		return fmt.Errorf("get artist for rejection log: %w", err)
	}

	logID := entity.NewID()

	var rbPtr *string
	if reviewedBy != "" {
		rb := reviewedBy
		rbPtr = &rb
	}

	logEntry := &entity.RejectedConcert{
		ID:              logID,
		ArtistID:        sc.ArtistID,
		ArtistName:      artist.Name,
		Title:           sc.Title,
		LocalDate:       sc.LocalDate,
		StartTime:       sc.StartTime,
		OpenTime:        sc.OpenTime,
		ListedVenueName: sc.ListedVenueName,
		AdminArea:       sc.AdminArea,
		SourceURL:       sc.SourceURL,
		ResolvedPlaceID: sc.ResolvedPlaceID,
		TimeZone:        sc.TimeZone,
		Reason:          reason,
		ReviewedBy:      rbPtr,
	}

	if err := uc.rejectedConcertRepo.Append(ctx, logEntry); err != nil {
		return fmt.Errorf("append rejection log: %w", err)
	}
	return nil
}

// venueSpec is what a Venue is found by, or created with when none is
// found: its listed venue name, its first-level Area and time zone, and the
// map place it was resolved to.
type venueSpec struct {
	listedName string
	adminArea  string
	timeZone   string
	placeID    *string
	// coordinates reads the place's coordinates; it runs only when the
	// Venue is created, and is nil for a venue without a place.
	coordinates func(ctx context.Context) (*entity.PlaceCoordinates, error)
}

// venueByListedName returns the Venue the listed venue name and admin area
// find, or nil when there is none.
func venueByListedName(ctx context.Context, venueRepo entity.VenueRepository, listedName, adminArea string) (*entity.Venue, error) {
	venue, err := venueRepo.GetByListedName(ctx, listedName, adminArea)
	if errors.Is(err, apperr.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get venue by listed name: %w", err)
	}
	return venue, nil
}

// findOrCreateVenue is an idempotent get-or-create over the venues row. named
// is the Venue the spec's listed venue name and admin area find
// ([venueByListedName]), nil when there is none. It uses, in this order: named
// when it has a place id; the Venue holding the spec's place id; named, giving
// it the place id when the spec has one; a new Venue. A created Venue is named
// by its listed venue name, never by a name read from the map catalog. A Venue
// that is found keeps its own name, area, time zone and place.
//
// gavePlace reports whether this call gave a Venue the spec's place id, by
// creating it with the id or by setting it on a Venue that had none.
func findOrCreateVenue(ctx context.Context, spec venueSpec, named *entity.Venue, venueRepo entity.VenueRepository, logger *logging.Logger) (venueID string, gavePlace bool, err error) {
	if named != nil && named.GooglePlaceID != nil {
		return named.ID, false, nil
	}
	if spec.placeID != nil {
		holder, err := venueRepo.GetByPlaceID(ctx, *spec.placeID)
		if err == nil {
			return holder.ID, false, nil
		}
		if !errors.Is(err, apperr.ErrNotFound) {
			return "", false, fmt.Errorf("get venue by place ID: %w", err)
		}
	}
	if named != nil {
		gavePlace, err = backfillPlace(ctx, named, spec.placeID, venueRepo)
		if err != nil {
			return "", false, err
		}
		return named.ID, gavePlace, nil
	}

	listed, area, zone := spec.listedName, spec.adminArea, spec.timeZone
	venue := &entity.Venue{
		ID:              entity.NewID(),
		Name:            listed,
		AdminArea:       &area,
		TimeZone:        &zone,
		GooglePlaceID:   spec.placeID,
		ListedVenueName: &listed,
	}
	if spec.coordinates != nil {
		c, err := spec.coordinates(ctx)
		if err != nil {
			return "", false, fmt.Errorf("read the place's coordinates: %w", err)
		}
		if c != nil && c.Coordinates != nil {
			fetch := c.FetchTime
			venue.Coordinates, venue.CoordinatesFetchTime = c.Coordinates, &fetch
		}
	}
	// Create returns the surviving row id: the one generated here on a real
	// insert, or an existing row's id when a concurrent create won the race.
	venueID, err = venueRepo.Create(ctx, venue)
	if err != nil {
		return "", false, fmt.Errorf("create venue: %w", err)
	}
	logger.Info(ctx, "created venue",
		slog.String("venue_id", venueID),
		slog.String("venue_name", venue.Name),
		slog.String("admin_area", area),
		slog.String("time_zone", zone),
	)
	// Create returns another id when a Venue held the place or the name
	// already.
	return venueID, spec.placeID != nil && venueID == venue.ID, nil
}

// backfillPlace gives the found Venue the place id when it has none, and
// reports whether it did.
func backfillPlace(ctx context.Context, venue *entity.Venue, placeID *string, venueRepo entity.VenueRepository) (bool, error) {
	if placeID == nil || venue.GooglePlaceID != nil {
		return false, nil
	}
	if err := venueRepo.BackfillPlaceID(ctx, venue.ID, *placeID); err != nil {
		return false, fmt.Errorf("backfill venue place ID: %w", err)
	}
	return true, nil
}

// candidateToEvent converts a ConcertCandidate into a DiscoveredEvent so an
// approved concert candidate is turned into a Concert the way discovery turns
// a found event into one. The series identity is NOT reconstructed here — it
// is carried separately via ConcertCandidate.SeriesID.
func candidateToEvent(sc *entity.ConcertCandidate) *entity.DiscoveredEvent {
	ev := &entity.DiscoveredEvent{
		ListedVenueName: sc.ListedVenueName,
		LocalDate:       sc.LocalDate,
	}
	ev.StartTime = sc.StartTime
	ev.OpenTime = sc.OpenTime
	if sc.AdminArea != nil {
		ev.AdminArea = sc.AdminArea
	}
	return ev
}
