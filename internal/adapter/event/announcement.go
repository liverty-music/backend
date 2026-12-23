package event

import (
	"errors"
	"fmt"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/entity"
	"google.golang.org/protobuf/proto"
)

// parsePayload unmarshals the binary protobuf payload of a into target.
func parsePayload(a entity.Announcement, target proto.Message) error {
	if err := proto.Unmarshal(a.Payload, target); err != nil {
		return fmt.Errorf("unmarshal the payload of announcement %s: %w", a.ID, err)
	}
	return nil
}

// parseArtistCreated reads an ARTIST.created announcement: the new Artist.
func parseArtistCreated(a entity.Announcement) (artistCreated, error) {
	var artist entityv1.Artist
	if err := parsePayload(a, &artist); err != nil {
		return artistCreated{}, err
	}
	data := artistCreated{
		ArtistID:   artist.GetId().GetValue(),
		ArtistName: artist.GetName().GetValue(),
		MBID:       artist.GetMbid().GetValue(),
	}
	if data.ArtistID == "" {
		return artistCreated{}, errors.New("the Artist has no id")
	}
	return data, nil
}

// parseFollowCreated reads a FOLLOW.created announcement: the new Follow.
func parseFollowCreated(a entity.Announcement) (followCreated, error) {
	var follow entityv1.Follow
	if err := parsePayload(a, &follow); err != nil {
		return followCreated{}, err
	}
	data := followCreated{UserID: follow.GetUserId().GetValue(), ArtistID: follow.GetArtistId().GetValue()}
	if data.ArtistID == "" {
		return followCreated{}, errors.New("the Follow names no Artist")
	}
	return data, nil
}

// parseTicketSaleDiscovered reads a TICKET_SALE.discovered announcement: the
// new TicketSale.
func parseTicketSaleDiscovered(a entity.Announcement) (entity.TicketSaleDiscoveredData, error) {
	var sale entityv1.TicketSale
	if err := parsePayload(a, &sale); err != nil {
		return entity.TicketSaleDiscoveredData{}, err
	}
	start, _, err := pb.SaleTimeFromProto(sale.GetSaleStartTime())
	if err != nil {
		return entity.TicketSaleDiscoveredData{}, err
	}
	data := entity.TicketSaleDiscoveredData{
		TicketSaleID:  sale.GetId().GetValue(),
		SeriesID:      sale.GetSeriesId().GetValue(),
		Method:        int16(pb.ToTicketSaleMethod(sale.GetMethod())),
		SaleStartTime: start,
	}
	if data.TicketSaleID == "" || data.SeriesID == "" {
		return entity.TicketSaleDiscoveredData{}, errors.New("the TicketSale has no id or no Series")
	}
	return data, nil
}

// parseResaleListingRefunded reads an RESALE_LISTING.refunded
// announcement: the refunded ResaleListing.
func parseResaleListingRefunded(a entity.Announcement) (entity.ResaleListingRefundedData, error) {
	var listing entityv1.ResaleListing
	if err := parsePayload(a, &listing); err != nil {
		return entity.ResaleListingRefundedData{}, err
	}
	data := entity.ResaleListingRefundedData{
		ResaleListingID: listing.GetId().GetValue(),
		UserID:          listing.GetUserId().GetValue(),
		OrderID:         listing.GetOrderId().GetValue(),
		EventID:         listing.GetEventId().GetValue(),
	}
	if data.ResaleListingID == "" {
		return entity.ResaleListingRefundedData{}, errors.New("the ResaleListing has no id")
	}
	return data, nil
}

// artistCreated is what the receivers of an ARTIST.created announcement
// read from the new Artist.
type artistCreated struct {
	// ArtistID is the internal UUID of the artist.
	ArtistID string
	// ArtistName is the display name of the artist.
	ArtistName string
	// MBID is the MusicBrainz identifier for canonical identity.
	MBID string
}

// followCreated is what the receivers of a FOLLOW.created announcement
// read from the new Follow.
type followCreated struct {
	// UserID is the platform-internal user identifier of the follower.
	UserID string
	// ArtistID is the internal UUID of the followed artist.
	ArtistID string
}
