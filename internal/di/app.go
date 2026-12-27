// Package di provides dependency injection and application bootstrapping.
package di

import (
	"io"
	"time"

	"github.com/liverty-music/backend/pkg/config"
	"github.com/pannpers/go-logging/logging"
)

// App represents the application with all its dependencies.
// Resource lifecycle is managed by the shutdown package; App itself
// holds only the references needed by cmd/ entry points.
type App struct {
	// Servers are the listeners this process serves: those of the API its
	// API_WORKLOAD names (see listenersOf).
	Servers         []Listener
	Logger          *logging.Logger
	ShutdownTimeout time.Duration
}

// Listener is a server that serves until it fails or is closed.
type Listener interface {
	Start() error
	io.Closer
}

// The listeners of the API binary. Each has a port of its own.
const (
	// consumerListener serves the fan app.
	consumerListener = "consumer"
	// webhookListener takes the calls of the sign-in service and the payment
	// provider, on an internal-only port (see
	// internal/infrastructure/server/webhook.go).
	webhookListener = "webhook"
	// adminListener serves only admin-scoped RPCs, with admin-role
	// authorization at its boundary.
	adminListener = "admin"
	// organizerListener serves only the Organizer console, with org-scoped
	// role-claim authorization.
	organizerListener = "organizer"
	// receptionListener serves only the ScannerService a venue staff device
	// calls without a sign-in.
	receptionListener = "reception"
)

// listenersOf names the listeners the process of an API workload serves: its
// own audience's alone, so that its database role needs only what that API
// does. The calls of the sign-in service and the payment provider go to the
// fan API. Local development, where no workload is named, serves all of them.
func listenersOf(workload string) []string {
	switch workload {
	case config.WorkloadFan:
		return []string{consumerListener, webhookListener}
	case config.WorkloadAdmin:
		return []string{adminListener}
	case config.WorkloadOrganizer:
		return []string{organizerListener}
	case config.WorkloadReception:
		return []string{receptionListener}
	default:
		return []string{consumerListener, adminListener, organizerListener, receptionListener, webhookListener}
	}
}
