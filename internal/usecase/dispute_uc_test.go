package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// disputeNow is the clock of the dispute tests.
var disputeNow = time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)

// disputeFixture is a DisputeUseCase over strict mocks, with a 10000 yen Paid
// Order of two tickets of a PUBLISHED event next week, whose Settlement pays
// the Organizer 9500 yen.
type disputeFixture struct {
	disputes    *entitymocks.MockDisputeRepository
	orders      *entitymocks.MockOrderRepository
	refunds     *entitymocks.MockRefundRepository
	settlements *entitymocks.MockSettlementRepository
	events      *entitymocks.MockEventRepository
	starts      *ucmocks.MockEventStartTimeRepository
	admissions  *entitymocks.MockAdmissionRepository
	tickets     *entitymocks.MockTicketRepository
	listings    *entitymocks.MockResaleListingRepository
	users       *entitymocks.MockUserRepository
	venues      *entitymocks.MockVenueRepository
	series      *entitymocks.MockSeriesRepository
	uc          usecase.DisputeUseCase

	order  *entity.Order
	event  *entity.Event
	start  time.Time
	settle *entity.Settlement
}

func newDisputeFixture(t *testing.T) *disputeFixture {
	t.Helper()
	f := &disputeFixture{
		disputes:    entitymocks.NewMockDisputeRepository(t),
		orders:      entitymocks.NewMockOrderRepository(t),
		refunds:     entitymocks.NewMockRefundRepository(t),
		settlements: entitymocks.NewMockSettlementRepository(t),
		events:      entitymocks.NewMockEventRepository(t),
		starts:      ucmocks.NewMockEventStartTimeRepository(t),
		admissions:  entitymocks.NewMockAdmissionRepository(t),
		tickets:     entitymocks.NewMockTicketRepository(t),
		listings:    entitymocks.NewMockResaleListingRepository(t),
		users:       entitymocks.NewMockUserRepository(t),
		venues:      entitymocks.NewMockVenueRepository(t),
		series:      entitymocks.NewMockSeriesRepository(t),
		order: &entity.Order{ID: "order-1", UserID: "user-1", Status: entity.OrderStatusPaid, Amount: 10000, TicketCount: 2,
			Currency: "JPY", PayTime: new(disputeNow.AddDate(0, 0, -10)),
			Payment: entity.Payment{Provider: entity.PaymentProviderStripe, ProviderPaymentID: "pi_1"}},
		event: &entity.Event{ID: "event-1", SeriesID: "series-1", VenueID: "venue-1", PublishState: new(entity.PublishStatePublished),
			LocalDate: time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)},
		start: disputeNow.AddDate(0, 0, 7),
		settle: &entity.Settlement{ID: "settle-1", OrderID: "order-1", OrganizerID: "org-1", EventID: "event-1",
			Status: entity.SettlementStatusHeld, Splits: []entity.SettlementSplit{{PayeeOrganizerID: "org-1", Amount: 9500}}},
	}
	f.uc = usecase.NewDisputeUseCase(usecase.DisputeDeps{
		Disputes: f.disputes, Orders: f.orders, Refunds: f.refunds, Settlements: f.settlements, Events: f.events,
		EventStartTimes: f.starts, Admissions: f.admissions, Tickets: f.tickets, Listings: f.listings,
		Users: f.users, Venues: f.venues, Series: f.series, Workflows: ucmocks.NewMockWorkflows(t),
		Clock: func() time.Time { return disputeNow }, Logger: newTestLogger(t),
	})
	return f
}

// open returns an Open chargeback of the fixture's Order for amount, with the
// evidence due in 14 days.
func (f *disputeFixture) open(reason entity.DisputeReason, amount int64) *entity.Dispute {
	return &entity.Dispute{
		ID: "dispute-1", OrderID: f.order.ID, ProviderDisputeID: "du_1", Reason: reason, Amount: amount,
		Status: entity.DisputeStatusOpen, EvidenceDueTime: new(disputeNow.AddDate(0, 0, 14)), OpenTime: disputeNow,
	}
}

// syncs makes the next Dispute.Sync report d.
func (f *disputeFixture) syncs(d *entity.Dispute, escalated bool) {
	cp := *d
	f.disputes.EXPECT().Sync(mock.Anything, f.order.ID, d.ProviderDisputeID).Return(&cp, escalated, nil).Once()
}

// readable makes the Order, its event, start time and settlement readable; the
// provider holds no refund and admitted Tickets of the event were admitted.
func (f *disputeFixture) readable(admitted int) {
	f.orders.EXPECT().Get(mock.Anything, f.order.ID).
		RunAndReturn(func(context.Context, entity.OrderID) (*entity.Order, error) { cp := *f.order; return &cp, nil }).Maybe()
	f.orders.EXPECT().GetEventID(mock.Anything, f.order.ID).Return("event-1", nil).Maybe()
	f.events.EXPECT().Get(mock.Anything, "event-1").
		RunAndReturn(func(context.Context, string) (*entity.Event, error) { cp := *f.event; return &cp, nil }).Maybe()
	f.starts.EXPECT().GetEventStartTime(mock.Anything, "event-1").
		RunAndReturn(func(context.Context, string) (*entity.EventStart, error) { return tokyoEventStart(&f.start), nil }).Maybe()
	f.admissions.EXPECT().CountByEvent(mock.Anything, "event-1").Return(admitted, nil).Maybe()
	f.settlements.EXPECT().GetByOrderID(mock.Anything, f.order.ID).
		RunAndReturn(func(context.Context, entity.OrderID) (*entity.Settlement, error) {
			cp := *f.settle
			cp.Splits = append([]entity.SettlementSplit(nil), f.settle.Splits...)
			return &cp, nil
		}).Maybe()
}

func (f *disputeFixture) noOwnRefund() {
	f.orders.EXPECT().GetProviderRefund(mock.Anything, f.order.ID, entity.RefundPurpose{}).Return(nil, nil).Maybe()
}

// respond runs Respond for du_1 on f.
func (f *disputeFixture) respond(flow usecase.Flow, escalation bool) error {
	_, err := f.uc.Respond(context.Background(), flow,
		usecase.RespondDisputeRequest{OrderID: f.order.ID, ProviderDisputeID: "du_1", Escalation: escalation})
	return err
}

func (f *disputeFixture) submit(flow usecase.Flow) error {
	// A test that stores a Dispute expects its own read first.
	f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return(nil, nil).Maybe()
	_, err := f.uc.SubmitEvidence(context.Background(), flow,
		usecase.SubmitDisputeEvidenceRequest{OrderID: f.order.ID, ProviderDisputeID: "du_1"})
	return err
}

// startOf returns the start of the workflow in flow, failing when there is
// none.
func startOf(t *testing.T, flow *inlineFlow, workflow string) startCall {
	t.Helper()
	for _, s := range flow.starts {
		if s.workflow == workflow {
			return s
		}
	}
	require.Failf(t, "workflow not started", "%s in %v", workflow, flow.started)
	return startCall{}
}

// accepted expects the Dispute to be accepted once.
func (f *disputeFixture) accepted() {
	f.disputes.EXPECT().Concede(mock.Anything, entity.DisputeID("dispute-1")).Return(nil).Once()
	f.disputes.EXPECT().RecordAccepted(mock.Anything, entity.DisputeID("dispute-1")).Return(nil).Once()
}

// inquiryAccepted expects an inquiry to be recorded Accepted once, which
// concedes nothing at the provider.
func (f *disputeFixture) inquiryAccepted() {
	f.disputes.EXPECT().RecordAccepted(mock.Anything, entity.DisputeID("dispute-1")).Return(nil).Once()
}

// assertSettles asserts the settlement with the outcome Accepted was started.
func assertSettles(t *testing.T, flow *inlineFlow) {
	t.Helper()
	s := startOf(t, flow, usecase.WorkflowSettleDispute)
	assert.Equal(t, "dispute-settle:du_1:lost", s.id)
	assert.Equal(t, usecase.SettleDisputeRequest{OrderID: "order-1", ProviderDisputeID: "du_1", Outcome: usecase.DisputeOutcomeLost}, s.input)
	assert.Equal(t, usecase.InOrderQueue, s.options.Queue, "after the other settles")
	assert.Equal(t, "order-1", s.options.PartitionKey, "of the Order")
}

func TestDisputeUseCase_Respond_CurrentState(t *testing.T) {
	t.Parallel()

	t.Run("nothing for a dispute already answered", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/respond "Notice for a dispute already answered"
		f := newDisputeFixture(t)
		d := f.open(entity.DisputeReasonNotReceived, 10000)
		d.Status = entity.DisputeStatusContested
		f.syncs(d, false)
		flow := &inlineFlow{}

		require.NoError(t, f.respond(flow, false))

		assert.Empty(t, flow.started)
	})

	t.Run("answer a contested inquiry that escalated", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/respond "Contested inquiry escalates"
		f := newDisputeFixture(t)
		stored := f.open(entity.DisputeReasonNotReceived, 10000)
		stored.Inquiry, stored.Status = true, entity.DisputeStatusContested
		f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return([]*entity.Dispute{stored}, nil).Once()
		f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), true)
		f.readable(0)
		f.noOwnRefund()
		f.listings.EXPECT().CancelListedByOrder(mock.Anything, f.order.ID).Return(0, nil).Once()
		flow := &inlineFlow{}

		require.NoError(t, f.respond(flow, true))

		assert.Equal(t, "dispute-evidence:du_1:2026-12-04T12:00:00Z", startOf(t, flow, usecase.WorkflowSubmitDisputeEvidence).id)
	})

	t.Run("answer an escalation once when the sync that recorded it is replayed", func(t *testing.T) {
		t.Parallel()
		f := newDisputeFixture(t)
		stored := f.open(entity.DisputeReasonNotReceived, 10000)
		stored.Inquiry, stored.Status = true, entity.DisputeStatusContested
		f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return([]*entity.Dispute{stored}, nil).Once()
		// The worker stopped after the escalation was stored: the sync run
		// again reports no escalation.
		f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), false)
		f.readable(0)
		f.noOwnRefund()
		f.listings.EXPECT().CancelListedByOrder(mock.Anything, f.order.ID).Return(0, nil).Once()
		flow := &inlineFlow{}

		require.NoError(t, f.respond(flow, true))

		startOf(t, flow, usecase.WorkflowSubmitDisputeEvidence)
	})

	t.Run("record an escalation handled before the opening and answer once", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/respond "Escalation notice first"
		// @spec components/usecase/dispute/respond "Ordinary chargeback"
		f := newDisputeFixture(t)
		// funds_withdrawn arrives before created: nothing is stored yet.
		f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return(nil, nil).Once()
		f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), false)
		escalation := &inlineFlow{}
		require.NoError(t, f.respond(escalation, true))
		assert.Empty(t, escalation.started, "the run for the opening answers it")

		f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), false)
		f.readable(0)
		f.noOwnRefund()
		f.listings.EXPECT().CancelListedByOrder(mock.Anything, f.order.ID).Return(0, nil).Once()
		opening := &inlineFlow{}
		require.NoError(t, f.respond(opening, false))

		assert.Len(t, opening.started, 1, "answered once")
	})
}

func TestDisputeUseCase_Respond_Merits(t *testing.T) {
	t.Parallel()

	t.Run("accept an unverified fraud claim before the event", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/respond "Fraud claim without verification before the event"
		f := newDisputeFixture(t)
		f.syncs(f.open(entity.DisputeReasonFraud, 10000), false)
		f.readable(0)
		f.noOwnRefund()
		f.orders.EXPECT().IsCardholderAuthenticated(mock.Anything, f.order.ID).Return(false, nil).Once()
		f.accepted()
		flow := &inlineFlow{}

		require.NoError(t, f.respond(flow, false))

		assertSettles(t, flow)
	})

	inquiries := []struct {
		name   string
		amount int64
		resold int
		refund int64
	}{
		// @spec components/usecase/dispute/respond "Inquiry accepted"
		{"refund a whole inquiry", 10000, 0, 10000},
		// @spec components/usecase/dispute/respond "Partial inquiry accepted"
		{"refund a partial inquiry", 5000, 0, 5000},
		// @spec components/usecase/dispute/respond "Inquiry on a fully resold order"
		{"refund nothing on a fully resold order", 10000, 2, 0},
	}
	for _, tc := range inquiries {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newDisputeFixture(t)
			d := f.open(entity.DisputeReasonFraud, tc.amount)
			d.Inquiry = true
			f.syncs(d, false)
			f.readable(0)
			f.noOwnRefund()
			f.orders.EXPECT().IsCardholderAuthenticated(mock.Anything, f.order.ID).Return(false, nil).Once()
			var listings []*entity.ResaleListing
			for range tc.resold {
				listings = append(listings, &entity.ResaleListing{Status: entity.ResaleListingStatusSold})
			}
			f.listings.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return(listings, nil).Once()
			f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return([]*entity.Dispute{d}, nil).Once()
			if tc.refund > 0 {
				f.orders.EXPECT().GetProviderChargeID(mock.Anything, "pi_1").Return("ch_1", nil).Once()
				f.orders.EXPECT().CreateRefund(mock.Anything, entity.RefundParams{
					OrderID: f.order.ID, DisputeID: d.ID, ProviderChargeID: "ch_1", Amount: tc.refund,
				}).Return("re_1", nil).Once()
			}
			f.accepted()
			flow := &inlineFlow{}

			require.NoError(t, f.respond(flow, false))

			assertSettles(t, flow)
		})
	}

	t.Run("accept the chargeback an inquiry became before its refund", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/respond "Inquiry escalated before its refund"
		f := newDisputeFixture(t)
		inquiry := f.open(entity.DisputeReasonFraud, 10000)
		inquiry.Inquiry = true
		f.syncs(inquiry, false)
		f.syncs(f.open(entity.DisputeReasonFraud, 10000), true)
		f.readable(0)
		f.noOwnRefund()
		f.orders.EXPECT().IsCardholderAuthenticated(mock.Anything, f.order.ID).Return(false, nil).Twice()
		f.listings.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return(nil, nil).Once()
		f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return(nil, nil).Once()
		f.orders.EXPECT().GetProviderChargeID(mock.Anything, "pi_1").Return("ch_1", nil).Once()
		f.orders.EXPECT().CreateRefund(mock.Anything, mock.Anything).
			Return("", apperr.New(codes.FailedPrecondition, "the charge is disputed")).Once()
		f.accepted()
		flow := &inlineFlow{}

		require.NoError(t, f.respond(flow, false))

		assertSettles(t, flow)
	})

	contests := []struct {
		name      string
		startIn   int
		wantDelay time.Duration
	}{
		// @spec components/usecase/dispute/respond "Not received before the event"
		{"submit 24 hours after the start", 5, 5*24*time.Hour + 24*time.Hour},
		// @spec components/usecase/dispute/respond "Deadline before the event"
		{"submit 48 hours before the evidence is due", 30, 12 * 24 * time.Hour},
	}
	for _, tc := range contests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newDisputeFixture(t)
			f.start = disputeNow.AddDate(0, 0, tc.startIn)
			f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), false)
			f.readable(0)
			f.noOwnRefund()
			f.listings.EXPECT().CancelListedByOrder(mock.Anything, f.order.ID).Return(1, nil).Once()
			flow := &inlineFlow{}

			require.NoError(t, f.respond(flow, false))

			s := startOf(t, flow, usecase.WorkflowSubmitDisputeEvidence)
			assert.Equal(t, tc.wantDelay, s.options.Delay)
			due := disputeNow.AddDate(0, 0, 14)
			wantDeadline := due.Add(-time.Hour)
			if floor := disputeNow.Add(tc.wantDelay + time.Hour); wantDeadline.Before(floor) {
				wantDeadline = floor
			}
			assert.True(t, wantDeadline.Equal(s.options.Deadline), "retries stop an hour before the due time")
			assert.Len(t, flow.started, 1, "nothing is accepted or paged")
		})
	}

	t.Run("page an admin about a duplicate claim and schedule the evidence", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/respond "Duplicate claim"
		f := newDisputeFixture(t)
		f.syncs(f.open(entity.DisputeReasonDuplicate, 10000), false)
		f.readable(0)
		f.noOwnRefund()
		f.listings.EXPECT().CancelListedByOrder(mock.Anything, f.order.ID).Return(0, nil).Once()
		flow := &inlineFlow{}

		require.NoError(t, f.respond(flow, false))

		assert.Equal(t, "dispute-review:du_1:2026-12-04T12:00:00Z", startOf(t, flow, usecase.WorkflowReviewDispute).id)
		startOf(t, flow, usecase.WorkflowSubmitDisputeEvidence)
	})

	t.Run("accept a chargeback on a cancelled event", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/respond "Cancelled event"
		f := newDisputeFixture(t)
		f.event.PublishState = new(entity.PublishStateCancelled)
		f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), false)
		f.readable(0)
		f.noOwnRefund()
		f.accepted()
		flow := &inlineFlow{}

		require.NoError(t, f.respond(flow, false))

		assertSettles(t, flow)
	})

	t.Run("a stop between the concession and its record concedes once", func(t *testing.T) {
		t.Parallel()
		// The concession is its own step: a worker stopped before the
		// acceptance is recorded does not concede again.
		f := newDisputeFixture(t)
		f.event.PublishState = new(entity.PublishStateCancelled)
		f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), false)
		f.readable(0)
		f.noOwnRefund()
		f.accepted()
		flow := newReplayFlow()
		flow.stopAt = "accept 1"

		stopped := f.respond(flow, false)
		flow.stopAt = ""
		require.NoError(t, f.respond(flow, false))

		require.ErrorIs(t, stopped, errStopped)
		assert.Contains(t, flow.recorded, "concede 1")
	})
	t.Run("retry an unreachable provider and accept once", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/respond "Payment provider down while accepting"
		f := newDisputeFixture(t)
		f.event.PublishState = new(entity.PublishStateCancelled)
		f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), false)
		f.readable(0)
		f.noOwnRefund()
		f.disputes.EXPECT().Concede(mock.Anything, entity.DisputeID("dispute-1")).
			Return(apperr.New(codes.Unavailable, "down")).Once()
		f.accepted()
		flow := &retryingFlow{}

		require.NoError(t, f.respond(flow, false))

		assert.Equal(t, []string{"dispute-settle:du_1:lost"}, flow.started)
	})
}

func TestDisputeUseCase_PageReview(t *testing.T) {
	t.Parallel()
	f := newDisputeFixture(t)

	_, err := f.uc.PageReview(context.Background(), &inlineFlow{}, usecase.ReviewDisputeRequest{OrderID: "order-1", ProviderDisputeID: "du_1"})

	assert.ErrorIs(t, err, apperr.ErrFailedPrecondition, "an error is what pages an admin")
}

// contestable makes everything the evidence is gathered from readable, with
// two Tickets of the Order, admitted when admitted, and the listings.
func (f *disputeFixture) contestable(admitted bool, listings []*entity.ResaleListing) {
	f.series.EXPECT().Get(mock.Anything, "series-1").Return(&entity.Series{ID: "series-1", Title: "Liverty Live"}, nil).Once()
	f.venues.EXPECT().Get(mock.Anything, "venue-1").Return(&entity.Venue{ID: "venue-1", Name: "Zepp"}, nil).Once()
	tickets := []*entity.Ticket{{ID: "ticket-1", OrderID: f.order.ID}, {ID: "ticket-2", OrderID: f.order.ID}}
	for _, t := range tickets {
		t.IssueTime = disputeNow.AddDate(0, 0, -10)
		if admitted {
			t.AdmitTime = new(disputeNow.Add(-time.Hour))
			f.admissions.EXPECT().GetByTicket(mock.Anything, t.ID).
				Return(&entity.Admission{TicketID: t.ID, ScannerNumber: 1, AdmitTime: *t.AdmitTime}, nil).Once()
		}
	}
	f.tickets.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return(tickets, nil).Once()
	f.listings.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return(listings, nil).Once()
}

// submitted records the evidence the Dispute is given.
func (f *disputeFixture) submitted() **entity.DisputeEvidence {
	var got *entity.DisputeEvidence
	f.disputes.EXPECT().RecordContested(mock.Anything, entity.DisputeID("dispute-1"), mock.Anything).Return(nil).Once()
	f.disputes.EXPECT().SendEvidence(mock.Anything, entity.DisputeID("dispute-1"), mock.Anything).
		RunAndReturn(func(_ context.Context, _ entity.DisputeID, e *entity.DisputeEvidence) (bool, error) {
			got = e
			return false, nil
		}).Once()
	return &got
}

// account is a User with both names: only the full name is evidence.
func (f *disputeFixture) account() {
	f.users.EXPECT().Get(mock.Anything, "user-1").Return(&entity.User{ID: "user-1", FullName: new("山田 花子"), DisplayName: new("りん"), Email: "fan@example.com"}, nil).Once()
}

func TestDisputeUseCase_SubmitEvidence_CheckedAgain(t *testing.T) {
	t.Parallel()

	t.Run("accept when the event was cancelled meanwhile", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/submit-evidence "Event cancelled after the dispute opened"
		f := newDisputeFixture(t)
		f.event.PublishState = new(entity.PublishStateCancelled)
		f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), false)
		f.readable(0)
		f.noOwnRefund()
		f.accepted()
		flow := &inlineFlow{}

		require.NoError(t, f.submit(flow))

		assertSettles(t, flow)
	})

	t.Run("submit nothing for a dispute won", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/submit-evidence "Already closed"
		f := newDisputeFixture(t)
		d := f.open(entity.DisputeReasonNotReceived, 10000)
		d.Status = entity.DisputeStatusWon
		f.syncs(d, false)

		require.NoError(t, f.submit(&inlineFlow{}))
	})

	t.Run("submit nothing for a dispute an admin accepted", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/submit-evidence "Admin already answered"
		f := newDisputeFixture(t)
		d := f.open(entity.DisputeReasonDuplicate, 10000)
		d.Status = entity.DisputeStatusLost
		f.syncs(d, false)
		flow := &inlineFlow{}

		require.NoError(t, f.submit(flow))

		assert.Empty(t, flow.started)
	})

	t.Run("give an admin until 48 hours before the due time", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/submit-evidence "Nobody entered the concert"
		f := newDisputeFixture(t)
		f.start = disputeNow.Add(-24 * time.Hour)
		d := f.open(entity.DisputeReasonNotReceived, 10000)
		d.EvidenceDueTime = new(disputeNow.AddDate(0, 0, 10))
		f.syncs(d, false)
		f.readable(0)
		f.noOwnRefund()
		flow := &inlineFlow{}

		require.NoError(t, f.submit(flow))

		startOf(t, flow, usecase.WorkflowReviewDispute)
		s := startOf(t, flow, usecase.WorkflowSubmitDisputeEvidence)
		assert.Equal(t, "dispute-evidence:du_1:2026-11-30T12:00:00Z:review", s.id)
		assert.Equal(t, 8*24*time.Hour, s.options.Delay)
	})
}

func TestDisputeUseCase_SubmitEvidence_Escalation(t *testing.T) {
	t.Parallel()

	t.Run("have an escalation its sync recorded answered", func(t *testing.T) {
		t.Parallel()
		f := newDisputeFixture(t)
		f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), true)
		flow := &inlineFlow{}

		require.NoError(t, f.submit(flow))

		s := startOf(t, flow, usecase.WorkflowRespondDispute)
		assert.Equal(t, "dispute:du_1:escalated:submit", s.id)
		assert.Equal(t, usecase.RespondDisputeRequest{OrderID: "order-1", ProviderDisputeID: "du_1"}, s.input)
	})

	t.Run("have an escalation answered when the first sync runs again", func(t *testing.T) {
		t.Parallel()
		f := newDisputeFixture(t)
		stored := f.open(entity.DisputeReasonNotReceived, 10000)
		stored.Inquiry = true
		f.disputes.EXPECT().ListByOrder(mock.Anything, f.order.ID).Return([]*entity.Dispute{stored}, nil).Once()
		// The worker stopped after the escalation was stored: the sync run
		// again reports no escalation.
		f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), false)
		f.readable(0)
		f.noOwnRefund()
		flow := &inlineFlow{}

		require.NoError(t, f.submit(flow))

		assert.Equal(t, []string{"dispute:du_1:escalated:submit"}, flow.started)
	})

	for name, recorded := range map[string]bool{"recorded after a refusal": true, "read stored when the sync runs again": false} {
		t.Run("have an escalation "+name+" answered", func(t *testing.T) {
			t.Parallel()
			// @spec components/usecase/dispute/submit-evidence "Escalated while the evidence was submitted"
			f := newDisputeFixture(t)
			inquiry := f.open(entity.DisputeReasonNotReceived, 10000)
			inquiry.Inquiry = true
			f.syncs(inquiry, false)
			f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), recorded)
			f.readable(0)
			f.noOwnRefund()
			f.contestable(false, nil)
			f.account()
			f.disputes.EXPECT().SendEvidence(mock.Anything, mock.Anything, mock.Anything).
				Return(false, apperr.New(codes.FailedPrecondition, "escalated")).Once()
			flow := &inlineFlow{}

			require.NoError(t, f.submit(flow))

			assert.Equal(t, []string{"dispute:du_1:escalated:submit"}, flow.started)
		})
	}
}

func TestDisputeUseCase_SubmitEvidence_Contest(t *testing.T) {
	t.Parallel()

	t.Run("submit the admissions of an attended concert", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/submit-evidence "Attended concert"
		f := newDisputeFixture(t)
		f.start = disputeNow.Add(-48 * time.Hour)
		f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), false)
		f.readable(2)
		f.noOwnRefund()
		f.contestable(true, nil)
		f.account()
		got := f.submitted()

		require.NoError(t, f.submit(&inlineFlow{}))

		e := *got
		require.NotNil(t, e)
		require.Len(t, e.Tickets, 2)
		assert.NotNil(t, e.Tickets[0].AdmitTime)
		assert.NotNil(t, e.Tickets[1].AdmitTime)
		assert.Equal(t, "Liverty Live", e.EventName)
		assert.Equal(t, "Zepp", e.VenueName)
		assert.Equal(t, "fan@example.com", e.Account.Email)
		assert.Equal(t, new("山田 花子"), e.Account.FullName)
		assert.Contains(t, e.RefundTerms, "公演が中止になった場合を除き")
	})

	t.Run("include a resale refund", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/submit-evidence "One ticket resold"
		f := newDisputeFixture(t)
		f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), false)
		f.readable(0)
		f.noOwnRefund()
		refundTime := disputeNow.Add(-time.Hour)
		f.contestable(false, []*entity.ResaleListing{{Status: entity.ResaleListingStatusSold, Price: 5000, RefundTime: &refundTime}})
		f.account()
		got := f.submitted()

		require.NoError(t, f.submit(&inlineFlow{}))

		assert.Equal(t, []entity.DisputeEvidenceRefund{{Resale: true, Amount: 4500, Time: refundTime}}, (*got).Refunds)
	})

	t.Run("submit without a deleted account", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/submit-evidence "Account deleted"
		f := newDisputeFixture(t)
		f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), false)
		f.readable(0)
		f.noOwnRefund()
		f.contestable(false, nil)
		f.users.EXPECT().Get(mock.Anything, "user-1").Return(nil, apperr.New(codes.NotFound, "deleted")).Once()
		got := f.submitted()

		require.NoError(t, f.submit(&inlineFlow{}))

		assert.Nil(t, (*got).Account)
	})

	t.Run("accept a dispute that cannot be contested", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/submit-evidence "Dispute that cannot be contested"
		f := newDisputeFixture(t)
		f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), false)
		f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), false)
		f.readable(0)
		f.noOwnRefund()
		f.contestable(false, nil)
		f.account()
		f.disputes.EXPECT().SendEvidence(mock.Anything, mock.Anything, mock.Anything).
			Return(false, apperr.New(codes.FailedPrecondition, "cannot be contested")).Once()
		f.accepted()
		flow := &inlineFlow{}

		require.NoError(t, f.submit(flow))

		assertSettles(t, flow)
	})

	t.Run("end with Unavailable when the provider stays down", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/dispute/submit-evidence "Payment provider down until the deadline"
		f := newDisputeFixture(t)
		f.syncs(f.open(entity.DisputeReasonNotReceived, 10000), false)
		f.readable(0)
		f.noOwnRefund()
		f.contestable(false, nil)
		f.account()
		f.disputes.EXPECT().SendEvidence(mock.Anything, mock.Anything, mock.Anything).
			Return(false, apperr.New(codes.Unavailable, "down")).Once()
		flow := &inlineFlow{}

		// The engine retries the step until the workflow's deadline and then
		// ends the run with its error.
		err := f.submit(flow)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Empty(t, flow.started)
	})
}

func TestDisputeUseCase_StartSettle(t *testing.T) {
	t.Parallel()
	// @spec components/usecase/dispute/settle "Two partial disputes closed at once"
	// The queue runs the settles of one Order one after the other
	// (TestInOrderQueue_OneAtATimePerKey).
	workflows := ucmocks.NewMockWorkflows(t)
	uc := usecase.NewDisputeUseCase(usecase.DisputeDeps{Workflows: workflows, Clock: func() time.Time { return disputeNow }, Logger: newTestLogger(t)})
	req := usecase.SettleDisputeRequest{OrderID: "order-1", ProviderDisputeID: "du_1", Outcome: usecase.DisputeOutcomeLost}
	workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSettleDispute, "dispute-settle:du_1:lost", req, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, _, _ string, _ any, opts ...usecase.StartOption) error {
			o := usecase.NewStartOptions(opts...)
			assert.Equal(t, usecase.InOrderQueue, o.Queue)
			assert.Equal(t, "order-1", o.PartitionKey)
			return nil
		}).Once()

	require.NoError(t, uc.StartSettle(context.Background(), req))
}
