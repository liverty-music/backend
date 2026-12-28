package usecase_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
)

type similarImportDeps struct {
	source *mocks.MockListeningDumpSource
	repo   *mocks.MockSimilarArtistRepository
}

func newSimilarImporter(t *testing.T) (similarImportDeps, usecase.SimilarArtistImporter) {
	t.Helper()
	d := similarImportDeps{source: mocks.NewMockListeningDumpSource(t), repo: mocks.NewMockSimilarArtistRepository(t)}
	return d, usecase.NewSimilarArtistImporter(d.source, d.repo, newTestLogger(t))
}

// listeningDump is a dump of the given number of listeners, five of whom
// played the artists "a" and "b" often enough and the rest of whom played
// nothing with an MBID.
func listeningDump(id string, listeners int) *entity.ListeningDump {
	dump := &entity.ListeningDump{ID: id, ArtistMBIDs: []string{"a", "b"}, Listeners: make([][]entity.ArtistPlay, listeners)}
	for i := range min(listeners, 5) {
		dump.Listeners[i] = []entity.ArtistPlay{{Artist: 0, Plays: 10}, {Artist: 1, Plays: 9}}
	}
	return dump
}

// listsOfListeningDump are the lists RankSimilar works out of listeningDump.
var listsOfListeningDump = []entity.SimilarArtists{
	{MBID: "a", SimilarMBIDs: []string{"b"}},
	{MBID: "b", SimilarMBIDs: []string{"a"}},
}

// expectImport expects the dump published to be read and stored over applied.
func (d similarImportDeps) expectImport(published string, applied *entity.AppliedListeningDump, listeners int) {
	d.source.EXPECT().GetPublishedListeningDump(mock.Anything).Return(published, nil).Once()
	d.repo.EXPECT().GetAppliedListeningDump(mock.Anything).Return(applied, nil).Once()
	d.source.EXPECT().ReadListeningDump(mock.Anything, published).Return(listeningDump(published, listeners), nil).Once()
	d.repo.EXPECT().ReplaceSimilar(mock.Anything, published, listeners, listsOfListeningDump).Return(nil).Once()
}

func (d similarImportDeps) expectNothingNew(published string, listeners int) {
	d.source.EXPECT().GetPublishedListeningDump(mock.Anything).Return(published, nil).Once()
	d.repo.EXPECT().GetAppliedListeningDump(mock.Anything).Return(&entity.AppliedListeningDump{ID: published, ListenerCount: listeners}, nil).Once()
}

func TestSimilarArtistImporter_ImportSimilar(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/usecase/artist/import-similar "Nothing new"
	t.Run("Nothing new", func(t *testing.T) {
		t.Parallel()
		d, uc := newSimilarImporter(t)
		d.expectNothingNew("20261215-000003", 100)

		require.NoError(t, uc.ImportSimilar(ctx))
		// No ReadListeningDump and no ReplaceSimilar expectation: the mocks
		// fail on any call.
	})

	// @spec components/usecase/artist/import-similar "Older dump published"
	t.Run("Older dump published", func(t *testing.T) {
		t.Parallel()
		d, uc := newSimilarImporter(t)
		d.source.EXPECT().GetPublishedListeningDump(mock.Anything).Return("20261115-000003", nil).Once()
		d.repo.EXPECT().GetAppliedListeningDump(mock.Anything).
			Return(&entity.AppliedListeningDump{ID: "20261215-000003", ListenerCount: 100}, nil).Once()

		require.NoError(t, uc.ImportSimilar(ctx))
		// No ReadListeningDump and no ReplaceSimilar expectation: the mocks
		// fail on any call.
	})

	// @spec components/usecase/artist/import-similar "New dump"
	t.Run("New dump", func(t *testing.T) {
		t.Parallel()
		d, uc := newSimilarImporter(t)
		d.expectImport("20261215-000003", &entity.AppliedListeningDump{ID: "20261115-000003", ListenerCount: 100}, 101)

		require.NoError(t, uc.ImportSimilar(ctx))
	})

	// @spec components/usecase/artist/import-similar "First import"
	t.Run("First import", func(t *testing.T) {
		t.Parallel()
		d, uc := newSimilarImporter(t)
		d.expectImport("20261215-000003", nil, 6)

		require.NoError(t, uc.ImportSimilar(ctx))
	})

	// @spec components/usecase/artist/import-similar "Truncated dump"
	t.Run("Truncated dump", func(t *testing.T) {
		t.Parallel()
		d, uc := newSimilarImporter(t)
		d.source.EXPECT().GetPublishedListeningDump(mock.Anything).Return("20261215-000003", nil).Once()
		d.repo.EXPECT().GetAppliedListeningDump(mock.Anything).
			Return(&entity.AppliedListeningDump{ID: "20261115-000003", ListenerCount: 101313}, nil).Once()
		d.source.EXPECT().ReadListeningDump(mock.Anything, "20261215-000003").
			Return(listeningDump("20261215-000003", 50000), nil).Once()

		err := uc.ImportSimilar(ctx)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		// No ReplaceSimilar expectation.
	})

	// The guard is at 95% of the applied dump's listeners.
	for _, tt := range []struct {
		listeners int
		applies   bool
	}{{95, true}, {94, false}} {
		t.Run(fmt.Sprintf("%d of 100 listeners", tt.listeners), func(t *testing.T) {
			t.Parallel()
			d, uc := newSimilarImporter(t)
			applied := &entity.AppliedListeningDump{ID: "20261115-000003", ListenerCount: 100}
			if tt.applies {
				d.expectImport("20261215-000003", applied, tt.listeners)
				require.NoError(t, uc.ImportSimilar(ctx))
				return
			}
			d.source.EXPECT().GetPublishedListeningDump(mock.Anything).Return("20261215-000003", nil).Once()
			d.repo.EXPECT().GetAppliedListeningDump(mock.Anything).Return(applied, nil).Once()
			d.source.EXPECT().ReadListeningDump(mock.Anything, "20261215-000003").
				Return(listeningDump("20261215-000003", tt.listeners), nil).Once()
			assert.ErrorIs(t, uc.ImportSimilar(ctx), apperr.ErrFailedPrecondition)
		})
	}

	// @spec components/usecase/artist/import-similar "Ordinary change"
	t.Run("Ordinary change", func(t *testing.T) {
		t.Parallel()
		d, uc := newSimilarImporter(t)
		d.expectImport("20261215-000003", &entity.AppliedListeningDump{ID: "20261115-000003", ListenerCount: 101313}, 102000)

		require.NoError(t, uc.ImportSimilar(ctx))
	})

	// @spec components/usecase/artist/import-similar "Download site unreachable"
	t.Run("Download site unreachable", func(t *testing.T) {
		t.Parallel()
		d, uc := newSimilarImporter(t)
		unavailable := apperr.New(codes.Unavailable, "down")
		d.source.EXPECT().GetPublishedListeningDump(mock.Anything).Return("", unavailable).Once()

		err := uc.ImportSimilar(ctx)

		assert.Same(t, unavailable, err)
	})

	// @spec components/usecase/artist/import-similar "Dump in another form"
	t.Run("Dump in another form", func(t *testing.T) {
		t.Parallel()
		d, uc := newSimilarImporter(t)
		d.source.EXPECT().GetPublishedListeningDump(mock.Anything).Return("20261215-000003", nil).Once()
		d.repo.EXPECT().GetAppliedListeningDump(mock.Anything).Return(nil, nil).Once()
		another := apperr.New(codes.FailedPrecondition, "another form")
		d.source.EXPECT().ReadListeningDump(mock.Anything, "20261215-000003").Return(nil, another).Once()

		err := uc.ImportSimilar(ctx)

		assert.Same(t, another, err)
	})

	t.Run("the store's failures are returned unchanged", func(t *testing.T) {
		t.Parallel()
		d, uc := newSimilarImporter(t)
		unavailable := apperr.New(codes.Unavailable, "down")
		d.source.EXPECT().GetPublishedListeningDump(mock.Anything).Return("20261215-000003", nil).Once()
		d.repo.EXPECT().GetAppliedListeningDump(mock.Anything).Return(nil, unavailable).Once()
		assert.Same(t, unavailable, uc.ImportSimilar(ctx))

		d.source.EXPECT().GetPublishedListeningDump(mock.Anything).Return("20261215-000003", nil).Once()
		d.repo.EXPECT().GetAppliedListeningDump(mock.Anything).Return(nil, nil).Once()
		d.source.EXPECT().ReadListeningDump(mock.Anything, "20261215-000003").Return(listeningDump("20261215-000003", 6), nil).Once()
		d.repo.EXPECT().ReplaceSimilar(mock.Anything, "20261215-000003", 6, listsOfListeningDump).Return(unavailable).Once()
		assert.Same(t, unavailable, uc.ImportSimilar(ctx))
	})

	// The job is started once a day; each dump is applied by the first run
	// after it is published.
	// @spec components/usecase/artist/import-similar "Two dumps in a month"
	t.Run("Two dumps in a month", func(t *testing.T) {
		t.Parallel()
		d, uc := newSimilarImporter(t)
		first := &entity.AppliedListeningDump{ID: "20261201-000003", ListenerCount: 100}

		d.expectImport("20261201-000003", nil, 100)
		require.NoError(t, uc.ImportSimilar(ctx))
		d.expectNothingNew("20261201-000003", 100)
		require.NoError(t, uc.ImportSimilar(ctx))
		d.expectImport("20261215-000003", first, 100)
		require.NoError(t, uc.ImportSimilar(ctx))
		d.expectNothingNew("20261215-000003", 100)
		require.NoError(t, uc.ImportSimilar(ctx))
	})

	// @spec components/usecase/artist/import-similar "Shut down during a run"
	t.Run("Shut down during a run", func(t *testing.T) {
		t.Parallel()
		d, uc := newSimilarImporter(t)
		running, shutDown := context.WithCancel(ctx)
		defer shutDown()
		d.source.EXPECT().GetPublishedListeningDump(mock.Anything).Return("20261215-000003", nil).Once()
		d.repo.EXPECT().GetAppliedListeningDump(mock.Anything).Return(nil, nil).Once()
		// The shutdown arrives while the dump is read; the read may still
		// finish.
		d.source.EXPECT().ReadListeningDump(mock.Anything, "20261215-000003").
			RunAndReturn(func(context.Context, string) (*entity.ListeningDump, error) {
				shutDown()
				return listeningDump("20261215-000003", 6), nil
			}).Once()

		err := uc.ImportSimilar(running)

		assert.ErrorIs(t, err, context.Canceled)
		// No ReplaceSimilar expectation.
	})
}
