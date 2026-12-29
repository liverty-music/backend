package rdb_test

import (
	"context"
	"testing"
	"time"

	guuid "github.com/google/uuid"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
)

// userLockRounds is how often each race below is run.
const userLockRounds = 15

// seedFanOfProvider seeds a fan and returns the id and the identity provider's
// id of the fan.
func seedFanOfProvider(t *testing.T, db *rdb.Database) (userID, providerUserID string) {
	t.Helper()
	tag := guuid.NewString()
	return seedUser(t, db, "Fan "+tag, tag+"@example.com", "ext-"+tag), "ext-" + tag
}

func TestUserLock_NameAndPhoneNumberUpdatedAtOnce(t *testing.T) {
	t.Parallel()
	// @spec components/usecase/user/update "Name and phone number updated at once"
	db := newTestDB(t)
	ctx := context.Background()
	logger, err := logging.New()
	require.NoError(t, err)
	repo := rdb.NewUserRepository(db, testAnnouncer)
	uc := usecase.NewUserUseCase(repo, nil, usecase.DeletionBlockerReads{}, nil, nil, nil, nil,
		usecase.PasskeyMailers{}, usecase.FollowPlanEnding{}, usecase.EmailChangePorts{}, rdb.NewTransactor(db), time.Now, logger)

	for range userLockRounds {
		id, providerUserID := seedFanOfProvider(t, db)

		nameErr, phoneErr := together(func() error {
			_, err := uc.Update(ctx, providerUserID, new("佐藤 花子"), nil)
			return err
		}, func() error {
			_, err := uc.Update(ctx, providerUserID, nil, new("+819012345678"))
			return err
		})

		require.NoError(t, nameErr)
		require.NoError(t, phoneErr)
		got, err := repo.Get(ctx, id)
		require.NoError(t, err)
		require.NotNil(t, got.FullName, "the full name is kept")
		require.NotNil(t, got.PhoneNumber, "the phone number is kept")
		assert.Equal(t, "佐藤 花子", *got.FullName)
		assert.Equal(t, "+819012345678", *got.PhoneNumber)
	}
}

// createFails is an IdentityVerificationRepository whose Create fails.
type createFails struct {
	entity.IdentityVerificationRepository
}

func (createFails) Create(context.Context, *entity.IdentityVerification) (*entity.IdentityVerification, error) {
	return nil, assert.AnError
}

// activeVerifications returns how many Active IdentityVerifications the fan has.
func activeVerifications(t *testing.T, db *rdb.Database, userID string) int {
	t.Helper()
	var n int
	require.NoError(t, db.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM identity_verifications WHERE user_id = $1 AND status = 1`, userID).Scan(&n))
	return n
}

func TestUserLock_IdentityVerification(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()
	logger, err := logging.New()
	require.NoError(t, err)
	repo := rdb.NewIdentityVerificationRepository(db)
	newUseCase := func(repo entity.IdentityVerificationRepository, verifier usecase.IdentityVerifier) usecase.IdentityVerificationUseCase {
		return usecase.NewIdentityVerificationUseCase(repo, rdb.NewUserRepository(db, testAnnouncer), verifier,
			rdb.NewTransactor(db), time.Now, logger)
	}
	// verified seeds a fan with an Active verification and returns the fan, the
	// verification and a provider that verifies the same person every time.
	verified := func(t *testing.T) (string, *entity.IdentityVerification, *ucmocks.MockIdentityVerifier) {
		t.Helper()
		userID, _ := seedFanOfProvider(t, db)
		person := "person-" + guuid.NewString()
		verifier := ucmocks.NewMockIdentityVerifier(t)
		verifier.EXPECT().CompleteVerify(mock.Anything, userID, mock.Anything).
			Return(&usecase.IdentityVerifierResult{ProviderUserID: person, Method: entity.VerificationMethodJPKI}, nil).Maybe()
		first, err := newUseCase(repo, verifier).Create(ctx, userID, "session-1")
		require.NoError(t, err)
		return userID, first, verifier
	}

	t.Run("storing the new one fails", func(t *testing.T) {
		// @spec components/usecase/identity-verification/create "Storing the new one fails"
		userID, first, verifier := verified(t)

		_, err := newUseCase(createFails{repo}, verifier).Create(ctx, userID, "session-2")

		require.ErrorIs(t, err, assert.AnError)
		current, err := repo.GetByUserID(ctx, userID)
		require.NoError(t, err)
		assert.Equal(t, first.ID, current.ID)
		assert.Equal(t, entity.VerificationStatusActive, current.Status)
	})

	t.Run("two renewals at the same moment", func(t *testing.T) {
		// @spec components/usecase/identity-verification/create "Two renewals at the same moment"
		for range userLockRounds {
			userID, _, verifier := verified(t)
			uc := newUseCase(repo, verifier)
			renew := func() error {
				_, err := uc.Create(ctx, userID, "session-2")
				return err
			}

			a, b := together(renew, renew)

			require.NoError(t, a)
			require.NoError(t, b)
			assert.Equal(t, 1, activeVerifications(t, db, userID))
		}
	})

	t.Run("renewed during the check", func(t *testing.T) {
		// @spec components/usecase/identity-verification/recheck "Renewed during the check"
		userID, first, verifier := verified(t)
		uc := newUseCase(repo, verifier)
		var renewed *entity.IdentityVerification
		verifier.EXPECT().Recheck(mock.Anything, first.ProviderUserID).
			RunAndReturn(func(context.Context, string) (*usecase.IdentityVerifierRecheckResult, error) {
				var err error
				renewed, err = uc.Create(ctx, userID, "session-2")
				require.NoError(t, err)
				return &usecase.IdentityVerifierRecheckResult{CertificateState: entity.CertificateStateRevoked}, nil
			}).Once()

		got, err := uc.Recheck(ctx, userID)

		require.NoError(t, err)
		assert.Equal(t, renewed.ID, got.ID)
		assert.Equal(t, entity.VerificationStatusActive, got.Status)
		assert.Equal(t, 1, activeVerifications(t, db, userID))
	})
}
