package usecase_test

import (
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/stretchr/testify/assert"
)

// TestDecideFoundEvent_ProductionPairs replays the pairs of Events production
// held on 2026-12-26 that share a Venue and date, or an Artist and date at two
// Venues (OpenSpec change keep-one-event-per-concert, design "Context"): the
// first of each pair is stored, and a later search lists only the second. None
// may be published beside the first; the real two-show days among them were
// listed together by one search, which is what publishes them.
func TestDecideFoundEvent_ProductionPairs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		date string
		// sameVenue says the two Events are at one Venue.
		sameVenue bool
		// sameArtist says one Artist performs at both.
		sameArtist  bool
		storedName  string
		storedStart *entity.TimeOfDay
		foundName   string
		foundStart  *entity.TimeOfDay
	}{
		{date: "2026-10-16", sameVenue: true, sameArtist: false, storedName: "Zepp Sapporo", storedStart: nil, foundName: "Zepp Sapporo", foundStart: todAt(19, 0)},
		{date: "2026-10-23", sameVenue: true, sameArtist: true, storedName: "The Terraza at Agua Caliente Casino Cathedral City", storedStart: todAt(20, 0), foundName: "Agua Caliente Cathedral City", foundStart: todAt(19, 0)},
		{date: "2026-10-28", sameVenue: true, sameArtist: false, storedName: "大阪城ホール", storedStart: todAt(18, 30), foundName: "大阪城ホール", foundStart: todAt(18, 0)},
		{date: "2026-11-01", sameVenue: true, sameArtist: true, storedName: "Zepp Sapporo", storedStart: todAt(19, 0), foundName: "Zepp Sapporo", foundStart: todAt(17, 0)},
		{date: "2026-11-12", sameVenue: true, sameArtist: false, storedName: "新潟LOTS", storedStart: nil, foundName: "新潟LOTS", foundStart: todAt(19, 0)},
		{date: "2026-11-17", sameVenue: true, sameArtist: true, storedName: "SHIBUYA CLUB QUATTRO", storedStart: todAt(19, 0), foundName: "SHIBUYA CLUB QUATTRO", foundStart: todAt(16, 0)},
		{date: "2026-12-25", sameVenue: true, sameArtist: true, storedName: "日本武道館~PREMIUM LIVE on Xmas~", storedStart: todAt(19, 0), foundName: "日本武道館", foundStart: todAt(14, 0)},
		{date: "2026-12-26", sameVenue: true, sameArtist: true, storedName: "朱鷺メッセ・新潟コンベンションセンター", storedStart: todAt(15, 0), foundName: "朱鷺メッセ・新潟コンベンションセンター", foundStart: todAt(13, 0)},
		{date: "2027-02-24", sameVenue: true, sameArtist: false, storedName: "幕張イベントホール", storedStart: nil, foundName: "幕張イベントホール", foundStart: todAt(18, 30)},
		{date: "2027-06-26", sameVenue: true, sameArtist: true, storedName: "静岡エコパアリーナ", storedStart: todAt(18, 0), foundName: "静岡エコパアリーナ", foundStart: todAt(17, 0)},
		{date: "2026-10-09", sameVenue: false, sameArtist: true, storedName: "香港 Hong Kong / TIDES", storedStart: nil, foundName: "TIDES", foundStart: nil},
		{date: "2026-10-13", sameVenue: false, sameArtist: true, storedName: "Queen Elizabeth Theatre Toronto, ON", storedStart: nil, foundName: "Queen Elizabeth Theatre", foundStart: nil},
		{date: "2026-10-17", sameVenue: false, sameArtist: true, storedName: "Terminal 5 (+ SPECIAL GUEST) New York, NY", storedStart: nil, foundName: "Terminal 5", foundStart: nil},
		{date: "2026-11-07", sameVenue: false, sameArtist: true, storedName: "Gothenburg, Sweden – Early Show", storedStart: nil, foundName: "Gothenburg", foundStart: nil},
		{date: "2026-11-07", sameVenue: false, sameArtist: true, storedName: "Gothenburg, Sweden – Late Show", storedStart: nil, foundName: "Gothenburg", foundStart: nil},
		{date: "2026-11-07", sameVenue: false, sameArtist: true, storedName: "Gothenburg, Sweden – Early Show", storedStart: nil, foundName: "Gothenburg, Sweden – Late Show", foundStart: nil},
		{date: "2026-11-11", sameVenue: false, sameArtist: true, storedName: "CLUB QUATTRO", storedStart: todAt(19, 0), foundName: "名古屋CLUB QUATTRO", foundStart: todAt(19, 0)},
		{date: "2026-11-12", sameVenue: false, sameArtist: true, storedName: "Bucharest, Romania", storedStart: nil, foundName: "Bucharest", foundStart: nil},
		{date: "2026-11-14", sameVenue: false, sameArtist: true, storedName: "Oradea, Romania", storedStart: nil, foundName: "Oradea", foundStart: nil},
		{date: "2026-12-02", sameVenue: false, sameArtist: true, storedName: "BLUE SHELL", storedStart: nil, foundName: "Blue Shell", foundStart: todAt(21, 0)},
		{date: "2026-12-02", sameVenue: false, sameArtist: true, storedName: "Niterra日本特殊陶業市民会館 フォレストホール", storedStart: todAt(19, 0), foundName: "Niterra日本特殊陶業市⺠会館 フォレストホール", foundStart: todAt(19, 0)},
		{date: "2026-12-05", sameVenue: false, sameArtist: true, storedName: "RitterButzke", storedStart: nil, foundName: "Berlin, Germany", foundStart: nil},
		{date: "2026-12-08", sameVenue: false, sameArtist: true, storedName: "Mitsubishi Electric HALLE", storedStart: nil, foundName: "PSD Bank Dome", foundStart: nil},
		{date: "2027-02-16", sameVenue: false, sameArtist: true, storedName: "L'Olympia", storedStart: nil, foundName: "Trabendo", foundStart: nil},
		{date: "2027-02-17", sameVenue: false, sameArtist: true, storedName: "E-Werk", storedStart: nil, foundName: "Essigfabrik", foundStart: nil},
		{date: "2027-02-21", sameVenue: false, sameArtist: true, storedName: "O2 Victoria Warehouse", storedStart: nil, foundName: "O2 Ritz Manchester", foundStart: nil},
		{date: "2027-02-26", sameVenue: false, sameArtist: true, storedName: "O2 Academy Brixton", storedStart: nil, foundName: "Electric Brixton", foundStart: nil},
		{date: "2027-02-27", sameVenue: false, sameArtist: true, storedName: "Epic Event Center", storedStart: nil, foundName: "Epic", foundStart: nil},
		{date: "2027-03-06", sameVenue: false, sameArtist: true, storedName: "HIROSHIMA CLUB QUATTRO", storedStart: nil, foundName: "CLUB QUATTRO", foundStart: todAt(18, 0)},
		{date: "2027-04-21", sameVenue: false, sameArtist: true, storedName: "クロコくんホール(旧日本ガイシホール)", storedStart: nil, foundName: "クロコくんホール (旧日本ガイシホール)", foundStart: todAt(18, 30)},
		{date: "2027-04-22", sameVenue: false, sameArtist: true, storedName: "クロコくんホール(旧日本ガイシホール)", storedStart: nil, foundName: "クロコくんホール (旧日本ガイシホール)", foundStart: todAt(18, 30)},
		{date: "2027-04-30", sameVenue: false, sameArtist: true, storedName: "Coliseo GNP Seguros - Zapopan", storedStart: nil, foundName: "Kygo @ Coliseo GNP Seguros - Zapopan", foundStart: nil},
		{date: "2027-05-22", sameVenue: false, sameArtist: true, storedName: "Hard Rock Hotel & Casino", storedStart: nil, foundName: "Hard Rock Live", foundStart: nil},
		{date: "2027-06-05", sameVenue: false, sameArtist: true, storedName: "クロコくんホール(旧日本ガイシホール)", storedStart: nil, foundName: "クロコくんホール (旧日本ガイシホール)", foundStart: todAt(18, 0)},
		{date: "2027-06-06", sameVenue: false, sameArtist: true, storedName: "クロコくんホール(旧日本ガイシホール)", storedStart: nil, foundName: "クロコくんホール (旧日本ガイシホール)", foundStart: todAt(17, 0)},
	}
	for _, tt := range tests {
		t.Run(tt.date+" "+tt.foundName, func(t *testing.T) {
			t.Parallel()
			storedVenue, storedArtist := "venue-v", "artist-a"
			if !tt.sameVenue {
				storedVenue = "venue-other"
			}
			if !tt.sameArtist {
				storedArtist = "artist-b"
			}
			existing := stored("e1", storedVenue, "", tt.storedName, nil, "", storedArtist)
			existing.StartTime = tt.storedStart
			var venueEvents, artistEvents []*entity.Concert
			if tt.sameVenue {
				venueEvents = []*entity.Concert{existing}
			}
			if tt.sameArtist {
				artistEvents = []*entity.Concert{existing}
			}

			outcome, _ := usecase.ExportedDecideFoundEvent(usecase.FoundEvent{
				ArtistID: "artist-a", ListedVenueName: tt.foundName, VenueID: "venue-v",
				LocalDate: sameConcertDate, StartTime: tt.foundStart,
			}, artistEvents, venueEvents, map[string]*entity.TimeOfDay{})

			assert.NotEqual(t, "publish", outcome)
		})
	}
}
