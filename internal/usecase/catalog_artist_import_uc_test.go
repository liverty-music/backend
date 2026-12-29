package usecase_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/entity/mocks"
	"github.com/liverty-music/backend/internal/usecase"
)

var (
	importJapan  = entity.Market{Country: "JP", Language: "ja"}
	importKorea  = entity.Market{Country: "KR", Language: "ko"}
	importJapanE = entity.Market{Country: "JP", Language: "en"}
)

type catalogImportDeps struct {
	source *mocks.MockCatalogSource
	repo   *mocks.MockCatalogArtistRepository
}

func newCatalogImporter(t *testing.T, markets ...entity.Market) (catalogImportDeps, usecase.CatalogArtistImporter) {
	t.Helper()
	d := catalogImportDeps{source: mocks.NewMockCatalogSource(t), repo: mocks.NewMockCatalogArtistRepository(t)}
	return d, usecase.NewCatalogArtistImporter(d.source, d.repo, markets, newTestLogger(t))
}

// importDump is a dump of n artists; the first is from Japan, the second from
// Korea, the rest from the United States.
func importDump(id string, n int) *entity.CatalogDump {
	jp, kr, us := "JP", "KR", "US"
	dump := &entity.CatalogDump{ID: id}
	for i := range n {
		country := &us
		switch i {
		case 0:
			country = &jp
		case 1:
			country = &kr
		}
		dump.Artists = append(dump.Artists, &entity.CatalogArtist{MBID: id + "-" + string(rune('a'+i%26)), Name: "Artist", Country: country})
	}
	dump.Redirects = []entity.CatalogRedirect{{MergedMBID: "old", MBID: "new"}}
	return dump
}

func marketsOfSynced(t *testing.T, artists []entity.MarketedCatalogArtist) [][]entity.Market {
	t.Helper()
	var out [][]entity.Market
	for _, a := range artists {
		out = append(out, a.Markets)
	}
	return out
}

func TestCatalogArtistImporter_Import(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// @spec components/usecase/catalog-artist/import "Nothing new"
	t.Run("Nothing new", func(t *testing.T) {
		t.Parallel()
		d, uc := newCatalogImporter(t, importJapan)
		d.source.EXPECT().GetPublishedDump(mock.Anything).Return("20261128-002205", nil).Once()
		d.repo.EXPECT().GetAppliedDump(mock.Anything).Return(&entity.AppliedCatalogDump{
			ID: "20261128-002205", Markets: []entity.Market{importJapan}, ArtistCount: 100,
		}, nil).Once()

		require.NoError(t, uc.Import(ctx))
		// No ReadDump and no Sync expectation: the mocks fail on any call.
	})

	// @spec components/usecase/catalog-artist/import "New dump"
	t.Run("New dump", func(t *testing.T) {
		t.Parallel()
		d, uc := newCatalogImporter(t, importJapan)
		d.source.EXPECT().GetPublishedDump(mock.Anything).Return("20261202-002233", nil).Once()
		d.repo.EXPECT().GetAppliedDump(mock.Anything).Return(&entity.AppliedCatalogDump{
			ID: "20261128-002205", Markets: []entity.Market{importJapan}, ArtistCount: 3,
		}, nil).Once()
		dump := importDump("20261202-002233", 3)
		d.source.EXPECT().ReadDump(mock.Anything, "20261202-002233").Return(dump, nil).Once()
		var synced []entity.MarketedCatalogArtist
		d.repo.EXPECT().Sync(mock.Anything, "20261202-002233", []entity.Market{importJapan}, mock.Anything, dump.Redirects, 100_000).
			Run(func(_ context.Context, _ string, _ []entity.Market, artists []entity.MarketedCatalogArtist, _ []entity.CatalogRedirect, _ int) {
				synced = artists
			}).Return(entity.CatalogSyncResult{Added: 1}, nil).Once()

		require.NoError(t, uc.Import(ctx))

		assert.Equal(t, [][]entity.Market{{importJapan}, nil, nil}, marketsOfSynced(t, synced),
			"only the artist from Japan is relevant to the market Japan")
	})

	// @spec components/usecase/catalog-artist/import "Market added"
	t.Run("Market added", func(t *testing.T) {
		t.Parallel()
		d, uc := newCatalogImporter(t, importJapan, importKorea)
		d.source.EXPECT().GetPublishedDump(mock.Anything).Return("20261128-002205", nil).Once()
		d.repo.EXPECT().GetAppliedDump(mock.Anything).Return(&entity.AppliedCatalogDump{
			ID: "20261128-002205", Markets: []entity.Market{importJapan}, ArtistCount: 3,
		}, nil).Once()
		dump := importDump("20261128-002205", 3)
		d.source.EXPECT().ReadDump(mock.Anything, "20261128-002205").Return(dump, nil).Once()
		var synced []entity.MarketedCatalogArtist
		d.repo.EXPECT().Sync(mock.Anything, "20261128-002205", []entity.Market{importJapan, importKorea}, mock.Anything, dump.Redirects, 100_000).
			Run(func(_ context.Context, _ string, _ []entity.Market, artists []entity.MarketedCatalogArtist, _ []entity.CatalogRedirect, _ int) {
				synced = artists
			}).Return(entity.CatalogSyncResult{Changed: 1}, nil).Once()

		require.NoError(t, uc.Import(ctx))

		assert.Equal(t, [][]entity.Market{{importJapan}, {importKorea}, nil}, marketsOfSynced(t, synced))
	})

	// @spec components/usecase/catalog-artist/import "Market language changed"
	t.Run("Market language changed", func(t *testing.T) {
		t.Parallel()
		d, uc := newCatalogImporter(t, importJapanE)
		d.source.EXPECT().GetPublishedDump(mock.Anything).Return("20261128-002205", nil).Once()
		d.repo.EXPECT().GetAppliedDump(mock.Anything).Return(&entity.AppliedCatalogDump{
			ID: "20261128-002205", Markets: []entity.Market{importJapan}, ArtistCount: 3,
		}, nil).Once()
		dump := importDump("20261128-002205", 3)
		d.source.EXPECT().ReadDump(mock.Anything, "20261128-002205").Return(dump, nil).Once()
		d.repo.EXPECT().Sync(mock.Anything, "20261128-002205", []entity.Market{importJapanE}, mock.Anything, dump.Redirects, 100_000).
			Return(entity.CatalogSyncResult{}, nil).Once()

		require.NoError(t, uc.Import(ctx))
	})

	// @spec components/usecase/catalog-artist/import "First import"
	t.Run("First import", func(t *testing.T) {
		t.Parallel()
		d, uc := newCatalogImporter(t, importJapan)
		d.source.EXPECT().GetPublishedDump(mock.Anything).Return("20261202-002233", nil).Once()
		d.repo.EXPECT().GetAppliedDump(mock.Anything).Return(nil, nil).Once()
		dump := importDump("20261202-002233", 3)
		d.source.EXPECT().ReadDump(mock.Anything, "20261202-002233").Return(dump, nil).Once()
		d.repo.EXPECT().Sync(mock.Anything, "20261202-002233", []entity.Market{importJapan}, mock.Anything, dump.Redirects, 100_000).
			Return(entity.CatalogSyncResult{Added: 3}, nil).Once()

		require.NoError(t, uc.Import(ctx))
	})

	// @spec components/usecase/catalog-artist/import "Truncated dump"
	t.Run("Truncated dump", func(t *testing.T) {
		t.Parallel()
		d, uc := newCatalogImporter(t, importJapan)
		d.source.EXPECT().GetPublishedDump(mock.Anything).Return("20261202-002233", nil).Once()
		d.repo.EXPECT().GetAppliedDump(mock.Anything).Return(&entity.AppliedCatalogDump{
			ID: "20261128-002205", Markets: []entity.Market{importJapan}, ArtistCount: 3_054_886,
		}, nil).Once()
		d.source.EXPECT().ReadDump(mock.Anything, "20261202-002233").Return(importDump("20261202-002233", 150), nil).Once()
		// The copy holds 3,054,886 artists, so 150 stands for the truncated
		// 1,500,000; no Sync expectation: the mock fails on any call.

		err := uc.Import(ctx)

		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})

	// @spec components/usecase/catalog-artist/import "Dump that changes most artists"
	t.Run("Dump that changes most artists", func(t *testing.T) {
		t.Parallel()
		var logs bytes.Buffer
		logger, err := logging.New(logging.WithWriter(&logs), logging.WithFormat(logging.FormatJSON))
		require.NoError(t, err)
		d, _ := newCatalogImporter(t, importJapan)
		uc := usecase.NewCatalogArtistImporter(d.source, d.repo, []entity.Market{importJapan}, logger)
		d.source.EXPECT().GetPublishedDump(mock.Anything).Return("20261202-002233", nil).Once()
		d.repo.EXPECT().GetAppliedDump(mock.Anything).Return(&entity.AppliedCatalogDump{
			ID: "20261128-002205", Markets: []entity.Market{importJapan}, ArtistCount: 3,
		}, nil).Once()
		d.source.EXPECT().ReadDump(mock.Anything, "20261202-002233").Return(importDump("20261202-002233", 3), nil).Once()
		// Sync counts the changes and leaves the copy as it was.
		refused := apperr.New(codes.FailedPrecondition, "too many changes", slog.Int("changed", 3_000_000), slog.Int("max_changes", 100_000))
		d.repo.EXPECT().Sync(mock.Anything, "20261202-002233", []entity.Market{importJapan}, mock.Anything, mock.Anything, 100_000).
			Return(entity.CatalogSyncResult{}, refused).Once()

		err = uc.Import(ctx)

		assert.Same(t, refused, err)
		assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		var logged []string
		for line := range strings.Lines(logs.String()) {
			if strings.Contains(line, `"level":"ERROR"`) {
				logged = append(logged, line)
			}
		}
		require.Len(t, logged, 1)
		assert.Contains(t, logged[0], "3000000")
		assert.Contains(t, logged[0], "100000")
	})

	// @spec components/usecase/catalog-artist/import "Ordinary change"
	t.Run("Ordinary change", func(t *testing.T) {
		t.Parallel()
		d, uc := newCatalogImporter(t, importJapan)
		d.source.EXPECT().GetPublishedDump(mock.Anything).Return("20261202-002233", nil).Once()
		d.repo.EXPECT().GetAppliedDump(mock.Anything).Return(&entity.AppliedCatalogDump{
			ID: "20261128-002205", Markets: []entity.Market{importJapan}, ArtistCount: 3_054,
		}, nil).Once()
		dump := importDump("20261202-002233", 3)
		dump.Artists = append(dump.Artists, make([]*entity.CatalogArtist, 3_060-3)...)
		for i := 3; i < len(dump.Artists); i++ {
			dump.Artists[i] = &entity.CatalogArtist{MBID: "x", Name: "x"}
		}
		d.source.EXPECT().ReadDump(mock.Anything, "20261202-002233").Return(dump, nil).Once()
		d.repo.EXPECT().Sync(mock.Anything, "20261202-002233", []entity.Market{importJapan}, mock.Anything, dump.Redirects, 100_000).
			Return(entity.CatalogSyncResult{}, nil).Once()

		require.NoError(t, uc.Import(ctx))
	})

	// @spec components/usecase/catalog-artist/import "Dump in a new format"
	t.Run("Dump in a new format", func(t *testing.T) {
		t.Parallel()
		d, uc := newCatalogImporter(t, importJapan)
		d.source.EXPECT().GetPublishedDump(mock.Anything).Return("20261202-002233", nil).Once()
		d.repo.EXPECT().GetAppliedDump(mock.Anything).Return(nil, nil).Once()
		formatErr := apperr.New(codes.FailedPrecondition, "format")
		d.source.EXPECT().ReadDump(mock.Anything, "20261202-002233").Return(nil, formatErr).Once()

		err := uc.Import(ctx)

		assert.Same(t, formatErr, err, "the error is returned unchanged")
	})

	// @spec components/usecase/catalog-artist/import "Download site unreachable"
	t.Run("Download site unreachable", func(t *testing.T) {
		t.Parallel()
		d, uc := newCatalogImporter(t, importJapan)
		unavailable := apperr.New(codes.Unavailable, "site")
		d.source.EXPECT().GetPublishedDump(mock.Anything).Return("", unavailable).Once()

		err := uc.Import(ctx)

		assert.Same(t, unavailable, err)
	})

	// @spec components/usecase/catalog-artist/import "Shut down during a run"
	t.Run("Shut down during a run", func(t *testing.T) {
		t.Parallel()
		d, uc := newCatalogImporter(t, importJapan)
		runCtx, cancel := context.WithCancel(ctx)
		d.source.EXPECT().GetPublishedDump(mock.Anything).Return("20261202-002233", nil).Once()
		d.repo.EXPECT().GetAppliedDump(mock.Anything).Return(nil, nil).Once()
		d.source.EXPECT().ReadDump(mock.Anything, "20261202-002233").RunAndReturn(
			func(ctx context.Context, _ string) (*entity.CatalogDump, error) {
				cancel() // the Pod is told to stop while the dump is read
				return importDump("20261202-002233", 3), ctx.Err()
			}).Once()

		err := uc.Import(runCtx)

		assert.ErrorIs(t, err, context.Canceled)
	})

	t.Run("Shut down after the read, before the write", func(t *testing.T) {
		t.Parallel()
		d, uc := newCatalogImporter(t, importJapan)
		runCtx, cancel := context.WithCancel(ctx)
		d.source.EXPECT().GetPublishedDump(mock.Anything).Return("20261202-002233", nil).Once()
		d.repo.EXPECT().GetAppliedDump(mock.Anything).Return(nil, nil).Once()
		d.source.EXPECT().ReadDump(mock.Anything, "20261202-002233").RunAndReturn(
			func(context.Context, string) (*entity.CatalogDump, error) {
				cancel()
				return importDump("20261202-002233", 3), nil
			}).Once()

		err := uc.Import(runCtx)

		assert.ErrorIs(t, err, context.Canceled)
	})
}
