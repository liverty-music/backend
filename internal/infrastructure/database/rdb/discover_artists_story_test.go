package rdb_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"uuid"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/database/rdb"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/cache"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// Story tests for stories/discover-artists. They run the real ArtistUseCase
// (with RunVerifyMBID and Refresh), CatalogArtistUseCase, FollowUseCase and
// ArtistImageSyncUseCase over
// the real repositories and local Postgres, hand each recorded ARTIST.created
// announcement to its receivers, and run the daily
// image run as cmd/job/artist-image-sync does. The artist catalog, the image
// catalog, MusicBrainz and the official site lookup are faked.

// Daily image run settings, as in cmd/job/artist-image-sync.
const (
	imageRunAge   = 7 * 24 * time.Hour
	imageRunLimit = 500
)

// storyImageCatalog returns one thumbnail for every artist and counts the
// lookups per MBID.
type storyImageCatalog struct {
	lookups map[string]int
}

func (c *storyImageCatalog) ResolveImages(_ context.Context, mbid string) (*entity.Fanart, error) {
	c.lookups[mbid]++
	return &entity.Fanart{ArtistThumb: []entity.FanartImage{
		{ID: mbid, URL: "https://images.example/" + mbid + ".jpg", Likes: 1, Lang: "en"},
	}}, nil
}

// storyArtistCatalog returns the artists a name search or a similar-artist
// lookup lists.
type storyArtistCatalog struct {
	results []*entity.Artist
	// registered is where a similar-artist lookup finds the registered ones.
	registered entity.ArtistRepository
}

func (c *storyArtistCatalog) Search(context.Context, string) ([]*entity.Artist, error) {
	return c.results, nil
}

// ListSimilar returns the results as Artist.ListSimilar does: a registered one
// as registered, any other without an ID.
func (c *storyArtistCatalog) ListSimilar(ctx context.Context, _ *entity.Artist, _ int32) ([]*entity.Artist, error) {
	similar := make([]*entity.Artist, 0, len(c.results))
	for _, result := range c.results {
		registered, err := c.registered.ListByMBIDs(ctx, []string{result.MBID})
		if err != nil {
			return nil, err
		}
		if len(registered) > 0 {
			similar = append(similar, registered[0])
			continue
		}
		unregistered := *result
		unregistered.ID = ""
		similar = append(similar, &unregistered)
	}
	return similar, nil
}

// storyMusicBrainz knows every artist under the name it was registered with,
// marks the activity of the MBIDs in ended as ended, answers an MBID in merged
// with the artist it was merged into, fails for the MBIDs in unavailable, counts
// the reads of each MBID in reads, and lists as namesakes of a name every MBID
// it knows under that name.
type storyMusicBrainz struct {
	names       map[string]string
	ended       map[string]bool
	merged      map[string]string
	unavailable map[string]bool
	reads       map[string]int
}

func newStoryMusicBrainz() *storyMusicBrainz {
	return &storyMusicBrainz{
		names: map[string]string{}, ended: map[string]bool{}, merged: map[string]string{},
		unavailable: map[string]bool{}, reads: map[string]int{},
	}
}

func (m *storyMusicBrainz) GetArtist(_ context.Context, mbid string) (*entity.Artist, error) {
	m.reads[mbid]++
	if m.unavailable[mbid] {
		return nil, apperr.ErrUnavailable
	}
	if into, ok := m.merged[mbid]; ok {
		mbid = into
	}
	return &entity.Artist{Name: m.names[mbid], MBID: mbid, ActivityEnded: m.ended[mbid]}, nil
}

func (m *storyMusicBrainz) ListNamesakes(_ context.Context, name string) ([]*entity.CatalogArtist, error) {
	var namesakes []*entity.CatalogArtist
	for mbid, n := range m.names {
		if strings.EqualFold(n, name) {
			namesakes = append(namesakes, &entity.CatalogArtist{MBID: mbid, Name: n, ActivityEnded: m.ended[mbid]})
		}
	}
	return namesakes, nil
}

// storyKnowledgeBase has an entry for each MBID in known, with no Japanese
// text: those namesakes are well known.
type storyKnowledgeBase struct {
	known map[string]bool
}

func (k *storyKnowledgeBase) DescribeNamesakes(_ context.Context, mbids []string) ([]*entity.NamesakeDescription, error) {
	var described []*entity.NamesakeDescription
	for _, mbid := range mbids {
		if k.known[mbid] {
			described = append(described, &entity.NamesakeDescription{MBID: mbid, Description: new("well known")})
		}
	}
	return described, nil
}

// storyNoOfficialSite finds no official site for any artist.
type storyNoOfficialSite struct{}

func (storyNoOfficialSite) ListOfficialSiteRelations(context.Context, string) (*entity.OfficialSiteRelations, error) {
	return &entity.OfficialSiteRelations{}, nil
}

type storyFollowMetrics struct{}

func (storyFollowMetrics) RecordFollow(context.Context, string) {}

type discoverStory struct {
	// db is the database of the test.
	db         *rdb.Database
	t          *testing.T
	ctx        context.Context
	artistRepo *rdb.ArtistRepository
	artists    usecase.ArtistUseCase
	catalogs   usecase.CatalogArtistUseCase
	follows    usecase.FollowUseCase
	imageSync  usecase.ArtistImageSyncUseCase
	logger     *logging.Logger
	// logs holds what the use cases logged, as JSON lines.
	logs    *bytes.Buffer
	found   *storyArtistCatalog
	catalog *storyImageCatalog
	mb      *storyMusicBrainz
	kb      *storyKnowledgeBase
}

func newDiscoverStory(t *testing.T, db *rdb.Database) *discoverStory {
	t.Helper()
	cleanTables(t, db)
	logs := &bytes.Buffer{}
	logger, err := logging.New(logging.WithFormat(logging.FormatJSON), logging.WithLevel(slog.LevelInfo), logging.WithWriter(logs))
	require.NoError(t, err)

	s := &discoverStory{
		logs:       logs,
		kb:         &storyKnowledgeBase{known: map[string]bool{}},
		db:         db,
		t:          t,
		ctx:        context.Background(),
		artistRepo: rdb.NewArtistRepository(db, testAnnouncer),
		logger:     logger,
		found:      &storyArtistCatalog{},
		catalog:    &storyImageCatalog{lookups: map[string]int{}},
		mb:         newStoryMusicBrainz(),
	}
	s.found.registered = s.artistRepo
	results := cache.NewMemoryCache(usecase.ArtistCacheTTL)
	t.Cleanup(func() { _ = results.Close() })
	s.artists = usecase.NewArtistUseCase(s.artistRepo, nil, s.found, s.found, s.mb, s.mb, s.kb, results, 30*time.Second, 1500, time.Now, logger)
	s.catalogs = usecase.NewCatalogArtistUseCase(s.artistRepo)
	s.follows = usecase.NewFollowUseCase(rdb.NewFollowRepository(db, testAnnouncer), s.artistRepo, storyNoOfficialSite{}, rdb.NewTransactor(db),
		storyFollowMetrics{}, logger)
	s.imageSync = usecase.NewArtistImageSyncUseCase(s.artistRepo, s.catalog, time.Now, logger)
	return s
}

// upcomingInJapan gives each artist an upcoming discovered concert at a venue
// in Tokyo.
func (s *discoverStory) upcomingInJapan(artistIDs ...string) {
	s.t.Helper()
	f := &visibilityFixture{db: s.db, t: s.t, ctx: s.ctx, today: todayInTokyo()}
	series, venue := f.discoveredSeries(), f.venue("JP-13", nil, nil)
	for i, id := range artistIDs {
		f.event(series, venue, i+1, "", id)
	}
}

// createdSince returns the ARTIST.created announcements of the MBID recorded
// after mark.
func (s *discoverStory) createdSince(mark string, mbid string) []*entityv1.Artist {
	s.t.Helper()
	return announcedSince(s.t, s.db, mark, entity.SubjectArtistCreated, func() *entityv1.Artist { return &entityv1.Artist{} },
		func(a *entityv1.Artist) bool { return a.GetMbid().GetValue() == mbid })
}

// handleCreated hands an ARTIST.created announcement to the MBID verification
// and image receivers, as the workflow worker does.
func (s *discoverStory) handleCreated(announced *entityv1.Artist) {
	s.t.Helper()
	payload, err := proto.Marshal(announced)
	require.NoError(s.t, err)
	require.NoError(s.t, event.NewArtistRefreshConsumer(s.artists, s.logger).Receive(s.ctx, inlineFlow{}, entity.Announcement{ID: uuid.NewV7().String(), Payload: payload}))
	require.NoError(s.t, event.NewArtistImageConsumer(s.imageSync, s.logger).Receive(s.ctx, inlineFlow{}, entity.Announcement{ID: uuid.NewV7().String(), Payload: payload}))
}

// register registers an artist through ArtistUseCase.Create, as an admin
// does; the artist is Verified.
func (s *discoverStory) register(name string) *entity.Artist {
	s.t.Helper()
	mbid := uuid.NewV4().String()
	s.mb.names[mbid] = name
	artist, err := s.artists.Create(s.ctx, entity.NewArtist(name, mbid))
	require.NoError(s.t, err)
	require.Equal(s.t, entity.MBIDStatusVerified, artist.MBIDStatus)
	return artist
}

// found returns artists of the given names and MBIDs, in order, as the catalog
// search and Artist.ListSimilar list them.
func found(namesAndMBIDs ...string) []*entity.Artist {
	artists := make([]*entity.Artist, 0, len(namesAndMBIDs)/2)
	for i := 0; i+1 < len(namesAndMBIDs); i += 2 {
		artists = append(artists, entity.NewArtist(namesAndMBIDs[i], namesAndMBIDs[i+1]))
	}
	return artists
}

// follow makes a new fan follow the artist.
func (s *discoverStory) follow(artistID string) {
	s.t.Helper()
	ext := uuid.NewV4().String()
	userID := seedUser(s.t, s.db, ext+"@example.com", ext)
	require.NoError(s.t, s.follows.Follow(s.ctx, userID, artistID))
}

// runRefreshDays runs the daily artist refresh on the given number of
// consecutive days from start, as cmd/job/artist-refresh does.
func (s *discoverStory) runRefreshDays(start time.Time, days int) {
	s.t.Helper()
	day := start
	refresher := usecase.NewArtistUseCase(s.artistRepo, nil, nil, nil, s.mb, s.mb, s.kb, nil, 30*time.Second, 1500, func() time.Time { return day }, s.logger)
	for range days {
		summary, err := refresher.RefreshDue(s.ctx)
		require.NoError(s.t, err)
		require.False(s.t, summary.CircuitBroken)
		day = day.AddDate(0, 0, 1)
	}
}

// requireActivityEnded asserts the stored activity status of the artist.
func (s *discoverStory) requireActivityEnded(artistID string, want bool) {
	s.t.Helper()
	got, err := s.artistRepo.Get(s.ctx, artistID)
	require.NoError(s.t, err)
	require.Equal(s.t, want, got.ActivityEnded)
}

// artistIDs returns the ids of the artists, in order.
func artistIDs(artists []*entity.Artist) []string {
	ids := make([]string, len(artists))
	for i, a := range artists {
		ids[i] = a.ID
	}
	return ids
}

// checkedAt sets the time of the artist's last image check, keeping its images.
func (s *discoverStory) checkedAt(artistID string, at time.Time) {
	s.t.Helper()
	artist, err := s.artistRepo.Get(s.ctx, artistID)
	require.NoError(s.t, err)
	require.NoError(s.t, s.artistRepo.UpdateFanart(s.ctx, artistID, artist.MBID, artist.Fanart, at))
}

// runDaily runs the daily image run's steps as cmd/job/artist-image-sync does.
func (s *discoverStory) runDaily() {
	s.t.Helper()
	due, err := s.artistRepo.ListStaleOrMissingFanart(s.ctx, time.Now(), imageRunAge, imageRunLimit)
	require.NoError(s.t, err)
	for _, artist := range due {
		require.NoError(s.t, s.imageSync.SyncArtistImage(s.ctx, artist.ID, artist.MBID))
	}
}

// requireCheckedSince asserts that the artist's images were recorded at or
// after since.
func (s *discoverStory) requireCheckedSince(artistID string, since time.Time) {
	s.t.Helper()
	got, err := s.artistRepo.Get(s.ctx, artistID)
	require.NoError(s.t, err)
	require.NotNil(s.t, got.FanartSyncTime)
	assert.False(s.t, got.FanartSyncTime.Before(since.Truncate(time.Microsecond)), "last check %s is before %s", got.FanartSyncTime, since)
	require.NotNil(s.t, got.Fanart)
	assert.Len(s.t, got.Fanart.ArtistThumb, 1)
}

func daysBefore(n int) time.Time {
	return time.Now().Add(-time.Duration(n) * 24 * time.Hour)
}

func TestStory_DiscoverArtists_RegisteredAndEnriched(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	t.Run("a newly found artist is registered, verified from its announcement and found again", func(t *testing.T) {
		// @spec stories/discover-artists "Newly discovered artist"
		s := newDiscoverStory(t, db)
		mbid := uuid.NewV4().String()
		s.mb.names[mbid] = "ヨルシカ"
		s.found.results = found("yorushika", mbid)
		mark := announcementMark(t, db)

		got, err := s.artists.Search(s.ctx, "yorushika")

		require.NoError(t, err)
		assert.Empty(t, got, "a new artist is Unverified, so the first search does not return it")
		announced := s.createdSince(mark, mbid)
		require.Len(t, announced, 1, "the new artist is announced as created")
		registered, err := s.artistRepo.Get(s.ctx, announced[0].GetId().GetValue())
		require.NoError(t, err)
		assert.Equal(t, entity.MBIDStatusUnverified, registered.MBIDStatus)

		s.handleCreated(announced[0])

		enriched, err := s.artistRepo.Get(s.ctx, registered.ID)
		require.NoError(t, err)
		assert.Equal(t, mbid, enriched.MBID)
		assert.Equal(t, entity.MBIDStatusVerified, enriched.MBIDStatus)
		assert.Equal(t, "ヨルシカ", enriched.Name, "the catalog's canonical name")
		assert.False(t, enriched.ActivityEnded, "the catalog records no end for the artist")
		require.NotNil(t, enriched.FanartSyncTime)
		require.NotNil(t, enriched.Fanart)
		assert.Len(t, enriched.Fanart.ArtistThumb, 1)
		again, err := s.artists.Search(s.ctx, "yorushika")
		require.NoError(t, err)
		assert.Equal(t, []string{registered.ID}, artistIDs(again), "the next search returns it")
	})

	t.Run("similar artists listing a registered artist return it and announce nothing", func(t *testing.T) {
		// @spec stories/discover-artists "Already registered artist"
		s := newDiscoverStory(t, db)
		seed := s.register("Seed Band")
		artist := s.register("Known Band")
		s.found.results = found("Known Band", artist.MBID)
		mark := announcementMark(t, db)

		got, err := s.artists.ListSimilar(s.ctx, seed.ID, 10)

		require.NoError(t, err)
		assert.Equal(t, []string{artist.ID}, artistIDs(got))
		assert.Empty(t, s.createdSince(mark, artist.MBID))
	})

	t.Run("an artist first found among similar artists is returned once verified", func(t *testing.T) {
		// @spec stories/discover-artists "Artist first found among similar artists"
		s := newDiscoverStory(t, db)
		seed := s.register("Seed Band")
		mbid := uuid.NewV4().String()
		s.mb.names[mbid] = "Similar Band"
		s.found.results = found("Similar Band", mbid)
		mark := announcementMark(t, db)

		first, err := s.artists.ListSimilar(s.ctx, seed.ID, 10)

		require.NoError(t, err)
		assert.Empty(t, first, "a newly found similar artist is Unverified")
		announced := s.createdSince(mark, mbid)
		require.Len(t, announced, 1)
		registered, err := s.artistRepo.Get(s.ctx, announced[0].GetId().GetValue())
		require.NoError(t, err)
		assert.Equal(t, entity.MBIDStatusUnverified, registered.MBIDStatus)

		s.handleCreated(announced[0])

		second, err := s.artists.ListSimilar(s.ctx, seed.ID, 10)
		require.NoError(t, err)
		assert.Equal(t, []string{registered.ID}, artistIDs(second))
	})

	t.Run("the top artists register nothing", func(t *testing.T) {
		s := newDiscoverStory(t, db)
		artist := s.register("Touring Band")
		s.upcomingInJapan(artist.ID)
		mark := announcementMark(t, db)

		got, err := s.artists.ListTop(s.ctx, "Japan", "", 10)

		require.NoError(t, err)
		assert.Equal(t, []string{artist.ID}, artistIDs(got))
		assert.Empty(t, s.createdSince(mark, artist.MBID))
	})
}

func TestStory_DiscoverArtists_ImagesKeptCurrent(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	t.Run("a followed artist's stale images are checked again", func(t *testing.T) {
		// @spec stories/discover-artists "Stale images"
		s := newDiscoverStory(t, db)
		artist := s.register("Stale Band")
		s.follow(artist.ID)
		s.runDaily()
		s.checkedAt(artist.ID, daysBefore(8))
		before := s.catalog.lookups[artist.MBID]

		start := time.Now()
		s.runDaily()

		assert.Equal(t, before+1, s.catalog.lookups[artist.MBID])
		s.requireCheckedSince(artist.ID, start)
	})

	t.Run("an artist nobody follows keeps the images of its last check", func(t *testing.T) {
		// @spec stories/discover-artists "Artist nobody follows"
		s := newDiscoverStory(t, db)
		artist := s.register("Searched Band")
		s.runDaily()
		require.Equal(t, 1, s.catalog.lookups[artist.MBID], "the first check happens whoever registered the artist")
		lastCheck := daysBefore(8)
		s.checkedAt(artist.ID, lastCheck)

		s.runDaily()

		assert.Equal(t, 1, s.catalog.lookups[artist.MBID])
		got, err := s.artistRepo.Get(s.ctx, artist.ID)
		require.NoError(t, err)
		require.NotNil(t, got.FanartSyncTime)
		assert.True(t, got.FanartSyncTime.Equal(lastCheck.Truncate(time.Microsecond)))
		require.NotNil(t, got.Fanart)
		assert.Len(t, got.Fanart.ArtistThumb, 1)
	})

	t.Run("an artist followed later is checked again by the next run", func(t *testing.T) {
		// @spec stories/discover-artists "Artist followed later"
		s := newDiscoverStory(t, db)
		artist := s.register("Later Band")
		s.runDaily()
		s.checkedAt(artist.ID, daysBefore(30))
		s.runDaily()
		require.Equal(t, 1, s.catalog.lookups[artist.MBID], "not checked again while nobody follows it")

		s.follow(artist.ID)
		start := time.Now()
		s.runDaily()

		assert.Equal(t, 2, s.catalog.lookups[artist.MBID])
		s.requireCheckedSince(artist.ID, start)
	})

	t.Run("an artist registered directly is first checked by the next run", func(t *testing.T) {
		// @spec stories/discover-artists "Artist registered directly"
		s := newDiscoverStory(t, db)
		artist := s.register("Direct Band")
		got, err := s.artistRepo.Get(s.ctx, artist.ID)
		require.NoError(t, err)
		require.Nil(t, got.FanartSyncTime, "registration makes no image check")

		start := time.Now()
		s.runDaily()

		assert.Equal(t, 1, s.catalog.lookups[artist.MBID])
		s.requireCheckedSince(artist.ID, start)
	})
}

func TestStory_DiscoverArtists_EndedArtistsNotSuggested(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	// dissolve marks the artist as dissolved in the catalog and refreshes it,
	// as the daily run does.
	dissolve := func(s *discoverStory, artist *entity.Artist) {
		s.t.Helper()
		s.mb.ended[artist.MBID] = true
		require.NoError(s.t, s.artists.Refresh(s.ctx, artist.ID, artist.MBID, artist.Name))
		s.requireActivityEnded(artist.ID, true)
	}

	t.Run("the top artists leave out a dissolved group with upcoming concerts", func(t *testing.T) {
		// @spec stories/discover-artists "Dissolved group with upcoming concerts"
		s := newDiscoverStory(t, db)
		active := s.register("Active Band")
		dissolved := s.register("SMAP")
		dissolve(s, dissolved)
		s.upcomingInJapan(dissolved.ID, active.ID)

		got, err := s.artists.ListTop(s.ctx, "Japan", "", 50)

		require.NoError(t, err)
		assert.Equal(t, []string{active.ID}, artistIDs(got))
	})

	t.Run("a name search leaves out a dissolved group", func(t *testing.T) {
		// @spec stories/discover-artists "Name search for a dissolved group"
		s := newDiscoverStory(t, db)
		dissolved := s.register("SMAP")
		dissolve(s, dissolved)
		s.found.results = found("SMAP", dissolved.MBID)

		got, err := s.artists.Search(s.ctx, "SMAP")

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("a group nobody follows is left out within 30 days of dissolving", func(t *testing.T) {
		// @spec stories/discover-artists "Group dissolves after it was registered"
		s := newDiscoverStory(t, db)
		seed := s.register("Seed Band")
		active := s.register("Active Band")
		group := s.register("BiSH")
		s.mb.ended[group.MBID] = true
		s.requireActivityEnded(group.ID, false)

		s.runRefreshDays(time.Now(), 30)

		s.requireActivityEnded(group.ID, true)
		s.found.results = found("BiSH", group.MBID, "Active Band", active.MBID)
		s.upcomingInJapan(group.ID, active.ID)
		top, err := s.artists.ListTop(s.ctx, "Japan", "", 50)
		require.NoError(t, err)
		assert.Equal(t, []string{active.ID}, artistIDs(top))
		similar, err := s.artists.ListSimilar(s.ctx, seed.ID, 0)
		require.NoError(t, err)
		assert.Equal(t, []string{active.ID}, artistIDs(similar))
		searched, err := s.artists.Search(s.ctx, "BiSH")
		require.NoError(t, err)
		assert.Equal(t, []string{active.ID}, artistIDs(searched))
	})

	t.Run("an ended artist found for the first time is not returned, before or after its verification", func(t *testing.T) {
		// @spec stories/discover-artists "Ended artist found for the first time"
		s := newDiscoverStory(t, db)
		mbid := uuid.NewV4().String()
		s.mb.names[mbid] = "The Beatles"
		s.mb.ended[mbid] = true
		s.found.results = found("The Beatles", mbid)
		mark := announcementMark(t, db)

		got, err := s.artists.Search(s.ctx, "The Beatles")

		require.NoError(t, err)
		assert.Empty(t, got, "the call that registers the artist does not return it")
		announced := s.createdSince(mark, mbid)
		require.Len(t, announced, 1)
		s.handleCreated(announced[0])
		registered, err := s.artistRepo.Get(s.ctx, announced[0].GetId().GetValue())
		require.NoError(t, err)
		assert.Equal(t, entity.MBIDStatusVerified, registered.MBIDStatus)
		assert.True(t, registered.ActivityEnded)
		again, err := s.artists.Search(s.ctx, "The Beatles")
		require.NoError(t, err)
		assert.Empty(t, again, "an ended artist is not offered")
	})
}

func TestStory_DiscoverArtists_AmbiguousMBID(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	// ambiguousSearch makes a search for "Penthouse" find a new result whose
	// name two well-known catalog artists share, and runs it: the first
	// search does not return it, its announcement is handled, and the next
	// search returns it Ambiguous. It returns the artist and the other
	// namesake's MBID.
	ambiguousSearch := func(s *discoverStory) (*entity.Artist, string) {
		s.t.Helper()
		listening, other := uuid.NewV4().String(), uuid.NewV4().String()
		s.mb.names[listening] = "Penthouse"
		s.mb.names[other] = "Penthouse"
		s.kb.known[listening] = true
		s.kb.known[other] = true
		s.found.results = found("Penthouse", listening)
		mark := announcementMark(s.t, db)

		got, err := s.artists.Search(s.ctx, "Penthouse")

		require.NoError(s.t, err)
		assert.Empty(s.t, got, "the search does not return a new artist")
		announced := s.createdSince(mark, listening)
		require.Len(s.t, announced, 1)
		s.handleCreated(announced[0])
		again, err := s.artists.Search(s.ctx, "Penthouse")
		require.NoError(s.t, err)
		require.Len(s.t, again, 1, "the next search returns it")
		require.Equal(s.t, entity.MBIDStatusAmbiguous, again[0].MBIDStatus)
		return again[0], other
	}

	t.Run("an ambiguous artist is offered and the fan follows the namesake they choose", func(t *testing.T) {
		// @spec stories/discover-artists "Artist whose MBID is ambiguous"
		s := newDiscoverStory(t, db)

		artist, other := ambiguousSearch(s)

		assert.NotContains(t, s.logs.String(), `"level":"ERROR"`, "no error is logged")
		namesakes, err := s.catalogs.ListByArtist(s.ctx, artist.ID)
		require.NoError(t, err)
		mbids := make([]string, len(namesakes))
		for i, n := range namesakes {
			mbids[i] = n.MBID
		}
		assert.Equal(t, []string{artist.MBID, other}, mbids, "both namesakes, its own first")

		chosen, err := s.artists.ChooseNamesake(s.ctx, artist.ID, other)
		require.NoError(t, err)
		assert.NotEqual(t, artist.ID, chosen.ID)
		assert.Equal(t, other, chosen.MBID)
		assert.Equal(t, entity.MBIDStatusVerified, chosen.MBIDStatus)
		assert.Nil(t, chosen.ListeningMBID)
		s.follow(chosen.ID)
		var followers int
		require.NoError(t, db.Pool.QueryRow(s.ctx, `SELECT count(*) FROM followed_artists WHERE artist_id = $1`, chosen.ID).Scan(&followers))
		assert.Equal(t, 1, followers, "the chosen namesake is followed")
	})

	t.Run("an admin's choice verifies the artist and the next search returns it", func(t *testing.T) {
		// @spec stories/discover-artists "Admin resolves an ambiguous artist"
		s := newDiscoverStory(t, db)
		artist, other := ambiguousSearch(s)

		corrected, err := s.artists.CorrectMBID(s.ctx, artist.ID, other)

		require.NoError(t, err)
		assert.Equal(t, entity.MBIDStatusVerified, corrected.MBIDStatus)
		assert.Equal(t, other, corrected.MBID)
		got, err := s.artists.Search(s.ctx, "Penthouse")
		require.NoError(t, err)
		assert.Equal(t, []string{artist.ID}, artistIDs(got))
	})

	// @spec components/usecase/artist/choose-namesake "Two fans choose the same namesake at once"
	t.Run("two fans choose the same namesake at once", func(t *testing.T) {
		s := newDiscoverStory(t, db)
		artist, other := ambiguousSearch(s)

		var wg sync.WaitGroup
		chosen := make([]*entity.Artist, 2)
		errs := make([]error, 2)
		for i := range chosen {
			wg.Go(func() { chosen[i], errs[i] = s.artists.ChooseNamesake(s.ctx, artist.ID, other) })
		}
		wg.Wait()

		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
		assert.Equal(t, chosen[0].ID, chosen[1].ID, "both calls return the one registered artist")
		assert.Equal(t, 1, countHolders(t, db, other))
	})
}

// mergeByDump applies a new dump of the music catalog in which the MBID from
// was merged into into, the MBID of the artist name.
func (s *discoverStory) mergeByDump(name, from, into string) {
	s.t.Helper()
	survivor := catalogArtistOf(1, name)
	survivor.MBID = into
	_, err := rdb.NewCatalogArtistRepository(s.db).Sync(s.ctx, "20261228-002205", []entity.Market{catalogMarketJP},
		[]entity.MarketedCatalogArtist{marketed(survivor)},
		[]entity.CatalogRedirect{{MergedMBID: from, MBID: into}}, noChangeLimit)
	require.NoError(s.t, err)
	s.mb.names[into] = name
	s.mb.merged[from] = into
}

func TestStory_DiscoverArtists_MergedMBID(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)

	t.Run("a followed artist stays one artist", func(t *testing.T) {
		// @spec stories/discover-artists "Followed artist merged in the catalog"
		s := newDiscoverStory(t, db)
		artist := s.register("Merged Band")
		s.follow(artist.ID)
		survivor := uuid.NewV4().String()
		s.mergeByDump("Merged Band", artist.MBID, survivor)
		mark := announcementMark(t, db)

		s.runRefreshDays(time.Now(), 1)
		s.found.results = found("Merged Band", survivor)
		got, err := s.artists.Search(s.ctx, "Merged Band")

		require.NoError(t, err)
		assert.Equal(t, []string{artist.ID}, artistIDs(got), "the artist the fan follows")
		assert.Equal(t, 1, countHolders(t, db, survivor))
		assert.Empty(t, s.createdSince(mark, survivor), "no other artist is registered")
	})

	t.Run("a similar-artist list naming the surviving MBID returns the registered artist", func(t *testing.T) {
		// @spec stories/discover-artists "Merged artist among similar artists"
		s := newDiscoverStory(t, db)
		seed := s.register("Seed Band")
		artist := s.register("Other Merged Band")
		survivor := uuid.NewV4().String()
		s.mergeByDump("Other Merged Band", artist.MBID, survivor)
		lists := rdb.NewSimilarArtistRepository(db)
		require.NoError(t, lists.ReplaceSimilar(s.ctx, "20261215-000003", 101313,
			[]entity.SimilarArtists{{MBID: seed.MBID, SimilarMBIDs: []string{survivor}}}))
		results := cache.NewMemoryCache(usecase.ArtistCacheTTL)
		t.Cleanup(func() { _ = results.Close() })
		artists := usecase.NewArtistUseCase(s.artistRepo, nil, s.found, lists, s.mb, s.mb, s.kb, results, 30*time.Second, 1500, time.Now, s.logger)
		s.runRefreshDays(time.Now(), 1)
		mark := announcementMark(t, db)

		got, err := artists.ListSimilar(s.ctx, seed.ID, 10)

		require.NoError(t, err)
		assert.Equal(t, []string{artist.ID}, artistIDs(got))
		assert.Empty(t, s.createdSince(mark, survivor))
	})
}
