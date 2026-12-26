package entity_test

import (
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTicket_IsAdmissible(t *testing.T) {
	t.Parallel()

	admittedAt := at(18, 32, 0)
	tests := []struct {
		name     string
		status   entity.TicketStatus
		admitted *time.Time
		// listing is the state of the entry the ticket's Listed listing is
		// allocated to; nil when the ticket is not listed.
		listing *entity.ResaleEntryState
		want    bool
	}{
		// @spec components/entity/ticket "Issued and not yet admitted"
		{name: "issued, not admitted", status: entity.TicketStatusIssued, want: true},
		// @spec components/entity/ticket "Already admitted"
		{name: "issued, admitted at 18:32", status: entity.TicketStatusIssued, admitted: &admittedAt, want: false},
		// @spec components/entity/ticket "Voided"
		{name: "voided, not admitted", status: entity.TicketStatusVoided, want: false},
		// @spec components/entity/ticket "Listed and not allocated"
		{name: "listed, not allocated", status: entity.TicketStatusIssued, listing: new(entity.ResaleEntryStateUnspecified), want: true},
		// @spec components/entity/ticket "Being sold"
		{name: "listing allocated to a Won entry", status: entity.TicketStatusIssued, listing: new(entity.ResaleEntryStateWon), want: false},
		// @spec components/entity/ticket "Sale ended without a charge"
		{name: "listing's entry became Lost", status: entity.TicketStatusIssued, listing: new(entity.ResaleEntryStateLost), want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ticket := &entity.Ticket{ID: "t1", Status: tt.status, AdmitTime: tt.admitted}
			var listings []*entity.ResaleListing
			if tt.listing != nil {
				l := &entity.ResaleListing{TicketID: "t1", Status: entity.ResaleListingStatusListed, ResaleEntryState: *tt.listing}
				if *tt.listing != entity.ResaleEntryStateUnspecified {
					l.ResaleEntryID = "e1"
				}
				listings = []*entity.ResaleListing{l}
			}
			assert.Equal(t, tt.want, ticket.IsAdmissible(listings))
		})
	}
}

func TestNewIssuedTicket(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	order := &entity.Order{ID: "order-1", UserID: "user-1"}

	ticket := entity.NewIssuedTicket(order, "event-1", "iv-1", now)

	assert.NotEmpty(t, ticket.ID)
	assert.Equal(t, order.ID, ticket.OrderID)
	assert.Equal(t, order.UserID, ticket.UserID)
	assert.Equal(t, "event-1", ticket.EventID)
	assert.Equal(t, "iv-1", ticket.IdentityVerificationID)
	assert.Equal(t, entity.TicketStatusIssued, ticket.Status)
	assert.Equal(t, now, ticket.IssueTime)
	assert.True(t, ticket.ResaleWithoutConsentProhibited, "every issued ticket is a covered ticket")
	assert.NotEqual(t, ticket.ID, entity.NewIssuedTicket(order, "event-1", "", now).ID)
}

func TestTicket_BelongsTo(t *testing.T) {
	t.Parallel()
	ticket := &entity.Ticket{UserID: "user-1"}
	assert.True(t, ticket.BelongsTo("user-1"))
	assert.False(t, ticket.BelongsTo("user-2"))
}

func TestTicket_AdmitOutcome(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 11, 20, 18, 32, 0, 0, time.UTC)
	tests := []struct {
		name    string
		ticket  *entity.Ticket
		usable  bool
		selling bool
		want    entity.AdmitResult
		wantErr error
	}{
		{"scanner revoked", &entity.Ticket{Status: entity.TicketStatusIssued}, false, false, entity.AdmitResult{}, apperr.ErrPermissionDenied},
		{"scanner revoked, whatever the ticket", &entity.Ticket{Status: entity.TicketStatusVoided, AdmitTime: &at}, false, false, entity.AdmitResult{}, apperr.ErrPermissionDenied},
		{"already admitted", &entity.Ticket{Status: entity.TicketStatusIssued, AdmitTime: &at}, true, false, entity.AdmitResult{Outcome: entity.AdmitOutcomeAlreadyAdmitted, AdmitTime: at}, nil},
		{"admitted, then voided: still already admitted", &entity.Ticket{Status: entity.TicketStatusVoided, AdmitTime: &at}, true, false, entity.AdmitResult{Outcome: entity.AdmitOutcomeAlreadyAdmitted, AdmitTime: at}, nil},
		{"voided", &entity.Ticket{Status: entity.TicketStatusVoided}, true, false, entity.AdmitResult{Outcome: entity.AdmitOutcomeVoided}, nil},
		{"being sold", &entity.Ticket{Status: entity.TicketStatusIssued}, true, true, entity.AdmitResult{Outcome: entity.AdmitOutcomeBeingSold}, nil},
		{"voided comes before being sold", &entity.Ticket{Status: entity.TicketStatusVoided}, true, true, entity.AdmitResult{Outcome: entity.AdmitOutcomeVoided}, nil},
		{"admissible but not admitted", &entity.Ticket{Status: entity.TicketStatusIssued}, true, false, entity.AdmitResult{}, apperr.ErrInternal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := tt.ticket.AdmitOutcome(tt.usable, tt.selling)
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
