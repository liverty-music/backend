package usecase_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/stretchr/testify/assert"
)

// stored is a stored event for the decision table: id, venue, start ("" for
// unknown), listed name, other listed names, publish state ("" for none) and
// performers.
func stored(id, venue, start, listed string, others []string, state string, artists ...string) *entity.Concert {
	c := &entity.Concert{ID: id, VenueID: venue, LocalDate: sameConcertDate, OtherListedVenueNames: others}
	if start != "" {
		var h, m int
		if _, err := fmt.Sscanf(start, "%d:%d", &h, &m); err != nil {
			panic(err)
		}
		c.StartTime = todAt(h, m)
		c.OwnStartTime = c.StartTime
	}
	if listed != "" {
		c.ListedVenueName = &listed
	}
	if state != "" {
		s := entity.PublishState(state)
		c.PublishState = &s
	}
	for _, a := range artists {
		c.Artists = append(c.Artists, &entity.Artist{ID: a})
	}
	return c
}

var sameConcertDate = time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)

// TestDecideFoundEvent has one row per branch of the decision.
func TestDecideFoundEvent(t *testing.T) {
	t.Parallel()

	const (
		a, b   = "artist-a", "artist-b"
		venue  = "venue-v"
		other  = "venue-w"
		kyoJa  = "京セラドーム大阪"
		kyoEn  = "Kyocera Dome Osaka"
		zeppHa = "Zepp Haneda(TOKYO)"
	)
	at17, at18, at13, at19 := todAt(17, 0), todAt(18, 0), todAt(13, 0), todAt(19, 0)
	found := func(name string, start *entity.TimeOfDay) usecase.FoundEvent {
		return usecase.FoundEvent{ArtistID: a, ListedVenueName: name, VenueID: venue, LocalDate: sameConcertDate, StartTime: start}
	}

	// listing adds an event the same search listed for the Artist.
	listing := func(f usecase.FoundEvent, name string, start *entity.TimeOfDay) usecase.FoundEvent {
		f.Listing = append(f.Listing, &entity.DiscoveredEvent{ListedVenueName: name, LocalDate: sameConcertDate, StartTime: start})
		return f
	}
	// prepared is an event only its Organizer knows, as the finds return it.
	prepared := func(id, venueID, start, name, artistID string) *entity.Concert {
		c := stored(id, venueID, start, name, nil, "DRAFT", artistID)
		c.OutsideCatalog = true
		c.OwnStartTime = nil
		c.Draft = &entity.EventDraft{ArtistIDs: []string{artistID}}
		return c
	}
	drafted := func(c *entity.Concert, artistID string) *entity.Concert {
		c.Draft = &entity.EventDraft{ArtistIDs: []string{artistID}}
		return c
	}
	// alsoShows gives the event a start time fans see beside the identifying
	// one its EventDraft gives it.
	alsoShows := func(c *entity.Concert, own *entity.TimeOfDay) *entity.Concert {
		c.OwnStartTime = own
		return c
	}
	hidden := func(c *entity.Concert) *entity.Concert {
		c.OwnStartTime = nil
		return c
	}

	tests := []struct {
		name         string
		found        usecase.FoundEvent
		artistEvents []*entity.Concert
		venueEvents  []*entity.Concert
		claimed      map[string]*entity.TimeOfDay
		wantOutcome  string
		wantEvent    string
	}{
		{
			name:        "own event, same start, listed under the name: nothing",
			found:       found(kyoEn, at17),
			venueEvents: []*entity.Concert{stored("e1", venue, "17:00", kyoJa, []string{kyoEn}, "", a)},
			wantOutcome: "nothing", wantEvent: "e1",
		},
		{
			name:        "own event, both unknown, listed under the name: nothing",
			found:       found(kyoJa, nil),
			venueEvents: []*entity.Concert{stored("e1", venue, "", kyoJa, nil, "", a)},
			wantOutcome: "nothing", wantEvent: "e1",
		},
		{
			name:        "unknown found start, own timed event listed under the name: nothing",
			found:       found(zeppHa, nil),
			venueEvents: []*entity.Concert{stored("e1", venue, "18:00", zeppHa, nil, "", a)},
			wantOutcome: "nothing", wantEvent: "e1",
		},
		{
			name:        "unknown found start, own timed event under another name: stage",
			found:       found(kyoEn, nil),
			venueEvents: []*entity.Concert{stored("e1", venue, "17:00", kyoJa, nil, "", a)},
			wantOutcome: "stage", wantEvent: "e1",
		},
		{
			name:        "own event, same start, under another name: stage",
			found:       found(kyoEn, at17),
			venueEvents: []*entity.Concert{stored("e1", venue, "17:00", kyoJa, nil, "", a)},
			wantOutcome: "stage", wantEvent: "e1",
		},
		{
			name:        "own unknown-start event under another name: fill",
			found:       found(kyoJa, at17),
			venueEvents: []*entity.Concert{stored("e1", venue, "", kyoEn, nil, "", a)},
			wantOutcome: "fill", wantEvent: "e1",
		},
		{
			name:        "own unknown-start event is an Organizer's under another name: stage, not fill",
			found:       found(zeppHa, at18),
			venueEvents: []*entity.Concert{stored("e1", venue, "", "羽田", nil, "PUBLISHED", a)},
			wantOutcome: "stage", wantEvent: "e1",
		},
		{
			name:        "own unknown-start Organizer's event listed under the name (kept by an admin): nothing",
			found:       found(kyoEn, at18),
			venueEvents: []*entity.Concert{stored("e1", venue, "", kyoJa, []string{kyoEn}, "PUBLISHED", a)},
			wantOutcome: "nothing", wantEvent: "e1",
		},
		{
			name:  "own unknown-start event already claimed by another time: stage, since it may be the show",
			found: found(zeppHa, at18),
			venueEvents: []*entity.Concert{
				stored("e3", venue, "", zeppHa, nil, "", a),
			},
			claimed:     map[string]*entity.TimeOfDay{"e3": todAt(11, 0)},
			wantOutcome: "stage", wantEvent: "e3",
		},
		{
			name:         "same Artist at another venue at the same time: stage",
			found:        found("クロコくんホール (旧 日本ガイシホール)", at18),
			artistEvents: []*entity.Concert{stored("e9", other, "18:00", "日本ガイシホール", nil, "", a)},
			wantOutcome:  "stage", wantEvent: "e9",
		},
		{
			name:         "own unknown-start event, but the same Artist at another venue at the found time: stage, not fill",
			found:        found(zeppHa, at18),
			artistEvents: []*entity.Concert{stored("e9", other, "18:00", "Arena", nil, "", a)},
			venueEvents:  []*entity.Concert{stored("e1", venue, "", zeppHa, nil, "", a)},
			wantOutcome:  "stage", wantEvent: "e9",
		},
		{
			name:         "same Artist at another venue at the same time on another date: a new event",
			found:        found("Hall", at18),
			artistEvents: []*entity.Concert{{ID: "e9", VenueID: other, LocalDate: sameConcertDate.AddDate(0, 0, 1), StartTime: at18}},
			wantOutcome:  "publish",
		},
		{
			// @spec components/usecase/concert/create-from-discovered "Start time changed"
			name:        "own event at another time the search did not list: stage",
			found:       found(zeppHa, at19),
			venueEvents: []*entity.Concert{stored("e1", venue, "17:00", zeppHa, nil, "", a)},
			wantOutcome: "stage", wantEvent: "e1",
		},
		{
			// @spec components/usecase/concert/create-from-discovered "Matinee and evening listed together"
			// @spec components/usecase/concert/create-from-discovered "Another start time than the artist's own Event"
			name:        "own event at another time the same search listed: publish",
			found:       listing(found(zeppHa, at18), zeppHa, at13),
			venueEvents: []*entity.Concert{stored("e1", venue, "13:00", zeppHa, nil, "", a)},
			wantOutcome: "publish",
		},
		{
			// @spec components/usecase/concert/create-from-discovered "Two halls on one day listed together"
			name:         "same Artist at another venue at a time the search listed: publish",
			found:        listing(found("Hall", at19), "Arena", at13),
			artistEvents: []*entity.Concert{stored("e9", other, "13:00", "Arena", nil, "", a)},
			wantOutcome:  "publish",
		},
		{
			name:         "same Artist at another venue the search did not list: stage",
			found:        found("Hall", at19),
			artistEvents: []*entity.Concert{stored("e9", other, "13:00", "Arena", nil, "", a)},
			wantOutcome:  "stage", wantEvent: "e9",
		},
		{
			// @spec components/usecase/concert/create-from-discovered "Same time at two halls listed together"
			name:         "same Artist at another venue at the same time, listed by the same search: stage",
			found:        listing(found("Hall", at19), "Arena", at19),
			artistEvents: []*entity.Concert{stored("e9", other, "19:00", "Arena", nil, "", a)},
			wantOutcome:  "stage", wantEvent: "e9",
		},
		{
			// @spec components/usecase/concert/create-from-discovered "Renamed hall without a start time"
			name:         "renamed hall without a start time: stage",
			found:        found("クロコくんホール", nil),
			artistEvents: []*entity.Concert{stored("e9", other, "18:30", "日本ガイシホール", nil, "", a)},
			wantOutcome:  "stage", wantEvent: "e9",
		},
		{
			// @spec components/usecase/concert/create-from-discovered "Another Artist's show at another time"
			name:        "another Artist's event at another time: stage",
			found:       found(zeppHa, at18),
			venueEvents: []*entity.Concert{stored("e2", venue, "13:00", zeppHa, nil, "", b)},
			wantOutcome: "stage", wantEvent: "e2",
		},
		{
			// @spec components/usecase/concert/create-from-discovered "Co-performer's search finds it"
			name:        "a prepared event of another Artist at the same time and name: store it there",
			found:       found("Zepp Haneda (TOKYO)", at18),
			venueEvents: []*entity.Concert{prepared("e5", venue, "18:00", zeppHa, b)},
			wantOutcome: "name", wantEvent: "e5",
		},
		{
			// @spec components/usecase/concert/create-from-discovered "Only the Organizer knows the start time"
			name:        "a prepared event of the Artist, found without a start time: store it there",
			found:       found(kyoEn, nil),
			venueEvents: []*entity.Concert{prepared("e5", venue, "18:00", zeppHa, a)},
			wantOutcome: "name", wantEvent: "e5",
		},
		{
			// @spec components/usecase/concert/create-from-discovered "Different start time"
			name:        "a prepared event of the Artist at another time: stage",
			found:       found(zeppHa, at17),
			venueEvents: []*entity.Concert{prepared("e5", venue, "18:00", zeppHa, a)},
			wantOutcome: "stage", wantEvent: "e5",
		},
		{
			name:        "a catalog event only whose EventDraft names the Artist: store it there",
			found:       found(zeppHa, at18),
			venueEvents: []*entity.Concert{drafted(stored("e2", venue, "18:00", zeppHa, nil, "", b), a)},
			wantOutcome: "name", wantEvent: "e2",
		},
		{
			// @spec components/usecase/concert/create-from-discovered "Another spelling of a known show"
			name:  "listing without a start time beside a known show keeps the prepared event private",
			found: found(kyoEn, nil),
			venueEvents: []*entity.Concert{
				stored("e1", venue, "13:00", kyoJa, nil, "", a),
				prepared("p1", venue, "18:00", "Hall", a),
			},
			wantOutcome: "stage", wantEvent: "e1",
		},
		{
			// @spec components/usecase/concert/create-from-discovered "Time of another Artist's show"
			name:  "time of another Artist's show is not filled onto an event prepared at another time",
			found: found(zeppHa, at13),
			venueEvents: []*entity.Concert{
				alsoShows(stored("e1", venue, "18:00", zeppHa, nil, "", a), nil),
				stored("e2", venue, "13:00", zeppHa, nil, "", "artist-b"),
			},
			wantOutcome: "stage", wantEvent: "e2",
		},
		{
			// The Event lists 18:00 and its EventDraft says 19:00: a listing
			// at 18:00 is the show fans already see.
			name:        "own event whose EventDraft moved the start, listed again at the former time: nothing",
			found:       found(zeppHa, at18),
			venueEvents: []*entity.Concert{alsoShows(stored("e1", venue, "19:00", zeppHa, nil, "", a), at18)},
			wantOutcome: "nothing", wantEvent: "e1",
		},
		{
			// @spec components/usecase/concert/create-from-discovered "Start time only the Organizer knew is announced"
			name:        "own event whose start time only its EventDraft knows: fill",
			found:       found(zeppHa, at18),
			venueEvents: []*entity.Concert{hidden(stored("e1", venue, "18:00", zeppHa, nil, "", a))},
			wantOutcome: "fill", wantEvent: "e1",
		},
		{
			name:        "another Artist's event, same known start, same name: add performer",
			found:       found("Zepp Haneda (TOKYO)", at18),
			venueEvents: []*entity.Concert{stored("e2", venue, "18:00", zeppHa, nil, "", b)},
			wantOutcome: "add_performer", wantEvent: "e2",
		},
		{
			name:        "an Organizer's event at the same slot and name: stage",
			found:       found(zeppHa, at18),
			venueEvents: []*entity.Concert{stored("e2", venue, "18:00", zeppHa, nil, "PUBLISHED", b)},
			wantOutcome: "stage", wantEvent: "e2",
		},
		{
			name:        "another Artist's event, same start, another name: stage",
			found:       found(zeppHa, at18),
			venueEvents: []*entity.Concert{stored("e2", venue, "18:00", "羽田", nil, "", b)},
			wantOutcome: "stage", wantEvent: "e2",
		},
		{
			name:        "another Artist's event, both unknown: stage",
			found:       found(zeppHa, nil),
			venueEvents: []*entity.Concert{stored("e2", venue, "", zeppHa, nil, "", b)},
			wantOutcome: "stage", wantEvent: "e2",
		},
		{
			name:        "unknown found start next to another Artist's timed event: stage",
			found:       found(zeppHa, nil),
			venueEvents: []*entity.Concert{stored("e2", venue, "18:00", zeppHa, nil, "", b)},
			wantOutcome: "stage", wantEvent: "e2",
		},
		{
			// @spec components/usecase/concert/create-from-discovered "Known start next to an unknown-start event"
			name:        "known found start next to another Artist's unknown-start event: stage",
			found:       found(zeppHa, at18),
			venueEvents: []*entity.Concert{stored("e2", venue, "", zeppHa, nil, "", b)},
			wantOutcome: "stage", wantEvent: "e2",
		},
		{
			name:        "nothing at the venue and date: publish",
			found:       found(zeppHa, at13),
			wantOutcome: "publish",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			claimed := tt.claimed
			if claimed == nil {
				claimed = map[string]*entity.TimeOfDay{}
			}
			outcome, eventID := usecase.ExportedDecideFoundEvent(tt.found, tt.artistEvents, tt.venueEvents, claimed)
			assert.Equal(t, tt.wantOutcome, outcome)
			assert.Equal(t, tt.wantEvent, eventID)
		})
	}
}
