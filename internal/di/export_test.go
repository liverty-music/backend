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

// Receivers returns the table of receivers. The rows are complete, but their
// handlers have no usecase behind them and must not run.
func Receivers() []usecase.Receiver {
	h := &receiverHandlers{ticketJourneyTracking: &event.TicketJourneyTrackingConsumer{}}
	return h.receivers(nil)
}

// ListenersOf is listenersOf.
var ListenersOf = listenersOf

// APIPoolOptions is apiPoolOptions.
var APIPoolOptions = apiPoolOptions
