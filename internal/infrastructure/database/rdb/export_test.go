package rdb

import "github.com/liverty-music/backend/internal/entity"

// WaitForDatabase exposes waitForDatabase for testing with a fake clock.
var WaitForDatabase = waitForDatabase

// StartupBudget exposes startupBudget for testing.
const StartupBudget = startupBudget

// LockAndCheckEventRemoval and RemoveEvents expose the shared event removal
// steps so a test can run another transaction between them.
var (
	LockAndCheckEventRemoval = lockAndCheckEventRemoval
	RemoveEvents             = removeEvents
)

// ApplyTransitionOfLotteryEntry exposes applyTransition for the entry state.
var ApplyTransitionOfLotteryEntry = applyTransition[entity.LotteryEntryState]

// LotteryEntryLoseQuery is the query ApplyTransitionOfLotteryEntry is used with.
const LotteryEntryLoseQuery = lotteryEntryLoseQuery

// The publish-state SQL fragments, exposed for their parity tests.
const (
	FanVisibleCondition      = fanVisibleCondition
	CatalogEventCondition    = catalogEventCondition
	SeriesPublishStateColumn = seriesPublishStateColumn
)

// SaleInstant is the instant Go reads a stored sale time as.
var SaleInstant = saleInstant

// SaleEndInstantSQL is the SQL for the instant a sale ends.
const SaleEndInstantSQL = saleEndInstant

// SetChunkSize sets the number of artists one transaction of a first import
// writes, so that a test can make a small import span several transactions.
func (r *CatalogArtistRepository) SetChunkSize(n int) { r.chunkSize = n }

// ToAppErr exposes toAppErr for its mapping test.
var ToAppErr = toAppErr

// WithConnectionParameter sets a PostgreSQL setting of every connection, for
// tests that need a shorter limit than production's.
func WithConnectionParameter(name, value string) PoolOption {
	return func(o *poolOptions) { o.parameters[name] = value }
}

// BoundEntryCreation is boundEntryCreation.
var BoundEntryCreation = boundEntryCreation

// ListSimilarArtistsQuery is exposed for the test of its plan.
const ListSimilarArtistsQuery = listSimilarArtistsQuery

// CountArtistsRegisteredSinceQuery is the query of
// ArtistRepository.CountRegisteredSince, for its plan.
const CountArtistsRegisteredSinceQuery = countArtistsRegisteredSinceQuery
