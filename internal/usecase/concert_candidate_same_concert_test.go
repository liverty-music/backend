package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// approvalAt wires a pending candidate of the Artist listed as listed, on
// date at start, whose name resolves to the stored venue-1, and the events
// the two lookups of Approve find: those at venue-1 on date and the Artist's
// events on date.
func approvalAt(d *approvalTestDeps, listed string, date time.Time, start *entity.TimeOfDay, venueEvents, artistEvents []*entity.Concert) *entity.ConcertCandidate {
	d.venueRepo.EXPECT().GetByListedName(mock.Anything, listed, "JP-13").
		Return(&entity.Venue{ID: "venue-1", Name: listed, ListedVenueName: &listed}, nil).Once()
	d.concertRepo.EXPECT().FindEventsByVenueAndDate(mock.Anything, []string{"venue-1"}, []time.Time{date}).Return(venueEvents, nil).Once()
	d.findsArtistEvents(artistEvents...)
	sc := &entity.ConcertCandidate{
		ID: "candidate-1", ArtistID: d.artist.ID, SeriesID: "series-candidate", Title: "Candidate Title",
		LocalDate: date, StartTime: start, ListedVenueName: listed, AdminArea: new("JP-13"),
	}
	d.pending(sc)
	return sc
}

// showsConflict expects the conflict preview to read the existing event's
// Series and the candidate's Artist.
func (d *approvalTestDeps) showsConflict(seriesID string) {
	d.seriesRepo.EXPECT().Get(mock.Anything, seriesID).Return(&entity.Series{ID: seriesID, Title: "Existing"}, nil).Once()
	d.artistRepo.EXPECT().Get(mock.Anything, d.artist.ID).Return(d.artist, nil).Once()
}

func approveWith(d *approvalTestDeps, sc *entity.ConcertCandidate, resolution usecase.ApproveResolution) (*usecase.ApproveResult, error) {
	return d.uc.Approve(context.Background(), sc.ID, resolution, nil, nil, "reviewer-1")
}

func TestConcertCandidateUseCase_Approve_Collision(t *testing.T) {
	t.Parallel()

	artist := &entity.Artist{ID: "artist-a", Name: "A", MBID: "11111111-1111-1111-1111-111111111111"}
	aug1 := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	at18 := todAt(18, 0)

	t.Run("Same slot", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Same slot"
		d := newApprovalTestDeps(t, artist)
		existing := concertAt(entity.Event{ID: "event-b", SeriesID: "series-b", VenueID: "venue-1", LocalDate: aug1, StartTime: at18, ListedVenueName: new("Hall")}, "artist-b")
		sc := approvalAt(d, "Hall", aug1, at18, []*entity.Concert{existing}, nil)
		d.showsConflict("series-b")

		result, err := approveWith(d, sc, usecase.ApproveResolutionUnspecified)
		require.NoError(t, err)
		require.NotNil(t, result.Conflict)
		assert.Equal(t, "event-b", result.Conflict.Existing.EventID)
	})

	t.Run("Two events at the venue", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Two events at the venue"
		d := newApprovalTestDeps(t, artist)
		at17 := concertAt(entity.Event{ID: "event-17", SeriesID: "series-17", VenueID: "venue-1", LocalDate: aug1, StartTime: todAt(17, 0), ListedVenueName: new("Hall")}, "artist-b")
		same := concertAt(entity.Event{ID: "event-18", SeriesID: "series-18", VenueID: "venue-1", LocalDate: aug1, StartTime: at18, ListedVenueName: new("Hall")}, "artist-c")
		sc := approvalAt(d, "Hall", aug1, at18, []*entity.Concert{at17, same}, nil)
		d.showsConflict("series-18")

		result, err := approveWith(d, sc, usecase.ApproveResolutionUnspecified)
		require.NoError(t, err)
		require.NotNil(t, result.Conflict)
		assert.Equal(t, "event-18", result.Conflict.Existing.EventID)
	})

	t.Run("Unknown start next to a known start", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Unknown start next to a known start"
		d := newApprovalTestDeps(t, artist)
		existing := concertAt(entity.Event{ID: "event-b", SeriesID: "series-b", VenueID: "venue-1", LocalDate: aug1, StartTime: at18, ListedVenueName: new("Hall")}, "artist-b")
		sc := approvalAt(d, "Hall", aug1, nil, []*entity.Concert{existing}, nil)
		d.showsConflict("series-b")

		result, err := approveWith(d, sc, usecase.ApproveResolutionUnspecified)
		require.NoError(t, err)
		require.NotNil(t, result.Conflict)
		assert.Equal(t, "event-b", result.Conflict.Existing.EventID)
	})

	t.Run("Organizer's event without a start time", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Organizer's event without a start time"
		d := newApprovalTestDeps(t, artist)
		organizers := concertAt(entity.Event{ID: "event-o", SeriesID: "series-o", VenueID: "venue-1", LocalDate: aug1,
			ListedVenueName: new("Organizer Hall"), PublishState: published()}, artist.ID)
		sc := approvalAt(d, "Hall", aug1, at18, []*entity.Concert{organizers}, []*entity.Concert{organizers})
		d.showsConflict("series-o")

		// No FillEventStartTimes or Create expectation: nothing is filled or added.
		result, err := approveWith(d, sc, usecase.ApproveResolutionUnspecified)
		require.NoError(t, err)
		require.NotNil(t, result.Conflict)
		assert.Equal(t, "event-o", result.Conflict.Existing.EventID)
	})

	t.Run("Same artist at another venue", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Same artist at another venue"
		aug28 := time.Date(2027, 8, 28, 0, 0, 0, 0, time.UTC)
		d := newApprovalTestDeps(t, artist)
		gaishi := concertAt(entity.Event{ID: "event-g", SeriesID: "series-g", VenueID: "venue-gaishi", LocalDate: aug28, StartTime: at18, ListedVenueName: new("日本ガイシホール")}, artist.ID)
		sc := approvalAt(d, "クロコくんホール", aug28, at18, nil, []*entity.Concert{gaishi})
		d.showsConflict("series-g")

		result, err := approveWith(d, sc, usecase.ApproveResolutionUnspecified)
		require.NoError(t, err)
		require.NotNil(t, result.Conflict)
		assert.Equal(t, "event-g", result.Conflict.Existing.EventID)
	})

	t.Run("Same artist elsewhere without a start time", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Same artist elsewhere without a start time"
		d := newApprovalTestDeps(t, artist)
		elsewhere := concertAt(entity.Event{ID: "event-g", SeriesID: "series-g", VenueID: "venue-other", LocalDate: aug1, StartTime: at18, ListedVenueName: new("Other Hall")}, artist.ID)
		sc := approvalAt(d, "Hall", aug1, nil, nil, []*entity.Concert{elsewhere})
		d.showsConflict("series-g")

		result, err := approveWith(d, sc, usecase.ApproveResolutionUnspecified)
		require.NoError(t, err)
		require.NotNil(t, result.Conflict)
		assert.Equal(t, "event-g", result.Conflict.Existing.EventID)
	})
}

func TestConcertCandidateUseCase_Approve_Resolutions(t *testing.T) {
	t.Parallel()

	artist := &entity.Artist{ID: "artist-a", Name: "A", MBID: "11111111-1111-1111-1111-111111111111"}
	aug1 := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	at18 := todAt(18, 0)
	// own is the Artist's 18:00 Event at venue-1, listed under another name.
	own := func() *entity.Concert {
		return concertAt(entity.Event{ID: "event-a", SeriesID: "series-a", VenueID: "venue-1", LocalDate: aug1, StartTime: at18, ListedVenueName: new("Old Name")}, artist.ID)
	}

	t.Run("Admin keeps the existing event", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Admin keeps the existing event"
		// @spec components/usecase/concert-candidate/approve "Reason recorded for a kept event"
		d := newApprovalTestDeps(t, artist)
		sc := approvalAt(d, "New Name", aug1, at18, []*entity.Concert{own()}, []*entity.Concert{own()})
		d.logsRejection()
		d.concertRepo.EXPECT().AddOtherListedVenueName(mock.Anything, "event-a", "New Name").Return(nil).Once()
		d.deletes(sc.ID)

		// No UpdateEventListedVenueName, FillEventStartTimes or Create: the
		// Event keeps its name and times, and the Artist already performs.
		result, err := approveWith(d, sc, usecase.ApproveResolutionKeepExisting)
		require.NoError(t, err)
		assert.Nil(t, result.Conflict)
		require.Len(t, d.rejections, 1)
		assert.Equal(t, "duplicate of existing event event-a", d.rejections[0].Reason)
		assert.Equal(t, new("reviewer-1"), d.rejections[0].ReviewedBy)
	})

	t.Run("Admin adopts the candidate's details", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Admin adopts the candidate's details"
		d := newApprovalTestDeps(t, artist)
		unknownStart := concertAt(entity.Event{ID: "event-a", SeriesID: "series-a", VenueID: "venue-1", LocalDate: aug1, ListedVenueName: new("Old Name")}, artist.ID)
		sc := approvalAt(d, "New Name", aug1, nil, []*entity.Concert{unknownStart}, []*entity.Concert{unknownStart})
		sc.OpenTime = todAt(17, 0)
		d.concertRepo.EXPECT().UpdateEventListedVenueName(mock.Anything, "event-a", "New Name").Return(nil).Once()
		d.concertRepo.EXPECT().SetEventVenueAndTimes(mock.Anything, "event-a", "venue-1", (*entity.TimeOfDay)(nil), todAt(17, 0)).Return(nil).Once()
		d.deletes(sc.ID)

		result, err := approveWith(d, sc, usecase.ApproveResolutionAdoptCandidate)
		require.NoError(t, err)
		assert.Nil(t, result.Conflict)
	})

	t.Run("Known start time kept", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Known start time kept"
		d := newApprovalTestDeps(t, artist)
		sc := approvalAt(d, "New Name", aug1, nil, []*entity.Concert{own()}, []*entity.Concert{own()})
		d.concertRepo.EXPECT().UpdateEventListedVenueName(mock.Anything, "event-a", "New Name").Return(nil).Once()
		// No start time is given, so the 18:00 start is kept.
		d.concertRepo.EXPECT().SetEventVenueAndTimes(mock.Anything, "event-a", "venue-1", (*entity.TimeOfDay)(nil), (*entity.TimeOfDay)(nil)).Return(nil).Once()
		d.deletes(sc.ID)

		_, err := approveWith(d, sc, usecase.ApproveResolutionAdoptCandidate)
		require.NoError(t, err)
	})

	t.Run("Another artist's unknown-start event is not filled", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Another artist's unknown-start event is not filled"
		// @spec components/usecase/concert-candidate/approve "Known start next to another Artist's unknown start"
		d := newApprovalTestDeps(t, artist)
		other := concertAt(entity.Event{ID: "event-b", SeriesID: "series-b", VenueID: "venue-1", LocalDate: aug1, ListedVenueName: new("Hall")}, "artist-b")
		sc := approvalAt(d, "Hall", aug1, at18, []*entity.Concert{other}, nil)
		d.showsConflict("series-b")

		// No FillEventStartTimes or Create expectation: nothing changes.
		result, err := approveWith(d, sc, usecase.ApproveResolutionUnspecified)
		require.NoError(t, err)
		require.NotNil(t, result.Conflict)
		assert.False(t, result.Conflict.SeparateShowPossible)
	})

	t.Run("Fill only", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Fill only"
		d := newApprovalTestDeps(t, artist)
		unknown := concertAt(entity.Event{ID: "event-a", SeriesID: "series-a", VenueID: "venue-1", LocalDate: aug1, ListedVenueName: new("Hall")}, artist.ID)
		sc := approvalAt(d, "Hall", aug1, at18, []*entity.Concert{unknown}, []*entity.Concert{unknown})
		d.concertRepo.EXPECT().FillEventStartTimes(mock.Anything, []string{"event-a"}, []*entity.TimeOfDay{at18}, []*entity.TimeOfDay{nil}).Return(nil).Once()
		d.deletes(sc.ID)

		result, err := approveWith(d, sc, usecase.ApproveResolutionUnspecified)
		require.NoError(t, err)
		assert.Nil(t, result.Conflict)
	})

	t.Run("Evening show after a matinee", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Evening show after a matinee"
		// @spec components/usecase/concert-candidate/approve "Another start time at the venue"
		d := newApprovalTestDeps(t, artist)
		matinee := concertAt(entity.Event{ID: "event-a", SeriesID: "series-a", VenueID: "venue-1", LocalDate: aug1, StartTime: todAt(13, 0), ListedVenueName: new("Hall")}, artist.ID)
		sc := approvalAt(d, "Hall", aug1, at18, []*entity.Concert{matinee}, []*entity.Concert{matinee})
		d.inserts()
		d.deletes(sc.ID)

		result, err := approveWith(d, sc, usecase.ApproveResolutionPublishSeparately)
		require.NoError(t, err)
		assert.Nil(t, result.Conflict)
		require.Len(t, d.createdConcerts, 1)
		assert.Equal(t, at18, d.createdConcerts[0].StartTime)
		assert.Equal(t, "series-candidate", d.createdConcerts[0].SeriesID)
		assert.Empty(t, d.createdConcerts[0].NamedEventID)
	})

	t.Run("Another show is possible", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Another show is possible"
		d := newApprovalTestDeps(t, artist)
		matinee := concertAt(entity.Event{ID: "event-a", SeriesID: "series-a", VenueID: "venue-1", LocalDate: aug1, StartTime: todAt(13, 0), ListedVenueName: new("Hall")}, artist.ID)
		sc := approvalAt(d, "Hall", aug1, at18, []*entity.Concert{matinee}, []*entity.Concert{matinee})
		d.showsConflict("series-a")

		result, err := approveWith(d, sc, usecase.ApproveResolutionUnspecified)
		require.NoError(t, err)
		require.NotNil(t, result.Conflict)
		assert.True(t, result.Conflict.SeparateShowPossible)
	})

	t.Run("Start time still unknown", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Start time still unknown"
		d := newApprovalTestDeps(t, artist)
		sc := approvalAt(d, "Hall", aug1, nil, []*entity.Concert{own()}, []*entity.Concert{own()})

		// No Create or Delete expectation: the ConcertCandidate is kept.
		_, err := approveWith(d, sc, usecase.ApproveResolutionPublishSeparately)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	t.Run("Start time corrected", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Start time corrected"
		d := newApprovalTestDeps(t, artist)
		existing := own()
		sc := approvalAt(d, "New Name", aug1, todAt(19, 0), []*entity.Concert{existing}, []*entity.Concert{existing})
		d.concertRepo.EXPECT().SetEventVenueAndTimes(mock.Anything, "event-a", "venue-1", todAt(19, 0), (*entity.TimeOfDay)(nil)).Return(nil).Once()
		d.concertRepo.EXPECT().UpdateEventListedVenueName(mock.Anything, "event-a", "New Name").Return(nil).Once()
		d.seriesRepo.EXPECT().Get(mock.Anything, "series-a").Return(&entity.Series{ID: "series-a", Title: "Old Title"}, nil).Once()
		d.logsRejection()
		d.deletes(sc.ID)

		_, err := approveWith(d, sc, usecase.ApproveResolutionAdoptCandidate)
		require.NoError(t, err)

		require.Len(t, d.rejections, 1, "the replaced listing is recorded for the performer")
		got := d.rejections[0]
		assert.Equal(t, "corrected listing event-a", got.Reason)
		assert.Equal(t, at18, got.StartTime)
		assert.Equal(t, "Old Name", got.ListedVenueName)
		assert.Equal(t, "Old Title", got.Title)
	})

	// beside is the Artist's Event at venue-1 that shows own to fans (nil for
	// none) and has an EventDraft at 18:00, as the finds return it.
	beside := func(start *entity.TimeOfDay) *entity.Concert {
		c := own()
		c.OwnStartTime = start
		c.Draft = &entity.EventDraft{ArtistIDs: []string{artist.ID}, StartTime: at18}
		return c
	}

	t.Run("Start time corrected beside a prepared one", func(t *testing.T) {
		t.Parallel()
		d := newApprovalTestDeps(t, artist)
		existing := beside(todAt(17, 0))
		sc := approvalAt(d, "New Name", aug1, todAt(19, 0), []*entity.Concert{existing}, []*entity.Concert{existing})
		d.concertRepo.EXPECT().SetEventVenueAndTimes(mock.Anything, "event-a", "venue-1", todAt(19, 0), (*entity.TimeOfDay)(nil)).Return(nil).Once()
		d.concertRepo.EXPECT().UpdateEventListedVenueName(mock.Anything, "event-a", "New Name").Return(nil).Once()
		d.seriesRepo.EXPECT().Get(mock.Anything, "series-a").Return(&entity.Series{ID: "series-a", Title: "Old Title"}, nil).Once()
		d.logsRejection()
		d.deletes(sc.ID)

		_, err := approveWith(d, sc, usecase.ApproveResolutionAdoptCandidate)

		require.NoError(t, err)
		require.Len(t, d.rejections, 1)
		assert.Equal(t, todAt(17, 0), d.rejections[0].StartTime, "the start time fans saw is recorded")
	})

	t.Run("Time an EventDraft holds", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Time an EventDraft holds"
		d := newApprovalTestDeps(t, artist)
		existing := beside(todAt(13, 0))
		sc := approvalAt(d, "Hall", aug1, at18, []*entity.Concert{existing}, []*entity.Concert{existing})

		// No Create or Delete expectation: the ConcertCandidate is kept.
		_, err := approveWith(d, sc, usecase.ApproveResolutionPublishSeparately)

		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	t.Run("Second show beside a prepared one without a time of its own", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Second show beside a prepared one without a time of its own"
		d := newApprovalTestDeps(t, artist)
		existing := beside(nil)
		sc := approvalAt(d, "Hall", aug1, todAt(13, 0), []*entity.Concert{existing}, []*entity.Concert{existing})
		d.inserts()
		d.deletes(sc.ID)

		_, err := approveWith(d, sc, usecase.ApproveResolutionPublishSeparately)

		require.NoError(t, err)
		require.Len(t, d.createdConcerts, 1)
		assert.Equal(t, todAt(13, 0), d.createdConcerts[0].StartTime)
	})

	t.Run("Concert moved to another hall", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Concert moved to another hall"
		d := newApprovalTestDeps(t, artist)
		elsewhere := concertAt(entity.Event{ID: "event-a", SeriesID: "series-a", VenueID: "venue-other", LocalDate: aug1, StartTime: at18, ListedVenueName: new("Old Name")}, artist.ID)
		sc := approvalAt(d, "New Name", aug1, at18, nil, []*entity.Concert{elsewhere})
		d.concertRepo.EXPECT().SetEventVenueAndTimes(mock.Anything, "event-a", "venue-1", at18, (*entity.TimeOfDay)(nil)).Return(nil).Once()
		d.concertRepo.EXPECT().UpdateEventListedVenueName(mock.Anything, "event-a", "New Name").Return(nil).Once()
		d.deletes(sc.ID)

		_, err := approveWith(d, sc, usecase.ApproveResolutionAdoptCandidate)
		require.NoError(t, err)
	})

	t.Run("Hall of an event being prepared", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Hall of an event being prepared"
		d := newApprovalTestDeps(t, artist)
		existing := own()
		existing.VenueID = "venue-other"
		sc := approvalAt(d, "New Name", aug1, at18, nil, []*entity.Concert{existing})
		d.concertRepo.EXPECT().SetEventVenueAndTimes(mock.Anything, "event-a", "venue-1", at18, (*entity.TimeOfDay)(nil)).
			Return(apperr.New(codes.FailedPrecondition, "being prepared")).Once()

		// No Delete expectation: the ConcertCandidate is kept.
		_, err := approveWith(d, sc, usecase.ApproveResolutionAdoptCandidate)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	// prepared is an Event of the Artist only its Organizer knows, as the
	// finds return it.
	prepared := func(venueID string) *entity.Concert {
		c := concertAt(entity.Event{ID: "event-p", VenueID: venueID, LocalDate: aug1, StartTime: at18, PublishState: new(entity.PublishStateDraft)}, artist.ID)
		c.OutsideCatalog = true
		c.Draft = &entity.EventDraft{ArtistIDs: []string{artist.ID}}
		return c
	}

	t.Run("Same concert as a prepared one", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Same concert as a prepared one"
		d := newApprovalTestDeps(t, artist)
		sc := approvalAt(d, "Hall", aug1, todAt(17, 0), []*entity.Concert{prepared("venue-1")}, []*entity.Concert{prepared("venue-1")})
		d.inserts()
		d.deletes(sc.ID)

		// No Append expectation: nothing is recorded as rejected.
		_, err := approveWith(d, sc, usecase.ApproveResolutionKeepExisting)
		require.NoError(t, err)
		require.Len(t, d.createdConcerts, 1)
		assert.Equal(t, "event-p", d.createdConcerts[0].NamedEventID)
		assert.Equal(t, todAt(17, 0), d.createdConcerts[0].StartTime)
	})

	t.Run("Prepared at another venue", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Prepared at another venue"
		d := newApprovalTestDeps(t, artist)
		sc := approvalAt(d, "Hall", aug1, at18, nil, []*entity.Concert{prepared("venue-other")})

		// No Create or Delete expectation: nothing changes.
		_, err := approveWith(d, sc, usecase.ApproveResolutionAdoptCandidate)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
}

func TestConcertCandidateUseCase_Approve_SharedBill(t *testing.T) {
	t.Parallel()

	sim := &entity.Artist{ID: "artist-sim", Name: "SiM", MBID: "22222222-2222-2222-2222-222222222222"}
	const horumon = "artist-horumon"
	aug1 := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	at18 := todAt(18, 0)
	horumonEvent := func(state *entity.PublishState) *entity.Concert {
		return concertAt(entity.Event{ID: "event-h", SeriesID: "series-h", VenueID: "venue-1", LocalDate: aug1, StartTime: at18,
			ListedVenueName: new("Zepp Osaka Bayside"), PublishState: state}, horumon)
	}

	t.Run("Shared bill approved", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Shared bill approved"
		d := newApprovalTestDeps(t, sim)
		sc := approvalAt(d, "ゼップ大阪ベイサイド", aug1, at18, []*entity.Concert{horumonEvent(nil)}, nil)
		sc.OpenTime = todAt(17, 0)
		d.logsRejection()
		d.concertRepo.EXPECT().AddOtherListedVenueName(mock.Anything, "event-h", "ゼップ大阪ベイサイド").Return(nil).Once()
		d.inserts()
		d.deletes(sc.ID)

		result, err := approveWith(d, sc, usecase.ApproveResolutionKeepExisting)
		require.NoError(t, err)
		assert.Nil(t, result.Conflict)
		// Concert.Create naming the Event adds SiM to its performers and
		// tells SiM's followers (CONCERT.created).
		require.Len(t, d.createdConcerts, 1)
		c := d.createdConcerts[0]
		assert.Equal(t, "venue-1", c.VenueID)
		assert.Equal(t, "event-h", c.NamedEventID)
		assert.Nil(t, c.StartTime, "the Event keeps its times")
		assert.Equal(t, "series-h", c.SeriesID)
		assert.Equal(t, []string{sim.ID}, c.ArtistIDs())
		assert.Nil(t, c.OpenTime, "keep existing leaves the Event's unknown open time unknown")
	})

	t.Run("Unknown start time kept", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Unknown start time kept"
		d := newApprovalTestDeps(t, sim)
		unknown := horumonEvent(nil)
		unknown.StartTime = nil
		sc := approvalAt(d, "ゼップ大阪ベイサイド", aug1, todAt(19, 0), []*entity.Concert{unknown}, nil)
		d.logsRejection()
		d.concertRepo.EXPECT().AddOtherListedVenueName(mock.Anything, "event-h", "ゼップ大阪ベイサイド").Return(nil).Once()
		d.inserts()
		d.deletes(sc.ID)

		_, err := approveWith(d, sc, usecase.ApproveResolutionKeepExisting)
		require.NoError(t, err)
		require.Len(t, d.createdConcerts, 1)
		assert.Nil(t, d.createdConcerts[0].StartTime)
		assert.Equal(t, "event-h", d.createdConcerts[0].NamedEventID)
	})

	t.Run("Organizer's event kept as it is", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Organizer's event kept as it is"
		d := newApprovalTestDeps(t, sim)
		sc := approvalAt(d, "ゼップ大阪ベイサイド", aug1, at18, []*entity.Concert{horumonEvent(published())}, nil)
		d.logsRejection()
		d.concertRepo.EXPECT().AddOtherListedVenueName(mock.Anything, "event-h", "ゼップ大阪ベイサイド").Return(nil).Once()
		d.deletes(sc.ID)

		// No Create or Merge expectation: the Event's performers are unchanged.
		result, err := approveWith(d, sc, usecase.ApproveResolutionKeepExisting)
		require.NoError(t, err)
		assert.Nil(t, result.Conflict)
	})

	t.Run("adopting onto an Organizer's event changes nothing", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/concert-candidate/approve "Organizer's event not adopted onto"
		d := newApprovalTestDeps(t, sim)
		organizers := concertAt(entity.Event{ID: "event-o", SeriesID: "series-o", VenueID: "venue-1", LocalDate: aug1,
			ListedVenueName: new("Zepp Osaka Bayside"), PublishState: published()}, sim.ID)
		sc := approvalAt(d, "ゼップ大阪ベイサイド", aug1, at18, []*entity.Concert{organizers}, []*entity.Concert{organizers})

		// No UpdateEventListedVenueName, FillEventStartTimes or Delete expectation.
		_, err := approveWith(d, sc, usecase.ApproveResolutionAdoptCandidate)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

}

func TestCreateFromDiscovered_AfterKeepExisting(t *testing.T) {
	t.Parallel()
	// @spec components/usecase/concert-candidate/approve "Same candidate found again"
	// After keep existing, the Event is also listed under the candidate's
	// name, so discovery finds the Artist's concert again under that name.
	dec19 := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	h := newCreationHarness(t)
	own := concertAt(entity.Event{ID: "event-a", SeriesID: "series-a", VenueID: "venue-1", LocalDate: dec19, StartTime: todAt(18, 0),
		ListedVenueName: new("Old Name"), OtherListedVenueNames: []string{"New Name"}}, "artist-a")
	h.findsArtistEvents("artist-a", own)
	h.venueHolds("venue-1", dec19, own)

	require.NoError(t, h.uc.CreateFromDiscovered(context.Background(), discovered("artist-a", "Live", entity.SeriesTypeSingle, found("New Name", dec19, todAt(18, 0)))))

	assert.Empty(t, h.createdConcerts, "nothing is stored")
	assert.Empty(t, h.staged, "no ConcertCandidate is staged")
}
