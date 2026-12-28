package usecase_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// refreshStart is the instant every RefreshCoordinates run of these tests
// starts at.
var refreshStart = time.Date(2026, 11, 24, 4, 0, 0, 0, time.UTC)

// dueVenue is a listed Venue with the place id "P-<n>".
func dueVenue(n int) *entity.Venue {
	return &entity.Venue{ID: fmt.Sprintf("venue-%d", n), Name: "Hall", AdminArea: new("JP-13"), TimeZone: new("Asia/Tokyo"), GooglePlaceID: new(fmt.Sprintf("P-%d", n))}
}

func TestVenueUseCase_RefreshCoordinates(t *testing.T) {
	t.Parallel()

	haneda := &entity.Coordinates{Latitude: 35.55, Longitude: 139.78}
	read := refreshStart.Add(time.Second)

	// @spec components/usecase/venue/refresh-coordinates "Coordinates refreshed"
	t.Run("store the coordinates just read with their read time, and nothing else", func(t *testing.T) {
		t.Parallel()
		d := newAuthoringDeps(t)
		d.venueRepo.EXPECT().ListCoordinatesDue(mock.Anything, refreshStart, usecase.CoordinatesRefreshBatch).Return([]*entity.Venue{dueVenue(1)}, nil).Once()
		d.mapCatalog.EXPECT().GetPlaceCoordinates(mock.Anything, "P-1").Return(&entity.PlaceCoordinates{Coordinates: haneda, FetchTime: read}, nil).Once()
		// SetCoordinates writes only the coordinates and their fetch time,
		// so the Venue keeps its name, area and zone.
		d.venueRepo.EXPECT().SetCoordinates(mock.Anything, "venue-1", &entity.PlaceCoordinates{Coordinates: haneda, FetchTime: read}).Return(nil).Once()
		d.venueRepo.EXPECT().ClearExpiredCoordinates(mock.Anything, refreshStart).Return(0, nil).Once()

		got, err := usecase.NewVenueUseCase(d.mapCatalog, nil, d.venueRepo, nil, newTestLogger(t)).RefreshCoordinates(context.Background(), refreshStart)

		require.NoError(t, err)
		assert.Equal(t, &usecase.CoordinatesRefreshSummary{Due: 1, Refreshed: 1}, got)
	})

	t.Run("leave a Venue unchanged when its place has no coordinates", func(t *testing.T) {
		t.Parallel()
		d := newAuthoringDeps(t)
		d.venueRepo.EXPECT().ListCoordinatesDue(mock.Anything, refreshStart, usecase.CoordinatesRefreshBatch).Return([]*entity.Venue{dueVenue(1)}, nil).Once()
		d.mapCatalog.EXPECT().GetPlaceCoordinates(mock.Anything, "P-1").Return(&entity.PlaceCoordinates{FetchTime: read}, nil).Once()
		d.venueRepo.EXPECT().ClearExpiredCoordinates(mock.Anything, refreshStart).Return(0, nil).Once()

		got, err := usecase.NewVenueUseCase(d.mapCatalog, nil, d.venueRepo, nil, newTestLogger(t)).RefreshCoordinates(context.Background(), refreshStart)

		require.NoError(t, err)
		assert.Equal(t, &usecase.CoordinatesRefreshSummary{Due: 1}, got)
	})

	// @spec components/usecase/venue/refresh-coordinates "More than 1,000 due"
	t.Run("list at most 1,000 Venues and refresh each listed one", func(t *testing.T) {
		t.Parallel()
		d := newAuthoringDeps(t)
		listed := make([]*entity.Venue, usecase.CoordinatesRefreshBatch)
		for i := range listed {
			listed[i] = dueVenue(i)
		}
		// The repository caps the list; the usecase asks for 1,000.
		d.venueRepo.EXPECT().ListCoordinatesDue(mock.Anything, refreshStart, 1000).Return(listed, nil).Once()
		d.mapCatalog.EXPECT().GetPlaceCoordinates(mock.Anything, mock.Anything).Return(&entity.PlaceCoordinates{Coordinates: haneda, FetchTime: read}, nil).Times(1000)
		d.venueRepo.EXPECT().SetCoordinates(mock.Anything, mock.Anything, mock.Anything).Return(nil).Times(1000)
		d.venueRepo.EXPECT().ClearExpiredCoordinates(mock.Anything, refreshStart).Return(0, nil).Once()

		got, err := usecase.NewVenueUseCase(d.mapCatalog, nil, d.venueRepo, nil, newTestLogger(t)).RefreshCoordinates(context.Background(), refreshStart)

		require.NoError(t, err)
		assert.Equal(t, 1000, got.Refreshed)
	})

	// @spec components/usecase/venue/refresh-coordinates "Catalog down for the whole run"
	// @spec components/usecase/venue/refresh-coordinates "Retried the next day"
	t.Run("keep failed Venues unchanged, still remove expired coordinates, and fail", func(t *testing.T) {
		t.Parallel()
		d := newAuthoringDeps(t)
		d.venueRepo.EXPECT().ListCoordinatesDue(mock.Anything, refreshStart, usecase.CoordinatesRefreshBatch).Return([]*entity.Venue{dueVenue(1), dueVenue(2)}, nil).Once()
		d.mapCatalog.EXPECT().GetPlaceCoordinates(mock.Anything, mock.Anything).Return(nil, apperr.New(codes.Unavailable, "catalog down")).Twice()
		// No SetCoordinates: both Venues keep their coordinates until the
		// expiry below removes the ones older than 28 days.
		d.venueRepo.EXPECT().ClearExpiredCoordinates(mock.Anything, refreshStart).Return(1, nil).Once()

		got, err := usecase.NewVenueUseCase(d.mapCatalog, nil, d.venueRepo, nil, newTestLogger(t)).RefreshCoordinates(context.Background(), refreshStart)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Equal(t, &usecase.CoordinatesRefreshSummary{Due: 2, Failed: 2, Expired: 1}, got)
	})

	t.Run("still remove expired coordinates when listing fails, and fail", func(t *testing.T) {
		t.Parallel()
		d := newAuthoringDeps(t)
		d.venueRepo.EXPECT().ListCoordinatesDue(mock.Anything, refreshStart, usecase.CoordinatesRefreshBatch).Return(nil, apperr.New(codes.Unavailable, "db down")).Once()
		d.venueRepo.EXPECT().ClearExpiredCoordinates(mock.Anything, refreshStart).Return(3, nil).Once()

		got, err := usecase.NewVenueUseCase(d.mapCatalog, nil, d.venueRepo, nil, newTestLogger(t)).RefreshCoordinates(context.Background(), refreshStart)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Equal(t, int64(3), got.Expired)
	})
}

// lostListedName is the listed venue name of the Venue whose place the map
// catalog no longer has, and lostPlaceID that place.
const (
	lostListedName = "大和工業アリーナ姫路(姫路市立中央体育館)"
	lostPlaceID    = "P-lost"
	foundName      = "大和工業アリーナ姫路"
)

func lostVenue() *entity.Venue {
	return &entity.Venue{ID: "venue-lost", Name: lostListedName, ListedVenueName: new(lostListedName), AdminArea: new("JP-28"), TimeZone: new("Asia/Tokyo"), GooglePlaceID: new(lostPlaceID)}
}

// lostPlaceRun is a RefreshCoordinates run over Venues whose places are lost.
type lostPlaceRun struct {
	*authoringDeps
	searcher *entitymocks.MockVenuePlaceSearcher
	uc       usecase.VenueUseCase
	logs     *bytes.Buffer
}

// newLostPlaceRun expects the run to list venues and to find the place of
// none of them in the map catalog.
func newLostPlaceRun(t *testing.T, venues ...*entity.Venue) *lostPlaceRun {
	t.Helper()
	logger, logs := newCaptureLogger(t)
	r := &lostPlaceRun{authoringDeps: newAuthoringDeps(t), searcher: entitymocks.NewMockVenuePlaceSearcher(t), logs: logs}
	r.uc = usecase.NewVenueUseCase(r.mapCatalog, r.searcher, r.venueRepo, nil, logger)
	r.venueRepo.EXPECT().ListCoordinatesDue(mock.Anything, refreshStart, usecase.CoordinatesRefreshBatch).Return(venues, nil).Once()
	r.venueRepo.EXPECT().ClearExpiredCoordinates(mock.Anything, refreshStart).Return(0, nil).Once()
	for _, v := range venues {
		r.mapCatalog.EXPECT().GetPlaceCoordinates(mock.Anything, *v.GooglePlaceID).Return(nil, apperr.New(codes.NotFound, "no place")).Once()
	}
	return r
}

// searchFinds expects the search for name in JP-28 to find places.
func (r *lostPlaceRun) searchFinds(name string, places ...*entity.VenuePlace) {
	r.searcher.EXPECT().SearchPlace(mock.Anything, name, "JP-28").Return(places, nil).Once()
}

func hyogoPlace(id, name string) *entity.VenuePlace {
	return &entity.VenuePlace{ProviderUserID: id, Name: name, CountryCode: "JP", AdminArea: new("JP-28")}
}

func TestVenueUseCase_RefreshCoordinates_LostPlace(t *testing.T) {
	t.Parallel()

	himeji := &entity.PlaceCoordinates{Coordinates: &entity.Coordinates{Latitude: 34.83, Longitude: 134.69}, FetchTime: refreshStart.Add(time.Second)}
	run := func(t *testing.T, r *lostPlaceRun) *usecase.CoordinatesRefreshSummary {
		t.Helper()
		got, err := r.uc.RefreshCoordinates(context.Background(), refreshStart)
		require.NoError(t, err)
		return got
	}

	// @spec components/usecase/venue/refresh-coordinates "Place found again under a new place id"
	// @spec components/usecase/venue/refresh-coordinates "Replacement reported"
	// @spec components/usecase/venue/refresh-coordinates "Replaced by a place picked by relevance"
	t.Run("give the Venue the place found again and report it", func(t *testing.T) {
		t.Parallel()
		r := newLostPlaceRun(t, lostVenue())
		r.searchFinds(lostListedName, hyogoPlace("P-new", foundName))
		r.mapCatalog.EXPECT().GetPlaceCoordinates(mock.Anything, "P-new").Return(himeji, nil).Once()
		// ReplacePlace writes only the place and its coordinates, so the Venue
		// keeps its name and listed venue name.
		r.venueRepo.EXPECT().ReplacePlace(mock.Anything, "venue-lost", &entity.VenuePlaceRef{PlaceID: "P-new", Coordinates: himeji}).Return(nil).Once()

		got := run(t, r)

		assert.Equal(t, &usecase.CoordinatesRefreshSummary{Due: 1, Replaced: 1}, got)
		entries := logEntries(t, r.logs, "replaced a lost venue place")
		require.Len(t, entries, 1)
		assert.Equal(t, "venue-lost", entries[0]["venue_id"])
		assert.Equal(t, lostPlaceID, entries[0]["lost_place_id"])
		assert.Equal(t, "P-new", entries[0]["new_place_id"])
		warnings := logEntries(t, r.logs, usecase.LogKeyVenuePlacesToCheck)
		require.Len(t, warnings, 1)
		assert.Equal(t, "WARN", warnings[0]["level"])
		assert.EqualValues(t, 1, warnings[0]["venue_count"])
		assert.Equal(t, lostListedName, warnings[0]["venues"])
		assert.Equal(t, []any{map[string]any{
			"venue_id": "venue-lost", "listed_venue_name": lostListedName, "admin_area": "JP-28", "place_id": "P-new",
			"map_url": "https://www.google.com/maps/search/?" + url.Values{"api": {"1"}, "query": {lostListedName}, "query_place_id": {"P-new"}}.Encode(),
		}}, warnings[0]["places"])
	})

	// @spec components/usecase/venue/refresh-coordinates "Replaced by a place with the listed name"
	t.Run("tell the admins nothing when the place has the listed name", func(t *testing.T) {
		t.Parallel()
		v := lostVenue()
		v.ListedVenueName = new(foundName)
		r := newLostPlaceRun(t, v)
		r.searchFinds(foundName, hyogoPlace("P-new", foundName))
		r.mapCatalog.EXPECT().GetPlaceCoordinates(mock.Anything, "P-new").Return(himeji, nil).Once()
		r.venueRepo.EXPECT().ReplacePlace(mock.Anything, "venue-lost", &entity.VenuePlaceRef{PlaceID: "P-new", Coordinates: himeji}).Return(nil).Once()

		run(t, r)

		assert.Empty(t, logEntries(t, r.logs, usecase.LogKeyVenuePlacesToCheck))
	})

	// @spec components/usecase/venue/refresh-coordinates "Picked place without coordinates"
	t.Run("give the Venue a place without coordinates", func(t *testing.T) {
		t.Parallel()
		r := newLostPlaceRun(t, lostVenue())
		r.searchFinds(lostListedName, hyogoPlace("P-new", foundName))
		r.mapCatalog.EXPECT().GetPlaceCoordinates(mock.Anything, "P-new").Return(&entity.PlaceCoordinates{FetchTime: himeji.FetchTime}, nil).Once()
		r.venueRepo.EXPECT().ReplacePlace(mock.Anything, "venue-lost", &entity.VenuePlaceRef{PlaceID: "P-new"}).Return(nil).Once()

		assert.Equal(t, 1, run(t, r).Replaced)
	})

	// @spec components/usecase/venue/refresh-coordinates "Venue without a listed venue name"
	// @spec components/usecase/venue/refresh-coordinates "Venue without a listed venue name reported"
	t.Run("search a Venue without a listed venue name by its name", func(t *testing.T) {
		t.Parallel()
		v := lostVenue()
		v.Name, v.ListedVenueName = "姫路市立中央体育館", nil
		r := newLostPlaceRun(t, v)
		r.searchFinds("姫路市立中央体育館")
		r.venueRepo.EXPECT().ReplacePlace(mock.Anything, "venue-lost", (*entity.VenuePlaceRef)(nil)).Return(nil).Once()

		run(t, r)

		warnings := logEntries(t, r.logs, usecase.LogKeyVenuePlacesToCheck)
		require.Len(t, warnings, 1)
		assert.Equal(t, "姫路市立中央体育館", warnings[0]["venues"])
	})

	// @spec components/usecase/venue/refresh-coordinates "Place no longer exists"
	// @spec components/usecase/venue/refresh-coordinates "Removal reported"
	t.Run("remove the place when the search finds none", func(t *testing.T) {
		t.Parallel()
		r := newLostPlaceRun(t, lostVenue())
		r.searchFinds(lostListedName)
		r.venueRepo.EXPECT().ReplacePlace(mock.Anything, "venue-lost", (*entity.VenuePlaceRef)(nil)).Return(nil).Once()

		got := run(t, r)

		assert.Equal(t, &usecase.CoordinatesRefreshSummary{Due: 1, Removed: 1}, got)
		entries := logEntries(t, r.logs, "removed a lost venue place")
		require.Len(t, entries, 1)
		assert.Equal(t, "venue-lost", entries[0]["venue_id"])
		assert.Equal(t, lostPlaceID, entries[0]["lost_place_id"])
		assert.NotContains(t, entries[0], "new_place_id")
	})

	// @spec components/usecase/venue/refresh-coordinates "Only places elsewhere found"
	t.Run("remove the place when only places elsewhere are found", func(t *testing.T) {
		t.Parallel()
		r := newLostPlaceRun(t, lostVenue())
		r.searchFinds(lostListedName, &entity.VenuePlace{ProviderUserID: "P-tokyo", Name: foundName, CountryCode: "JP", AdminArea: new("JP-13")})
		r.venueRepo.EXPECT().ReplacePlace(mock.Anything, "venue-lost", (*entity.VenuePlaceRef)(nil)).Return(nil).Once()

		assert.Equal(t, 1, run(t, r).Removed)
	})

	// @spec components/usecase/venue/refresh-coordinates "Picked place is lost too"
	t.Run("remove the place when the picked place is lost too", func(t *testing.T) {
		t.Parallel()
		r := newLostPlaceRun(t, lostVenue())
		r.searchFinds(lostListedName, hyogoPlace("P-new", foundName))
		r.mapCatalog.EXPECT().GetPlaceCoordinates(mock.Anything, "P-new").Return(nil, apperr.New(codes.NotFound, "no place")).Once()
		r.venueRepo.EXPECT().ReplacePlace(mock.Anything, "venue-lost", (*entity.VenuePlaceRef)(nil)).Return(nil).Once()

		assert.Equal(t, 1, run(t, r).Removed)
	})

	// @spec components/usecase/venue/refresh-coordinates "Picked place held by another venue"
	t.Run("remove the place when another Venue holds the picked one", func(t *testing.T) {
		t.Parallel()
		r := newLostPlaceRun(t, lostVenue())
		r.searchFinds(lostListedName, hyogoPlace("P-held", foundName))
		r.mapCatalog.EXPECT().GetPlaceCoordinates(mock.Anything, "P-held").Return(himeji, nil).Once()
		r.venueRepo.EXPECT().ReplacePlace(mock.Anything, "venue-lost", &entity.VenuePlaceRef{PlaceID: "P-held", Coordinates: himeji}).
			Return(apperr.New(codes.AlreadyExists, "place held")).Once()
		r.venueRepo.EXPECT().ReplacePlace(mock.Anything, "venue-lost", (*entity.VenuePlaceRef)(nil)).Return(nil).Once()

		assert.Equal(t, &usecase.CoordinatesRefreshSummary{Due: 1, Removed: 1}, run(t, r))
	})

	// @spec components/usecase/venue/refresh-coordinates "Place removed without a replacement"
	t.Run("tell the admins once about two removed places", func(t *testing.T) {
		t.Parallel()
		other := lostVenue()
		other.ID, other.ListedVenueName, other.GooglePlaceID = "venue-other", new("Other Hall"), new("P-other")
		r := newLostPlaceRun(t, lostVenue(), other)
		r.searchFinds(lostListedName)
		r.searchFinds("Other Hall")
		r.venueRepo.EXPECT().ReplacePlace(mock.Anything, mock.Anything, (*entity.VenuePlaceRef)(nil)).Return(nil).Twice()

		run(t, r)

		warnings := logEntries(t, r.logs, usecase.LogKeyVenuePlacesToCheck)
		require.Len(t, warnings, 1)
		assert.EqualValues(t, 2, warnings[0]["venue_count"])
		assert.Equal(t, lostListedName+" / Other Hall", warnings[0]["venues"])
	})

	// @spec components/usecase/venue/refresh-coordinates "Search unavailable"
	t.Run("leave the Venue unchanged and fail when the search is unavailable, after telling of the others", func(t *testing.T) {
		t.Parallel()
		other := lostVenue()
		other.ID, other.ListedVenueName, other.GooglePlaceID = "venue-other", new("Other Hall"), new("P-other")
		r := newLostPlaceRun(t, other, lostVenue())
		r.searchFinds("Other Hall")
		r.venueRepo.EXPECT().ReplacePlace(mock.Anything, "venue-other", (*entity.VenuePlaceRef)(nil)).Return(nil).Once()
		r.searcher.EXPECT().SearchPlace(mock.Anything, lostListedName, "JP-28").Return(nil, apperr.New(codes.Unavailable, "search down")).Once()

		got, err := r.uc.RefreshCoordinates(context.Background(), refreshStart)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Equal(t, &usecase.CoordinatesRefreshSummary{Due: 2, Removed: 1, Failed: 1}, got)
		assert.Len(t, logEntries(t, r.logs, usecase.LogKeyVenuePlacesToCheck), 1)
	})
}

// logEntries returns the JSON log entries of buf whose message is msg.
func logEntries(t *testing.T, buf *bytes.Buffer, msg string) []map[string]any {
	t.Helper()
	var entries []map[string]any
	for line := range strings.Lines(buf.String()) {
		var entry map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &entry))
		if entry["msg"] == msg {
			entries = append(entries, entry)
		}
	}
	return entries
}
