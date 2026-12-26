package entity

import (
	"context"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/pkg/geo"
)

// Concert is the music kind of [Event]: one Event together with the artists
// performing at it. Its id is the Event's id, and it has no title, type or
// source page of its own; they are read from its [Series].
//
// Reads populate Series and Artists so a usecase has the whole Concert. On the
// wire (liverty_music.entity.v1.Concert) a Concert carries only the Event and
// the artist ids; the RPC mapper returns each referenced Series and Artist once
// beside the Concerts.
type Concert struct {
	Event
	// Series is the parent series that aggregates this concert with any sibling
	// events sharing the same tour, festival, or multi-day run. Populated by
	// the repository layer on read; required when building a Concert for write.
	Series *Series
	// Artists are the artists performing at this concert, in display order.
	// Always contains at least one artist; more than one covers festivals,
	// co-headliners, and support acts. Populated by the repository layer on
	// read.
	Artists []*Artist
}

// EventsOf returns the Event of each concert, in order.
func EventsOf(concerts []*Concert) []*Event {
	events := make([]*Event, len(concerts))
	for i, c := range concerts {
		events[i] = &c.Event
	}
	return events
}

// Performers returns every artist performing at any of the concerts, once
// each, in the order the concerts first name them.
func Performers(concerts []*Concert) []*Artist {
	var artists []*Artist
	seen := make(map[string]bool)
	for _, c := range concerts {
		for _, a := range c.Artists {
			if a == nil || seen[a.ID] {
				continue
			}
			seen[a.ID] = true
			artists = append(artists, a)
		}
	}
	return artists
}

// VenueName is the venue's canonical name, falling back to the listed one.
func (c *Concert) VenueName() string {
	if c.Venue != nil && c.Venue.Name != "" {
		return c.Venue.Name
	}
	if c.ListedVenueName != nil {
		return *c.ListedVenueName
	}
	return ""
}

// ArtistIDs returns the IDs of all artists performing at this concert.
// Convenient for callers that only need identifiers (e.g. mock comparisons,
// repository writes, or hype checks against followed_artists).
//
// Nil entries in Artists (which the type system permits even though the
// supported insert path rejects them) are skipped silently rather than
// triggering a nil-pointer panic, so read-side callers can safely call this
// on any Concert hydrated from external code paths or test fixtures.
func (c *Concert) ArtistIDs() []string {
	if len(c.Artists) == 0 {
		return nil
	}
	ids := make([]string, 0, len(c.Artists))
	for _, p := range c.Artists {
		if p == nil {
			continue
		}
		ids = append(ids, p.ID)
	}
	return ids
}

// DiscoveredEvent is one physical show (a single date at a single venue) within
// a discovered series. It is the leaf of the series-grouped discovery model:
// series-level metadata (title, type, source URL) lives on the parent
// [DiscoveredSeries], never on the event, so it cannot be duplicated per date.
//
// JSON tags support serialization as the create-from-discovered workflow input.
type DiscoveredEvent struct {
	// ListedVenueName is the raw venue name as listed in the source data.
	ListedVenueName string `json:"listed_venue_name"`
	// AdminArea is the code of the first-level Area of the venue, as the
	// search resolved it. Nil when it could not be determined with confidence.
	AdminArea *string `json:"admin_area,omitempty"`
	// TimeZone is the venue's IANA time zone: the Area's when the whole Area
	// has one, else the zone the source implies when it is one of the
	// country's. Nil when neither is known, and always nil without an admin
	// area.
	TimeZone *string `json:"time_zone,omitempty"`
	// LocalDate represents the calendar date of the event.
	// See entity.Concert.LocalDate for detailed specifications.
	LocalDate time.Time `json:"local_date"`
	// StartTime is the wall-clock time the event starts at its venue, as the
	// source states it (optional), read in TimeZone. Nil means unknown.
	StartTime *TimeOfDay `json:"start_time,omitempty"`
	// OpenTime is the wall-clock time the doors open (optional), read like
	// StartTime. Nil means unknown.
	OpenTime *TimeOfDay `json:"open_time,omitempty"`
}

// DiscoveredEventKey is what makes two discovered events of one search the same
// show: the same date, the same venue ([ListedVenueKey]) and the same start
// time. See [DiscoveredEvent.RepeatKey].
type DiscoveredEventKey struct {
	LocalDate string
	Venue     string
	// StartTime is the start time as HH:MM, empty when it is unknown.
	StartTime string
}

// RepeatKey returns the key under which a search drops the repeats of an
// event: its local date, its venue as [ListedVenueKey] gives it and its start
// time. The start time is part of it so that two shows on the same date at
// the same venue (a 1st and a 2nd stage) stay distinct events. Two events that
// share the date and venue and both lack a start time are one: the search
// dedups conservatively when the disambiguator is missing, which loses two
// genuinely distinct shows announced before their start times are published.
func (e *DiscoveredEvent) RepeatKey() DiscoveredEventKey {
	return DiscoveredEventKey{LocalDate: e.LocalDate.Format("2006-01-02"), Venue: ListedVenueKey(e.ListedVenueName), StartTime: TimeOfDayKey(e.StartTime)}
}

// RepeatedEvents keeps the first of discovered events that repeat one
// another: the same local date, the same listed venue ([SameListedVenue]) and
// the same start time, an unknown start time matching only another unknown
// one ([DiscoveredEvent.RepeatKey]). One RepeatedEvents is used across every
// DiscoveredSeries of one search; its zero value is ready to use.
type RepeatedEvents struct {
	seen map[DiscoveredEventKey]struct{}
}

// IsRepeat reports whether e repeats an event seen before, and otherwise
// records it as seen. Events are given in the order the source lists them.
func (r *RepeatedEvents) IsRepeat(e *DiscoveredEvent) bool {
	key := e.RepeatKey()
	if _, dup := r.seen[key]; dup {
		return true
	}
	if r.seen == nil {
		r.seen = map[DiscoveredEventKey]struct{}{}
	}
	r.seen[key] = struct{}{}
	return false
}

// DiscoveredEventTimeZone chooses the time zone of a discovered event whose
// admin area resolves to area, given sourceZone, the zone its source implies:
// the Area's own time zone when it has one; else sourceZone when it is one of
// the time zones of the Area's country, which countryZones reads; else none.
// countryZones is asked only when the Area has no zone of its own and
// sourceZone is given, and its error is returned as it is. An admin area that
// resolves to no Area (a nil area) gives no zone.
func DiscoveredEventTimeZone(area *Area, sourceZone string, countryZones func() ([]*AreaTimeZone, error)) (*string, error) {
	if area == nil {
		return nil, nil
	}
	if area.TimeZone != nil {
		return area.TimeZone, nil
	}
	if sourceZone == "" {
		return nil, nil
	}
	zones, err := countryZones()
	if err != nil {
		return nil, err
	}
	for _, z := range zones {
		if z.Name == sourceZone {
			zone := z.Name
			return &zone, nil
		}
	}
	return nil, nil
}

// HasPassedAt reports whether the event's local date is before the current
// date at its Venue at t ([CurrentDateAtVenue]): the whole event day still
// counts as upcoming, and at 23:30 UTC the Venue is already on the next day.
func (e *DiscoveredEvent) HasPassedAt(t time.Time) bool {
	venue := &Venue{TimeZone: e.TimeZone}
	return e.LocalDate.Before(CurrentDateAtVenue(t, venue))
}

// ClassifyType sets the series' type from its venues, following the SeriesType
// definitions: TOUR when its events are at two or more venues (compared by
// [ListedVenueKey], ignoring venues not yet announced), SINGLE otherwise, a
// one-off show or several days at one venue.
func (s *DiscoveredSeries) ClassifyType() {
	venues := make(map[string]struct{}, len(s.Events))
	for _, ev := range s.Events {
		if v := ListedVenueKey(ev.ListedVenueName); v != "" {
			venues[v] = struct{}{}
		}
	}
	s.Type = SeriesTypeSingle
	if len(venues) >= 2 {
		s.Type = SeriesTypeTour
	}
}

// ToConcertUnderSeries builds a persist-ready Concert for this event under an
// already-existing series identified by seriesID. Unlike
// [DiscoveredSeries.ToConcert] it embeds no Series shell: the series row already
// exists (created when the group's series_id was resolved), and the repository
// insert reads only SeriesID — so there is no series metadata to carry or risk
// overwriting. Used by both the discovery auto-publish path and the admin
// approval path.
func (e *DiscoveredEvent) ToConcertUnderSeries(artistID, seriesID, eventID, venueID string) *Concert {
	listedName := e.ListedVenueName
	c := &Concert{
		ID:              eventID,
		SeriesID:        seriesID,
		VenueID:         venueID,
		ListedVenueName: &listedName,
		LocalDate:       e.LocalDate,
		Artists:         []*Artist{{ID: artistID}},
	}
	c.StartTime = e.StartTime
	c.OpenTime = e.OpenTime
	return c
}

// ConcertDiscoveredData is the input of the create-from-discovered workflow.
// It carries the newly discovered concerts for one artist (post-deduplication),
// grouped by series so a tour's dates persist under one series by construction.
// A concert search starts it after the external search and dedup.
type ConcertDiscoveredData struct {
	// ArtistID is the internal UUID of the artist.
	ArtistID string `json:"artist_id"`
	// ArtistName is the display name of the artist (for notification context).
	ArtistName string `json:"artist_name"`
	// Series is the list of newly discovered, deduplicated series, each carrying
	// its member events. A <tour> block is one TOUR series with many events; a
	// standalone show is one SINGLE series with a single event.
	Series []*DiscoveredSeries `json:"series"`
}

// EventCount returns the total number of member events across all series in the
// batch. Used for logging/metrics where the flat event count is meaningful.
func (d ConcertDiscoveredData) EventCount() int {
	return SumSeriesEvents(d.Series)
}

// DiscoveredSeries groups the events of one discovered tour or standalone show
// under shared series-level metadata. Grouping is structural — every event in
// Events belongs to this one series — so per-event fragmentation is impossible
// by construction. The searcher sets Type from the venues: TOUR when the events
// are at two or more venues, SINGLE otherwise.
//
// JSON tags support serialization as the create-from-discovered workflow input.
type DiscoveredSeries struct {
	// Title is the series title (tour or show name), shared across all events.
	Title string `json:"title"`
	// Type classifies the series: TOUR for a multi-venue/multi-date run, SINGLE
	// for a standalone show.
	Type SeriesType `json:"type"`
	// SourceURL is the series-level official URL (tour/feature page or the
	// specific announcement article). Empty when no canonical landing page is
	// known. Stored once per series, never duplicated per event.
	SourceURL string `json:"source_url,omitempty"`
	// Events are the member events of this series, one per date.
	Events []*DiscoveredEvent `json:"events"`
}

// ToConcert converts one member event of a discovered series into a
// fully-populated Concert entity.
//
// The caller supplies the parent seriesID plus the event and venue IDs. The
// returned Concert embeds the Series shell — with the title, type, and source
// URL copied from the discovered series — so the caller can pass the same Series
// instance into SeriesRepository.Create alongside ConcertRepository.Create.
//
// Two usage patterns exist:
//
//   - Search path (concert_uc): pass empty strings for eventID and venueID. The
//     returned Concert is for immediate return to callers and is never persisted;
//     the embedded Series is non-canonical.
//   - Creation path (concert_creation_uc): pass UUIDs for all IDs. The returned
//     Concert is bulk-inserted into the database, and the Series row is inserted
//     in the same use-case run via SeriesRepository.
func (s *DiscoveredSeries) ToConcert(ev *DiscoveredEvent, artistID, seriesID, eventID, venueID string) *Concert {
	listedName := ev.ListedVenueName
	series := &Series{
		ID:        seriesID,
		Title:     s.Title,
		Type:      s.Type,
		SourceURL: s.SourceURL,
	}
	c := &Concert{
		ID:              eventID,
		SeriesID:        seriesID,
		VenueID:         venueID,
		ListedVenueName: &listedName,
		LocalDate:       ev.LocalDate,
		Series:          series,
		Artists:         []*Artist{{ID: artistID}},
	}
	c.StartTime = ev.StartTime
	c.OpenTime = ev.OpenTime
	return c
}

// StartKey returns the canonical dedup key for an optional event start time
// under NULLS NOT DISTINCT semantics: an unknown (nil) start is the empty
// string; a known start is its HH:MM form. Two events at one Venue on one date
// share a start time iff their StartKey values are equal — the single source of
// truth the application-layer dedup/fill paths use to match the DB's
// `(venue_id, local_event_date, local_start_time) NULLS NOT DISTINCT`
// constraint.
func StartKey(t *TimeOfDay) string {
	return TimeOfDayKey(t)
}

// NaturalKey is the physical identity of an event: its Venue, local date and
// start time, where an unknown start time keys as the empty string
// (`(venue_id, local_event_date, local_start_time) NULLS NOT DISTINCT`; see
// [StartKey]). Two events with the same key are the same show.
func (c *Concert) NaturalKey() string {
	if c.NamedEventID != "" {
		return c.NamedEventID
	}
	return c.VenueID + "|" + c.LocalDate.Format("2006-01-02") + "|" + StartKey(c.StartTime)
}

// DedupByNaturalKey returns concerts without nil entries and without the
// repeats of a natural key, keeping the first of each, and the repeats it
// dropped. One statement cannot upsert two rows of one natural key
// ("ON CONFLICT DO UPDATE command cannot affect row a second time"), which two
// scraped entries for one physical venue under different listed names reach
// once they resolve to the same Venue.
func DedupByNaturalKey(concerts []*Concert) (kept, dropped []*Concert) {
	seen := make(map[string]struct{}, len(concerts))
	for _, c := range concerts {
		if c == nil {
			continue
		}
		key := c.NaturalKey()
		if _, dup := seen[key]; dup {
			dropped = append(dropped, c)
			continue
		}
		seen[key] = struct{}{}
		kept = append(kept, c)
	}
	return kept, dropped
}

// NotifiableEventIDs returns the events a concert creation has something new
// to tell followers about: the events inserted, and the events a performer was
// newly linked to, each once, in that order. A new event is in both sets; an
// event an earlier run created and a co-headliner was newly attached to is only
// in the second; a re-delivery, where the event and every link already exist,
// is in neither.
func NotifiableEventIDs(inserted, linked []string) []string {
	out := make([]string, 0, len(inserted)+len(linked))
	seen := make(map[string]bool, len(inserted)+len(linked))
	for _, ids := range [][]string{inserted, linked} {
		for _, id := range ids {
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}

// FilterNewSeries drops events that already conflict with existing concerts (or
// duplicate another event within this same batch) from each discovered series,
// then drops any series left with no events. It is a best-effort upstream filter
// aligned with the events physical natural key
// `(venue_id, local_event_date, local_start_time)`, applied per event while preserving
// the series grouping so a tour that partially overlaps known dates still
// persists its new dates under one series.
//
// The key uses ListedVenueName rather than the resolved venue_id because
// discovered events have not yet been venue-resolved; ListedVenueName is the
// upstream identity that survives both sides of the comparison. The name
// component is compared through ListedVenueKey so Gemini's formatting drift
// across runs (full/half-width, whitespace, middle dots, letter case,
// "大阪・"/"大阪公演 ＠" location prefixes) does not defeat the match; the (date, start_time) components are unchanged.
//
// start_time disambiguates within a (date, venue), but asymmetrically so the
// downstream resolution stays correct:
//   - two KNOWN start times that differ → distinct shows (matinee/evening —
//     昼夜2公演) → both kept.
//   - an event with NO start time, when anything is already known at that
//     (date, venue) → it adds no information → dropped.
//   - an event WITH a start time, when only an unknown-start row exists at that
//     (date, venue) → kept, so the creation path can fill the announced time
//     onto the existing row instead of dropping it here.
//
// The creation path resolves event identity authoritatively (exact dedup, fill,
// or insert); this filter only avoids redundant publish/UPSERT round-trips.
//
// Returns nil if no new events remain in any series after filtering.
func FilterNewSeries(series []*DiscoveredSeries, existing []*Concert) []*DiscoveredSeries {
	known := knownSlots{}
	for _, ex := range existing {
		// Skip NULL-venue existing rows from dedup tracking — a row inserted
		// before listed_venue_name was stored has no upstream identity to dedup
		// against, and keying it as {date, ""} would silently swallow a
		// legitimate re-scrape that now carries the real venue name. Symmetric
		// with the empty-venue event skip below.
		if ex.ListedVenueName == nil {
			continue
		}
		known.mark(DateVenueKey(ex.LocalDate, *ex.ListedVenueName), StartKey(ex.StartTime))
	}

	// A known event is still handed on when the batch has a new one on its
	// date, so that whoever decides about the new event sees that the same
	// search listed both.
	newDates := map[time.Time]bool{}
	for _, series := range series {
		if series == nil {
			continue
		}
		for _, ev := range series.Events {
			if ev != nil && ev.ListedVenueName != "" && !known.known(DateVenueKey(ev.LocalDate, ev.ListedVenueName), StartKey(ev.StartTime)) {
				newDates[ev.LocalDate] = true
			}
		}
	}
	batch := knownSlots{}

	var result []*DiscoveredSeries
	for _, s := range series {
		if s == nil {
			continue
		}
		kept := keepNew(s.Events, known, batch, newDates)
		if len(kept) == 0 {
			continue
		}
		// Copy the series shell with only the surviving events so the caller's
		// input is not mutated.
		ns := *s
		ns.Events = kept
		result = append(result, &ns)
	}
	return result
}

// DropPending removes from series the events already pending review as a
// ConcertCandidate of the artist: an event with the local date and the
// venue (see [DateVenueKey]) of a pending key, whatever its start time, so
// name drift across runs does not re-stage an already-pending concert. A
// series left with no events is removed entirely. It reuses the events slices
// of series.
func DropPending(series []*DiscoveredSeries, pending []ConcertCandidateDedupKey) []*DiscoveredSeries {
	if len(pending) == 0 {
		return series
	}
	pendingSet := make(map[string]bool, len(pending))
	for _, k := range pending {
		pendingSet[DateVenueKey(k.LocalDate, k.ListedVenueName)] = true
	}
	kept := series[:0]
	for _, s := range series {
		events := s.Events[:0]
		for _, ev := range s.Events {
			if !pendingSet[DateVenueKey(ev.LocalDate, ev.ListedVenueName)] {
				events = append(events, ev)
			}
		}
		if len(events) == 0 {
			continue
		}
		s.Events = events
		kept = append(kept, s)
	}
	return kept
}

// knownSlots maps (date, venue) to the set of StartKey values already
// recorded there, with "" representing an unknown-start row. The asymmetric
// rule of [FilterNewSeries] reads off this one map: an unknown-start entry is
// redundant iff anything is recorded (len>0); a known-start entry is
// redundant only iff that exact StartKey is recorded (the "" sentinel never
// matches a known start, so an unknown-start row never absorbs a known start
// the creation path must fill).
type knownSlots map[string]map[string]bool

// mark records start at the (date, venue) key k.
func (k knownSlots) mark(key, start string) {
	if k[key] == nil {
		k[key] = make(map[string]bool)
	}
	k[key][start] = true
}

// keepNew returns the events to hand on: every one not already in the batch
// (kept) that is not known, or whose date has a new event. A kept event counts
// as known for the events after it.
func keepNew(events []*DiscoveredEvent, known, batch knownSlots, newDates map[time.Time]bool) []*DiscoveredEvent {
	var kept []*DiscoveredEvent
	for _, ev := range events {
		// Drop blank-venue (TBA) events entirely. They have no natural-key
		// identity to dedup against on the creation path (CreateFromDiscovered
		// skips them with a Warn before insert) AND no useful content for the
		// search path (ToConcert produces an empty VenueID / event ID, so the
		// client would receive malformed concert rows with empty wrappers).
		// Dropping here is the single chokepoint for both consumers.
		if ev == nil || ev.ListedVenueName == "" {
			continue
		}
		key := DateVenueKey(ev.LocalDate, ev.ListedVenueName)
		start := StartKey(ev.StartTime)
		if batch.known(key, start) || (known.known(key, start) && !newDates[ev.LocalDate]) {
			continue
		}
		batch.mark(key, start)
		kept = append(kept, ev)
	}
	return kept
}

// known reports whether an event at key with start is already known: with
// an unknown start, when anything is known there; with a known start, only
// when that exact time is (an existing unknown-start row does not absorb it,
// so the creation path can fill the announced time).
func (k knownSlots) known(key, start string) bool {
	if start == "" {
		return len(k[key]) > 0
	}
	return k[key][start]
}

// ProximityTo determines the geographic proximity of this concert's venue
// relative to the given user home area.
//
// Classification rules (evaluated in order):
//  1. AWAY — if home is nil or venue is nil.
//  2. HOME — venue admin_area matches the user's home Level1 (ISO 3166-2 code).
//  3. NEARBY — venue has Coordinates and home has Centroid, and the Haversine distance <= NearbyThresholdKm.
//  4. AWAY — everything else.
func (c *Concert) ProximityTo(home *Home) Proximity {
	if home == nil {
		return ProximityAway
	}
	venue := c.Venue
	if venue == nil {
		return ProximityAway
	}

	// HOME: admin_area match takes priority.
	if venue.AdminArea != nil && *venue.AdminArea == home.Level1 {
		return ProximityHome
	}

	// NEARBY: requires venue coordinates and home centroid.
	if venue.Coordinates == nil || home.ReferencePoint == nil {
		return ProximityAway
	}

	dist := geo.Haversine(home.ReferencePoint.Latitude, home.ReferencePoint.Longitude, venue.Coordinates.Latitude, venue.Coordinates.Longitude)
	if dist <= NearbyThresholdKm {
		return ProximityNearby
	}
	return ProximityAway
}

// EarliestConcert returns the earliest concert in the slice, ordered by local
// date ascending and tie-broken by start time ascending. A known start time
// precedes an unknown (nil) one on the same date; any remaining tie is broken by
// ID so the result is deterministic. Nil elements are skipped. Returns nil for
// an empty slice or a slice of only nil elements.
//
// This is the deep-link target for a new-concert push notification: the earliest
// concert of the recipient's hype-matched subset.
func EarliestConcert(concerts []*Concert) *Concert {
	var earliest *Concert
	for _, c := range concerts {
		if c == nil {
			continue
		}
		if earliest == nil || concertEarlier(c, earliest) {
			earliest = c
		}
	}
	return earliest
}

// concertEarlier reports whether concert a sorts before concert b under the
// [EarliestConcert] ordering: local date asc, then start time asc (known before
// unknown), then ID asc as a stable final tie-break.
func concertEarlier(a, b *Concert) bool {
	if !a.LocalDate.Equal(b.LocalDate) {
		return a.LocalDate.Before(b.LocalDate)
	}
	switch as, bs := a.StartTime, b.StartTime; {
	case as != nil && bs != nil:
		if *as != *bs {
			return as.Before(*bs)
		}
	case as != nil && bs == nil:
		return true
	case as == nil && bs != nil:
		return false
	}
	return a.ID < b.ID
}

// ProximityGroup contains concerts for a single calendar date, classified into
// three geographic proximity buckets relative to the user's home area.
type ProximityGroup struct {
	// Date is the calendar date for this group.
	Date time.Time
	// Home contains concerts at venues within the user's home admin_area.
	Home []*Concert
	// Nearby contains concerts at venues within 200km of the user's home centroid.
	Nearby []*Concert
	// Away contains concerts beyond 200km, with unknown location, or when the user has no home set.
	Away []*Concert
}

// GroupByDateAndProximity classifies concerts into home/nearby/away buckets
// and groups them by calendar date. Concerts are expected to be ordered by
// local_event_date ascending, which is preserved in the returned slice.
func GroupByDateAndProximity(concerts []*Concert, home *Home) []*ProximityGroup {
	if len(concerts) == 0 {
		return nil
	}

	groups := make(map[string]*ProximityGroup)
	var order []string // preserve date ordering

	for _, c := range concerts {
		dateKey := c.LocalDate.Format("2006-01-02")
		g, ok := groups[dateKey]
		if !ok {
			g = &ProximityGroup{Date: c.LocalDate}
			groups[dateKey] = g
			order = append(order, dateKey)
		}

		switch c.ProximityTo(home) {
		case ProximityHome:
			g.Home = append(g.Home, c)
		case ProximityNearby:
			g.Nearby = append(g.Nearby, c)
		default:
			g.Away = append(g.Away, c)
		}
	}

	result := make([]*ProximityGroup, 0, len(order))
	for _, key := range order {
		result = append(result, groups[key])
	}
	return result
}

// ConcertRepository defines the data access interface for Concerts.
type ConcertRepository interface {
	// ListByArtist returns every Concert whose performers include the artist,
	// of every date, ordered by local date ascending, each with its Venue
	// (name and admin area), Series and performers. Concerts that are not
	// visible to fans are left out: a DRAFT or CANCELLED event of a
	// first-party series, and every event of an UNLISTED one. An artist with
	// no concerts, or an unknown artist, gives an empty list.
	// [ConcertRepository.ListUpcomingByArtist] lists only the concerts from
	// the current date onward.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If the artist ID is empty.
	ListByArtist(ctx context.Context, artistID string) ([]*Concert, error)
	// ListUpcomingByArtist returns every Concert whose performers include the
	// artist and whose local date is on or after the current date at its
	// Venue at now ([CurrentDateAtVenue]), ordered by local date ascending,
	// each with its Venue (name and admin area), Series and performers.
	// Concerts that are not visible to fans are left out, as in
	// [ConcertRepository.ListByArtist]. An artist with no upcoming concerts,
	// or an unknown artist, gives an empty list.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If the artist ID is empty.
	ListUpcomingByArtist(ctx context.Context, artistID string, now time.Time) ([]*Concert, error)
	// ListByFollower returns, once each, every Concert at which an artist the
	// user follows performs and whose local date is on or after from, ordered
	// by local date ascending, each with its Venue with coordinates when
	// known. A nil from means the current date at the Venue
	// ([CurrentDateAtVenue]). Concerts that are not visible to fans are left
	// out, as in [ConcertRepository.ListByArtist].
	ListByFollower(ctx context.Context, userID string, from *time.Time) ([]*Concert, error)
	// ListByArtists returns, once each, every Concert whose performers
	// include any of the given artists, past and upcoming, in a single query,
	// ordered by local date ascending, each with its Venue with coordinates
	// when known for proximity classification. Concerts that are not visible
	// to fans are left out, as in [ConcertRepository.ListByArtist].
	ListByArtists(ctx context.Context, artistIDs []string) ([]*Concert, error)
	// ListByLocation returns the candidate Concerts dated from from to to
	// inclusive whose Venue shares the location's admin area or could lie
	// within 200 km of its point, ordered by local date ascending, each with
	// its Venue with coordinates when known. Concerts farther than 200 km can
	// be among the candidates (the caller applies the exact distance cut),
	// but none in the same admin area or within 200 km is left out. Concerts
	// that are not visible to fans are left out, as in
	// [ConcertRepository.ListByArtist].
	ListByLocation(ctx context.Context, location *GeoLocation, from, to time.Time) ([]*Concert, error)
	// Create stores the given Concerts under Series that already exist, all
	// of them with their performers or none.
	//
	// A Concert is stored in the event it names ([Event.NamedEventID]), or
	// else in the event at its Venue and local date with the same identifying
	// start time ([EventDraft.IdentifyingStartTime], two unknown start times
	// being the same); with none, Create stores a new event. An existing event
	// keeps its id and EventDraft and takes the performers. One in the catalog
	// has its start and open time filled only where they are unknown; one
	// that only its Organizer knew takes the Concert's Series, listed venue
	// name and times. Concerts in one call that share a slot are stored once.
	//
	// Nil elements in the input slice are skipped.
	//
	// It returns the ids of the events that are new, together with the ids of
	// existing events to which one of the Concerts' performers was newly
	// added, each id once. An event that already had every given performer
	// is not returned, so the result need not match the input in length or
	// order.
	//
	// # Possible errors
	//
	//  - InvalidArgument: A Concert has no id, no Venue, no Series or no
	//    performer. Nothing is stored.
	//  - FailedPrecondition: A referenced Series, Venue or Artist does not
	//    exist. Nothing is stored.
	//  - Unavailable: An announcement could not be recorded, an event with a
	//    publish state holds a slot, or a new event would break the identity
	//    rule because of an event stored since the caller looked. Nothing is
	//    stored; a caller that looks the events up again decides anew.
	//
	// # Announces
	//
	// CONCERT.created once for each Artist newly linked to events of one Series,
	// with those Concerts (ce_subject the Artist id), together with the change.
	// Nothing when no link is new.
	Create(ctx context.Context, concerts ...*Concert) ([]string, error)
	// ListByIDs returns the Concert for each given id that exists, ordered by
	// local date ascending, each with its Venue with coordinates when known,
	// Series and performers, whatever its visibility to fans. An id that
	// matches no Concert is left out without error; the id of an event that
	// is not in the catalog matches no Concert.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If the ids slice is empty.
	ListByIDs(ctx context.Context, ids []string) ([]*Concert, error)
	// FindEventsByVenueAndDate returns each event whose Venue and local date
	// equal one of the given (venue_id, local_event_date) pairs, once. The two
	// slices are zipped element-wise into pairs.
	//
	// Each is returned with its id, Series id, Venue id, listed venue name,
	// other listed venue names, local date, start and open time, publish state,
	// performing Artists (ids only) and whether it is in the catalog; Venue
	// and Series are not resolved. The start time is the identifying one,
	// marked when fans do not see it ([Event.StartTimeHidden]). An event that
	// is not in the catalog is returned with its EventDraft's start time,
	// listed venue name and performers. It returns an empty list (no error)
	// when the inputs are empty or no event matches.
	FindEventsByVenueAndDate(ctx context.Context, venueIDs []string, dates []time.Time) ([]*Concert, error)
	// FindEventsByArtistAndDate returns each event on one of the given local
	// dates whose performers, or whose EventDraft's performers, include the
	// artist, once, with the fields of
	// [ConcertRepository.FindEventsByVenueAndDate]. It returns an empty list (no error) when no artist or no date
	// is given or no event matches.
	FindEventsByArtistAndDate(ctx context.Context, artistID string, dates []time.Time) ([]*Concert, error)
	// ListEventsBySeries retrieves every event belonging to the given series,
	// ordered by local_event_date ascending and, for equal dates, by start_time
	// ascending with a NULL start_time ordered last. Used to resolve which event
	// of a series a series-level notification should deep-link to (see
	// TicketSaleAnnouncementUseCase and TicketSaleReminderUseCase).
	//
	// Only physical-identity fields are populated (ID, SeriesID, LocalDate,
	// StartTime); Venue and Artists are not hydrated. An event that is not in
	// the catalog is never returned. Returns an empty slice (no error) when
	// the series has no such event.
	ListEventsBySeries(ctx context.Context, seriesID string) ([]*Event, error)
	// FillEventStartTimes sets each given event's start and open time only
	// where it is unknown, for a later discovery that supplies a time the
	// first one lacked. The three slices are zipped element-wise; a known time
	// is never overwritten and a nil time leaves the event unchanged. An
	// unknown event id is ignored, and so is the id of an Organizer's event,
	// which keeps its times. An EventDraft is never changed. An empty request changes nothing.
	//
	// # Possible errors
	//
	//  - AlreadyExists: filling a start time would give an event the Venue,
	//    local date and start time of another event. None of the given events
	//    is changed.
	FillEventStartTimes(ctx context.Context, eventIDs []string, startTimes, openTimes []*TimeOfDay) error
	// UpdateEventListedVenueName sets the event's listed venue name to the
	// given name and keeps the name it replaces among the event's other listed
	// venue names, leaving its Venue, the Venue's place id, its Series and its
	// times unchanged. Giving the name the event already lists changes
	// nothing. An unknown event id and the id of an Organizer's event are a
	// success that changes nothing.
	UpdateEventListedVenueName(ctx context.Context, eventID string, listedVenueName string) error
	// SetEventVenueAndTimes corrects the Venue of a discovered event, and its
	// start and open time where one is given; a nil time stays as it is. The
	// event keeps its id, so everything that refers to it stays with it.
	//
	// # Possible errors
	//
	//  - NotFound: no event in the catalog has the id.
	//  - FailedPrecondition: the event is PUBLISHED or CANCELLED, the Venue
	//    changes while the event has an EventDraft, or the change would break
	//    the identity rule. Nothing changes.
	SetEventVenueAndTimes(ctx context.Context, eventID, venueID string, startTime, openTime *TimeOfDay) error
	// AddOtherListedVenueName adds the listed venue name, normalized
	// ([NormalizeVenueName]), to the event's other listed venue names, leaving
	// every other attribute unchanged. It changes nothing when the event is
	// already listed under the name ([Event.ListedUnder]).
	//
	// # Possible errors
	//
	//  - InvalidArgument: the name names no venue (it normalizes to "").
	//  - NotFound: no event in the catalog has the id.
	AddOtherListedVenueName(ctx context.Context, eventID, listedVenueName string) error
	// Merge merges the source event into the target event of the same date,
	// all together or not at all ([Event.CheckMergeInto] says which pairs):
	// the source's performers (not to a CANCELLED target), EventDraft, TicketStocks and Scanners move to
	// the target; every fan's TicketJourney moves, except that a fan who
	// already has one for the target keeps that one; the source's links to
	// TicketSales move, except that a discovered TicketSale whose Series is
	// not the target's loses its link instead; the source's listed venue
	// names are added to the target's where it is not already listed under
	// them; and the source is removed, leaving its Series in place. A target
	// that only its Organizer knew takes the source's Series, listed venue
	// names and times. A target in the catalog with a publish state keeps its
	// details; a discovered one takes a start and open time it does not know.
	// Nothing is announced.
	//
	// # Possible errors
	//
	//  - InvalidArgument: the two are the same event, or are on different
	//    local dates.
	//  - NotFound: either id is not an event.
	//  - FailedPrecondition: the source has a publish state; the source has
	//    an EventDraft and the target has one too, has a publish state or is
	//    at another Venue; or a discovered target in the catalog, the source
	//    being the last event of a Series that has a TicketSale.
	//  - Unavailable: another change is writing a Series of either event.
	//    Nothing changes.
	Merge(ctx context.Context, sourceID, targetID string) error
	// List retrieves every published concert with Series, Venue, and Artists
	// hydrated, ordered by local_event_date ascending. Unlike ListByArtist /
	// ListByFollower it applies no audience filter — it returns the whole
	// published catalog for admin review and management.
	List(ctx context.Context) ([]*Concert, error)
	// ListCatalogByArtist retrieves every published concert the artist
	// performs in, hydrated like List and with no audience filter: past and
	// upcoming, of every series whatever its visibility, CANCELLED ones
	// included, ordered by local_event_date ascending. It returns an empty
	// list when the artist performs in none or no artist has the id.
	//
	// # Possible errors
	//
	//  - InvalidArgument: no artist is given.
	//  - Internal: database query failure.
	ListCatalogByArtist(ctx context.Context, artistID string) ([]*Concert, error)
	// Delete removes a catalog event by id together with every record that
	// depends only on it: its performers, Concert and ticket journeys; its
	// TicketStocks with the Orders that leave with their Event
	// (OrderStatus.LeavesWithEvent) and those Orders' lottery entries,
	// Checkouts, resale entries and card authorizations; the Tickets of those
	// Orders and the Tickets' ResaleListings; the Reversed Settlements of those
	// Orders; the event's Scanners with their admissions and rejected scans;
	// every Organizer's TicketSale the removal leaves naming no event; and the
	// event's Series, with its SeatTypes, when it is left with no event and
	// leaves with its last event (Series.LeavesWithLastEvent). A discovered
	// Series and its discovered TicketSales stay. Everything is removed
	// together or not at all, and nothing is recorded about the event's slot,
	// so a Concert can be created there again.
	//
	// An event with an EventDraft is taken out of the catalog instead: what
	// discovery or publishing gave it goes, and its id, EventDraft,
	// TicketStocks and Scanners stay. An EventDraft without a start time takes
	// the one the event had.
	//
	// It is idempotent: an id that no longer exists, or an event that is not
	// in the catalog, is a no-op success.
	//
	// # Possible errors
	//
	//  - FailedPrecondition: the event has a Paid Order, a Settlement that is
	//    not Reversed, or a purchase in progress (a Pending Order).
	Delete(ctx context.Context, eventID string) error
}

// ConcertSearcher defines the interface for searching concerts from external sources.
type ConcertSearcher interface {
	// Search uses an external service (e.g., Gemini) to find concerts for an artist.
	// It relies on the artist's name and official site URL for grounding. It
	// does not retry a failure: Unavailable tells the caller that a later call
	// may succeed.
	//
	// # Possible errors
	//
	//  - InvalidArgument: If the artist or official site is invalid.
	//  - Unavailable: the external service is busy, rate-limiting or failing,
	//    refused authorization for the moment (401), the connection was lost,
	//    or no answer came in time.
	//  - DeadlineExceeded, Canceled: the caller's context ended.
	//  - PermissionDenied, FailedPrecondition: the service refuses the account
	//    (a spend cap, depleted credits).
	//  - InvalidArgument: the service rejects the request.
	//  - Internal: the answer holds no usable result (no candidate, a response
	//    not completed, broken or empty), or processing failed.
	Search(ctx context.Context, artist *Artist, officialSite *OfficialSite, from time.Time) ([]*DiscoveredSeries, error)
}

// NewConcertsOfArtist checks the concerts a new-concerts notification names
// for an artist and returns the ones it may be sent for. Every id must name
// one of the given concerts and the artist must perform at each; a concert
// with no performers at all is a data anomaly, which is left out and returned
// in orphanIDs instead of failing the whole notification.
//
// # Possible errors
//
//   - InvalidArgument: an id names no given concert, or the artist does not
//     perform at a concert that has performers.
func NewConcertsOfArtist(artistID string, ids []string, concerts []*Concert) (deliverable []*Concert, orphanIDs []string, err error) {
	byID := make(map[string]*Concert, len(concerts))
	for _, c := range concerts {
		byID[c.ID] = c
	}
	orphan := make(map[string]bool)
	for _, id := range ids {
		c, ok := byID[id]
		if !ok {
			return nil, nil, apperr.New(codes.InvalidArgument, "concert_id "+id+" does not exist")
		}
		if len(c.Artists) == 0 {
			if !orphan[id] {
				orphan[id] = true
				orphanIDs = append(orphanIDs, id)
			}
			continue
		}
		if !c.HasPerformer(artistID) {
			return nil, nil, apperr.New(codes.InvalidArgument, "concert_id "+id+" does not feature artist "+artistID)
		}
	}
	named := make(map[string]bool, len(ids))
	for _, id := range ids {
		named[id] = true
	}
	for _, c := range concerts {
		if named[c.ID] && !orphan[c.ID] {
			deliverable = append(deliverable, c)
		}
	}
	return deliverable, orphanIDs, nil
}

// HasPerformer reports whether the artist performs at the concert.
func (c *Concert) HasPerformer(artistID string) bool {
	for _, a := range c.Artists {
		if a != nil && a.ID == artistID {
			return true
		}
	}
	return false
}
