package rdb

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// eventIdentityConstraint is the exclusion constraint that keeps one concert
// one Event row (components/entity/event "Event identity is venue, date and
// start time").
const eventIdentityConstraint = "ex_events_identity"

// isIdentityViolation reports whether err is a second Event for one
// performance, refused by the database.
func isIdentityViolation(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return false
	}
	return pgErr.ConstraintName == eventIdentityConstraint
}
