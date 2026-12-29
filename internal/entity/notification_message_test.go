package entity_test

import (
	"testing"
	"time"

	"github.com/liverty-music/backend/internal/entity"
	"github.com/stretchr/testify/assert"
)

var (
	messageTZ  = time.FixedZone("JST", 9*60*60)
	messageNow = time.Date(2026, 11, 1, 12, 0, 0, 0, messageTZ)
)

// messageConcert is the 11/20 concert at ぴあアリーナMM of the tour 前世 2026 by
// ヨルシカ, starting after messageNow, so its resale is open.
func messageConcert() *entity.Concert {
	tokyo := "Asia/Tokyo"
	return &entity.Concert{
		ID:        "event-1",
		LocalDate: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC),
		StartTime: &entity.TimeOfDay{Hour: 18},
		Venue:     &entity.Venue{Name: "ぴあアリーナMM", TimeZone: &tokyo},
		Series:    &entity.Series{Title: "前世 2026"},
		Artists:   []*entity.Artist{{ID: "artist-1", Name: "ヨルシカ"}},
	}
}

// messageSubject is the loaded subject of messageConcert with the given records.
func messageSubject(s entity.LoadedSubject) *entity.LoadedSubject {
	if s.Concerts == nil {
		s.Concerts = []*entity.Concert{messageConcert()}
	}
	s.TimeZone = messageTZ
	s.Now = messageNow
	return &s
}

// messageSale opens on 10/6 19:00 and closes on 10/22 23:59.
func messageSale(method entity.TicketSaleMethod) *entity.TicketSale {
	return &entity.TicketSale{
		ID:            "sale-1",
		Method:        method,
		SaleStartTime: time.Date(2026, 10, 6, 19, 0, 0, 0, messageTZ),
		SaleEndTime:   time.Date(2026, 10, 22, 23, 59, 0, 0, messageTZ),
	}
}

// messageFoundOpenSale is a discovered sale that opened 10/6 19:00, was found
// 10/6 21:00 and closes 10/22 23:59.
func messageFoundOpenSale(method entity.TicketSaleMethod) *entity.TicketSale {
	sale := messageSale(method)
	found := time.Date(2026, 10, 6, 21, 0, 0, 0, messageTZ)
	sale.FindTime = &found
	return sale
}

// messageAnnouncedSale is a discovered sale found 10/1 that opens 10/6 19:00.
func messageAnnouncedSale(method entity.TicketSaleMethod) *entity.TicketSale {
	sale := messageSale(method)
	found := time.Date(2026, 10, 1, 21, 0, 0, 0, messageTZ)
	sale.FindTime = &found
	return sale
}

func refundedOrder() *entity.Order {
	return &entity.Order{ID: "order-1", Refund: &entity.OrderRefund{Amount: 12000}}
}

// TestNotification_Message_CopyTable checks each row of the message table in
// both languages against the spec table: the title (the artist alone), the
// whole body with its tour title, the link and the tag.
//
// @spec components/entity/notification "Headline and detail of each case"
func TestNotification_Message_CopyTable(t *testing.T) {
	t.Parallel()

	const tour = "\n前世 2026"
	lotteryEntry := func(r entity.LotteryEntryLostReason) *entity.LotteryEntry {
		return &entity.LotteryEntry{ID: "entry-1", OrderID: "order-1", LostReason: r}
	}
	resaleEntry := func(r entity.ResaleEntryLostReason) *entity.ResaleEntry {
		return &entity.ResaleEntry{ID: "entry-1", OrderID: "order-1", LostReason: r}
	}
	saleSubject := entity.NotificationSubject{TicketSaleID: "sale-1", EventID: "event-1"}
	reminder := func(stage entity.ReminderStage) entity.NotificationSubject {
		return entity.NotificationSubject{TicketSaleID: "sale-1", EventID: "event-1", Stage: stage}
	}
	order := entity.NotificationSubject{OrderID: "order-1"}
	lotteryID := entity.NotificationSubject{LotteryEntryID: "entry-1"}
	resaleID := entity.NotificationSubject{ResaleEntryID: "entry-1"}

	tests := []struct {
		name              string
		typ               entity.NotificationType
		subject           entity.NotificationSubject
		loaded            entity.LoadedSubject
		wantLink, wantTag string
		// The pushed body without its tour title, and the headline and detail.
		jaBody, enBody   string
		jaParts, enParts [2]string
	}{
		{
			name: "new concerts", typ: entity.NotificationTypeNewConcerts,
			subject:  entity.NotificationSubject{ArtistID: "artist-1", EventIDs: []string{"event-1", "event-2"}},
			loaded:   entity.LoadedSubject{Artist: &entity.Artist{ID: "artist-1", Name: "ヨルシカ"}, Concerts: []*entity.Concert{messageConcert(), messageConcert()}},
			wantLink: "/timetable?concert=event-1", wantTag: "concert-artist-1",
			jaBody:  "新着ライブが2件発表されたよ!!",
			enBody:  "2 new concerts found",
			jaParts: [2]string{"新着ライブが2件発表されたよ!!", ""},
			enParts: [2]string{"2 new concerts found", ""},
		},
		{
			name: "one new concert", typ: entity.NotificationTypeNewConcerts,
			subject:  entity.NotificationSubject{ArtistID: "artist-1", EventIDs: []string{"event-1"}},
			loaded:   entity.LoadedSubject{Artist: &entity.Artist{ID: "artist-1", Name: "ヨルシカ"}},
			wantLink: "/timetable?concert=event-1", wantTag: "concert-artist-1",
			jaBody:  "新着ライブが1件発表されたよ!!",
			enBody:  "1 new concert found",
			jaParts: [2]string{"新着ライブが1件発表されたよ!!", ""},
			enParts: [2]string{"1 new concert found", ""},
		},
		{
			name: "announcement first come", typ: entity.NotificationTypeTicketSaleAnnouncement, subject: saleSubject,
			loaded:   entity.LoadedSubject{TicketSale: messageSale(entity.TicketSaleMethodFirstCome)},
			wantLink: "/timetable?concert=event-1", wantTag: "ticket-sale-sale-1",
			jaBody:  "チケット先着販売が10/6(火) 19:00スタート!!",
			enBody:  "First-come sale starts Oct 6 (Tue) 19:00!",
			jaParts: [2]string{"チケット先着販売が10/6(火) 19:00スタート!!", ""},
			enParts: [2]string{"First-come sale starts Oct 6 (Tue) 19:00!", ""},
		},
		{
			name: "announcement lottery", typ: entity.NotificationTypeTicketSaleAnnouncement, subject: saleSubject,
			loaded:   entity.LoadedSubject{TicketSale: messageSale(entity.TicketSaleMethodLottery)},
			wantLink: "/timetable?concert=event-1", wantTag: "ticket-sale-sale-1",
			jaBody:  "チケット抽選受付が10/6(火) 19:00スタート!!",
			enBody:  "Ticket lottery opens Oct 6 (Tue) 19:00!",
			jaParts: [2]string{"チケット抽選受付が10/6(火) 19:00スタート!!", ""},
			enParts: [2]string{"Ticket lottery opens Oct 6 (Tue) 19:00!", ""},
		},
		{
			// @spec components/entity/notification "Lottery found open"
			name: "announcement lottery found open", typ: entity.NotificationTypeTicketSaleAnnouncement, subject: saleSubject,
			loaded:   entity.LoadedSubject{TicketSale: messageFoundOpenSale(entity.TicketSaleMethodLottery)},
			wantLink: "/timetable?concert=event-1", wantTag: "ticket-sale-sale-1",
			jaBody:  "チケット抽選受付中!! 締切は10/22(木) 23:59",
			enBody:  "Ticket lottery is open! Closes Oct 22 (Thu) 23:59.",
			jaParts: [2]string{"チケット抽選受付中!!", "締切は10/22(木) 23:59"},
			enParts: [2]string{"Ticket lottery is open!", "Closes Oct 22 (Thu) 23:59."},
		},
		{
			name: "announcement first come found open", typ: entity.NotificationTypeTicketSaleAnnouncement, subject: saleSubject,
			loaded:   entity.LoadedSubject{TicketSale: messageFoundOpenSale(entity.TicketSaleMethodFirstCome)},
			wantLink: "/timetable?concert=event-1", wantTag: "ticket-sale-sale-1",
			jaBody:  "チケット先着販売中!! 10/22(木) 23:59まで",
			enBody:  "First-come sale is on! Until Oct 22 (Thu) 23:59.",
			jaParts: [2]string{"チケット先着販売中!!", "10/22(木) 23:59まで"},
			enParts: [2]string{"First-come sale is on!", "Until Oct 22 (Thu) 23:59."},
		},
		{
			// @spec components/entity/notification "Announcement read after the sale opened"
			name: "announcement lottery read after the sale opened", typ: entity.NotificationTypeTicketSaleAnnouncement, subject: saleSubject,
			loaded:   entity.LoadedSubject{TicketSale: messageAnnouncedSale(entity.TicketSaleMethodLottery), Now: time.Date(2026, 10, 7, 12, 0, 0, 0, messageTZ)},
			wantLink: "/timetable?concert=event-1", wantTag: "ticket-sale-sale-1",
			jaBody:  "チケット抽選受付が10/6(火) 19:00スタート!!",
			enBody:  "Ticket lottery opens Oct 6 (Tue) 19:00!",
			jaParts: [2]string{"チケット抽選受付が10/6(火) 19:00スタート!!", ""},
			enParts: [2]string{"Ticket lottery opens Oct 6 (Tue) 19:00!", ""},
		},
		{
			name: "reminder apply open first come", typ: entity.NotificationTypeSalesReminder, subject: reminder(entity.ReminderStageApplyOpen),
			loaded:   entity.LoadedSubject{TicketSale: messageSale(entity.TicketSaleMethodFirstCome)},
			wantLink: "/timetable?concert=event-1", wantTag: "ticket-sale-sale-1-stage-1",
			jaBody:  "まもなくチケット先着!! 10/6(火) 19:00から",
			enBody:  "First-come sale starts soon, at Oct 6 (Tue) 19:00!",
			jaParts: [2]string{"まもなくチケット先着!!", "10/6(火) 19:00から"},
			enParts: [2]string{"First-come sale starts soon, at Oct 6 (Tue) 19:00!", ""},
		},
		{
			name: "reminder apply open lottery", typ: entity.NotificationTypeSalesReminder, subject: reminder(entity.ReminderStageApplyOpen),
			loaded:   entity.LoadedSubject{TicketSale: messageSale(entity.TicketSaleMethodLottery)},
			wantLink: "/timetable?concert=event-1", wantTag: "ticket-sale-sale-1-stage-1",
			jaBody:  "チケット抽選受付スタート!! 締切は10/22(木) 23:59",
			enBody:  "Ticket lottery is open! Closes Oct 22 (Thu) 23:59.",
			jaParts: [2]string{"チケット抽選受付スタート!!", "締切は10/22(木) 23:59"},
			enParts: [2]string{"Ticket lottery is open!", "Closes Oct 22 (Thu) 23:59."},
		},
		{
			name: "reminder apply close", typ: entity.NotificationTypeSalesReminder, subject: reminder(entity.ReminderStageApplyClose24H),
			loaded:   entity.LoadedSubject{TicketSale: messageSale(entity.TicketSaleMethodLottery)},
			wantLink: "/timetable?concert=event-1", wantTag: "ticket-sale-sale-1-stage-2",
			jaBody:  "まもなく抽選締切!! 10/22(木) 23:59まで",
			enBody:  "Ticket lottery closes soon: Oct 22 (Thu) 23:59",
			jaParts: [2]string{"まもなく抽選締切!!", "10/22(木) 23:59まで"},
			enParts: [2]string{"Ticket lottery closes soon: Oct 22 (Thu) 23:59", ""},
		},
		{
			name: "lottery win", typ: entity.NotificationTypeLotteryWin, subject: order,
			loaded:   entity.LoadedSubject{Order: &entity.Order{ID: "order-1"}},
			wantLink: "/tickets", wantTag: "lottery_win-order-1",
			jaBody:  "チケット当選!! 【11/20】ぴあアリーナMM",
			enBody:  "You won the ticket lottery! ぴあアリーナMM, Nov 20.",
			jaParts: [2]string{"チケット当選!!", "【11/20】ぴあアリーナMM"},
			enParts: [2]string{"You won the ticket lottery!", "ぴあアリーナMM, Nov 20."},
		},
		{
			name: "resale win", typ: entity.NotificationTypeResaleWin, subject: order,
			loaded:   entity.LoadedSubject{Order: &entity.Order{ID: "order-1"}},
			wantLink: "/tickets", wantTag: "resale_win-order-1",
			jaBody:  "公式リセールに当選!! 【11/20】ぴあアリーナMM",
			enBody:  "You won the official resale! ぴあアリーナMM, Nov 20.",
			jaParts: [2]string{"公式リセールに当選!!", "【11/20】ぴあアリーナMM"},
			enParts: [2]string{"You won the official resale!", "ぴあアリーナMM, Nov 20."},
		},
		{
			name: "lottery loss not drawn", typ: entity.NotificationTypeLotteryLoss, subject: lotteryID,
			loaded:   entity.LoadedSubject{LotteryEntry: lotteryEntry(entity.LotteryEntryLostReasonNotDrawn)},
			wantLink: "/timetable?concert=event-1", wantTag: "lottery_loss-entry-1",
			jaBody:  "抽選は落選となりました。【11/20】ぴあアリーナMM",
			enBody:  "Your lottery entry was not drawn. ぴあアリーナMM, Nov 20.",
			jaParts: [2]string{"抽選は落選となりました。", "【11/20】ぴあアリーナMM"},
			enParts: [2]string{"Your lottery entry was not drawn.", "ぴあアリーナMM, Nov 20."},
		},
		{
			name: "lottery loss card not charged", typ: entity.NotificationTypeLotteryLoss, subject: lotteryID,
			loaded:   entity.LoadedSubject{LotteryEntry: lotteryEntry(entity.LotteryEntryLostReasonCardNotCharged)},
			wantLink: "/timetable?concert=event-1", wantTag: "lottery_loss-entry-1",
			jaBody:  "当選を取り消しました。【11/20】ぴあアリーナMM公演のカード決済ができませんでした。",
			enBody:  "Your win was cancelled: your card could not be charged. ぴあアリーナMM, Nov 20.",
			jaParts: [2]string{"当選を取り消しました。", "【11/20】ぴあアリーナMM公演のカード決済ができませんでした。"},
			enParts: [2]string{"Your win was cancelled: your card could not be charged.", "ぴあアリーナMM, Nov 20."},
		},
		{
			name: "lottery loss concert cancelled", typ: entity.NotificationTypeLotteryLoss, subject: lotteryID,
			loaded:   entity.LoadedSubject{LotteryEntry: lotteryEntry(entity.LotteryEntryLostReasonConcertCancelled)},
			wantLink: "/timetable?concert=event-1", wantTag: "lottery_loss-entry-1",
			jaBody:  "公演中止のため抽選を終了しました。【11/20】ぴあアリーナMM公演への請求はありません。",
			enBody:  "Concert cancelled, so your lottery entry ended. ぴあアリーナMM, Nov 20. You were not charged.",
			jaParts: [2]string{"公演中止のため抽選を終了しました。", "【11/20】ぴあアリーナMM公演への請求はありません。"},
			enParts: [2]string{"Concert cancelled, so your lottery entry ended.", "ぴあアリーナMM, Nov 20. You were not charged."},
		},
		{
			name: "resale lapsed while resale is open", typ: entity.NotificationTypeResaleEntryLapsed, subject: resaleID,
			loaded:   entity.LoadedSubject{ResaleEntry: resaleEntry(entity.ResaleEntryLostReasonUnspecified)},
			wantLink: "/resale-entries", wantTag: "resale_entry_lapsed-entry-1",
			jaBody:  "リセール申し込みが期限切れ。【11/20】ぴあアリーナMM (カードの与信枠の有効期限切れ)。再度お申し込みください。",
			enBody:  "Your resale entry expired. ぴあアリーナMM, Nov 20. The card authorization ran out. Please apply again.",
			jaParts: [2]string{"リセール申し込みが期限切れ。", "【11/20】ぴあアリーナMM (カードの与信枠の有効期限切れ)。再度お申し込みください。"},
			enParts: [2]string{"Your resale entry expired.", "ぴあアリーナMM, Nov 20. The card authorization ran out. Please apply again."},
		},
		{
			name: "resale lost no ticket left", typ: entity.NotificationTypeResaleEntryLost, subject: resaleID,
			loaded:   entity.LoadedSubject{ResaleEntry: resaleEntry(entity.ResaleEntryLostReasonNoTicketLeft)},
			wantLink: "/resale-entries", wantTag: "resale_entry_lost-entry-1",
			jaBody:  "公式リセールは落選となりました。【11/20】ぴあアリーナMM",
			enBody:  "Your resale entry was not drawn. ぴあアリーナMM, Nov 20.",
			jaParts: [2]string{"公式リセールは落選となりました。", "【11/20】ぴあアリーナMM"},
			enParts: [2]string{"Your resale entry was not drawn.", "ぴあアリーナMM, Nov 20."},
		},
		{
			name: "resale lost concert cancelled", typ: entity.NotificationTypeResaleEntryLost, subject: resaleID,
			loaded:   entity.LoadedSubject{ResaleEntry: resaleEntry(entity.ResaleEntryLostReasonConcertCancelled)},
			wantLink: "/resale-entries", wantTag: "resale_entry_lost-entry-1",
			jaBody:  "公演中止のためリセールは終了しました。【11/20】ぴあアリーナMM公演への請求はありません。",
			enBody:  "Concert cancelled, so the resale ended. ぴあアリーナMM, Nov 20. You were not charged.",
			jaParts: [2]string{"公演中止のためリセールは終了しました。", "【11/20】ぴあアリーナMM公演への請求はありません。"},
			enParts: [2]string{"Concert cancelled, so the resale ended.", "ぴあアリーナMM, Nov 20. You were not charged."},
		},
		{
			name: "resale lost card not charged while resale is open", typ: entity.NotificationTypeResaleEntryLost, subject: resaleID,
			loaded:   entity.LoadedSubject{ResaleEntry: resaleEntry(entity.ResaleEntryLostReasonCardNotCharged)},
			wantLink: "/resale-entries", wantTag: "resale_entry_lost-entry-1",
			jaBody:  "リセール当選を取り消しました。【11/20】ぴあアリーナMM公演の決済を完了できませんでした。請求はありません。別のカードで再度お申し込みいただけます。",
			enBody:  "Your resale win was cancelled: the payment could not be completed. ぴあアリーナMM, Nov 20. You were not charged. You can apply again with another card.",
			jaParts: [2]string{"リセール当選を取り消しました。", "【11/20】ぴあアリーナMM公演の決済を完了できませんでした。請求はありません。別のカードで再度お申し込みいただけます。"},
			enParts: [2]string{"Your resale win was cancelled: the payment could not be completed.", "ぴあアリーナMM, Nov 20. You were not charged. You can apply again with another card."},
		},
		{
			name: "resale lost payment not completed before the show", typ: entity.NotificationTypeResaleEntryLost, subject: resaleID,
			loaded:   entity.LoadedSubject{ResaleEntry: resaleEntry(entity.ResaleEntryLostReasonPaymentNotCompletedBeforeShow)},
			wantLink: "/resale-entries", wantTag: "resale_entry_lost-entry-1",
			jaBody:  "リセール当選を取り消しました。【11/20】ぴあアリーナMM公演の決済を完了できませんでした。請求はありません。",
			enBody:  "Your resale win was cancelled: the payment could not be completed. ぴあアリーナMM, Nov 20. You were not charged.",
			jaParts: [2]string{"リセール当選を取り消しました。", "【11/20】ぴあアリーナMM公演の決済を完了できませんでした。請求はありません。"},
			enParts: [2]string{"Your resale win was cancelled: the payment could not be completed.", "ぴあアリーナMM, Nov 20. You were not charged."},
		},
		{
			name: "resale lost listing cancelled", typ: entity.NotificationTypeResaleEntryLost, subject: resaleID,
			loaded:   entity.LoadedSubject{ResaleEntry: resaleEntry(entity.ResaleEntryLostReasonListingCancelled)},
			wantLink: "/resale-entries", wantTag: "resale_entry_lost-entry-1",
			jaBody:  "リセール当選を取り消しました。【11/20】ぴあアリーナMM公演のチケットを販売できなくなりました。お支払い分はカードに返金します。",
			enBody:  "Your resale win was cancelled: the ticket could no longer be sold. ぴあアリーナMM, Nov 20. The amount charged is refunded to your card.",
			jaParts: [2]string{"リセール当選を取り消しました。", "【11/20】ぴあアリーナMM公演のチケットを販売できなくなりました。お支払い分はカードに返金します。"},
			enParts: [2]string{"Your resale win was cancelled: the ticket could no longer be sold.", "ぴあアリーナMM, Nov 20. The amount charged is refunded to your card."},
		},
		{
			name: "concert cancelled", typ: entity.NotificationTypeConcertCancelled, subject: order,
			loaded:   entity.LoadedSubject{Order: &entity.Order{ID: "order-1"}},
			wantLink: "/timetable?concert=event-1", wantTag: "concert_cancelled-order-1",
			jaBody:  "公演中止になりました。【11/20】ぴあアリーナMM公演のチケット代金はカードに返金します。",
			enBody:  "Concert cancelled. ぴあアリーナMM, Nov 20. Your tickets will be refunded to your card.",
			jaParts: [2]string{"公演中止になりました。", "【11/20】ぴあアリーナMM公演のチケット代金はカードに返金します。"},
			enParts: [2]string{"Concert cancelled.", "ぴあアリーナMM, Nov 20. Your tickets will be refunded to your card."},
		},
		{
			name: "order refunded", typ: entity.NotificationTypeOrderRefunded, subject: order,
			loaded:   entity.LoadedSubject{Order: refundedOrder()},
			wantLink: "/orders/order-1", wantTag: "order_refunded-order-1",
			jaBody:  "12,000円をカードに返金しました。【11/20】ぴあアリーナMM公演のチケット代金です。",
			enBody:  "JPY 12,000 refunded to your card. Tickets for ぴあアリーナMM, Nov 20.",
			jaParts: [2]string{"12,000円をカードに返金しました。", "【11/20】ぴあアリーナMM公演のチケット代金です。"},
			enParts: [2]string{"JPY 12,000 refunded to your card.", "Tickets for ぴあアリーナMM, Nov 20."},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			n := &entity.Notification{Type: tt.typ, Subject: tt.subject}

			ja := n.Message("ja", messageSubject(tt.loaded))
			assert.Equal(t, entity.NotificationBody{Headline: tt.jaParts[0], Detail: tt.jaParts[1], TourTitle: "前世 2026"}, ja.Body)
			assert.Equal(t, tt.jaBody+tour, ja.Payload().Body)

			en := n.Message("en", messageSubject(tt.loaded))
			assert.Equal(t, entity.NotificationBody{Headline: tt.enParts[0], Detail: tt.enParts[1], TourTitle: "前世 2026"}, en.Body)
			assert.Equal(t, tt.enBody+tour, en.Payload().Body)

			for _, got := range []*entity.NotificationMessage{ja, en} {
				assert.Equal(t, "ヨルシカ", got.Title)
				assert.Equal(t, tt.wantLink, got.Link)
				assert.Equal(t, tt.wantTag, got.Tag)
				assert.Equal(t, tt.wantLink, got.Payload().Data[entity.NotificationDataKeyURL])
			}
		})
	}
}

func TestNotification_Message(t *testing.T) {
	t.Parallel()

	cancelled := func(artists ...*entity.Artist) *entity.LoadedSubject {
		c := messageConcert()
		c.Artists = artists
		return messageSubject(entity.LoadedSubject{Order: &entity.Order{ID: "order-1"}, Concerts: []*entity.Concert{c}})
	}
	a := &entity.Artist{ID: "a", Name: "A"}
	b := &entity.Artist{ID: "b", Name: "B"}
	concertCancelled := &entity.Notification{Type: entity.NotificationTypeConcertCancelled, Subject: entity.NotificationSubject{OrderID: "order-1"}}

	t.Run("lottery loss in Japanese", func(t *testing.T) {
		// @spec components/entity/notification "Lottery loss in Japanese"
		t.Parallel()
		n := &entity.Notification{Type: entity.NotificationTypeLotteryLoss, Subject: entity.NotificationSubject{LotteryEntryID: "entry-1"}}

		got := n.Message("ja", messageSubject(entity.LoadedSubject{
			LotteryEntry: &entity.LotteryEntry{LostReason: entity.LotteryEntryLostReasonNotDrawn},
		}))

		assert.Equal(t, "ヨルシカ", got.Title)
		assert.Equal(t, entity.NotificationBody{Headline: "抽選は落選となりました。", Detail: "【11/20】ぴあアリーナMM", TourTitle: "前世 2026"}, got.Body)
	})

	t.Run("resale result names the concert", func(t *testing.T) {
		// @spec components/entity/notification "Resale result names the concert"
		t.Parallel()
		n := &entity.Notification{Type: entity.NotificationTypeResaleEntryLost, Subject: entity.NotificationSubject{ResaleEntryID: "entry-1"}}

		got := n.Message("ja", messageSubject(entity.LoadedSubject{
			ResaleEntry: &entity.ResaleEntry{LostReason: entity.ResaleEntryLostReasonNoTicketLeft},
		}))

		assert.Equal(t, "公式リセールは落選となりました。", got.Body.Headline)
		assert.Equal(t, "【11/20】ぴあアリーナMM", got.Body.Detail)
	})

	t.Run("a headline ending in !!", func(t *testing.T) {
		// @spec components/entity/notification "A headline ending in !!"
		t.Parallel()
		n := &entity.Notification{Type: entity.NotificationTypeLotteryWin, Subject: entity.NotificationSubject{OrderID: "order-1"}}

		got := n.Message("ja", messageSubject(entity.LoadedSubject{Order: &entity.Order{ID: "order-1"}})).Payload()

		assert.Equal(t, "チケット当選!! 【11/20】ぴあアリーナMM\n前世 2026", got.Body)
	})

	t.Run("a headline ending in 。", func(t *testing.T) {
		// @spec components/entity/notification "A headline ending in 。"
		t.Parallel()
		n := &entity.Notification{Type: entity.NotificationTypeLotteryLoss, Subject: entity.NotificationSubject{LotteryEntryID: "entry-1"}}

		got := n.Message("ja", messageSubject(entity.LoadedSubject{
			LotteryEntry: &entity.LotteryEntry{LostReason: entity.LotteryEntryLostReasonNotDrawn},
		})).Payload()

		assert.Equal(t, "抽選は落選となりました。【11/20】ぴあアリーナMM\n前世 2026", got.Body)
	})

	t.Run("nothing to add to the headline", func(t *testing.T) {
		// @spec components/entity/notification "Nothing to add to the headline"
		t.Parallel()
		n := &entity.Notification{Type: entity.NotificationTypeNewConcerts, Subject: entity.NotificationSubject{ArtistID: "artist-1", EventIDs: []string{"event-1"}}}

		got := n.Message("ja", messageSubject(entity.LoadedSubject{Artist: &entity.Artist{ID: "artist-1", Name: "ヨルシカ"}}))

		assert.Equal(t, entity.NotificationBody{Headline: "新着ライブが1件発表されたよ!!", TourTitle: "前世 2026"}, got.Body)
	})

	t.Run("co-headlined concert", func(t *testing.T) {
		// @spec components/entity/notification "Co-headlined concert"
		t.Parallel()
		s := cancelled(a, b)
		s.Follows = []*entity.FollowedArtist{{Artist: a, Hype: entity.HypeHome}, {Artist: b, Hype: entity.HypeAway}}

		assert.Equal(t, "B", concertCancelled.Message("en", s).Title)
	})

	t.Run("equal hype keeps display order", func(t *testing.T) {
		t.Parallel()
		s := cancelled(a, b)
		s.Follows = []*entity.FollowedArtist{{Artist: b, Hype: entity.HypeHome}, {Artist: a, Hype: entity.HypeHome}}

		assert.Equal(t, "A", concertCancelled.Message("en", s).Title)
	})

	t.Run("a followed performer beats an earlier one the fan does not follow", func(t *testing.T) {
		t.Parallel()
		s := cancelled(a, b)
		s.Follows = []*entity.FollowedArtist{{Artist: b, Hype: entity.HypeWatch}}

		assert.Equal(t, "B", concertCancelled.Message("en", s).Title)
	})

	t.Run("performers not followed", func(t *testing.T) {
		// @spec components/entity/notification "Performers not followed"
		t.Parallel()
		n := &entity.Notification{Type: entity.NotificationTypeLotteryWin, Subject: entity.NotificationSubject{OrderID: "order-1"}}
		s := cancelled(a, b)

		assert.Equal(t, "A", n.Message("en", s).Title)
	})

	t.Run("language other than Japanese", func(t *testing.T) {
		// @spec components/entity/notification "Language other than Japanese"
		t.Parallel()

		assert.Equal(t, concertCancelled.Message("en", cancelled(a)).Body, concertCancelled.Message("fr", cancelled(a)).Body)
		assert.Equal(t, "Concert cancelled.", concertCancelled.Message("fr", cancelled(a)).Body.Headline)
	})

	t.Run("lapsed after resale closed", func(t *testing.T) {
		// @spec components/entity/notification "Lapsed after resale closed"
		t.Parallel()
		n := &entity.Notification{Type: entity.NotificationTypeResaleEntryLapsed, Subject: entity.NotificationSubject{ResaleEntryID: "entry-1"}}
		s := messageSubject(entity.LoadedSubject{ResaleEntry: &entity.ResaleEntry{}})
		s.Now = time.Date(2026, 11, 20, 18, 0, 0, 0, messageTZ)

		assert.Equal(t, "ぴあアリーナMM, Nov 20. The card authorization ran out.", n.Message("en", s).Body.Detail)
		assert.Equal(t, "【11/20】ぴあアリーナMM (カードの与信枠の有効期限切れ)。", n.Message("ja", s).Body.Detail)
	})

	t.Run("card not charged after resale closed", func(t *testing.T) {
		t.Parallel()
		n := &entity.Notification{Type: entity.NotificationTypeResaleEntryLost, Subject: entity.NotificationSubject{ResaleEntryID: "entry-1"}}
		s := messageSubject(entity.LoadedSubject{ResaleEntry: &entity.ResaleEntry{LostReason: entity.ResaleEntryLostReasonCardNotCharged}})
		s.Now = time.Date(2026, 11, 20, 18, 0, 0, 0, messageTZ)

		assert.NotContains(t, n.Message("en", s).Body.Detail, "apply again")
	})

	t.Run("sale start in both languages", func(t *testing.T) {
		// @spec components/entity/notification "Sale start in both languages"
		t.Parallel()
		sale := messageSale(entity.TicketSaleMethodFirstCome)
		// 10/22 23:59 in the fan's time zone, held as the instant in UTC.
		sale.SaleStartTime = time.Date(2026, 10, 22, 14, 59, 0, 0, time.UTC)
		s := messageSubject(entity.LoadedSubject{TicketSale: sale})
		n := &entity.Notification{Type: entity.NotificationTypeTicketSaleAnnouncement, Subject: entity.NotificationSubject{TicketSaleID: "sale-1", EventID: "event-1"}}

		assert.Equal(t, "チケット先着販売が10/22(木) 23:59スタート!!", n.Message("ja", s).Body.Headline)
		assert.Equal(t, "First-come sale starts Oct 22 (Thu) 23:59!", n.Message("en", s).Body.Headline)
	})

	t.Run("announcement delivered twice", func(t *testing.T) {
		// @spec components/usecase/ticket-sale/announce-discovered-sale "Announcement delivered twice"
		// A device shows one notification per tag, so the second delivery
		// replaces the first, whatever language each was rendered in.
		t.Parallel()
		s := messageSubject(entity.LoadedSubject{TicketSale: messageSale(entity.TicketSaleMethodLottery)})
		tag := func(lang, saleID string) string {
			n := &entity.Notification{Type: entity.NotificationTypeTicketSaleAnnouncement, Subject: entity.NotificationSubject{TicketSaleID: saleID, EventID: "event-1"}}
			return n.Message(lang, s).Payload().Tag
		}

		assert.NotEmpty(t, tag("ja", "sale-1"))
		assert.Equal(t, tag("ja", "sale-1"), tag("ja", "sale-1"))
		assert.Equal(t, tag("ja", "sale-1"), tag("en", "sale-1"))
		assert.NotEqual(t, tag("ja", "sale-1"), tag("ja", "sale-2"), "another sale's announcement stays")
	})

	t.Run("two reminder stages", func(t *testing.T) {
		// @spec components/entity/notification "Two reminder stages"
		t.Parallel()
		s := messageSubject(entity.LoadedSubject{TicketSale: messageSale(entity.TicketSaleMethodLottery)})
		tag := func(stage entity.ReminderStage) string {
			n := &entity.Notification{Type: entity.NotificationTypeSalesReminder, Subject: entity.NotificationSubject{TicketSaleID: "sale-1", EventID: "event-1", Stage: stage}}
			return n.Message("ja", s).Tag
		}

		assert.NotEqual(t, tag(entity.ReminderStageApplyOpen), tag(entity.ReminderStageApplyClose24H))
	})

	t.Run("same artist again", func(t *testing.T) {
		// @spec components/entity/notification "Same artist again"
		t.Parallel()
		s := messageSubject(entity.LoadedSubject{Artist: &entity.Artist{ID: "artist-1", Name: "ヨルシカ"}})
		tag := func(eventID string) string {
			n := &entity.Notification{Type: entity.NotificationTypeNewConcerts, Subject: entity.NotificationSubject{ArtistID: "artist-1", EventIDs: []string{eventID}}}
			return n.Message("ja", s).Tag
		}

		assert.Equal(t, tag("event-1"), tag("event-2"))
	})

	t.Run("ticket sale push of a discovered concert opens the timetable", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/notification "Ticket sale push for a discovered concert"
		s := messageSubject(entity.LoadedSubject{TicketSale: messageSale(entity.TicketSaleMethodLottery)})
		announcement := &entity.Notification{Type: entity.NotificationTypeTicketSaleAnnouncement, Subject: entity.NotificationSubject{TicketSaleID: "sale-1", EventID: "event-1"}}
		reminder := &entity.Notification{Type: entity.NotificationTypeSalesReminder, Subject: entity.NotificationSubject{TicketSaleID: "sale-1", EventID: "event-1", Stage: entity.ReminderStageApplyOpen}}

		assert.Equal(t, "/timetable?concert=event-1", announcement.Message("ja", s).Link)
		assert.Equal(t, "/timetable?concert=event-1", reminder.Message("ja", s).Link)
	})

	t.Run("ticket sale push of a first-party concert opens its concert page", func(t *testing.T) {
		t.Parallel()
		// @spec components/entity/notification "Ticket sale push for a first-party concert"
		c := messageConcert()
		organizer := "org-1"
		c.Series.OrganizerID = &organizer
		s := messageSubject(entity.LoadedSubject{TicketSale: messageSale(entity.TicketSaleMethodLottery), Concerts: []*entity.Concert{c}})
		announcement := &entity.Notification{Type: entity.NotificationTypeTicketSaleAnnouncement, Subject: entity.NotificationSubject{TicketSaleID: "sale-1", EventID: "event-1"}}
		reminder := &entity.Notification{Type: entity.NotificationTypeSalesReminder, Subject: entity.NotificationSubject{TicketSaleID: "sale-1", EventID: "event-1", Stage: entity.ReminderStageApplyOpen}}

		assert.Equal(t, "/concerts/event-1", announcement.Message("ja", s).Link)
		assert.Equal(t, "/concerts/event-1", reminder.Message("ja", s).Link)
	})

	t.Run("first-party concert links to its concert page", func(t *testing.T) {
		t.Parallel()
		c := messageConcert()
		organizer := "org-1"
		c.Series.OrganizerID = &organizer
		s := messageSubject(entity.LoadedSubject{Order: &entity.Order{ID: "order-1"}, Concerts: []*entity.Concert{c}})

		assert.Equal(t, "/concerts/event-1", concertCancelled.Message("ja", s).Link)
	})
}
