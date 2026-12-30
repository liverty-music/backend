package usecase

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/entity"
)

// shrinkGuardPercent is the share of the copy's artists below which a new dump
// is refused as truncated or broken.
const shrinkGuardPercent = 95

// maxDumpChanges is the most artists one dump may add, change or remove. The
// largest dump so far changed 13,631; 100,000 take 4 to 5 minutes to write,
// and every artist more than 2 hours, on the database all users share. A
// release that changes more on purpose (a new market, a new rule for the
// search terms) raises it.
const maxDumpChanges = 100_000

// CatalogArtistImporter keeps Liverty Music's copy of the music catalog
// current. It is the import of the specs' CatalogArtistUseCase (component
// usecase/catalog-artist/import), kept apart from [CatalogArtistUseCase] so
// the API server, which only reads the copy, needs neither the download site
// nor the markets.
type CatalogArtistImporter interface {
	// Import brings the copy in line with the newest complete dump the
	// catalog has published, unless the copy already holds that dump applied
	// with the configured markets. It reads the dump, works out which of the
	// configured markets each artist is relevant to and applies the dump in
	// one step. A dump with fewer than 95% as many artists as the copy holds
	// is refused, and so is one that would change more than 100,000 artists of
	// a filled copy. On any failure the copy holds the dump it held before.
	//
	// # Possible errors
	//
	//   - the error of [entity.CatalogSource] GetPublishedDump and ReadDump,
	//     and of [entity.CatalogArtistRepository] GetAppliedDump and Sync,
	//     unchanged.
	//   - FailedPrecondition: the new dump would shrink the copy, or change too
	//     many of its artists.
	//   - Canceled: the run was asked to shut down before it applied
	//     anything.
	Import(ctx context.Context) error
}

type catalogArtistImporter struct {
	source  entity.CatalogSource
	repo    entity.CatalogArtistRepository
	markets []entity.Market
	logger  *logging.Logger
}

var _ CatalogArtistImporter = (*catalogArtistImporter)(nil)

// NewCatalogArtistImporter creates the importer of the copy of the music
// catalog. markets are the configured markets, each a country with its
// language, and must not be empty.
func NewCatalogArtistImporter(
	source entity.CatalogSource,
	repo entity.CatalogArtistRepository,
	markets []entity.Market,
	logger *logging.Logger,
) CatalogArtistImporter {
	return &catalogArtistImporter{source: source, repo: repo, markets: markets, logger: logger}
}

// Import implements [CatalogArtistImporter].
func (uc *catalogArtistImporter) Import(ctx context.Context) error {
	published, err := uc.source.GetPublishedDump(ctx)
	if err != nil {
		return err
	}
	applied, err := uc.repo.GetAppliedDump(ctx)
	if err != nil {
		return err
	}
	if applied != nil && applied.ID == published && sameMarkets(applied.Markets, uc.markets) {
		uc.logger.Info(ctx, "the catalog copy already holds the newest dump", slog.String("dump_id", published))
		return nil
	}

	uc.logger.Info(ctx, "importing the catalog dump", slog.String("dump_id", published),
		slog.Bool("copy_filled", applied != nil))
	dump, err := uc.source.ReadDump(ctx, published)
	if err != nil {
		if errors.Is(err, apperr.ErrFailedPrecondition) {
			uc.logger.Error(ctx, "the catalog dump is in a format this release does not read", err,
				slog.String("dump_id", published))
		}
		return err
	}

	if err := uc.guardShrink(ctx, applied, dump); err != nil {
		return err
	}

	artists, relevant := uc.assignMarkets(dump.Artists)

	// A run asked to shut down applies nothing.
	if err := ctx.Err(); err != nil {
		return err
	}
	result, err := uc.repo.Sync(ctx, published, uc.markets, artists, dump.Redirects, maxDumpChanges)
	if err != nil {
		if errors.Is(err, apperr.ErrFailedPrecondition) {
			uc.logger.Error(ctx, "the catalog copy refused the dump", err, slog.String("dump_id", published))
		}
		return err
	}
	uc.logger.Info(ctx, "imported the catalog dump", slog.String("dump_id", published),
		slog.Int("artists", len(artists)), slog.Int("relevant_to_a_market", relevant),
		slog.Int("redirects", len(dump.Redirects)), slog.Int("added", result.Added),
		slog.Int("changed", result.Changed), slog.Int("removed", result.Removed))
	return nil
}

// guardShrink refuses a dump that holds far fewer artists than the copy.
func (uc *catalogArtistImporter) guardShrink(ctx context.Context, applied *entity.AppliedCatalogDump, dump *entity.CatalogDump) error {
	if applied == nil || int64(len(dump.Artists))*100 >= applied.ArtistCount*shrinkGuardPercent {
		return nil
	}
	attrs := []slog.Attr{
		slog.String("applied_dump_id", applied.ID), slog.Int64("applied_artists", applied.ArtistCount),
		slog.String("new_dump_id", dump.ID), slog.Int("new_artists", len(dump.Artists)),
	}
	err := apperr.New(codes.FailedPrecondition, "the new catalog dump would shrink the copy", attrs...)
	uc.logger.Error(ctx, "refusing a catalog dump that would shrink the copy", err, attrs...)
	return err
}

// assignMarkets pairs every artist with the markets it is relevant to and
// counts the artists relevant to at least one.
func (uc *catalogArtistImporter) assignMarkets(dumped []*entity.CatalogArtist) ([]entity.MarketedCatalogArtist, int) {
	artists := make([]entity.MarketedCatalogArtist, len(dumped))
	relevant := 0
	for i, a := range dumped {
		artists[i] = entity.MarketedCatalogArtist{CatalogArtist: a}
		for _, m := range uc.markets {
			if a.IsRelevantTo(m) {
				artists[i].Markets = append(artists[i].Markets, m)
			}
		}
		if len(artists[i].Markets) > 0 {
			relevant++
		}
	}
	return artists, relevant
}

// sameMarkets reports whether two lists hold the same markets, in any order.
func sameMarkets(a, b []entity.Market) bool {
	if len(a) != len(b) {
		return false
	}
	for _, m := range a {
		if !slices.Contains(b, m) {
			return false
		}
	}
	return true
}
