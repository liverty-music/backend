package rpc

import (
	"context"

	organizerconcertv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/organizer/concert/v1/concertv1connect"
	organizerconcertv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/organizer/concert/v1"
	"connectrpc.com/connect/v2"
	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/authctx"
)

// Compile-time assertion that OrganizerConcertHandler satisfies the generated interface.
var _ organizerconcertv1connect.ConcertServiceHandler = (*OrganizerConcertHandler)(nil)

// OrganizerConcertHandler implements the organizer-facing ConcertService
// Connect interface: what fans already see where a member prepares a concert.
type OrganizerConcertHandler struct {
	concertUC       usecase.ConcertUseCase
	organizerUC     usecase.OrganizerUseCase
	seriesImageURLs pb.SeriesImageURLs
}

// NewOrganizerConcertHandler creates a new OrganizerConcertHandler.
func NewOrganizerConcertHandler(
	concertUC usecase.ConcertUseCase,
	organizerUC usecase.OrganizerUseCase,
	seriesImageURLs pb.SeriesImageURLs,
) *OrganizerConcertHandler {
	return &OrganizerConcertHandler{concertUC: concertUC, organizerUC: organizerUC, seriesImageURLs: seriesImageURLs}
}

// ListByPlace returns the discovered concerts at a place on a date to a member
// of an active Organizer.
func (h *OrganizerConcertHandler) ListByPlace(
	ctx context.Context,
	req *organizerconcertv1.ListByPlaceRequest,
) (*organizerconcertv1.ListByPlaceResponse, error) {
	callerOrgID, ok := authctx.GetCallerOrgID(ctx)
	if !ok {
		return nil, connect.NewError(connect.CodePermissionDenied, "permission denied")
	}
	if _, err := h.organizerUC.ResolveCaller(ctx, callerOrgID); err != nil {
		return nil, err
	}

	concerts, err := h.concertUC.ListByPlace(ctx, req.GetPlaceId().GetValue(), pb.DateToTime(req.GetLocalDate().GetValue()))
	if err != nil {
		return nil, err
	}

	return &organizerconcertv1.ListByPlaceResponse{
		Concerts: pb.FromConcerts(concerts),
		Series:   pb.ReferencedSeries(h.seriesImageURLs, concerts),
		Artists:  pb.ReferencedArtists(concerts),
	}, nil
}
