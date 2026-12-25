package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/analyticslog"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
)

const (
	// officialSiteRefreshAge is how old an official site check must be for the
	// artist to be due again.
	officialSiteRefreshAge = entity.OfficialSiteRefreshAge
	// officialSiteRefreshCycleDays is the number of daily runs over which every
	// followed artist is refreshed once; it sizes each run's batch.
	officialSiteRefreshCycleDays = entity.OfficialSiteRefreshCycleDays
	// officialSiteRefreshMaxConsecutiveFailures stops a run after this many
	// artists fail in a row, treating it as a systemic catalog failure.
	officialSiteRefreshMaxConsecutiveFailures = entity.OfficialSiteRefreshMaxConsecutiveFailures
)

// OfficialSiteRefreshSummary reports what one daily refresh run did.
type OfficialSiteRefreshSummary struct {
	// Followed is the number of distinct followed artists the batch was sized from.
	Followed int
	// BatchSize is the maximum number of artists the run could refresh.
	BatchSize int
	// Due is the number of due artists returned for this run.
	Due int
	// Attempted is the number of artists the run tried to refresh.
	Attempted int
	// Failed is the number of attempted artists whose refresh failed.
	Failed int
	// CircuitBroken reports whether the run stopped after consecutive failures.
	CircuitBroken bool
}

// OfficialSiteRefreshUseCase keeps artists' official sites in line with the
// music catalog (MusicBrainz).
type OfficialSiteRefreshUseCase interface {
	// RefreshOfficialSite resolves the artist's homepage from the catalog,
	// creates or replaces the stored official site when the catalog resolves
	// to a different URL, keeps it otherwise (also when an admin decided the
	// stored URL), and then records the check time. The site and the check time
	// are stored together, only while the artist still has the MBID; when it
	// was corrected meanwhile, or a step fails, nothing is stored and the
	// artist stays due.
	//
	// # Possible errors:
	//
	//   - Unavailable: the catalog is down or rate-limited.
	//   - InvalidArgument: the catalog URL is not a valid official site URL.
	//   - NotFound: the artist does not exist.
	//   - Internal: unexpected failure.
	RefreshOfficialSite(ctx context.Context, artistID, mbid string) error

	// RefreshDueOfficialSites runs one daily refresh: it refreshes, one at a
	// time, up to ceil(followed artists / 7) followed artists whose site was
	// never checked or was checked more than 7 days ago. A failed artist does
	// not stop the run, except that the run stops after 3 consecutive failures;
	// it also stops when ctx is done.
	//
	// # Possible errors:
	//
	//   - Internal: listing followed or due artists failed.
	RefreshDueOfficialSites(ctx context.Context) (*OfficialSiteRefreshSummary, error)
}

// officialSiteRefreshUseCase implements OfficialSiteRefreshUseCase.
type officialSiteRefreshUseCase struct {
	artistRepo  entity.ArtistRepository
	followRepo  entity.FollowRepository
	siteCatalog entity.OfficialSiteCatalog
	transactor  Transactor
	clock       Clock
	logger      *logging.Logger
}

// Compile-time interface compliance check.
var _ OfficialSiteRefreshUseCase = (*officialSiteRefreshUseCase)(nil)

// NewOfficialSiteRefreshUseCase creates a new official site refresh use case.
func NewOfficialSiteRefreshUseCase(
	artistRepo entity.ArtistRepository,
	followRepo entity.FollowRepository,
	siteCatalog entity.OfficialSiteCatalog,
	transactor Transactor,
	clock Clock,
	logger *logging.Logger,
) OfficialSiteRefreshUseCase {
	return &officialSiteRefreshUseCase{
		artistRepo:  artistRepo,
		followRepo:  followRepo,
		siteCatalog: siteCatalog,
		transactor:  transactor,
		clock:       clock,
		logger:      logger,
	}
}

// officialSiteRefreshBatchSize returns how many artists one daily run refreshes
// for the given number of followed artists: the count divided by the cycle
// length, rounded up, so the whole set is refreshed in about one cycle.
func officialSiteRefreshBatchSize(followed int) int {
	if followed <= 0 {
		return 0
	}
	return (followed + officialSiteRefreshCycleDays - 1) / officialSiteRefreshCycleDays
}

// RefreshOfficialSite brings the artist's stored official site in line with the catalog.
// An MBID the catalog does not know counts as no URL found, so the check is
// still recorded and the artist is not due again on every run.
func (uc *officialSiteRefreshUseCase) RefreshOfficialSite(ctx context.Context, artistID, mbid string) error {
	var url string
	rels, err := uc.siteCatalog.ListOfficialSiteRelations(ctx, mbid)
	switch {
	case err == nil:
		url = entity.SelectOfficialSite(*rels)
	case errors.Is(err, apperr.ErrNotFound):
		uc.logger.Warn(ctx, "catalog has no artist for the MBID; recording the official site check", analyticslog.Attrs(analyticslog.TopicCatalogSync,
			slog.String("artist_id", artistID),
			slog.String("mbid", mbid),
		)...)
	default:
		return fmt.Errorf("resolve official site url for artist %s: %w", artistID, err)
	}

	// report logs a changed site, once it is committed.
	report := func() {}
	err = uc.transactor.Run(ctx, LockArtist(artistID), func(ctx context.Context) error {
		artist, err := uc.artistRepo.Get(ctx, artistID)
		if err != nil {
			return fmt.Errorf("get artist %s: %w", artistID, err)
		}
		if artist.MBID != mbid {
			uc.logger.Info(ctx, "artist MBID changed during the official site check; leaving the artist due",
				slog.String("artist_id", artistID),
				slog.String("looked_up_mbid", mbid),
				slog.String("mbid", artist.MBID),
			)
			return nil
		}
		if url != "" {
			if report, err = uc.applyResolvedURL(ctx, artistID, url); err != nil {
				return err
			}
		}
		if err := uc.artistRepo.MarkOfficialSiteChecked(ctx, artistID, uc.clock()); err != nil {
			return fmt.Errorf("mark official site checked for artist %s: %w", artistID, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	report()
	return nil
}

// applyResolvedURL creates the artist's official site when none is stored, and
// replaces its URL when it differs from url and the catalog may replace it.
// The returned func logs the change; the caller calls it once the transaction
// is committed.
func (uc *officialSiteRefreshUseCase) applyResolvedURL(ctx context.Context, artistID, url string) (func(), error) {
	site, err := uc.artistRepo.GetOfficialSite(ctx, artistID)
	switch {
	case errors.Is(err, apperr.ErrNotFound):
		if err := uc.artistRepo.CreateOfficialSite(ctx, entity.NewOfficialSite(artistID, url, entity.OfficialSiteDecidedByCatalog)); err != nil {
			return nil, fmt.Errorf("create official site for artist %s: %w", artistID, err)
		}
		return func() { uc.logSiteChange(ctx, "official site created from catalog", artistID, "", url) }, nil
	case err != nil:
		return nil, fmt.Errorf("get official site for artist %s: %w", artistID, err)
	case site.URL == url, !site.ReplaceableBy(entity.OfficialSiteDecidedByCatalog):
		return func() {}, nil
	}

	if err := uc.artistRepo.UpdateOfficialSiteURL(ctx, artistID, url, entity.OfficialSiteDecidedByCatalog); err != nil {
		return nil, fmt.Errorf("update official site url for artist %s: %w", artistID, err)
	}
	return func() { uc.logSiteChange(ctx, "official site replaced from catalog", artistID, site.URL, url) }, nil
}

// logSiteChange logs a change of the artist's official site for the review of
// the catalog sync.
func (uc *officialSiteRefreshUseCase) logSiteChange(ctx context.Context, msg, artistID, oldURL, newURL string) {
	uc.logger.Info(ctx, msg, analyticslog.Attrs(analyticslog.TopicCatalogSync,
		slog.String("artist_id", artistID),
		slog.String("old_url", oldURL),
		slog.String("new_url", newURL),
	)...)
}

// RefreshDueOfficialSites refreshes one daily batch of due followed artists.
func (uc *officialSiteRefreshUseCase) RefreshDueOfficialSites(ctx context.Context) (*OfficialSiteRefreshSummary, error) {
	followed, err := uc.followRepo.ListAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("list followed artists: %w", err)
	}

	summary := &OfficialSiteRefreshSummary{
		Followed:  len(followed),
		BatchSize: officialSiteRefreshBatchSize(len(followed)),
	}
	if summary.BatchSize == 0 {
		return summary, nil
	}

	artists, err := uc.artistRepo.ListStaleOfficialSite(ctx, uc.clock(), officialSiteRefreshAge, summary.BatchSize)
	if err != nil {
		return nil, fmt.Errorf("list artists due for official site refresh: %w", err)
	}
	summary.Due = len(artists)

	var consecutiveFailures int
	for _, artist := range artists {
		if ctx.Err() != nil {
			break
		}

		summary.Attempted++
		if err := uc.RefreshOfficialSite(ctx, artist.ID, artist.MBID); err != nil {
			if ctx.Err() != nil {
				// Asked to stop: not a failure; the artist stays due.
				summary.Attempted--
				break
			}
			summary.Failed++
			consecutiveFailures++
			uc.logger.Error(ctx, "failed to refresh official site for artist", err,
				slog.String("artist_id", artist.ID),
				slog.String("artist_name", artist.Name),
			)
			if consecutiveFailures >= officialSiteRefreshMaxConsecutiveFailures {
				summary.CircuitBroken = true
				uc.logger.Error(ctx, "circuit breaker activated: stopping after consecutive failures", nil,
					slog.Int("consecutive_failures", consecutiveFailures),
				)
				break
			}
			continue
		}
		consecutiveFailures = 0
	}

	return summary, nil
}
