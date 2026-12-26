package usecase

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// ListByPlace returns the discovered Concerts at the Venue holding the place
// id on the date. See [ConcertUseCase].
func (uc *concertUseCase) ListByPlace(ctx context.Context, placeID string, date time.Time) ([]*entity.Concert, error) {
	if placeID == "" {
		return nil, apperr.New(codes.InvalidArgument, "a place id is required")
	}
	if date.IsZero() {
		return nil, apperr.New(codes.InvalidArgument, "a local date is required")
	}
	venue, err := uc.venueRepo.GetByPlaceID(ctx, placeID)
	if errors.Is(err, apperr.ErrNotFound) {
		return []*entity.Concert{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get venue by place id: %w", err)
	}
	found, err := uc.concertRepo.FindEventsByVenueAndDate(ctx, []string{venue.ID}, []time.Time{date})
	if err != nil {
		return nil, fmt.Errorf("find events at the place: %w", err)
	}
	var ids []string
	for _, c := range found {
		// An event someone prepares, and an Organizer's one, cannot be named.
		if c.IsInCatalog() && c.Draft == nil && c.PublishState == nil {
			ids = append(ids, c.ID)
		}
	}
	if len(ids) == 0 {
		return []*entity.Concert{}, nil
	}
	concerts, err := uc.concertRepo.ListByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list concerts at the place: %w", err)
	}
	sortByStartTime(concerts)
	return concerts, nil
}

// sortByStartTime orders concerts earliest first, those without a start time
// last, keeping the order of equal ones.
func sortByStartTime(concerts []*entity.Concert) {
	slices.SortStableFunc(concerts, func(a, b *entity.Concert) int {
		switch {
		case a.StartTime == nil && b.StartTime == nil:
			return 0
		case a.StartTime == nil:
			return 1
		case b.StartTime == nil:
			return -1
		}
		return cmp.Or(cmp.Compare(a.StartTime.Hour, b.StartTime.Hour), cmp.Compare(a.StartTime.Minute, b.StartTime.Minute))
	})
}
