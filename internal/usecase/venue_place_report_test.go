package usecase_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

var placesDay = time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC)

// showsAt is a batch with one show at each listed venue name, a day apart.
func showsAt(names ...string) entity.ConcertDiscoveredData {
	events := make([]*entity.DiscoveredEvent, len(names))
	for i, name := range names {
		events[i] = &entity.DiscoveredEvent{AdminArea: new("JP-13"), TimeZone: new("Asia/Tokyo"), ListedVenueName: name, LocalDate: placesDay.AddDate(0, 0, i), StartTime: todAt(19, 0)}
	}
	return entity.ConcertDiscoveredData{ArtistID: "artist-1", Series: []*entity.DiscoveredSeries{{Title: "Tour", Type: entity.SeriesTypeSingle, Events: events}}}
}

// elsewhere is a place in JP-13 that does not have the listed name.
func elsewhere(name string) *entity.VenuePlace {
	return &entity.VenuePlace{ProviderUserID: "place-" + name, Name: name + " Boulevard"}
}

// newVenueAt expects the search for name to find place and a Venue to be
// created with it.
func (h *creationHarness) newVenueAt(name string, place *entity.VenuePlace) {
	h.resolvesPlace(name, place)
	h.createsVenue(place.ProviderUserID, name)
}

// toldOfPlaces returns the fields of the WARNINGs that name Venues to check.
func (h *creationHarness) toldOfPlaces(t *testing.T) []map[string]any {
	t.Helper()
	return logEntries(t, h.logs, usecase.LogKeyVenuePlacesToCheck)
}

// Each scenario is run as CreateFromDiscovered and as its workflow.
func TestCreateFromDiscovered_PlacesToCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runs := map[string]func(*creationHarness, entity.ConcertDiscoveredData) error{
		"usecase": func(h *creationHarness, data entity.ConcertDiscoveredData) error {
			return h.uc.CreateFromDiscovered(ctx, data)
		},
		"workflow": func(h *creationHarness, data entity.ConcertDiscoveredData) error {
			_, err := h.uc.RunCreateFromDiscovered(ctx, &inlineFlow{}, data)
			return err
		},
	}

	for kind, run := range runs {
		// @spec components/usecase/concert/create-from-discovered "Tour with places picked by relevance"
		t.Run(kind+": tell the admins once of the places picked by relevance", func(t *testing.T) {
			t.Parallel()
			h := newCreationHarness(t)
			h.findsNoArtistEvents(runsOfFind(kind))
			h.createsSeries(1)
			// 16 of 17 places do not have the listed name. The names are 70
			// characters, so 13 of them and their separators fit in 1,000.
			var names []string
			for i := range 16 {
				name := fmt.Sprintf("%02d%s", i, strings.Repeat("館", 68))
				names = append(names, name)
				h.newVenueAt(name, elsewhere(name))
			}
			h.newVenueAt("Zepp Haneda", &entity.VenuePlace{ProviderUserID: "place-zepp", Name: "ZEPP HANEDA"})
			h.slotsFree(17)
			h.publishes(17)

			require.NoError(t, run(h, showsAt(append(names, "Zepp Haneda")...)))

			assert.Len(t, h.createdConcerts, 17)
			told := h.toldOfPlaces(t)
			require.Len(t, told, 1)
			assert.EqualValues(t, 16, told[0]["venue_count"])
			venues, ok := told[0]["venues"].(string)
			require.True(t, ok)
			assert.Equal(t, strings.Join(names[:13], " / "), venues)
			assert.LessOrEqual(t, utf8.RuneCountInString(venues), 1000)
			places, ok := told[0]["places"].([]any)
			require.True(t, ok)
			require.Len(t, places, 16)
			last, ok := places[15].(map[string]any)
			require.True(t, ok)
			assert.Equal(t, names[15], last["listed_venue_name"])
			assert.Equal(t, "JP-13", last["admin_area"])
			assert.Equal(t, "place-"+names[15], last["place_id"])
		})

		// @spec components/usecase/concert/create-from-discovered "Stored Venue given a place picked by relevance"
		t.Run(kind+": tell the admins of a stored Venue given such a place", func(t *testing.T) {
			t.Parallel()
			h := newCreationHarness(t)
			h.findsNoArtistEvents(runsOfFind(kind))
			h.createsSeries(1)
			h.resolvesPlace("Hall", elsewhere("Hall"))
			h.venue.EXPECT().GetByPlaceID(mock.Anything, "place-Hall").Return(nil, notFound("venue")).Once()
			h.venue.EXPECT().GetByListedName(mock.Anything, "Hall", "JP-13").Return(&entity.Venue{ID: "venue-1"}, nil).Once()
			h.venue.EXPECT().BackfillPlaceID(mock.Anything, "venue-1", "place-Hall").Return(nil).Once()
			h.slotsFree(1)
			h.publishes(1)

			require.NoError(t, run(h, showsAt("Hall")))

			told := h.toldOfPlaces(t)
			require.Len(t, told, 1)
			assert.Equal(t, "Hall", told[0]["venues"])
		})

		// @spec components/usecase/concert/create-from-discovered "Every place has the listed name"
		t.Run(kind+": tell nothing when every place has the listed name", func(t *testing.T) {
			t.Parallel()
			h := newCreationHarness(t)
			h.findsNoArtistEvents(runsOfFind(kind))
			h.createsSeries(1)
			h.newVenueAt("Hall", &entity.VenuePlace{ProviderUserID: "place-Hall", Name: "Hall"})
			h.slotsFree(1)
			h.publishes(1)

			require.NoError(t, run(h, showsAt("Hall")))

			assert.Empty(t, h.toldOfPlaces(t))
		})

		// @spec components/usecase/concert/create-from-discovered "Venue already held the place"
		t.Run(kind+": tell nothing when a Venue held the place", func(t *testing.T) {
			t.Parallel()
			h := newCreationHarness(t)
			h.findsNoArtistEvents(runsOfFind(kind))
			h.createsSeries(1)
			h.resolvesPlace("Hall", elsewhere("Hall"))
			h.storedVenue("place-Hall", "venue-1")
			h.slotsFree(1)
			h.publishes(1)

			require.NoError(t, run(h, showsAt("Hall")))

			assert.Empty(t, h.toldOfPlaces(t))
		})
	}

	// failsAfterTheVenue expects a batch that creates a Venue and then cannot
	// publish.
	failsAfterTheVenue := func(h *creationHarness, lookups int) {
		h.findsNoArtistEvents(lookups)
		h.createsSeries(1)
		h.newVenueAt("Hall", elsewhere("Hall"))
		h.slotsFree(1)
		h.concert.EXPECT().Create(mock.Anything, mock.Anything).Return(nil, errors.New("insert failed")).Once()
	}

	// @spec components/usecase/concert/create-from-discovered "Batch fails after a Venue was created"
	t.Run("usecase: tell the admins of the Venue a failed batch stored", func(t *testing.T) {
		t.Parallel()
		h := newCreationHarness(t)
		failsAfterTheVenue(h, 1)

		require.Error(t, h.uc.CreateFromDiscovered(ctx, showsAt("Hall")))

		assert.Len(t, h.toldOfPlaces(t), 1)
	})

	// The workflow stores the batch in one transaction, so a failed one leaves
	// no Venue to tell of.
	t.Run("workflow: tell nothing when the transaction fails", func(t *testing.T) {
		t.Parallel()
		h := newCreationHarness(t)
		failsAfterTheVenue(h, 2)

		_, err := h.uc.RunCreateFromDiscovered(ctx, &inlineFlow{}, showsAt("Hall"))

		require.Error(t, err)
		assert.Empty(t, h.toldOfPlaces(t))
	})

	// A run taken up again after its writes reports what they recorded, and
	// writes nothing again.
	t.Run("workflow: a resumed run tells of the Venue its writes stored, once", func(t *testing.T) {
		t.Parallel()
		h := newCreationHarness(t)
		h.findsNoArtistEvents(2)
		h.createsSeries(1)
		h.newVenueAt("Hall", elsewhere("Hall"))
		h.slotsFree(1)
		h.publishes(1)
		f := newReplayFlow()
		f.stopAt = "report the batch"

		_, stopped := h.uc.RunCreateFromDiscovered(ctx, f, showsAt("Hall"))
		f.stopAt = ""
		_, err := h.uc.RunCreateFromDiscovered(ctx, f, showsAt("Hall"))

		require.ErrorIs(t, stopped, errStopped)
		require.NoError(t, err)
		assert.Len(t, h.toldOfPlaces(t), 1)
	})

	// A write step that runs again, after a try whose Venue stayed, finds the
	// Venue holding the place and stored nothing itself.
	t.Run("workflow: a repeated write step tells nothing of a Venue it did not store", func(t *testing.T) {
		t.Parallel()
		h := newCreationHarness(t)
		h.findsNoArtistEvents(2)
		h.createsSeries(1)
		h.resolvesPlace("Hall", elsewhere("Hall"))
		h.storedVenue("place-Hall", "venue-1")
		h.slotsFree(1)
		h.publishes(1)
		f := newReplayFlow()
		f.stopAt = "create"

		_, stopped := h.uc.RunCreateFromDiscovered(ctx, f, showsAt("Hall"))
		f.stopAt = ""
		_, err := h.uc.RunCreateFromDiscovered(ctx, f, showsAt("Hall"))

		require.ErrorIs(t, stopped, errStopped)
		require.NoError(t, err)
		assert.Empty(t, h.toldOfPlaces(t))
	})
}

// runsOfFind is how often a batch of one series reads the Artist's events:
// the workflow also reads them in its lookup step.
func runsOfFind(kind string) int {
	if kind == "workflow" {
		return 2
	}
	return 1
}
