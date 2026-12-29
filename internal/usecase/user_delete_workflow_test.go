package usecase_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
)

// serialized expects times deletion steps, each run under the mocked lock.
func (d *userTestDeps) serialized(times int) {
	d.repo.EXPECT().SerializeDeletion(mock.Anything, deletionTestUser.ID, mock.Anything).
		RunAndReturn(func(ctx context.Context, _ string, fn func(context.Context) error) error { return fn(ctx) }).Times(times)
}

// found expects times reads of the stored User.
func (d *userTestDeps) found(times int) {
	d.repo.EXPECT().Get(mock.Anything, deletionTestUser.ID).Return(deletionTestUser, nil).Times(times)
}

// removalStarts expects one delete-user run to be started with a deadline 24
// hours ahead, and returns its input once Delete started it.
func (d *userTestDeps) removalStarts(t *testing.T) *usecase.UserDeletion {
	t.Helper()
	in := &usecase.UserDeletion{}
	d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowDeleteUser, mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, _, id string, input any, opts ...usecase.StartOption) error {
			assert.True(t, strings.HasPrefix(id, usecase.WorkflowDeleteUser+":"+deletionTestUser.ID+":"), "workflow id %s", id)
			assert.WithinDuration(t, time.Now().Add(24*time.Hour), usecase.NewStartOptions(opts...).Deadline, time.Minute)
			*in = input.(usecase.UserDeletion)
			assert.Equal(t, usecase.UserDeletion{UserID: deletionTestUser.ID, ProviderUserID: "zitadel-user-1"}, *in)
			return nil
		}).Once()
	return in
}

// removalRuns makes one Delete's wait run the removal it started to its end
// with f, as the worker does within the wait, and answer its failure as Await
// does.
func (d *userTestDeps) removalRuns(t *testing.T, f usecase.Flow) {
	t.Helper()
	in := d.removalStarts(t)
	d.workflows.EXPECT().Await(mock.Anything, mock.Anything, 5*time.Second, mock.Anything).
		RunAndReturn(func(ctx context.Context, _ string, _ time.Duration, _ any) error {
			if _, err := d.uc.RunDeleteUser(ctx, f, *in); err != nil {
				return fmt.Errorf("%w: %w", usecase.ErrWorkflowFailed, err)
			}
			return nil
		}).Once()
}

// removes expects the record and then the identity to be removed once.
func (d *userTestDeps) removes() {
	record := d.repo.EXPECT().Delete(mock.Anything, deletionTestUser.ID).Return(nil).Once()
	d.identityRemover.EXPECT().DeleteIdentity(mock.Anything, "zitadel-user-1").Return(nil).Once().NotBefore(record)
}

// gone expects times reads that find no User.
func (d *userTestDeps) gone(times int) {
	d.repo.EXPECT().Get(mock.Anything, deletionTestUser.ID).Return(nil, apperr.New(codes.NotFound, "user not found")).Times(times)
}

func TestUserUseCase_Delete(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	userID := deletionTestUser.ID

	removed := []struct {
		name  string
		reads deletionReads
	}{
		{
			// @spec components/usecase/user/delete "Existing user"
			// @spec components/usecase/user/delete "Order of the removal"
			name: "removes the user and then the identity",
		},
		{
			// @spec components/usecase/user/delete "User whose concerts are over"
			name: "removes a user whose only ticket is for a past event",
			reads: deletionReads{
				tickets: []*entity.Ticket{issuedTicketFor("t1", "e1")},
				events:  []*entity.Event{eventOn("e1", -1)},
			},
		},
		{
			// @spec components/usecase/user/delete "User with a resold listing awaiting its refund"
			// The listing is Sold and has no refund time: the user is removed.
			// That the refund runs without the user is covered where it runs:
			// ResaleListingUseCase.RefundSold reads no User (TestResaleListingUseCase_RefundSold),
			// and SendResaleSold skips the email of a deleted user (the "listing's user deleted" test).
			name: "removes a user whose only resale listing is sold and not refunded yet",
			reads: deletionReads{
				listings: []*entity.ResaleListing{{ID: "l1", EventID: "e1", Status: entity.ResaleListingStatusSold}},
			},
		},
		{
			// @spec components/usecase/user/delete "User with only refunded purchases"
			name: "removes a user whose only ticket is voided",
			reads: deletionReads{
				tickets: []*entity.Ticket{{ID: "t1", EventID: "e1", Status: entity.TicketStatusVoided}},
			},
		},
	}
	for _, tt := range removed {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := newUserTestDeps(t)
			// Delete reads the User and its blockers, and so does the removal
			// of the record.
			d.found(4)
			tt.reads.expect(ctx, d, 2)
			d.serialized(1)
			d.removalRuns(t, &inlineFlow{})
			d.removes()

			assert.NoError(t, d.uc.Delete(ctx, userID))
		})
	}

	refused := []struct {
		name  string
		reads deletionReads
	}{
		{
			// @spec components/usecase/user/delete "User holding a ticket"
			name: "refuses a user holding an issued ticket for an upcoming event",
			reads: deletionReads{
				tickets: []*entity.Ticket{issuedTicketFor("t1", "e1")},
				events:  []*entity.Event{eventOn("e1", 0)},
			},
		},
		{
			// @spec components/usecase/user/delete "User with a listed resale"
			name: "refuses a user with a listed resale",
			reads: deletionReads{
				events:   []*entity.Event{eventStartingIn("e1", 7*24*time.Hour)},
				listings: []*entity.ResaleListing{listedFor("l1", "e1")},
			},
		},
		{
			// @spec components/usecase/user/delete "User with an entry awaiting its draw"
			name:  "refuses a user with an entered lottery entry",
			reads: deletionReads{entries: []*entity.LotteryEntry{{ID: "le1", State: entity.LotteryEntryStateEntered}}},
		},
		{
			// @spec components/usecase/user/delete "User paying for tickets"
			name:  "refuses a user with a committed checkout",
			reads: deletionReads{checkouts: []*entity.Checkout{{ID: "c1", Status: entity.CheckoutStatusCommitted}}},
		},
		{
			// @spec components/usecase/user/delete "User whose win is being charged"
			name:  "refuses a user with a won entry whose order is pending",
			reads: deletionReads{entries: []*entity.LotteryEntry{{ID: "le1", State: entity.LotteryEntryStateWon}}},
		},
		{
			// @spec components/usecase/user/delete "User with a resale entry awaiting its draw"
			name:  "refuses a user with an entered resale entry",
			reads: deletionReads{resaleEntries: []*entity.ResaleEntry{{ID: "re1", State: entity.ResaleEntryStateEntered}}},
		},
	}
	for _, tt := range refused {
		t.Run(tt.name+" and starts no removal", func(t *testing.T) {
			t.Parallel()
			d := newUserTestDeps(t) // no workflow, lock or removal expectation
			d.found(2)
			tt.reads.expect(ctx, d, 1)

			assert.ErrorIs(t, d.uc.Delete(ctx, userID), apperr.ErrFailedPrecondition)
		})
	}

	// @spec components/usecase/user/delete "Unknown user"
	t.Run("returns NotFound for an unknown user", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.repo.EXPECT().Get(ctx, userID).Return(nil, apperr.New(codes.NotFound, "user not found")).Once()

		assert.ErrorIs(t, d.uc.Delete(ctx, userID), apperr.ErrNotFound)
	})

	t.Run("returns Unavailable when the removal cannot be started", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.found(2)
		deletionReads{}.expect(ctx, d, 1)
		d.workflows.EXPECT().Start(mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Return(apperr.New(codes.Internal, "start workflow delete-user")).Once()

		assert.ErrorIs(t, d.uc.Delete(ctx, userID), apperr.ErrUnavailable)
	})

	t.Run("returns Unavailable when the wait for the removal cannot be read", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.found(2)
		deletionReads{}.expect(ctx, d, 1)
		d.removalStarts(t)
		d.workflows.EXPECT().Await(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Return(apperr.New(codes.Internal, "await workflow")).Once()

		assert.ErrorIs(t, d.uc.Delete(ctx, userID), apperr.ErrUnavailable)
	})

	// @spec components/usecase/user/delete "Retry after the record failed"
	t.Run("a second call removes the user after a removal ended with the record failing", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		// Each call: Delete and its blockers, the removal and its blockers;
		// the failed one reads the User once more.
		d.found(9)
		deletionReads{}.expect(ctx, d, 4)
		d.serialized(2)
		d.repo.EXPECT().Delete(mock.Anything, userID).Return(apperr.New(codes.Internal, "delete failed")).Once()
		d.removalRuns(t, &inlineFlow{})
		assert.ErrorIs(t, d.uc.Delete(ctx, userID), apperr.ErrInternal)

		d.removes()
		d.removalRuns(t, &inlineFlow{})
		assert.NoError(t, d.uc.Delete(ctx, userID))
	})
}

// A removal that ends with an error is reported to an admin by the workflow
// runtime (TestClient_AwaitKeepsTheCodeOfAFailedRun), so these tests check
// how the run ends.
func TestUserUseCase_RunDeleteUser(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	userID := deletionTestUser.ID
	request := usecase.UserDeletion{UserID: userID, ProviderUserID: "zitadel-user-1"}
	unavailable := apperr.New(codes.Unavailable, "database down")
	committed := []*entity.Checkout{{ID: "c1", Status: entity.CheckoutStatusCommitted}}
	// reads expects times blocker reads that find nothing, and checkouts
	// times more that find none either.
	reads := func(d *userTestDeps, times, checkouts int) {
		uid := entity.UserID(userID)
		d.ticketRepo.EXPECT().ListByUser(mock.Anything, uid).Return(nil, nil).Times(times)
		d.listingRepo.EXPECT().ListByUser(mock.Anything, uid).Return(nil, nil).Times(times)
		d.entryRepo.EXPECT().ListByUser(mock.Anything, uid).Return(nil, nil).Times(times)
		d.resaleEntryRepo.EXPECT().ListByUser(mock.Anything, uid).Return(nil, nil).Times(times)
		d.checkoutRepo.EXPECT().ListByUser(mock.Anything, uid).Return(nil, nil).Times(checkouts)
	}

	// @spec components/usecase/user/delete "Record removal fails once"
	t.Run("tries the record removal again and removes both without another call", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.found(6)
		deletionReads{}.expect(ctx, d, 3)
		d.serialized(2)
		d.repo.EXPECT().Delete(mock.Anything, userID).Return(unavailable).Once()
		d.removes()
		d.removalRuns(t, &retryingFlow{})

		assert.NoError(t, d.uc.Delete(ctx, userID))
	})

	// @spec components/usecase/user/delete "Identity removal fails once"
	t.Run("tries the identity removal again without removing the record twice", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.found(2)
		deletionReads{}.expect(ctx, d, 1)
		d.serialized(1)
		d.repo.EXPECT().Delete(mock.Anything, userID).Return(nil).Once()
		d.identityRemover.EXPECT().DeleteIdentity(mock.Anything, "zitadel-user-1").
			Return(apperr.New(codes.Unavailable, "identity provider down")).Once()
		d.identityRemover.EXPECT().DeleteIdentity(mock.Anything, "zitadel-user-1").Return(nil).Once()

		_, err := d.uc.RunDeleteUser(ctx, &retryingFlow{}, request)

		assert.NoError(t, err)
	})

	// @spec components/usecase/user/delete "Identity provider down for a minute"
	// @spec components/usecase/user/delete "Removal takes longer than the wait"
	t.Run("Delete succeeds when the wait ends first, and the run removes the identity later", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.found(4)
		deletionReads{}.expect(ctx, d, 2)
		d.serialized(1)
		d.identityRemover.EXPECT().DeleteIdentity(mock.Anything, "zitadel-user-1").
			Return(apperr.New(codes.Unavailable, "identity provider down")).Twice()
		d.removes()
		in := d.removalStarts(t)
		d.workflows.EXPECT().Await(mock.Anything, mock.Anything, 5*time.Second, mock.Anything).
			Return(apperr.New(codes.DeadlineExceeded, "still running")).Once()

		require.NoError(t, d.uc.Delete(ctx, userID))
		_, err := d.uc.RunDeleteUser(ctx, &retryingFlow{}, *in)

		assert.NoError(t, err)
	})

	// @spec components/usecase/user/delete "Restart in the middle"
	t.Run("a resumed run removes the identity without removing the user again", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.found(2)
		deletionReads{}.expect(ctx, d, 1)
		d.serialized(1)
		d.removes()
		f := newReplayFlow()
		f.stopAt = "remove-identity"

		_, err := d.uc.RunDeleteUser(ctx, f, request)
		require.ErrorIs(t, err, errStopped)
		f.stopAt = ""
		_, err = d.uc.RunDeleteUser(ctx, f, request)

		assert.NoError(t, err)
	})

	// @spec components/usecase/user/delete "Failure that a retry cannot fix"
	t.Run("Delete fails with the code of a record removal that failed and keeps the identity", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t) // no identity expectation: a call fails the test
		d.found(5)
		deletionReads{}.expect(ctx, d, 2)
		d.serialized(1)
		d.repo.EXPECT().Delete(mock.Anything, userID).Return(apperr.New(codes.Internal, "delete failed")).Once()
		f := &retryingFlow{}
		d.removalRuns(t, f)

		err := d.uc.Delete(ctx, userID)

		assert.ErrorIs(t, err, apperr.ErrInternal)
		assert.ErrorIs(t, err, usecase.ErrWorkflowFailed)
		// The removal fails with a code a try cannot fix, so no step is
		// tried again.
		assert.Equal(t, 1, f.tries)
	})

	// @spec components/usecase/user/delete "Identity that cannot be removed"
	t.Run("Delete succeeds once the user is removed, though the run fails", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.found(4)
		d.gone(1)
		deletionReads{}.expect(ctx, d, 2)
		d.serialized(1)
		d.repo.EXPECT().Delete(mock.Anything, userID).Return(nil).Once()
		refused := apperr.New(codes.Internal, "delete zitadel user")
		d.identityRemover.EXPECT().DeleteIdentity(mock.Anything, "zitadel-user-1").Return(refused).Once()
		var runErr error
		in := d.removalStarts(t)
		d.workflows.EXPECT().Await(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			RunAndReturn(func(ctx context.Context, _ string, _ time.Duration, _ any) error {
				_, runErr = d.uc.RunDeleteUser(ctx, &retryingFlow{}, *in)
				return fmt.Errorf("%w: %w", usecase.ErrWorkflowFailed, runErr)
			}).Once()

		assert.NoError(t, d.uc.Delete(ctx, userID))
		assert.ErrorIs(t, runErr, apperr.ErrInternal, "the run ends with the failure, which is reported")
	})

	t.Run("a run that failed with DeadlineExceeded is not mistaken for the wait ending", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.found(3)
		deletionReads{}.expect(ctx, d, 1)
		d.removalStarts(t)
		d.workflows.EXPECT().Await(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Return(fmt.Errorf("%w: %w", usecase.ErrWorkflowFailed, apperr.New(codes.DeadlineExceeded, "step timed out"))).Once()

		assert.ErrorIs(t, d.uc.Delete(ctx, userID), apperr.ErrDeadlineExceeded)
	})

	// @spec components/usecase/user/delete "Blocker appears before the removal"
	t.Run("a blocker the removal finds keeps the user and its identity", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.found(5)
		reads(d, 2, 1)
		d.checkoutRepo.EXPECT().ListByUser(mock.Anything, entity.UserID(userID)).Return(committed, nil).Once()
		d.serialized(1)
		d.removalRuns(t, &retryingFlow{})

		err := d.uc.Delete(ctx, userID)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.ErrorIs(t, err, usecase.ErrWorkflowFailed)
	})

	// @spec components/usecase/user/delete "Blocker appears before a retry"
	t.Run("a blocker found before the next try keeps the user and its identity", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.found(4)
		reads(d, 2, 1)
		d.checkoutRepo.EXPECT().ListByUser(mock.Anything, entity.UserID(userID)).Return(committed, nil).Once()
		d.serialized(2)
		d.repo.EXPECT().Delete(mock.Anything, userID).Return(unavailable).Once()

		_, err := d.uc.RunDeleteUser(ctx, &retryingFlow{}, request)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	// @spec components/usecase/user/delete "Two removals of one User"
	t.Run("a second removal finds the user gone and ends without an error", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.found(2)
		d.gone(1)
		deletionReads{}.expect(ctx, d, 1)
		d.serialized(2)
		d.repo.EXPECT().Delete(mock.Anything, userID).Return(nil).Once()
		// An identity already gone counts as removed.
		d.identityRemover.EXPECT().DeleteIdentity(mock.Anything, "zitadel-user-1").Return(nil).Twice()

		_, first := d.uc.RunDeleteUser(ctx, &inlineFlow{}, request)
		_, second := d.uc.RunDeleteUser(ctx, &inlineFlow{}, request)

		assert.NoError(t, first)
		assert.NoError(t, second)
	})

	t.Run("removes nothing without identity removal configured", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDepsNoVerifier(t) // no expectation: a read or removal fails the test

		_, err := d.uc.RunDeleteUser(ctx, &inlineFlow{}, request)

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})
}

// The 90 seconds are the delay of the run the removal starts; the engine
// runs it then, and tries a step that fails with Unavailable again until its
// deadline.
func TestUserUseCase_ForgetRemovedIdentity(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	userID := deletionTestUser.ID
	request := usecase.UserDeletion{UserID: userID, ProviderUserID: "zitadel-user-1"}

	// @spec components/usecase/user/delete "Identity removed"
	t.Run("the identity is forgotten 90 seconds after the removal removed it", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.found(2)
		deletionReads{}.expect(ctx, d, 1)
		d.serialized(1)
		d.removes()
		f := &inlineFlow{}

		_, err := d.uc.RunDeleteUser(ctx, f, request)
		require.NoError(t, err)

		require.Len(t, f.starts, 1)
		start := f.starts[0]
		assert.Equal(t, usecase.WorkflowForgetRemovedIdentity, start.workflow)
		assert.Equal(t, "forget-removed-identity:zitadel-user-1", start.id, "one run per identity")
		assert.Equal(t, "zitadel-user-1", start.input)
		assert.Equal(t, 90*time.Second, start.options.Delay)
		assert.WithinDuration(t, time.Now().Add(90*time.Second+24*time.Hour), start.options.Deadline, time.Minute)

		d.repo.EXPECT().ForgetRemovedIdentity(mock.Anything, "zitadel-user-1").Return(nil).Once()
		_, err = d.uc.RunForgetRemovedIdentity(ctx, &inlineFlow{}, "zitadel-user-1")
		assert.NoError(t, err)
	})

	// @spec components/usecase/user/delete "Identity not removed"
	t.Run("a removal that did not remove the identity leaves the record", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.found(2)
		deletionReads{}.expect(ctx, d, 1)
		d.serialized(1)
		d.repo.EXPECT().Delete(mock.Anything, userID).Return(nil).Once()
		d.identityRemover.EXPECT().DeleteIdentity(mock.Anything, "zitadel-user-1").
			Return(apperr.New(codes.Internal, "refused")).Once()
		f := &inlineFlow{}

		_, err := d.uc.RunDeleteUser(ctx, f, request)

		assert.ErrorIs(t, err, apperr.ErrInternal)
		assert.Empty(t, f.starts, "nothing is forgotten")
	})

	t.Run("a run started before the forgetting existed ends after the identity", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.found(2)
		deletionReads{}.expect(ctx, d, 1)
		d.serialized(1)
		d.removes()
		f := &inlineFlow{beforePatch: true}

		_, err := d.uc.RunDeleteUser(ctx, f, request)

		require.NoError(t, err)
		assert.Empty(t, f.starts)
	})

	t.Run("forgetting fails with the store's code, for the engine to try again", func(t *testing.T) {
		t.Parallel()
		d := newUserTestDeps(t)
		d.repo.EXPECT().ForgetRemovedIdentity(mock.Anything, "zitadel-user-1").
			Return(apperr.New(codes.Unavailable, "database down")).Once()

		_, err := d.uc.RunForgetRemovedIdentity(ctx, &inlineFlow{}, "zitadel-user-1")

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
	})
}

func TestUserUseCase_Delete_EndsFollowPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	userID := deletionTestUser.ID
	customer := "cus_fan"
	periodEnd := time.Now().Add(10 * 24 * time.Hour)

	// removedWith runs a Delete of a User whose FollowPlan is plan through
	// the removal with f, and expects the record and identity removed.
	removedWith := func(t *testing.T, plan *entity.FollowPlan, f usecase.Flow, endings func(d *userTestDeps)) *userTestDeps {
		t.Helper()
		d := newUserTestDepsWithPlan(t, plan)
		d.found(4)
		deletionReads{}.expect(ctx, d, 2)
		d.serialized(1)
		endings(d)
		d.removalRuns(t, f)
		d.removes()
		return d
	}

	t.Run("fan at Arena deletes the account", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/user/delete "Fan at Arena deletes the account"
		plan := &entity.FollowPlan{
			UserID: userID, Tier: entity.FollowPlanTierArena, Status: entity.FollowPlanStatusActive,
			PeriodEndTime: &periodEnd, ProviderCustomerID: &customer, ProviderSubscriptionID: new("sub_arena"),
		}
		d := removedWith(t, plan, &inlineFlow{}, func(d *userTestDeps) {
			// Ending is EndSubscriptions: at once and with no refund.
			d.subscriptions.EXPECT().EndSubscriptions(mock.Anything, customer).Return(nil).Once()
		})

		assert.NoError(t, d.uc.Delete(ctx, userID))
	})

	t.Run("payment provider down for a minute", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/user/delete "Payment provider down for a minute"
		plan := &entity.FollowPlan{
			UserID: userID, Tier: entity.FollowPlanTierHall, Status: entity.FollowPlanStatusActive,
			PeriodEndTime: &periodEnd, ProviderCustomerID: &customer, ProviderSubscriptionID: new("sub_hall"),
		}
		f := &retryingFlow{}
		d := removedWith(t, plan, f, func(d *userTestDeps) {
			d.subscriptions.EXPECT().EndSubscriptions(mock.Anything, customer).
				Return(apperr.New(codes.Unavailable, "stripe down")).Once()
			d.subscriptions.EXPECT().EndSubscriptions(mock.Anything, customer).Return(nil).Once()
		})

		assert.NoError(t, d.uc.Delete(ctx, userID))
	})

	t.Run("payment not yet reported", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/user/delete "Payment not yet reported"
		// Subscribe stored the customer; the plan is still at LiveHouse.
		plan := entity.NewFollowPlan(userID)
		plan.ProviderCustomerID = &customer
		d := removedWith(t, plan, &inlineFlow{}, func(d *userTestDeps) {
			d.subscriptions.EXPECT().EndSubscriptions(mock.Anything, customer).Return(nil).Once()
		})

		assert.NoError(t, d.uc.Delete(ctx, userID))
	})

	t.Run("fan who never paid", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/user/delete "Fan who never paid"
		// The strict subscriptions mock fails the test on any call.
		d := removedWith(t, nil, &inlineFlow{}, func(*userTestDeps) {})

		assert.NoError(t, d.uc.Delete(ctx, userID))
	})

	t.Run("failure to end stops the removal", func(t *testing.T) {
		t.Parallel()
		plan := entity.NewFollowPlan(userID)
		plan.ProviderCustomerID = &customer
		d := newUserTestDepsWithPlan(t, plan)
		// Delete reads the User before the removal and after it failed.
		d.found(3)
		deletionReads{}.expect(ctx, d, 1)
		d.subscriptions.EXPECT().EndSubscriptions(mock.Anything, customer).Return(apperr.New(codes.Internal, "card error")).Once()
		d.removalRuns(t, &inlineFlow{})

		// No lock, record or identity removal: the strict mocks fail on one.
		assert.ErrorIs(t, d.uc.Delete(ctx, userID), apperr.ErrInternal)
	})
}
