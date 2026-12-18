package usecase_test

import (
	"context"
	"testing"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestOrganizerUseCase_SendSignInLinks(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	const email = "band@example.com"

	// expectStart expects one start of the send-sign-in-links workflow with the
	// address as the caller gave it, whatever its id.
	expectStart := func(d *organizerTestDeps, address string, times int) {
		d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSendSignInLinks, mock.Anything,
			usecase.SignInLinksRequest{Email: address}, mock.Anything).Return(nil).Times(times)
	}

	t.Run("answers by starting a workflow that survives a stop", func(t *testing.T) {
		t.Parallel()
		d := newOrganizerTestDeps(t)
		expectStart(d, email, 1)

		// Neither the lookup nor the send runs before it returns: the strict
		// mocks fail the test if anything is read or sent.
		d.uc.SendSignInLinks(ctx, email)
	})

	t.Run("starts a workflow of its own for every accepted request", func(t *testing.T) {
		t.Parallel()
		d := newOrganizerTestDeps(t)
		ids := map[string]bool{}
		d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSendSignInLinks, mock.Anything, mock.Anything, mock.Anything).
			RunAndReturn(func(_ context.Context, _, id string, _ any, _ ...usecase.StartOption) error {
				ids[id] = true
				return nil
			}).Twice()

		d.uc.SendSignInLinks(ctx, email)
		d.uc.SendSignInLinks(ctx, email)

		assert.Len(t, ids, 2, "each request sends its own email")
	})

	// @spec components/usecase/organizer/send-sign-in-links "Mail service unavailable"
	t.Run("still succeeds when the workflow cannot be started", func(t *testing.T) {
		t.Parallel()
		d := newOrganizerTestDeps(t)
		d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSendSignInLinks, mock.Anything, mock.Anything, mock.Anything).
			Return(apperr.New(codes.Unavailable, "workflow database down")).Once()

		d.uc.SendSignInLinks(ctx, email)
	})

	// @spec components/usecase/organizer/send-sign-in-links "Fourth request for one address"
	t.Run("sends at most 3 emails per address, comparing it without regard to letter case", func(t *testing.T) {
		t.Parallel()
		d := newOrganizerTestDeps(t)
		d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSendSignInLinks, mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Times(3)

		d.uc.SendSignInLinks(ctx, email)
		d.uc.SendSignInLinks(ctx, "Band@Example.com")
		d.uc.SendSignInLinks(ctx, email)
		// The fourth request within the window returns without starting
		// anything (the mock allows exactly three starts).
		d.uc.SendSignInLinks(ctx, "BAND@example.com")

		// Another address has its own allowance.
		expectStart(d, "other@example.com", 1)
		d.uc.SendSignInLinks(ctx, "other@example.com")
	})
}

func TestOrganizerUseCase_RunSendSignInLinks(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	const email = "band@example.com"
	xx := &entity.Organizer{ID: "org-xx", Name: "XX Records", ShortName: "xx-records", OwnerEmail: email, Status: entity.OrganizerStatusActive}
	sentTo := []*entity.Organizer{{Name: "XX Records", ShortName: "xx-records"}}
	in := usecase.SignInLinksRequest{Email: email}

	// @spec components/usecase/organizer/send-sign-in-links "Owner asks for links"
	t.Run("sends the links of the active Organizers the address owns", func(t *testing.T) {
		t.Parallel()
		d := newOrganizerTestDeps(t)
		d.orgRepo.EXPECT().ListByOwnerEmail(mock.Anything, email).Return([]*entity.Organizer{xx}, nil).Once()
		d.email.creates(entity.EmailKindSignInLinks, "email-1")
		d.email.notFound("email-1")
		d.signInLinks.EXPECT().SendSignInLinks(mock.Anything, "email-1", email, sentTo).Return("msg-1", nil).Once()

		_, err := d.uc.RunSendSignInLinks(ctx, &inlineFlow{}, in)

		require.NoError(t, err)
	})

	t.Run("sends to the owner email as stored when the request spells it in other letter case", func(t *testing.T) {
		t.Parallel()
		d := newOrganizerTestDeps(t)
		d.orgRepo.EXPECT().ListByOwnerEmail(mock.Anything, "Band@Example.com").Return([]*entity.Organizer{xx}, nil).Once()
		d.email.creates(entity.EmailKindSignInLinks, "email-1")
		d.email.notFound("email-1")
		d.signInLinks.EXPECT().SendSignInLinks(mock.Anything, "email-1", email, sentTo).Return("msg-1", nil).Once()

		_, err := d.uc.RunSendSignInLinks(ctx, &inlineFlow{}, usecase.SignInLinksRequest{Email: "Band@Example.com"})

		require.NoError(t, err)
	})

	// @spec components/usecase/organizer/send-sign-in-links "Address that owns nothing"
	t.Run("sends nothing for an address that owns no active Organizer", func(t *testing.T) {
		t.Parallel()
		d := newOrganizerTestDeps(t)
		d.orgRepo.EXPECT().ListByOwnerEmail(mock.Anything, "nobody@example.com").Return([]*entity.Organizer{}, nil).Once()
		// No Email is created and the strict SignInLinkSender mock fails the
		// test if anything is sent.

		_, err := d.uc.RunSendSignInLinks(ctx, &inlineFlow{}, usecase.SignInLinksRequest{Email: "nobody@example.com"})

		require.NoError(t, err)
	})

	// @spec components/usecase/organizer/send-sign-in-links "Mail service unavailable"
	t.Run("answers the request, then ends the workflow with the failure when the mail service refuses the email", func(t *testing.T) {
		t.Parallel()
		d := newOrganizerTestDeps(t)
		// The workflow runs after the request returned: Start records the run
		// and its result, as the runtime does for the engine's report.
		var runErr error
		var started bool
		d.workflows.EXPECT().Start(mock.Anything, usecase.WorkflowSendSignInLinks, mock.Anything, mock.Anything, mock.Anything).
			RunAndReturn(func(ctx context.Context, _, _ string, input any, _ ...usecase.StartOption) error {
				started = true
				in, ok := input.(usecase.SignInLinksRequest)
				require.True(t, ok)
				_, runErr = d.uc.RunSendSignInLinks(ctx, &inlineFlow{}, in)
				return nil
			}).Once()
		d.orgRepo.EXPECT().ListByOwnerEmail(mock.Anything, email).Return([]*entity.Organizer{xx}, nil).Once()
		d.email.creates(entity.EmailKindSignInLinks, "email-1")
		d.email.notFound("email-1")
		d.signInLinks.EXPECT().SendSignInLinks(mock.Anything, "email-1", email, sentTo).
			Return("", apperr.New(codes.Internal, "sign-in links cannot be sent")).Once()

		d.uc.SendSignInLinks(ctx, email)

		assert.True(t, started, "the request was answered by starting the workflow")
		assert.ErrorIs(t, runErr, apperr.ErrInternal, "the workflow ends with the failure, which the engine reports for an admin")
	})

	t.Run("fails when the Organizers cannot be read", func(t *testing.T) {
		t.Parallel()
		d := newOrganizerTestDeps(t)
		d.orgRepo.EXPECT().ListByOwnerEmail(mock.Anything, email).Return(nil, apperr.ErrInternal).Once()

		_, err := d.uc.RunSendSignInLinks(ctx, &inlineFlow{}, in)

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})

	// @spec components/usecase/organizer/send-sign-in-links "Stopped while sending"
	t.Run("the run taken up again after a stop sends one email", func(t *testing.T) {
		t.Parallel()
		d := newOrganizerTestDeps(t)
		d.orgRepo.EXPECT().ListByOwnerEmail(mock.Anything, email).Return([]*entity.Organizer{xx}, nil).Once()
		d.email.creates(entity.EmailKindSignInLinks, "email-1")
		d.signInLinks.EXPECT().SendSignInLinks(mock.Anything, "email-1", email, sentTo).Return("msg-1", nil).Once()
		flow := newReplayFlow()
		flow.stopAt = "send email"

		_, err := d.uc.RunSendSignInLinks(ctx, flow, in)
		require.ErrorIs(t, err, errStopped)
		flow.stopAt = ""
		flow.resumed = true
		d.email.finder.EXPECT().Find(mock.Anything, "email-1").Return("", false, nil).Once()
		_, err = d.uc.RunSendSignInLinks(ctx, flow, in)

		require.NoError(t, err)
	})

	// @spec components/usecase/organizer/send-sign-in-links "Mail service down, then back"
	t.Run("sends once when the mail service is down and then back", func(t *testing.T) {
		t.Parallel()
		d := newOrganizerTestDeps(t)
		d.orgRepo.EXPECT().ListByOwnerEmail(mock.Anything, email).Return([]*entity.Organizer{xx}, nil).Once()
		d.email.creates(entity.EmailKindSignInLinks, "email-1")
		d.email.finder.EXPECT().Find(mock.Anything, "email-1").Return("", false, nil).Twice()
		d.signInLinks.EXPECT().SendSignInLinks(mock.Anything, "email-1", email, sentTo).
			Return("", apperr.New(codes.Unavailable, "down")).Once()
		d.signInLinks.EXPECT().SendSignInLinks(mock.Anything, "email-1", email, sentTo).Return("msg-1", nil).Once()
		flow := &retryingFlow{}

		_, err := d.uc.RunSendSignInLinks(ctx, flow, in)

		require.NoError(t, err)
		assert.Equal(t, 2, flow.tries)
	})
}

func TestOrganizerUseCase_Create_validation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                          string
		orgName, shortName, ownerMail string
	}{
		{name: "a malformed short name", orgName: "XX Records", shortName: "XX Records", ownerMail: "band@example.com"},
		{name: "a reserved short name", orgName: "XX Records", shortName: "admin", ownerMail: "band@example.com"},
		{name: "a malformed owner email", orgName: "XX Records", shortName: "xx-records", ownerMail: "band@"},
		{name: "an empty name", orgName: "", shortName: "xx-records", ownerMail: "band@example.com"},
	}
	for _, tt := range tests {
		t.Run("refuses "+tt.name+" with InvalidArgument and stores nothing", func(t *testing.T) {
			t.Parallel()
			// The strict mocks fail the test if anything is stored or provisioned.
			d := newOrganizerTestDeps(t)

			got, err := d.uc.Create(context.Background(), tt.orgName, tt.shortName, tt.ownerMail)

			assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
			assert.Nil(t, got)
		})
	}
}
