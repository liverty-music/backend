package linkpreview

import (
	"strings"
	"time"

	"github.com/liverty-music/backend/internal/entity"
)

const (
	eventScheduled = "https://schema.org/EventScheduled"
	eventCancelled = "https://schema.org/EventCancelled"
)

// startDateTimeLayout is ISO 8601 with the offset of the time zone, as
// startDate is written when the start time is announced.
const startDateTimeLayout = "2006-01-02T15:04:05-07:00"

// MusicEvent is the schema.org MusicEvent that describes a concert page to
// search engines (https://developers.google.com/search/docs/appearance/structured-data/event).
type MusicEvent struct {
	Context string `json:"@context"`
	Type    string `json:"@type"`
	// Name is the Series' title. The performers and the cancellation are
	// stated by their own properties, not in the name.
	Name string `json:"name"`
	// StartDate is the start at the Venue's local time with its offset, or the
	// local date alone when the start time is not announced.
	StartDate string `json:"startDate"`
	// EventStatus is EventCancelled for a CANCELLED Event, else
	// EventScheduled.
	EventStatus string       `json:"eventStatus"`
	Location    *Place       `json:"location,omitempty"`
	Performer   []MusicGroup `json:"performer,omitempty"`
	// Image is the Series' cover image; omitted when it has none.
	Image string `json:"image,omitempty"`
	URL   string `json:"url"`
}

// Place is the schema.org Place of a Venue.
type Place struct {
	Type    string         `json:"@type"`
	Name    string         `json:"name"`
	Address *PostalAddress `json:"address,omitempty"`
}

// PostalAddress is the schema.org PostalAddress of a Venue, as precise as its
// first-level Area: no street address is known.
type PostalAddress struct {
	Type string `json:"@type"`
	// AddressRegion is the prefecture's name in Japan and the ISO 3166-2
	// subdivision code elsewhere; omitted for an Area that is a whole country.
	AddressRegion string `json:"addressRegion,omitempty"`
	// AddressCountry is the ISO 3166-1 alpha-2 code.
	AddressCountry string `json:"addressCountry"`
}

// MusicGroup is the schema.org MusicGroup of a performing Artist, a band or a
// solo musician.
type MusicGroup struct {
	Type string `json:"@type"`
	Name string `json:"name"`
}

// musicEvent returns the structured data of concert, whose page is at url.
// cover is the Series' cover image URL, "" when it has none.
func musicEvent(c *entity.Concert, url, cover string) MusicEvent {
	e := MusicEvent{
		Context:     "https://schema.org",
		Type:        "MusicEvent",
		Name:        c.Series.Title,
		StartDate:   startDate(c),
		EventStatus: eventScheduled,
		Location:    place(c),
		Image:       cover,
		URL:         url,
	}
	if c.HasPublishState(entity.PublishStateCancelled) {
		e.EventStatus = eventCancelled
	}
	for _, a := range c.Artists {
		if a != nil && a.Name != "" {
			e.Performer = append(e.Performer, MusicGroup{Type: "MusicGroup", Name: a.Name})
		}
	}
	return e
}

func startDate(c *entity.Concert) string {
	if start, ok := c.StartInstant(); ok {
		return start.In(c.Location()).Format(startDateTimeLayout)
	}
	return c.LocalDate.Format(time.DateOnly)
}

// place returns the Venue of concert, or nil when it has none.
func place(c *entity.Concert) *Place {
	if c.Venue == nil {
		return nil
	}
	p := &Place{Type: "Place", Name: c.VenueName()}
	if area := c.Venue.AdminArea; area != nil {
		country, subdivision, _ := strings.Cut(*area, "-")
		if name, ok := entity.PrefectureName(*area); ok {
			subdivision = name
		}
		p.Address = &PostalAddress{Type: "PostalAddress", AddressRegion: subdivision, AddressCountry: country}
	}
	return p
}
