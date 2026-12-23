package usecase

import (
	"context"

	"github.com/liverty-music/backend/internal/entity"
)

// Lock names the one record a [Transactor] locks. Build it with one of the
// Lock functions; the zero value locks nothing and is refused.
type Lock struct {
	// Record is the kind of the record.
	Record LockedRecord
	// ID is the record's id.
	ID string
}

// LockedRecord is a kind of record that a [Transactor] can lock.
type LockedRecord int

const (
	// LockedSeries is a Series: every change an Organizer makes to a Series,
	// its Events, TicketSales, TicketStocks or Scanners locks it.
	LockedSeries LockedRecord = iota + 1
	// LockedUser is a User: every change of the User itself, its
	// IdentityVerifications, Follows and FollowPlan locks it.
	LockedUser
	// LockedOrganizer is an Organizer: every change of its status, its
	// settings or its Artists locks it.
	LockedOrganizer
	// LockedArtist is an Artist: every change of its OfficialSite locks it.
	LockedArtist
	// LockedConcertCandidate is a ConcertCandidate: every decision on it and
	// every update of it by the discovery locks it.
	LockedConcertCandidate
)

// LockSeries locks the Series id.
func LockSeries(id string) Lock { return Lock{Record: LockedSeries, ID: id} }

// LockUser locks the User id.
func LockUser(id entity.UserID) Lock { return Lock{Record: LockedUser, ID: string(id)} }

// LockOrganizer locks the Organizer id.
func LockOrganizer(id string) Lock { return Lock{Record: LockedOrganizer, ID: id} }

// LockArtist locks the Artist id.
func LockArtist(id string) Lock { return Lock{Record: LockedArtist, ID: id} }

// LockConcertCandidate locks the ConcertCandidate id.
func LockConcertCandidate(id string) Lock {
	return Lock{Record: LockedConcertCandidate, ID: id}
}

// Transactor runs a check and the writes that depend on it in one database
// transaction, one after the other with every other run that locks the same
// record.
type Transactor interface {
	// Run opens one transaction, locks the record lock names and runs fn. Every
	// repository call fn makes with the ctx it is given is part of the
	// transaction, so its writes take effect together, when fn succeeds, or not
	// at all, and what fn reads after the lock cannot be changed by another run
	// that locks the same record.
	//
	// The lock is the first one of the transaction, so fn may lock other rows
	// in the documented order (a TicketStock, its Checkouts, entries and
	// Orders, then the Event). fn runs its queries one at a time and must not
	// call another service: the lock and the connection are held until it
	// returns. Only [FollowPlanUseCase] calls one, the payment provider, so that
	// two Subscribes of a fan cannot start two subscriptions. A value read before Run is stale inside fn; read it again.
	//
	// # Possible errors
	//
	//   - NotFound: the record does not exist; fn does not run.
	//   - InvalidArgument: lock names no record; fn does not run.
	//   - Unavailable: the store cannot be reached, or a deadlock or
	//     serialization failure rolled the transaction back; try again.
	//   - Internal: database failure.
	//   - whatever fn returns, unchanged; the transaction rolls back.
	Run(ctx context.Context, lock Lock, fn func(ctx context.Context) error) error

	// Attempt runs fn, whose failure the caller does not pass on, in one
	// transaction, or in a savepoint of the transaction ctx is already in. What
	// a failing fn wrote is undone and the surrounding transaction can go on; a
	// failed query would otherwise end it too. fn must not call another service.
	//
	// # Possible errors
	//
	//   - fn's error, unchanged.
	//   - Unavailable: the store cannot be reached.
	//   - Internal: database failure.
	Attempt(ctx context.Context, fn func(ctx context.Context) error) error
}
