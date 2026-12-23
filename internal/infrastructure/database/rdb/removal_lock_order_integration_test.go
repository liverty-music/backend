package rdb_test

import (
	"context"
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/stretchr/testify/require"
)

// TestConcertRepository_Delete_DuringDiscovery checks that a discovery that
// stores something for an event and its Series, and a removal of that event,
// never wait on each other. The Series is held until both wait: the removal
// for the Series, then the discovery, which must not hold the event yet.
func TestConcertRepository_Delete_DuringDiscovery(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	concerts := rdb.NewConcertRepository(db, testOutbox)
	sales := rdb.NewTicketSaleRepository(db, testOutbox)
	venueID := seedVenue(t, db, "Removal Hall")
	artistID := seedArtist(t, db, "Removal Artist", "a1b2c3d4-0000-4000-8000-00000000de1e")

	tests := []struct {
		name     string
		discover func(seriesID, removed, kept, date string) error
	}{
		{
			name: "ticket sale of the event",
			discover: func(seriesID, removed, kept, _ string) error {
				start := time.Now().Truncate(time.Minute).Add(24 * time.Hour)
				_, _, err := sales.UpsertDiscovered(ctx, &entity.DiscoveredTicketSale{
					SeriesID: seriesID, Name: "FC", Method: entity.TicketSaleMethodLottery, TimeZone: "Asia/Tokyo",
					SaleStartTime: start, SaleEndTime: start.Add(24 * time.Hour), EventIDs: []string{removed, kept},
				}, time.Now())
				return err
			},
		},
		{
			name: "another event of the Series",
			discover: func(seriesID, _, _, date string) error {
				day, err := time.Parse(time.DateOnly, date)
				if err != nil {
					return err
				}
				concert := func(day time.Time) *entity.Concert {
					return &entity.Concert{
						Event:   entity.Event{ID: entity.NewID(), SeriesID: seriesID, VenueID: venueID, LocalDate: day},
						Artists: []*entity.Artist{{ID: artistID}},
					}
				}
				_, err = concerts.Create(ctx, concert(day), concert(day.AddDate(0, 0, 10)))
				return err
			},
		},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			date := time.Date(2028, 1, 1+i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
			keptDate := time.Date(2028, 2, 1+i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
			seriesID := seedSeriesOnly(t, db, "Removal "+tt.name)
			removed := seedEventForSeries(t, db, seriesID, venueID, artistID, date)
			kept := seedEventForSeries(t, db, seriesID, venueID, artistID, keptDate)

			tx, err := db.Pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			_, err = tx.Exec(ctx, `SELECT 1 FROM series WHERE id = $1 FOR UPDATE`, seriesID)
			require.NoError(t, err)
			removal, discovery := make(chan error, 1), make(chan error, 1)
			go func() { removal <- concerts.Delete(ctx, removed) }()
			time.Sleep(200 * time.Millisecond)
			go func() { discovery <- tt.discover(seriesID, removed, kept, date) }()
			time.Sleep(200 * time.Millisecond)
			require.NoError(t, tx.Commit(ctx))

			require.NoError(t, <-removal)
			require.NoError(t, <-discovery)
		})
	}
}
