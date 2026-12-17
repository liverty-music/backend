package usecase_test

import (
	"bytes"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// settlementFixture holds the mocks of a SettlementUseCase under test.
type settlementFixture struct {
	settlements *entitymocks.MockSettlementRepository
	orders      *entitymocks.MockOrderRepository
	accounts    *entitymocks.MockPayoutAccountRepository
	events      *entitymocks.MockEventRepository
	starts      *ucmocks.MockEventStartTimeRepository
	disputes    *entitymocks.MockDisputeRepository
	workflows   *ucmocks.MockWorkflows
	// claims are the claims made, by settlement, and releases the inputs of
	// the releases started.
	claims   map[entity.SettlementID]string
	releases []usecase.ReleaseSettlementRequest
	uc       usecase.SettlementUseCase
}

func newSettlementFixture(t *testing.T, disputeBuffer time.Duration, now func() time.Time) *settlementFixture {
	t.Helper()
	return newSettlementFixtureWith(t, disputeBuffer, now, newTestLogger(t))
}

func newSettlementFixtureWith(t *testing.T, disputeBuffer time.Duration, now func() time.Time, logger *logging.Logger) *settlementFixture {
	t.Helper()
	f := &settlementFixture{
		settlements: entitymocks.NewMockSettlementRepository(t),
		orders:      entitymocks.NewMockOrderRepository(t),
		accounts:    entitymocks.NewMockPayoutAccountRepository(t),
		events:      entitymocks.NewMockEventRepository(t),
		starts:      ucmocks.NewMockEventStartTimeRepository(t),
		disputes:    entitymocks.NewMockDisputeRepository(t),
		workflows:   ucmocks.NewMockWorkflows(t),
		claims:      map[entity.SettlementID]string{},
	}
	f.uc = usecase.NewSettlementUseCase(usecase.SettlementDeps{
		Settlements: f.settlements, Orders: f.orders, PayoutAccounts: f.accounts, Events: f.events,
		EventStartTimes: f.starts, Disputes: f.disputes, Workflows: f.workflows,
		DisputeBuffer: disputeBuffer, Clock: now, Logger: logger,
	})
	return f
}

// sweepFlow is an inlineFlow whose starts go to the fixture's workflows.
type sweepFlow struct {
	inlineFlow
	workflows usecase.Workflows
}

func (f *sweepFlow) Start(ctx context.Context, workflow, id string, input any, opts ...usecase.StartOption) error {
	return f.workflows.Start(ctx, workflow, id, input, opts...)
}

// sweep runs the payout sweep once.
func (f *settlementFixture) sweep(ctx context.Context) error {
	return f.uc.ReleaseDueSettlements(ctx, &sweepFlow{workflows: f.workflows})
}

// noReleasing makes no Settlement Releasing, on every run.
func (f *settlementFixture) noReleasing() {
	f.settlements.EXPECT().ListReleasing(mock.Anything).Return(nil, nil).Maybe()
}

// undisputed makes the Order have no Dispute, on every run.
func (f *settlementFixture) undisputed(orderID entity.OrderID) {
	f.disputes.EXPECT().ListByOrder(mock.Anything, orderID).Return(nil, nil).Maybe()
}

// claimsAndStarts expects s to be claimed and its release started, once.
func (f *settlementFixture) claimsAndStarts(t *testing.T, s *entity.Settlement) {
	t.Helper()
	f.settlements.EXPECT().Claim(mock.Anything, s.ID, mock.Anything).
		RunAndReturn(func(_ context.Context, id entity.SettlementID, claim string) error {
			f.claims[id] = claim
			return nil
		}).Once()
	f.startsRelease(t)
}

// startsRelease expects one release to be started, and records its input.
func (f *settlementFixture) startsRelease(t *testing.T) {
	t.Helper()
	// Two options: the payment queue and the 12-hour deadline.
	f.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowReleaseSettlement, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, _, id string, input any, _ ...usecase.StartOption) error {
			in, ok := input.(usecase.ReleaseSettlementRequest)
			require.True(t, ok)
			assert.Equal(t, "release:"+in.ReleaseClaim, id, "one release per claim")
			f.releases = append(f.releases, in)
			return nil
		}).Once()
}

// held makes s the only Held Settlement and order the Order it is for, on
// every run.
func (f *settlementFixture) held(s *entity.Settlement, order *entity.Order) {
	f.noReleasing()
	f.undisputed(s.OrderID)
	f.settlements.EXPECT().ListHeld(mock.Anything).Return([]*entity.Settlement{s}, nil)
	f.orders.EXPECT().Get(mock.Anything, s.OrderID).Return(order, nil)
}

// publishedEvent makes eventID a PUBLISHED event on every run.
func (f *settlementFixture) publishedEvent(eventID string) {
	f.events.EXPECT().Get(mock.Anything, eventID).Return(eventInState(eventID, entity.PublishStatePublished), nil)
}

// eventInState returns the event eventID in the publish state.
func eventInState(eventID string, state entity.PublishState) *entity.Event {
	return &entity.Event{ID: eventID, PublishState: &state}
}

// startsAt makes the start time of eventID start on every run.
func (f *settlementFixture) startsAt(eventID string, start *time.Time) {
	f.starts.EXPECT().GetEventStartTime(mock.Anything, eventID).Return(tokyoEventStart(start), nil)
}

// account makes the Organizer's payout account a, whose status the payment
// provider reports as fresh.
func (f *settlementFixture) account(a *entity.PayoutAccount, fresh entity.PayoutOnboardingStatus) {
	f.accounts.EXPECT().GetByOrganizerID(mock.Anything, a.OrganizerID).Return(a, nil)
	f.accounts.EXPECT().GetStatus(mock.Anything, a.ProviderAccountID).Return(fresh, nil)
}

// assertNotClaimed asserts that nothing was claimed, started or paid.
func (f *settlementFixture) assertNotClaimed(t *testing.T) {
	t.Helper()
	f.settlements.AssertNotCalled(t, "Claim", mock.Anything, mock.Anything, mock.Anything)
	assert.Empty(t, f.releases, "no release starts")
}

// dueSettlement is a Held Settlement of a 10000 yen Order of an event that
// started 8 days before dueNow, with an Active payout account.
var dueNow = time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)

func dueSettlement(id string) (*entity.Settlement, *entity.Order) {
	order := &entity.Order{ID: entity.OrderID("order-" + id), Amount: 10000, Currency: "JPY",
		Payment: entity.Payment{ProviderPaymentID: "pi_" + id}}
	return &entity.Settlement{
		ID: entity.SettlementID("settle-" + id), OrderID: order.ID, OrganizerID: "org-1", EventID: "event-1",
		Splits: []entity.SettlementSplit{{PayeeOrganizerID: "org-1", Amount: 9500}},
		Status: entity.SettlementStatusHeld,
	}, order
}

func activeAccount() *entity.PayoutAccount {
	return &entity.PayoutAccount{OrganizerID: "org-1", ProviderAccountID: "acct_1", Status: entity.PayoutOnboardingStatusActive}
}

// due returns a fixture whose one Held Settlement is due for release.
func due(t *testing.T) (*settlementFixture, *entity.Settlement, *entity.Order) {
	t.Helper()
	s, order := dueSettlement("1")
	f := newSettlementFixture(t, 7*24*time.Hour, func() time.Time { return dueNow })
	f.noReleasing()
	f.settlements.EXPECT().ListHeld(mock.Anything).Return([]*entity.Settlement{s}, nil)
	f.orders.EXPECT().Get(mock.Anything, s.OrderID).Return(order, nil)
	f.publishedEvent(s.EventID)
	f.startsAt(s.EventID, new(dueNow.Add(-8*24*time.Hour)))
	return f, s, order
}

func TestSettlementUseCase_ReleaseDueSettlements_PayOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("claim a due settlement and pay it out through its release", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release-due-settlements "Settlement released"
		f, s, order := due(t)
		f.undisputed(s.OrderID)
		f.account(activeAccount(), entity.PayoutOnboardingStatusActive)
		f.claimsAndStarts(t, s)

		require.NoError(t, f.sweep(ctx))

		require.Len(t, f.releases, 1)
		assert.Equal(t, order.ID, f.releases[0].OrderID)
		assert.Equal(t, f.claims[s.ID], f.releases[0].ReleaseClaim)

		claimed := *s
		claimed.Status, claimed.ReleaseClaim = entity.SettlementStatusReleasing, f.claims[s.ID]
		f.settlements.EXPECT().GetByOrderID(mock.Anything, s.OrderID).Return(&claimed, nil).Once()
		f.accounts.EXPECT().GetByOrganizerID(mock.Anything, "org-1").Return(activeAccount(), nil).Maybe()
		f.paysOut(order.Payment.ProviderPaymentID, "ch_1", "tr_1")
		f.settlements.EXPECT().MarkReleased(mock.Anything, s.ID, f.claims[s.ID], "ch_1", dueNow, []entity.SettlementSplit{
			{PayeeOrganizerID: "org-1", Amount: 9500, ProviderPayoutID: "tr_1"},
		}).Return(nil).Once()

		_, err := f.uc.Release(ctx, &inlineFlow{}, f.releases[0])

		require.NoError(t, err)
	})

	t.Run("leave a settlement without splits held", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release-due-settlements "Invalid splits"
		f, s, _ := due(t)
		s.Splits = nil
		f.undisputed(s.OrderID)
		f.account(activeAccount(), entity.PayoutOnboardingStatusActive)

		assert.ErrorIs(t, f.sweep(ctx), apperr.ErrInternal, "the run fails after the others")

		f.assertNotClaimed(t)
		f.assertNotPaidOut(t)
	})

	t.Run("fail a settlement whose account status cannot be read", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release-due-settlements "Account status cannot be read"
		f, s, _ := due(t)
		f.undisputed(s.OrderID)
		f.accounts.EXPECT().GetByOrganizerID(mock.Anything, "org-1").Return(activeAccount(), nil).Once()
		f.accounts.EXPECT().GetStatus(mock.Anything, "acct_1").
			Return(entity.PayoutOnboardingStatusUnspecified, apperr.New(codes.Unavailable, "provider down")).Once()

		assert.ErrorIs(t, f.sweep(ctx), apperr.ErrInternal)

		f.assertNotClaimed(t)
		f.assertNotPaidOut(t)
	})

	t.Run("skip a settlement the claim refuses", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release-due-settlements "Released concurrently"
		f, s, _ := due(t)
		f.undisputed(s.OrderID)
		f.account(activeAccount(), entity.PayoutOnboardingStatusActive)
		f.settlements.EXPECT().Claim(mock.Anything, s.ID, mock.Anything).
			Return(apperr.New(codes.FailedPrecondition, "not held")).Once()

		require.NoError(t, f.sweep(ctx))

		assert.Empty(t, f.releases)
	})

	t.Run("start the release of a claim left unstarted", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release-due-settlements "Claimed but not started"
		f := newSettlementFixture(t, 7*24*time.Hour, func() time.Time { return dueNow })
		s, _ := dueSettlement("1")
		s.Status, s.ReleaseClaim = entity.SettlementStatusReleasing, "claim-1"
		f.settlements.EXPECT().ListReleasing(mock.Anything).Return([]*entity.Settlement{s}, nil).Once()
		f.settlements.EXPECT().ListHeld(mock.Anything).Return(nil, nil).Once()
		f.startsRelease(t)

		require.NoError(t, f.sweep(ctx))

		assert.Equal(t, []usecase.ReleaseSettlementRequest{{OrderID: s.OrderID, ReleaseClaim: "claim-1"}}, f.releases)
	})

	t.Run("go on after one settlement fails", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release-due-settlements "One payout fails"
		f := newSettlementFixture(t, 7*24*time.Hour, func() time.Time { return dueNow })
		failing, failingOrder := dueSettlement("1")
		other, otherOrder := dueSettlement("2")
		f.noReleasing()
		f.settlements.EXPECT().ListHeld(mock.Anything).Return([]*entity.Settlement{failing, other}, nil)
		f.orders.EXPECT().Get(mock.Anything, failing.OrderID).Return(failingOrder, nil)
		f.orders.EXPECT().Get(mock.Anything, other.OrderID).Return(otherOrder, nil)
		f.publishedEvent("event-1")
		f.startsAt("event-1", new(dueNow.Add(-8*24*time.Hour)))
		f.undisputed(failing.OrderID)
		f.undisputed(other.OrderID)
		f.account(activeAccount(), entity.PayoutOnboardingStatusActive)
		f.settlements.EXPECT().Claim(mock.Anything, failing.ID, mock.Anything).
			Return(apperr.New(codes.Unavailable, "database down")).Once()
		f.claimsAndStarts(t, other)

		err := f.sweep(ctx)

		assert.ErrorIs(t, err, apperr.ErrInternal, "the run fails after the others")
		require.Len(t, f.releases, 1)
		assert.Equal(t, other.OrderID, f.releases[0].OrderID)
	})

	t.Run("fail when a work list fails", func(t *testing.T) {
		t.Parallel()
		f := newSettlementFixture(t, 7*24*time.Hour, time.Now)
		f.settlements.EXPECT().ListReleasing(mock.Anything).Return(nil, apperr.New(codes.Unavailable, "database down")).Once()

		assert.ErrorIs(t, f.sweep(ctx), apperr.ErrUnavailable)
	})
}

func TestSettlementUseCase_ReleaseDueSettlements_PayoutAccount(t *testing.T) {
	t.Parallel()

	t.Run("withhold without a payout account", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release-due-settlements "No payout account"
		f, s, _ := due(t)
		f.undisputed(s.OrderID)
		f.accounts.EXPECT().GetByOrganizerID(mock.Anything, "org-1").Return(nil, apperr.New(codes.NotFound, "no account")).Once()

		require.NoError(t, f.sweep(context.Background()))

		f.assertNotClaimed(t)
	})

	for _, status := range []entity.PayoutOnboardingStatus{entity.PayoutOnboardingStatusPending, entity.PayoutOnboardingStatusRestricted} {
		t.Run("withhold while the account is "+status.String(), func(t *testing.T) {
			t.Parallel()
			// @spec components/usecase/settlement/release-due-settlements "Onboarding not complete"
			f, s, _ := due(t)
			f.undisputed(s.OrderID)
			account := activeAccount()
			account.Status = status
			f.account(account, status)

			require.NoError(t, f.sweep(context.Background()))

			f.assertNotClaimed(t)
		})
	}
}

func TestSettlementUseCase_ReleaseDueSettlements_Disputed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("do not claim while a dispute is contested", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release-due-settlements "Disputed payment past the buffer"
		f, s, _ := due(t)
		f.disputes.EXPECT().ListByOrder(mock.Anything, s.OrderID).
			Return([]*entity.Dispute{{Status: entity.DisputeStatusContested}}, nil).Once()

		require.NoError(t, f.sweep(ctx))

		f.assertNotClaimed(t)
	})

	t.Run("do not claim while a lost dispute is unsettled", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release-due-settlements "Lost dispute not yet settled"
		f, s, _ := due(t)
		f.disputes.EXPECT().ListByOrder(mock.Anything, s.OrderID).
			Return([]*entity.Dispute{{Status: entity.DisputeStatusLost}}, nil).Once()

		require.NoError(t, f.sweep(ctx))

		f.assertNotClaimed(t)
	})

	t.Run("release on the run after the dispute is won", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/settlement/release-due-settlements "Dispute won"
		f, s, _ := due(t)
		f.disputes.EXPECT().ListByOrder(mock.Anything, s.OrderID).
			Return([]*entity.Dispute{{Status: entity.DisputeStatusContested}}, nil).Once()
		f.disputes.EXPECT().ListByOrder(mock.Anything, s.OrderID).
			Return([]*entity.Dispute{{Status: entity.DisputeStatusWon}}, nil).Once()
		f.account(activeAccount(), entity.PayoutOnboardingStatusActive)
		f.claimsAndStarts(t, s)

		require.NoError(t, f.sweep(ctx))
		assert.Empty(t, f.releases)
		require.NoError(t, f.sweep(ctx))
		assert.Len(t, f.releases, 1)
	})
}

func TestSettlementUseCase_ReleaseDueSettlements_ReleaseGate(t *testing.T) {
	t.Parallel()

	const buffer = 7 * 24 * time.Hour
	now := dueNow
	ptr := func(t time.Time) *time.Time { return &t }

	tests := []struct {
		name string
		// startTimes is the event start time returned on each successive run;
		// nil means the event has no start time yet.
		startTimes []*time.Time
		// wantClaimed is whether the Settlement is claimed on each run.
		wantClaimed []bool
	}{
		{
			// @spec components/usecase/settlement/release-due-settlements "Before the event plus 7 days"
			name:        "keep the settlement held when the event started 3 days ago",
			startTimes:  []*time.Time{ptr(now.Add(-3 * 24 * time.Hour))},
			wantClaimed: []bool{false},
		},
		{
			// @spec components/usecase/settlement/release-due-settlements "Event start unknown"
			name:        "keep the settlement held when the event has no start time",
			startTimes:  []*time.Time{nil},
			wantClaimed: []bool{false},
		},
		{
			// @spec components/usecase/settlement/release-due-settlements "Start time filled in after the purchase"
			name:        "claim on the next run once a start time 8 days ago is filled in",
			startTimes:  []*time.Time{nil, ptr(now.Add(-8 * 24 * time.Hour))},
			wantClaimed: []bool{false, true},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, order := dueSettlement("gate")
			f := newSettlementFixture(t, buffer, func() time.Time { return now })
			f.held(s, order)
			f.publishedEvent(s.EventID)
			// Each run reads the start time again, in order.
			for _, start := range tc.startTimes {
				f.starts.EXPECT().GetEventStartTime(mock.Anything, s.EventID).Return(tokyoEventStart(start), nil).Once()
			}
			if slices.Contains(tc.wantClaimed, true) {
				f.account(activeAccount(), entity.PayoutOnboardingStatusActive)
				f.claimsAndStarts(t, s)
			}

			var started int
			for run := range tc.startTimes {
				require.NoError(t, f.sweep(context.Background()))
				assert.Equal(t, tc.wantClaimed[run], len(f.releases) > started, "run %d", run+1)
				started = len(f.releases)
			}
		})
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// Cancelled event: the publish state is read on every run, before any payment
// provider call
// ─────────────────────────────────────────────────────────────────────────────

func TestSettlementUseCase_ReleaseDueSettlements_CancelledEvent(t *testing.T) {
	t.Parallel()

	const buffer = 7 * 24 * time.Hour
	now := dueNow

	t.Run("pay nothing for a cancelled event past the buffer", func(t *testing.T) {
		// @spec components/usecase/settlement/release-due-settlements "Cancelled event past the buffer"
		t.Parallel()
		var logs bytes.Buffer
		logger, err := logging.New(logging.WithWriter(&logs))
		require.NoError(t, err)
		s, order := dueSettlement("cancel")
		f := newSettlementFixtureWith(t, buffer, func() time.Time { return now }, logger)
		f.held(s, order)
		f.startsAt(s.EventID, new(now.Add(-8*24*time.Hour)))
		f.events.EXPECT().Get(mock.Anything, s.EventID).
			Return(eventInState(s.EventID, entity.PublishStateCancelled), nil).Once()
		// The Organizer's payout account is Active, and the run never reads it:
		// the strict mocks fail on any payment provider call.

		require.NoError(t, f.sweep(context.Background()))

		f.assertNotClaimed(t)
		assert.Equal(t, entity.SettlementStatusHeld, s.Status)
		assert.Contains(t, logs.String(), "payout sweep: event cancelled; payout withheld")
		assert.NotContains(t, logs.String(), "failed to release settlement", "no error is raised for the Settlement")
	})

	t.Run("skip a settlement whose event does not exist", func(t *testing.T) {
		t.Parallel()
		f := newSettlementFixture(t, buffer, func() time.Time { return now })
		f.held(&entity.Settlement{ID: "settle-gone", OrderID: "order-gone", EventID: "event-gone", Status: entity.SettlementStatusHeld},
			&entity.Order{ID: "order-gone"})
		f.events.EXPECT().Get(mock.Anything, "event-gone").Return(nil, apperr.New(codes.NotFound, "event not found")).Once()

		require.NoError(t, f.sweep(context.Background()))
		f.assertNotClaimed(t)
	})
}

// paysOut expects the charge of providerPaymentID to be resolved to
// providerChargeID and one payout to be created as providerPayoutID, once.
func (f *settlementFixture) paysOut(providerPaymentID, providerChargeID, providerPayoutID string) {
	f.orders.EXPECT().GetProviderChargeID(mock.Anything, providerPaymentID).Return(providerChargeID, nil).Once()
	f.settlements.EXPECT().CreatePayout(mock.Anything, mock.Anything).Return(providerPayoutID, nil).Once()
}

// assertNotPaidOut asserts that no payout was created and no Settlement was
// marked Released.
func (f *settlementFixture) assertNotPaidOut(t *testing.T) {
	t.Helper()
	f.settlements.AssertNotCalled(t, "CreatePayout", mock.Anything, mock.Anything)
	f.settlements.AssertNotCalled(t, "MarkReleased", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}
