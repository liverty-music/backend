package usecase_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// callerWait is how long a call from an app waits for its workflow.
const callerWait = 8 * time.Second

// runConfirm is the RunConfirm of one kind of entry.
type runConfirm func(ctx context.Context, f usecase.Flow, in usecase.ConfirmRequest) (usecase.ConfirmResult, error)

// expectConfirmStart expects times starts of the named confirm workflow for the
// card authorization, on the checkout queue with a deadline 24 hours after now.
func expectConfirmStart(t *testing.T, workflows *ucmocks.MockWorkflows, workflow, cardAuthorizationID string, now time.Time, times int) {
	t.Helper()
	workflows.EXPECT().Start(mock.Anything, workflow, "confirm:"+cardAuthorizationID,
		usecase.ConfirmRequest{CardAuthorizationID: cardAuthorizationID}, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, _, _ string, _ any, opts ...usecase.StartOption) error {
			o := usecase.NewStartOptions(opts...)
			assert.Equal(t, usecase.CheckoutQueue, o.Queue)
			assert.Equal(t, now.Add(24*time.Hour), o.Deadline)
			return nil
		}).Times(times)
}

// expectDecision expects one Confirm to start the workflow, and makes its wait
// run it to its end with flow, as the worker does, and answer as Await does.
func expectDecision(t *testing.T, workflows *ucmocks.MockWorkflows, workflow, cardAuthorizationID string, now time.Time, run runConfirm, flow usecase.Flow) {
	t.Helper()
	expectConfirmStart(t, workflows, workflow, cardAuthorizationID, now, 1)
	workflows.EXPECT().Await(mock.Anything, "confirm:"+cardAuthorizationID, callerWait, mock.Anything).
		RunAndReturn(func(ctx context.Context, _ string, _ time.Duration, out any) error {
			result, err := run(ctx, flow, usecase.ConfirmRequest{CardAuthorizationID: cardAuthorizationID})
			if err != nil {
				return fmt.Errorf("%w: %w", usecase.ErrWorkflowFailed, err)
			}
			recorded, err := json.Marshal(result)
			require.NoError(t, err)
			return json.Unmarshal(recorded, out)
		}).Once()
}

// decides makes one Confirm of pi_1 at now decide it to its end.
func (f *lotteryFixture) decides(t *testing.T, now time.Time) {
	t.Helper()
	expectDecision(t, f.workflows, usecase.WorkflowConfirmLotteryEntry, "pi_1", now, f.uc.RunConfirm, &inlineFlow{})
}

// decides makes one Confirm of ca-1 decide it to its end.
func (f *resaleEntryFixture) decides(t *testing.T) {
	t.Helper()
	expectDecision(t, f.workflows, usecase.WorkflowConfirmResaleEntry, "ca-1", reNow, f.uc.RunConfirm, &inlineFlow{})
}

func TestEntryConfirm_StoppedBetweenRefusalAndRelease(t *testing.T) {
	t.Parallel()
	// @spec components/usecase/lottery-entry/confirm "Server stops between the refusal and the release"
	f := newLotteryFixture(t, duringWindow, 1)
	f.readsSaleAndStock(lotterySale(entity.VerificationRequirementNone), leStock(100, 0))
	f.cardAuthorizations.EXPECT().Get(mock.Anything, "pi_1").
		Return(authorization("pi_1", entity.CardAuthorizationStatusAuthorized, 16000, entity.CardBrandAmex, "fan-1", 2, nil), nil).Once()
	f.entries.EXPECT().GetByCardAuthorizationID(mock.Anything, "pi_1").Return(nil, apperr.ErrNotFound).Once()
	in := usecase.ConfirmRequest{CardAuthorizationID: "pi_1"}
	flow := newReplayFlow()
	flow.stopAt = "release"

	_, err := f.uc.RunConfirm(context.Background(), flow, in)
	require.ErrorIs(t, err, errStopped)
	f.cardAuthorizations.AssertNotCalled(t, "Release", mock.Anything, mock.Anything)

	// The worker runs again: nobody calls Confirm, nothing is decided again.
	flow.stopAt = ""
	f.cardAuthorizations.EXPECT().Release(mock.Anything, "pi_1").Return(nil).Once()
	got, err := f.uc.RunConfirm(context.Background(), flow, in)
	require.NoError(t, err)
	require.NotNil(t, got.Refusal)
	assert.Equal(t, codes.FailedPrecondition, got.Refusal.Code)
}

func TestEntryConfirm_DecidedAgainAfterTheEntryWasMade(t *testing.T) {
	t.Parallel()
	// A run started again after its record was deleted, when the application
	// would be refused: what an Order holds is never released.
	f := newLotteryFixture(t, duringWindow, 1)
	f.cardAuthorizations.EXPECT().Get(mock.Anything, "pi_1").
		Return(authorization("pi_1", entity.CardAuthorizationStatusAuthorized, 9000, "visa", "fan-1", 2, nil), nil).Once()
	f.entries.EXPECT().GetByCardAuthorizationID(mock.Anything, "pi_1").
		Return(lotteryEntry("entry-1", "stock-1", "fan-1", entity.LotteryEntryStateEntered, 2, "pi_1"), nil).Once()

	got, err := f.uc.RunConfirm(context.Background(), &inlineFlow{}, usecase.ConfirmRequest{CardAuthorizationID: "pi_1"})

	require.NoError(t, err)
	assert.Nil(t, got.Refusal)
	f.cardAuthorizations.AssertNotCalled(t, "Release", mock.Anything, mock.Anything)
}
