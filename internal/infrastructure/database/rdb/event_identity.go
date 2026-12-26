package rdb

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// The constraints that keep one concert one Event row (components/entity/event
// "Event identity is venue, date and start time"): the exclusion constraint,
// and the unique index it replaces, which still stands until the migration that
// adds the constraint has run.
const (
	eventIdentityConstraint  = "ex_events_identity"
	eventNaturalKeyIndexName = "uq_events_natural_key"
)

// isIdentityViolation reports whether err is a second Event for one
// performance, refused by the database.
func isIdentityViolation(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return false
	}
	return pgErr.ConstraintName == eventIdentityConstraint || pgErr.ConstraintName == eventNaturalKeyIndexName
}
