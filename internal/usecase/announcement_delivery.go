package usecase

import (
	"context"
	"log/slog"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// WorkflowDeliverAnnouncement is the workflow that starts the receivers of one
// announcement. The function app.record_announcements records it, in the
// transaction of the announced change, so its name, its queue and its deadline
// ([DeliveryTimeout]) are also fixed there: a change here needs a migration.
const WorkflowDeliverAnnouncement = "deliver-announcement"

// The queues of the deliveries. They limit how many runs start, not how many
// are under way, because a run may wait up to an hour for its next try.
const (
	// AnnouncementQueue is the queue of deliver-announcement. It is apart from
	// the receivers' queues, so waiting receivers do not hold up the hand-out of
	// new announcements.
	AnnouncementQueue = "announcements"
	// AnnouncementQueueStarts is how many of its runs start in a second. With
	// the worker's 0.2 CPU and 5 connections, 5 a second here and on
	// [DeliveryQueue] slow a payment workflow by less than a second while a draw
	// of 20,000 is handed out; 10 a second slow it by 8 seconds (task 5.5 of the
	// OpenSpec change deliver-events-through-dbos).
	AnnouncementQueueStarts = 5

	// DeliveryQueue is the queue of the receivers that start a workflow or write
	// only the database.
	DeliveryQueue = "deliveries"
	// DeliveryQueueStarts is how many of its runs start in a second, measured
	// with [AnnouncementQueueStarts].
	DeliveryQueueStarts = 5

	// DeliveryQueuePeriod is the time in which [AnnouncementQueue] and
	// [DeliveryQueue] each start at most their number of runs. The two are read
	// once a second, and DBOS varies that by 5%, so a period just below it lets
	// every read start the full number: 4.9 a second measured, against 3.5 with a
	// period of one second.
	DeliveryQueuePeriod = 900 * time.Millisecond

	// AnalyticsQueue is the queue of the receivers that record in product
	// analytics.
	AnalyticsQueue = "analytics"
	// AnalyticsQueueStarts is how many of its runs start in a second.
	AnalyticsQueueStarts = 10

	// ArtistLookupQueue is the queue of the receivers that ask Wikidata or
	// fanart.tv about a new artist.
	ArtistLookupQueue = "artist-lookup"
	// ArtistLookupQueueStarts is how many of its runs start in a second.
	ArtistLookupQueueStarts = 1

	// SeriesImageQueue is the queue of the receiver that processes an uploaded
	// series image.
	SeriesImageQueue = "series-image"
	// SeriesImageQueueStarts is how many of its runs start in a minute.
	SeriesImageQueueStarts = 12
)

const (
	// DeliveryTimeout is how long an announcement, and each of its receivers,
	// is tried before it is reported for an admin.
	DeliveryTimeout = 7 * 24 * time.Hour
	// SeriesImageTimeout is the DeliveryTimeout of the processing of a series
	// image, whose cover a member waits for.
	SeriesImageTimeout = time.Hour
)

// ReceiverWorkflowPrefix starts the name of the workflow of every receiver.
const ReceiverWorkflowPrefix = "receive:"

// ReceiveFunc handles one announcement as the workflow f.
type ReceiveFunc func(ctx context.Context, f Flow, a entity.Announcement) error

// Receiver is one named reaction to one or more events. The table of all
// receivers is in internal/di/receivers.go.
type Receiver struct {
	// Name names the receiver; its runs are the workflow receive:<Name>.
	Name string
	// Subjects are the events it reacts to. A receiver about to be removed has
	// none, and still handles the runs already started.
	Subjects []string
	// Queue is the queue its runs wait on.
	Queue string
	// Timeout is how long one run is tried; zero means [DeliveryTimeout].
	Timeout time.Duration
	// Receive handles one announcement.
	Receive ReceiveFunc
}

// WorkflowName is the name of the workflow of r.
func (r Receiver) WorkflowName() string { return ReceiverWorkflowPrefix + r.Name }

// Run is the workflow of r.
func (r Receiver) Run(ctx context.Context, f Flow, a entity.Announcement) (struct{}, error) {
	return struct{}{}, r.Receive(ctx, f, a)
}

// ReceiveInStep handles an announcement with one call that is safe to repeat,
// such as the start of a workflow named after a business key.
func ReceiveInStep(handle func(context.Context, entity.Announcement) error) ReceiveFunc {
	return func(ctx context.Context, f Flow, a entity.Announcement) error {
		_, err := Step(ctx, f, "handle", func(ctx context.Context) (struct{}, error) { return struct{}{}, handle(ctx, a) })
		return err
	}
}

// ReceiveInTransaction handles an announcement that only writes the database,
// in one transaction with the record that it was handled.
func ReceiveInTransaction(handle func(context.Context, entity.Announcement) error) ReceiveFunc {
	return func(ctx context.Context, f Flow, a entity.Announcement) error {
		_, err := Transaction(ctx, f, "handle", func(ctx context.Context) (struct{}, error) { return struct{}{}, handle(ctx, a) })
		return err
	}
}

// AnnouncementDelivery hands each announcement to the receivers of its event.
type AnnouncementDelivery struct {
	bySubject map[string][]Receiver
}

// NewAnnouncementDelivery returns the delivery to receivers.
func NewAnnouncementDelivery(receivers []Receiver) *AnnouncementDelivery {
	bySubject := map[string][]Receiver{}
	for _, r := range receivers {
		for _, subject := range r.Subjects {
			bySubject[subject] = append(bySubject[subject], r)
		}
	}
	return &AnnouncementDelivery{bySubject: bySubject}
}

// receiverStart is what the delivery needs to start one receiver, recorded so
// that a resumed run starts the same ones.
type receiverStart struct {
	Workflow string        `json:"workflow"`
	Queue    string        `json:"queue"`
	Timeout  time.Duration `json:"timeout"`
}

// RunDeliver is the workflow deliver-announcement: it starts one workflow for
// each receiver of a's event, named receive:<receiver>:<announcement id>, and
// ends without waiting for them.
//
// During a release an API server may announce an event this worker does not know
// yet. The announcement then fails with Unavailable and is tried again until a
// worker that knows the event runs, so it never counts as delivered to nobody.
func (d *AnnouncementDelivery) RunDeliver(ctx context.Context, f Flow, a entity.Announcement) (struct{}, error) {
	starts, err := Step(ctx, f, "read the receivers", func(context.Context) ([]receiverStart, error) {
		receivers := d.bySubject[a.Subject]
		if len(receivers) == 0 {
			return nil, apperr.New(codes.Unavailable, "this worker knows no receiver of the event",
				slog.String("subject", a.Subject), slog.String("announcement_id", a.ID))
		}
		starts := make([]receiverStart, len(receivers))
		for i, r := range receivers {
			starts[i] = receiverStart{Workflow: r.WorkflowName(), Queue: r.Queue, Timeout: r.Timeout}
			if r.Timeout == 0 {
				starts[i].Timeout = DeliveryTimeout
			}
		}
		return starts, nil
	})
	if err != nil {
		return struct{}{}, err
	}
	for _, s := range starts {
		// A receiver outlives this run.
		if err := f.Start(context.WithoutCancel(ctx), s.Workflow, s.Workflow+":"+a.ID, a,
			WithTimeout(s.Timeout), WithQueue(s.Queue), WithPriority(a.Position)); err != nil {
			return struct{}{}, err
		}
	}
	return struct{}{}, nil
}
