package rdb_test

import (
	"context"
	"testing"
	"time"

	"uuid"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTicketSaleRepository_UpsertDiscovered(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	// Subtests are NOT parallel: each empties the tables of db with
	// cleanTables, and emptying them concurrently deadlocks.

	repo := rdb.NewTicketSaleRepository(db, testAnnouncer)
	ctx := context.Background()

	jst := time.FixedZone("JST", 9*60*60)
	oct5At16 := time.Date(2026, 10, 5, 16, 0, 0, 0, jst)
	oct5At18 := time.Date(2026, 10, 5, 18, 0, 0, 0, jst)
	oct22Close := time.Date(2026, 10, 22, 23, 59, 0, 0, jst)

	lottery := func(seriesID string, start time.Time) *entity.DiscoveredTicketSale {
		return &entity.DiscoveredTicketSale{SeriesWide: true,
			TimeZone:      "Asia/Tokyo",
			SeriesID:      seriesID,
			Name:          "先行抽選",
			Method:        entity.TicketSaleMethodLottery,
			SaleStartTime: start,
			SaleEndTime:   oct22Close,
		}
	}
	listOf := func(t *testing.T, seriesID string) []*entity.TicketSale {
		t.Helper()
		sales, err := repo.ListBySeries(ctx, seriesID)
		require.NoError(t, err)
		return sales
	}

	// @spec components/entity/ticket-sale/upsert-discovered "Re-discovery with a corrected time"
	t.Run("Re-discovery with a corrected time", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")

		firstID, outcome := upsertDiscovered(t, repo, ctx, lottery(seriesID, oct5At16))
		assert.Equal(t, entity.UpsertOutcomeInserted, outcome)

		id, outcome := upsertDiscovered(t, repo, ctx, lottery(seriesID, oct5At18))
		assert.Equal(t, entity.UpsertOutcomeUpdated, outcome)
		assert.Equal(t, firstID, id)

		sales := listOf(t, seriesID)
		require.Len(t, sales, 1)
		assert.True(t, oct5At18.Equal(sales[0].SaleStartTime))
		assert.True(t, oct22Close.Equal(sales[0].SaleEndTime))
		assert.True(t, sales[0].IsDiscovered())
		assert.Equal(t, "先行抽選", sales[0].Name)
		assert.Empty(t, sales[0].EventIDs)
		assert.NoError(t, sales[0].Validate(), "a stored discovered sale reads back valid")
	})

	// @spec components/entity/ticket-sale/upsert-discovered "Late-evening sale abroad keeps its date"
	t.Run("Late-evening sale abroad keeps its date", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")
		taipei, err := time.LoadLocation("Asia/Taipei")
		require.NoError(t, err)
		taipeiLottery := func(hour int) *entity.DiscoveredTicketSale {
			sale := lottery(seriesID, time.Date(2026, 11, 1, hour, 30, 0, 0, taipei))
			sale.TimeZone = "Asia/Taipei"
			sale.SaleEndTime = time.Date(2026, 11, 10, 23, 59, 0, 0, taipei)
			return sale
		}
		// 23:30 in Taipei is 00:30 on 2 November in Japan; 22:30 is still
		// 1 November there.
		firstID, _ := upsertDiscovered(t, repo, ctx, taipeiLottery(23))

		id, outcome := upsertDiscovered(t, repo, ctx, taipeiLottery(22))

		assert.Equal(t, entity.UpsertOutcomeUpdated, outcome)
		assert.Equal(t, firstID, id)
		sales := listOf(t, seriesID)
		require.Len(t, sales, 1)
		assert.Equal(t, "Asia/Taipei", sales[0].TimeZone)
		assert.True(t, time.Date(2026, 11, 1, 22, 30, 0, 0, taipei).Equal(sales[0].SaleStartTime))
	})

	// @spec components/entity/ticket-sale/upsert-discovered "Re-discovery with a new name"
	t.Run("Re-discovery with a new name", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")
		firstID, _ := upsertDiscovered(t, repo, ctx, lottery(seriesID, oct5At18))

		renamed := lottery(seriesID, oct5At16)
		renamed.Name = "オフィシャル先行"
		id, outcome := upsertDiscovered(t, repo, ctx, renamed)

		assert.Equal(t, entity.UpsertOutcomeUpdated, outcome)
		assert.Equal(t, firstID, id)
		sales := listOf(t, seriesID)
		require.Len(t, sales, 1)
		assert.Equal(t, "オフィシャル先行", sales[0].Name)
	})

	// @spec components/entity/ticket-sale/upsert-discovered "Different start dates stay separate"
	t.Run("Different start dates stay separate", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")

		firstID, _ := upsertDiscovered(t, repo, ctx, lottery(seriesID, oct5At18))

		nov10 := &entity.DiscoveredTicketSale{SeriesWide: true,
			TimeZone:      "Asia/Tokyo",
			SeriesID:      seriesID,
			Name:          "二次先行",
			Method:        entity.TicketSaleMethodLottery,
			SaleStartTime: time.Date(2026, 11, 10, 12, 0, 0, 0, jst),
			SaleEndTime:   time.Date(2026, 11, 20, 23, 59, 0, 0, jst),
		}
		id, outcome := upsertDiscovered(t, repo, ctx, nov10)
		assert.Equal(t, entity.UpsertOutcomeInserted, outcome)
		assert.NotEqual(t, firstID, id)
		assert.Len(t, listOf(t, seriesID), 2)
	})

	// @spec components/entity/ticket-sale/upsert-discovered "Different methods on one day stay separate"
	t.Run("Different methods on one day stay separate", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")

		upsertDiscovered(t, repo, ctx, lottery(seriesID, oct5At18))

		firstCome := &entity.DiscoveredTicketSale{SeriesWide: true,
			TimeZone:      "Asia/Tokyo",
			SeriesID:      seriesID,
			Name:          "一般発売",
			Method:        entity.TicketSaleMethodFirstCome,
			SaleStartTime: oct5At18,
			SaleEndTime:   oct22Close,
		}
		_, outcome := upsertDiscovered(t, repo, ctx, firstCome)
		assert.Equal(t, entity.UpsertOutcomeInserted, outcome)
		assert.Len(t, listOf(t, seriesID), 2)
	})

	t.Run("same instant on different Japan dates stays separate", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")

		// 23:30 and 00:30 JST are an hour apart but on different Japan dates.
		late := lottery(seriesID, time.Date(2026, 10, 5, 23, 30, 0, 0, jst))
		early := lottery(seriesID, time.Date(2026, 10, 6, 0, 30, 0, 0, jst))
		upsertDiscovered(t, repo, ctx, late)
		_, outcome := upsertDiscovered(t, repo, ctx, early)
		assert.Equal(t, entity.UpsertOutcomeInserted, outcome)
	})

	resultDay := func(month time.Month, d int) *time.Time {
		t := time.Date(2026, month, d, 0, 0, 0, 0, time.UTC)
		return &t
	}
	withResult := func(sale *entity.DiscoveredTicketSale, date *time.Time) *entity.DiscoveredTicketSale {
		sale.ResultDate = date
		return sale
	}

	// @spec components/entity/ticket-sale/upsert-discovered "Re-discovery adds a result date"
	t.Run("Re-discovery adds a result date", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")
		firstID, _ := upsertDiscovered(t, repo, ctx, lottery(seriesID, oct5At18))

		id, outcome := upsertDiscovered(t, repo, ctx, withResult(lottery(seriesID, oct5At18), resultDay(time.November, 3)))

		assert.Equal(t, entity.UpsertOutcomeUpdated, outcome)
		assert.Equal(t, firstID, id)
		sales := listOf(t, seriesID)
		require.Len(t, sales, 1)
		assert.Equal(t, resultDay(time.November, 3), sales[0].ResultDate)
	})

	// @spec components/entity/ticket-sale/upsert-discovered "Re-discovery without a result date keeps the stored one"
	t.Run("Re-discovery without a result date keeps the stored one", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")
		upsertDiscovered(t, repo, ctx, withResult(lottery(seriesID, oct5At18), resultDay(time.November, 3)))

		_, outcome := upsertDiscovered(t, repo, ctx, lottery(seriesID, oct5At16))

		assert.Equal(t, entity.UpsertOutcomeUpdated, outcome)
		sales := listOf(t, seriesID)
		require.Len(t, sales, 1)
		assert.Equal(t, resultDay(time.November, 3), sales[0].ResultDate)
	})

	// @spec components/entity/ticket-sale/upsert-discovered "A later end time clears an impossible result date"
	t.Run("A later end time clears an impossible result date", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")
		stored := lottery(seriesID, oct5At18)
		stored.SaleEndTime = time.Date(2026, 10, 20, 23, 59, 0, 0, jst)
		upsertDiscovered(t, repo, ctx, withResult(stored, resultDay(time.October, 22)))

		later := lottery(seriesID, oct5At18)
		later.SaleEndTime = time.Date(2026, 10, 25, 23, 59, 0, 0, jst)
		_, outcome := upsertDiscovered(t, repo, ctx, later)

		assert.Equal(t, entity.UpsertOutcomeUpdated, outcome)
		sales := listOf(t, seriesID)
		require.Len(t, sales, 1)
		assert.True(t, later.SaleEndTime.Equal(sales[0].SaleEndTime))
		assert.Nil(t, sales[0].ResultDate)
	})

	// @spec components/entity/ticket-sale/upsert-discovered "New lottery with a result date"
	t.Run("New lottery with a result date", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")

		_, outcome := upsertDiscovered(t, repo, ctx, withResult(lottery(seriesID, oct5At18), resultDay(time.November, 3)))

		assert.Equal(t, entity.UpsertOutcomeInserted, outcome)
		sales := listOf(t, seriesID)
		require.Len(t, sales, 1)
		assert.Equal(t, resultDay(time.November, 3), sales[0].ResultDate)
		assert.NoError(t, sales[0].Validate())
	})

	t.Run("Result date before the close is rejected", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")

		_, _, err := repo.UpsertDiscovered(ctx, withResult(lottery(seriesID, oct5At18), resultDay(time.October, 20)), time.Now())

		assertAppErrCode(t, err, codes.InvalidArgument)
		assert.Empty(t, listOf(t, seriesID))
	})

	skipped := []struct {
		name string
		sale func(seriesID string) *entity.DiscoveredTicketSale
	}{
		{
			// @spec components/entity/ticket-sale/upsert-discovered "Unknown start"
			name: "Unknown start",
			sale: func(seriesID string) *entity.DiscoveredTicketSale {
				s := lottery(seriesID, time.Time{})
				return s
			},
		},
		{
			// @spec components/entity/ticket-sale/upsert-discovered "First-come sale until sold out"
			name: "First-come sale until sold out",
			sale: func(seriesID string) *entity.DiscoveredTicketSale {
				return &entity.DiscoveredTicketSale{SeriesWide: true,
					TimeZone: "Asia/Tokyo",
					SeriesID: seriesID, Name: "一般発売", Method: entity.TicketSaleMethodFirstCome, SaleStartTime: oct5At18,
				}
			},
		},
		{
			name: "Lottery without a close",
			sale: func(seriesID string) *entity.DiscoveredTicketSale {
				s := lottery(seriesID, oct5At18)
				s.SaleEndTime = time.Time{}
				return s
			},
		},
	}
	for _, tc := range skipped {
		t.Run(tc.name, func(t *testing.T) {
			cleanTables(t, db)
			seriesID := seedSeriesOnly(t, db, "Tour")

			saleID, outcome, err := repo.UpsertDiscovered(ctx, tc.sale(seriesID), time.Now())

			require.NoError(t, err)
			assert.Equal(t, entity.UpsertOutcomeSkipped, outcome)
			assert.Empty(t, saleID)
			assert.Empty(t, listOf(t, seriesID))
		})
	}

	// @spec components/entity/ticket-sale/upsert-discovered "Sale no longer discovered"
	t.Run("Sale no longer discovered", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")

		upsertDiscovered(t, repo, ctx, lottery(seriesID, oct5At18))
		// A later discovery that returns no sales makes no UpsertDiscovered
		// call; the stored sale stays.
		assert.Len(t, listOf(t, seriesID), 1)
	})

	// @spec components/entity/ticket-sale/upsert-discovered "No series"
	t.Run("No series", func(t *testing.T) {
		cleanTables(t, db)

		_, _, err := repo.UpsertDiscovered(ctx, lottery("", oct5At18), time.Now())
		assertAppErrCode(t, err, codes.InvalidArgument)
	})

	// @spec components/entity/ticket-sale/upsert-discovered "No name"
	t.Run("No name", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")
		unnamed := lottery(seriesID, oct5At18)
		unnamed.Name = ""

		_, _, err := repo.UpsertDiscovered(ctx, unnamed, time.Now())
		assertAppErrCode(t, err, codes.InvalidArgument)
		assert.Empty(t, listOf(t, seriesID))
	})

	// @spec components/entity/ticket-sale/upsert-discovered "No time zone"
	t.Run("No time zone", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")
		sale := lottery(seriesID, time.Date(2026, 11, 1, 12, 0, 0, 0, jst))
		sale.SaleEndTime = time.Date(2026, 11, 10, 23, 59, 0, 0, jst)
		sale.TimeZone = ""

		_, _, err := repo.UpsertDiscovered(ctx, sale, time.Now())
		assertAppErrCode(t, err, codes.InvalidArgument)
		assert.Empty(t, listOf(t, seriesID))
	})

	// @spec components/entity/ticket-sale/upsert-discovered "New sale names its events"
	t.Run("New sale names its events", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")
		venueID, artistID := seedVenue(t, db, "Zepp"), seedArtist(t, db, "Artist", mustNewV7())
		miyagi := seedEventForSeries(t, db, seriesID, venueID, artistID, "2027-02-01")
		kanagawa := seedEventForSeries(t, db, seriesID, venueID, artistID, "2027-02-02")
		seedEventForSeries(t, db, seriesID, venueID, artistID, "2027-02-03")

		sale := lottery(seriesID, oct5At18)
		sale.SeriesWide, sale.EventIDs = false, []string{miyagi, kanagawa}
		_, outcome := upsertDiscovered(t, repo, ctx, sale)
		assert.Equal(t, entity.UpsertOutcomeInserted, outcome)

		sales := listOf(t, seriesID)
		require.Len(t, sales, 1)
		assert.ElementsMatch(t, []string{miyagi, kanagawa}, sales[0].EventIDs)
		assert.NoError(t, sales[0].Validate(), "a stored discovered sale reads back valid")
	})

	// @spec components/entity/ticket-sale/upsert-discovered "Re-discovery keeps the events"
	t.Run("Re-discovery keeps the events", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")
		venueID, artistID := seedVenue(t, db, "Zepp"), seedArtist(t, db, "Artist", mustNewV7())
		miyagi := seedEventForSeries(t, db, seriesID, venueID, artistID, "2027-02-01")
		kanagawa := seedEventForSeries(t, db, seriesID, venueID, artistID, "2027-02-02")

		first := lottery(seriesID, oct5At16)
		first.SeriesWide, first.EventIDs = false, []string{miyagi, kanagawa}
		firstID, _ := upsertDiscovered(t, repo, ctx, first)

		id, outcome := upsertDiscovered(t, repo, ctx, lottery(seriesID, oct5At18))
		assert.Equal(t, entity.UpsertOutcomeUpdated, outcome)
		assert.Equal(t, firstID, id)

		sales := listOf(t, seriesID)
		require.Len(t, sales, 1)
		assert.ElementsMatch(t, []string{miyagi, kanagawa}, sales[0].EventIDs)
	})

	// @spec components/entity/ticket-sale/upsert-discovered "Event of another series"
	t.Run("Event of another series", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour A")
		otherSeries := seedSeriesOnly(t, db, "Tour B")
		venueID, artistID := seedVenue(t, db, "Zepp"), seedArtist(t, db, "Artist", mustNewV7())
		foreign := seedEventForSeries(t, db, otherSeries, venueID, artistID, "2027-02-01")

		sale := lottery(seriesID, oct5At18)
		sale.SeriesWide, sale.EventIDs = false, []string{foreign}
		_, _, err := repo.UpsertDiscovered(ctx, sale, time.Now())
		assertAppErrCode(t, err, codes.FailedPrecondition)
		assert.Empty(t, listOf(t, seriesID), "nothing is stored")
	})

	// @spec components/entity/ticket-sale/upsert-discovered "Event of another series"
	t.Run("Event of another series on a known sale", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour A")
		otherSeries := seedSeriesOnly(t, db, "Tour B")
		venueID, artistID := seedVenue(t, db, "Zepp"), seedArtist(t, db, "Artist", mustNewV7())
		foreign := seedEventForSeries(t, db, otherSeries, venueID, artistID, "2027-02-01")
		upsertDiscovered(t, repo, ctx, lottery(seriesID, oct5At16))

		again := lottery(seriesID, oct5At18)
		again.SeriesWide, again.EventIDs = false, []string{foreign}
		_, _, err := repo.UpsertDiscovered(ctx, again, time.Now())
		assertAppErrCode(t, err, codes.FailedPrecondition)
		sales := listOf(t, seriesID)
		require.Len(t, sales, 1)
		assert.True(t, oct5At16.Equal(sales[0].SaleStartTime), "the known sale is not updated")
	})

	// @spec components/entity/ticket-sale/upsert-discovered "Re-discovery keeps a series-wide sale"
	t.Run("Re-discovery keeps a series-wide sale", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")
		venueID, artistID := seedVenue(t, db, "Zepp"), seedArtist(t, db, "Artist", mustNewV7())
		fukuoka := seedEventForSeries(t, db, seriesID, venueID, artistID, "2027-02-03")
		firstID, _ := upsertDiscovered(t, repo, ctx, lottery(seriesID, oct5At16))

		again := lottery(seriesID, oct5At18)
		again.SeriesWide, again.EventIDs = false, []string{fukuoka}
		id, outcome := upsertDiscovered(t, repo, ctx, again)
		assert.Equal(t, entity.UpsertOutcomeUpdated, outcome)
		assert.Equal(t, firstID, id)

		sales := listOf(t, seriesID)
		require.Len(t, sales, 1)
		assert.True(t, sales[0].SeriesWide, "the sale is still series-wide")
		assert.Empty(t, sales[0].EventIDs, "and names no event")
	})

	// @spec components/entity/ticket-sale/upsert-discovered "New series-wide sale"
	t.Run("New series-wide sale", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")

		_, outcome := upsertDiscovered(t, repo, ctx, lottery(seriesID, oct5At18))
		assert.Equal(t, entity.UpsertOutcomeInserted, outcome)

		sales := listOf(t, seriesID)
		require.Len(t, sales, 1)
		assert.True(t, sales[0].SeriesWide)
		assert.Empty(t, sales[0].EventIDs)
		assert.NoError(t, sales[0].Validate())
	})

	// @spec components/entity/ticket-sale/upsert-discovered "Sale left for no event takes the discovered events"
	t.Run("Sale left for no event takes the discovered events", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")
		venueID, artistID := seedVenue(t, db, "Zepp"), seedArtist(t, db, "Artist", mustNewV7())
		gone := seedEventForSeries(t, db, seriesID, venueID, artistID, "2027-02-01")
		fukuoka := seedEventForSeries(t, db, seriesID, venueID, artistID, "2027-02-03")
		known := lottery(seriesID, oct5At16)
		known.SeriesWide, known.EventIDs = false, []string{gone}
		firstID, _ := upsertDiscovered(t, repo, ctx, known)
		_, err := db.Pool.Exec(ctx, `DELETE FROM events WHERE id = $1`, gone)
		require.NoError(t, err)
		sales := listOf(t, seriesID)
		require.Len(t, sales, 1, "the discovered sale stays")
		require.False(t, sales[0].SeriesWide)
		require.Empty(t, sales[0].EventIDs, "and is for no event")

		again := lottery(seriesID, oct5At18)
		again.SeriesWide, again.EventIDs = false, []string{fukuoka}
		id, outcome := upsertDiscovered(t, repo, ctx, again)
		assert.Equal(t, entity.UpsertOutcomeUpdated, outcome)
		assert.Equal(t, firstID, id)
		sales = listOf(t, seriesID)
		require.Len(t, sales, 1)
		assert.Equal(t, []string{fukuoka}, sales[0].EventIDs)
		assert.False(t, sales[0].SeriesWide)

		// A sale that names events keeps them: a later discovery changes nothing.
		upsertDiscovered(t, repo, ctx, lottery(seriesID, oct5At16))
		sales = listOf(t, seriesID)
		require.Len(t, sales, 1)
		assert.Equal(t, []string{fukuoka}, sales[0].EventIDs)
		assert.False(t, sales[0].SeriesWide)
	})

	t.Run("Sale left for no event takes the series-wide attribute", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")
		venueID, artistID := seedVenue(t, db, "Zepp"), seedArtist(t, db, "Artist", mustNewV7())
		gone := seedEventForSeries(t, db, seriesID, venueID, artistID, "2027-02-01")
		known := lottery(seriesID, oct5At16)
		known.SeriesWide, known.EventIDs = false, []string{gone}
		upsertDiscovered(t, repo, ctx, known)
		_, err := db.Pool.Exec(ctx, `DELETE FROM events WHERE id = $1`, gone)
		require.NoError(t, err)

		upsertDiscovered(t, repo, ctx, lottery(seriesID, oct5At18))

		sales := listOf(t, seriesID)
		require.Len(t, sales, 1)
		assert.True(t, sales[0].SeriesWide)
		assert.Empty(t, sales[0].EventIDs)
	})

	// An event's removal locks the event, then deletes the sales it empties. A
	// re-discovery that held the sale's row while it waited for the event
	// would deadlock with it, so it takes the event first.
	t.Run("Re-discovery waits for an event before it locks the sale", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")
		venueID, artistID := seedVenue(t, db, "Zepp"), seedArtist(t, db, "Artist", mustNewV7())
		eventID := seedEventForSeries(t, db, seriesID, venueID, artistID, "2027-02-01")
		known := lottery(seriesID, oct5At16)
		known.SeriesWide, known.EventIDs = false, []string{eventID}
		saleID, _ := upsertDiscovered(t, repo, ctx, known)

		removal, err := db.Pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = removal.Rollback(ctx) }()
		_, err = removal.Exec(ctx, `SELECT 1 FROM events WHERE id = $1 FOR UPDATE`, eventID)
		require.NoError(t, err)

		again := lottery(seriesID, oct5At18)
		again.SeriesWide, again.EventIDs = false, []string{eventID}
		done := make(chan error, 1)
		go func() {
			_, _, err := repo.UpsertDiscovered(ctx, again, time.Now())
			done <- err
		}()
		select {
		case err := <-done:
			t.Fatalf("the re-discovery did not wait for the locked event: %v", err)
		case <-time.After(500 * time.Millisecond):
		}

		// The removal can still take the sale's row: the re-discovery holds none.
		_, err = removal.Exec(ctx, `SELECT 1 FROM ticket_sales WHERE id = $1 FOR UPDATE NOWAIT`, string(saleID))
		require.NoError(t, err, "the waiting re-discovery holds the sale's row")
		require.NoError(t, removal.Rollback(ctx))
		require.NoError(t, <-done)
	})

	// @spec components/entity/ticket-sale/upsert-discovered "Event gone during the search"
	t.Run("Event gone during the search", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")
		venueID, artistID := seedVenue(t, db, "Zepp"), seedArtist(t, db, "Artist", mustNewV7())
		kept := seedEventForSeries(t, db, seriesID, venueID, artistID, "2027-02-01")

		sale := lottery(seriesID, oct5At18)
		sale.SeriesWide, sale.EventIDs = false, []string{kept, mustNewV7()}
		_, outcome := upsertDiscovered(t, repo, ctx, sale)
		assert.Equal(t, entity.UpsertOutcomeInserted, outcome)
		sales := listOf(t, seriesID)
		require.Len(t, sales, 1)
		assert.Equal(t, []string{kept}, sales[0].EventIDs, "the event that is gone is left out")

		// Every named event gone: the sale is skipped, not stored for every event.
		other := lottery(seriesID, oct5At18.AddDate(0, 0, 3))
		other.SeriesWide, other.EventIDs = false, []string{mustNewV7()}
		id, outcome, err := repo.UpsertDiscovered(ctx, other, time.Now())
		require.NoError(t, err)
		assert.Equal(t, entity.UpsertOutcomeSkipped, outcome)
		assert.Empty(t, id)
		assert.Len(t, listOf(t, seriesID), 1)

		// A known sale found again with an event that is gone is still updated.
		again := lottery(seriesID, oct5At16)
		again.SeriesWide, again.EventIDs = false, []string{mustNewV7()}
		_, outcome = upsertDiscovered(t, repo, ctx, again)
		assert.Equal(t, entity.UpsertOutcomeUpdated, outcome)
	})

	// @spec components/entity/ticket-sale/upsert-discovered "Unknown series"
	t.Run("Unknown series", func(t *testing.T) {
		cleanTables(t, db)

		_, _, err := repo.UpsertDiscovered(ctx, lottery(mustNewV7(), oct5At18), time.Now())
		assertAppErrCode(t, err, codes.FailedPrecondition)
	})

	// @spec components/entity/ticket-sale/upsert-discovered "Series of an Organizer"
	t.Run("Series of an Organizer", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seriesOf(t, db, seedPublishedEvent(t, db))

		_, _, err := repo.UpsertDiscovered(ctx, lottery(seriesID, oct5At18), time.Now())
		assertAppErrCode(t, err, codes.FailedPrecondition)
		assert.Empty(t, listOf(t, seriesID))
	})
}

// TestTicketSaleRepository_UpsertDiscovered_FindTime proves the
// find time is set on insert and never changed by a re-discovery.
//
// @spec components/entity/ticket-sale "Re-discovery keeps the find time"
func TestTicketSaleRepository_UpsertDiscovered_FindTime(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	repo := rdb.NewTicketSaleRepository(db, testAnnouncer)
	ctx := context.Background()
	t0 := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)

	seriesID := seedSeriesOnly(t, db, "TourCA")

	before := time.Now().UTC().Add(-time.Second)
	upsertDiscovered(t, repo, ctx, &entity.DiscoveredTicketSale{SeriesWide: true,
		TimeZone: "Asia/Tokyo",
		SeriesID: seriesID, Name: "先行抽選", Method: entity.TicketSaleMethodLottery,
		SaleStartTime: t0, SaleEndTime: t0.Add(72 * time.Hour),
	})
	after := time.Now().UTC().Add(time.Second)

	sales, err := repo.ListBySeries(ctx, seriesID)
	require.NoError(t, err)
	require.Len(t, sales, 1)
	require.NotNil(t, sales[0].FindTime)
	assert.True(t, sales[0].FindTime.After(before) && sales[0].FindTime.Before(after),
		"the discovered time is the time of the first store")
	first := *sales[0].FindTime

	upsertDiscovered(t, repo, ctx, &entity.DiscoveredTicketSale{SeriesWide: true,
		TimeZone: "Asia/Tokyo",
		SeriesID: seriesID, Name: "先行抽選", Method: entity.TicketSaleMethodLottery,
		SaleStartTime: t0, SaleEndTime: t0.Add(96 * time.Hour),
	})

	sales, err = repo.ListBySeries(ctx, seriesID)
	require.NoError(t, err)
	require.Len(t, sales, 1)
	assert.Equal(t, first.UTC(), sales[0].FindTime.UTC(), "the discovered time does not change on update")
}

func TestTicketSaleRepository_ListBySeries(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	repo := rdb.NewTicketSaleRepository(db, testAnnouncer)
	ctx := context.Background()
	jst := time.FixedZone("JST", 9*60*60)

	// @spec components/entity/ticket-sale/list-by-series "Series with two sales"
	t.Run("Series with two sales", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")

		nov10 := time.Date(2026, 11, 10, 12, 0, 0, 0, jst)
		oct5 := time.Date(2026, 10, 5, 18, 0, 0, 0, jst)
		// Insert the later one first so the order comes from the query.
		upsertDiscovered(t, repo, ctx, &entity.DiscoveredTicketSale{SeriesWide: true,
			TimeZone: "Asia/Tokyo",
			SeriesID: seriesID, Name: "二次先行", Method: entity.TicketSaleMethodLottery,
			SaleStartTime: nov10, SaleEndTime: nov10.Add(72 * time.Hour),
		})
		upsertDiscovered(t, repo, ctx, &entity.DiscoveredTicketSale{SeriesWide: true,
			TimeZone: "Asia/Tokyo",
			SeriesID: seriesID, Name: "先行抽選", Method: entity.TicketSaleMethodLottery,
			SaleStartTime: oct5, SaleEndTime: oct5.Add(72 * time.Hour),
		})

		sales, err := repo.ListBySeries(ctx, seriesID)
		require.NoError(t, err)
		require.Len(t, sales, 2)
		assert.True(t, oct5.Equal(sales[0].SaleStartTime))
		assert.True(t, nov10.Equal(sales[1].SaleStartTime))
	})

	t.Run("an Organizer's sale comes with its events", func(t *testing.T) {
		cleanTables(t, db)
		eventID := seedPublishedEvent(t, db)
		created := createSale(t, db, newSaleFor(t, db, entity.TicketSaleMethodLottery, saleWindowStart, saleWindowStart.Add(5*24*time.Hour), eventID))

		sales, err := repo.ListBySeries(ctx, seriesOf(t, db, eventID))
		require.NoError(t, err)
		require.Len(t, sales, 1)
		assert.Equal(t, created.ID, sales[0].ID)
		assert.False(t, sales[0].IsDiscovered())
		assert.Equal(t, []string{eventID}, sales[0].EventIDs)
	})

	// @spec components/entity/ticket-sale/list-by-series "Series with no sale"
	t.Run("Series with no sale", func(t *testing.T) {
		cleanTables(t, db)
		seriesID := seedSeriesOnly(t, db, "Tour")

		sales, err := repo.ListBySeries(ctx, seriesID)
		require.NoError(t, err)
		assert.Empty(t, sales)
	})

	// @spec components/entity/ticket-sale/list-by-series "No series given"
	t.Run("No series given", func(t *testing.T) {
		_, err := repo.ListBySeries(ctx, "")
		assertAppErrCode(t, err, codes.InvalidArgument)
	})
}

func TestTicketSaleRepository_ListWithPendingMilestones(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	repo := rdb.NewTicketSaleRepository(db, testAnnouncer)
	ctx := context.Background()
	now := time.Now().Truncate(time.Minute)
	lookahead := 7 * 24 * time.Hour
	lookback := 2 * time.Hour
	const day = 24 * time.Hour

	discovered := func(t *testing.T, method entity.TicketSaleMethod, start, end time.Time) entity.TicketSaleID {
		t.Helper()
		id, _ := upsertDiscovered(t, repo, ctx, &entity.DiscoveredTicketSale{SeriesWide: true,
			TimeZone: "Asia/Tokyo",
			SeriesID: seedSeriesOnly(t, db, "Tour"), Name: "オフィシャル先行", Method: method,
			SaleStartTime: start, SaleEndTime: end,
		})
		return id
	}

	// @spec components/entity/ticket-sale/list-with-pending-milestones "Opened days ago, closes tomorrow"
	t.Run("Opened days ago, closes tomorrow", func(t *testing.T) {
		cleanTables(t, db)
		id := discovered(t, entity.TicketSaleMethodLottery, now.Add(-10*day), now.Add(day))

		sales, err := repo.ListWithPendingMilestones(ctx, time.Now(), lookahead, lookback)
		require.NoError(t, err)
		assert.Equal(t, []entity.TicketSaleID{id}, saleIDs(sales))
	})

	// @spec components/entity/ticket-sale/list-with-pending-milestones "Opens beyond the lookahead"
	t.Run("Opens beyond the lookahead", func(t *testing.T) {
		cleanTables(t, db)
		discovered(t, entity.TicketSaleMethodFirstCome, now.Add(10*day), now.Add(12*day))

		sales, err := repo.ListWithPendingMilestones(ctx, time.Now(), lookahead, lookback)
		require.NoError(t, err)
		assert.Empty(t, sales)
	})

	// @spec components/entity/ticket-sale/list-with-pending-milestones "All milestones long past"
	t.Run("All milestones long past", func(t *testing.T) {
		cleanTables(t, db)
		discovered(t, entity.TicketSaleMethodFirstCome, now.Add(-5*time.Hour), now.Add(-3*time.Hour))

		sales, err := repo.ListWithPendingMilestones(ctx, time.Now(), lookahead, lookback)
		require.NoError(t, err)
		assert.Empty(t, sales)
	})

	// @spec components/entity/ticket-sale/list-with-pending-milestones "Latest milestone just past"
	t.Run("Latest milestone just past", func(t *testing.T) {
		cleanTables(t, db)
		id := discovered(t, entity.TicketSaleMethodFirstCome, now.Add(-5*time.Hour), now.Add(-time.Hour))

		sales, err := repo.ListWithPendingMilestones(ctx, time.Now(), lookahead, lookback)
		require.NoError(t, err)
		assert.Equal(t, []entity.TicketSaleID{id}, saleIDs(sales))
	})

	// lotteryWithResult stores a discovered lottery with the given window and
	// result date.
	lotteryWithResult := func(t *testing.T, start, end time.Time, result time.Time) {
		t.Helper()
		upsertDiscovered(t, repo, ctx, &entity.DiscoveredTicketSale{SeriesWide: true,
			TimeZone: "Asia/Tokyo",
			SeriesID: seedSeriesOnly(t, db, "Tour"), Name: "オフィシャル先行", Method: entity.TicketSaleMethodLottery,
			SaleStartTime: start, SaleEndTime: end, ResultDate: &result,
		})
	}

	// @spec components/entity/ticket-sale/list-with-pending-milestones "Result date was yesterday in Japan"
	// The database clock cannot be frozen at 02:30 on 13 October, so the result
	// date is the day before the Japan-time day of now minus the lookback, which
	// is what 12 October is at that moment.
	t.Run("Result date was yesterday in Japan", func(t *testing.T) {
		cleanTables(t, db)
		yesterday := japanDate(now.Add(-lookback)).AddDate(0, 0, -1)
		lotteryWithResult(t, now.Add(-20*day), now.Add(-12*day), yesterday)

		sales, err := repo.ListWithPendingMilestones(ctx, time.Now(), lookahead, lookback)
		require.NoError(t, err)
		assert.Empty(t, sales)
	})

	// @spec components/entity/ticket-sale/list-with-pending-milestones "Closed lottery with its result date ahead"
	t.Run("Closed lottery with its result date ahead", func(t *testing.T) {
		cleanTables(t, db)
		lotteryWithResult(t, now.Add(-15*day), now.Add(-5*day), japanDate(now.Add(day)))

		sales, err := repo.ListWithPendingMilestones(ctx, time.Now(), lookahead, lookback)
		require.NoError(t, err)
		assert.Empty(t, sales)
	})

	// @spec components/entity/ticket-sale/list-with-pending-milestones "Result date long past"
	t.Run("Result date long past", func(t *testing.T) {
		cleanTables(t, db)
		lotteryWithResult(t, now.Add(-30*day), now.Add(-20*day), japanDate(now.Add(-10*day)))

		sales, err := repo.ListWithPendingMilestones(ctx, time.Now(), lookahead, lookback)
		require.NoError(t, err)
		assert.Empty(t, sales)
	})

	// @spec components/entity/ticket-sale/list-with-pending-milestones "Organizer's sale opening tomorrow"
	t.Run("Organizer's sale opening tomorrow", func(t *testing.T) {
		cleanTables(t, db)
		eventID := seedPublishedEvent(t, db)
		sale := createSale(t, db, newSaleFor(t, db, entity.TicketSaleMethodLottery, now.Add(day), now.Add(6*day), eventID))

		sales, err := repo.ListWithPendingMilestones(ctx, time.Now(), lookahead, lookback)
		require.NoError(t, err)
		require.Equal(t, []entity.TicketSaleID{sale.ID}, saleIDs(sales))
		assert.Equal(t, []string{eventID}, sales[0].EventIDs, "the sale comes with its events")
	})

	// @spec components/entity/ticket-sale/list-with-pending-milestones "Organizer's sale of a cancelled Series"
	t.Run("Organizer's sale of a cancelled Series", func(t *testing.T) {
		cleanTables(t, db)
		eventID := seedFirstPartyEvents(t, db, "CANCELLED")[0]
		createSale(t, db, newSaleFor(t, db, entity.TicketSaleMethodLottery, now.Add(day), now.Add(6*day), eventID))

		sales, err := repo.ListWithPendingMilestones(ctx, time.Now(), lookahead, lookback)
		require.NoError(t, err)
		assert.Empty(t, sales)
	})

	// @spec components/entity/ticket-sale/list-with-pending-milestones "Nothing pending"
	t.Run("Nothing pending", func(t *testing.T) {
		cleanTables(t, db)

		sales, err := repo.ListWithPendingMilestones(ctx, time.Now(), lookahead, lookback)
		require.NoError(t, err)
		assert.Empty(t, sales)
	})

	// @spec components/entity/ticket-sale/list-with-pending-milestones "Zero lookahead"
	t.Run("Zero lookahead", func(t *testing.T) {
		_, err := repo.ListWithPendingMilestones(ctx, time.Now(), 0, lookback)
		assertAppErrCode(t, err, codes.InvalidArgument)
	})

	// @spec components/entity/ticket-sale/list-with-pending-milestones "Negative lookback"
	t.Run("Negative lookback", func(t *testing.T) {
		_, err := repo.ListWithPendingMilestones(ctx, time.Now(), lookahead, -time.Hour)
		assertAppErrCode(t, err, codes.InvalidArgument)
	})
}

// ----- test seed helpers specific to discovered ticket sale tests -----

// upsertDiscovered calls repo.UpsertDiscovered and fails the test on error.
func upsertDiscovered(t *testing.T, repo *rdb.TicketSaleRepository, ctx context.Context, sale *entity.DiscoveredTicketSale) (entity.TicketSaleID, entity.UpsertOutcome) {
	t.Helper()
	id, outcome, err := repo.UpsertDiscovered(ctx, sale, time.Now())
	require.NoError(t, err)
	return id, outcome
}

// seedSeriesOnly inserts a bare discovered series row (no Organizer) and
// returns its ID.
func seedSeriesOnly(t *testing.T, db *rdb.Database, title string) string {
	t.Helper()
	ctx := context.Background()
	seriesID := mustNewV7()
	_, err := db.Pool.Exec(ctx,
		`INSERT INTO series (id, title, type) VALUES ($1, $2, 'SINGLE')`,
		seriesID, title,
	)
	require.NoError(t, err)
	return seriesID
}

// seedEventForSeries inserts an event belonging to the given series and links
// the artist via concert_artists. Returns the event ID.
func seedEventForSeries(t *testing.T, db *rdb.Database, seriesID, venueID, artistID, date string) string {
	t.Helper()
	ctx := context.Background()
	eventID := mustNewV7()
	_, err := db.Pool.Exec(ctx,
		`INSERT INTO events (id, series_id, venue_id, local_event_date) VALUES ($1, $2, $3, $4)`,
		eventID, seriesID, venueID, date,
	)
	require.NoError(t, err)
	_, err = db.Pool.Exec(ctx, `INSERT INTO concerts (event_id) VALUES ($1)`, eventID)
	require.NoError(t, err)
	_, err = db.Pool.Exec(ctx,
		`INSERT INTO concert_artists (event_id, artist_id) VALUES ($1, $2)`,
		eventID, artistID,
	)
	require.NoError(t, err)
	return eventID
}

// mustNewV7 generates a new UUIDv7 string, panicking on entropy failure.
func mustNewV7() string {
	return uuid.NewV7().String()
}

// assertAppErrCode asserts err is an apperr carrying the given code.
func assertAppErrCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	require.Error(t, err)
	var ae *apperr.AppErr
	require.ErrorAs(t, err, &ae)
	assert.Equal(t, want, ae.Code, "got error: %v", err)
}

// An event an Organizer prepares is still an event of its discovered series
// for that series' sales: discovery must neither fail on it nor see the
// Organizer's preparation.
func TestTicketSaleRepository_UpsertDiscovered_EventBeingPrepared(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	f := newAuthoredFixture(t, db)
	discovered, _ := f.discovered(authoredFirstDate, hourAt(18))
	var seriesID string
	require.NoError(t, db.Pool.QueryRow(f.ctx, `SELECT series_id FROM events WHERE id = $1`, discovered).Scan(&seriesID))
	f.prepare(discovered, authoredFirstDate, hourAt(18))
	repo := rdb.NewTicketSaleRepository(db, testAnnouncer)
	now := time.Now().Truncate(time.Minute)

	id, _, err := repo.UpsertDiscovered(f.ctx, &entity.DiscoveredTicketSale{
		SeriesID: seriesID, Name: "FC先行", Method: entity.TicketSaleMethodLottery, TimeZone: "Asia/Tokyo",
		SaleStartTime: now.Add(24 * time.Hour), SaleEndTime: now.Add(48 * time.Hour),
		EventIDs: []string{discovered},
	}, now)

	require.NoError(t, err)
	sale, err := repo.Get(f.ctx, id)
	require.NoError(t, err)
	assert.Equal(t, []string{discovered}, sale.EventIDs)
}
