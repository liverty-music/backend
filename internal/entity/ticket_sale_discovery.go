package entity

import (
	"context"
	"slices"
	"strings"
	"time"
)

// DiscoveredTicketSale is a sale found on an artist's official pages before it
// is stored: the values the search read for one discovered [TicketSale].
type DiscoveredTicketSale struct {
	// SeriesID is the series the sale is attributed to.
	SeriesID string
	// Name is the sale's name as its page gives it. Empty when the pages do not
	// say.
	Name string
	// Method is how tickets are allocated.
	Method TicketSaleMethod
	// TimeZone is the IANA time zone the pages state or imply for the sale, in
	// which its wall-clock times were read.
	TimeZone string
	// SaleStartTime is the instant the sale opens, computed from the wall-clock
	// time the pages state in TimeZone. Zero when the pages do not say.
	SaleStartTime time.Time
	// SaleEndTime is the instant the sale closes, computed like SaleStartTime.
	// Zero when the pages do not say.
	SaleEndTime time.Time
	// ResultDate is the calendar day on which a lottery's results are
	// announced, as [TicketSale.ResultDate]. Nil when the pages do not say.
	ResultDate *time.Time
	// EventIDs are the events of its Series the pages say the sale is for.
	// Empty when the sale is SeriesWide.
	EventIDs []string
	// SeriesWide is true when the pages do not say which events the sale is
	// for, so it is for every event of its Series ([TicketSale.SeriesWide]).
	// A sale that names events is not series-wide.
	SeriesWide bool
}

// DiscoveredSaleTimeZone returns the time zone of a sale found on an artist's
// pages: pageZone, the zone read from its pages, and only when that is empty,
// seriesZone, the zone given with its Series. A pageZone that is not an IANA
// name (such as "JST") does not fall back to seriesZone. ok is false, and the
// sale is not kept, when neither gives a zone or the one taken is not an IANA
// name.
func DiscoveredSaleTimeZone(pageZone, seriesZone string) (zone string, loc *time.Location, ok bool) {
	zone = strings.TrimSpace(pageZone)
	if zone == "" {
		zone = seriesZone
	}
	loc, err := LoadZone(zone)
	if err != nil {
		return "", nil, false
	}
	return zone, loc, true
}

// IsStorable reports whether the discovered sale may be stored: both its
// start time and its end time are known. A sale whose pages do not give the
// window is skipped, which is not an error.
func (d *DiscoveredTicketSale) IsStorable() bool {
	return !d.SaleStartTime.IsZero() && !d.SaleEndTime.IsZero()
}

// ResultDateDropReason decides whether day, the result date the pages state,
// is kept as the sale's result date, and returns the reason it is dropped, or
// "" when it is kept. It is dropped when the sale is not a Lottery sale
// ("result_date on a first-come sale") or day is before the calendar day of
// the sale's end time in its time zone ("result_date before the end date").
// A dropped date never drops the sale, which is kept without one.
func (d *DiscoveredTicketSale) ResultDateDropReason(day time.Time) string {
	if d.Method != TicketSaleMethodLottery {
		return "result_date on a first-come sale"
	}
	loc := d.Location()
	if loc == nil {
		loc = time.UTC
	}
	if !IsResultDateOnOrAfterEnd(day, d.SaleEndTime, loc) {
		return "result_date before the end date"
	}
	return ""
}

// TicketSale returns the discovered TicketSale with the given discovered time
// that stores d's values.
func (d *DiscoveredTicketSale) TicketSale(discovered time.Time) *TicketSale {
	sale := &TicketSale{
		SeriesID:      d.SeriesID,
		Name:          d.Name,
		Method:        d.Method,
		TimeZone:      d.TimeZone,
		SaleStartTime: d.SaleStartTime,
		SaleEndTime:   d.SaleEndTime,
		FindTime:      &discovered,
		ResultDate:    d.ResultDate,
		EventIDs:      slices.Clone(d.EventIDs),
		SeriesWide:    d.SeriesWide,
	}
	return sale
}

// Location returns the sale's time zone; nil when it is not a known IANA name.
func (d *DiscoveredTicketSale) Location() *time.Location {
	loc, err := LoadZone(d.TimeZone)
	if err != nil {
		return nil
	}
	return loc
}

// Validate reports whether d follows the TicketSale rules for a discovered
// sale (see [TicketSale.Validate]). It fails with InvalidArgument on the first
// failure. now stands in for the discovered time, which the rules only
// require to be set.
func (d *DiscoveredTicketSale) Validate(now time.Time) error {
	return d.TicketSale(now).Validate()
}

// FoundReason decides whether a sale a search found is kept, given the time
// of the search and the series ref the search attributed it to, and returns
// the reason it is dropped, or "" when it is kept. A sale is dropped when:
//
//   - it has no name ("no name") or no end time ("no apply_end_time");
//   - its end time is not after now ("already ended"): a sale that is still
//     open is kept, one that has closed cannot be applied to;
//   - it breaks the TicketSale rules for a discovered sale ([TicketSale.Validate]),
//     in which case the reason is that error's text;
//   - it starts on a date after the day of the series' last event, read on the
//     sale's calendar ("apply_start_time after the series' last event"), when
//     the series has events with dates.
func (d *DiscoveredTicketSale) FoundReason(now time.Time, ref *SalesSeriesRef) string {
	switch {
	case d.Name == "":
		return "no name"
	case d.SaleEndTime.IsZero():
		return "no apply_end_time"
	case !d.SaleEndTime.After(now):
		return "already ended"
	}
	if err := d.Validate(now); err != nil {
		return err.Error()
	}
	if _, last, ok := ref.EventPeriod(); ok && d.startsAfterDay(last) {
		return "apply_start_time after the series' last event"
	}
	return ""
}

// startsAfterDay reports whether the sale starts on a date after day, read on
// the sale's own calendar.
func (d *DiscoveredTicketSale) startsAfterDay(day time.Time) bool {
	loc := d.Location()
	if loc == nil {
		loc = time.UTC
	}
	return LocalDateIn(d.SaleStartTime, loc).After(day)
}

// EventPeriod returns the first and last dates of the series' events, and
// false when it has none with a date.
func (r *SalesSeriesRef) EventPeriod() (first, last time.Time, ok bool) {
	for _, d := range r.EventDates {
		if d.IsZero() {
			continue
		}
		y, m, dd := d.Date()
		day := time.Date(y, m, dd, 0, 0, 0, 0, time.UTC)
		if !ok || day.Before(first) {
			first = day
		}
		if !ok || day.After(last) {
			last = day
		}
		ok = true
	}
	return first, last, ok
}

// UpsertOutcome tells whether UpsertDiscovered created a sale, updated a known
// one or stored nothing. Only a created sale is announced.
type UpsertOutcome int8

const (
	// UpsertOutcomeSkipped means nothing was stored (the start time is
	// unknown).
	UpsertOutcomeSkipped UpsertOutcome = 0
	// UpsertOutcomeInserted means a new discovered sale was created.
	UpsertOutcomeInserted UpsertOutcome = 1
	// UpsertOutcomeUpdated means the known discovered sale with the same
	// series, method and start date in the sale's time zone was updated in place.
	UpsertOutcomeUpdated UpsertOutcome = 2
)

// SalesSeriesRef identifies one of an artist's upcoming series, given to the
// searcher so it can attribute a sale to the right series. The event period
// helps the model tell concurrent tours apart and bounds plausible sale dates.
type SalesSeriesRef struct {
	// SeriesID is the stable identifier of the series.
	SeriesID string
	// Title is the display title of the series (tour).
	Title string
	// EventDates are the known local dates of the series' upcoming events.
	EventDates []time.Time
	// TimeZone is the IANA time zone the series' venues share, which a sale
	// takes when its page implies none; empty when they differ or are not
	// known.
	TimeZone string
	// Events are the series' upcoming events, which the searcher offers as the
	// events a sale can be for.
	Events []*SalesEventRef
}

// SalesEventRef is one upcoming event of a [SalesSeriesRef].
type SalesEventRef struct {
	// ID is the event's id, the value the searcher returns for a sale.
	ID string
	// Date is the event's local date.
	Date time.Time
	// VenueName is the venue's name as listed, empty when unknown.
	VenueName string
	// AdminArea is the venue's administrative area (an ISO 3166-2 code such as
	// JP-13), empty when unknown.
	AdminArea string
}

// PublishedSaleSearchInput is the per-artist input of
// [TicketSaleSearcher.SearchPublishedSales]. Discovery issues one search per
// artist, not per series, to cut search cost and to let the model see all of
// the artist's tours at once.
type PublishedSaleSearchInput struct {
	// ArtistID is the id of the performing artist; it identifies the search
	// in its usage report and is not sent to the search service.
	ArtistID string
	// ArtistName is the performing artist whose sales are searched.
	ArtistName string
	// OfficialSiteURL seeds the page-reading tool so the model reads the real
	// page instead of answering from memory. Always present.
	OfficialSiteURL string
	// Series are the artist's upcoming series to search; each sale found is
	// attributed to one of them, and one that cannot be is discarded.
	Series []*SalesSeriesRef
}

// TicketSaleSearcher finds the ticket sales published on an artist's official
// pages, using an external grounded search, one call per artist.
type TicketSaleSearcher interface {
	// SearchPublishedSales issues a single search for the artist in the input
	// and returns the sales that have not ended, each attributed to one of the
	// input's series and naming the events of that series its pages say it is
	// for, or is series-wide when they do not say, name no event given, or name
	// every event given. Every returned sale passes [DiscoveredTicketSale.Validate].
	//
	// An empty result with a nil error means the search succeeded and found no
	// sale. No series given returns no sales without searching.
	//
	// # Possible errors
	//
	//  - InvalidArgument: the service rejects the request.
	//  - Unavailable: the external search service is unreachable or fails.
	//  - PermissionDenied: the service denies access, as it does once a spend
	//    cap has stopped it.
	//  - ResourceExhausted: the service refuses for a rate or spending limit.
	//  - DeadlineExceeded: the call times out.
	//  - Internal: the service sends no result, cuts it off, or sends two in a
	//    row that are empty or not valid JSON.
	SearchPublishedSales(ctx context.Context, in *PublishedSaleSearchInput) ([]*DiscoveredTicketSale, error)
}
