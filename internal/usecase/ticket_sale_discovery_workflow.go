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
	// RequestID names what asked for the discovery: the id of the announcement
	// of the fan's status change.
	RequestID string `json:"request_id"`
	// ArtistIDs are the performers still to discover for. A run takes the first
	// and starts the run for the rest, so performers who share a Series are
	// searched one after the other and the second finds the search recorded.
	ArtistIDs []string `json:"artist_ids"`
}

// TicketSaleDiscoveryResult is how one run of [WorkflowDiscoverTicketSales]
// ended.
type TicketSaleDiscoveryResult struct {
	// SearchError is the text of the error that failed the search, empty when it
	// was answered or not needed.
	SearchError string `json:"search_error,omitempty"`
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
	return startDiscovery(ctx, f, TicketSaleDiscovery{RequestID: requestID, ArtistIDs: performers})
}

// startDiscovery starts the run for the first of in's artists, after the runs
// already started for that artist. It starts nothing when no artist is left.
func startDiscovery(ctx context.Context, f Flow, in TicketSaleDiscovery) error {
	if len(in.ArtistIDs) == 0 {
		return nil
	}
	return f.Start(context.WithoutCancel(ctx), WorkflowDiscoverTicketSales,
		WorkflowDiscoverTicketSales+":"+in.RequestID+":"+in.ArtistIDs[0], in,
		InOrderOn(TicketSaleSearchQueue, in.ArtistIDs[0]), WithTimeout(DeliveryTimeout))
}

// RunDiscover implements [TicketSaleDiscoveryUseCase]. The search and the
// storing of its answer are separate steps, so an answered search is not paid
// again when the worker stops between them. The run for the next performer
// starts also when reading or storing for this one fails; a run that stops, or
// that another execution owns, starts nothing, because it is taken up again.
func (uc *ticketSaleDiscoveryUseCase) RunDiscover(ctx context.Context, f Flow, in TicketSaleDiscovery) (TicketSaleDiscoveryResult, error) {
	if len(in.ArtistIDs) == 0 {
		return TicketSaleDiscoveryResult{}, nil
	}
	failure, err := uc.discoverOne(ctx, f, in.ArtistIDs[0])
	if err != nil && (ctx.Err() != nil || errors.Is(err, apperr.ErrAborted) || errors.Is(err, apperr.ErrCanceled)) {
		return TicketSaleDiscoveryResult{}, err
	}
	next := TicketSaleDiscovery{RequestID: in.RequestID, ArtistIDs: in.ArtistIDs[1:]}
	if err := errors.Join(err, startDiscovery(ctx, f, next)); err != nil {
		return TicketSaleDiscoveryResult{}, err
	}
	if failure != nil {
		return TicketSaleDiscoveryResult{SearchError: failure.Text}, nil
	}
	return TicketSaleDiscoveryResult{}, nil
}

// discoverOne makes the steps of RunDiscover for one artist and returns why its
// search failed, nil when it did not.
func (uc *ticketSaleDiscoveryUseCase) discoverOne(ctx context.Context, f Flow, artistID string) (*artistSearchFailure, error) {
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
		return nil, err
	}
	search, err := uc.searchWithTries(ctx, f, input)
	if err != nil {
		return nil, err
	}
	totalNew, kind := 0, ""
	if search.Failure != nil {
		kind = search.Failure.Kind
	} else {
		totalNew, err = Transaction(ctx, f, "store the sales", func(ctx context.Context) (int, error) {
			totalNew, err := uc.storeFound(ctx, search.Found, []slog.Attr{slog.String("artist_id", artistID)})
			if err != nil {
				return 0, err
			}
			return totalNew, uc.recordSearch(ctx, search, totalNew)
		})
		if err != nil {
			return nil, err
		}
	}
	_, err = Step(ctx, f, "report the search", func(ctx context.Context) (struct{}, error) {
		uc.reportSearch(ctx, artistID, DiscoveryTriggerTracking, kind, len(input.Series), len(search.Found), totalNew)
		return struct{}{}, nil
	})
	return search.Failure, err
}

// searchWithTries is the search step: a search that fails with Unavailable or
// DeadlineExceeded is made again, up to ticketSaleSearchTries times. The tries
// are counted in memory, so a restarted worker counts from one again.
func (uc *ticketSaleDiscoveryUseCase) searchWithTries(ctx context.Context, f Flow, input *entity.PublishedSaleSearchInput) (artistSearch, error) {
	tries := 0
	return Step(ctx, f, "search the sales", func(ctx context.Context) (artistSearch, error) {
		tries++
		search, err := uc.search(ctx, input)
		if err == nil {
			return search, nil
		}
		uc.logger.Warn(ctx, msgSaleSearchFailed, slog.String("artist_id", input.ArtistID),
			slog.String("artist_name", input.ArtistName), slog.Any("error", err))
		// A search cut off because the worker stops has not failed.
		if ctx.Err() != nil || (isTransient(err) && tries < ticketSaleSearchTries) {
			return artistSearch{}, err
		}
		return artistSearch{Failure: &artistSearchFailure{Kind: errorCode(err), Text: err.Error()}}, nil
	}, WithRetryInterval(ticketSaleSearchRetryInterval))
}
