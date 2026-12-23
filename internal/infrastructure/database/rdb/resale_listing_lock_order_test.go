package rdb_test

import (
	"context"
	"sync"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// listingOfOtherTicket returns a new listing of the seller's Ticket that is
// not listed yet.
func listingOfOtherTicket(f *stockFixture, s resoldSeller) *entity.ResaleListing {
	ticket := &entity.Ticket{ID: entity.TicketID(s.otherTicket), OrderID: s.orderID, UserID: s.userID, EventID: f.EventID}
	return entity.NewResaleListing(ticket, f.ID, f.SeatType, resaleApplyTime)
}

// An issuance of a won resale entry sells one Ticket of a fan's Order and
// locks that Order after the stock, while the same fan lists the Order's
// other Ticket. The stock's lock is held while the issuance and then the
// listing queue for it, the order in which the old lock order of
// ResaleListing.Create (Order, Ticket, then the stock through the foreign
// key) deadlocked every time. Both calls must succeed, in all 50 runs.
//
// @spec components/entity/resale-listing/create "Listing while resold tickets are issued"
func TestResaleListingRepository_ListingWhileResoldTicketsAreIssued(t *testing.T) {
	t.Parallel()
	db := newTestDBWithPool(t, 8)
	ctx := context.Background()
	entries := rdb.NewResaleEntryRepository(db, testAnnouncer)
	issuance := rdb.NewIssuanceRepository(db, testAnnouncer)
	listings := rdb.NewResaleListingRepository(db, testAnnouncer)

	for range 50 {
		f := seedResaleStock(t, db, 4, 4)
		seller := seedResoldSeller(t, db, f)
		entry := enterResale(t, db, entries, f, 1)
		require.NoError(t, entries.PersistDrawOutcome(ctx, f.ID, resaleDrawTime, entity.ResaleDrawOutcome{
			Winners: []entity.ResaleWin{{Entry: entry, Listings: []entity.ResaleListingID{seller.listing}}},
		}))
		order, issued, settlement := issuanceOf(t, db, entry.Order, f.EventID)
		listing := listingOfOtherTicket(f, seller)

		release := holdStockLock(t, db, f.ID)
		var wg sync.WaitGroup
		var issueErr, listErr error
		var listed *entity.ResaleListing
		wg.Go(func() { issueErr = issuance.Issue(ctx, order, issued, settlement) })
		waitForLockWaiters(t, db, 1)
		wg.Go(func() { listed, listErr = listings.Create(ctx, listing) })
		waitForLockWaiters(t, db, 2)
		release()
		wg.Wait()

		require.NoError(t, issueErr, "the issuance completes")
		require.NoError(t, listErr, "the listing is stored")
		assert.Equal(t, entity.ResaleListingStatusListed, listed.Status)
		assert.Equal(t, entity.ResaleListingStatusSold, listingStatus(t, db, seller.listing))
	}
}

// Another fan's commit of a Checkout for the same stock holds the stock's
// lock while a fan lists their Ticket of it. Both succeed.
//
// @spec components/entity/resale-listing/create "Listing while another fan commits a checkout"
func TestResaleListingRepository_ListingWhileAnotherFanCommits(t *testing.T) {
	t.Parallel()
	db := newTestDBWithPool(t, 8)
	ctx := context.Background()
	checkouts := rdb.NewCheckoutRepository(db, testAnnouncer)
	listings := rdb.NewResaleListingRepository(db, testAnnouncer)

	f := seedStock(t, db, entity.TicketSaleMethodFirstCome, 150, 4)
	seller := seedResoldSeller(t, db, f)
	held, err := checkouts.GetOrCreateHeld(ctx, f.ID, f.SaleID, nextFan(t, db), 2, nil)
	require.NoError(t, err)
	listing := listingOfOtherTicket(f, seller)

	release := holdStockLock(t, db, f.ID)
	var wg sync.WaitGroup
	var commitErr, listErr error
	var outcome entity.CommitOutcome
	wg.Go(func() { outcome, commitErr = checkouts.Commit(ctx, held.ID) })
	waitForLockWaiters(t, db, 1)
	wg.Go(func() { _, listErr = listings.Create(ctx, listing) })
	waitForLockWaiters(t, db, 2)
	release()
	wg.Wait()

	require.NoError(t, commitErr)
	assert.Equal(t, entity.CommitOutcomeCommitted, outcome, "the checkout is committed")
	require.NoError(t, listErr)
	assert.Equal(t, entity.ResaleListingStatusListed, listingStatus(t, db, listing.ID), "the listing is stored")
}
