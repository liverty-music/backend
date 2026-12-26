package rpc

import (
	"context"

	concertcandidatev1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/admin/concert_candidate/v1/concert_candidatev1connect"
	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	concertcandidatev1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/admin/concert_candidate/v1"
	"github.com/liverty-music/backend/internal/adapter/pb"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/authctx"
	"github.com/pannpers/go-logging/logging"
)

// Compile-time check that AdminConcertCandidateHandler implements the generated
// service interface.
var _ concertcandidatev1connect.ConcertCandidateServiceHandler = (*AdminConcertCandidateHandler)(nil)

// AdminConcertCandidateHandler implements the admin ConcertCandidateService Connect
// interface: listing, approving and rejecting the ConcertCandidates awaiting
// review. Admin authorization is enforced at the admin server boundary by its
// server-wide RequireRoleInterceptor (admin role); the handler is pure
// proto<->entity mapping.
type AdminConcertCandidateHandler struct {
	concertCandidateUC usecase.ConcertCandidateUseCase
	logger             *logging.Logger
}

// NewAdminConcertCandidateHandler creates a new admin concert candidate handler.
func NewAdminConcertCandidateHandler(
	concertCandidateUC usecase.ConcertCandidateUseCase,
	logger *logging.Logger,
) *AdminConcertCandidateHandler {
	return &AdminConcertCandidateHandler{
		concertCandidateUC: concertCandidateUC,
		logger:             logger,
	}
}

// List returns every concert candidate currently awaiting review.
// Performer resolution is delegated to the use case.
func (h *AdminConcertCandidateHandler) List(
	ctx context.Context,
	_ *concertcandidatev1.ListRequest,
) (*concertcandidatev1.ListResponse, error) {
	reviews, err := h.concertCandidateUC.List(ctx)
	if err != nil {
		return nil, err
	}

	pending := make([]*concertcandidatev1.ConcertCandidate, 0, len(reviews))
	for _, r := range reviews {
		pending = append(pending, pb.FromConcertCandidate(r.ConcertCandidate, r.Performer))
	}

	return &concertcandidatev1.ListResponse{
		ConcertCandidates: pending,
	}, nil
}

// Approve promotes a pending concert candidate to a published event. When the candidate
// concert duplicates an existing event and no resolution was chosen, the response
// carries a DuplicateConflict and no state is mutated; the console then re-calls
// Approve with a resolution. The operation is idempotent on a missing concert candidate.
func (h *AdminConcertCandidateHandler) Approve(
	ctx context.Context,
	req *concertcandidatev1.ApproveRequest,
) (*concertcandidatev1.ApproveResponse, error) {
	// Reviewer identity is captured from the admin JWT (as in Reject) so a
	// keep-existing reconciliation can attribute the rejection-log entry.
	claims, ok := authctx.GetClaims(ctx)
	reviewerSub := ""
	if ok && claims != nil {
		reviewerSub = claims.Sub
	}

	concertCandidateID := req.GetConcertCandidateId().GetValue()
	resolution := approveResolutionFromProto(req.GetResolution())

	var area, timeZone *string
	if req.GetAdminArea() != nil {
		area = new(req.GetAdminArea().GetValue())
	}
	if req.GetTimeZone() != nil {
		timeZone = new(req.GetTimeZone().GetValue())
	}

	result, err := h.concertCandidateUC.Approve(ctx, concertCandidateID, resolution, area, timeZone, reviewerSub)
	if err != nil {
		return nil, err
	}

	resp := &concertcandidatev1.ApproveResponse{}
	if result != nil && result.Conflict != nil {
		resp.Conflict = duplicateConflictToProto(result.Conflict)
	}
	return resp, nil
}

// approveResolutionFromProto maps the generated Resolution enum to the usecase's
// resolution selector, defaulting to Unspecified for unknown values.
func approveResolutionFromProto(r concertcandidatev1.Resolution) usecase.ApproveResolution {
	switch r {
	case concertcandidatev1.Resolution_RESOLUTION_KEEP_EXISTING:
		return usecase.ApproveResolutionKeepExisting
	case concertcandidatev1.Resolution_RESOLUTION_ADOPT_CANDIDATE:
		return usecase.ApproveResolutionAdoptCandidate
	case concertcandidatev1.Resolution_RESOLUTION_PUBLISH_SEPARATELY:
		return usecase.ApproveResolutionPublishSeparately
	default:
		return usecase.ApproveResolutionUnspecified
	}
}

// duplicateConflictToProto maps a usecase DuplicateConflict to the wire message:
// the existing event's display fields plus the concert candidate preview.
func duplicateConflictToProto(dc *usecase.DuplicateConflict) *concertcandidatev1.DuplicateConflict {
	return &concertcandidatev1.DuplicateConflict{
		Existing:             existingEventToProto(dc.Existing),
		SeparateShowPossible: dc.SeparateShowPossible,
		ConcertCandidate:     pb.FromConcertCandidate(dc.ConcertCandidate, dc.ConcertCandidatePerformer),
	}
}

// existingEventToProto maps the existing-event display DTO to its wire message.
// Optional start/open times are omitted when unset.
func existingEventToProto(e *usecase.ExistingEventDisplay) *concertcandidatev1.ExistingEvent {
	proto := &concertcandidatev1.ExistingEvent{
		EventId:         &entityv1.EventId{Value: e.EventID},
		Title:           &entityv1.Title{Value: e.Title},
		ListedVenueName: &entityv1.ListedVenueName{Value: e.ListedVenueName},
		LocalDate:       &entityv1.LocalDate{Value: pb.TimeToDate(e.LocalDate)},
	}
	if e.StartTime != nil {
		proto.StartTime = &entityv1.StartTime{Value: pb.TimeOfDayToProto(e.StartTime)}
	}
	if e.OpenTime != nil {
		proto.OpenTime = &entityv1.OpenTime{Value: pb.TimeOfDayToProto(e.OpenTime)}
	}
	return proto
}

// Reject drops a pending concert candidate and records the rejection with the
// reviewer's identity and reason for search-quality analysis.
func (h *AdminConcertCandidateHandler) Reject(
	ctx context.Context,
	req *concertcandidatev1.RejectRequest,
) (*concertcandidatev1.RejectResponse, error) {
	claims, ok := authctx.GetClaims(ctx)
	reviewerSub := ""
	if ok && claims != nil {
		reviewerSub = claims.Sub
	}

	concertCandidateID := req.GetConcertCandidateId().GetValue()
	reason := req.GetReason()
	if err := h.concertCandidateUC.Reject(ctx, concertCandidateID, reason, reviewerSub); err != nil {
		return nil, err
	}

	return &concertcandidatev1.RejectResponse{}, nil
}
