package usecase

import (
	"context"
	"time"
)

// WorkflowReleaseDueSettlements is the stable name of the scheduled workflow
// that claims every held Settlement whose release gate has passed and starts
// its release.
const WorkflowReleaseDueSettlements = "release-due-settlements"

// ReleaseDueSettlementsSchedule runs [WorkflowReleaseDueSettlements] at second
// 0 of every fifth minute (a cron expression with seconds).
const ReleaseDueSettlementsSchedule = "0 */5 * * * *"

// releaseDueSettlementsPatch is the patch under which the sweep runs in steps.
const releaseDueSettlementsPatch = "settlement-step-per-settlement"

// ReleaseDueSettlementsWorkflow returns the workflow method the worker
// schedules as [WorkflowReleaseDueSettlements]: it runs
// [SettlementUseCase.ReleaseDueSettlements], a step for the work lists and one
// for each held Settlement. A run started before that runs
// [SettlementUseCase.ReleaseDueSettlementsInOneStep].
//
// Running a step again is safe: a Settlement is claimed once
// ([entity.SettlementRepository.Claim]) and a release runs once per claim, so
// nothing pays without a claim. A failed run is reported to an admin; the next
// tick sweeps again.
//
// It replaces the sweeper that ran in every fan API process (OpenSpec change
// add-prod-preview-release, design D10): the worker is the only process that
// runs schedules.
func ReleaseDueSettlementsWorkflow(uc SettlementUseCase) func(context.Context, Flow, time.Time) (struct{}, error) {
	return func(ctx context.Context, f Flow, _ time.Time) (struct{}, error) {
		patched, err := f.Patched(ctx, releaseDueSettlementsPatch)
		if err != nil {
			return struct{}{}, err
		}
		if !patched {
			return Step(ctx, f, "release due settlements", func(ctx context.Context) (struct{}, error) {
				return struct{}{}, uc.ReleaseDueSettlementsInOneStep(ctx)
			})
		}
		return struct{}{}, uc.ReleaseDueSettlements(ctx, f)
	}
}
