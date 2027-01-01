package entity

import (
	"encoding/binary"
	"time"
	"uuid"
)

// NewID generates a new UUIDv7 string for use as a primary key.
//
// It is the single ID-minting site for the whole backend: repositories, use
// cases, and messaging all route through here so the UUID version and string
// format stay uniform. The standard-library uuid.NewV7 returns no error — it
// panics internally only if the process entropy source fails, which is treated
// as a non-recoverable runtime error.
func NewID() string {
	return uuid.NewV7().String()
}

// FirstIDAt returns the smallest id of [NewID]'s form that holds the
// millisecond of t: every id made at or after that millisecond is not below it,
// and every id made before it is. It bounds a query for the records registered
// since t by their ids.
func FirstIDAt(t time.Time) string {
	var id uuid.UUID
	var millis [8]byte
	binary.BigEndian.PutUint64(millis[:], uint64(max(t.UnixMilli(), 0)))
	// A UUIDv7 starts with the 48-bit Unix time in milliseconds, followed by
	// its version and variant; every other bit stays zero.
	copy(id[:6], millis[2:])
	id[6], id[8] = 0x70, 0x80
	return id.String()
}
