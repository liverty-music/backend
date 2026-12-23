package entity

import "time"

// Announcement is the record that something happened to an entity, made in the
// transaction of the change, as each of its receivers gets it. It is the input
// of the workflows that deliver it, stored as JSON: the function
// app.record_announcements writes it with these field names.
type Announcement struct {
	// ID identifies the announcement (UUIDv7). Every delivery of it, to every
	// receiver, carries the same id.
	ID string `json:"id"`
	// Subject is the event it announces, one of the Subject constants.
	Subject string `json:"subject"`
	// Time is when it was recorded, in microseconds.
	Time time.Time `json:"time"`
	// About is the id of the entity the announcement is about when the payload
	// does not name it; otherwise empty.
	About string `json:"about"`
	// Trace is the trace context (traceparent, tracestate) of the work that made
	// the change; empty when that work had none.
	Trace map[string]string `json:"trace"`
	// Position is its place, from 1, in the list it was recorded with. It is the
	// priority of its deliveries, so an announcement recorded alone does not wait
	// behind a long list.
	Position uint `json:"position"`
	// Payload is the changed entity as its entity/v1 message, or a list message
	// of one entity type, in binary protobuf.
	Payload []byte `json:"payload"`
}
