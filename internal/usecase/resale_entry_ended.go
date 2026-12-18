package usecase

import (
	"context"
	"fmt"
	"strings"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"

	"github.com/liverty-music/backend/internal/entity"
)

// resaleEntryEndedContent is everything the lapse and loss copy shows.
type resaleEntryEndedContent struct {
	concert  *entity.Concert
	seatType string
	count    int
	state    entity.ResaleEntryState
	reason   entity.ResaleEntryLostReason
	// resaleOpen is true while the event's resale is still open.
	resaleOpen bool
}

// WorkflowSendResaleEntryEnded is the registered name of
// NotificationUseCase.RunSendResaleEntryEnded.
const WorkflowSendResaleEntryEnded = "send-resale-entry-ended"

// ResaleEntryEndedRequest is the input of send-resale-entry-ended.
type ResaleEntryEndedRequest struct {
	// EntryID is the ResaleEntry announced Lapsed or Lost.
	EntryID string `json:"entry_id"`
}

// SendResaleEntryEnded implements [NotificationUseCase].
func (uc *notificationUseCase) SendResaleEntryEnded(ctx context.Context, entryID entity.ResaleEntryID) error {
	return uc.startEmailWorkflow(ctx, WorkflowSendResaleEntryEnded, string(entryID), ResaleEntryEndedRequest{EntryID: string(entryID)})
}

// RunSendResaleEntryEnded implements [NotificationUseCase].
func (uc *notificationUseCase) RunSendResaleEntryEnded(ctx context.Context, f Flow, in ResaleEntryEndedRequest) (struct{}, error) {
	d := uc.orderConfirmation
	out, err := SendEmail(ctx, f, d.Email, EmailRequest[renderedEmail]{
		Kind: entity.EmailKindResaleEntryEnded,
		Prepare: func(ctx context.Context) (renderedEmail, bool, error) {
			return uc.prepareResaleEntryEnded(ctx, entity.ResaleEntryID(in.EntryID))
		},
		Send: func(ctx context.Context, emailID string, c renderedEmail) (string, error) {
			return d.ResaleEntryMailer.SendEndedEmail(ctx, emailID, entity.ResaleEntryID(in.EntryID), c.To,
				entity.ResaleEntryEndedEmail{Subject: c.Subject, TextBody: c.TextBody})
		},
	})
	if err != nil {
		return struct{}{}, err
	}
	// Named after the type and the entry, so a repeated announcement pushes
	// once.
	return struct{}{}, startPush(ctx, f, in.EntryID, out.Content.Push)
}

// prepareResaleEntryEnded reads the entry, its user, TicketStock and concert
// and renders the ended email. An entry in another state sends and pushes
// nothing; one whose email was recorded as sent before the send times stopped
// being written is only pushed.
func (uc *notificationUseCase) prepareResaleEntryEnded(ctx context.Context, entryID entity.ResaleEntryID) (renderedEmail, bool, error) {
	d := uc.orderConfirmation
	entry, err := d.ResaleEntries.Get(ctx, entryID)
	if err != nil {
		return renderedEmail{}, false, err
	}
	if !entry.NeedsEndedEmail() {
		return renderedEmail{}, false, nil
	}
	user, err := d.Users.Get(ctx, string(entry.Order.UserID))
	if err != nil {
		return renderedEmail{}, false, err
	}
	now := d.Now()
	stock, err := d.Stocks.Get(ctx, entry.Order.TicketStockID, now)
	if err != nil {
		return renderedEmail{}, false, err
	}
	concerts, err := d.Concerts.ListByIDs(ctx, []string{stock.EventID})
	if err != nil {
		return renderedEmail{}, false, err
	}
	if len(concerts) == 0 {
		return renderedEmail{}, false, apperr.New(codes.NotFound, "the entry's concert was not found")
	}
	content := resaleEntryEndedContent{
		concert:  concerts[0],
		seatType: stock.SeatType.Name,
		count:    entry.Order.TicketCount,
		state:    entry.State,
		reason:   entry.LostReason,
	}
	content.resaleOpen = stock.IsResaleOpenAt(now, &concerts[0].Event)

	notificationType := entity.NotificationTypeResaleEntryLost
	if entry.State == entity.ResaleEntryStateLapsed {
		notificationType = entity.NotificationTypeResaleEntryLapsed
	}
	email := content.email(user.EmailLanguage())
	return renderedEmail{
		To: user.Email, Subject: email.Subject, TextBody: email.TextBody,
		Push: &DeliverRequest{UserID: user.ID, Type: notificationType,
			Subject: entity.NotificationSubject{ResaleEntryID: string(entry.ID)}},
	}, entry.EndedEmailDue(), nil
}

// concertTitle is the concert's series title, or empty.
func (c resaleEntryEndedContent) concertTitle() string {
	if c.concert.Series == nil {
		return ""
	}
	return c.concert.Series.Title
}

// lead is the first paragraph, which says why the entry ended, and
// whether the fan is invited to apply again.
func (c resaleEntryEndedContent) lead(lang string) (subject, lead string, applyAgain bool) {
	en := lang == "en"
	switch {
	case c.state == entity.ResaleEntryStateLapsed:
		if en {
			return "[Liverty Music] Your official resale application has expired",
				"The card authorization for your official resale application expired before a ticket was found, so your application ended.", c.resaleOpen
		}
		return "【Liverty Music】公式リセールのお申し込みの期限切れのお知らせ",
			"公式リセールのお申し込みは、チケットが見つかる前にカードの与信の有効期限が来たため終了しました。", c.resaleOpen
	case c.reason == entity.ResaleEntryLostReasonConcertCancelled:
		if en {
			return "[Liverty Music] Official resale ended: the concert was cancelled",
				"The concert was cancelled, so your official resale application ended.", false
		}
		return "【Liverty Music】公演中止による公式リセールの終了のお知らせ",
			"公演が中止となったため、公式リセールのお申し込みは終了しました。", false
	case c.reason == entity.ResaleEntryLostReasonCardNotCharged:
		if en {
			return "[Liverty Music] Your official resale win was cancelled",
				"Your official resale application won, but your card could not be charged, so the win was cancelled.", c.resaleOpen
		}
		return "【Liverty Music】公式リセールの当選の取り消しのお知らせ",
			"公式リセールに当選しましたが、カードで決済できなかったため、当選を取り消しました。", c.resaleOpen
	case c.reason == entity.ResaleEntryLostReasonPaymentNotCompletedBeforeShow:
		if en {
			return "[Liverty Music] Your official resale win was cancelled",
				"Your official resale application won, but because of a problem at the payment provider the payment could not be completed before the show, so the win was cancelled.", false
		}
		return "【Liverty Music】公式リセールの当選の取り消しのお知らせ",
			"公式リセールに当選しましたが、決済事業者の障害により開演までに決済を完了できなかったため、当選を取り消しました。", false
	case c.reason == entity.ResaleEntryLostReasonListingCancelled:
		if en {
			return "[Liverty Music] Your official resale win was cancelled",
				"Your official resale application won, but the ticket allocated to it could no longer be sold, so the win was cancelled.", false
		}
		return "【Liverty Music】公式リセールの当選の取り消しのお知らせ",
			"公式リセールに当選しましたが、お申し込みに割り当てたチケットを販売できなくなったため、当選を取り消しました。", false
	default:
		if en {
			return "[Liverty Music] Your official resale result",
				"No resale ticket was left for your application at the last draw.", false
		}
		return "【Liverty Music】公式リセールの抽選結果のお知らせ",
			"最終抽選までにお申し込みに割り当てられるリセールチケットがありませんでした。", false
	}
}

// email renders the ended email in lang ("ja" or "en").
func (c resaleEntryEndedContent) email(lang string) entity.ResaleEntryEndedEmail {
	subject, lead, applyAgain := c.lead(lang)
	venue := orderConfirmationContent{concert: c.concert}.venueName()
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n", lead)
	if lang == "en" {
		c.writeEnglish(&b, venue, applyAgain)
	} else {
		c.writeJapanese(&b, venue, applyAgain)
	}
	return entity.ResaleEntryEndedEmail{Subject: subject, TextBody: b.String()}
}

// writeEnglish writes the English body after the lead: the concert, the
// application, the payment and, when it applies, the invitation to apply again
// or the notice that resale closed.
func (c resaleEntryEndedContent) writeEnglish(b *strings.Builder, venue string, applyAgain bool) {
	date := c.concert.LocalDate
	fmt.Fprintf(b, "[Concert]\n%s\nDate: %s\nVenue: %s\n\n", c.concertTitle(), date.Format("Jan 2, 2006 (Mon)"), venue)
	fmt.Fprintf(b, "[Your application]\nSeat type: %s\nTickets: %d\n\n", c.seatType, c.count)
	if c.reason == entity.ResaleEntryLostReasonListingCancelled {
		fmt.Fprintf(b, "[Payment]\nThe amount charged to your card is refunded to your card in full. How long the refund takes to show on your card statement depends on your card issuer.\n")
	} else {
		fmt.Fprintf(b, "[Payment]\nYour card was not charged. The amount held on your card is given back; it may still show on your card statement for a few days.\n")
	}
	switch {
	case applyAgain && c.reason == entity.ResaleEntryLostReasonCardNotCharged:
		fmt.Fprintf(b, "\nResale for this concert is still open. You can apply again with another card:\n%s\n", entity.ResaleEntriesLink)
	case applyAgain:
		fmt.Fprintf(b, "\nResale for this concert is still open. You can apply again:\n%s\n", entity.ResaleEntriesLink)
	case c.resaleClosedNotice():
		fmt.Fprintf(b, "\nResale for this concert has closed.\n")
	}
}

// writeJapanese writes the Japanese body after the lead, as writeEnglish does
// in English.
func (c resaleEntryEndedContent) writeJapanese(b *strings.Builder, venue string, applyAgain bool) {
	date := c.concert.LocalDate
	fmt.Fprintf(b, "■ 公演\n%s\n日時: %d/%d/%d(%s)\n会場: %s\n\n",
		c.concertTitle(), date.Year(), int(date.Month()), date.Day(), entity.WeekdaysJA[date.Weekday()], venue)
	fmt.Fprintf(b, "■ お申し込み内容\n席種: %s\n枚数: %d枚\n\n", c.seatType, c.count)
	if c.reason == entity.ResaleEntryLostReasonListingCancelled {
		fmt.Fprintf(b, "■ お支払い\nカードでお支払いいただいた金額は、全額をカードに返金します。返金がカードのご利用明細に反映されるまでの期間は、カード会社によって異なります。\n")
	} else {
		fmt.Fprintf(b, "■ お支払い\nカードへの請求はありません。カードで確保していた金額は解放されます。カードのご利用明細には数日間表示される場合があります。\n")
	}
	switch {
	case applyAgain && c.reason == entity.ResaleEntryLostReasonCardNotCharged:
		fmt.Fprintf(b, "\nこの公演の公式リセールは受付中です。別のカードで再度お申し込みいただけます。\n%s\n", entity.ResaleEntriesLink)
	case applyAgain:
		fmt.Fprintf(b, "\nこの公演の公式リセールは受付中です。再度お申し込みいただけます。\n%s\n", entity.ResaleEntriesLink)
	case c.resaleClosedNotice():
		fmt.Fprintf(b, "\nこの公演の公式リセールの受付は終了しました。\n")
	}
}

// resaleClosedNotice reports whether the email says resale closed: the entry
// is Lost for a reason that resale reopening could have changed, which is not
// a cancelled concert or listing.
func (c resaleEntryEndedContent) resaleClosedNotice() bool {
	return c.state == entity.ResaleEntryStateLost &&
		c.reason != entity.ResaleEntryLostReasonConcertCancelled &&
		c.reason != entity.ResaleEntryLostReasonListingCancelled
}
