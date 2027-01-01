package usecase_test

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/cache"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// anyCtx matches any context.Context regardless of type (e.g. context.WithoutCancel).
var anyCtx = mock.MatchedBy(func(context.Context) bool { return true })

// artistTestDeps holds all dependencies for ArtistUseCase tests.
type artistTestDeps struct {
	repo      *mocks.MockArtistRepository
	searcher  *mocks.MockArtistSearcher
	similar   *mocks.MockSimilarArtistLister
	idManager *mocks.MockArtistIdentityManager
	namesakes *mocks.MockNamesakeCatalog
	describer *mocks.MockNamesakeDescriber
	uc        usecase.ArtistUseCase
	// logs holds what the use case logged, as JSON lines.
	logs *bytes.Buffer
	// registered is how many artists the store counts as registered in the
	// last 60 minutes.
	registered int
}

func newArtistTestDeps(t *testing.T) *artistTestDeps {
	t.Helper()
	logger, logs := newCaptureLogger(t)
	d := &artistTestDeps{
		repo:      mocks.NewMockArtistRepository(t),
		searcher:  mocks.NewMockArtistSearcher(t),
		similar:   mocks.NewMockSimilarArtistLister(t),
		idManager: mocks.NewMockArtistIdentityManager(t),
		namesakes: mocks.NewMockNamesakeCatalog(t),
		describer: mocks.NewMockNamesakeDescriber(t),
		logs:      logs,
	}
	d.repo.EXPECT().CountRegisteredSince(anyCtx, mock.Anything).RunAndReturn(
		func(context.Context, time.Time) (int, error) { return d.registered, nil }).Maybe()
	// The cache uses the production TTL so the expiry scenarios exercise the
	// real value; tests that cross it run inside a synctest bubble.
	c := cache.NewMemoryCache(usecase.ArtistCacheTTL)
	t.Cleanup(func() { assert.NoError(t, c.Close()) })
	d.uc = usecase.NewArtistUseCase(d.repo, mocks.NewMockOrganizerRepository(t), d.searcher, d.similar, d.idManager,
		d.namesakes, d.describer, c, testCallTimeout, 1500, time.Now, logger)
	return d
}

// verifiedArtist returns a registered artist found under mbid whose MBID is
// Verified and whose activity has not ended: an artist offered to fans.
func verifiedArtist(id, name, mbid string) *entity.Artist {
	return &entity.Artist{ID: id, Name: name, MBID: mbid, ListeningMBID: new(mbid), MBIDStatus: entity.MBIDStatusVerified}
}

// unverifiedArtist returns a registered artist found under mbid whose MBID is
// still Unverified.
func unverifiedArtist(id, name, mbid string) *entity.Artist {
	return &entity.Artist{ID: id, Name: name, MBID: mbid, ListeningMBID: new(mbid), MBIDStatus: entity.MBIDStatusUnverified}
}

// unregisteredArtist returns a similar artist that is not registered, as
// Artist.ListSimilar returns it: the catalog's name and MBID and no id.
func unregisteredArtist(name, mbid string) *entity.Artist {
	return &entity.Artist{Name: name, MBID: mbid, ListeningMBID: new(mbid), MBIDStatus: entity.MBIDStatusUnverified}
}

// registeredArtists returns n catalog results with an MBID and the same
// artists as already registered and offered to fans, in the same order.
func registeredArtists(t *testing.T, n int) (fetched, registered []*entity.Artist, mbids []string) {
	t.Helper()
	registered = make([]*entity.Artist, 0, n)
	for i := range n {
		mbid := fmt.Sprintf("mbid-%02d", i)
		name := fmt.Sprintf("Artist %02d", i)
		fetched = append(fetched, entity.NewArtist(name, mbid))
		registered = append(registered, verifiedArtist(fmt.Sprintf("id-%02d", i), name, mbid))
		mbids = append(mbids, mbid)
	}
	return fetched, registered, mbids
}

// expectNoNamesake makes the catalog know the name only under mbid, under the
// catalog name catalogName, and the knowledge base have no entry for it, so
// the MBID is verified as it is.
func (d *artistTestDeps) expectNoNamesake(name, mbid, catalogName string) {
	d.namesakes.EXPECT().ListNamesakes(anyCtx, name).Return([]*entity.CatalogArtist{{MBID: mbid, Name: name}}, nil).Once()
	d.describer.EXPECT().DescribeNamesakes(anyCtx, []string{mbid}).Return(nil, nil).Once()
	d.idManager.EXPECT().GetArtist(anyCtx, mbid).Return(&entity.Artist{Name: catalogName, MBID: mbid}, nil).Once()
}

// withStatus matches a registration of an artist with the listening MBID, the
// MBID and the MBID status.
func withStatus(listening, mbid string, status entity.MBIDStatus) any {
	return mock.MatchedBy(func(a *entity.Artist) bool {
		return a.ListeningMBID != nil && *a.ListeningMBID == listening && a.MBID == mbid && a.MBIDStatus == status
	})
}

func TestArtistUseCase_CreateArtist(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	const mbid = "5b11f448-2d57-455b-8292-629df8357062"

	t.Run("catalog has a different name", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/artist/create "Catalog has a different name"
		d := newArtistTestDeps(t)
		artist := &entity.Artist{Name: "the band", MBID: mbid}
		// @spec components/usecase/artist/create "Catalog lists aliases"
		names := []string{"the band", "ザ・バンド"}
		d.idManager.EXPECT().GetArtist(anyCtx, mbid).Return(&entity.Artist{Name: "The Band", MBID: mbid, KnownNames: names}, nil).Once()
		d.repo.EXPECT().Create(anyCtx, mock.MatchedBy(func(a *entity.Artist) bool {
			return a.Name == "The Band" && a.MBID == mbid && a.ListeningMBID != nil && *a.ListeningMBID == mbid && a.MBIDStatus == entity.MBIDStatusVerified &&
				slices.Equal(a.KnownNames, names)
		})).RunAndReturn(func(_ context.Context, a ...*entity.Artist) ([]*entity.Artist, error) {
			return a, nil
		}).Once()

		got, err := d.uc.Create(ctx, artist)

		require.NoError(t, err)
		assert.Equal(t, "The Band", got.Name)
		assert.Equal(t, entity.MBIDStatusVerified, got.MBIDStatus)
	})

	t.Run("catalog lookup fails", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/artist/create "Catalog lookup fails"
		d := newArtistTestDeps(t)
		artist := &entity.Artist{Name: "the band", MBID: mbid, ActivityEnded: true}
		d.idManager.EXPECT().GetArtist(anyCtx, mbid).Return(nil, apperr.New(codes.Unavailable, "catalog down")).Once()
		d.repo.EXPECT().Create(anyCtx, mock.MatchedBy(func(a *entity.Artist) bool {
			// No known name is given, so Artist.Create stores the name as the only one.
			return a.Name == "the band" && a.ListeningMBID != nil && *a.ListeningMBID == mbid && a.MBIDStatus == entity.MBIDStatusVerified && !a.ActivityEnded &&
				a.KnownNames == nil
		})).RunAndReturn(func(_ context.Context, a ...*entity.Artist) ([]*entity.Artist, error) {
			return a, nil
		}).Once()

		got, err := d.uc.Create(ctx, artist)

		require.NoError(t, err)
		assert.Equal(t, "the band", got.Name)
		assert.Equal(t, entity.MBIDStatusVerified, got.MBIDStatus)
		assert.False(t, got.ActivityEnded)
	})

	t.Run("ended artist registered", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/artist/create "Ended artist registered"
		d := newArtistTestDeps(t)
		d.idManager.EXPECT().GetArtist(anyCtx, mbid).Return(&entity.Artist{Name: "SMAP", MBID: mbid, ActivityEnded: true}, nil).Once()
		d.repo.EXPECT().Create(anyCtx, mock.MatchedBy(func(a *entity.Artist) bool {
			return a.ActivityEnded && a.MBIDStatus == entity.MBIDStatusVerified
		})).RunAndReturn(func(_ context.Context, a ...*entity.Artist) ([]*entity.Artist, error) {
			return a, nil
		}).Once()

		got, err := d.uc.Create(ctx, &entity.Artist{Name: "SMAP", MBID: mbid})

		require.NoError(t, err)
		assert.True(t, got.ActivityEnded)
	})

	t.Run("test artist", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/artist/create "Test artist"
		d := newArtistTestDeps(t)
		const testMBID = "e2e00000-0000-4000-8000-000000000001"
		d.idManager.EXPECT().GetArtist(anyCtx, testMBID).Return(nil, apperr.New(codes.NotFound, "no such artist")).Once()
		d.repo.EXPECT().Create(anyCtx, mock.MatchedBy(func(a *entity.Artist) bool {
			return a.Name == "E2E Test Artist" && a.MBID == testMBID && a.ListeningMBID != nil && *a.ListeningMBID == testMBID &&
				a.MBIDStatus == entity.MBIDStatusVerified && !a.ActivityEnded
		})).RunAndReturn(func(_ context.Context, a ...*entity.Artist) ([]*entity.Artist, error) {
			return a, nil
		}).Once()

		got, err := d.uc.Create(ctx, &entity.Artist{Name: "E2E Test Artist", MBID: testMBID})

		require.NoError(t, err)
		// Registered Verified, so its announcement's RunVerifyMBID changes nothing.
		assert.Equal(t, entity.MBIDStatusVerified, got.MBIDStatus)
	})

	t.Run("MBID already registered", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/artist/create "MBID already registered"
		d := newArtistTestDeps(t)
		registered := verifiedArtist("artist-1", "The Band", mbid)
		d.idManager.EXPECT().GetArtist(anyCtx, mbid).Return(&entity.Artist{Name: "The Band", MBID: mbid}, nil).Once()
		d.repo.EXPECT().Create(anyCtx, mock.AnythingOfType("*entity.Artist")).Return([]*entity.Artist{registered}, nil).Once()

		got, err := d.uc.Create(ctx, &entity.Artist{Name: "The Band", MBID: mbid})

		require.NoError(t, err)
		assert.Same(t, registered, got, "the registered artist is returned unchanged, whatever its mbid_status")
	})

	t.Run("no announcement", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/artist/create "No announcement"
		// Artist.Create announces the registered artist; the use case has no
		// publisher to announce with.
		d := newArtistTestDeps(t)
		artist := &entity.Artist{ID: "artist-1", Name: "New Band", MBID: "11111111-1111-1111-1111-111111111111"}
		d.idManager.EXPECT().GetArtist(ctx, artist.MBID).Return(&entity.Artist{MBID: artist.MBID, Name: artist.Name}, nil).Once()
		d.repo.EXPECT().Create(ctx, artist).Return([]*entity.Artist{artist}, nil).Once()

		_, err := d.uc.Create(ctx, artist)

		assert.NoError(t, err)
	})

	t.Run("registration rejected", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/artist/create "Registration rejected"
		d := newArtistTestDeps(t)
		artist := &entity.Artist{Name: "Rejected", MBID: mbid}
		d.idManager.EXPECT().GetArtist(anyCtx, mbid).Return(&entity.Artist{Name: "Rejected", MBID: mbid}, nil).Once()
		d.repo.EXPECT().Create(anyCtx, artist).Return(nil, apperr.ErrInvalidArgument).Once()

		_, err := d.uc.Create(ctx, artist)

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})

	t.Run("nothing returned", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/artist/create "Nothing returned"
		d := newArtistTestDeps(t)
		artist := &entity.Artist{Name: "Ghost", MBID: mbid}
		d.idManager.EXPECT().GetArtist(anyCtx, mbid).Return(&entity.Artist{Name: "Ghost", MBID: mbid}, nil).Once()
		d.repo.EXPECT().Create(anyCtx, artist).Return([]*entity.Artist{}, nil).Once()

		_, err := d.uc.Create(ctx, artist)

		assert.ErrorIs(t, err, apperr.ErrInternal)
	})

	t.Run("malformed MBID", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		// No port is expected: the mocks fail the test when one is called.

		_, err := d.uc.Create(ctx, &entity.Artist{Name: "No MBID"})

		assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
	})
}

func TestOfficialSiteUseCase_Create(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("mints a fresh id and persists the site", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		var captured *entity.OfficialSite
		d.repo.EXPECT().
			CreateOfficialSite(anyCtx, mock.MatchedBy(func(site *entity.OfficialSite) bool {
				captured = site
				return site.ID != "" && site.ArtistID == "artist-1" && site.URL == "https://example.com"
			})).
			Return(nil).
			Once()

		err := usecase.NewOfficialSiteUseCase(d.repo, runsAnyLock(t)).Create(ctx, "artist-1", "https://example.com")

		assert.NoError(t, err)
		require.NotNil(t, captured)
		assert.NotEmpty(t, captured.ID)
	})

	t.Run("generates a different id on each call", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		var ids []string
		d.repo.EXPECT().
			CreateOfficialSite(anyCtx, mock.AnythingOfType("*entity.OfficialSite")).
			Run(func(_ context.Context, site *entity.OfficialSite) { ids = append(ids, site.ID) }).
			Return(nil).
			Twice()

		require.NoError(t, usecase.NewOfficialSiteUseCase(d.repo, runsAnyLock(t)).Create(ctx, "artist-1", "https://example.com"))
		require.NoError(t, usecase.NewOfficialSiteUseCase(d.repo, runsAnyLock(t)).Create(ctx, "artist-1", "https://example.com"))

		require.Len(t, ids, 2)
		assert.NotEqual(t, ids[0], ids[1])
	})

	t.Run("returns the repository error unchanged", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		d.repo.EXPECT().
			CreateOfficialSite(anyCtx, mock.AnythingOfType("*entity.OfficialSite")).
			Return(apperr.ErrAlreadyExists).
			Once()

		err := usecase.NewOfficialSiteUseCase(d.repo, runsAnyLock(t)).Create(ctx, "artist-1", "https://example.com")

		assert.ErrorIs(t, err, apperr.ErrAlreadyExists)
	})
}

func TestOfficialSiteUseCase_Update(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("artist with a site", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/official-site/update "Artist with a site"
		d := newArtistTestDeps(t)
		d.repo.EXPECT().UpdateOfficialSiteURL(anyCtx, "artist-1", "https://www.example.com", entity.OfficialSiteDecidedByAdmin).Return(nil).Once()

		err := usecase.NewOfficialSiteUseCase(d.repo, runsAnyLock(t)).Update(ctx, "artist-1", "https://www.example.com")

		assert.NoError(t, err)
	})

	t.Run("artist without a site", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/official-site/update "Artist without a site"
		d := newArtistTestDeps(t)
		d.repo.EXPECT().UpdateOfficialSiteURL(anyCtx, "artist-1", "https://www.example.com", entity.OfficialSiteDecidedByAdmin).Return(apperr.ErrNotFound).Once()

		err := usecase.NewOfficialSiteUseCase(d.repo, runsAnyLock(t)).Update(ctx, "artist-1", "https://www.example.com")

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestArtistUseCase_ListArtists(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("success", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		artists := []*entity.Artist{
			{ID: "1", Name: "Artist 1"},
			{ID: "2", Name: "Artist 2"},
		}

		d.repo.EXPECT().List(ctx).Return(artists, nil).Once()

		result, err := d.uc.List(ctx)

		assert.NoError(t, err)
		assert.Len(t, result, 2)
		assert.Equal(t, artists, result)
	})
}

func TestArtistUseCase_ListTop(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	// @spec components/usecase/artist/list-top "Fan in Japan"
	t.Run("returns the artists Artist.ListTop lists, in that order", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		_, listed, _ := registeredArtists(t, 3)
		// No Search, ListSimilar, ListByMBIDs or Create expectation: ListTop
		// reads the store only, and the mocks fail any other call.
		d.repo.EXPECT().ListTop(mock.Anything, "Japan").Return(listed, nil).Once()

		result, err := d.uc.ListTop(ctx, "Japan", "", 50)

		require.NoError(t, err)
		assert.Equal(t, listed, result)
	})

	// @spec components/usecase/artist/list-top "Tag given"
	t.Run("ignores the tag", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		_, listed, _ := registeredArtists(t, 2)
		d.repo.EXPECT().ListTop(mock.Anything, "Japan").Return(listed, nil).Once()

		withTag, err := d.uc.ListTop(ctx, "Japan", "rock", 0)
		require.NoError(t, err)
		withoutTag, err := d.uc.ListTop(ctx, "Japan", "", 0)
		require.NoError(t, err)

		assert.Equal(t, withoutTag, withTag)
	})

	// @spec components/usecase/artist/list-top "Artists not offered to fans"
	t.Run("leaves out the artists not offered to fans before the limit", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		_, listed, _ := registeredArtists(t, 4)
		listed[0].MBIDStatus = entity.MBIDStatusUnverified
		listed[1].ActivityEnded = true
		d.repo.EXPECT().ListTop(mock.Anything, "Japan").Return(listed, nil).Once()

		result, err := d.uc.ListTop(ctx, "Japan", "", 2)

		require.NoError(t, err)
		assert.Equal(t, listed[2:], result)
	})

	t.Run("returns at most the largest limit a caller may ask for", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		_, listed, _ := registeredArtists(t, int(entity.MaxTopLimit)+1)
		d.repo.EXPECT().ListTop(mock.Anything, "Japan").Return(listed, nil).Once()

		result, err := d.uc.ListTop(ctx, "Japan", "", entity.MaxTopLimit)

		require.NoError(t, err)
		assert.Equal(t, listed[:entity.MaxTopLimit], result)
	})

	// @spec components/usecase/artist/list-top "Another limit"
	t.Run("answers every limit from one read of the country", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		_, listed, _ := registeredArtists(t, 60)
		d.repo.EXPECT().ListTop(mock.Anything, "Japan").Return(listed, nil).Once()

		two, err := d.uc.ListTop(ctx, "Japan", "", 2)
		require.NoError(t, err)
		unset, err := d.uc.ListTop(ctx, "Japan", "", 0)
		require.NoError(t, err)

		assert.Equal(t, listed[:2], two)
		assert.Equal(t, listed[:50], unset)
	})

	// @spec components/usecase/artist/list-top "Countries that are not recognized"
	t.Run("reads each country it recognizes once, and every other name as none", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		_, listed, _ := registeredArtists(t, 1)
		for _, country := range []string{"Japan", "South Korea", ""} {
			d.repo.EXPECT().ListTop(mock.Anything, country).Return(listed, nil).Once()
		}

		for _, country := range []string{"Japan", "South Korea", "", "Atlantis", "japan", "Japan"} {
			_, err := d.uc.ListTop(ctx, country, "", 0)
			require.NoError(t, err)
		}
	})

	// @spec components/usecase/artist/list-top "Second call within 30 seconds"
	// @spec components/usecase/artist/list-top "New concert found"
	t.Run("reads again only once its read is 30 seconds old, so a new concert shows within that", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newArtistTestDeps(t)

			_, before, _ := registeredArtists(t, 1)
			d.repo.EXPECT().ListTop(mock.Anything, "Japan").Return(before, nil).Once()
			first, err := d.uc.ListTop(ctx, "Japan", "", 0)
			require.NoError(t, err)

			time.Sleep(29 * time.Second)
			within, err := d.uc.ListTop(ctx, "Japan", "", 0)
			require.NoError(t, err)

			time.Sleep(time.Second)
			found := verifiedArtist("id-found", "Found", "mbid-found")
			after := append(append([]*entity.Artist{}, before...), found)
			d.repo.EXPECT().ListTop(mock.Anything, "Japan").Return(after, nil).Once()
			second, err := d.uc.ListTop(ctx, "Japan", "", 0)

			require.NoError(t, err)
			assert.Equal(t, first, within)
			assert.NotContains(t, within, found)
			assert.Contains(t, second, found)
		})
	})

	// @spec components/usecase/artist/list-top "Many calls at once"
	t.Run("shares one read among calls made while it is under way", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newArtistTestDeps(t)

			_, listed, _ := registeredArtists(t, 1)
			d.repo.EXPECT().ListTop(mock.Anything, "Japan").
				RunAndReturn(func(context.Context, string) ([]*entity.Artist, error) {
					time.Sleep(time.Second)
					return listed, nil
				}).Once()

			var calls sync.WaitGroup
			for range 100 {
				calls.Go(func() {
					result, err := d.uc.ListTop(ctx, "Japan", "", 0)
					assert.NoError(t, err)
					assert.Equal(t, listed, result)
				})
			}
			calls.Wait()
		})
	})

	// @spec components/usecase/artist/list-top "The first caller's time ends"
	t.Run("lets a shared read go on when the call that started it is out of time", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newArtistTestDeps(t)

			_, listed, _ := registeredArtists(t, 1)
			d.repo.EXPECT().ListTop(mock.Anything, "Japan").
				RunAndReturn(func(ctx context.Context, _ string) ([]*entity.Artist, error) {
					time.Sleep(2 * time.Second)
					return listed, ctx.Err()
				}).Once()
			short, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()

			var other sync.WaitGroup
			other.Go(func() {
				time.Sleep(500 * time.Millisecond)
				result, err := d.uc.ListTop(ctx, "Japan", "", 0)
				assert.NoError(t, err)
				assert.Equal(t, listed, result)
			})
			result, err := d.uc.ListTop(short, "Japan", "", 0)

			assert.ErrorIs(t, err, apperr.ErrDeadlineExceeded)
			assert.Nil(t, result)
			other.Wait()
		})
	})

	t.Run("leave a cancelled call to the interceptor", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newArtistTestDeps(t)

			d.repo.EXPECT().ListTop(mock.Anything, "Japan").
				RunAndReturn(func(context.Context, string) ([]*entity.Artist, error) {
					time.Sleep(time.Second)
					return []*entity.Artist{}, nil
				}).Once()
			gone, cancel := context.WithCancel(ctx)
			cancel()

			_, err := d.uc.ListTop(gone, "Japan", "", 0)

			assert.Equal(t, context.Canceled, err)
			time.Sleep(2 * time.Second) // the read ends inside the bubble
		})
	})

	// @spec components/usecase/artist/list-top "Store unreachable"
	// @spec components/usecase/artist/list-top "Failed read"
	t.Run("passes on the store's failure and reads again on the next call", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		_, listed, _ := registeredArtists(t, 1)
		d.repo.EXPECT().ListTop(mock.Anything, "Japan").Return(nil, apperr.ErrUnavailable).Once()

		result, err := d.uc.ListTop(ctx, "Japan", "", 0)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Nil(t, result)

		d.repo.EXPECT().ListTop(mock.Anything, "Japan").Return(listed, nil).Once()
		result, err = d.uc.ListTop(ctx, "Japan", "", 0)
		require.NoError(t, err)
		assert.Equal(t, listed, result)
	})
}

func TestArtistUseCase_Search_RegisteredMatchVerifiedLater(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// @spec components/usecase/artist/search "Match registered by the earlier call and Verified since"
	t.Run("returns a match the earlier call registered once it is verified", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			d := newArtistTestDeps(t)

			created := unverifiedArtist("id-new", "New", "mbid-new")
			d.searcher.EXPECT().Search(ctx, "new").Return([]*entity.Artist{entity.NewArtist("New", "mbid-new")}, nil).Once()
			d.repo.EXPECT().ListByMBIDs(mock.Anything, []string{"mbid-new"}).Return([]*entity.Artist{}, nil).Once()
			d.repo.EXPECT().Create(mock.Anything, mock.AnythingOfType("*entity.Artist")).Return([]*entity.Artist{created}, nil).Once()

			first, err := d.uc.Search(ctx, "new")
			require.NoError(t, err)
			assert.Empty(t, first)

			time.Sleep(time.Hour)

			// The announcement verified it meanwhile; the reused result has it.
			verified := verifiedArtist("id-new", "New", "mbid-new")
			d.repo.EXPECT().ListByMBIDs(mock.Anything, []string{"mbid-new"}).Return([]*entity.Artist{verified}, nil).Once()
			second, err := d.uc.Search(ctx, "new")
			require.NoError(t, err)
			assert.Equal(t, []*entity.Artist{verified}, second)
		})
	})

}

func TestArtistUseCase_ListSimilar(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	seedArtist := verifiedArtist("seed-id", "Seed", "seed-mbid")

	// @spec components/usecase/artist/list-similar "Unknown seed artist"
	t.Run("error - seed artist not found", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		d.repo.EXPECT().Get(ctx, "missing-id").Return(nil, apperr.ErrNotFound).Once()

		result, err := d.uc.ListSimilar(ctx, "missing-id", int32(0))

		assert.ErrorIs(t, err, apperr.ErrNotFound)
		assert.Nil(t, result)
	})

	// @spec components/usecase/artist/list-similar "Known and new similar artists"
	t.Run("registers only the unregistered artist, unverified, and returns the verified one", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		known := verifiedArtist("id-known", "Known", "sim-known")
		created := unverifiedArtist("id-new", "New", "sim-new")

		d.repo.EXPECT().Get(ctx, "seed-id").Return(seedArtist, nil).Once()
		d.similar.EXPECT().ListSimilar(ctx, seedArtist, int32(50)).Return([]*entity.Artist{
			unregisteredArtist("New", "sim-new"), known,
		}, nil).Once()
		// Only the unregistered one is looked up and registered.
		d.repo.EXPECT().ListByMBIDs(mock.Anything, []string{"sim-new"}).Return([]*entity.Artist{}, nil).Once()
		d.repo.EXPECT().Create(mock.Anything, withStatus("sim-new", "sim-new", entity.MBIDStatusUnverified)).Return([]*entity.Artist{created}, nil).Once()

		result, err := d.uc.ListSimilar(ctx, "seed-id", int32(0))

		require.NoError(t, err)
		assert.Equal(t, []*entity.Artist{known}, result)
	})

	// Every case reads 50 similar artists, whatever limit was asked for.
	// @spec components/usecase/artist/list-similar "Limit given"
	t.Run("leaves out an ended artist before the limit cut", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		_, registered, _ := registeredArtists(t, 50)
		registered[2].ActivityEnded = true
		d.repo.EXPECT().Get(ctx, "seed-id").Return(seedArtist, nil).Once()
		d.similar.EXPECT().ListSimilar(ctx, seedArtist, int32(50)).Return(registered, nil).Once()

		result, err := d.uc.ListSimilar(ctx, "seed-id", int32(10))

		require.NoError(t, err)
		want := append([]*entity.Artist{registered[0], registered[1]}, registered[3:11]...)
		assert.Equal(t, want, result)
	})

	// @spec components/usecase/artist/list-similar "Limit of zero"
	t.Run("returns every offered artist for a limit of zero", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		_, registered, _ := registeredArtists(t, 50)
		for _, a := range registered[42:] {
			a.MBIDStatus = entity.MBIDStatusUnverified
		}
		d.repo.EXPECT().Get(ctx, "seed-id").Return(seedArtist, nil).Once()
		d.similar.EXPECT().ListSimilar(ctx, seedArtist, int32(50)).Return(registered, nil).Once()

		result, err := d.uc.ListSimilar(ctx, "seed-id", int32(0))

		require.NoError(t, err)
		assert.Equal(t, registered[:42], result)
	})

	// @spec components/usecase/artist/list-similar "No similar artists"
	// @spec components/usecase/artist/list-similar "Seed without similar artists"
	t.Run("returns an empty list and registers nothing without similar artists", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		d.repo.EXPECT().Get(ctx, "seed-id").Return(seedArtist, nil).Once()
		d.similar.EXPECT().ListSimilar(ctx, seedArtist, int32(50)).Return([]*entity.Artist{}, nil).Once()
		// No ListByMBIDs and no Create expectation: the mocks fail on any call.

		result, err := d.uc.ListSimilar(ctx, "seed-id", int32(10))

		require.NoError(t, err)
		assert.NotNil(t, result)
		assert.Empty(t, result)
	})

	// @spec components/usecase/artist/list-similar "Result under a replaced MBID"
	t.Run("returns the artist registered under the listening MBID", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		corrected := correctedArtist()
		d.repo.EXPECT().Get(ctx, "seed-id").Return(seedArtist, nil).Once()
		d.similar.EXPECT().ListSimilar(ctx, seedArtist, int32(50)).Return([]*entity.Artist{corrected}, nil).Once()
		// No ListByMBIDs and no Create expectation: the mocks fail on any call.

		result, err := d.uc.ListSimilar(ctx, "seed-id", 0)

		require.NoError(t, err)
		assert.Equal(t, []*entity.Artist{corrected}, result)
	})

	// @spec components/usecase/artist/list-similar "Every similar artist registered"
	t.Run("asks nothing more when every similar artist is registered", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		_, registered, _ := registeredArtists(t, 2)
		d.repo.EXPECT().Get(ctx, "seed-id").Return(seedArtist, nil).Once()
		d.similar.EXPECT().ListSimilar(ctx, seedArtist, int32(50)).Return(registered, nil).Once()
		// No ListByMBIDs and no Create expectation: the mocks fail on any call.

		result, err := d.uc.ListSimilar(ctx, "seed-id", int32(0))

		require.NoError(t, err)
		assert.Equal(t, registered, result)
	})

	// Artist.Create gives a new artist its id on the object it was given, so
	// that object must not be mistaken for a registered one afterwards.
	t.Run("returns what Create registered, not what it was given", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		found := verifiedArtist("id-found", "Found", "sim-new")
		d.repo.EXPECT().Get(ctx, "seed-id").Return(seedArtist, nil).Once()
		d.similar.EXPECT().ListSimilar(ctx, seedArtist, int32(50)).Return([]*entity.Artist{unregisteredArtist("New", "sim-new")}, nil).Once()
		d.repo.EXPECT().ListByMBIDs(mock.Anything, []string{"sim-new"}).Return([]*entity.Artist{}, nil).Once()
		d.repo.EXPECT().Create(mock.Anything, mock.AnythingOfType("*entity.Artist")).
			RunAndReturn(func(_ context.Context, given ...*entity.Artist) ([]*entity.Artist, error) {
				given[0].ID = "id-given"
				return []*entity.Artist{found}, nil
			}).Once()

		result, err := d.uc.ListSimilar(ctx, "seed-id", int32(0))

		require.NoError(t, err)
		assert.Equal(t, []*entity.Artist{found}, result)
	})

	// @spec components/usecase/artist/list-similar "Similar artists unavailable"
	t.Run("passes on the Unavailable of Artist.ListSimilar", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		d.repo.EXPECT().Get(ctx, seedArtist.ID).Return(seedArtist, nil).Once()
		d.similar.EXPECT().ListSimilar(ctx, seedArtist, int32(50)).Return(nil, apperr.ErrUnavailable).Once()

		result, err := d.uc.ListSimilar(ctx, seedArtist.ID, 0)

		assert.ErrorIs(t, err, apperr.ErrUnavailable)
		assert.Nil(t, result)
	})

	// @spec components/usecase/artist/list-similar "Similar artist verified since the last call"
	t.Run("returns a similar artist verified since the last call", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		created := unverifiedArtist("id-new", "New", "sim-new")
		verified := verifiedArtist("id-new", "New", "sim-new")
		d.repo.EXPECT().Get(ctx, "seed-id").Return(seedArtist, nil).Twice()
		d.similar.EXPECT().ListSimilar(ctx, seedArtist, int32(50)).Return([]*entity.Artist{unregisteredArtist("New", "sim-new")}, nil).Once()
		d.repo.EXPECT().ListByMBIDs(mock.Anything, []string{"sim-new"}).Return([]*entity.Artist{}, nil).Once()
		d.repo.EXPECT().Create(mock.Anything, mock.AnythingOfType("*entity.Artist")).Return([]*entity.Artist{created}, nil).Once()

		first, err := d.uc.ListSimilar(ctx, "seed-id", int32(0))
		require.NoError(t, err)
		require.Empty(t, first)

		d.similar.EXPECT().ListSimilar(ctx, seedArtist, int32(50)).Return([]*entity.Artist{verified}, nil).Once()

		second, err := d.uc.ListSimilar(ctx, "seed-id", int32(0))

		require.NoError(t, err)
		assert.Equal(t, []*entity.Artist{verified}, second)
	})

	// @spec components/usecase/artist/list-similar "Seed artist whose activity has ended"
	t.Run("returns the similar artists of an ended seed", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		endedSeed := verifiedArtist("ended-seed-id", "SMAP", "ended-seed-mbid")
		endedSeed.ActivityEnded = true
		_, registered, _ := registeredArtists(t, 3)
		d.repo.EXPECT().Get(ctx, "ended-seed-id").Return(endedSeed, nil).Once()
		d.similar.EXPECT().ListSimilar(ctx, endedSeed, int32(50)).Return(registered, nil).Once()

		result, err := d.uc.ListSimilar(ctx, "ended-seed-id", int32(0))

		require.NoError(t, err)
		assert.Equal(t, registered, result)
	})
}

func TestArtistUseCase_Search(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("filters empty MBID and deduplicates by MBID", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/artist/search "Match without MBID"
		d := newArtistTestDeps(t)

		fetched := []*entity.Artist{
			entity.NewArtist("ヨルシカ", "abc"),
			entity.NewArtist("ヨルシカ Live", "abc"),
			entity.NewArtist("User Page", ""),
			entity.NewArtist("suis from ヨルシカ", "def"),
		}
		persisted := []*entity.Artist{
			unverifiedArtist("id-1", "ヨルシカ", "abc"),
			unverifiedArtist("id-2", "suis from ヨルシカ", "def"),
		}

		d.searcher.EXPECT().Search(ctx, "ヨルシカ").Return(fetched, nil).Once()
		d.repo.EXPECT().ListByMBIDs(mock.Anything, []string{"abc", "def"}).Return([]*entity.Artist{}, nil).Once()
		// Only the two matches with an MBID are registered, once each.
		d.repo.EXPECT().Create(mock.Anything,
			withStatus("abc", "abc", entity.MBIDStatusUnverified),
			withStatus("def", "def", entity.MBIDStatusUnverified),
		).Return(persisted, nil).Once()

		result, err := d.uc.Search(ctx, "ヨルシカ")

		require.NoError(t, err)
		assert.Empty(t, result, "new matches are Unverified until their announcement verifies them")
	})

	t.Run("returns NotFound when all entries filtered out", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/artist/search "No match with an MBID"
		d := newArtistTestDeps(t)

		d.searcher.EXPECT().Search(ctx, "test").Return([]*entity.Artist{
			entity.NewArtist("No MBID 1", ""),
			entity.NewArtist("No MBID 2", ""),
		}, nil).Once()

		result, err := d.uc.Search(ctx, "test")

		assert.ErrorIs(t, err, apperr.ErrNotFound)
		assert.Nil(t, result)
	})

	t.Run("propagates the searcher's error code unchanged", func(t *testing.T) {
		t.Parallel()

		// Table-driven per apperr code: Search must forward the port error as-is
		// (matching ListSimilar/ListTop), never collapsing it into Internal.
		//
		// @spec components/usecase/artist/search "Catalog unavailable"
		// @spec components/usecase/artist/search "Catalog rate-limited"
		// @spec components/usecase/artist/search "Catalog request timed out"
		tests := []struct {
			name    string
			wantErr error
		}{
			{name: "NotFound", wantErr: apperr.ErrNotFound},
			{name: "Unavailable", wantErr: apperr.ErrUnavailable},             // Catalog unavailable
			{name: "ResourceExhausted", wantErr: apperr.ErrResourceExhausted}, // Catalog rate-limited
			{name: "DeadlineExceeded", wantErr: apperr.ErrDeadlineExceeded},   // Catalog request timed out
			{name: "Internal", wantErr: apperr.ErrInternal},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				d := newArtistTestDeps(t)

				d.searcher.EXPECT().Search(ctx, "query").Return(nil, tc.wantErr).Once()

				result, err := d.uc.Search(ctx, "query")

				assert.ErrorIs(t, err, tc.wantErr)
				assert.Nil(t, result)
			})
		}
	})

	t.Run("returns cached results on a repeated query", func(t *testing.T) {
		t.Parallel()

		// @spec components/usecase/artist/search "Repeated query"
		synctest.Test(t, func(t *testing.T) {
			d := newArtistTestDeps(t)

			registered := verifiedArtist("id-1", "Artist", "mbid-1")
			d.searcher.EXPECT().Search(ctx, "cached").Return([]*entity.Artist{entity.NewArtist("Artist", "mbid-1")}, nil).Once()
			d.repo.EXPECT().ListByMBIDs(mock.Anything, []string{"mbid-1"}).Return([]*entity.Artist{}, nil).Once()
			d.repo.EXPECT().Create(mock.Anything, mock.AnythingOfType("*entity.Artist")).Return([]*entity.Artist{registered}, nil).Once()

			first, err := d.uc.Search(ctx, "cached")
			require.NoError(t, err)

			time.Sleep(10 * time.Minute)

			// Cache hit: no catalog lookup and nothing registered again; the
			// artists' current status is read with one ListByMBIDs.
			d.repo.EXPECT().ListByMBIDs(mock.Anything, []string{"mbid-1"}).Return([]*entity.Artist{registered}, nil).Once()
			second, err := d.uc.Search(ctx, "cached")
			assert.NoError(t, err)
			assert.Equal(t, first, second)
		})
	})

	t.Run("consults the catalog again after the cache TTL", func(t *testing.T) {
		t.Parallel()

		// @spec components/usecase/artist/search "Result older than 6 hours"
		synctest.Test(t, func(t *testing.T) {
			d := newArtistTestDeps(t)

			fetched, registered, mbids := registeredArtists(t, 1)
			d.searcher.EXPECT().Search(ctx, "expired").Return(fetched, nil).Twice()
			d.repo.EXPECT().ListByMBIDs(mock.Anything, mbids).Return(registered, nil).Twice()

			_, err := d.uc.Search(ctx, "expired")
			require.NoError(t, err)

			time.Sleep(usecase.ArtistCacheTTL + time.Minute)

			result, err := d.uc.Search(ctx, "expired")
			assert.NoError(t, err)
			assert.Equal(t, registered, result)
		})
	})

	// @spec components/usecase/artist/search "Artist marked ended after the result was reused"
	t.Run("leaves out an artist marked ended since the cached result", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newArtistTestDeps(t)

			fetched, registered, mbids := registeredArtists(t, 2)
			// Once(): the catalog is consulted for the first call only.
			d.searcher.EXPECT().Search(ctx, "reused").Return(fetched, nil).Once()
			d.repo.EXPECT().ListByMBIDs(mock.Anything, mbids).Return(registered, nil).Once()

			first, err := d.uc.Search(ctx, "reused")
			require.NoError(t, err)
			require.Len(t, first, 2)

			time.Sleep(time.Hour)
			ended := verifiedArtist("id-01", "Artist 01", "mbid-01")
			ended.ActivityEnded = true
			d.repo.EXPECT().ListByMBIDs(mock.Anything, mbids).Return([]*entity.Artist{registered[0], ended}, nil).Once()

			second, err := d.uc.Search(ctx, "reused")

			require.NoError(t, err)
			assert.Equal(t, []*entity.Artist{registered[0]}, second)
		})
	})

	t.Run("registers only the new match, unverified, and returns the known one", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/artist/search "Known and new matches"
		// @spec components/usecase/artist/search "New match registered under its name"
		d := newArtistTestDeps(t)

		existing := verifiedArtist("db-id-1", "Existing", "mbid-existing")
		created := unverifiedArtist("db-id-2", "New", "mbid-new")

		d.searcher.EXPECT().Search(ctx, "mixed").Return([]*entity.Artist{
			entity.NewArtist("Existing", "mbid-existing"), entity.NewArtist("New", "mbid-new"),
		}, nil).Once()
		d.repo.EXPECT().ListByMBIDs(mock.Anything, []string{"mbid-existing", "mbid-new"}).Return([]*entity.Artist{existing}, nil).Once()
		// No catalog read: the namesake and identity mocks fail the test on one.
		d.repo.EXPECT().Create(mock.Anything, mock.MatchedBy(func(a *entity.Artist) bool {
			return a.ListeningMBID != nil && *a.ListeningMBID == "mbid-new" && a.MBID == "mbid-new" && a.MBIDStatus == entity.MBIDStatusUnverified && a.KnownNames == nil
		})).Return([]*entity.Artist{created}, nil).Once()

		result, err := d.uc.Search(ctx, "mixed")

		require.NoError(t, err)
		assert.Equal(t, []*entity.Artist{existing}, result)
	})

	t.Run("skips Create when all exist", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)

		fetched, registered, mbids := registeredArtists(t, 2)
		d.searcher.EXPECT().Search(ctx, "all-exist").Return(fetched, nil).Once()
		d.repo.EXPECT().ListByMBIDs(mock.Anything, mbids).Return(registered, nil).Once()
		// No Create call expected

		result, err := d.uc.Search(ctx, "all-exist")

		require.NoError(t, err)
		assert.Equal(t, registered, result)
	})

	// @spec components/usecase/artist/search "Match under a replaced MBID"
	t.Run("returns the artist registered under the listening MBID", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		corrected := correctedArtist()
		d.searcher.EXPECT().Search(ctx, "Penthouse").Return([]*entity.Artist{entity.NewArtist("Penthouse", oldMBID)}, nil).Once()
		d.repo.EXPECT().ListByMBIDs(mock.Anything, []string{oldMBID}).Return([]*entity.Artist{corrected}, nil).Once()
		// Create is not expected: the mock fails the test when it is called.

		got, err := d.uc.Search(ctx, "Penthouse")

		require.NoError(t, err)
		assert.Equal(t, []*entity.Artist{corrected}, got)
	})

	// @spec components/usecase/artist/search "Two matches of one artist"
	t.Run("lists an artist found under both of its MBIDs once", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		corrected := correctedArtist()
		d.searcher.EXPECT().Search(ctx, "Penthouse").Return([]*entity.Artist{
			entity.NewArtist("Penthouse", oldMBID),
			entity.NewArtist("Penthouse", newMBID),
		}, nil).Once()
		d.repo.EXPECT().ListByMBIDs(mock.Anything, []string{oldMBID, newMBID}).Return([]*entity.Artist{corrected}, nil).Once()

		got, err := d.uc.Search(ctx, "Penthouse")

		require.NoError(t, err)
		assert.Equal(t, []*entity.Artist{corrected}, got)
	})

	// @spec components/usecase/artist/search "Registered artist not yet verified"
	t.Run("neither returns nor verifies a registered unverified artist", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		registered := unverifiedArtist("id-1", "Band", "mbid-1")
		d.searcher.EXPECT().Search(ctx, "Band").Return([]*entity.Artist{entity.NewArtist("Band", "mbid-1")}, nil).Once()
		d.repo.EXPECT().ListByMBIDs(mock.Anything, []string{"mbid-1"}).Return([]*entity.Artist{registered}, nil).Once()
		// No namesake lookup is expected: verifying fails the mock.

		got, err := d.uc.Search(ctx, "Band")

		require.NoError(t, err)
		assert.Empty(t, got)
	})

	// @spec components/usecase/artist/search "Ambiguous artist"
	t.Run("returns an ambiguous artist with recorded namesakes", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		lisa := ambiguousLisa()
		withoutNamesakes := &entity.Artist{ID: "unknown", Name: "Lisa", MBID: "mbid-2", ListeningMBID: new("mbid-2"), MBIDStatus: entity.MBIDStatusAmbiguous}
		d.searcher.EXPECT().Search(ctx, "Lisa").Return([]*entity.Artist{entity.NewArtist("Lisa", lisaItalian), entity.NewArtist("Lisa", "mbid-2")}, nil).Once()
		d.repo.EXPECT().ListByMBIDs(mock.Anything, []string{lisaItalian, "mbid-2"}).Return([]*entity.Artist{lisa, withoutNamesakes}, nil).Once()

		got, err := d.uc.Search(ctx, "Lisa")

		require.NoError(t, err)
		assert.Equal(t, []*entity.Artist{lisa}, got, "one without recorded namesakes is not offered")
	})

	t.Run("a reused result returns an artist decided Ambiguous since", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			d := newArtistTestDeps(t)
			created := unverifiedArtist("lisa", "Lisa", lisaItalian)
			d.searcher.EXPECT().Search(ctx, "lisa").Return([]*entity.Artist{entity.NewArtist("Lisa", lisaItalian)}, nil).Once()
			d.repo.EXPECT().ListByMBIDs(mock.Anything, []string{lisaItalian}).Return([]*entity.Artist{}, nil).Once()
			d.repo.EXPECT().Create(mock.Anything, mock.AnythingOfType("*entity.Artist")).Return([]*entity.Artist{created}, nil).Once()

			first, err := d.uc.Search(ctx, "lisa")
			require.NoError(t, err)
			assert.Empty(t, first)

			time.Sleep(time.Hour)
			// Its announcement found several well-known namesakes meanwhile.
			lisa := ambiguousLisa()
			d.repo.EXPECT().ListByMBIDs(mock.Anything, []string{lisaItalian}).Return([]*entity.Artist{lisa}, nil).Once()
			second, err := d.uc.Search(ctx, "lisa")
			require.NoError(t, err)
			assert.Equal(t, []*entity.Artist{lisa}, second)
		})
	})

	// @spec components/usecase/artist/search "Ended artist"
	t.Run("does not return a verified artist whose activity has ended", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		ended := verifiedArtist("id-1", "SMAP", "mbid-1")
		ended.ActivityEnded = true
		d.searcher.EXPECT().Search(ctx, "SMAP").Return([]*entity.Artist{entity.NewArtist("SMAP", "mbid-1")}, nil).Once()
		d.repo.EXPECT().ListByMBIDs(mock.Anything, []string{"mbid-1"}).Return([]*entity.Artist{ended}, nil).Once()

		got, err := d.uc.Search(ctx, "SMAP")

		require.NoError(t, err)
		assert.Empty(t, got)
	})
}

func TestArtistUseCase_Get(t *testing.T) {
	t.Parallel()

	t.Run("return a registered artist", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/artist/get "Known artist"
		want := &entity.Artist{ID: "artist-1", Name: "E2E Test Artist"}
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, "artist-1").Return(want, nil).Once()

		got, err := d.uc.Get(context.Background(), "artist-1")

		require.NoError(t, err)
		assert.Equal(t, want, got)
	})

	t.Run("return NotFound unchanged for an unknown id", func(t *testing.T) {
		t.Parallel()
		// @spec components/usecase/artist/get "Unknown artist"
		d := newArtistTestDeps(t)
		d.repo.EXPECT().Get(mock.Anything, "artist-unknown").Return(nil, apperr.New(codes.NotFound, "artist not found")).Once()

		_, err := d.uc.Get(context.Background(), "artist-unknown")

		assert.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

func TestArtistUseCase_NewArtistLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/usecase/artist/search "Many new artists already"
	// @spec components/usecase/artist/search "Room again"
	t.Run("search holds new matches back until there is room", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			d := newArtistTestDeps(t)
			d.registered = 1500
			known := verifiedArtist("id-known", "Known", "mbid-known")
			found := func() []*entity.Artist {
				return []*entity.Artist{entity.NewArtist("Known", "mbid-known"), entity.NewArtist("New", "mbid-new")}
			}
			mbids := []string{"mbid-known", "mbid-new"}
			d.searcher.EXPECT().Search(ctx, "n").Return(found(), nil).Once()
			d.repo.EXPECT().ListByMBIDs(mock.Anything, mbids).Return([]*entity.Artist{known}, nil).Once()

			first, err := d.uc.Search(ctx, "n")

			require.NoError(t, err)
			assert.Equal(t, []*entity.Artist{known}, first)
			assert.Contains(t, d.logs.String(), usecase.LogNewArtistLimitReached)
			assert.Contains(t, d.logs.String(), `"level":"ERROR"`, "an ERROR entry alerts an admin")

			time.Sleep(time.Hour)
			d.registered = 0
			d.searcher.EXPECT().Search(ctx, "n").Return(found(), nil).Once()
			d.repo.EXPECT().ListByMBIDs(mock.Anything, mbids).Return([]*entity.Artist{known}, nil).Once()
			d.repo.EXPECT().Create(mock.Anything, withStatus("mbid-new", "mbid-new", entity.MBIDStatusUnverified)).
				Return([]*entity.Artist{unverifiedArtist("id-new", "New", "mbid-new")}, nil).Once()

			_, err = d.uc.Search(ctx, "n")

			require.NoError(t, err)
		})
	})

	// @spec components/usecase/artist/list-similar "Many new artists already"
	t.Run("list similar registers none and returns the registered ones", func(t *testing.T) {
		t.Parallel()
		d := newArtistTestDeps(t)
		d.registered = 1500
		seed := verifiedArtist("seed-id", "Seed", "seed-mbid")
		_, registered, _ := registeredArtists(t, 45)
		similar := slices.Clone(registered)
		var unregistered []string
		for i := range 5 {
			mbid := fmt.Sprintf("sim-%d", i)
			unregistered = append(unregistered, mbid)
			similar = append(similar, unregisteredArtist(mbid, mbid))
		}
		d.repo.EXPECT().Get(ctx, "seed-id").Return(seed, nil).Once()
		d.similar.EXPECT().ListSimilar(ctx, seed, int32(50)).Return(similar, nil).Once()
		d.repo.EXPECT().ListByMBIDs(mock.Anything, unregistered).Return([]*entity.Artist{}, nil).Once()
		// No Create expectation: the mock fails on a registration.

		result, err := d.uc.ListSimilar(ctx, "seed-id", 0)

		require.NoError(t, err)
		assert.Equal(t, registered, result)
		assert.Contains(t, d.logs.String(), usecase.LogNewArtistLimitReached)
	})
}
