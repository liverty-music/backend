package entity

import (
	"context"
	"time"
)

// ConcertSearchStatus represents the state of a concert search job.
type ConcertSearchStatus string

const (
	// ConcertSearchStatusPending indicates a search is currently in progress.
	ConcertSearchStatusPending ConcertSearchStatus = "pending"
	// ConcertSearchStatusCompleted indicates the search completed successfully.
	ConcertSearchStatusCompleted ConcertSearchStatus = "completed"
	// ConcertSearchStatusFailed indicates the search failed after all retries.
	ConcertSearchStatusFailed ConcertSearchStatus = "failed"
)

// ConcertSearch represents a record of when an artist's concerts were last searched
// via an external source (e.g., Gemini API).
type ConcertSearch struct {
	// ArtistID is the ID of the artist that was searched.
	ArtistID string
	// SearchTime is the timestamp of the most recent search.
	SearchTime time.Time
	// Status is the current state of the search job.
	Status ConcertSearchStatus
	// LastFindTime is the timestamp of the most recent search that discovered
	// at least one new concert. Zero means no discovery has ever been recorded.
	LastFindTime time.Time
}

// IsFresh reports whether this concert search represents a recently completed search
// that is still within the given TTL. Returns false if the status is not Completed.
func (sl *ConcertSearch) IsFresh(now time.Time, ttl time.Duration) bool {
	return sl.Status == ConcertSearchStatusCompleted && now.Sub(sl.SearchTime) < ttl
}

// IsPending reports whether this concert search represents an in-progress search
// that has not yet exceeded the given timeout. Returns false if the status is not Pending.
func (sl *ConcertSearch) IsPending(now time.Time, timeout time.Duration) bool {
	return sl.Status == ConcertSearchStatusPending && now.Sub(sl.SearchTime) < timeout
}

// WasRecentlyDiscovered reports whether a new concert was discovered for this
// artist within the given window. Returns false when no discovery has ever been
// recorded (LastFindTime is zero), so an artist that never yielded a concert is
// never skipped on this basis.
func (sl *ConcertSearch) WasRecentlyDiscovered(now time.Time, window time.Duration) bool {
	if sl.LastFindTime.IsZero() {
		return false
	}
	return now.Sub(sl.LastFindTime) < window
}

// DueTime is the time since when a search for the Artist is due: the latest of
// the search time, the moment a completed search stops being fresh (freshFor
// after the search time), the moment the pending timeout of a pending search has
// passed, and the moment the discovery window after the last find time has
// passed. A search is due at a moment when DueTime is not after it.
func (sl *ConcertSearch) DueTime(freshFor, pendingTimeout, discoveryWindow time.Duration) time.Time {
	due := sl.SearchTime
	later := func(t time.Time) {
		if t.After(due) {
			due = t
		}
	}
	switch sl.Status {
	case ConcertSearchStatusCompleted:
		later(sl.SearchTime.Add(freshFor))
	case ConcertSearchStatusPending:
		later(sl.SearchTime.Add(pendingTimeout))
	case ConcertSearchStatusFailed:
		// A failed search is due again at once.
	}
	if !sl.LastFindTime.IsZero() {
		later(sl.LastFindTime.Add(discoveryWindow))
	}
	return due
}

// ConcertSearchRepository defines the data access interface for concert searches.
type ConcertSearchRepository interface {
	// GetByArtistID retrieves the concert search for a specific artist.
	//
	// # Possible errors
	//
	//  - NotFound: If no concert search exists for the artist.
	GetByArtistID(ctx context.Context, artistID string) (*ConcertSearch, error)

	// ListByArtists returns the concert search of every given artist that has
	// one, in no guaranteed order. An artist never searched has no entry, and no
	// artists give an empty list.
	//
	// # Possible errors
	//
	//  - Internal: If the query fails.
	ListByArtists(ctx context.Context, artistIDs []string) ([]*ConcertSearch, error)

	// CountSince returns how many concert searches have a search time at or
	// after since, whatever their status and whatever started them.
	//
	// # Possible errors
	//
	//  - Internal: If the query fails.
	CountSince(ctx context.Context, since time.Time) (int, error)

	// Upsert creates or updates the concert search for an artist with the
	// given status, setting its search time to now, and returns that search
	// time.
	//
	// # Possible errors
	//
	//  - Internal: If the upsert fails.
	Upsert(ctx context.Context, artistID string, status ConcertSearchStatus) (time.Time, error)

	// UpdateStatus sets the status of the artist's concert search whose
	// search time is searchTime. When the artist has no concert search, or a
	// later search has replaced that one, it changes nothing and succeeds, so
	// a search that ends late cannot end its successor.
	//
	// # Possible errors
	//
	//  - Internal: If the update fails.
	UpdateStatus(ctx context.Context, artistID string, searchTime time.Time, status ConcertSearchStatus) error

	// MarkFound records that a search discovered at least one new concert by
	// setting the artist's last_find_time to the current time. It assumes the
	// row already exists (created by the pending Upsert before the search).
	//
	// # Possible errors
	//
	//  - Internal: If the update fails.
	MarkFound(ctx context.Context, artistID string) error

	// Delete removes the concert search for a specific artist.
	//
	// # Possible errors
	//
	//  - Internal: If the delete fails.
	Delete(ctx context.Context, artistID string) error
}
