package usecase

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// ListMergeTargets returns the Concerts the given one may be the same as. See
// [ConcertUseCase].
func (uc *concertUseCase) ListMergeTargets(ctx context.Context, eventID string) ([]*entity.Concert, error) {
	if eventID == "" {
		return nil, apperr.New(codes.InvalidArgument, "event id must not be empty")
	}
	own, err := uc.concertRepo.ListByIDs(ctx, []string{eventID})
	if err != nil {
		return nil, fmt.Errorf("get concert %q: %w", eventID, err)
	}
	if len(own) == 0 {
		return nil, apperr.New(codes.NotFound, "no concert has the id", slog.String("event_id", eventID))
	}
	concert := own[0]
	dates := []time.Time{concert.LocalDate}

	found, err := uc.concertRepo.FindEventsByVenueAndDate(ctx, []string{concert.VenueID}, dates)
	if err != nil {
		return nil, fmt.Errorf("find events at the venue: %w", err)
	}
	for _, artistID := range concert.ArtistIDs() {
		byArtist, err := uc.concertRepo.FindEventsByArtistAndDate(ctx, artistID, dates)
		if err != nil {
			return nil, fmt.Errorf("find events of artist %q: %w", artistID, err)
		}
		found = append(found, byArtist...)
	}

	seen := map[string]bool{eventID: true}
	var ids []string
	for _, c := range found {
		if c.IsInCatalog() && !seen[c.ID] {
			seen[c.ID] = true
			ids = append(ids, c.ID)
		}
	}
	if len(ids) == 0 {
		return []*entity.Concert{}, nil
	}
	targets, err := uc.concertRepo.ListByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list merge targets: %w", err)
	}
	sortByStartTime(targets)
	return targets, nil
}

// Merge merges the source Concert into the target. See [ConcertUseCase].
func (uc *concertUseCase) Merge(ctx context.Context, sourceID, targetID string) error {
	if sourceID == "" || targetID == "" {
		return apperr.New(codes.InvalidArgument, "both the concert to remove and the one to keep are required")
	}
	if err := uc.concertRepo.Merge(ctx, sourceID, targetID); err != nil {
		return fmt.Errorf("merge concert %q into %q: %w", sourceID, targetID, err)
	}
	return nil
}
