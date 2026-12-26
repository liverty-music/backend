package entity_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConcert_ProximityTo_Extended(t *testing.T) {
	t.Parallel()

	// Tokyo (JP-13): 35.6762, 139.6503
	tokyoLevel1 := "JP-13"
	tokyoCoords := &entity.Coordinates{Latitude: 35.6762, Longitude: 139.6503}

	// Yokohama (JP-14): 35.4437, 139.6380 — ~30 km from Tokyo (NEARBY)
	yokohamaLevel1 := "JP-14"
	yokohamaCoords := &entity.Coordinates{Latitude: 35.4437, Longitude: 139.6380}

	// Osaka (JP-27): 34.6937, 135.5023 — ~400 km from Tokyo (AWAY)
	osakaLevel1 := "JP-27"
	osakaCoords := &entity.Coordinates{Latitude: 34.6937, Longitude: 135.5023}

	tokyoHome := &entity.Home{
		CountryCode:    "JP",
		Level1:         tokyoLevel1,
		ReferencePoint: tokyoCoords,
	}

	type args struct {
		concert *entity.Concert
		home    *entity.Home
	}
	tests := []struct {
		name string
		args args
		want entity.Proximity
	}{
		{
			name: "return Away when home is nil",
			args: args{
				concert: &entity.Concert{
					Venue: &entity.Venue{
						AdminArea:   &tokyoLevel1,
						Coordinates: tokyoCoords,
					},
				},
				home: nil,
			},
			want: entity.ProximityAway,
		},
		{
			name: "return Away when venue is nil",
			args: args{
				concert: &entity.Concert{
					Venue: nil,
				},
				home: tokyoHome,
			},
			want: entity.ProximityAway,
		},
		{
			name: "return Home when admin area matches home level1",
			args: args{
				concert: &entity.Concert{
					Venue: &entity.Venue{
						AdminArea:   &tokyoLevel1,
						Coordinates: tokyoCoords,
					},
				},
				home: tokyoHome,
			},
			want: entity.ProximityHome,
		},
		{
			name: "return Nearby when admin area mismatches but coordinates are within 30km",
			args: args{
				concert: &entity.Concert{
					Venue: &entity.Venue{
						AdminArea:   &yokohamaLevel1,
						Coordinates: yokohamaCoords,
					},
				},
				home: tokyoHome,
			},
			want: entity.ProximityNearby,
		},
		{
			name: "return Away when admin area mismatches and coordinates are ~400km away",
			args: args{
				concert: &entity.Concert{
					Venue: &entity.Venue{
						AdminArea:   &osakaLevel1,
						Coordinates: osakaCoords,
					},
				},
				home: tokyoHome,
			},
			want: entity.ProximityAway,
		},
		{
			name: "return Away when venue has no coordinates",
			args: args{
				concert: &entity.Concert{
					Venue: &entity.Venue{
						AdminArea:   &yokohamaLevel1,
						Coordinates: nil,
					},
				},
				home: tokyoHome,
			},
			want: entity.ProximityAway,
		},
		{
			name: "return Away when home centroid is nil",
			args: args{
				concert: &entity.Concert{
					Venue: &entity.Venue{
						AdminArea:   &yokohamaLevel1,
						Coordinates: yokohamaCoords,
					},
				},
				home: &entity.Home{
					CountryCode:    "JP",
					Level1:         tokyoLevel1,
					ReferencePoint: nil,
				},
			},
			want: entity.ProximityAway,
		},
		{
			name: "return Home when admin area matches regardless of distant coordinates",
			args: args{
				concert: &entity.Concert{
					Venue: &entity.Venue{
						AdminArea:   &tokyoLevel1,
						Coordinates: osakaCoords, // far away but admin area matches
					},
				},
				home: tokyoHome,
			},
			want: entity.ProximityHome,
		},
		{
			name: "return Nearby when venue admin area is nil but coordinates are within 30km",
			args: args{
				concert: &entity.Concert{
					Venue: &entity.Venue{
						AdminArea:   nil,
						Coordinates: yokohamaCoords,
					},
				},
				home: tokyoHome,
			},
			want: entity.ProximityNearby,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := tt.args.concert.ProximityTo(tt.args.home)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestGroupByDateAndProximity(t *testing.T) {
	t.Parallel()

	tokyoLevel1 := "JP-13"
	tokyoCoords := &entity.Coordinates{Latitude: 35.6762, Longitude: 139.6503}

	yokohamaLevel1 := "JP-14"
	yokohamaCoords := &entity.Coordinates{Latitude: 35.4437, Longitude: 139.6380}

	osakaLevel1 := "JP-27"
	osakaCoords := &entity.Coordinates{Latitude: 34.6937, Longitude: 135.5023}

	tokyoHome := &entity.Home{
		CountryCode:    "JP",
		Level1:         tokyoLevel1,
		ReferencePoint: tokyoCoords,
	}

	date1 := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	date2 := time.Date(2025, 6, 2, 0, 0, 0, 0, time.UTC)

	type args struct {
		concerts []*entity.Concert
		home     *entity.Home
	}
	tests := []struct {
		name         string
		args         args
		wantLen      int
		wantDate1Len [3]int // [home, nearby, away]
	}{
		{
			name: "return nil for empty concert list",
			args: args{
				concerts: nil,
				home:     tokyoHome,
			},
			wantLen: 0,
		},
		{
			name: "group concerts into correct proximity buckets for single date",
			args: args{
				concerts: []*entity.Concert{
					{LocalDate: date1, Venue: &entity.Venue{AdminArea: &tokyoLevel1, Coordinates: tokyoCoords}},
					{LocalDate: date1, Venue: &entity.Venue{AdminArea: &yokohamaLevel1, Coordinates: yokohamaCoords}},
					{LocalDate: date1, Venue: &entity.Venue{AdminArea: &osakaLevel1, Coordinates: osakaCoords}},
				},
				home: tokyoHome,
			},
			wantLen:      1,
			wantDate1Len: [3]int{1, 1, 1},
		},
		{
			name: "group concerts across multiple dates preserving order",
			args: args{
				concerts: []*entity.Concert{
					{LocalDate: date1, Venue: &entity.Venue{AdminArea: &tokyoLevel1, Coordinates: tokyoCoords}},
					{LocalDate: date2, Venue: &entity.Venue{AdminArea: &osakaLevel1, Coordinates: osakaCoords}},
				},
				home: tokyoHome,
			},
			wantLen: 2,
		},
		{
			name: "classify all concerts as away when home is nil",
			args: args{
				concerts: []*entity.Concert{
					{LocalDate: date1, Venue: &entity.Venue{AdminArea: &tokyoLevel1, Coordinates: tokyoCoords}},
					{LocalDate: date1, Venue: &entity.Venue{AdminArea: &osakaLevel1, Coordinates: osakaCoords}},
				},
				home: nil,
			},
			wantLen:      1,
			wantDate1Len: [3]int{0, 0, 2},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := entity.GroupByDateAndProximity(tt.args.concerts, tt.args.home)

			if tt.wantLen == 0 {
				assert.Nil(t, got)
				return
			}

			assert.Len(t, got, tt.wantLen)

			if tt.wantDate1Len != [3]int{} {
				g := got[0]
				assert.Len(t, g.Home, tt.wantDate1Len[0])
				assert.Len(t, g.Nearby, tt.wantDate1Len[1])
				assert.Len(t, g.Away, tt.wantDate1Len[2])
			}
		})
	}
}

func TestDiscoveredSeries_ToConcert(t *testing.T) {
	t.Parallel()

	localDate := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	startTime := tod(19, 0)
	openTime := tod(18, 0)
	adminArea := "JP-13"

	tests := []struct {
		name      string
		series    *entity.DiscoveredSeries
		ev        *entity.DiscoveredEvent
		artistID  string
		seriesID  string
		eventID   string
		venueID   string
		wantCheck func(t *testing.T, got *entity.Concert)
	}{
		{
			name: "maps all fields including optional times",
			series: &entity.DiscoveredSeries{
				Title:     "Live Show",
				Type:      entity.SeriesTypeSingle,
				SourceURL: "https://example.com/live",
			},
			ev: &entity.DiscoveredEvent{
				ListedVenueName: "Zepp Tokyo",
				AdminArea:       &adminArea,
				LocalDate:       localDate,
				StartTime:       startTime,
				OpenTime:        openTime,
			},
			artistID: "artist-1",
			seriesID: "series-1",
			eventID:  "event-1",
			venueID:  "venue-1",
			wantCheck: func(t *testing.T, got *entity.Concert) {
				t.Helper()
				require.Len(t, got.Artists, 1)
				assert.Equal(t, "artist-1", got.Artists[0].ID)
				assert.Equal(t, "event-1", got.ID)
				assert.Equal(t, "series-1", got.SeriesID)
				assert.Equal(t, "venue-1", got.VenueID)
				require.NotNil(t, got.Series)
				assert.Equal(t, "series-1", got.Series.ID)
				assert.Equal(t, "Live Show", got.Series.Title)
				assert.Equal(t, entity.SeriesTypeSingle, got.Series.Type)
				assert.Equal(t, "Zepp Tokyo", *got.ListedVenueName)
				assert.Equal(t, localDate, got.LocalDate)
				assert.Equal(t, startTime, got.StartTime)
				assert.Equal(t, openTime, got.OpenTime)
				assert.Equal(t, "https://example.com/live", got.Series.SourceURL)
			},
		},
		{
			name: "maps zero optional times to nil",
			series: &entity.DiscoveredSeries{
				Title:     "Minimal Show",
				Type:      entity.SeriesTypeSingle,
				SourceURL: "https://example.com",
			},
			ev: &entity.DiscoveredEvent{
				ListedVenueName: "Some Venue",
				LocalDate:       localDate,
				// StartTime and OpenTime are zero — nil times must stay nil.
			},
			artistID: "artist-2",
			seriesID: "",
			eventID:  "",
			venueID:  "",
			wantCheck: func(t *testing.T, got *entity.Concert) {
				t.Helper()
				require.Len(t, got.Artists, 1)
				assert.Equal(t, "artist-2", got.Artists[0].ID)
				assert.Empty(t, got.ID)
				assert.Empty(t, got.VenueID)
				assert.Nil(t, got.StartTime)
				assert.Nil(t, got.OpenTime)
				require.NotNil(t, got.Series)
				assert.Equal(t, "Minimal Show", got.Series.Title)
			},
		},
		{
			name: "distinct outputs for different IDs",
			series: &entity.DiscoveredSeries{
				Title:     "Same Show",
				Type:      entity.SeriesTypeSingle,
				SourceURL: "https://example.com",
			},
			ev: &entity.DiscoveredEvent{
				ListedVenueName: "Same Venue",
				LocalDate:       localDate,
			},
			artistID: "artist-A",
			seriesID: "series-A",
			eventID:  "event-A",
			venueID:  "venue-A",
			wantCheck: func(t *testing.T, got *entity.Concert) {
				t.Helper()
				require.Len(t, got.Artists, 1)
				assert.Equal(t, "artist-A", got.Artists[0].ID)
				assert.Equal(t, "event-A", got.ID)
				assert.Equal(t, "series-A", got.SeriesID)
				assert.Equal(t, "venue-A", got.VenueID)
			},
		},
		{
			name: "ListedVenueName is an independent copy",
			series: &entity.DiscoveredSeries{
				Title:     "Copy Test",
				Type:      entity.SeriesTypeSingle,
				SourceURL: "https://example.com",
			},
			ev: &entity.DiscoveredEvent{
				ListedVenueName: "Original Venue",
				LocalDate:       localDate,
			},
			artistID: "artist-3",
			seriesID: "series-3",
			eventID:  "event-3",
			venueID:  "venue-3",
			wantCheck: func(t *testing.T, got *entity.Concert) {
				t.Helper()
				require.NotNil(t, got.ListedVenueName)
				assert.Equal(t, "Original Venue", *got.ListedVenueName)
			},
		},
		{
			name: "tour series type is preserved on the embedded Series",
			series: &entity.DiscoveredSeries{
				Title:     "Summer Tour 2026",
				Type:      entity.SeriesTypeTour,
				SourceURL: "https://example.com/tour",
			},
			ev: &entity.DiscoveredEvent{
				ListedVenueName: "Zepp Osaka",
				LocalDate:       localDate,
			},
			artistID: "artist-T",
			seriesID: "series-T",
			eventID:  "event-T",
			venueID:  "venue-T",
			wantCheck: func(t *testing.T, got *entity.Concert) {
				t.Helper()
				require.NotNil(t, got.Series)
				assert.Equal(t, entity.SeriesTypeTour, got.Series.Type)
				assert.Equal(t, "Summer Tour 2026", got.Series.Title)
				assert.Equal(t, "https://example.com/tour", got.Series.SourceURL)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := tt.series.ToConcert(tt.ev, tt.artistID, tt.seriesID, tt.eventID, tt.venueID)
			require.NotNil(t, got)
			tt.wantCheck(t, got)
		})
	}
}

// makeSeries is a convenience helper that builds a []*entity.DiscoveredSeries
// from a slice of (title, events) pairs, using SeriesTypeSingle and an empty
// SourceURL. Tests that need specific types or URLs construct the struct inline.
func makeSeries(title string, evs ...*entity.DiscoveredEvent) *entity.DiscoveredSeries {
	return &entity.DiscoveredSeries{
		Title:  title,
		Type:   entity.SeriesTypeSingle,
		Events: evs,
	}
}

func makeEvent(date time.Time, venue string) *entity.DiscoveredEvent {
	return &entity.DiscoveredEvent{LocalDate: date, ListedVenueName: venue}
}

// startingAt returns an existing Concert at the venue with a known start time.
func startingAt(date time.Time, venue string, start *entity.TimeOfDay) *entity.Concert {
	return &entity.Concert{LocalDate: date, ListedVenueName: &venue, StartTime: start}
}

// tod returns the wall-clock time of day h:m as an optional value.
func tod(h, m int) *entity.TimeOfDay { return &entity.TimeOfDay{Hour: h, Minute: m} }

func TestFilterNewSeries(t *testing.T) {
	t.Parallel()

	date1 := time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC)
	date2 := time.Date(2026, 3, 17, 0, 0, 0, 0, time.UTC)
	date3 := time.Date(2026, 3, 16, 0, 0, 0, 0, time.UTC)

	ev1 := makeEvent(date1, "Zepp Tokyo")
	ev2 := makeEvent(date2, "Zepp Osaka")
	ev3 := makeEvent(date3, "Zepp Nagoya")
	// ev1Drift duplicates ev1 on the (date, venue) dedup key (same date, same venue name).
	ev1Drift := &entity.DiscoveredEvent{LocalDate: date1, ListedVenueName: "Zepp Tokyo"}

	// Existing concerts carry ListedVenueName so the (date, venue) dedup key can
	// match them. The previous date-only key did not need it.
	zeppTokyo := "Zepp Tokyo"
	zeppOsaka := "Zepp Osaka"
	existing1 := &entity.Concert{LocalDate: date1, ListedVenueName: &zeppTokyo}
	existing2 := &entity.Concert{LocalDate: date2, ListedVenueName: &zeppOsaka}

	type args struct {
		series   []*entity.DiscoveredSeries
		existing []*entity.Concert
	}
	tests := []struct {
		name string
		args args
		// wantEventVenues is a flat list of expected ListedVenueName values across
		// all returned series, in the order they appear series-by-series, event-by-
		// event. nil means the function must return nil.
		wantEventVenues []string
		wantNil         bool
	}{
		{
			name: "return nil when series is nil",
			args: args{
				series:   nil,
				existing: []*entity.Concert{existing1},
			},
			wantNil: true,
		},
		{
			name: "return nil when series is empty",
			args: args{
				series:   []*entity.DiscoveredSeries{},
				existing: []*entity.Concert{existing1},
			},
			wantNil: true,
		},
		{
			name: "return all events when existing is empty",
			args: args{
				series:   []*entity.DiscoveredSeries{makeSeries("Live A", ev1, ev2, ev3)},
				existing: []*entity.Concert{},
			},
			wantEventVenues: []string{"Zepp Tokyo", "Zepp Osaka", "Zepp Nagoya"},
		},
		{
			name: "return nil when all events conflict with existing",
			args: args{
				series:   []*entity.DiscoveredSeries{makeSeries("Live AB", ev1, ev2)},
				existing: []*entity.Concert{existing1, existing2},
			},
			wantNil: true,
		},
		{
			name: "return only non-conflicting events within a series",
			args: args{
				series:   []*entity.DiscoveredSeries{makeSeries("Tour", ev1, ev2, ev3)},
				existing: []*entity.Concert{existing1},
			},
			wantEventVenues: []string{"Zepp Osaka", "Zepp Nagoya"},
		},
		{
			name: "deduplicate within-batch same-date-and-venue events across two series entries",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("First", ev1),
					makeSeries("Dupe", ev1Drift),
				},
				existing: []*entity.Concert{},
			},
			// Only the first occurrence (ev1 in "First") survives.
			wantEventVenues: []string{"Zepp Tokyo"},
		},
		{
			// @spec components/entity/discovered-series/filter-new-series "Duplicate within the batch"
			name: "deduplicate within-batch same-date-and-venue events within one series",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("Tour", ev1, ev1Drift),
				},
				existing: []*entity.Concert{},
			},
			wantEventVenues: []string{"Zepp Tokyo"},
		},
		{
			name: "return nil when within-batch same-venue duplicate conflicts with existing",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("Tour", ev1, ev1Drift),
				},
				existing: []*entity.Concert{existing1},
			},
			wantNil: true,
		},
		{
			name: "same date at a different venue is NOT deduped (matches new natural key)",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("Festival B", makeEvent(date1, "Tokyo Dome")),
				},
				existing: []*entity.Concert{existing1},
			},
			wantEventVenues: []string{"Tokyo Dome"},
		},
		{
			// @spec components/entity/discovered-series/filter-new-series "Venue name drift"
			name: "a discovered bare venue name is deduped against an existing admin-area-prefixed name",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("Drifted", makeEvent(date1, "フェスティバルホール")),
				},
				existing: []*entity.Concert{
					{LocalDate: date1, ListedVenueName: func() *string { s := "大阪・フェスティバルホール"; return &s }()},
				},
			},
			wantNil: true,
		},
		{
			name: "venue-name drift against existing is deduped (admin-area prefix)",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("Drifted", makeEvent(date1, "大阪・フェスティバルホール")),
				},
				existing: []*entity.Concert{
					{LocalDate: date1, ListedVenueName: func() *string { s := "フェスティバルホール"; return &s }()},
				},
			},
			wantNil: true,
		},
		{
			// @spec components/entity/discovered-series/filter-new-series "Letter case and spacing differ"
			name: "letter case and spacing drift against existing is deduped",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("Drifted", makeEvent(date1, "ZEPP HANEDA")),
				},
				existing: []*entity.Concert{
					{LocalDate: date1, ListedVenueName: func() *string { s := "Zepp Haneda"; return &s }()},
				},
			},
			wantNil: true,
		},
		{
			name: "genuinely different venue on the same date stays distinct",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("Different", makeEvent(date1, "大阪城ホール")),
				},
				existing: []*entity.Concert{
					{LocalDate: date1, ListedVenueName: func() *string { s := "フェスティバルホール"; return &s }()},
				},
			},
			wantEventVenues: []string{"大阪城ホール"},
		},
		{
			name: "within-batch venue-name drift is deduped (performance prefix)",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("Tour",
						makeEvent(date1, "フェスティバルホール"),
						makeEvent(date1, "大阪公演 ＠フェスティバルホール"),
					),
				},
				existing: []*entity.Concert{},
			},
			wantEventVenues: []string{"フェスティバルホール"},
		},
		{
			// @spec components/entity/discovered-series/filter-new-series "Same wall-clock start"
			name: "the same wall-clock start is deduped however it is stored",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("Tour", &entity.DiscoveredEvent{
						LocalDate:       date1,
						ListedVenueName: "Zepp Tokyo",
						StartTime:       tod(18, 0),
					}),
				},
				existing: []*entity.Concert{startingAt(date1, zeppTokyo, tod(18, 0))},
			},
			wantNil: true,
		},
		{
			// @spec components/entity/discovered-series/filter-new-series "Unknown start next to a known start"
			name: "unknown-start event dropped next to an existing event with a known start",
			args: args{
				series:   []*entity.DiscoveredSeries{makeSeries("Tour", makeEvent(date1, zeppTokyo))},
				existing: []*entity.Concert{startingAt(date1, zeppTokyo, tod(18, 0))},
			},
			wantNil: true,
		},
		{
			// @spec components/entity/discovered-series/filter-new-series "Matinee next to an evening show"
			name: "matinee kept next to an existing evening show",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("Tour", &entity.DiscoveredEvent{
						LocalDate:       date1,
						ListedVenueName: "Zepp Tokyo",
						StartTime:       tod(13, 0),
					}),
				},
				existing: []*entity.Concert{startingAt(date1, zeppTokyo, tod(18, 0))},
			},
			wantEventVenues: []string{"Zepp Tokyo"},
		},
		{
			// @spec components/entity/discovered-series/filter-new-series "Same date, different venue"
			name: "two discovered events on one date at different venues are both kept",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("Two venues", makeEvent(date1, "Zepp Tokyo"), makeEvent(date1, "Zepp Osaka")),
				},
				existing: []*entity.Concert{},
			},
			wantEventVenues: []string{"Zepp Tokyo", "Zepp Osaka"},
		},
		{
			// @spec components/entity/discovered-series/filter-new-series "Legacy concert without listed name"
			name: "an existing concert without a listed venue name drops nothing",
			args: args{
				series:   []*entity.DiscoveredSeries{makeSeries("Tour", ev1)},
				existing: []*entity.Concert{{LocalDate: date1}},
			},
			wantEventVenues: []string{"Zepp Tokyo"},
		},
		{
			name: "preserve original order of events and series",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("Tour", ev1, ev2, ev3),
				},
				existing: []*entity.Concert{},
			},
			wantEventVenues: []string{"Zepp Tokyo", "Zepp Osaka", "Zepp Nagoya"},
		},
		{
			name: "return all events when existing is nil",
			args: args{
				series:   []*entity.DiscoveredSeries{makeSeries("Live", ev1, ev2)},
				existing: nil,
			},
			wantEventVenues: []string{"Zepp Tokyo", "Zepp Osaka"},
		},
		{
			name: "blank listed-venue-name events are dropped entirely",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("TBA Tour",
						makeEvent(date1, ""),
						makeEvent(date2, "Zepp Nagoya"),
					),
				},
				existing: []*entity.Concert{},
			},
			// The blank-venue event is dropped; only the real venue survives.
			wantEventVenues: []string{"Zepp Nagoya"},
		},
		{
			name: "series with only blank-venue events is dropped entirely",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("All TBA", makeEvent(date1, "")),
				},
				existing: []*entity.Concert{},
			},
			wantNil: true,
		},
		{
			name: "unknown-start event dropped when anything is already known at that (date,venue)",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("Tour", &entity.DiscoveredEvent{
						LocalDate:       date1,
						ListedVenueName: "Zepp Tokyo",
						// StartTime zero → unknown
					}),
				},
				existing: []*entity.Concert{existing1}, // existing1 has no StartTime → StartKey ""
			},
			// Both sides are unknown-start — the batch event is redundant (len(seen[k])>0).
			wantNil: true,
		},
		{
			// @spec components/entity/discovered-series/filter-new-series "Start time announced later"
			name: "known-start event kept when only unknown-start existing row exists",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("Tour", &entity.DiscoveredEvent{
						LocalDate:       date1,
						ListedVenueName: "Zepp Tokyo",
						StartTime:       tod(19, 0),
					}),
				},
				// existing1 has nil StartTime → StartKey "" (unknown).
				existing: []*entity.Concert{existing1},
			},
			// Known start must not be absorbed by an unknown-start existing row.
			wantEventVenues: []string{"Zepp Tokyo"},
		},
		{
			name: "two differing known start times on same date/venue kept as distinct shows",
			args: args{
				series: []*entity.DiscoveredSeries{
					makeSeries("2-show day",
						&entity.DiscoveredEvent{
							LocalDate:       date1,
							ListedVenueName: "Zepp Tokyo",
							StartTime:       tod(14, 0),
						},
						&entity.DiscoveredEvent{
							LocalDate:       date1,
							ListedVenueName: "Zepp Tokyo",
							StartTime:       tod(19, 0),
						},
					),
				},
				existing: []*entity.Concert{},
			},
			// Both matinee and evening shows survive.
			wantEventVenues: []string{"Zepp Tokyo", "Zepp Tokyo"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := entity.FilterNewSeries(tt.args.series, tt.args.existing)

			if tt.wantNil {
				assert.Nil(t, got)
				return
			}

			require.NotNil(t, got)
			var gotVenues []string
			for _, s := range got {
				for _, ev := range s.Events {
					gotVenues = append(gotVenues, ev.ListedVenueName)
				}
			}
			assert.Equal(t, tt.wantEventVenues, gotVenues)
		})
	}
}

func TestDiscoveredEvent_JSONSerialization(t *testing.T) {
	t.Parallel()

	localDate := time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC)
	startTime := tod(19, 0)
	adminArea := "JP-13"

	tests := []struct {
		name           string
		ev             *entity.DiscoveredEvent
		wantKeys       []string
		wantAbsentKeys []string
	}{
		{
			name: "omit zero optional fields",
			ev: &entity.DiscoveredEvent{
				ListedVenueName: "Zepp Tokyo",
				AdminArea:       nil,
				LocalDate:       localDate,
				// StartTime and OpenTime are zero — omitzero should suppress them.
			},
			wantKeys:       []string{"listed_venue_name", "local_date"},
			wantAbsentKeys: []string{"admin_area", "start_time", "open_time"},
		},
		{
			name: "include all populated fields",
			ev: &entity.DiscoveredEvent{
				ListedVenueName: "Zepp Tokyo",
				AdminArea:       &adminArea,
				LocalDate:       localDate,
				StartTime:       startTime,
				OpenTime:        startTime,
			},
			wantKeys:       []string{"listed_venue_name", "admin_area", "local_date", "start_time", "open_time"},
			wantAbsentKeys: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			data, err := json.Marshal(tt.ev)
			assert.NoError(t, err)

			var m map[string]any
			assert.NoError(t, json.Unmarshal(data, &m))

			for _, key := range tt.wantKeys {
				assert.Contains(t, m, key, "expected key %q in JSON", key)
			}
			for _, key := range tt.wantAbsentKeys {
				assert.NotContains(t, m, key, "unexpected key %q in JSON", key)
			}
		})
	}
}

func TestDiscoveredSeries_JSONSerialization(t *testing.T) {
	t.Parallel()

	localDate := time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name           string
		series         *entity.DiscoveredSeries
		wantKeys       []string
		wantAbsentKeys []string
	}{
		{
			name: "omit empty source_url",
			series: &entity.DiscoveredSeries{
				Title:  "Live Show",
				Type:   entity.SeriesTypeSingle,
				Events: []*entity.DiscoveredEvent{{ListedVenueName: "Zepp Tokyo", LocalDate: localDate}},
				// SourceURL is empty — omitempty should suppress it.
			},
			wantKeys:       []string{"title", "type", "events"},
			wantAbsentKeys: []string{"source_url"},
		},
		{
			name: "include source_url when present",
			series: &entity.DiscoveredSeries{
				Title:     "Summer Tour",
				Type:      entity.SeriesTypeTour,
				SourceURL: "https://example.com/tour",
				Events:    []*entity.DiscoveredEvent{{ListedVenueName: "Zepp Tokyo", LocalDate: localDate}},
			},
			wantKeys:       []string{"title", "type", "source_url", "events"},
			wantAbsentKeys: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			data, err := json.Marshal(tt.series)
			assert.NoError(t, err)

			var m map[string]any
			assert.NoError(t, json.Unmarshal(data, &m))

			for _, key := range tt.wantKeys {
				assert.Contains(t, m, key, "expected key %q in JSON", key)
			}
			for _, key := range tt.wantAbsentKeys {
				assert.NotContains(t, m, key, "unexpected key %q in JSON", key)
			}
		})
	}
}

func TestConcert_PublishStateAndVisibility(t *testing.T) {
	t.Parallel()

	public := firstPartySeries(entity.SeriesVisibilityPublic)
	concertOf := func(series *entity.Series, state entity.PublishState) *entity.Concert {
		return &entity.Concert{Event: *eventAt(testVenueA, nil, new(state)), Series: series}
	}
	// visible is whether fans see the concert: its Event is publicly visible
	// under its Series.
	visible := func(c *entity.Concert) bool { return c.IsPubliclyVisible(c.Series) }

	t.Run("carry the CANCELLED state of its event in a published tour", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/concert "Cancelled date of a published tour"
		c := concertOf(public, entity.PublishStateCancelled)
		assert.True(t, c.HasPublishState(entity.PublishStateCancelled))
	})

	t.Run("hide a concert of an UNLISTED organizer series", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/concert "Concert of an unlisted Organizer series"
		c := concertOf(firstPartySeries(entity.SeriesVisibilityUnlisted), entity.PublishStatePublished)
		assert.False(t, visible(c))
	})

	t.Run("hide the CANCELLED date of a PUBLIC series and show its PUBLISHED date", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/concert "Cancelled date of a public series"
		assert.False(t, visible(concertOf(public, entity.PublishStateCancelled)))
		assert.True(t, visible(concertOf(public, entity.PublishStatePublished)))
	})
}

func TestListedVenueKeyAndSameListedVenue(t *testing.T) {
	t.Parallel()

	assert.Equal(t, entity.ListedVenueKey("渋谷CLUB QUATTRO"), entity.ListedVenueKey("渋谷 CLUB QUATTRO"), "whitespace is ignored")
	assert.Equal(t, entity.ListedVenueKey("Zepp Haneda"), entity.ListedVenueKey("ZEPP HANEDA"), "Latin letter case is ignored")
	assert.Equal(t, entity.ListedVenueKey("東京文化会館・大ホール"), entity.ListedVenueKey("東京文化会館･大ホール"), "middle dot variants are ignored")
	assert.Equal(t, entity.ListedVenueKey("大阪・フェスティバルホール"), entity.ListedVenueKey("フェスティバルホール"), "it starts from NormalizeVenueName")
	assert.NotEqual(t, entity.ListedVenueKey("Zepp Haneda"), entity.ListedVenueKey("Zepp Osaka"))
	assert.Empty(t, entity.ListedVenueKey("TBA"), "a venue not yet announced has no key")

	assert.True(t, entity.SameListedVenue("大阪・フェスティバルホール", "フェスティバルホール"))
	// @spec components/entity/venue "Spacing differs"
	assert.True(t, entity.SameListedVenue("渋谷CLUB QUATTRO", "渋谷 CLUB QUATTRO"))
	// @spec components/entity/venue "Letter case differs"
	assert.True(t, entity.SameListedVenue("Zepp Haneda", "ZEPP HANEDA"))
	// @spec components/entity/venue "Middle dot differs"
	assert.True(t, entity.SameListedVenue("東京文化会館・大ホール", "東京文化会館 大ホール"))
	// @spec components/entity/venue "Different venues"
	assert.False(t, entity.SameListedVenue("Zepp Haneda", "Zepp Namba"))
	assert.True(t, entity.SameListedVenue("TBA", ""), "two missing names are alike")

	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	assert.Equal(t, entity.DateVenueKey(day, "大阪・フェスティバルホール"), entity.DateVenueKey(day, "フェスティバルホール"))
	assert.Equal(t, entity.DateVenueKey(day, "Zepp Haneda"), entity.DateVenueKey(day, "ZEPP HANEDA"), "the date and venue key compares venues as SameListedVenue does")
	assert.NotEqual(t, entity.DateVenueKey(day, "A"), entity.DateVenueKey(day.AddDate(0, 0, 1), "A"))
}

func TestDiscoveredEvent_RepeatKeyAndHasPassedAt(t *testing.T) {
	t.Parallel()

	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	start := tod(18, 0)
	a := &entity.DiscoveredEvent{ListedVenueName: "Zepp Haneda", LocalDate: day, StartTime: start}

	assert.Equal(t, a.RepeatKey(), (&entity.DiscoveredEvent{ListedVenueName: "ZEPP  HANEDA", LocalDate: day, StartTime: start}).RepeatKey(), "the same show in another notation")
	assert.NotEqual(t, a.RepeatKey(), (&entity.DiscoveredEvent{ListedVenueName: "Zepp Haneda", LocalDate: day, StartTime: tod(21, 0)}).RepeatKey(), "a 2nd stage is another event")
	assert.Equal(t, (&entity.DiscoveredEvent{ListedVenueName: "A", LocalDate: day}).RepeatKey(), (&entity.DiscoveredEvent{ListedVenueName: "A", LocalDate: day}).RepeatKey(), "two with no start time are one")
	assert.NotEqual(t, a.RepeatKey(), (&entity.DiscoveredEvent{ListedVenueName: "Zepp Haneda", LocalDate: day}).RepeatKey(), "an unknown start time is no known one")

	// 23:30 UTC on 11-30 is already 12-01 at the venue (Japan time).
	at := time.Date(2026, 11, 30, 23, 30, 0, 0, time.UTC)
	tokyo := "Asia/Tokyo"
	onTheDay := &entity.DiscoveredEvent{LocalDate: day, TimeZone: &tokyo}
	assert.False(t, onTheDay.HasPassedAt(at), "the event's day is the venue's current day")
	assert.True(t, (&entity.DiscoveredEvent{LocalDate: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), TimeZone: &tokyo}).HasPassedAt(at), "the previous day has passed at the venue")
}

func TestDiscoveredSeries_ClassifyType(t *testing.T) {
	t.Parallel()

	ev := func(venue string) *entity.DiscoveredEvent { return &entity.DiscoveredEvent{ListedVenueName: venue} }
	tests := []struct {
		name   string
		events []*entity.DiscoveredEvent
		want   entity.SeriesType
	}{
		{"two venues", []*entity.DiscoveredEvent{ev("Zepp Haneda"), ev("Zepp Osaka")}, entity.SeriesTypeTour},
		{"several days at one venue", []*entity.DiscoveredEvent{ev("Zepp Haneda"), ev("ZEPP HANEDA"), ev("Zepp  Haneda")}, entity.SeriesTypeSingle},
		{"one venue and a venue not announced", []*entity.DiscoveredEvent{ev("Zepp Haneda"), ev("TBA")}, entity.SeriesTypeSingle},
		{"one show", []*entity.DiscoveredEvent{ev("Zepp Haneda")}, entity.SeriesTypeSingle},
		{"no event", nil, entity.SeriesTypeSingle},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := &entity.DiscoveredSeries{Type: entity.SeriesTypeTour, Events: tt.events}
			s.ClassifyType()
			assert.Equal(t, tt.want, s.Type)
		})
	}
}

func TestConcert_NaturalKeyAndDedup(t *testing.T) {
	t.Parallel()

	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	start := tod(18, 0)
	concert := func(id, venue string, start *entity.TimeOfDay) *entity.Concert {
		return &entity.Concert{ID: id, VenueID: venue, LocalDate: day, StartTime: start}
	}
	a, dupOfA := concert("a", "v1", start), concert("dup", "v1", start)
	otherVenue, otherStage := concert("b", "v2", start), concert("c", "v1", tod(21, 0))
	unknown, unknownAgain := concert("u", "v1", nil), concert("u2", "v1", nil)

	kept, dropped := entity.DedupByNaturalKey([]*entity.Concert{a, nil, dupOfA, otherVenue, otherStage, unknown, unknownAgain})

	assert.Equal(t, []*entity.Concert{a, otherVenue, otherStage, unknown}, kept, "the first of each natural key stays; an unknown start keys as one")
	assert.Equal(t, []*entity.Concert{dupOfA, unknownAgain}, dropped)
	assert.NotEqual(t, a.NaturalKey(), unknown.NaturalKey(), "an unknown start time is no known one")
}

func TestNotifiableEventIDs(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []string{"new", "cohead"}, entity.NotifiableEventIDs([]string{"new"}, []string{"new", "cohead"}),
		"a new event is in both sets and is listed once; a co-headliner on an existing event only in the second")
	assert.Empty(t, entity.NotifiableEventIDs(nil, nil), "a re-delivery has nothing to tell")
	assert.Equal(t, []string{"a", "b"}, entity.NotifiableEventIDs([]string{"a", "b"}, nil))
}

func TestEvent_MergeDiscovered(t *testing.T) {
	t.Parallel()

	start := tod(18, 0)
	openA, openB := tod(17, 0), tod(16, 0)

	gotStart, gotOpen := (&entity.Event{StartTime: start, OpenTime: openA}).MergeDiscovered(&entity.Event{StartTime: start, OpenTime: openB})
	assert.Equal(t, start, gotStart)
	assert.Equal(t, openA, gotOpen, "a known open time is never replaced")

	_, gotOpen = (&entity.Event{StartTime: start}).MergeDiscovered(&entity.Event{StartTime: start, OpenTime: openB})
	assert.Equal(t, openB, gotOpen, "an unknown open time is filled")

	gotStart, gotOpen = (&entity.Event{}).MergeDiscovered(&entity.Event{})
	assert.Nil(t, gotStart)
	assert.Nil(t, gotOpen)
}

func TestDropPending(t *testing.T) {
	t.Parallel()

	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	event := func(date time.Time, venue string, start *entity.TimeOfDay) *entity.DiscoveredEvent {
		return &entity.DiscoveredEvent{LocalDate: date, ListedVenueName: venue, StartTime: start}
	}
	pending := []entity.ConcertCandidateDedupKey{{LocalDate: day, ListedVenueName: "ZEPP HANEDA"}}

	t.Run("drops an event pending at its date and venue whatever its start time", func(t *testing.T) {
		t.Parallel()
		series := []*entity.DiscoveredSeries{
			{Title: "Tour", Events: []*entity.DiscoveredEvent{
				event(day, "Zepp Haneda", tod(18, 0)),
				event(day, "Zepp Namba", tod(18, 0)),
			}},
		}

		got := entity.DropPending(series, pending)

		require.Len(t, got, 1)
		require.Len(t, got[0].Events, 1)
		assert.Equal(t, "Zepp Namba", got[0].Events[0].ListedVenueName)
	})

	t.Run("removes a series left with no events", func(t *testing.T) {
		t.Parallel()
		series := []*entity.DiscoveredSeries{
			{Title: "Gone", Events: []*entity.DiscoveredEvent{event(day, "Zepp Haneda", nil)}},
			{Title: "Kept", Events: []*entity.DiscoveredEvent{event(day.AddDate(0, 0, 1), "Zepp Haneda", nil)}},
		}

		got := entity.DropPending(series, pending)

		require.Len(t, got, 1)
		assert.Equal(t, "Kept", got[0].Title)
	})

	t.Run("returns the series as they are when nothing is pending", func(t *testing.T) {
		t.Parallel()
		series := []*entity.DiscoveredSeries{{Title: "Tour", Events: []*entity.DiscoveredEvent{event(day, "Zepp Haneda", nil)}}}

		assert.Equal(t, series, entity.DropPending(series, nil))
	})
}

func TestFilterNewSeries_BothShowsOfADay(t *testing.T) {
	t.Parallel()
	// @spec components/entity/discovered-series/filter-new-series "Both shows of a day listed"
	date := time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC)
	matinee := &entity.DiscoveredEvent{LocalDate: date, ListedVenueName: "Zepp Tokyo", StartTime: tod(13, 0)}
	evening := &entity.DiscoveredEvent{LocalDate: date, ListedVenueName: "Zepp Tokyo", StartTime: tod(18, 0)}

	got := entity.FilterNewSeries(
		[]*entity.DiscoveredSeries{{Title: "Day", Events: []*entity.DiscoveredEvent{matinee, evening}}},
		[]*entity.Concert{startingAt(date, "Zepp Tokyo", tod(13, 0))})

	require.Len(t, got, 1)
	assert.Equal(t, []*entity.DiscoveredEvent{matinee, evening}, got[0].Events)
}
