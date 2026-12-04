package entity_test

import (
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDispute_CheckAccept(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		status     entity.DisputeStatus
		inquiry    bool
		wantRepeat bool
		wantErr    error
	}{
		// @spec components/entity/dispute "Open chargeback"
		{name: "Open chargeback", status: entity.DisputeStatusOpen},
		{name: "an open inquiry is acceptable", status: entity.DisputeStatusOpen, inquiry: true},
		// @spec components/entity/dispute "Contested inquiry"
		{name: "Contested inquiry", status: entity.DisputeStatusContested, inquiry: true},
		// @spec components/entity/dispute "Already accepted"
		{name: "Already accepted", status: entity.DisputeStatusAccepted, wantRepeat: true},
		// @spec components/entity/dispute "Contested chargeback"
		{name: "Contested chargeback", status: entity.DisputeStatusContested, wantErr: apperr.ErrFailedPrecondition},
		// @spec components/entity/dispute "Lost"
		{name: "Lost", status: entity.DisputeStatusLost, wantErr: apperr.ErrFailedPrecondition},
		{name: "a won dispute is not acceptable", status: entity.DisputeStatusWon, wantErr: apperr.ErrFailedPrecondition},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := &entity.Dispute{Status: tt.status, Inquiry: tt.inquiry}
			repeat, err := d.CheckAccept()
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantRepeat, repeat)
		})
	}
}

func TestDispute_CheckSubmitEvidence(t *testing.T) {
	t.Parallel()

	t.Run("Open dispute", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute "Open dispute"
		repeat, err := (&entity.Dispute{Status: entity.DisputeStatusOpen}).CheckSubmitEvidence()
		require.NoError(t, err)
		assert.False(t, repeat)
	})

	t.Run("Already contested", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute "Already contested"
		repeat, err := (&entity.Dispute{Status: entity.DisputeStatusContested}).CheckSubmitEvidence()
		require.NoError(t, err)
		assert.True(t, repeat)
	})

	t.Run("Closed dispute", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute "Closed dispute"
		for _, status := range []entity.DisputeStatus{entity.DisputeStatusAccepted, entity.DisputeStatusWon, entity.DisputeStatusLost} {
			_, err := (&entity.Dispute{Status: status}).CheckSubmitEvidence()
			assert.ErrorIs(t, err, apperr.ErrFailedPrecondition, status.String())
		}
	})
}

func TestDispute_CheckSettleBy(t *testing.T) {
	t.Parallel()

	settled := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	dispute := func(status entity.DisputeStatus, settleTime *time.Time) *entity.Dispute {
		return &entity.Dispute{OrderID: "order-1", Status: status, SettleTime: settleTime}
	}

	t.Run("Lost dispute of the order", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute "Lost dispute of the order"
		repeat, err := dispute(entity.DisputeStatusLost, nil).CheckSettleBy("order-1")
		require.NoError(t, err)
		assert.False(t, repeat)
	})

	t.Run("Already settled", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute "Already settled"
		repeat, err := dispute(entity.DisputeStatusAccepted, &settled).CheckSettleBy("order-1")
		require.NoError(t, err)
		assert.True(t, repeat)
	})

	t.Run("Dispute of another order", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute "Dispute of another order"
		_, err := dispute(entity.DisputeStatusLost, nil).CheckSettleBy("order-2")
		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})

	t.Run("Dispute still open", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/dispute "Dispute still open"
		for _, status := range []entity.DisputeStatus{entity.DisputeStatusOpen, entity.DisputeStatusContested, entity.DisputeStatusWon} {
			_, err := dispute(status, nil).CheckSettleBy("order-1")
			assert.ErrorIs(t, err, apperr.ErrFailedPrecondition, status.String())
		}
	})
}

func TestTicket_CheckListable(t *testing.T) {
	t.Parallel()

	admitted := time.Date(2026, 12, 24, 9, 32, 0, 0, time.UTC)

	t.Run("Issued and not admitted", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/ticket "Issued and not admitted"
		won := []*entity.Dispute{{Status: entity.DisputeStatusWon}}
		ticket := &entity.Ticket{Status: entity.TicketStatusIssued}
		assert.NoError(t, ticket.CheckListable(entity.IsDisputed(won)))
	})

	t.Run("Voided ticket not listable", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/ticket "Voided ticket not listable"
		ticket := &entity.Ticket{Status: entity.TicketStatusVoided}
		assert.ErrorIs(t, ticket.CheckListable(false), apperr.ErrFailedPrecondition)
	})

	t.Run("Admitted", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/ticket "Admitted"
		ticket := &entity.Ticket{Status: entity.TicketStatusIssued, AdmitTime: &admitted}
		assert.ErrorIs(t, ticket.CheckListable(false), apperr.ErrFailedPrecondition)
	})

	t.Run("Payment disputed", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/ticket "Payment disputed"
		open := []*entity.Dispute{{Status: entity.DisputeStatusOpen}}
		ticket := &entity.Ticket{Status: entity.TicketStatusIssued}
		assert.ErrorIs(t, ticket.CheckListable(entity.IsDisputed(open)), apperr.ErrFailedPrecondition)
	})
}
