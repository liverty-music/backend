package event

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/api"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"google.golang.org/protobuf/proto"
)

// AnalyticsConsumer status labels emitted to
// AnalyticsConsumerMetrics.RecordMessage. Centralised so the metric
// cardinality matches the documented Prometheus contract.
const (
	statusForwarded          = "forwarded"
	statusSkippedNilClient   = "skipped_nil_client"
	statusSkippedEmptyUserID = "skipped_empty_user_id"
	statusSkippedParseError  = "skipped_parse_error"
	statusEnqueueError       = "enqueue_error"
	statusReadError          = "read_error"
)

// AnalyticsConsumer forwards backend-published domain events to the
// product-analytics destination via usecase.AnalyticsClient.
//
// Each event it receives has a dedicated Handle*
// method that decodes the announcement (the entity it carries), derives the
// catalogue AnalyticsEventName, sanitises properties per the PII policy
// documented in specification/docs/analytics/event-catalog.md, and
// hands the event to AnalyticsClient.Capture with the announcement id as the
// event UUID and the time the fact happened, truncated to milliseconds, as
// the event time. That time is the entity's own (an Order's pay time, a
// Ticket's admit time, a User's last login time, a Notification's deliver
// time) or, for an entity that has none, the time the announcement was
// recorded, in the transaction of the change. A repeated delivery is
// therefore handed off with the same UUID and time, which PostHog stores
// once. Values not on the entity are read by id: the event of an Order's
// TicketStock, and the Order of a LotteryEntry or a Checkout. A previous
// hype level or journey status is not sent: it is the fan's previous signal.
// The underlying client is non-blocking and absorbs transient PostHog
// failures internally.
//
// If client is nil — the local-development convention used when the
// PostHog project API key is not configured — every Handle method
// logs a warning and acknowledges without forwarding.
//
// metrics is required and MUST NOT be nil; the DI graph constructs a
// no-op-meter implementation when telemetry is disabled.
type AnalyticsConsumer struct {
	client               usecase.AnalyticsClient
	metrics              usecase.AnalyticsConsumerMetrics
	orders               orderReader
	stocks               ticketStockReader
	internalEmailDomains []string
	logger               *logging.Logger
}

// orderReader reads the Order of a LotteryEntry or a Checkout (Order.Get).
type orderReader interface {
	Get(ctx context.Context, id entity.OrderID) (*entity.Order, error)
}

// NewAnalyticsConsumer constructs an AnalyticsConsumer. Passing a nil
// client puts the consumer into log-and-skip mode. internalEmailDomains are the
// domains whose Users are ours, team members and automated tests.
func NewAnalyticsConsumer(
	client usecase.AnalyticsClient,
	metrics usecase.AnalyticsConsumerMetrics,
	orders orderReader,
	stocks ticketStockReader,
	internalEmailDomains []string,
	logger *logging.Logger,
) *AnalyticsConsumer {
	return &AnalyticsConsumer{
		client: client, metrics: metrics, orders: orders, stocks: stocks,
		internalEmailDomains: internalEmailDomains, logger: logger,
	}
}

// HandleUserCreated forwards the USER.created subject as the
// catalogue event usecase.EventUserCreated. Properties: signup_month (the
// UTC month of the creation, YYYY-MM) — locale and home_region are absent at
// user-creation time and added by later catalogue events.
//
// It also marks the person of a User with an internal email domain as internal,
// so that analyses leave them out. The address itself is never forwarded.
func (c *AnalyticsConsumer) HandleUserCreated(ctx context.Context, a entity.Announcement) error {
	return c.forward(ctx, a, entity.SubjectUserCreated, usecase.EventUserCreated, func() (fact, error) {
		return decodeFact(a, func(u *entityv1.User) (fact, error) {
			return fact{
				distinctID: u.GetId().GetValue(), at: a.Time,
				props:          usecase.AnalyticsProperties{"signup_month": a.Time.UTC().Format("2006-01")},
				internalPerson: c.isInternalEmail(u.GetEmail().GetValue()),
			}, nil
		})
	})
}

// isInternalEmail reports whether email is an address at one of the internal
// domains. A subdomain is a domain of its own.
func (c *AnalyticsConsumer) isInternalEmail(email string) bool {
	at := strings.LastIndex(email, "@")
	domain := email[at+1:]
	return at >= 0 && slices.ContainsFunc(c.internalEmailDomains, func(internal string) bool {
		return strings.EqualFold(domain, internal)
	})
}

// HandleUserSignedIn forwards the USER.signed_in subject as the
// catalogue event usecase.EventUserSignedIn at the User's last login time.
// The subject is announced once per user-initiated sign-in (Zitadel
// session.user.checked), never on a token refresh, so this event is a
// returning/active-user signal. No properties are attached: the distinct_id
// (platform UserID) is the whole payload, and no PII (email, sub) is ever
// forwarded.
func (c *AnalyticsConsumer) HandleUserSignedIn(ctx context.Context, a entity.Announcement) error {
	return c.forward(ctx, a, entity.SubjectUserSignedIn, usecase.EventUserSignedIn, func() (fact, error) {
		return decodeFact(a, func(u *entityv1.User) (fact, error) {
			return fact{distinctID: u.GetId().GetValue(), at: u.GetLastLoginTime().AsTime(), props: usecase.AnalyticsProperties{}}, nil
		})
	})
}

// HandleFollowCreated forwards the FOLLOW.created subject as the
// catalogue event usecase.EventFollowCreated. Properties:
// artist_id (the optional `source` property is FE-only).
func (c *AnalyticsConsumer) HandleFollowCreated(ctx context.Context, a entity.Announcement) error {
	return c.forward(ctx, a, entity.SubjectFollowCreated, usecase.EventFollowCreated, func() (fact, error) {
		return decodeFact(a, func(f *entityv1.Follow) (fact, error) {
			return followFact(f.GetUserId().GetValue(), f.GetArtistId().GetValue(), a.Time), nil
		})
	})
}

// HandleFollowRemoved forwards the FOLLOW.removed subject as the
// catalogue event usecase.EventFollowRemoved. Properties: artist_id.
func (c *AnalyticsConsumer) HandleFollowRemoved(ctx context.Context, a entity.Announcement) error {
	return c.forward(ctx, a, entity.SubjectFollowRemoved, usecase.EventFollowRemoved, func() (fact, error) {
		return decodeFact(a, func(f *entityv1.Follow) (fact, error) {
			return followFact(f.GetUserId().GetValue(), f.GetArtistId().GetValue(), a.Time), nil
		})
	})
}

func followFact(userID, artistID string, at time.Time) fact {
	return fact{distinctID: userID, at: at, props: usecase.AnalyticsProperties{"artist_id": artistID}}
}

// HandlePushSubscriptionSubscribed forwards the PUSH_SUBSCRIPTION.subscribed
// subject as the catalogue event usecase.EventPushSubscriptionSubscribed.
// Properties: device_type (the device family of the push endpoint; the
// endpoint itself is never forwarded).
func (c *AnalyticsConsumer) HandlePushSubscriptionSubscribed(ctx context.Context, a entity.Announcement) error {
	return c.forward(ctx, a, entity.SubjectPushSubscriptionSubscribed, usecase.EventPushSubscriptionSubscribed, func() (fact, error) {
		return decodeFact(a, func(p *entityv1.PushSubscription) (fact, error) {
			return deviceFact(p.GetUserId().GetValue(), pb.DeviceFamilyFromProto(p.GetDeviceFamily()), a.Time), nil
		})
	})
}

// HandlePushSubscriptionUnsubscribed forwards the
// PUSH_SUBSCRIPTION.unsubscribed subject as the catalogue event
// usecase.EventPushSubscriptionUnsubscribed.
// Properties: device_type. Only user-initiated unsubscriptions emit this
// event; the auto-cleanup path on 410 Gone does not.
func (c *AnalyticsConsumer) HandlePushSubscriptionUnsubscribed(ctx context.Context, a entity.Announcement) error {
	return c.forward(ctx, a, entity.SubjectPushSubscriptionUnsubscribed, usecase.EventPushSubscriptionUnsubscribed, func() (fact, error) {
		return decodeFact(a, func(p *entityv1.PushSubscription) (fact, error) {
			return deviceFact(p.GetUserId().GetValue(), pb.DeviceFamilyFromProto(p.GetDeviceFamily()), a.Time), nil
		})
	})
}

func deviceFact(userID, deviceType string, at time.Time) fact {
	return fact{distinctID: userID, at: at, props: usecase.AnalyticsProperties{"device_type": deviceType}}
}

// HandleTicketJourneyStatusChanged forwards the TICKET_JOURNEY.status_changed
// subject as the catalogue event usecase.EventTicketJourneyStatusChanged.
// Properties: event_id, to_status, set_by (fan, platform or inference). The
// status before the change is the to_status of the fan's previous signal for
// the event.
func (c *AnalyticsConsumer) HandleTicketJourneyStatusChanged(ctx context.Context, a entity.Announcement) error {
	return c.forward(ctx, a, entity.SubjectTicketJourneyStatusChanged, usecase.EventTicketJourneyStatusChanged, func() (fact, error) {
		return decodeFact(a, func(j *entityv1.TicketJourney) (fact, error) {
			props := usecase.AnalyticsProperties{
				"event_id":  j.GetEventId().GetValue(),
				"to_status": pb.TicketJourneyStatusFromProto[j.GetStatus()].String(),
			}
			withSetBy(props, string(pb.TicketJourneySetByFromProto[j.GetStatusSetBy()]))
			return fact{distinctID: j.GetUserId().GetValue(), at: a.Time, props: props}, nil
		})
	})
}

// withSetBy adds set_by to props. An announcement recorded before who set the
// value was stored carries none, and gets no set_by.
func withSetBy(props usecase.AnalyticsProperties, setBy string) {
	if setBy != "" {
		props["set_by"] = setBy
	}
}

// HandleOrganizerActivated forwards the ORGANIZER.activated subject as
// the catalogue event usecase.EventOrganizerActivated. It is an admin-actor / group
// event keyed on organizer_id in PostHog; the organizer_id UUID is used as
// the PostHog distinct id. Properties: organizer_id.
func (c *AnalyticsConsumer) HandleOrganizerActivated(ctx context.Context, a entity.Announcement) error {
	return c.forward(ctx, a, entity.SubjectOrganizerActivated, usecase.EventOrganizerActivated, func() (fact, error) {
		created := func(organizerID string, at time.Time) fact {
			return fact{distinctID: organizerID, at: at, props: usecase.AnalyticsProperties{"organizer_id": organizerID}}
		}
		return decodeFact(a, func(o *entityv1.Organizer) (fact, error) {
			return created(o.GetId().GetValue(), a.Time), nil
		})
	})
}

// HandleArtistRepresented forwards the ARTIST.represented subject as
// the catalogue event usecase.EventArtistRepresented,
// keyed on organizer_id as the distinct id. Properties: organizer_id,
// artist_id.
func (c *AnalyticsConsumer) HandleArtistRepresented(ctx context.Context, a entity.Announcement) error {
	return c.forward(ctx, a, entity.SubjectArtistRepresented, usecase.EventArtistRepresented, func() (fact, error) {
		associated := func(organizerID, artistID string, at time.Time) fact {
			return fact{distinctID: organizerID, at: at, props: usecase.AnalyticsProperties{"organizer_id": organizerID, "artist_id": artistID}}
		}
		return decodeFact(a, func(artist *entityv1.Artist) (fact, error) {
			return associated(artist.GetOrganizerId().GetValue(), artist.GetId().GetValue(), a.Time), nil
		})
	})
}

// HandleFollowHypeChanged forwards the FOLLOW.hype_changed subject as
// the catalogue event usecase.EventFollowHypeChanged. Properties: artist_id,
// hype (the level set), set_by (fan or inference).
func (c *AnalyticsConsumer) HandleFollowHypeChanged(ctx context.Context, a entity.Announcement) error {
	return c.forward(ctx, a, entity.SubjectFollowHypeChanged, usecase.EventFollowHypeChanged, func() (fact, error) {
		return decodeFact(a, func(f *entityv1.Follow) (fact, error) {
			props := usecase.AnalyticsProperties{"artist_id": f.GetArtistId().GetValue(), "hype": string(pb.HypeFromProto[f.GetHype()])}
			withSetBy(props, string(pb.HypeSetByFromProto[f.GetHypeSetBy()]))
			return fact{distinctID: f.GetUserId().GetValue(), at: a.Time, props: props}, nil
		})
	})
}

// HandleFollowPlanChanged forwards the FOLLOW_PLAN.changed subject as the
// catalogue event usecase.EventFollowPlanChanged, for the fan the announcement is
// about. Properties: tier, status, next_tier (when a change is scheduled).
// Nothing else of the FollowPlan is forwarded.
func (c *AnalyticsConsumer) HandleFollowPlanChanged(ctx context.Context, a entity.Announcement) error {
	return c.forward(ctx, a, entity.SubjectFollowPlanChanged, usecase.EventFollowPlanChanged, func() (fact, error) {
		return decodeFact(a, func(p *entityv1.FollowPlan) (fact, error) {
			props := usecase.AnalyticsProperties{
				"tier":   string(pb.FollowPlanTierFromProto[p.GetTier()]),
				"status": string(pb.FollowPlanStatusFromProto[p.GetStatus()]),
			}
			if next, ok := pb.FollowPlanTierFromProto[p.GetNextTier()]; ok {
				props["next_tier"] = string(next)
			}
			return fact{distinctID: a.About, at: a.Time, props: props}, nil
		})
	})
}

// HandleOrderPaid forwards the ORDER.paid subject as the catalogue event
// usecase.EventOrderPaid at the Order's pay time. Properties: order_id,
// event_id (of the Order's TicketStock), ticket_count, amount, currency,
// source ("lottery_entry", "checkout" or "resale_entry"), and exactly the
// source's id as lottery_entry_id, checkout_id or resale_entry_id.
func (c *AnalyticsConsumer) HandleOrderPaid(ctx context.Context, a entity.Announcement) error {
	return c.forward(ctx, a, entity.SubjectOrderPaid, usecase.EventOrderPaid, func() (fact, error) {
		return decodeFact(a, func(o *entityv1.Order) (fact, error) {
			stock, err := c.stocks.Get(ctx, entity.TicketStockID(o.GetTicketStockId().GetValue()), time.Now())
			if err != nil {
				return fact{}, fmt.Errorf("read the TicketStock of order %s: %w", o.GetId().GetValue(), err)
			}
			return orderPaidFact(entity.OrderPaidData{
				OrderID: o.GetId().GetValue(), UserID: o.GetUserId().GetValue(), EventID: stock.EventID,
				TicketCount: int(o.GetTicketCount()), Amount: o.GetAmount(), Currency: o.GetCurrency(),
				LotteryEntryID: o.GetLotteryEntryId().GetValue(), CheckoutID: o.GetCheckoutId().GetValue(),
				ResaleEntryID: o.GetResaleEntryId().GetValue(),
				PayTime:       o.GetPayTime().AsTime(),
			}), nil
		})
	})
}

func orderPaidFact(data entity.OrderPaidData) fact {
	props := usecase.AnalyticsProperties{
		"order_id":     data.OrderID,
		"event_id":     data.EventID,
		"ticket_count": data.TicketCount,
		"amount":       data.Amount,
		"currency":     data.Currency,
	}
	source := data.Source()
	switch source {
	case entity.OrderSourceLotteryEntry:
		props["lottery_entry_id"] = data.LotteryEntryID
	case entity.OrderSourceCheckout:
		props["checkout_id"] = data.CheckoutID
	case entity.OrderSourceResaleEntry:
		props["resale_entry_id"] = data.ResaleEntryID
	default:
		return fact{distinctID: data.UserID, at: data.PayTime, props: props}
	}
	props["source"] = source.String()
	return fact{distinctID: data.UserID, at: data.PayTime, props: props}
}

// HandleLotteryEntryResult forwards the LOTTERY_ENTRY.won and
// LOTTERY_ENTRY.lost subjects as the catalogue events
// usecase.EventLotteryEntryWon and usecase.EventLotteryEntryLost, told apart
// by the subject, at the time the result was announced. Properties:
// lottery_entry_id, ticket_sale_id, ticket_stock_id, result, capture_failed.
// The fan and the TicketStock are the entry's Order's. A message under
// another subject is not a result and fails as unparsable.
func (c *AnalyticsConsumer) HandleLotteryEntryResult(ctx context.Context, a entity.Announcement) error {
	subject := a.Subject
	event, result := usecase.EventLotteryEntryWon, "won"
	switch subject {
	case entity.SubjectLotteryEntryWon:
	case entity.SubjectLotteryEntryLost:
		event, result = usecase.EventLotteryEntryLost, "lost"
	default:
		return c.forward(ctx, a, subject, event, func() (fact, error) {
			return fact{}, fmt.Errorf("not a lottery entry result: %q", subject)
		})
	}
	return c.forward(ctx, a, subject, event, func() (fact, error) {
		return decodeFact(a, func(e *entityv1.LotteryEntry) (fact, error) {
			order, err := c.orders.Get(ctx, entity.OrderID(e.GetOrderId().GetValue()))
			if err != nil {
				return fact{}, fmt.Errorf("read the Order of lottery entry %s: %w", e.GetId().GetValue(), err)
			}
			return drawnFact(lotteryEntryDrawn{
				LotteryEntryID: e.GetId().GetValue(), UserID: string(order.UserID), TicketSaleID: e.GetTicketSaleId().GetValue(),
				TicketStockID: string(order.TicketStockID), Result: result,
				CaptureFailed: e.GetLostReason() == entityv1.LotteryEntryLostReason_LOTTERY_ENTRY_LOST_REASON_CARD_NOT_CHARGED,
				DrawTime:      a.Time,
			}), nil
		})
	})
}

func drawnFact(d lotteryEntryDrawn) fact {
	return fact{distinctID: d.UserID, at: d.DrawTime, props: usecase.AnalyticsProperties{
		"lottery_entry_id": d.LotteryEntryID,
		"ticket_sale_id":   d.TicketSaleID,
		"ticket_stock_id":  d.TicketStockID,
		"result":           d.Result,
		"capture_failed":   d.CaptureFailed,
	}}
}

// HandleCheckoutExpired forwards the CHECKOUT.expired subject as
// the catalogue event usecase.EventCheckoutExpired at the hold's expiry.
// Properties: checkout_id, ticket_stock_id, ticket_count. The fan, the
// TicketStock and the count are the Checkout's Order's.
func (c *AnalyticsConsumer) HandleCheckoutExpired(ctx context.Context, a entity.Announcement) error {
	return c.forward(ctx, a, entity.SubjectCheckoutExpired, usecase.EventCheckoutExpired, func() (fact, error) {
		return decodeFact(a, func(co *entityv1.Checkout) (fact, error) {
			order, err := c.orders.Get(ctx, entity.OrderID(co.GetOrderId().GetValue()))
			if err != nil {
				return fact{}, fmt.Errorf("read the Order of checkout %s: %w", co.GetId().GetValue(), err)
			}
			return expiredFact(checkoutExpired{
				CheckoutID: co.GetId().GetValue(), UserID: string(order.UserID), TicketStockID: string(order.TicketStockID),
				TicketCount: order.TicketCount, HoldExpireTime: co.GetHoldExpireTime().AsTime(),
			}), nil
		})
	})
}

func expiredFact(d checkoutExpired) fact {
	return fact{distinctID: d.UserID, at: d.HoldExpireTime, props: usecase.AnalyticsProperties{
		"checkout_id":     d.CheckoutID,
		"ticket_stock_id": d.TicketStockID,
		"ticket_count":    d.TicketCount,
	}}
}

// HandleTicketAdmitted forwards the TICKET.admitted subject as the
// catalogue event usecase.EventTicketAdmitted at the admit time. Properties:
// ticket_id, event_id.
func (c *AnalyticsConsumer) HandleTicketAdmitted(ctx context.Context, a entity.Announcement) error {
	return c.forward(ctx, a, entity.SubjectTicketAdmitted, usecase.EventTicketAdmitted, func() (fact, error) {
		admitted := func(userID, ticketID, eventID string, at time.Time) fact {
			return fact{distinctID: userID, at: at, props: usecase.AnalyticsProperties{"ticket_id": ticketID, "event_id": eventID}}
		}
		return decodeFact(a, func(tk *entityv1.Ticket) (fact, error) {
			return admitted(tk.GetUserId().GetValue(), tk.GetId().GetValue(), tk.GetEventId().GetValue(), tk.GetAdmitTime().AsTime()), nil
		})
	})
}

// fact is what a handler reads from its event data: who it is about, when it
// happened, the event properties, and whether that person is one of ours.
type fact struct {
	distinctID     string
	at             time.Time
	props          usecase.AnalyticsProperties
	internalPerson bool
}

// decodeFact reads the fact of a from its protobuf entity P.
func decodeFact[P any, PP interface {
	*P
	proto.Message
}](a entity.Announcement, fromProto func(PP) (fact, error)) (fact, error) {
	payload := PP(new(P))
	if err := parsePayload(a, payload); err != nil {
		return fact{}, err
	}
	return fromProto(payload)
}

// forward is the shared body of every handler: it reads the fact of the
// message with read, and captures the event with the announcement id as its
// UUID and the fact's time, truncated to milliseconds, as its time.
//
// A message without a distinct id is skipped (statusSkippedEmptyUserID). A
// message that carries no fact time (an entity without its own time, or an
// announcement without a time) is skipped and acknowledged
// (statusSkippedParseError): redelivering it would never add the time, and
// the delivery time is not when the fact happened.
func (c *AnalyticsConsumer) forward(
	ctx context.Context,
	a entity.Announcement,
	subject string,
	event usecase.AnalyticsEventName,
	read func() (fact, error),
) error {
	defer c.recordLag(ctx, a)

	f, err := read()
	if err != nil {
		if api.IsRetried(err) {
			// The record the fact needs could not be read now.
			c.logger.Warn(ctx, "failed to read the facts of "+subject, slog.Any("error", err))
			c.metrics.RecordMessage(ctx, statusReadError)
			return err
		}
		c.logger.Error(ctx, "failed to parse "+subject+" event", err)
		c.metrics.RecordMessage(ctx, statusSkippedParseError)
		return apperr.Wrap(err, codes.Internal, "parse "+subject+" event")
	}

	if c.client == nil {
		c.logger.Warn(ctx, "analytics client not configured, skipping forward",
			slog.String("event", string(event)),
			slog.String("distinct_id", f.distinctID),
		)
		c.metrics.RecordMessage(ctx, statusSkippedNilClient)
		return nil
	}

	if f.distinctID == "" {
		c.logger.Warn(ctx, subject+" event missing its correlation key, skipping forward")
		c.metrics.RecordMessage(ctx, statusSkippedEmptyUserID)
		return nil
	}

	if f.at.IsZero() || f.at.Unix() == 0 {
		c.logger.Warn(ctx, subject+" event carries no fact time, skipping forward",
			slog.String("distinct_id", f.distinctID),
		)
		c.metrics.RecordMessage(ctx, statusSkippedParseError)
		return nil
	}

	return c.send(ctx, usecase.AnalyticsEvent{
		Name:           event,
		UUID:           a.ID,
		Time:           f.at.UTC().Truncate(time.Millisecond),
		DistinctID:     f.distinctID,
		InternalPerson: f.internalPerson,
		Properties:     f.props,
	})
}

// send waits until product analytics has accepted event. A failure after which
// the event is sent again, by this worker or, when it stops, by the next one, is
// returned as it is; a refusal becomes Internal.
func (c *AnalyticsConsumer) send(ctx context.Context, event usecase.AnalyticsEvent) error {
	if err := c.client.CaptureAndWait(ctx, event); err != nil {
		attrs := []slog.Attr{slog.String("event", string(event.Name)), slog.String("distinct_id", event.DistinctID)}
		c.metrics.RecordMessage(ctx, statusEnqueueError)
		if api.IsRetried(err) {
			c.logger.Warn(ctx, "analytics event not accepted yet", append(attrs, slog.Any("error", err))...)
			return err
		}
		c.logger.Error(ctx, "analytics event refused", err, attrs...)
		return apperr.Wrap(err, codes.Internal, "send analytics event")
	}

	c.metrics.RecordMessage(ctx, statusForwarded)
	return nil
}

// recordLag emits analytics_consumer_lag_seconds derived from the
// announcement's time. A missing time is silently skipped — the metric is best-effort and downstream
// dashboards should distinguish "no samples" from "high lag" via
// the sample-count rather than the value.
func (c *AnalyticsConsumer) recordLag(ctx context.Context, a entity.Announcement) {
	if a.Time.IsZero() {
		return
	}
	c.metrics.RecordLag(ctx, time.Since(a.Time).Seconds())
}

// lotteryEntryDrawn is what the analytics consumer reads from a
// LOTTERY_ENTRY.won or LOTTERY_ENTRY.lost announcement and the entry's
// Order: ids only, never personal data. It is forwarded as the catalogue
// event lottery_entry.won or lottery_entry.lost.
type lotteryEntryDrawn struct {
	// LotteryEntryID is the drawn entry.
	LotteryEntryID string
	// UserID is the platform-internal id of the entry's fan.
	UserID string
	// TicketSaleID is the drawn Lottery sale.
	TicketSaleID string
	// TicketStockID is the TicketStock the entry's Order was for.
	TicketStockID string
	// Result is the entry's result, "won" or "lost" ([entity.LotteryEntryState]
	// String).
	Result string
	// CaptureFailed is true for a loss that came from a failed capture of a
	// drawn winner's card authorization.
	CaptureFailed bool
	// DrawTime is when the draw ran, the time the fact happened.
	DrawTime time.Time
}

// checkoutExpired is what the analytics consumer reads from an
// CHECKOUT.expired announcement and the Checkout's Order: ids and
// counts only. It is forwarded as the catalogue event checkout.expired.
type checkoutExpired struct {
	// CheckoutID is the expired Checkout.
	CheckoutID string
	// UserID is the platform-internal id of the Checkout's fan.
	UserID string
	// TicketStockID is the TicketStock the Checkout held.
	TicketStockID string
	// TicketCount is the number of tickets the Checkout held.
	TicketCount int
	// HoldExpireTime is when the Checkout's hold lapsed, the time the fact
	// happened.
	HoldExpireTime time.Time
}
