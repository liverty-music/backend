// Package zitadel provides infrastructure-layer integration with the Zitadel
// identity management API: the identities of fans and the Organizations of
// Organizers.
package zitadel

import (
	"log/slog"

	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// wrapGRPC maps a Zitadel gRPC error: NotFound stays NotFound, a temporary
// failure is Unavailable ([failureCode]) and anything else is Internal.
func wrapGRPC(err error, msg string, attrs ...slog.Attr) error {
	if isNotFound(err) {
		return apperr.Wrap(err, codes.NotFound, "identity not found", attrs...)
	}
	return apperr.Wrap(err, failureCode(err, codes.Internal), msg, attrs...)
}

// failureCode returns Unavailable for a call that failed because Zitadel could
// not be reached, did not answer in time or limits the rate, which a workflow
// retries, and fallback otherwise.
func failureCode(err error, fallback codes.Code) codes.Code {
	if tokenUnreachable(err) {
		return codes.Unavailable
	}
	switch status.Code(err) {
	case grpccodes.Unavailable, grpccodes.DeadlineExceeded, grpccodes.ResourceExhausted:
		return codes.Unavailable
	default:
		return fallback
	}
}
