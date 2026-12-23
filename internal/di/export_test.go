package di

import (
	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/usecase"
)

// NewBootstrapLoggerTo exposes newBootstrapLogger for testing.
var NewBootstrapLoggerTo = newBootstrapLogger

// ProvideLogger exposes provideLogger for testing.
var ProvideLogger = provideLogger

// NewPasskeyRegistrationLinkSender exposes newPasskeyRegistrationLinkSender for testing.
var NewPasskeyRegistrationLinkSender = newPasskeyRegistrationLinkSender

// ProvideIdentityClients exposes provideIdentityClients for testing.
var ProvideIdentityClients = provideIdentityClients

// NewEmailVerifier exposes newEmailVerifier for testing.
var NewEmailVerifier = newEmailVerifier

// ProvideOrganizationRepository exposes provideOrganizationRepository for testing.
var ProvideOrganizationRepository = provideOrganizationRepository

// ReceiverTables returns the table of receivers and, as name to subjects, the
// behavior table of the event consumer. The rows are complete, but their
// handlers have no usecase behind them and must not run.
func ReceiverTables() (receivers []usecase.Receiver, behaviors map[string][]string) {
	h := &receiverHandlers{ticketJourneyTracking: &event.TicketJourneyTrackingConsumer{}}
	behaviors = map[string][]string{}
	for _, b := range h.behaviors(nil) {
		behaviors[b.behavior] = b.subjects
	}
	return h.receivers(nil), behaviors
}
