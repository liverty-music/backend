package usecase

import (
	"context"
	"errors"
	"log/slog"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"

	"github.com/liverty-music/backend/internal/entity"
)

// SimilarArtistImporter keeps the similar artists current. It is the
// ImportSimilar of the specs' ArtistUseCase (component
// usecase/artist/import-similar), kept apart from [ArtistUseCase] so that the
// processes that answer fans need no download site.
type SimilarArtistImporter interface {
	// ImportSimilar replaces the similar artists with those worked out from
	// the newest listening dump the listening service has published, unless
	// that dump is not newer than the applied one. A dump with fewer than 95%
	// as many listeners as the applied one is refused. On any failure the
	// similar artists are the ones from before.
	//
	// # Possible errors
	//
	//   - the error of [entity.ListeningDumpSource]
	//     GetPublishedListeningDump and ReadListeningDump, and of
	//     [entity.SimilarArtistRepository] GetAppliedListeningDump and
	//     ReplaceSimilar, unchanged.
	//   - FailedPrecondition: the new dump has far fewer listeners.
	//   - Canceled: the run was asked to shut down before it stored anything.
	ImportSimilar(ctx context.Context) error
}

type similarArtistImporter struct {
	source entity.ListeningDumpSource
	repo   entity.SimilarArtistRepository
	logger *logging.Logger
}

var _ SimilarArtistImporter = (*similarArtistImporter)(nil)

// NewSimilarArtistImporter creates the importer of the similar artists.
func NewSimilarArtistImporter(
	source entity.ListeningDumpSource,
	repo entity.SimilarArtistRepository,
	logger *logging.Logger,
) SimilarArtistImporter {
	return &similarArtistImporter{source: source, repo: repo, logger: logger}
}

// ImportSimilar implements [SimilarArtistImporter].
func (uc *similarArtistImporter) ImportSimilar(ctx context.Context) error {
	published, err := uc.source.GetPublishedListeningDump(ctx)
	if err != nil {
		return err
	}
	applied, err := uc.repo.GetAppliedListeningDump(ctx)
	if err != nil {
		return err
	}
	// Dump ids sort in time order. The newest complete dump can be older than
	// the applied one, when the service withdraws one: reading it would only
	// end in ReplaceSimilar refusing it.
	if applied != nil && applied.ID >= published {
		uc.logger.Info(ctx, "no listening dump newer than the applied one is published",
			slog.String("dump_id", published), slog.String("applied_dump_id", applied.ID))
		return nil
	}

	uc.logger.Info(ctx, "reading the listening dump", slog.String("dump_id", published))
	dump, err := uc.source.ReadListeningDump(ctx, published)
	if err != nil {
		if errors.Is(err, apperr.ErrFailedPrecondition) {
			uc.logger.Error(ctx, "the listening dump is in a form this release does not read", err,
				slog.String("dump_id", published))
		}
		return err
	}
	listeners := len(dump.Listeners)
	// The download takes most of a run: its end is logged, so a slow run can
	// be told from slow work after it.
	uc.logger.Info(ctx, "read the listening dump", slog.String("dump_id", published),
		slog.Int("listeners", listeners), slog.Int("artists", len(dump.ArtistMBIDs)))
	if err := uc.guardTruncated(ctx, applied, published, listeners); err != nil {
		return err
	}

	similar := entity.RankSimilar(dump)

	// A run asked to shut down stores nothing.
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := uc.repo.ReplaceSimilar(ctx, published, listeners, similar); err != nil {
		return err
	}
	uc.logger.Info(ctx, "replaced the similar artists", slog.String("dump_id", published),
		slog.Int("listeners", listeners), slog.Int("lists", len(similar)))
	return nil
}

// guardTruncated refuses a dump that has far fewer listeners than the applied
// one: the published checksum covers the whole archive, which is not read, so
// this is what tells a truncated dump.
func (uc *similarArtistImporter) guardTruncated(ctx context.Context, applied *entity.AppliedListeningDump, dumpID string, listeners int) error {
	if applied == nil || int64(listeners)*100 >= int64(applied.ListenerCount)*shrinkGuardPercent {
		return nil
	}
	attrs := []slog.Attr{
		slog.String("applied_dump_id", applied.ID), slog.Int("applied_listeners", applied.ListenerCount),
		slog.String("new_dump_id", dumpID), slog.Int("new_listeners", listeners),
	}
	err := apperr.New(codes.FailedPrecondition, "the new listening dump has far fewer listeners", attrs...)
	uc.logger.Error(ctx, "refusing a truncated listening dump", err, attrs...)
	return err
}
