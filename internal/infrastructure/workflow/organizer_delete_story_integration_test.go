package workflow_test

import (
	"context"
	"testing"
	"time"

	organizerv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/admin/organizer/v1"
	concertv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/concert/v1"
	organizerseriesv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/organizer/series/v1"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/jackc/pgx/v5"
	"github.com/liverty-music/backend/internal/adapter/pb"
	handler "github.com/liverty-music/backend/internal/adapter/rpc"
	"github.com/liverty-music/backend/internal/entity"
	entitymocks "github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/infrastructure/messaging"
	"github.com/liverty-music/backend/internal/infrastructure/workflow"
	"github.com/liverty-music/backend/internal/testutil/patientworkflows"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/authctx"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// Story test for stories/retire-an-organizer: the admin and the Organizer
// member act through the RPC handlers, a fan reads ConcertService, and the
// removal runs in a worker on the same database. Only the identity provider is
// a mock.
//
// @spec stories/retire-an-organizer "Discovered concert outlives the Organizer that prepared it"
func TestRetireAnOrganizerStory_DiscoveredConcertOutlivesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := setupSystemDB(t)
	parsed, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	logger, _ := newLogger(t)
	db, err := rdb.New(ctx, config.DatabaseConfig{
		Host: parsed.Host, Port: int(parsed.Port), Name: parsed.Database, User: parsed.User,
		SSLMode: "disable", Schema: "app", MaxOpenConns: 4, MaxIdleConns: 1,
		ConnMaxLifetime: 1800, MaxConnIdleTime: 600, HealthCheckPeriod: 60,
	}, true, logger)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	announcer := messaging.NewAnnouncer(pb.NewAnnouncementEncoder())

	// An Organizer that manages an Artist, and a discovered Concert of that
	// Artist.
	orgID, artistID, venueID := entity.NewID(), entity.NewID(), entity.NewID()
	seriesID, concertID := entity.NewID(), entity.NewID()
	date := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 40)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := db.Pool.Exec(ctx, sql, args...)
		require.NoError(t, err, sql)
	}
	exec(`INSERT INTO organizers (id, name, short_name, owner_email, status, provider_organizer_id)
		VALUES ($1, 'Story Organizer', 'story', 'owner@example.com', 2, 'zitadel-org')`, orgID)
	exec(`INSERT INTO artists (id, name, mbid, listening_mbid) VALUES ($1, 'Story Artist', $2, $2)`, artistID, entity.NewID())
	exec(`INSERT INTO organizer_artists (organizer_id, artist_id) VALUES ($1, $2)`, orgID, artistID)
	exec(`INSERT INTO venues (id, name, admin_area, time_zone, google_place_id) VALUES ($1, 'Hall A', 'JP-13', 'Asia/Tokyo', 'ChIJ-story')`, venueID)
	exec(`INSERT INTO series (id, title, type) VALUES ($1, 'Found Live', 'SINGLE')`, seriesID)
	exec(`INSERT INTO events (id, series_id, venue_id, local_event_date, listed_venue_name) VALUES ($1, $2, $3, $4, 'Hall A')`,
		concertID, seriesID, venueID, date)
	exec(`INSERT INTO concerts (event_id) VALUES ($1)`, concertID)
	exec(`INSERT INTO concert_artists (event_id, artist_id) VALUES ($1, $2)`, concertID, artistID)

	organizerRepo := rdb.NewOrganizerRepository(db, announcer)
	seriesRepo := rdb.NewSeriesRepository(db, announcer)
	venueRepo := rdb.NewVenueRepository(db)
	images := rdb.NewSeriesImageRepository(db, announcer)
	organizations := entitymocks.NewMockOrganizationRepository(t)
	organizations.EXPECT().Delete(mock.Anything, "zitadel-org").Return(nil).Once()

	organizerUseCase := func(workflows usecase.Workflows) usecase.OrganizerUseCase {
		return usecase.NewOrganizerUseCase(organizerRepo, nil, workflows, nil, rdb.NewArtistRepository(db, announcer), organizations,
			images, nil, usecase.StorageBuckets{}, nil, rdb.NewTransactor(db), time.Now, logger)
	}
	worker := organizerUseCase(nil)
	startWorker(t, dsn, func(rt *workflow.Runtime) {
		workflow.Register(rt, usecase.WorkflowDeleteOrganizer, worker.RunDelete)
	})
	organizers := organizerUseCase(patientworkflows.New(newClient(t, dsn)))

	// The Organizer prepares the discovered Concert and does not publish it.
	series := usecase.NewSeriesUseCase(seriesRepo, images, venueRepo, nil, organizerRepo,
		rdb.NewTicketSaleRepository(db, announcer), nil, usecase.StorageBuckets{}, rdb.NewTransactor(db), logger, time.Now)
	created, err := handler.NewOrganizerSeriesHandler(series, organizers, nil, logger).Create(
		authctx.WithCallerOrgID(ctx, "zitadel-org"), &organizerseriesv1.CreateRequest{Draft: &organizerseriesv1.SeriesDraft{
			Title:      &entityv1.Title{Value: "Organizer's Title"},
			Type:       entityv1.SeriesType_SERIES_TYPE_SINGLE,
			Visibility: entityv1.Visibility_VISIBILITY_PUBLIC,
			ArtistIds:  []*entityv1.ArtistId{{Value: artistID}},
			Events: []*organizerseriesv1.EventDraft{{
				VenueName:         &entityv1.VenueName{Value: "Hall A"},
				PlaceId:           &entityv1.PlaceId{Value: "ChIJ-story"},
				LocalDate:         &entityv1.LocalDate{Value: pb.TimeToDate(date)},
				DiscoveredEventId: &entityv1.EventId{Value: concertID},
			}},
		}})
	require.NoError(t, err)
	require.Len(t, created.GetConcerts(), 1)

	admin := handler.NewAdminOrganizerHandler(organizers, logger)
	id := &entityv1.OrganizerId{Value: orgID}
	exec(`UPDATE organizers SET status = $2 WHERE id = $1`, orgID, int16(entity.OrganizerStatusDeactivated))

	_, err = admin.Delete(ctx, &organizerv1.DeleteRequest{OrganizerId: id})
	require.NoError(t, err)

	_, err = admin.Get(ctx, &organizerv1.GetRequest{OrganizerId: id})
	assert.ErrorIs(t, err, apperr.ErrNotFound, "the Organizer is gone")
	concerts := usecase.NewConcertUseCase(rdb.NewArtistRepository(db, announcer), rdb.NewConcertRepository(db, announcer), venueRepo,
		seriesRepo, organizerRepo, nil, nil, nil, nil, nil, nil, nil, nil, usecase.SearchFreshness{}, 30*time.Second, 70, time.Now, logger)
	got, err := handler.NewConcertHandler(concerts, nil, nil, nil, logger).ListByArtist(ctx,
		&concertv1.ListByArtistRequest{ArtistId: &entityv1.ArtistId{Value: artistID}})
	require.NoError(t, err)
	require.Len(t, got.GetConcerts(), 1, "fans still see the Concert")
	assert.Equal(t, concertID, got.GetConcerts()[0].GetEvent().GetId().GetValue())
	assert.Equal(t, "Found Live", got.GetSeries()[0].GetTitle().GetValue())
}

// The identity provider fails once: the run tries its step again, so the admin
// calls Delete once.
//
// @spec stories/retire-an-organizer "Deleted Organizer is gone"
// @spec components/usecase/organizer/delete "Identity provider down for a while"
func TestRetireAnOrganizerStory_DeletedOrganizerIsGone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := setupSystemDB(t)
	parsed, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	logger, _ := newLogger(t)
	db, err := rdb.New(ctx, config.DatabaseConfig{
		Host: parsed.Host, Port: int(parsed.Port), Name: parsed.Database, User: parsed.User,
		SSLMode: "disable", Schema: "app", MaxOpenConns: 4, MaxIdleConns: 1,
		ConnMaxLifetime: 1800, MaxConnIdleTime: 600, HealthCheckPeriod: 60,
	}, true, logger)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	announcer := messaging.NewAnnouncer(pb.NewAnnouncementEncoder())

	orgID := entity.NewID()
	_, err = db.Pool.Exec(ctx, `INSERT INTO organizers (id, name, short_name, owner_email, status, provider_organizer_id)
		VALUES ($1, 'Test Organizer', 'test', 'owner@example.com', $2, 'zitadel-org')`, orgID, int16(entity.OrganizerStatusDeactivated))
	require.NoError(t, err)

	organizations := entitymocks.NewMockOrganizationRepository(t)
	organizations.EXPECT().Delete(mock.Anything, "zitadel-org").
		Return(apperr.New(codes.Unavailable, "identity provider is down")).Once()
	organizations.EXPECT().Delete(mock.Anything, "zitadel-org").Return(nil).Once()

	organizerUseCase := func(workflows usecase.Workflows) usecase.OrganizerUseCase {
		return usecase.NewOrganizerUseCase(rdb.NewOrganizerRepository(db, announcer), nil, workflows, nil, nil, organizations,
			rdb.NewSeriesImageRepository(db, announcer), nil, usecase.StorageBuckets{}, nil, rdb.NewTransactor(db), time.Now, logger)
	}
	startWorker(t, dsn, func(rt *workflow.Runtime) {
		workflow.ShortenStepRetries(rt, 20*time.Millisecond, 50*time.Millisecond)
		workflow.Register(rt, usecase.WorkflowDeleteOrganizer, organizerUseCase(nil).RunDelete)
	})
	admin := handler.NewAdminOrganizerHandler(organizerUseCase(patientworkflows.New(newClient(t, dsn))), logger)

	_, err = admin.Delete(ctx, &organizerv1.DeleteRequest{OrganizerId: &entityv1.OrganizerId{Value: orgID}})
	require.NoError(t, err)

	listed, err := admin.List(ctx, &organizerv1.ListRequest{})
	require.NoError(t, err)
	assert.Empty(t, listed.GetOrganizers())
	_, err = admin.Get(ctx, &organizerv1.GetRequest{OrganizerId: &entityv1.OrganizerId{Value: orgID}})
	assert.ErrorIs(t, err, apperr.ErrNotFound)
}
