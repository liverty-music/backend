package rdb_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
)

// TestOneSeatAdmitsOnePerson lists one Ticket, draws it for another fan,
// issues the win and admits both fans, with the listing fan arriving after the
// draw and before it: the one seat admits one person.
func TestOneSeatAdmitsOnePerson(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	entries := rdb.NewResaleEntryRepository(db, testAnnouncer)
	issuance := rdb.NewIssuanceRepository(db, testAnnouncer)
	tickets := rdb.NewTicketRepository(db, testAnnouncer)
	at := resaleDrawTime

	for _, arrival := range []string{"admitted after the draw", "admitted before the draw"} {
		t.Run(arrival, func(t *testing.T) {
			f := seedResaleStock(t, db, 4, 4)
			seller := seedResoldSeller(t, db, f)
			entry := enterResale(t, db, entries, f, 1)
			scanner := seedScanner(t, db, f.EventID)
			admit := func(id string) {
				_, err := tickets.Admit(ctx, entity.TicketID(id), scanner.ID, at.Add(time.Hour))
				require.NoError(t, err)
			}
			var winners []entity.ResaleWin
			draw := func() {
				out, err := entries.DrawUnderLock(ctx, f.ID, resaleDrawTime, func(es []*entity.ResaleEntry, free []entity.ResaleListingID) entity.ResaleDrawOutcome {
					return entity.DrawResale(es, free, resaleDrawTime, true, false)
				})
				require.NoError(t, err)
				winners = out.Winners
			}
			if arrival == "admitted after the draw" {
				draw()
				admit(seller.listedTicket)
			} else {
				admit(seller.listedTicket)
				draw()
			}
			if len(winners) > 0 {
				order, issued, settlement := issuanceOf(t, db, entry.Order, f.EventID)
				require.NoError(t, issuance.Issue(ctx, order, issued, settlement))
				admit(string(issued[0].ID))
			}

			var admissions int
			require.NoError(t, db.Pool.QueryRow(ctx, `SELECT count(*) FROM admissions WHERE event_id = $1`, f.EventID).Scan(&admissions))
			assert.Equal(t, 1, admissions, "one Admission for the one seat")
		})
	}
}
