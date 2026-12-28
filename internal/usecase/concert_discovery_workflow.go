package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/pannpers/go-apperr/apperr"

	"github.com/liverty-music/backend/internal/entity"
)

// WorkflowCreateFromDiscovered is the registered name of
// ConcertCreationUseCase.RunCreateFromDiscovered.
const WorkflowCreateFromDiscovered = "create-from-discovered"

// ConcertDiscoveryQueue is the queue every create-from-discovered run waits
// on. Its concurrency is 1: two Artists of one concert are found by two
// searches, and their batches, decided one after the other, see what the
// earlier one stored (OpenSpec change recognize-same-discovered-concert,
// design D11).
const (
	ConcertDiscoveryQueue            = "concert-discovery"
	ConcertDiscoveryQueueConcurrency = 1
)

// discoveryQueueDeadline bounds a run on [ConcertDiscoveryQueue]. The
// workflow runtime turns the deadline into a DBOS timeout, which DBOS counts
// from when the run leaves the queue, so it bounds how long the run runs,
// retries included, not how long it waits. The queue runs one at a
// time, so a run that keeps retrying an Unavailable step would hold every
// other Artist's batch behind it; at the deadline it ends, frees the queue and
// is reported to an admin. A day's batches take minutes, so 6 hours is far
// more than a healthy run needs.
const discoveryQueueDeadline = 6 * time.Hour

// discoveryQueueStart returns the start options of a run on
// [ConcertDiscoveryQueue]: the queue and a deadline [discoveryQueueDeadline]
// from now. The clock is read in a step, so a replay starts the run with the
// deadline the first execution chose.
func discoveryQueueStart(ctx context.Context, f Flow, clock Clock) ([]StartOption, error) {
	now, err := Step(ctx, f, "discovery deadline", func(context.Context) (time.Time, error) { return clock(), nil })
	if err != nil {
		return nil, err
	}
	return []StartOption{WithQueue(ConcertDiscoveryQueue), WithDeadline(now.Add(discoveryQueueDeadline))}, nil
}

// WorkflowRemoveEmptyDiscoveredSeries is the registered name of
// ConcertCreationUseCase.RunRemoveEmptyDiscoveredSeries. It runs on
// [ConcertDiscoveryQueue], so it never overlaps a batch: a batch may choose an
// old Series and empty it with a Merge before it stores the rest of its
// events there.
const WorkflowRemoveEmptyDiscoveredSeries = "remove-empty-discovered-series"

// WorkflowScheduleEmptySeriesRemoval is the registered name of
// ConcertCreationUseCase.ScheduleEmptySeriesRemoval, the scheduled workflow
// that starts [WorkflowRemoveEmptyDiscoveredSeries].
const WorkflowScheduleEmptySeriesRemoval = "schedule-empty-series-removal"

// RemoveEmptyDiscoveredSeriesSchedule runs
// [WorkflowScheduleEmptySeriesRemoval] once a day, at 04:00 UTC (13:00 JST,
// away from the 18:00 JST discovery run), as a cron expression with seconds.
const RemoveEmptyDiscoveredSeriesSchedule = "0 0 4 * * *"

// emptySeriesAge is how old an empty discovered Series must be before it is
// removed: a batch creates its Series before it stores the events, and a day
// is far longer than any batch.
const emptySeriesAge = 24 * time.Hour

// The removal is tried 1, 3, 7, 15, 31 and 63 minutes after its first try,
// so it is given up after an hour.
const (
	emptySeriesRetryInterval = time.Minute
	emptySeriesMaxTries      = 7
)

// discoveryWorkflowID names the create-from-discovered workflow of one search:
// the Artist and the search time of its ConcertSearch, so one search starts
// it once.
func discoveryWorkflowID(artistID string, searchTime time.Time) string {
	return WorkflowCreateFromDiscovered + ":" + artistID + ":" + strconv.FormatInt(searchTime.UnixMicro(), 10)
}

// RunCreateFromDiscovered is the create-from-discovered workflow. It stores
// the search's batch in steps of one effect each: it looks the venues up at
// the place catalog, stores everything in one transaction step, and sends the
// signal of the batch under an id recorded before. A step that fails with
// Unavailable is tried again with the same batch.
func (uc *concertCreationUseCase) RunCreateFromDiscovered(ctx context.Context, f Flow, in entity.ConcertDiscoveredData) (struct{}, error) {
	if err := f.DeprecatePatch(ctx, "create-from-discovered-steps"); err != nil {
		return struct{}{}, err
	}
	answers, err := Step(ctx, f, "look up the places", func(ctx context.Context) ([]placeAnswer, error) {
		// A spent request limit of the place catalog passes.
		answers, err := uc.lookUpPlaces(ctx, in)
		return answers, retryable(err)
	})
	if err != nil {
		return struct{}{}, err
	}
	tally, stored := Transaction(ctx, f, "create", func(ctx context.Context) (ingestSummary, error) {
		tally, err := uc.ingest(sealPlaces(ctx), in, placesOf(answers))
		return summaryOf(tally), err
	})
	if errors.Is(stored, apperr.ErrAborted) || errors.Is(stored, apperr.ErrCanceled) {
		// A conflict or a cancellation of this run is the engine's to handle.
		return struct{}{}, stored
	}
	mark, err := Step(ctx, f, "mark the signal", func(context.Context) (signalMark, error) {
		return signalMark{ID: entity.NewID(), Time: uc.clock()}, nil
	})
	if err != nil {
		return struct{}{}, err
	}
	if _, err := Step(ctx, f, "report the batch", func(ctx context.Context) (struct{}, error) {
		uc.reportIngest(ctx, in.ArtistID, stored, tally.tally(), &mark)
		// Only a committed transaction step records Venues here: a failed one
		// stored none.
		reportVenuePlaces(ctx, uc.logger, tally.ToCheck)
		return struct{}{}, nil
	}); err != nil {
		return struct{}{}, err
	}
	return struct{}{}, stored
}

// placeAnswer is what the place catalog said of one venue of a batch, recorded
// by the step that asked: Found is false when it knew no place.
type placeAnswer struct {
	Key         string   `json:"key"`
	Found       bool     `json:"found,omitempty"`
	ProviderID  string   `json:"provider_id,omitempty"`
	Name        string   `json:"name,omitempty"`
	Latitude    *float64 `json:"latitude,omitempty"`
	Longitude   *float64 `json:"longitude,omitempty"`
	CountryCode string   `json:"country_code,omitempty"`
	AdminArea   *string  `json:"admin_area,omitempty"`
	// OtherName says the place does not have the listed name. An answer
	// recorded without it reads as having the name.
	OtherName bool `json:"other_name,omitempty"`
}

func answerOf(key string, picked pickedPlace) placeAnswer {
	p := picked.place
	if p == nil {
		return placeAnswer{Key: key}
	}
	a := placeAnswer{Key: key, Found: true, ProviderID: p.ProviderUserID, Name: p.Name, CountryCode: p.CountryCode, AdminArea: p.AdminArea, OtherName: picked.otherName}
	if p.Coordinates != nil {
		a.Latitude, a.Longitude = &p.Coordinates.Latitude, &p.Coordinates.Longitude
	}
	return a
}

// placesOf returns the places the answers record, by key.
func placesOf(answers []placeAnswer) map[string]pickedPlace {
	places := make(map[string]pickedPlace, len(answers))
	for _, a := range answers {
		if !a.Found {
			places[a.Key] = pickedPlace{}
			continue
		}
		p := &entity.VenuePlace{ProviderUserID: a.ProviderID, Name: a.Name, CountryCode: a.CountryCode, AdminArea: a.AdminArea}
		if a.Latitude != nil && a.Longitude != nil {
			p.Coordinates = &entity.Coordinates{Latitude: *a.Latitude, Longitude: *a.Longitude}
		}
		places[a.Key] = pickedPlace{place: p, otherName: a.OtherName}
	}
	return places
}

// ingestSummary is what a batch did, as the transaction step records it.
type ingestSummary struct {
	Published int `json:"published,omitempty"`
	Staged    int `json:"staged,omitempty"`
	Filled    int `json:"filled,omitempty"`
	Conflicts int `json:"conflicts,omitempty"`
	// ToCheck are the Venues the batch gave a place that may be wrong.
	ToCheck []venuePlaceToCheck `json:"to_check,omitempty"`
}

func summaryOf(t ingestTally) ingestSummary {
	return ingestSummary{Published: t.published, Staged: t.staged, Filled: t.filled, Conflicts: t.conflicts, ToCheck: t.toCheck}
}

func (s ingestSummary) tally() ingestTally {
	return ingestTally{published: s.Published, staged: s.Staged, filled: s.Filled, conflicts: s.Conflicts, toCheck: s.ToCheck}
}

// RemoveEmptyDiscoveredSeries implements [ConcertCreationUseCase].
func (uc *concertCreationUseCase) RemoveEmptyDiscoveredSeries(ctx context.Context, now time.Time) error {
	removed, err := uc.seriesRepo.DeleteOrphaned(ctx, now.Add(-emptySeriesAge))
	if err != nil {
		return fmt.Errorf("remove empty discovered series: %w", err)
	}
	uc.logger.Info(ctx, "removed empty discovered series", slog.Int64("removed", removed))
	return nil
}

// ScheduleEmptySeriesRemoval implements [ConcertCreationUseCase].
func (uc *concertCreationUseCase) ScheduleEmptySeriesRemoval(ctx context.Context, f Flow, scheduled time.Time) (struct{}, error) {
	opts, err := discoveryQueueStart(ctx, f, uc.clock)
	if err != nil {
		return struct{}{}, err
	}
	id := WorkflowRemoveEmptyDiscoveredSeries + ":" + strconv.FormatInt(scheduled.Unix(), 10)
	return struct{}{}, f.Start(ctx, WorkflowRemoveEmptyDiscoveredSeries, id, scheduled, opts...)
}

// RunRemoveEmptyDiscoveredSeries implements [ConcertCreationUseCase]. A
// removal that fails with Unavailable or DeadlineExceeded is tried again for
// an hour, during which the run keeps its place on the discovery queue. A run
// that still fails ends, and the next day's run removes the Series.
func (uc *concertCreationUseCase) RunRemoveEmptyDiscoveredSeries(ctx context.Context, f Flow, scheduled time.Time) (struct{}, error) {
	return Transaction(ctx, f, "remove", func(ctx context.Context) (struct{}, error) {
		return struct{}{}, uc.RemoveEmptyDiscoveredSeries(ctx, scheduled)
	}, WithRetryInterval(emptySeriesRetryInterval), WithMaxTries(emptySeriesMaxTries))
}

// errPlaceNotRecorded is the answer of a lookup that a transaction step may
// not make.
var errPlaceNotRecorded = errors.New("the place was not looked up")

type sealedPlacesKey struct{}

// sealPlaces returns a context in which resolvePlace looks nothing up: a
// transaction step holds a database transaction and calls nothing outside it.
func sealPlaces(ctx context.Context) context.Context {
	return context.WithValue(ctx, sealedPlacesKey{}, true)
}

func placesSealed(ctx context.Context) bool {
	sealed, _ := ctx.Value(sealedPlacesKey{}).(bool)
	return sealed
}

// lookUpPlaces asks the place catalog for the venue of every event of the
// batch that neither the Artist's stored events nor a Venue with its name and a
// place id already place, once for each venue name and area, and returns the
// answers. It reads the database and writes nothing.
func (uc *concertCreationUseCase) lookUpPlaces(ctx context.Context, data entity.ConcertDiscoveredData) ([]placeAnswer, error) {
	places := make(map[string]pickedPlace)
	var answers []placeAnswer
	for _, series := range data.Series {
		if !storable(series) {
			continue
		}
		artistEvents, err := uc.findArtistEvents(ctx, data.ArtistID, series.Events)
		if err != nil {
			return nil, fmt.Errorf("find events of %q: %w", series.Title, err)
		}
		for _, ev := range series.Events {
			name, ok := venueToLookUp(ev, artistEvents)
			if !ok {
				continue
			}
			key := venueKey(name, ev.AdminArea)
			if _, done := places[key]; done {
				continue
			}
			if placed, err := uc.venueHasPlace(ctx, name, *ev.AdminArea); err != nil {
				return nil, err
			} else if placed {
				continue
			}
			place, err := uc.resolvePlace(ctx, name, ev.AdminArea, places)
			if err != nil {
				return nil, fmt.Errorf("resolve venue %q: %w", name, err)
			}
			places[key] = place
			answers = append(answers, answerOf(key, place))
		}
	}
	return answers, nil
}

// venueHasPlace reports whether a Venue has the listed name in the admin area
// and a place id, so no place is looked up for it.
func (uc *concertCreationUseCase) venueHasPlace(ctx context.Context, name, adminArea string) (bool, error) {
	named, err := venueByListedName(ctx, uc.venueRepo, name, adminArea)
	if err != nil {
		return false, fmt.Errorf("find venue %q: %w", name, err)
	}
	return named != nil && named.GooglePlaceID != nil, nil
}

// venueToLookUp returns the normalized venue name of the event when the place
// catalog is to be asked for it: it has a name, an area and a time zone, and
// none of the Artist's stored events on its date is listed under the name.
func venueToLookUp(ev *entity.DiscoveredEvent, artistEvents []*entity.Concert) (string, bool) {
	name := entity.NormalizeVenueName(ev.ListedVenueName)
	if name == "" || ev.AdminArea == nil || ev.TimeZone == nil {
		return "", false
	}
	known := firstOf(artistEvents, func(e *entity.Concert) bool { return e.LocalDate.Equal(ev.LocalDate) && e.ListedUnder(name) })
	return name, known == nil
}
