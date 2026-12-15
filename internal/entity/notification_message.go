package entity

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// LoadedSubject holds what rendering a Notification reads: the records its
// subject names, loaded by the usecase, the fan's follows and time zone, and
// the current time.
type LoadedSubject struct {
	// Artist is the subject's artist; set for new_concerts only.
	Artist *Artist
	// Concerts are the subject's concerts with their Series, Venue and Artists:
	// the matched concerts for new_concerts, and otherwise the one concert the
	// Notification is about.
	Concerts []*Concert
	// TicketSale is the subject's sale; set for ticket sale types only.
	TicketSale *TicketSale
	// Order is the subject's Order; set for win, cancellation and refund types.
	Order *Order
	// LotteryEntry is the subject's entry; set for lottery_loss only.
	LotteryEntry *LotteryEntry
	// ResaleEntry is the subject's entry; set for resale entry types only.
	ResaleEntry *ResaleEntry
	// Follows are the fan's followed artists with their hype levels.
	Follows []*FollowedArtist
	// TimeZone is the fan's time zone (see [TimeZoneOf]).
	TimeZone *time.Location
	// Now is the current time, read by the usecase.
	Now time.Time
}

// Copy keys: one per row of the message table. Each names a type, narrowed by
// the sale's method and stage or by why the entry ended.
const (
	copyNewConcerts           = "new_concerts"
	copyNewConcert            = "new_concert"
	copyAnnounceFirstCome     = "announce_first_come"
	copyAnnounceLottery       = "announce_lottery"
	copyFoundOpenFirstCome    = "found_open_first_come"
	copyFoundOpenLottery      = "found_open_lottery"
	copyApplyOpenFirstCome    = "apply_open_first_come"
	copyApplyOpenLottery      = "apply_open_lottery"
	copyApplyClose24H         = "apply_close_24h"
	copyLotteryWin            = "lottery_win"
	copyResaleWin             = "resale_win"
	copyLotteryNotDrawn       = "lottery_not_drawn"
	copyLotteryNotCharged     = "lottery_not_charged"
	copyLotteryCancelled      = "lottery_concert_cancelled"
	copyResaleLapsed          = "resale_lapsed"
	copyResaleNoTicketLeft    = "resale_no_ticket_left"
	copyResaleConcertCanceled = "resale_concert_cancelled"
	copyResalePaymentFailed   = "resale_payment_failed"
	copyResaleListingCanceled = "resale_listing_cancelled"
	copyConcertCancelled      = "concert_cancelled"
	copyOrderRefunded         = "order_refunded"
)

// notificationCopy is the fixed text of one row of the message table.
type notificationCopy struct {
	// headline states what happened.
	headline string
	// detail states the concert, the reason, the charge or the refund; empty
	// when the headline says everything.
	detail string
}

// notificationCopies holds the fixed text of each message by language and copy
// key. Its placeholders are {n}, {start}, {end}, {date}, {venue} and {amount}.
var notificationCopies = map[string]map[string]notificationCopy{
	"ja": {
		copyNewConcerts:           {headline: "新着ライブが{n}件発表されたよ!!"},
		copyNewConcert:            {headline: "新着ライブが{n}件発表されたよ!!"},
		copyAnnounceFirstCome:     {headline: "チケット先着販売が{start}スタート!!"},
		copyAnnounceLottery:       {headline: "チケット抽選受付が{start}スタート!!"},
		copyFoundOpenFirstCome:    {headline: "チケット先着販売中!!", detail: "{end}まで"},
		copyFoundOpenLottery:      {headline: "チケット抽選受付中!!", detail: "締切は{end}"},
		copyApplyOpenFirstCome:    {headline: "まもなくチケット先着!!", detail: "{start}から"},
		copyApplyOpenLottery:      {headline: "チケット抽選受付スタート!!", detail: "締切は{end}"},
		copyApplyClose24H:         {headline: "まもなく抽選締切!!", detail: "{end}まで"},
		copyLotteryWin:            {headline: "チケット当選!!", detail: "【{date}】{venue}"},
		copyResaleWin:             {headline: "公式リセールに当選!!", detail: "【{date}】{venue}"},
		copyLotteryNotDrawn:       {headline: "抽選は落選となりました。", detail: "【{date}】{venue}"},
		copyLotteryNotCharged:     {headline: "当選を取り消しました。", detail: "【{date}】{venue}公演のカード決済ができませんでした。"},
		copyLotteryCancelled:      {headline: "公演中止のため抽選を終了しました。", detail: "【{date}】{venue}公演への請求はありません。"},
		copyResaleLapsed:          {headline: "リセール申し込みが期限切れ。", detail: "【{date}】{venue} (カードの与信枠の有効期限切れ)。"},
		copyResaleNoTicketLeft:    {headline: "公式リセールは落選となりました。", detail: "【{date}】{venue}"},
		copyResaleConcertCanceled: {headline: "公演中止のためリセールは終了しました。", detail: "【{date}】{venue}公演への請求はありません。"},
		copyResalePaymentFailed:   {headline: "リセール当選を取り消しました。", detail: "【{date}】{venue}公演の決済を完了できませんでした。請求はありません。"},
		copyResaleListingCanceled: {headline: "リセール当選を取り消しました。", detail: "【{date}】{venue}公演のチケットを販売できなくなりました。お支払い分はカードに返金します。"},
		copyConcertCancelled:      {headline: "公演中止になりました。", detail: "【{date}】{venue}公演のチケット代金はカードに返金します。"},
		copyOrderRefunded:         {headline: "{amount}円をカードに返金しました。", detail: "【{date}】{venue}公演のチケット代金です。"},
	},
	"en": {
		copyNewConcerts:           {headline: "{n} new concerts found"},
		copyNewConcert:            {headline: "{n} new concert found"},
		copyAnnounceFirstCome:     {headline: "First-come sale starts {start}!"},
		copyAnnounceLottery:       {headline: "Ticket lottery opens {start}!"},
		copyFoundOpenFirstCome:    {headline: "First-come sale is on!", detail: "Until {end}."},
		copyFoundOpenLottery:      {headline: "Ticket lottery is open!", detail: "Closes {end}."},
		copyApplyOpenFirstCome:    {headline: "First-come sale starts soon, at {start}!"},
		copyApplyOpenLottery:      {headline: "Ticket lottery is open!", detail: "Closes {end}."},
		copyApplyClose24H:         {headline: "Ticket lottery closes soon: {end}"},
		copyLotteryWin:            {headline: "You won the ticket lottery!", detail: "{venue}, {date}."},
		copyResaleWin:             {headline: "You won the official resale!", detail: "{venue}, {date}."},
		copyLotteryNotDrawn:       {headline: "Your lottery entry was not drawn.", detail: "{venue}, {date}."},
		copyLotteryNotCharged:     {headline: "Your win was cancelled: your card could not be charged.", detail: "{venue}, {date}."},
		copyLotteryCancelled:      {headline: "Concert cancelled, so your lottery entry ended.", detail: "{venue}, {date}. You were not charged."},
		copyResaleLapsed:          {headline: "Your resale entry expired.", detail: "{venue}, {date}. The card authorization ran out."},
		copyResaleNoTicketLeft:    {headline: "Your resale entry was not drawn.", detail: "{venue}, {date}."},
		copyResaleConcertCanceled: {headline: "Concert cancelled, so the resale ended.", detail: "{venue}, {date}. You were not charged."},
		copyResalePaymentFailed:   {headline: "Your resale win was cancelled: the payment could not be completed.", detail: "{venue}, {date}. You were not charged."},
		copyResaleListingCanceled: {headline: "Your resale win was cancelled: the ticket could no longer be sold.", detail: "{venue}, {date}. The amount charged is refunded to your card."},
		copyConcertCancelled:      {headline: "Concert cancelled.", detail: "{venue}, {date}. Your tickets will be refunded to your card."},
		copyOrderRefunded:         {headline: "JPY {amount} refunded to your card.", detail: "Tickets for {venue}, {date}."},
	},
}

// Sentences added to a text while resale of the event is open, by language.
var (
	resaleApplyAgain = map[string]string{
		"ja": "再度お申し込みください。",
		"en": " Please apply again.",
	}
	resaleApplyAgainWithCard = map[string]string{
		"ja": "別のカードで再度お申し込みいただけます。",
		"en": " You can apply again with another card.",
	}
)

const (
	// ticketsLink opens the Tickets screen.
	ticketsLink = "/tickets"
	// ResaleEntriesLink opens the fan's resale entries.
	ResaleEntriesLink = "/resale-entries"
)

// Stamp writes into the payload's data what tells the stored Notification
// apart: its id and its type, so the service worker can report an interaction
// with it by type, and for a sales reminder the sale and the milestone
// (lower case), so a fan's reaction can be told apart by milestone. It is
// called once the Notification is stored and has its id.
func (n *Notification) Stamp(p *NotificationPayload) {
	if p.Data == nil {
		p.Data = map[string]string{}
	}
	p.Data[NotificationDataKeyNotificationID] = n.ID
	p.Data[NotificationDataKeyType] = string(n.Type)
	if n.Type == NotificationTypeSalesReminder {
		p.Data[NotificationDataKeyTicketSaleID] = n.Subject.TicketSaleID
		p.Data[NotificationDataKeyMilestone] = strings.ToLower(n.Subject.Stage.String())
	}
}

// NotificationMessage is a Notification rendered in a fan's language: what a
// screen lists and what a push carries.
type NotificationMessage struct {
	// Title is the artist's name alone, so a phone shows it whole on its one
	// line.
	Title string
	// Body is the body in its parts.
	Body NotificationBody
	// Link is the in-app link the message opens; it does not depend on the
	// language.
	Link string
	// Tag groups the messages that replace each other on a device.
	Tag string
}

// NotificationBody is the body of a [NotificationMessage] in the three parts a
// screen can show on their own.
type NotificationBody struct {
	// Headline states what happened.
	Headline string
	// Detail states the concert, the reason, the charge or the refund; empty
	// when the headline says everything.
	Detail string
	// TourTitle is the title of the concert's Series; empty without one.
	TourTitle string
}

// Text joins the parts into the one text a device shows: the headline first,
// since a collapsed notification shows only the start, then the detail when
// there is one, directly after 。 and after a space otherwise, then a line
// break and the tour title.
func (b NotificationBody) Text() string {
	text := b.Headline
	if b.Detail != "" {
		if !strings.HasSuffix(text, "。") {
			text += " "
		}
		text += b.Detail
	}
	return text + "\n" + b.TourTitle
}

// Payload is m as pushed to a device.
func (m *NotificationMessage) Payload() *NotificationPayload {
	return NewNotificationPayload(m.Title, m.Body.Text(), m.Link, m.Tag)
}

// Message renders n from the records of s in lang, which falls back to English
// for anything but Japanese. It reads nothing and holds no clock. s holds what
// the type's subject names.
func (n *Notification) Message(lang string, s *LoadedSubject) *NotificationMessage {
	if lang != "ja" {
		lang = "en"
	}
	concert := s.concert()
	text := notificationCopies[lang][n.copyKey(s)]
	// Only a row with a detail takes the invitation to apply again.
	text.detail += n.textTail(lang, s, concert)
	tour := ""
	if concert.Series != nil {
		tour = concert.Series.Title
	}
	return &NotificationMessage{
		Title: s.titleArtist(n.Type, concert),
		Body: NotificationBody{
			Headline:  s.fill(lang, text.headline, concert),
			Detail:    s.fill(lang, text.detail, concert),
			TourTitle: tour,
		},
		Link: n.link(s, concert),
		Tag:  n.tag(),
	}
}

// concert returns the concert the message is about: the earliest of the
// matched concerts, and otherwise the only one.
func (s *LoadedSubject) concert() *Concert {
	return EarliestConcert(s.Concerts)
}

// copyKey selects the row of the message table.
func (n *Notification) copyKey(s *LoadedSubject) string {
	switch n.Type {
	case NotificationTypeNewConcerts:
		if len(s.Concerts) == 1 {
			return copyNewConcert
		}
		return copyNewConcerts
	case NotificationTypeTicketSaleAnnouncement:
		return announcementCopyKey(s.TicketSale)
	case NotificationTypeSalesReminder:
		return n.reminderCopyKey(s)
	case NotificationTypeLotteryWin:
		return copyLotteryWin
	case NotificationTypeResaleWin:
		return copyResaleWin
	case NotificationTypeLotteryLoss:
		return lotteryLossCopyKey(s.LotteryEntry.LostReason)
	case NotificationTypeResaleEntryLapsed:
		return copyResaleLapsed
	case NotificationTypeResaleEntryLost:
		return resaleLostCopyKey(s.ResaleEntry.LostReason)
	case NotificationTypeConcertCancelled:
		return copyConcertCancelled
	default:
		return copyOrderRefunded
	}
}

// announcementCopyKey selects the row of a sale's announcement. A sale whose
// start time is before its find time was already open when discovery found
// it, so it takes the "found open" row of its method; any other takes the row
// that announces its start. The choice reads only the stored sale, so a
// Notification reads the same whenever it is rendered.
func announcementCopyKey(sale *TicketSale) string {
	foundOpen := sale.FindTime != nil && sale.SaleStartTime.Before(*sale.FindTime)
	switch {
	case sale.Method == TicketSaleMethodFirstCome && foundOpen:
		return copyFoundOpenFirstCome
	case sale.Method == TicketSaleMethodFirstCome:
		return copyAnnounceFirstCome
	case foundOpen:
		return copyFoundOpenLottery
	default:
		return copyAnnounceLottery
	}
}

// reminderCopyKey selects the row of a sales reminder: by its stage and, at
// the opening, by the sale's method.
func (n *Notification) reminderCopyKey(s *LoadedSubject) string {
	switch {
	case n.Subject.Stage == ReminderStageApplyClose24H:
		return copyApplyClose24H
	case s.TicketSale.Method == TicketSaleMethodFirstCome:
		return copyApplyOpenFirstCome
	default:
		return copyApplyOpenLottery
	}
}

// lotteryLossCopyKey selects the row of a lottery loss by its lost reason.
func lotteryLossCopyKey(reason LotteryEntryLostReason) string {
	switch reason {
	case LotteryEntryLostReasonCardNotCharged:
		return copyLotteryNotCharged
	case LotteryEntryLostReasonConcertCancelled:
		return copyLotteryCancelled
	default:
		return copyLotteryNotDrawn
	}
}

// resaleLostCopyKey selects the row of a lost resale entry by its lost reason.
func resaleLostCopyKey(reason ResaleEntryLostReason) string {
	switch reason {
	case ResaleEntryLostReasonConcertCancelled:
		return copyResaleConcertCanceled
	case ResaleEntryLostReasonCardNotCharged, ResaleEntryLostReasonPaymentNotCompletedBeforeShow:
		return copyResalePaymentFailed
	case ResaleEntryLostReasonListingCancelled:
		return copyResaleListingCanceled
	default:
		return copyResaleNoTicketLeft
	}
}

// textTail is the invitation to apply again while resale of the event is
// open: for a lapsed entry, and for a lost entry whose card could not be
// charged.
func (n *Notification) textTail(lang string, s *LoadedSubject, c *Concert) string {
	var tail map[string]string
	switch {
	case n.Type == NotificationTypeResaleEntryLapsed:
		tail = resaleApplyAgain
	case n.Type == NotificationTypeResaleEntryLost && s.ResaleEntry.LostReason == ResaleEntryLostReasonCardNotCharged:
		tail = resaleApplyAgainWithCard
	default:
		return ""
	}
	deadline, ok := ResaleDeadlineOf(&c.Event)
	if !ok || !s.Now.Before(deadline) || c.HasPublishState(PublishStateCancelled) {
		return ""
	}
	return tail[lang]
}

// titleArtist is the title: the subject's artist for
// new_concerts, and otherwise the performer the fan follows at the highest
// hype level, the earliest in display order among equals, or the first
// performer when the fan follows none.
func (s *LoadedSubject) titleArtist(typ NotificationType, c *Concert) string {
	if typ == NotificationTypeNewConcerts {
		return s.Artist.Name
	}
	hypes := make(map[string]Hype, len(s.Follows))
	for _, f := range s.Follows {
		hypes[f.Artist.ID] = f.Hype
	}
	var (
		name     string
		best     Hype
		followed bool
	)
	for _, a := range c.Artists {
		h, ok := hypes[a.ID]
		switch {
		case name == "":
			name, best, followed = a.Name, h, ok
		case ok && (!followed || h.IsAbove(best)):
			name, best, followed = a.Name, h, true
		}
	}
	return name
}

// fill replaces the text's placeholders.
func (s *LoadedSubject) fill(lang, text string, c *Concert) string {
	var start, end, amount string
	if s.TicketSale != nil {
		start = formatNotificationTime(s.TicketSale.SaleStartTime, s.TimeZone, lang)
		end = formatNotificationTime(s.TicketSale.SaleEndTime, s.TimeZone, lang)
	}
	if s.Order != nil && s.Order.Refund != nil {
		amount = FormatYen(s.Order.Refund.Amount)
	}
	return strings.NewReplacer(
		"{n}", strconv.Itoa(len(s.Concerts)),
		"{start}", start,
		"{end}", end,
		"{date}", formatConcertDate(c.LocalDate, lang),
		"{venue}", c.VenueName(),
		"{amount}", amount,
	).Replace(text)
}

// link is the in-app link the message opens; it does not depend on the
// language.
func (n *Notification) link(s *LoadedSubject, c *Concert) string {
	switch n.Type {
	case NotificationTypeNewConcerts, NotificationTypeLotteryLoss, NotificationTypeConcertCancelled,
		NotificationTypeTicketSaleAnnouncement, NotificationTypeSalesReminder:
		// A first-party concert has a concert page; a discovered one has
		// none, so it opens on the timetable.
		if c.Series != nil && c.Series.IsFirstParty() {
			return "/concerts/" + c.ID
		}
		return "/timetable?concert=" + c.ID
	case NotificationTypeLotteryWin, NotificationTypeResaleWin:
		return ticketsLink
	case NotificationTypeResaleEntryLapsed, NotificationTypeResaleEntryLost:
		return ResaleEntriesLink
	default:
		return "/orders/" + n.Subject.OrderID
	}
}

// tag groups the messages that replace each other on a device: one per artist
// for new_concerts, one per TicketSale for an announcement, one per TicketSale
// and stage for a reminder, and one per type and subject otherwise.
func (n *Notification) tag() string {
	switch n.Type {
	case NotificationTypeNewConcerts:
		return "concert-" + n.Subject.ArtistID
	case NotificationTypeTicketSaleAnnouncement:
		return "ticket-sale-" + n.Subject.TicketSaleID
	case NotificationTypeSalesReminder:
		return fmt.Sprintf("ticket-sale-%s-stage-%d", n.Subject.TicketSaleID, n.Subject.Stage)
	case NotificationTypeLotteryLoss:
		return string(n.Type) + "-" + n.Subject.LotteryEntryID
	case NotificationTypeResaleEntryLapsed, NotificationTypeResaleEntryLost:
		return string(n.Type) + "-" + n.Subject.ResaleEntryID
	default:
		return string(n.Type) + "-" + n.Subject.OrderID
	}
}

// WeekdaysJA are the Japanese weekday abbreviations, indexed by time.Weekday.
var WeekdaysJA = [7]string{"日", "月", "火", "水", "木", "金", "土"}

// formatNotificationTime formats t in tz: "10/22(木) 23:59" in Japanese and
// "Oct 22 (Thu) 23:59" in English.
func formatNotificationTime(t time.Time, tz *time.Location, lang string) string {
	local := t.In(tz)
	if lang == "ja" {
		return fmt.Sprintf("%d/%d(%s) %s", int(local.Month()), local.Day(), WeekdaysJA[local.Weekday()], local.Format("15:04"))
	}
	return local.Format("Jan 2 (Mon) 15:04")
}

// formatConcertDate formats a concert's date: "11/3" in Japanese and "Nov 3"
// in English.
func formatConcertDate(d time.Time, lang string) string {
	if lang == "ja" {
		return fmt.Sprintf("%d/%d", int(d.Month()), d.Day())
	}
	return d.Format("Jan 2")
}

// FormatYen formats an amount with thousands separators: 6000 -> "6,000".
func FormatYen(amount int64) string {
	s := strconv.FormatInt(amount, 10)
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// fallbackTimeZone is the time zone of a fan with none set or an unknown one.
const fallbackTimeZone = "Asia/Tokyo"

// TimeZoneOf parses an IANA time zone name. It never returns nil: an empty or
// unrecognised name falls back to Asia/Tokyo, then UTC when tzdata is missing.
func TimeZoneOf(name string) *time.Location {
	if strings.TrimSpace(name) != "" {
		if tz, err := time.LoadLocation(name); err == nil {
			return tz
		}
	}
	if tz, err := time.LoadLocation(fallbackTimeZone); err == nil {
		return tz
	}
	return time.UTC
}
