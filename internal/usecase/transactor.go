package usecase

import (
	"context"
	"errors"
	"time"

	"github.com/liverty-music/backend/internal/entity"
)

// ErrNoFreeConnection is what a database call of an API server fails with,
// as Unavailable, when it got no connection for as long as a call waits for
// one while other calls held theirs: the server is busy. The database was not
// asked anything.
var ErrNoFreeConnection = errors.New("no database connection became free")

type mustFinishKey struct{}

// MustFinish returns the context of work that has to finish whether or not its
// caller is still there: it is not canceled with the call but ends after
// limit, and it waits for a database connection within that time instead of
// failing with [ErrNoFreeConnection] as a call would. Work that may be given up
// is detached without it, and keeps the limit of a call.
func MustFinish(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithValue(context.WithoutCancel(ctx), mustFinishKey{}, true), limit)
}

// HasToFinish reports whether ctx is one [MustFinish] returned, or a
// context derived from it.
func HasToFinish(ctx context.Context) bool {
	must, _ := ctx.Value(mustFinishKey{}).(bool)
	return must
}

// Transactor runs a check and the writes that depend on it in one database
// transaction, one after the other with every other run that locks the same
// record.
//
// Each Lock method opens one transaction, locks the one record its name and id
// name and runs fn. Every repository call fn makes with the ctx it is given is
// part of the transaction, so its writes take effect together, when fn
// succeeds, or not at all, and what fn reads after the lock cannot be changed by
// another run that locks the same record.
//
// The lock is the first one of the transaction, so fn may lock other rows in
// the documented order (a TicketStock, its Checkouts, entries and Orders, then
// the Event). fn runs its queries one at a time and must not call another
// service: the lock and the connection are held until it returns. Two call the
// payment provider under the User's lock: [FollowPlanUseCase], so that two
// Subscribes of a fan cannot start two subscriptions, and both it and
// [UserUseCase.RunApplyEmailChange] while they give the customer record the
// User's email, so that an earlier read cannot overwrite a later change. Each
// ends the call after 30 seconds: PostgreSQL ends a transaction whose process
// sends nothing for 60. A value
// read before the lock is stale inside fn; read it again.
//
// There is one method for each kind of record, not one that takes the kind, so
// that the code of a process shows which records it locks and its database role
// is granted no more.
//
// # Possible errors of the Lock methods
//
//   - NotFound: the record does not exist; fn does not run.
//   - InvalidArgument: the id is empty; fn does not run.
//   - Unavailable: the store cannot be reached, another transaction kept a
//     lock longer than an API server waits (5 seconds), or a deadlock or
//     serialization failure rolled the transaction back; try again.
//   - Internal: database failure.
//   - whatever fn returns, unchanged; the transaction rolls back.
type Transactor interface {
	// LockSeries locks the Series id: every change an Organizer makes to a
	// Series, its Events, TicketSales, TicketStocks or Scanners locks it.
	LockSeries(ctx context.Context, id string, fn func(ctx context.Context) error) error

	// LockUser locks the User id: every change of the User itself, its
	// IdentityVerifications, Follows and FollowPlan locks it.
	LockUser(ctx context.Context, id entity.UserID, fn func(ctx context.Context) error) error

	// LockOrganizer locks the Organizer id: every change of its status, its
	// settings or its Artists locks it.
	LockOrganizer(ctx context.Context, id string, fn func(ctx context.Context) error) error

	// LockArtist locks the Artist id: every change of its OfficialSite locks it.
	LockArtist(ctx context.Context, id string, fn func(ctx context.Context) error) error

	// LockConcertCandidate locks the ConcertCandidate id: every decision on it
	// and every update of it by the discovery locks it.
	LockConcertCandidate(ctx context.Context, id string, fn func(ctx context.Context) error) error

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
