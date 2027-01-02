package rdb_test

import (
	"context"
	"testing"
	"time"

	"uuid"

	adminconcertv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/admin/concert/v1"
	concertcandidatev1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/admin/concert_candidate/v1"
	concertv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/concert/v1"
	organizerconcertv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/organizer/concert/v1"
	seattypev1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/organizer/seat_type/v1"
	organizerseriesv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/organizer/series/v1"
	ticketstockv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/organizer/ticket_stock/v1"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/liverty-music/backend/internal/adapter/pb"
	handler "github.com/liverty-music/backend/internal/adapter/rpc"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/authctx"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// Story tests for the scenarios of stories/discover-new-concerts,
// stories/review-concert-candidates and stories/publish-an-organizer-concert
// that keep one performance one Event. Fans, admins and Organizer members act
// through the RPC handlers over the real repositories. Concerts are found by
// CreateFromDiscovered, the batch the daily search hands over; the search
// itself is not run.

// oneEventStory is the RPC handlers of the three apps over one test database.
type oneEventStory struct {
	*reviewStory
	admin       context.Context
	member      context.Context
	orgID       string
	fans        *handler.ConcertHandler
	candidates  *handler.AdminConcertCandidateHandler
	adminShows  *handler.AdminConcertHandler
	ownShows    *handler.OrganizerConcertHandler
	ownSeries   *handler.OrganizerSeriesHandler
	seatTypes   *handler.OrganizerSeatTypeHandler
	ticketStock *handler.OrganizerTicketStockHandler
}

func newOneEventStory(t *testing.T, db *rdb.Database) *oneEventStory {
	t.Helper()
	cleanTables(t, db)
	logger, err := logging.New()
	require.NoError(t, err)

	concertRepo := rdb.NewConcertRepository(db, testAnnouncer)
	venueRepo := rdb.NewVenueRepository(db)
	seriesRepo := rdb.NewSeriesRepository(db, testAnnouncer)
	organizerRepo := rdb.NewOrganizerRepository(db, testAnnouncer)
	eventRepo := rdb.NewEventRepository(db)
	seatTypeRepo := rdb.NewSeatTypeRepository(db)

	concerts := usecase.NewConcertUseCase(rdb.NewArtistRepository(db, testAnnouncer), concertRepo, venueRepo, seriesRepo, organizerRepo,
		nil, rdb.NewConcertCandidateRepository(db), rdb.NewRejectedConcertRepository(db), nil, rdb.NewAreaRepository(db),
		&storyWorkflows{}, nil, nil, usecase.SearchFreshness{}, 30*time.Second, 70, time.Now, logger)
	// The fans' reads are their own, each made after the last one's reuse passed.
	fanConcerts := usecase.NewConcertUseCase(nil, concertRepo, venueRepo, seriesRepo, organizerRepo,
		nil, nil, nil, nil, nil, &storyWorkflows{}, nil, nil, usecase.SearchFreshness{}, 30*time.Second, 70, laterClock(), logger)
	series := usecase.NewSeriesUseCase(seriesRepo, rdb.NewSeriesImageRepository(db, testAnnouncer), venueRepo, nil, organizerRepo,
		rdb.NewTicketSaleRepository(db, testAnnouncer), nil, usecase.StorageBuckets{}, rdb.NewTransactor(db), logger, time.Now)
	organizers := usecase.NewOrganizerUseCase(organizerRepo, nil, nil, nil, rdb.NewArtistRepository(db, testAnnouncer), nil,
		nil, nil, usecase.StorageBuckets{}, nil, rdb.NewTransactor(db), time.Now, logger)
	seatTypes := usecase.NewSeatTypeUseCase(seatTypeRepo, seriesRepo)
	stocks := usecase.NewTicketStockUseCase(rdb.NewTicketStockRepository(db), seatTypeRepo, eventRepo, seriesRepo,
		rdb.NewEventOrganizerRepository(db), rdb.NewTransactor(db), time.Now)

	s := &oneEventStory{
		reviewStory: newReviewStory(t, db),
		orgID:       seedOrganizer(t, db),
		fans:        handler.NewConcertHandler(fanConcerts, nil, nil, nil, logger),
		adminShows:  handler.NewAdminConcertHandler(concerts, nil, logger),
		ownShows:    handler.NewOrganizerConcertHandler(concerts, organizers, nil),
		ownSeries:   handler.NewOrganizerSeriesHandler(series, organizers, nil, logger),
		seatTypes:   handler.NewOrganizerSeatTypeHandler(seatTypes, organizers, logger),
		ticketStock: handler.NewOrganizerTicketStockHandler(stocks, organizers, logger),
	}
	s.candidates = handler.NewAdminConcertCandidateHandler(s.review, logger)
	s.admin = authctx.WithClaims(context.Background(), &authctx.Claims{Sub: "admin-1"})
	s.member = authctx.WithCallerOrgID(context.Background(), "org-"+s.orgID)
	return s
}

// artist seeds an artist the story's Organizer manages.
func (s *oneEventStory) artist(name string) string {
	s.t.Helper()
	id := seedArtist(s.t, s.db, name, uuid.NewV4().String())
	_, err := s.db.Pool.Exec(s.ctx, `INSERT INTO organizer_artists (organizer_id, artist_id) VALUES ($1, $2)`, s.orgID, id)
	require.NoError(s.t, err)
	return id
}

// venue makes name resolve to a new place and returns its place id.
func (s *oneEventStory) venue(name string) string {
	s.place(name)
	return s.places[name].ProviderUserID
}

// byArtist returns what a fan sees for the artist (ConcertService.ListByArtist).
func (s *oneEventStory) byArtist(artistID string) *concertv1.ListByArtistResponse {
	s.t.Helper()
	got, err := s.fans.ListByArtist(context.Background(), &concertv1.ListByArtistRequest{ArtistId: &entityv1.ArtistId{Value: artistID}})
	require.NoError(s.t, err)
	return got
}

// track has a new fan track the concert and returns the fan.
func (s *oneEventStory) track(eventID string) string {
	s.t.Helper()
	fan := seedUser(s.t, s.db, uuid.NewV7().String()+"@example.test", uuid.NewV7().String())
	_, err := s.db.Pool.Exec(s.ctx, `INSERT INTO ticket_journeys (user_id, event_id, status) VALUES ($1, $2, 1)`, fan, eventID)
	require.NoError(s.t, err)
	return fan
}

// tracked returns the concerts the fan tracks.
func (s *oneEventStory) tracked(fanID string) []string {
	s.t.Helper()
	rows, err := s.db.Pool.Query(s.ctx, `SELECT event_id::text FROM ticket_journeys WHERE user_id = $1`, fanID)
	require.NoError(s.t, err)
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		require.NoError(s.t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(s.t, rows.Err())
	return ids
}

// queued returns the ids of the artist's ConcertCandidates as the admin app
// lists them.
func (s *oneEventStory) queued(artistID string) []string {
	s.t.Helper()
	got, err := s.candidates.List(s.admin, &concertcandidatev1.ListRequest{})
	require.NoError(s.t, err)
	var ids []string
	for _, c := range got.GetConcertCandidates() {
		if c.GetPerformer().GetId().GetValue() == artistID {
			ids = append(ids, c.GetId().GetValue())
		}
	}
	return ids
}

// resolve approves the ConcertCandidate with the resolution the admin chose.
func (s *oneEventStory) resolve(candidateID string, resolution concertcandidatev1.Resolution) {
	s.t.Helper()
	got, err := s.candidates.Approve(s.admin, &concertcandidatev1.ApproveRequest{
		ConcertCandidateId: &entityv1.ConcertCandidateId{Value: candidateID}, Resolution: resolution,
	})
	require.NoError(s.t, err)
	require.Nil(s.t, got.GetConflict())
}

// seriesCount returns how many Series are stored.
func (s *oneEventStory) seriesCount() int {
	s.t.Helper()
	var n int
	require.NoError(s.t, s.db.Pool.QueryRow(s.ctx, `SELECT count(*) FROM series`).Scan(&n))
	return n
}

// draft is the editor's SeriesDraft for one date at the venue.
func (s *oneEventStory) draft(artistID, venueName, placeID string, date time.Time, discovered string) *organizerseriesv1.SeriesDraft {
	ev := &organizerseriesv1.EventDraft{
		VenueName: &entityv1.VenueName{Value: venueName},
		PlaceId:   &entityv1.PlaceId{Value: placeID},
		LocalDate: &entityv1.LocalDate{Value: pb.TimeToDate(date)},
		AdminArea: &entityv1.AdminArea{Value: "JP-27"},
		TimeZone:  &entityv1.TimeZone{Value: "Asia/Tokyo"},
	}
	if discovered != "" {
		ev.SetDiscoveredEventId(&entityv1.EventId{Value: discovered})
	}
	return &organizerseriesv1.SeriesDraft{
		Title:      &entityv1.Title{Value: "Organizer's Title"},
		Type:       entityv1.SeriesType_SERIES_TYPE_SINGLE,
		Visibility: entityv1.Visibility_VISIBILITY_PUBLIC,
		ArtistIds:  []*entityv1.ArtistId{{Value: artistID}},
		Events:     []*organizerseriesv1.EventDraft{ev},
	}
}

func storyDate() time.Time {
	return time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 40)
}

func TestStory_DiscoverNewConcerts(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	at18 := &entity.TimeOfDay{Hour: 18}

	// @spec stories/discover-new-concerts "New tour announced"
	// @spec components/entity/series "Tour with three stops"
	t.Run("New tour announced", func(t *testing.T) {
		s := newOneEventStory(t, db)
		artist := s.artist("Tour Band")
		batch := &entity.DiscoveredSeries{Title: "Three Stops", Type: entity.SeriesTypeTour, SourceURL: "https://example.com/tour"}
		for i, name := range []string{"Hall A", "Hall B", "Hall C"} {
			s.venue(name)
			batch.Events = append(batch.Events, &entity.DiscoveredEvent{ListedVenueName: name, AdminArea: new("JP-27"),
				TimeZone: new("Asia/Tokyo"), LocalDate: storyDate().AddDate(0, 0, i), StartTime: at18})
		}

		require.NoError(t, createFromDiscovered(s.ctx, s.db, s.creation, entity.ConcertDiscoveredData{ArtistID: artist, Series: []*entity.DiscoveredSeries{batch}}))

		got := s.byArtist(artist)
		assert.Len(t, got.GetConcerts(), 3)
		require.Len(t, got.GetSeries(), 1, "of one Series")
		assert.Equal(t, entityv1.SeriesType_SERIES_TYPE_TOUR, got.GetSeries()[0].GetType())
		assert.Equal(t, "Three Stops", got.GetSeries()[0].GetTitle().GetValue())
		assert.Equal(t, "https://example.com/tour", got.GetSeries()[0].GetSourceUrl().GetValue())
	})

	// @spec stories/discover-new-concerts "Unknown venue"
	t.Run("Unknown venue", func(t *testing.T) {
		s := newOneEventStory(t, db)
		artist := s.artist("Unplaced Band")

		s.discover(artist, "Hidden Live", "Unknown Hall", storyDate(), at18)

		assert.Len(t, s.queued(artist), 1, "it is a ConcertCandidate")
		assert.Empty(t, s.byArtist(artist).GetConcerts())
	})

	// @spec stories/discover-new-concerts "Same tour found next week"
	t.Run("Same tour found next week", func(t *testing.T) {
		s := newOneEventStory(t, db)
		artist := s.artist("Weekly Band")
		s.venue("Hall A")
		s.discover(artist, "Weekly Tour", "Hall A", storyDate(), at18)
		first := s.byArtist(artist).GetConcerts()
		require.Len(t, first, 1)
		series := s.seriesCount()

		s.discover(artist, "Weekly Tour", "Hall A", storyDate(), at18)

		got := s.byArtist(artist).GetConcerts()
		require.Len(t, got, 1)
		assert.Equal(t, first[0].GetEvent().GetId().GetValue(), got[0].GetEvent().GetId().GetValue())
		assert.Empty(t, s.queued(artist))
		assert.Equal(t, series, s.seriesCount())
	})

	// @spec stories/discover-new-concerts "Shared discovered Event"
	t.Run("Shared discovered Event", func(t *testing.T) {
		s := newOneEventStory(t, db)
		first, second := s.artist("First Act"), s.artist("Second Act")
		s.venue("Hall A")
		s.discover(first, "Two Band Night", "Hall A", storyDate(), at18)

		s.discover(second, "Two Band Night", "Hall A", storyDate(), at18)

		a, b := s.byArtist(first).GetConcerts(), s.byArtist(second).GetConcerts()
		require.Len(t, a, 1)
		require.Len(t, b, 1)
		assert.Equal(t, a[0].GetEvent().GetId().GetValue(), b[0].GetEvent().GetId().GetValue(), "the same Event")
		assert.Len(t, b[0].GetArtistIds(), 2)
	})

	// @spec stories/discover-new-concerts "Start time published later"
	t.Run("Start time published later", func(t *testing.T) {
		s := newOneEventStory(t, db)
		artist := s.artist("Late Time Band")
		s.venue("Hall A")
		s.discover(artist, "Hall Live", "Hall A", storyDate(), nil)
		first := s.byArtist(artist).GetConcerts()
		require.Len(t, first, 1)

		s.discover(artist, "Hall Live", "Hall A", storyDate(), at18)

		got := s.byArtist(artist).GetConcerts()
		require.Len(t, got, 1, "no second Concert exists")
		assert.Equal(t, first[0].GetEvent().GetId().GetValue(), got[0].GetEvent().GetId().GetValue())
		assert.Equal(t, int32(18), got[0].GetEvent().GetStartTime().GetValue().GetHours())
	})
}

func TestStory_SettleASecondListingOfADay(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	at13, at17, at18, at19 := &entity.TimeOfDay{Hour: 13}, &entity.TimeOfDay{Hour: 17}, &entity.TimeOfDay{Hour: 18}, &entity.TimeOfDay{Hour: 19}

	// @spec stories/review-concert-candidates "Start time corrected through the queue"
	t.Run("Start time corrected through the queue", func(t *testing.T) {
		s := newOneEventStory(t, db)
		artist := s.artist("Corrected Band")
		s.venue("Hall A")
		s.discover(artist, "Hall Live", "Hall A", storyDate(), at17)
		concert := s.byArtist(artist).GetConcerts()[0].GetEvent().GetId().GetValue()
		fan := s.track(concert)
		s.discover(artist, "Hall Live", "Hall A", storyDate(), at19)
		queued := s.queued(artist)
		require.Len(t, queued, 1)

		s.resolve(queued[0], concertcandidatev1.Resolution_RESOLUTION_ADOPT_CANDIDATE)

		got := s.byArtist(artist).GetConcerts()
		require.Len(t, got, 1)
		assert.Equal(t, int32(19), got[0].GetEvent().GetStartTime().GetValue().GetHours())
		assert.Equal(t, []string{got[0].GetEvent().GetId().GetValue()}, s.tracked(fan), "the fan still tracks it")

		// @spec components/usecase/concert-candidate/approve "Start time corrected"
		s.findAgain(artist, "Hall Live", "Hall A", storyDate(), at17)
		assert.Empty(t, s.queued(artist), "the next search that still lists 17:00 stages nothing")
		assert.Len(t, s.byArtist(artist).GetConcerts(), 1)
	})

	// @spec stories/review-concert-candidates "Matinee announced later"
	t.Run("Matinee announced later", func(t *testing.T) {
		s := newOneEventStory(t, db)
		artist := s.artist("Matinee Band")
		s.venue("Hall A")
		s.discover(artist, "Hall Live", "Hall A", storyDate(), at18)
		s.discover(artist, "Hall Live", "Hall A", storyDate(), at13)
		queued := s.queued(artist)
		require.Len(t, queued, 1)

		s.resolve(queued[0], concertcandidatev1.Resolution_RESOLUTION_PUBLISH_SEPARATELY)

		assert.Len(t, s.byArtist(artist).GetConcerts(), 2)
	})

	// @spec stories/review-concert-candidates "Two concerts turn out to be one"
	t.Run("Two concerts turn out to be one", func(t *testing.T) {
		s := newOneEventStory(t, db)
		host, guest := s.artist("Host Band"), s.artist("Guest Band")
		s.venue("Hall A")
		s.venue("Hall B")
		s.discover(host, "Split Live", "Hall A", storyDate(), at18)
		s.discover(guest, "Split Live", "Hall B", storyDate(), nil)
		target := s.byArtist(host).GetConcerts()[0].GetEvent().GetId().GetValue()
		source := s.byArtist(guest).GetConcerts()[0].GetEvent().GetId().GetValue()
		hostFan, guestFan := s.track(target), s.track(source)

		_, err := s.adminShows.Merge(s.admin, &adminconcertv1.MergeRequest{
			SourceEventId: &entityv1.EventId{Value: source}, TargetEventId: &entityv1.EventId{Value: target},
		})
		require.NoError(t, err)

		for _, artist := range []string{host, guest} {
			got := s.byArtist(artist).GetConcerts()
			require.Len(t, got, 1)
			assert.Equal(t, target, got[0].GetEvent().GetId().GetValue())
			assert.Len(t, got[0].GetArtistIds(), 2)
		}
		assert.Equal(t, []string{target}, s.tracked(hostFan))
		assert.Equal(t, []string{target}, s.tracked(guestFan))
	})
}

func TestStory_PrepareADiscoveredConcert(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	at18 := &entity.TimeOfDay{Hour: 18}

	// @spec stories/publish-an-organizer-concert "Discovered concert claimed"
	t.Run("Discovered concert claimed", func(t *testing.T) {
		s := newOneEventStory(t, db)
		artist := s.artist("Claimed Band")
		place := s.venue("Hall A")
		s.discover(artist, "Found Live", "Hall A", storyDate(), at18)
		found, err := s.ownShows.ListByPlace(s.member, &organizerconcertv1.ListByPlaceRequest{
			PlaceId: &entityv1.PlaceId{Value: place}, LocalDate: &entityv1.LocalDate{Value: pb.TimeToDate(storyDate())},
		})
		require.NoError(t, err)
		require.Len(t, found.GetConcerts(), 1)
		concert := found.GetConcerts()[0].GetEvent().GetId().GetValue()
		fan := s.track(concert)

		created, err := s.ownSeries.Create(s.member, &organizerseriesv1.CreateRequest{Draft: s.draft(artist, "Hall A", place, storyDate(), concert)})
		require.NoError(t, err)
		seriesID := created.GetSeries().GetId()
		seatType, err := s.seatTypes.Create(s.member, &seattypev1.CreateRequest{
			SeriesId: seriesID, Name: &entityv1.SeatTypeName{Value: "S"}, Price: &entityv1.SeatTypePrice{Value: 8000},
		})
		require.NoError(t, err)
		_, err = s.ticketStock.Create(s.member, &ticketstockv1.CreateRequest{
			EventId: &entityv1.EventId{Value: concert}, SeatTypeId: seatType.GetSeatType().GetId(), Quantity: 100,
		})
		require.NoError(t, err)
		_, err = s.ownSeries.Publish(s.member, &organizerseriesv1.PublishRequest{SeriesId: seriesID})
		require.NoError(t, err)

		got := s.byArtist(artist).GetConcerts()
		require.Len(t, got, 1)
		assert.Equal(t, concert, got[0].GetEvent().GetId().GetValue(), "its id is unchanged")
		assert.Equal(t, seriesID.GetValue(), got[0].GetEvent().GetSeriesId().GetValue())
		stocks, err := s.ticketStock.ListByEvent(s.member, &ticketstockv1.ListByEventRequest{EventId: &entityv1.EventId{Value: concert}})
		require.NoError(t, err)
		assert.Len(t, stocks.GetTicketStocks(), 1)
		assert.Equal(t, []string{concert}, s.tracked(fan))
	})

	// @spec stories/publish-an-organizer-concert "Discovery finds a concert being prepared"
	t.Run("Discovery finds a concert being prepared", func(t *testing.T) {
		s := newOneEventStory(t, db)
		headliner, coPerformer := s.artist("Headliner"), s.artist("Co-performer")
		place := s.venue("Hall A")
		// The Venue is already known: an earlier concert there was found.
		s.discover(s.artist("Earlier Act"), "Earlier Live", "Hall A", storyDate().AddDate(0, 0, -7), at18)
		// The co-performer is not named by the draft, so its listing is the
		// same concert only with the same start time and venue name.
		prepared := s.draft(headliner, "Hall A", place, storyDate(), "")
		prepared.Events[0].StartTime = &entityv1.StartTime{Value: pb.TimeOfDayToProto(at18)}
		created, err := s.ownSeries.Create(s.member, &organizerseriesv1.CreateRequest{Draft: prepared})
		require.NoError(t, err)

		s.discover(coPerformer, "Found Live", "Hall A", storyDate(), at18)

		got := s.byArtist(coPerformer)
		require.Len(t, got.GetConcerts(), 1)
		concert := got.GetConcerts()[0].GetEvent().GetId().GetValue()
		assert.Equal(t, "Found Live", got.GetSeries()[0].GetTitle().GetValue(), "with what discovery found")
		assert.Empty(t, s.byArtist(headliner).GetConcerts(), "the draft is on no fan list")

		_, err = s.ownSeries.Publish(s.member, &organizerseriesv1.PublishRequest{SeriesId: created.GetSeries().GetId()})
		require.NoError(t, err)

		for _, artist := range []string{headliner, coPerformer} {
			got = s.byArtist(artist)
			require.Len(t, got.GetConcerts(), 1)
			assert.Equal(t, concert, got.GetConcerts()[0].GetEvent().GetId().GetValue(), "the same Concert")
			assert.Equal(t, "Organizer's Title", got.GetSeries()[0].GetTitle().GetValue(), "with the Organizer's details")
		}
	})

	// A member confirms the discovered concert, when saving a new draft and
	// when saving an existing one.
	for _, save := range []string{"create", "update"} {
		t.Run("confirm the discovered concert by "+save, func(t *testing.T) {
			// @spec components/usecase/series/create "Member confirms the discovered concert"
			// @spec components/usecase/series/create "Unanswered discovered concert"
			// @spec components/usecase/series/update "Member confirms the discovered concert"
			// @spec components/usecase/series/update "Unanswered discovered concert"
			s := newOneEventStory(t, db)
			artist := s.artist("Confirmed Band")
			place := s.venue("Hall A")
			s.discover(artist, "Found Live", "Hall A", storyDate(), nil)
			before := s.byArtist(artist)
			require.Len(t, before.GetConcerts(), 1)
			concert := before.GetConcerts()[0].GetEvent().GetId().GetValue()

			// dated is the draft of the discovered concert's date, naming it or not.
			dated := func(discovered string) *organizerseriesv1.SeriesDraft {
				d := s.draft(artist, "Hall A", place, storyDate(), discovered)
				d.Events[0].StartTime = &entityv1.StartTime{Value: pb.TimeOfDayToProto(at18)}
				return d
			}
			write := func(discovered string) ([]*entityv1.Concert, error) {
				got, err := s.ownSeries.Create(s.member, &organizerseriesv1.CreateRequest{Draft: dated(discovered)})
				return got.GetConcerts(), err
			}
			if save == "update" {
				other, err := s.ownSeries.Create(s.member, &organizerseriesv1.CreateRequest{
					Draft: s.draft(artist, "Hall A", place, storyDate().AddDate(0, 0, 7), ""),
				})
				require.NoError(t, err)
				write = func(discovered string) ([]*entityv1.Concert, error) {
					got, err := s.ownSeries.Update(s.member, &organizerseriesv1.UpdateRequest{SeriesId: other.GetSeries().GetId(), Draft: dated(discovered)})
					return got.GetConcerts(), err
				}
			}
			stored := func() (series, events int) {
				require.NoError(t, s.db.Pool.QueryRow(s.ctx, `SELECT (SELECT count(*) FROM series), (SELECT count(*) FROM events)`).Scan(&series, &events))
				return series, events
			}
			series, events := stored()
			mark := announcementMark(t, db)

			_, err := write("")

			require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
			seriesAfter, eventsAfter := stored()
			assert.Equal(t, []int{series, events}, []int{seriesAfter, eventsAfter}, "nothing is stored")

			saved, err := write(concert)

			require.NoError(t, err)
			require.Len(t, saved, 1)
			assert.Equal(t, concert, saved[0].GetEvent().GetId().GetValue(), "its DRAFT Event is that Event")
			assert.Equal(t, entityv1.PublishState_PUBLISH_STATE_DRAFT, saved[0].GetEvent().GetPublishState())
			assert.True(t, proto.Equal(before, s.byArtist(artist)), "fans see the same Concert")
			assert.Empty(t, announcementsSince(t, db, mark, entity.SubjectConcertCreated), "nobody is notified")
		})
	}

	// @spec stories/publish-an-organizer-concert "Organizer gives up a discovered concert"
	t.Run("Organizer gives up a discovered concert", func(t *testing.T) {
		s := newOneEventStory(t, db)
		artist := s.artist("Given Up Band")
		place := s.venue("Hall A")
		s.discover(artist, "Found Live", "Hall A", storyDate(), at18)
		before := s.byArtist(artist)
		require.Len(t, before.GetConcerts(), 1)
		concert := before.GetConcerts()[0].GetEvent().GetId().GetValue()
		created, err := s.ownSeries.Create(s.member, &organizerseriesv1.CreateRequest{Draft: s.draft(artist, "Hall A", place, storyDate(), concert)})
		require.NoError(t, err)

		_, err = s.ownSeries.Cancel(s.member, &organizerseriesv1.CancelRequest{SeriesId: created.GetSeries().GetId()})
		require.NoError(t, err)

		after := s.byArtist(artist)
		require.Len(t, after.GetConcerts(), 1)
		assert.Equal(t, concert, after.GetConcerts()[0].GetEvent().GetId().GetValue())
		assert.Equal(t, "Found Live", after.GetSeries()[0].GetTitle().GetValue())
		assert.Equal(t, int32(18), after.GetConcerts()[0].GetEvent().GetStartTime().GetValue().GetHours())
	})
}
