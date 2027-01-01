package mail_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/mail"
	"github.com/liverty-music/backend/internal/infrastructure/messaging"
	"github.com/liverty-music/backend/internal/testutil"
	"github.com/liverty-music/backend/internal/usecase"
	ucmocks "github.com/liverty-music/backend/internal/usecase/mocks"
	"github.com/liverty-music/backend/pkg/config"
)

// onceFlow runs a workflow's steps at once, in the test's goroutine, as a
// first run with no recorded step does.
type onceFlow struct{ usecase.Flow }

func (onceFlow) Step(ctx context.Context, _ string, fn func(context.Context) ([]byte, error), _ ...usecase.StepOption) ([]byte, error) {
	return fn(ctx)
}

func (f onceFlow) Transaction(ctx context.Context, name string, fn func(context.Context) ([]byte, error), opts ...usecase.StepOption) ([]byte, error) {
	return f.Step(ctx, name, fn, opts...)
}

func (onceFlow) Resumed() bool { return false }

// openStoryDB connects to a database of the test's own.
func openStoryDB(t *testing.T, logger *logging.Logger) *rdb.Database {
	t.Helper()
	clone := testutil.NewDatabase(t)
	db, err := rdb.New(context.Background(), config.DatabaseConfig{
		Host: "localhost", Port: clone.Port, Name: clone.Name, User: "test-user", SSLMode: "disable",
		Schema: "app", MaxOpenConns: 4, MaxIdleConns: 2,
		ConnMaxLifetime: 1800, MaxConnIdleTime: 600, HealthCheckPeriod: 60,
	}, true, logger)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	return db
}

// Somebody at the fan's unlocked and signed-in phone changes the account's
// email: the old address gets one email when the change is requested and one
// when it is done, each naming the support address.
func TestEmailChange_NotTheFan(t *testing.T) {
	t.Parallel()
	// @spec stories/change-email-address "Not the fan"
	ctx := context.Background()
	logger, err := logging.New()
	require.NoError(t, err)
	japanTime, err := time.LoadLocation("Asia/Tokyo")
	require.NoError(t, err)
	key := entity.EmailVerificationCodeKey("0123456789abcdef0123456789abcdef")

	db := openStoryDB(t, logger)
	announcer := messaging.NewAnnouncer(pb.NewAnnouncementEncoder())
	users := rdb.NewUserRepository(db, announcer)
	verifications := rdb.NewEmailVerificationRepository(db, announcer)
	transactor := rdb.NewTransactor(db)

	stub := &stubPostmark{status: http.StatusOK}
	stub.serve(t)
	notices := mail.NewPostmarkEmailChangeNoticeSenderForTest("https://liverty-music.app", japanTime, stub.url, "server-token", logger)
	emails := usecase.NewEmailUseCase(rdb.NewEmailRepository(db), mail.NewPostmarkEmailFinderForTest(stub.url, "server-token", logger))

	// The notices the usecases ask for, in the order they ask.
	var asked []usecase.EmailChangeNotice
	workflows := ucmocks.NewMockWorkflows(t)
	workflows.EXPECT().Start(mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, name, _ string, input any, _ ...usecase.StartOption) error {
			if name == usecase.WorkflowNotifyEmailChange {
				asked = append(asked, input.(usecase.EmailChangeNotice))
			}
			return nil
		})

	verificationUC := usecase.NewEmailVerificationUseCase(users, verifications, key,
		entitymocks.NewMockEmailVerificationMailer(t), nil, workflows, transactor, time.Now, usecase.EmailVerificationLimits{PerUser: 3, PerUserDay: 10, PerAddress: 3}, logger)
	userUC := usecase.NewUserUseCase(users, nil, usecase.DeletionBlockerReads{}, workflows, nil,
		usecase.PasskeyMailers{Email: emails}, usecase.FollowPlanEnding{},
		usecase.EmailChangePorts{Notices: notices}, transactor, time.Now, logger)
	sendNotice := func(n usecase.EmailChangeNotice) {
		t.Helper()
		_, err := userUC.RunNotifyEmailChange(ctx, onceFlow{}, n)
		require.NoError(t, err)
	}

	tag := uuid.NewString()
	oldEmail, newEmail := "fan-"+tag+"@example.com", "intruder-"+tag+"@example.com"
	fan, err := users.Create(ctx, &entity.NewUser{
		ProviderUserID: "ext-" + tag, Email: oldEmail, EmailVerified: true, PreferredLanguage: "ja",
	})
	require.NoError(t, err)

	// The request, and a second code for the same address.
	_, err = verificationUC.Create(ctx, fan.ID, &newEmail)
	require.NoError(t, err)
	sent, err := verificationUC.Create(ctx, fan.ID, nil)
	require.NoError(t, err)
	require.Len(t, asked, 1, "one notice of the request, however many codes are asked for")
	sendNotice(asked[0])

	// The confirmation announces the change, and its receiver asks for the
	// second notice.
	_, err = verificationUC.Confirm(ctx, fan.ID, sent.Code(key))
	require.NoError(t, err)
	rows, err := db.Pool.Query(ctx, `
		SELECT inputs::jsonb->'positionalArgs'->0 FROM dbos.workflow_input
		WHERE workflow_uuid LIKE 'deliver-announcement:%' AND inputs::jsonb->'positionalArgs'->0->>'subject' = $1`,
		entity.SubjectUserEmailChanged)
	require.NoError(t, err)
	changed, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[entity.Announcement])
	require.NoError(t, err)
	require.NoError(t, event.NewEmailChangeConsumer(userUC, logger).HandleNotify(ctx, changed))
	require.Len(t, asked, 2)
	sendNotice(asked[1])

	require.Len(t, stub.sent, 2)
	assert.Equal(t, "【Liverty Music】メールアドレスの変更がリクエストされました", stub.sent[0]["Subject"])
	assert.Equal(t, "【Liverty Music】アカウントのメールアドレスが変更されました", stub.sent[1]["Subject"])
	for _, m := range stub.sent {
		assert.Equal(t, oldEmail, m["To"], "the fan reads it at the old address")
		assert.Contains(t, m["TextBody"], "サポートにご連絡ください: support@liverty-music.app")
	}
}
