package usecase

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
)

// WorkflowDiscoverTicketSales is the registered name of
// [TicketSaleDiscoveryUseCase.RunDiscover].
const WorkflowDiscoverTicketSales = "discover-ticket-sales"

// TicketSaleSearchQueue is the queue of [WorkflowDiscoverTicketSales], in order
// of the artist: when several fans start tracking concerts of one artist at
// about the same time, the second run waits for the first and finds its search
// recorded, so the search is paid once. Its rate limiter lets at most
// TicketSaleSearchQueueStarts runs start in each TicketSaleSearchQueuePeriod,
// as [ConcertSearchQueue].
const (
	TicketSaleSearchQueue       = "ticket-sale-search"
	TicketSaleSearchQueueStarts = 8
	TicketSaleSearchQueuePeriod = time.Minute
)

const (
	// ticketSaleSearchTries and ticketSaleSearchRetryInterval bound the tries of
	// one search. Gemini bills a search that times out, so the tries are few;
	// the daily run searches again.
	ticketSaleSearchTries         = 3
	ticketSaleSearchRetryInterval = time.Minute
)

// TicketSaleDiscovery is the input of one run of [WorkflowDiscoverTicketSales].
type TicketSaleDiscovery struct {
	ArtistID string `json:"artist_id"`
}

// RunDiscoverOnTracking implements [TicketSaleDiscoveryUseCase].
func (uc *ticketSaleDiscoveryUseCase) RunDiscoverOnTracking(ctx context.Context, f Flow, requestID string, journey *entity.TicketJourney) error {
	if journey.Status != entity.TicketJourneyStatusTracking {
		return nil
	}
	performers, err := Step(ctx, f, "read the performers", func(ctx context.Context) ([]string, error) {
		concerts, err := uc.concertRepo.ListByIDs(ctx, []string{journey.EventID})
		if err != nil {
			return nil, err
		}
		var ids []string
		for _, performer := range entity.Performers(concerts) {
			ids = append(ids, performer.ID)
		}
		return ids, nil
	})
	if err != nil {
		return err
	}
	// Each performer has a run of its own, so a search that fails for one does
	// not keep the others from being searched.
	for _, id := range performers {
		err := f.Start(context.WithoutCancel(ctx), WorkflowDiscoverTicketSales,
			WorkflowDiscoverTicketSales+":"+requestID+":"+id, TicketSaleDiscovery{ArtistID: id},
			InOrderOn(TicketSaleSearchQueue, id), WithTimeout(DeliveryTimeout))
		if err != nil {
			return err
		}
	}
	return nil
}

// RunDiscover implements [TicketSaleDiscoveryUseCase]. The search and the
// storing of its answer are separate steps, so an answered search is not paid
// again when the worker stops between them.
func (uc *ticketSaleDiscoveryUseCase) RunDiscover(ctx context.Context, f Flow, in TicketSaleDiscovery) (struct{}, error) {
	artistID := in.ArtistID
	input, err := Step(ctx, f, "read what to search", func(ctx context.Context) (*entity.PublishedSaleSearchInput, error) {
		artist, err := uc.artistRepo.Get(ctx, artistID)
		if errors.Is(err, apperr.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return uc.whatToSearch(ctx, artist)
	})
	if err != nil || input == nil {
		return struct{}{}, err
	}
	search, err := Step(ctx, f, "search the sales", func(ctx context.Context) (artistSearch, error) {
		return uc.search(ctx, input, DiscoveryTriggerTracking)
	}, WithMaxTries(ticketSaleSearchTries), WithRetryInterval(ticketSaleSearchRetryInterval))
	if err != nil {
		return struct{}{}, searchFailure(DiscoveryTriggerTracking, err)
	}
	totalNew, err := Transaction(ctx, f, "store the sales", func(ctx context.Context) (int, error) {
		totalNew, err := uc.storeFound(ctx, search.Found, []slog.Attr{slog.String("artist_id", artistID)})
		if err != nil {
			return 0, err
		}
		return totalNew, uc.recordSearch(ctx, search, totalNew)
	})
	if err != nil {
		return struct{}{}, err
	}
	return Step(ctx, f, "report the search", func(ctx context.Context) (struct{}, error) {
		uc.reportSearch(ctx, artistID, DiscoveryTriggerTracking, nil, len(search.SeriesIDs), len(search.Found), totalNew)
		return struct{}{}, nil
	})
}
