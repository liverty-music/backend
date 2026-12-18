package usecase

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
)

// TicketSaleDiscoveryUseCase selects the series of an artist that need a
// search for published ticket sales, calls the searcher once for the artist
// over those series, stores the results as discovered TicketSales, records the
// search; TicketSale.UpsertDiscovered announces TICKET_SALE.discovered for each
// new sale.
type TicketSaleDiscoveryUseCase interface {
	// DiscoverForArtist runs the discovery pipeline for one artist and
	// returns the number of new discovered sales. It returns 0 without
	// searching, storing or recording anything for an artist whose activity
	// has ended. trigger names what started the run and is reported on the
	// ticket_sale.search.completed signal.
	DiscoverForArtist(ctx context.Context, artist *entity.Artist, trigger DiscoveryTrigger) (int, error)
	// DiscoverOnTracking runs DiscoverForArtist, with the trigger tracking,
	// for each artist performing the concert of the journey's event, one at a
	// time, when the journey's status is Tracking. It succeeds without doing
	// anything for any other status and for an event that is not a concert.
	//
	// # Possible errors
	//
	//   - the error of the concert read or of the first artist whose
	//     discovery fails, so the caller can run it again; a series whose
	//     search was already recorded is not searched again.
	DiscoverOnTracking(ctx context.Context, journey *entity.TicketJourney) error
}

// DiscoveryTrigger names what started a DiscoverForArtist run, reported as the
// `trigger` of ticket_sale.search.completed.
type DiscoveryTrigger string

const (
	// DiscoveryTriggerDaily is the 21:00 job over followed artists.
	DiscoveryTriggerDaily DiscoveryTrigger = "daily"
	// DiscoveryTriggerTracking is DiscoverOnTracking: a fan set Tracking on a
	// concert of the artist.
	DiscoveryTriggerTracking DiscoveryTrigger = "tracking"
)

type ticketSaleDiscoveryUseCase struct {
	concertRepo    entity.ConcertRepository
	artistRepo     entity.ArtistRepository
	ticketSaleRepo entity.TicketSaleRepository
	searchRepo     entity.TicketSaleSearchRepository
	journeyRepo    entity.TicketJourneyRepository
	searcher       entity.TicketSaleSearcher
	analytics      AnalyticsClient
	clock          Clock
	logger         *logging.Logger
}

// Compile-time interface compliance check.
var _ TicketSaleDiscoveryUseCase = (*ticketSaleDiscoveryUseCase)(nil)

// NewTicketSaleDiscoveryUseCase wires the discovery use case. analytics may
// be nil; the search outcome is then not reported.
func NewTicketSaleDiscoveryUseCase(
	concertRepo entity.ConcertRepository,
	artistRepo entity.ArtistRepository,
	ticketSaleRepo entity.TicketSaleRepository,
	searchRepo entity.TicketSaleSearchRepository,
	journeyRepo entity.TicketJourneyRepository,
	searcher entity.TicketSaleSearcher,
	analytics AnalyticsClient,
	clock Clock,
	logger *logging.Logger,
) TicketSaleDiscoveryUseCase {
	return &ticketSaleDiscoveryUseCase{
		concertRepo:    concertRepo,
		artistRepo:     artistRepo,
		ticketSaleRepo: ticketSaleRepo,
		searchRepo:     searchRepo,
		journeyRepo:    journeyRepo,
		searcher:       searcher,
		analytics:      analytics,
		clock:          clock,
		logger:         logger,
	}
}

// DiscoverOnTracking implements [TicketSaleDiscoveryUseCase].
func (uc *ticketSaleDiscoveryUseCase) DiscoverOnTracking(ctx context.Context, journey *entity.TicketJourney) error {
	if journey.Status != entity.TicketJourneyStatusTracking {
		return nil
	}
	concerts, err := uc.concertRepo.ListByIDs(ctx, []string{journey.EventID})
	if err != nil {
		return err
	}
	for _, performer := range entity.Performers(concerts) {
		// The concert read does not say whether the artist's activity has
		// ended, which DiscoverForArtist checks, so read the artist itself.
		artist, err := uc.artistRepo.Get(ctx, performer.ID)
		if errors.Is(err, apperr.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if _, err := uc.DiscoverForArtist(ctx, artist, DiscoveryTriggerTracking); err != nil {
			return err
		}
	}
	return nil
}

// DiscoverForArtist implements [TicketSaleDiscoveryUseCase].
//
// Pipeline (at most ONE grounded search per artist):
//  1. Group the artist's upcoming concerts of series without an Organizer
//     into series refs (series_id, title, upcoming event dates). A
//     first-party Series sells only through its Organizer's own sales.
//  2. Keep the series that need a search, cheapest check first: a fan tracks
//     it, none of its sales is not yet over, and it was not searched in the
//     last 10 Japan-time dates.
//  3. Resolve the artist's official-site URL (the grounding seed).
//  4. Call TicketSaleSearcher.SearchPublishedSales ONCE for the kept series.
//  5. Store each returned sale (TicketSale.UpsertDiscovered announces the
//     newly created ones), then record the search of every kept series.
func (uc *ticketSaleDiscoveryUseCase) DiscoverForArtist(ctx context.Context, artist *entity.Artist, trigger DiscoveryTrigger) (int, error) {
	attrs := []slog.Attr{
		slog.String("artist_id", artist.ID),
		slog.String("artist_name", artist.Name),
	}
	if !artist.IsActive() {
		uc.logger.Info(ctx, "ticket_sale_discovery: skipping artist whose activity has ended", attrs...)
		return 0, nil
	}
	uc.logger.Info(ctx, "ticket_sale_discovery: starting for artist", attrs...)

	seriesRefs, err := uc.seriesToSearch(ctx, artist.ID, attrs)
	if err != nil || len(seriesRefs) == 0 {
		return 0, err
	}

	siteURL, err := uc.groundingSeed(ctx, artist.ID, attrs)
	if err != nil || siteURL == "" {
		return 0, err
	}

	searchedTime := uc.clock()
	found, err := uc.searcher.SearchPublishedSales(ctx, &entity.PublishedSaleSearchInput{
		ArtistID:        artist.ID,
		ArtistName:      artist.Name,
		OfficialSiteURL: siteURL,
		Series:          seriesRefs,
	})
	if err != nil {
		// Nothing is recorded, so the next daily run searches these series again.
		uc.logger.Error(ctx, "ticket_sale_discovery: searcher failed for artist", err, attrs...)
		uc.reportSearch(ctx, artist.ID, trigger, err, len(seriesRefs), 0, 0)
		return 0, searchFailure(trigger, err)
	}
	uc.logger.Info(ctx, "ticket_sale_discovery: searcher returned sales",
		append(attrs, slog.Int("series_count", len(seriesRefs)), slog.Int("count", len(found)))...)

	totalNew := uc.storeFound(ctx, found, attrs)

	uc.reportSearch(ctx, artist.ID, trigger, nil, len(seriesRefs), len(found), totalNew)

	if err := uc.searchRepo.Record(ctx, seriesIDsOf(seriesRefs), searchedTime); err != nil {
		return totalNew, err
	}

	uc.logger.Info(ctx, "ticket_sale_discovery: complete for artist",
		append(attrs, slog.Int("series_count", len(seriesRefs)), slog.Int("new_sales", totalNew))...)
	return totalNew, nil
}

// searchFailure is the error DiscoverForArtist returns for a failed search.
// The search is started by the delivery of a message when a fan starts
// tracking, and the router delivers a message again after a minute, as often
// as it takes, when its handler fails with Unavailable or DeadlineExceeded.
// Gemini bills a search whether or not its answer arrives in time, so a search
// that always times out would be paid every minute: that failure is returned
// as Internal text, which keeps the 3 tries of the router and the poison
// queue, and the daily run searches the series again. A failure of the
// database stays Unavailable and is delivered again later.
func searchFailure(trigger DiscoveryTrigger, err error) error {
	if trigger != DiscoveryTriggerTracking ||
		(!errors.Is(err, apperr.ErrUnavailable) && !errors.Is(err, apperr.ErrDeadlineExceeded)) {
		return err
	}
	return apperr.New(codes.Internal, "search the published ticket sales: "+err.Error())
}

// salesEventRef describes a concert as one event the searcher may name for a
// sale: its id, local date, the venue name as the event listed it (the name
// the official pages are likely to use, which the searcher matches against
// them), falling back to the Venue's name, and the Venue's admin area.
func salesEventRef(c *entity.Concert) *entity.SalesEventRef {
	ref := &entity.SalesEventRef{ID: c.ID, Date: c.LocalDate}
	if c.ListedVenueName != nil {
		ref.VenueName = *c.ListedVenueName
	}
	if c.Venue != nil {
		if ref.VenueName == "" {
			ref.VenueName = c.Venue.Name
		}
		if c.Venue.AdminArea != nil {
			ref.AdminArea = *c.Venue.AdminArea
		}
	}
	return ref
}

// seriesToSearch returns the artist's series that need a search now: the
// upcoming series without an Organizer (groupSalesSeries) that
// selectSeriesToSearch keeps. It logs why nothing is left when nothing is.
func (uc *ticketSaleDiscoveryUseCase) seriesToSearch(ctx context.Context, artistID string, attrs []slog.Attr) ([]*entity.SalesSeriesRef, error) {
	now := uc.clock()
	concerts, err := uc.concertRepo.ListUpcomingByArtist(ctx, artistID, now)
	if err != nil {
		return nil, err
	}
	seriesRefs := groupSalesSeries(concerts)
	if len(seriesRefs) == 0 {
		uc.logger.Info(ctx, "ticket_sale_discovery: no upcoming series for artist", attrs...)
		return nil, nil
	}
	seriesRefs, err = uc.selectSeriesToSearch(ctx, seriesRefs, now)
	if err != nil {
		return nil, err
	}
	if len(seriesRefs) == 0 {
		uc.logger.Info(ctx, "ticket_sale_discovery: no series needs a search", attrs...)
	}
	return seriesRefs, nil
}

// seriesIDsOf returns the series id of each ref, in order.
func seriesIDsOf(refs []*entity.SalesSeriesRef) []string {
	ids := make([]string, len(refs))
	for i, ref := range refs {
		ids[i] = ref.SeriesID
	}
	return ids
}

// groundingSeed returns the artist's official site URL, the seed the
// searcher grounds on, or "" when the artist is to be skipped. Without a
// usable official-site URL the searcher cannot ground, so the artist is
// skipped (benign) rather than a grounding call burnt on an empty seed. A
// missing row is NotFound, not an infra error; only genuine infra errors
// propagate (and let the job's circuit breaker handle systemic failures).
func (uc *ticketSaleDiscoveryUseCase) groundingSeed(ctx context.Context, artistID string, attrs []slog.Attr) (string, error) {
	site, err := uc.artistRepo.GetOfficialSite(ctx, artistID)
	if err != nil {
		if errors.Is(err, apperr.ErrNotFound) {
			uc.logger.Warn(ctx, "ticket_sale_discovery: no official site; skipping artist", attrs...)
			return "", nil
		}
		return "", err
	}
	if site.URL == "" {
		uc.logger.Warn(ctx, "ticket_sale_discovery: empty official site URL; skipping artist", attrs...)
	}
	return site.URL, nil
}

// storeFound stores each found sale (TicketSale.UpsertDiscovered announces a
// sale it creates) and returns how many are new. A sale that cannot be stored
// is logged and skipped; storing stops when ctx ends.
func (uc *ticketSaleDiscoveryUseCase) storeFound(ctx context.Context, found []*entity.DiscoveredTicketSale, attrs []slog.Attr) int {
	var totalNew int
	now := uc.clock()
	for _, sale := range found {
		if ctx.Err() != nil {
			break
		}
		_, outcome, err := uc.ticketSaleRepo.UpsertDiscovered(ctx, sale, now)
		if err != nil {
			uc.logger.Error(ctx, "ticket_sale_discovery: upsert failed", err,
				append(attrs, slog.String("series_id", sale.SeriesID),
					slog.String("sale_start", sale.SaleStartTime.Format(time.RFC3339)))...)
			continue
		}
		if outcome == entity.UpsertOutcomeInserted {
			totalNew++
		}
	}
	return totalNew
}

// groupSalesSeries groups upcoming concerts of series without an Organizer
// into series refs in first-seen order, collecting each series' upcoming event
// dates and the time zone its venues share. A first-party Series is left out: it sells only through its
// Organizer's own TicketSales.
func groupSalesSeries(concerts []*entity.Concert) []*entity.SalesSeriesRef {
	var refs []*entity.SalesSeriesRef
	bySeriesID := make(map[string]*entity.SalesSeriesRef)
	// zones holds the zones seen at each series' venues; a series whose
	// venues share one has it as its time zone.
	zones := make(map[string]map[string]struct{})
	for _, c := range concerts {
		if c.SeriesID == "" || c.Series == nil || !c.Series.IsSearchable() {
			continue
		}
		ref, ok := bySeriesID[c.SeriesID]
		if !ok {
			ref = &entity.SalesSeriesRef{SeriesID: c.SeriesID, Title: c.Series.Title}
			bySeriesID[c.SeriesID] = ref
			refs = append(refs, ref)
		}
		ref.EventDates = append(ref.EventDates, c.LocalDate)
		ref.Events = append(ref.Events, salesEventRef(c))
		if c.Venue != nil && c.Venue.TimeZone != nil {
			if zones[c.SeriesID] == nil {
				zones[c.SeriesID] = map[string]struct{}{}
			}
			zones[c.SeriesID][*c.Venue.TimeZone] = struct{}{}
		}
	}
	for _, ref := range refs {
		if seen := zones[ref.SeriesID]; len(seen) == 1 {
			for zone := range seen {
				ref.TimeZone = zone
			}
		}
	}
	return refs
}

// selectSeriesToSearch keeps the series that need a search, in this order:
// a fan tracks it, none of its stored sales is not yet over, and it was never
// searched or last searched at least 10 Japan-time dates ago.
func (uc *ticketSaleDiscoveryUseCase) selectSeriesToSearch(
	ctx context.Context,
	refs []*entity.SalesSeriesRef,
	now time.Time,
) ([]*entity.SalesSeriesRef, error) {
	kept := make([]*entity.SalesSeriesRef, 0, len(refs))
	for _, ref := range refs {
		trackers, err := uc.journeyRepo.ListUserIDsTrackingSeries(ctx, ref.SeriesID)
		if err != nil {
			return nil, err
		}
		if len(trackers) == 0 {
			continue
		}
		sales, err := uc.ticketSaleRepo.ListBySeries(ctx, ref.SeriesID)
		if err != nil {
			return nil, err
		}
		if hasSaleNotYetOver(sales, now) {
			continue
		}
		kept = append(kept, ref)
	}
	if len(kept) == 0 {
		return nil, nil
	}

	ids := make([]string, len(kept))
	for i, ref := range kept {
		ids[i] = ref.SeriesID
	}
	searches, err := uc.searchRepo.ListBySeries(ctx, ids)
	if err != nil {
		return nil, err
	}
	lastSearch := make(map[string]*entity.TicketSaleSearch, len(searches))
	for _, search := range searches {
		lastSearch[search.SeriesID] = search
	}

	out := kept[:0]
	for _, ref := range kept {
		if search, ok := lastSearch[ref.SeriesID]; ok && !search.DueAt(now) {
			continue
		}
		out = append(out, ref)
	}
	return out, nil
}

// hasSaleNotYetOver reports whether any sale is not yet over at now.
func hasSaleNotYetOver(sales []*entity.TicketSale, now time.Time) bool {
	for _, s := range sales {
		if s.IsNotYetOverAt(now) {
			return true
		}
	}
	return false
}

// Outcomes of the ticket_sale.search.completed signal.
const (
	ticketSaleSearchOutcomeFailed    = "failed"
	ticketSaleSearchOutcomeCompleted = "completed"
)

// reportSearch sends the ticket_sale.search.completed signal of one run that
// called the searcher; searchErr is the search's error, nil when it
// completed.
func (uc *ticketSaleDiscoveryUseCase) reportSearch(ctx context.Context, artistID string, trigger DiscoveryTrigger, searchErr error, seriesCount, returned, newCount int) {
	props := AnalyticsProperties{
		"artist_id":      artistID,
		"trigger":        string(trigger),
		"outcome":        ticketSaleSearchOutcomeCompleted,
		"series_count":   seriesCount,
		"returned_count": returned,
		"new_count":      newCount,
	}
	if searchErr != nil {
		props["outcome"] = ticketSaleSearchOutcomeFailed
		props["error_code"] = errorCode(searchErr)
	}
	sendSystemSignal(ctx, uc.analytics, uc.logger, EventTicketSaleSearchCompleted, uc.clock(), props)
}
