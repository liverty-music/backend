package entity

import (
	"context"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// SeriesType classifies the shape of an event series.
//
// Values mirror the proto enum [SeriesTypeProto] and the PostgreSQL
// [series_type] enum. Adding a new value is backwards-compatible at the
// proto level; consumers MUST handle unknown values defensively.
//
// [SeriesTypeProto]: https://github.com/liverty-music/specification/blob/main/proto/liverty_music/entity/v1/series.proto
type SeriesType string

const (
	// SeriesTypeTour groups events at multiple venues by the same set of
	// performers under a single branded engagement (e.g. "Eras Tour 2026").
	SeriesTypeTour SeriesType = "TOUR"
	// SeriesTypeSingle groups events at a single venue spanning one or more
	// consecutive days (e.g. a single concert or a "3 Days" residency).
	SeriesTypeSingle SeriesType = "SINGLE"
	// SeriesTypeFestival groups events featuring multiple performers
	// (e.g. "FUJI ROCK FESTIVAL 2026").
	SeriesTypeFestival SeriesType = "FESTIVAL"
)

// SeriesVisibility controls who can reach a first-party (organizer-authored)
// series. It is meaningful only for series that carry an OrganizerID;
// discovered series leave it zero/empty.
type SeriesVisibility string

const (
	// SeriesVisibilityPublic means the series appears in normal discovery
	// surfaces and follower feeds once published.
	SeriesVisibilityPublic SeriesVisibility = "PUBLIC"
	// SeriesVisibilityUnlisted means the series is accessible only via a
	// signed tokenized share URL; it never appears in discovery or follower
	// surfaces.
	SeriesVisibilityUnlisted SeriesVisibility = "UNLISTED"
)

// PublishState is the publish lifecycle of an [Event] of a first-party series.
// An Event of a discovered series has none (nil). A first-party [Series]
// carries a state derived from its Events (see [DerivePublishState]).
type PublishState string

const (
	// PublishStateDraft means the event is being authored. It holds no slot of
	// the catalog, is not a [Concert], and is visible only in the organizer
	// console. A new event of a first-party series starts here.
	PublishStateDraft PublishState = "DRAFT"
	// PublishStatePublished means the event is live; it is publicly visible
	// when its series is PUBLIC.
	PublishStatePublished PublishState = "PUBLISHED"
	// PublishStateCancelled means the published event was cancelled. It is
	// terminal: the event keeps its slot and its concert page but is dropped
	// from fan lists.
	PublishStateCancelled PublishState = "CANCELLED"
)

// SeriesImage represents a single image object uploaded by an organizer. The ID is
// a UUIDv7 that serves as both the creation timestamp source and the
// cache-busting object-key token. No URL is stored; the served URL is derived
// at read time from the exposure and the series image id.
type SeriesImage struct {
	// ID is the unique series image identifier (UUIDv7, application-generated). It is
	// the object-key basename and the cache-busting version token.
	ID string
	// OrganizerID is the owning organizer. Used as the stable per-Organizer segment
	// of the object key.
	OrganizerID string
	// Attributes holds kind-specific metadata (e.g. content_type for IMAGE).
	Attributes map[string]string
}

// ContentType returns the content_type attribute of the image, or empty
// string when the attribute is absent.
func (m *SeriesImage) ContentType() string {
	if m.Attributes == nil {
		return ""
	}
	return m.Attributes["content_type"]
}

// Series is the parent aggregation above [Event]. It owns metadata that is
// shared across every event in the same engagement, ensuring fields like
// title and source URL are stored exactly once per series rather than
// duplicated on every member event.
//
// See [SeriesProto] for the wire representation.
//
// [SeriesProto]: https://github.com/liverty-music/specification/blob/main/proto/liverty_music/entity/v1/series.proto
type Series struct {
	// ID is the unique series identifier (UUIDv7).
	ID string
	// Title is the title shared across all member events (e.g. tour or
	// festival name).
	Title string
	// Type is the classification of this series.
	Type SeriesType
	// SourceURL is the optional series-level official URL (tour page,
	// festival page). Empty when no canonical landing page is known.
	SourceURL string

	// The following fields are set only for first-party (organizer-authored)
	// series. Discovered series (OrganizerID == nil) leave them all nil.

	// Description is the optional free-form body text authored by the organizer.
	Description *string
	// CoverImage is the current cover image object for the series (the image
	// shown as the series' cover). Nil when no image has been uploaded. The
	// served URL is derived at read time from the exposure and the series image id —
	// it is NOT stored on the series row.
	CoverImage *SeriesImage
	// OrganizerID is the owning organizer for a first-party series. Nil marks
	// a discovery-pipeline series.
	OrganizerID *string
	// Organizer is the owning organizer, resolved on concert reads so a fan
	// sees who sells the tickets. Set exactly when OrganizerID is set on those
	// reads; nil elsewhere.
	Organizer *Organizer
	// Visibility controls who can reach the series (PUBLIC or UNLISTED). Nil
	// for discovered series.
	Visibility *SeriesVisibility
	// PublishState is derived from the series' Events (see
	// [DerivePublishState]) and filled by the repository on read; the series
	// stores no state of its own. Nil for discovered series.
	PublishState *PublishState
	// UnlistedToken is the backend-only HMAC-derived share token for an
	// UNLISTED series. Never exposed on read DTOs. Nil unless UNLISTED.
	UnlistedToken *string
}

// IsFirstParty reports whether the series was authored by an organizer (as
// opposed to sourced from the discovery pipeline).
func (s *Series) IsFirstParty() bool {
	return s.OrganizerID != nil
}

// LeavesWithLastEvent reports whether the Series is removed together with its
// Events when a removal of Events leaves it with none: a first-party Series
// is, a Series found by discovery stays.
func (s *Series) LeavesWithLastEvent() bool {
	return s.IsFirstParty()
}

// IsSearchable reports whether a search for ticket sales covers the Series: a
// first-party Series is not searched, since it sells only through its
// Organizer's own TicketSales.
func (s *Series) IsSearchable() bool {
	return !s.IsFirstParty()
}

// ValidateDraft reports whether a draft Series can be saved with eventCount
// events: it needs a title and at least one event. It fails with
// InvalidArgument.
func (s *Series) ValidateDraft(eventCount int) error {
	if s.Title == "" {
		return apperr.New(codes.InvalidArgument, "title is required")
	}
	if eventCount == 0 {
		return apperr.New(codes.InvalidArgument, "at least one event is required")
	}
	return nil
}

// IsPublic reports whether the series' visibility is PUBLIC.
func (s *Series) IsPublic() bool {
	return s.Visibility != nil && *s.Visibility == SeriesVisibilityPublic
}

// MayHoldShareToken reports whether the series may have a share token: only
// an UNLISTED series may. A PUBLIC series and a discovered series, which has
// no visibility, never have one.
func (s *Series) MayHoldShareToken() bool {
	return s.Visibility != nil && *s.Visibility == SeriesVisibilityUnlisted
}

// CheckFirstShareToken fails with FailedPrecondition unless the series can
// take a first share token: it may hold one ([Series.MayHoldShareToken]) and
// has none yet.
func (s *Series) CheckFirstShareToken() error {
	if !s.MayHoldShareToken() {
		return apperr.New(codes.FailedPrecondition, "a share token is given only to an UNLISTED series")
	}
	if s.UnlistedToken != nil {
		return apperr.New(codes.FailedPrecondition, "the series already has a share token")
	}
	return nil
}

// DerivePublishState returns the publish state of a first-party series from
// the publish states of its Events: PUBLISHED when at least one is PUBLISHED;
// CANCELLED when none is PUBLISHED and at least one is CANCELLED; DRAFT
// otherwise, when every Event is DRAFT. It returns nil when no Event has a
// publish state, as for a discovered series, unless firstParty is set: a
// first-party series always has a state.
func DerivePublishState(firstParty bool, events []*Event) *PublishState {
	if !firstParty {
		return nil
	}
	state := PublishStateDraft
	for _, e := range events {
		switch {
		case e.HasPublishState(PublishStatePublished):
			published := PublishStatePublished
			return &published
		case e.HasPublishState(PublishStateCancelled):
			state = PublishStateCancelled
		}
	}
	return &state
}

// HasPublishedOrCancelledEvent reports whether any of the series' Events was
// ever published, that is, is PUBLISHED or CANCELLED.
func HasPublishedOrCancelledEvent(events []*Event) bool {
	for _, e := range events {
		if e.HasPublishState(PublishStatePublished) || e.HasPublishState(PublishStateCancelled) {
			return true
		}
	}
	return false
}

// CheckChange returns FailedPrecondition when next would change what publish
// fixes on the series. While every Event is DRAFT, every authored attribute
// may change. Once the series has a PUBLISHED or CANCELLED Event, its type,
// source page and visibility are fixed; title, description, cover image and
// performers stay changeable.
func (s *Series) CheckChange(next *Series, events []*Event) error {
	if !HasPublishedOrCancelledEvent(events) {
		return nil
	}
	sameVisibility := (s.Visibility == nil) == (next.Visibility == nil) &&
		(s.Visibility == nil || *s.Visibility == *next.Visibility)
	if next.Type != s.Type || next.SourceURL != s.SourceURL || !sameVisibility {
		return apperr.New(codes.FailedPrecondition, "the type, source page and visibility of a published series cannot change")
	}
	return nil
}

// HasAnyEventPage reports whether the series has a concert page: at least one
// of its Events has one (see [Event.HasEventPage]).
func (s *Series) HasAnyEventPage(events []*Event) bool {
	for _, e := range events {
		if e.HasEventPage(s) {
			return true
		}
	}
	return false
}

// IsValid reports whether t is one of the series types: TOUR, SINGLE or
// FESTIVAL. Any other text is a value the binary does not know, as a Postgres
// enum extension the binary is behind would give.
func (t SeriesType) IsValid() bool {
	switch t {
	case SeriesTypeTour, SeriesTypeSingle, SeriesTypeFestival:
		return true
	}
	return false
}

// MergeDiscovered returns the Series row that stays when a discovery stores
// incoming under the same id: a discovered Series has a content-addressed id
// (derived from what identifies it), so the same id is the same Series found
// again, and the first writer's row is kept, title and source URL included.
// The later one adds nothing (the co-headliner case: a second artist's
// discovery derives the id the first one stored). The primary key keeps it so
// in the database.
func (s *Series) MergeDiscovered(_ *Series) *Series {
	return s
}

// NewSeries creates a new Series with an auto-generated UUIDv7 ID.
func NewSeries(title string, seriesType SeriesType, sourceURL string) *Series {
	return &Series{
		ID:        NewID(),
		Title:     title,
		Type:      seriesType,
		SourceURL: sourceURL,
	}
}

// SeriesImageRepository defines the data access interface for [SeriesImage] objects and the
// series_cover_images cut-over that the workflow worker performs after writing
// variants to GCS.
type SeriesImageRepository interface {
	// Create stores a series image for the Series it is attached to,
	// idempotently (ON CONFLICT(id) DO NOTHING), and records the request to
	// process it for that Series together with it. The Series is not stored
	// on the series image.
	//
	// # Possible errors
	//
	//  - Unavailable: the processing request could not be recorded; nothing
	//    is stored.
	//  - Internal: if the insert fails.
	//
	// # Announces
	//
	// SERIES_IMAGE.uploaded, the request to process the image (ce_subject the
	// Series id), together with the insert. Nothing when the series image was
	// already stored.
	Create(ctx context.Context, seriesImage *SeriesImage, seriesID string) error

	// Get retrieves a single series image row by id.
	//
	// # Possible errors
	//
	//  - NotFound: if no series image row exists with the given id.
	Get(ctx context.Context, seriesImageID string) (*SeriesImage, error)

	// ReplaceCover atomically re-points a series' cover to newSeriesImageID and
	// returns the prior series image id (empty string when the series had no cover).
	// The cut-over is performed in a single transaction:
	//  1. upsert series_cover_images(series_id) → newSeriesImageID;
	//  2. capture the old series_image_id (if any);
	//  3. delete the old series image row.
	// After a successful return the old GCS objects can be reclaimed via
	// ImageStorer.DeletePrefix. On redelivery the operation is idempotent:
	// if series_cover_images already points to newSeriesImageID the function returns ("", nil).
	//
	// # Possible errors
	//
	//  - NotFound: if the series or the new series image does not exist.
	//  - FailedPrecondition: if the current cover is newer than
	//    newSeriesImageID (its id is greater); nothing changes.
	//  - Internal: if the transaction fails.
	ReplaceCover(ctx context.Context, seriesID, newSeriesImageID string) (oldSeriesImageID string, err error)

	// Delete removes a series image row by id. Used after GCS originals are
	// deleted to keep the DB consistent. Missing rows are silently skipped
	// (idempotent).
	//
	// # Possible errors
	//
	//  - Internal: if the delete fails for a reason other than "not found".
	Delete(ctx context.Context, seriesImageID string) error

	// ListByOrganizer returns every series image row owned by the organizer, whether or
	// not a series uses it as its cover. It returns an empty slice when the
	// organizer owns none.
	//
	// # Possible errors
	//
	//  - Internal: if the query fails.
	ListByOrganizer(ctx context.Context, organizerID string) ([]*SeriesImage, error)
}

// SeriesRepository defines the data access interface for [Series].
type SeriesRepository interface {
	// Create persists one or more Series rows. Nil elements are silently skipped.
	// Returns the IDs of the rows actually inserted.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If any series has an empty title or unknown type.
	Create(ctx context.Context, series ...*Series) ([]string, error)
	// Get retrieves a Series by ID.
	//
	// # Possible errors
	//
	//  - NotFound: If no series exists with the given ID.
	//  - InvalidArgument: If the ID is empty.
	Get(ctx context.Context, id string) (*Series, error)
	// ListByIDs retrieves multiple Series by ID. IDs not found are silently
	// omitted from the result.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If the ids slice is empty.
	ListByIDs(ctx context.Context, ids []string) ([]*Series, error)
	// DeleteOrphaned removes every discovered Series (one without an
	// Organizer) created before createdBefore that has no Event, no
	// ConcertCandidate and no TicketSale, and returns how many it removed.
	// Discovery creates a Series before its events are stored, and a
	// rejection or a Merge can leave one empty; such a Series is harmless
	// until it is removed. A Series under which a concurrent change is still
	// storing an Event, a ConcertCandidate or a TicketSale is left.
	DeleteOrphaned(ctx context.Context, createdBefore time.Time) (int64, error)
	// ListUpcomingToursByArtist returns each discovered Series (one without
	// an Organizer) of type TOUR that has at least one event performed by the
	// artist whose local date is on or after the current date at its Venue at
	// now ([CurrentDateAtVenue]), once, with its id and title, ordered by id.
	// It returns an empty list without error when there is none.
	ListUpcomingToursByArtist(ctx context.Context, artistID string, now time.Time) ([]*Series, error)

	// CreateDraft stores a new first-party series with its organizer, title,
	// type, source page, description and visibility, and its events, all
	// together or none of them. Each date is stored as an EventDraft with its
	// per-account limit (4 when none is given) and the given performers: on
	// the discovered event it names ([Event.NamedEventID]), which keeps its
	// id, or else on a new event that fans do not see and that keeps the
	// given id. In every failure nothing is
	// stored; in particular no event is added to a series that already
	// exists.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If the series is missing required fields or a
	//    per-account limit breaks the event rules.
	//  - FailedPrecondition: If a referenced organizer, venue or artist does not exist,
	//    a named event is not a discovered event without an EventDraft at the
	//    date's Venue and local date, or a date would break the identity rule.
	//  - Unavailable: If another change is writing a named event's records.
	//  - AlreadyExists: If a series with the given id already exists.
	CreateDraft(ctx context.Context, series *Series, events []*Event, performerArtistIDs []string) error

	// Update applies an organizer's edit to a first-party series in a single
	// transaction. It sets the series' title, type, source page, description
	// and visibility. For each given date: one with an empty ID is added as
	// [SeriesRepository.CreateDraft] adds it; a DRAFT one takes the given
	// venue, listed venue name, date and times, and when it names a discovered
	// event its EventDraft, TicketStocks and Scanners move there; a PUBLISHED
	// one takes the given start and open times and keeps its venue and date,
	// and a discovered event it names is first merged into it, which adds that
	// event's performers to the given ones and removes it; a CANCELLED one is
	// left unchanged. The given performers become the
	// performers of every given DRAFT and PUBLISHED date. Every DRAFT date of
	// the series that is not given is discarded ([EventDraft.Discarded]).
	//
	// # Possible errors
	//
	//  - FailedPrecondition: If the series does not exist or is not
	//    first-party, if a given id is not an event of the series, if a named
	//    event cannot be prepared, if the venue or date of a discovered event
	//    being prepared changes, or if a date would break the identity rule.
	//    Nothing changes.
	//  - Unavailable: If another change is writing a named event's records.
	Update(ctx context.Context, series *Series, events []*Event, performerArtistIDs []string) error

	// GetAuthored retrieves the full authored concert for one series: the
	// series with its cover image and derived publish state, and one Concert
	// per event whatever its publish state (ordered by date, then start time
	// with unknown start times last), each with its Venue, its publish state
	// and its own performers. [Performers] gives the artists performing at any
	// of them.
	//
	// # Possible errors
	//
	//  - NotFound: If no series with the given ID exists.
	GetAuthored(ctx context.Context, seriesID string) (*Series, []*Concert, error)

	// PublishEvents publishes the given DRAFT events of a first-party series
	// in a single transaction. Each event keeps its id, and with it its
	// TicketStocks, Scanners and TicketJourneys ([Event.PublishedFromDraft]).
	// It returns the ids of the events that were not in the catalog before.
	// The series' concert candidates are dropped.
	//
	// When a share token is given, it becomes the series' share token
	// together with the publish: both are stored or neither is. A token is
	// given only for an UNLISTED series that has none yet; nil publishes
	// without touching the share token. Whenever PublishEvents fails, the
	// series keeps the share token it had.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If no event is given.
	//  - NotFound: If the series does not exist.
	//  - FailedPrecondition: If a given event is not a DRAFT event of the
	//    series, or a share token is given for a series that is not UNLISTED
	//    or already has one. Nothing changes.
	//  - AlreadyExists: If another series holds the given share token.
	//    Nothing changes.
	//  - Unavailable: If the announcement cannot be recorded. Nothing
	//    changes.
	//
	// # Announces
	//
	// CONCERT.created once per performing Artist with the Concerts that were not
	// in the catalog before (ce_subject the Artist id), together with the
	// publish, when the series is PUBLIC. Nothing for an UNLISTED series.
	PublishEvents(ctx context.Context, seriesID string, eventIDs []string, token *string) (publishedEventIDs []string, err error)

	// CancelEvents cancels the given events of a first-party series in a
	// single transaction: a PUBLISHED event cancellable at now
	// ([Event.IsCancellableAt]) becomes CANCELLED and is kept, a DRAFT date is
	// discarded ([EventDraft.Discarded]), and a series left with no event is removed. It returns the ids
	// of the events it made CANCELLED.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If no event is given.
	//  - NotFound: If the series does not exist.
	//  - FailedPrecondition: If a given event is not an event of the series,
	//    is already CANCELLED, or is PUBLISHED and no longer cancellable at
	//    now. Nothing changes.
	//  - Unavailable: If an announcement cannot be recorded. Nothing changes.
	//
	// # Announces
	//
	// EVENT.cancelled once per event made CANCELLED, with the Event as
	// CANCELLED, together with the cancellation. Nothing for a removed DRAFT
	// event, and nothing when CancelEvents fails.
	CancelEvents(ctx context.Context, seriesID string, eventIDs []string, now time.Time) (cancelledEventIDs []string, err error)

	// ListByOrganizer retrieves all first-party series owned by the given organizer,
	// ordered by creation time descending (newest first).
	//
	// # Possible errors
	//
	//  - InvalidArgument: If the organizerID is empty.
	ListByOrganizer(ctx context.Context, organizerID string) ([]*Series, error)

	// GetByUnlistedToken retrieves a first-party series by its share token, using
	// the unique index for O(1) lookup. The comparison is done entirely in the DB
	// (constant-time via the index). Returns NotFound when no series carries the
	// given token.
	//
	// # Possible errors
	//
	//  - NotFound: If no series with the given token exists.
	GetByUnlistedToken(ctx context.Context, token string) (*Series, error)

	// SetUnlistedToken sets or rotates the unlisted_token for the given series.
	//
	// # Possible errors
	//
	//  - NotFound: If no series with the given ID exists.
	//  - AlreadyExists: If the generated token collides with another series.
	SetUnlistedToken(ctx context.Context, seriesID, token string) error

	// ReplaceCover atomically replaces a series' cover in a single
	// transaction: it inserts a new series image row (with the given organizer, kind, and
	// attributes), inserts the series_cover_images join row, and deletes any prior
	// series_cover_images + series image row. It returns the prior series image id ("" when the series
	// had no cover) so the caller can reclaim the replaced object from storage.
	//
	// # Possible errors
	//
	//  - NotFound: If no series with the given ID exists.
	ReplaceCoverImage(ctx context.Context, seriesID string, newSeriesImage *SeriesImage) (oldSeriesImageID string, err error)
}

// EventsToPublish returns the named events among events, each of which must be
// DRAFT, or every DRAFT event when none is named. It fails with
// FailedPrecondition when there is none, or a named one is not a DRAFT event
// of the concert.
func EventsToPublish(events []*Event, eventIDs []string) ([]*Event, error) {
	if len(eventIDs) == 0 {
		var drafts []*Event
		for _, e := range events {
			if e.HasPublishState(PublishStateDraft) {
				drafts = append(drafts, e)
			}
		}
		if len(drafts) == 0 {
			return nil, apperr.New(codes.FailedPrecondition, "cannot publish: the concert has no draft date")
		}
		return drafts, nil
	}
	byID := make(map[string]*Event, len(events))
	for _, e := range events {
		byID[e.ID] = e
	}
	named := make([]*Event, 0, len(eventIDs))
	for _, id := range eventIDs {
		e := byID[id]
		if e == nil || !e.HasPublishState(PublishStateDraft) {
			return nil, apperr.New(codes.FailedPrecondition, "cannot publish: a named date is not a draft of the concert")
		}
		named = append(named, e)
	}
	return named, nil
}
