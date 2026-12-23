package di

import (
	"github.com/liverty-music/backend/internal/adapter/event"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/internal/infrastructure/messaging"
	"github.com/pannpers/go-logging/logging"
)

// behaviors is the behavior table of the event consumer, which still handles the
// announcements recorded in the outbox by the previous release (OpenSpec change
// deliver-events-through-dbos). It goes with the consumer; the table of
// receivers is receiverHandlers.receivers.
//
// Each row is one JetStream durable consumer with durable == deliver_group ==
// behavior name, declared by a Consumer CR in cloud-provisioning
// k8s/namespaces/nats/base/jetstream/.
func (h *receiverHandlers) behaviors(logger *logging.Logger) []behaviorEntry {
	rows := []behaviorEntry{
		{"notify-concert", on(entity.SubjectConcertCreated), event.FromMessage(h.notification.Handle)},
		{"refresh-artist", on(entity.SubjectArtistCreated), event.FromMessage(h.artistRefresh.Handle)},
		{"resolve-artist-image", on(entity.SubjectArtistCreated), event.FromMessage(h.artistImage.Handle)},
		{"track-artist-represented", on(entity.SubjectArtistRepresented), event.FromMessage(h.analytics.HandleArtistRepresented)},
		{"search-first-followed-artist", on(entity.SubjectFollowCreated), event.FromMessage(h.followSearch.Handle)},
		{"track-follow-created", on(entity.SubjectFollowCreated), event.FromMessage(h.analytics.HandleFollowCreated)},
		{"track-follow-removed", on(entity.SubjectFollowRemoved), event.FromMessage(h.analytics.HandleFollowRemoved)},
		{"track-follow-hype-changed", on(entity.SubjectFollowHypeChanged), event.FromMessage(h.analytics.HandleFollowHypeChanged)},
		{"verify-user-email", on(entity.SubjectUserCreated), event.FromMessage(h.user.Handle)},
		{"track-user-created", on(entity.SubjectUserCreated), event.FromMessage(h.analytics.HandleUserCreated)},
		{"track-user-signed-in", on(entity.SubjectUserSignedIn), event.FromMessage(h.analytics.HandleUserSignedIn)},
		{"notify-passkey-added", on(entity.SubjectPasskeyAdded), event.FromMessage(h.passkey.HandlePasskeyAdded)},
		{"notify-passkey-removed", on(entity.SubjectPasskeyRemoved), event.FromMessage(h.passkey.HandlePasskeyRemoved)},
		{"track-push-subscription-subscribed", on(entity.SubjectPushSubscriptionSubscribed), event.FromMessage(h.analytics.HandlePushSubscriptionSubscribed)},
		{"track-push-subscription-unsubscribed", on(entity.SubjectPushSubscriptionUnsubscribed), event.FromMessage(h.analytics.HandlePushSubscriptionUnsubscribed)},
		{"notify-ticket-sale-discovered", on(entity.SubjectTicketSaleDiscovered), event.FromMessage(h.ticketSaleAnnouncement.Handle)},
		{"track-ticket-journey", on(entity.SubjectTicketJourneyStatusChanged), event.FromMessage(h.analytics.HandleTicketJourneyStatusChanged)},
		{"track-organizer-activated", on(entity.SubjectOrganizerActivated), event.FromMessage(h.analytics.HandleOrganizerActivated)},
		{"track-ticket-admitted", on(entity.SubjectTicketAdmitted), event.FromMessage(h.analytics.HandleTicketAdmitted)},
		{"log-poison", on(messaging.PoisonQueueSubject), event.NewPoisonConsumer(logger).Handle},
		{"send-event-cancelled", on(entity.SubjectEventCancelled), event.FromMessage(h.cancellationNotice.HandleEventCancelled)},
		{"end-lottery-entries-of-cancelled-event", on(entity.SubjectEventCancelled), event.FromMessage(h.lotteryCancellation.HandleEventCancelled)},
		{"send-order-confirmation", on(entity.SubjectOrderPaid), event.FromMessage(h.orderPaid.HandleSendOrderConfirmation)},
		{"mark-ticket-journey-paid", on(entity.SubjectOrderPaid), event.FromMessage(h.orderPaid.HandleMarkPaid)},
		{"track-order-paid", on(entity.SubjectOrderPaid), event.FromMessage(h.analytics.HandleOrderPaid)},
		{"send-order-refunded", on(entity.SubjectOrderRefunded), event.FromMessage(h.cancellationNotice.HandleOrderRefunded)},
		{"start-resale-refund", on(entity.SubjectResaleListingSold), event.FromMessage(h.resaleListingSold.HandleStartRefund)},
		{"send-resale-sold", on(entity.SubjectResaleListingRefunded), event.FromMessage(h.resaleListingRefunded.Handle)},
		{"mark-ticket-journey-applied", on(entity.SubjectLotteryEntryEntered), event.FromMessage(h.lotteryEntryEntered.HandleMarkApplied)},
		{"start-lottery-entry-workflow", on(entity.SubjectLotteryEntryWon, entity.SubjectLotteryEntryLost), event.FromMessage(h.lotteryEntryResult.HandleStartWorkflow)},
		{"track-lottery-entry-result", on(entity.SubjectLotteryEntryWon, entity.SubjectLotteryEntryLost), event.FromMessage(h.analytics.HandleLotteryEntryResult)},
		{"send-lottery-loss", on(entity.SubjectLotteryEntryLost), event.FromMessage(h.lotteryEntryResult.HandleSendLotteryLoss)},
		{"mark-ticket-journey-lost", on(entity.SubjectLotteryEntryLost), event.FromMessage(h.lotteryEntryResult.HandleMarkLost)},
		{"start-resale-entry-workflow", on(entity.SubjectResaleEntryWon, entity.SubjectResaleEntryLapsed, entity.SubjectResaleEntryLost, entity.SubjectResaleEntryWithdrawn), event.FromMessage(h.resaleEntry.HandleStartWorkflow)},
		{"send-resale-entry-ended", on(entity.SubjectResaleEntryLapsed, entity.SubjectResaleEntryLost), event.FromMessage(h.resaleEntry.HandleSendResaleEntryEnded)},
		{"start-checkout-expiry", on(entity.SubjectCheckoutHeld), event.FromMessage(h.checkout.HandleStartWorkflow)},
		{"release-expired-checkout", on(entity.SubjectCheckoutExpired), event.FromMessage(h.checkout.HandleStartWorkflow)},
		{"track-checkout-expired", on(entity.SubjectCheckoutExpired), event.FromMessage(h.analytics.HandleCheckoutExpired)},
		{"release-released-checkout", on(entity.SubjectCheckoutReleased), event.FromMessage(h.checkout.HandleStartWorkflow)},
	}
	if h.ticketJourneyTracking != nil {
		rows = append(rows, behaviorEntry{"discover-ticket-sales-on-tracking", on(entity.SubjectTicketJourneyStatusChanged),
			event.FromMessage(h.ticketJourneyTracking.Handle)})
	}
	return rows
}
