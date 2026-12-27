package rdb_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
)

// seedBeingSold lists the Ticket and allocates the listing to a new Won resale
// entry of another fan for the Ticket's stock, so the Ticket is being sold,
// and returns the entry's id.
func seedBeingSold(t *testing.T, db *rdb.Database, ticketID entity.TicketID) string {
	t.Helper()
	ctx := context.Background()
	var userID, stockID string
	require.NoError(t, db.Pool.QueryRow(ctx,
		`SELECT t.user_id, o.ticket_stock_id FROM tickets t JOIN orders o ON o.id = t.order_id WHERE t.id = $1`,
		string(ticketID)).Scan(&userID, &stockID))
	orderID := insertOrder(t, db, &stockFixture{ID: entity.TicketStockID(stockID)}, orderSeed{amount: 3000})
	entryID := entity.NewID()
	_, err := db.Pool.Exec(ctx, `INSERT INTO resale_entries (id, order_id, state, draw_time, create_time) VALUES ($1, $2, 2, $3, $4)`,
		entryID, string(orderID), resaleDrawTime, resaleApplyTime)
	require.NoError(t, err)
	_, err = db.Pool.Exec(ctx, `INSERT INTO resale_listings (id, ticket_id, user_id, ticket_stock_id, price, status, create_time, resale_entry_id)
		VALUES ($1, $2, $3, $4, 3000, 1, $5, $6)`, entity.NewID(), string(ticketID), userID, stockID, resaleApplyTime, entryID)
	require.NoError(t, err)
	return entryID
}

// drawAll draws the stock as its last draw.
func drawAll(ctx context.Context, repo *rdb.ResaleEntryRepository, stockID entity.TicketStockID) (entity.ResaleDrawOutcome, error) {
	return repo.DrawUnderLock(ctx, stockID, resaleDrawTime, func(es []*entity.ResaleEntry, free []entity.ResaleListingID) entity.ResaleDrawOutcome {
		return entity.DrawResale(es, free, resaleDrawTime, true, false)
	})
}

func TestResale_AdmittedTicket(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	entries := rdb.NewResaleEntryRepository(db, testAnnouncer)
	issuance := rdb.NewIssuanceRepository(db, testAnnouncer)
	setAdmitted := func(t *testing.T, ticketID string) {
		t.Helper()
		_, err := db.Pool.Exec(ctx, `UPDATE tickets SET admit_time = $2 WHERE id = $1`, ticketID, resaleDrawTime)
		require.NoError(t, err)
	}

	t.Run("a ticket being sold is not admitted and nothing is announced", func(t *testing.T) {
		// @spec components/entity/ticket/admit "Ticket being sold"
		sold := seedSoldOutType(t, db, 1)
		ticket := sold.tickets[0]
		scanner := seedScanner(t, db, sold.f.EventID)
		seedBeingSold(t, db, ticket.ID)
		mark := announcementMark(t, db)

		result, err := rdb.NewTicketRepository(db, testAnnouncer).Admit(ctx, ticket.ID, scanner.ID, resaleDrawTime)

		require.NoError(t, err)
		assert.Equal(t, entity.AdmitResult{Outcome: entity.AdmitOutcomeBeingSold}, result)
		var admitted bool
		require.NoError(t, db.Pool.QueryRow(ctx, `SELECT admit_time IS NOT NULL FROM tickets WHERE id = $1`, string(ticket.ID)).Scan(&admitted))
		assert.False(t, admitted)
		assert.Empty(t, announcementsSince(t, db, mark, entity.SubjectTicketAdmitted))
	})

	t.Run("a draw leaves the listing of an admitted ticket", func(t *testing.T) {
		// @spec components/usecase/resale-entry/draw "Listing of an admitted ticket"
		f := seedResaleStock(t, db, 4, 4)
		seller := seedResoldSeller(t, db, f)
		enterResale(t, db, entries, f, 1)
		setAdmitted(t, seller.listedTicket)

		out, err := drawAll(ctx, entries, f.ID)

		require.NoError(t, err)
		assert.Empty(t, out.Winners)
		assert.Empty(t, listingEntry(t, db, seller.listing))
	})

	t.Run("a ticket admitted after the draw read its listing", func(t *testing.T) {
		// @spec components/entity/resale-entry/persist-draw-outcome "Ticket admitted meanwhile"
		f := seedResaleStock(t, db, 4, 4)
		seller := seedResoldSeller(t, db, f)
		entry := enterResale(t, db, entries, f, 1)
		setAdmitted(t, seller.listedTicket)

		err := entries.PersistDrawOutcome(ctx, f.ID, resaleDrawTime, entity.ResaleDrawOutcome{
			Winners: []entity.ResaleWin{{Entry: entry, Listings: []entity.ResaleListingID{seller.listing}}},
		})

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		got, err := entries.Get(ctx, entry.ID)
		require.NoError(t, err)
		assert.Equal(t, entity.ResaleEntryStateEntered, got.State, "nothing is recorded")
		assert.Empty(t, listingEntry(t, db, seller.listing))
	})

	t.Run("an admitted ticket is never issued to another fan", func(t *testing.T) {
		// @spec components/entity/order/issue "Listed ticket already admitted"
		f := seedResaleStock(t, db, 4, 4)
		seller := seedResoldSeller(t, db, f)
		entry := enterResale(t, db, entries, f, 1)
		_, err := drawAll(ctx, entries, f.ID)
		require.NoError(t, err)
		// The rules keep this from happening: the Ticket is being sold.
		setAdmitted(t, seller.listedTicket)
		order, issued, settlement := issuanceOf(t, db, entry.Order, f.EventID)

		err = issuance.Issue(ctx, order, issued, settlement)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		var status, stored int
		require.NoError(t, db.Pool.QueryRow(ctx, `SELECT status FROM orders WHERE id = $1`, string(order.ID)).Scan(&status))
		require.NoError(t, db.Pool.QueryRow(ctx, `SELECT count(*) FROM tickets WHERE order_id = $1`, string(order.ID)).Scan(&stored))
		assert.Equal(t, int(entity.OrderStatusPending), status)
		assert.Zero(t, stored, "no Ticket is stored")
		assert.Equal(t, entity.ResaleListingStatusListed, listingStatus(t, db, seller.listing))
	})
}

// TestTicketRepository_Admit_WaitsForTicketLock admits a Ticket while a draw
// holds its row lock: the draw allocates the Ticket's listing and commits, and
// only then Admit decides, seeing what the draw stored.
func TestTicketRepository_Admit_WaitsForTicketLock(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	entries := rdb.NewResaleEntryRepository(db, testAnnouncer)
	tickets := rdb.NewTicketRepository(db, testAnnouncer)
	// @spec components/entity/resale-entry/persist-draw-outcome "Draw and admission at the same moment"
	f := seedResaleStock(t, db, 4, 4)
	seller := seedResoldSeller(t, db, f)
	entry := enterResale(t, db, entries, f, 1)
	scanner := seedScanner(t, db, f.EventID)

	draw, err := db.Pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = draw.Rollback(ctx) }()
	var drawPID int
	require.NoError(t, draw.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&drawPID))
	_, err = draw.Exec(ctx, `SELECT id FROM tickets WHERE id = $1 FOR UPDATE`, seller.listedTicket)
	require.NoError(t, err)
	_, err = draw.Exec(ctx, `UPDATE resale_entries SET state = $2, draw_time = $3 WHERE id = $1`,
		string(entry.ID), int16(entity.ResaleEntryStateWon), resaleDrawTime)
	require.NoError(t, err)
	_, err = draw.Exec(ctx, `UPDATE resale_listings SET resale_entry_id = $2 WHERE id = $1`, string(seller.listing), string(entry.ID))
	require.NoError(t, err)

	var (
		admitted entity.AdmitResult
		admitErr error
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		admitted, admitErr = tickets.Admit(ctx, entity.TicketID(seller.listedTicket), scanner.ID, resaleDrawTime.Add(time.Minute))
	}()
	require.Eventually(t, func() bool {
		var waiting bool
		err := db.Pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY (pg_blocking_pids(pid)))`, drawPID).Scan(&waiting)
		return err == nil && waiting
	}, 10*time.Second, 10*time.Millisecond, "Admit waits for the draw")
	require.NoError(t, draw.Commit(ctx))
	<-done

	require.NoError(t, admitErr)
	assert.Equal(t, entity.AdmitResult{Outcome: entity.AdmitOutcomeBeingSold}, admitted)
}

// TestResale_DrawAndAdmitAtOnce runs a draw and an admission of the same
// Ticket at the same time: exactly one of them wins.
func TestResale_DrawAndAdmitAtOnce(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	entries := rdb.NewResaleEntryRepository(db, testAnnouncer)
	tickets := rdb.NewTicketRepository(db, testAnnouncer)
	// @spec components/entity/resale-entry/persist-draw-outcome "Draw and admission at the same moment"
	for range 20 {
		f := seedResaleStock(t, db, 4, 4)
		seller := seedResoldSeller(t, db, f)
		enterResale(t, db, entries, f, 1)
		scanner := seedScanner(t, db, f.EventID)

		var (
			wg       sync.WaitGroup
			drawn    entity.ResaleDrawOutcome
			admitted entity.AdmitResult
			errs     [2]error
		)
		start := make(chan struct{})
		wg.Go(func() {
			<-start
			drawn, errs[0] = drawAll(ctx, entries, f.ID)
		})
		wg.Go(func() {
			<-start
			admitted, errs[1] = tickets.Admit(ctx, entity.TicketID(seller.listedTicket), scanner.ID, resaleDrawTime.Add(time.Minute))
		})
		close(start)
		wg.Wait()
		require.NoError(t, errs[0])
		require.NoError(t, errs[1])

		if admitted.Outcome == entity.AdmitOutcomeAdmitted {
			assert.Empty(t, drawn.Winners, "admitted, so the draw records no winner")
		} else {
			assert.Equal(t, entity.AdmitOutcomeBeingSold, admitted.Outcome)
			assert.Len(t, drawn.Winners, 1, "allocated, so Admit reports BeingSold")
		}
	}
}

// TestResale_IssueAndAdmitAtOnce runs the issue of a won resale entry and an
// admission of the listed Ticket at the same time: the Ticket is never
// admitted.
func TestResale_IssueAndAdmitAtOnce(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	entries := rdb.NewResaleEntryRepository(db, testAnnouncer)
	issuance := rdb.NewIssuanceRepository(db, testAnnouncer)
	tickets := rdb.NewTicketRepository(db, testAnnouncer)
	for range 20 {
		f := seedResaleStock(t, db, 4, 4)
		seller := seedResoldSeller(t, db, f)
		entry := enterResale(t, db, entries, f, 1)
		_, err := drawAll(ctx, entries, f.ID)
		require.NoError(t, err)
		order, issued, settlement := issuanceOf(t, db, entry.Order, f.EventID)
		scanner := seedScanner(t, db, f.EventID)

		var (
			wg       sync.WaitGroup
			admitted entity.AdmitResult
			errs     [2]error
		)
		start := make(chan struct{})
		wg.Go(func() {
			<-start
			errs[0] = issuance.Issue(ctx, order, issued, settlement)
		})
		wg.Go(func() {
			<-start
			admitted, errs[1] = tickets.Admit(ctx, entity.TicketID(seller.listedTicket), scanner.ID, resaleDrawTime.Add(time.Minute))
		})
		close(start)
		wg.Wait()
		require.NoError(t, errs[0])
		require.NoError(t, errs[1])

		assert.Contains(t, []entity.AdmitOutcome{entity.AdmitOutcomeBeingSold, entity.AdmitOutcomeVoided}, admitted.Outcome,
			"being sold before the issue, Voided after it")
	}
}
