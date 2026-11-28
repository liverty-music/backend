package usecase

// disputeRefundTerms is the 返品特約 (no-returns term) a dispute's evidence
// shows: what the fan agreed to on the purchase confirmation screen, quoted as
// the fan app publishes it, with the terms of service's own wording and the
// date they were last updated. The terms are not versioned per Order, so the
// evidence quotes the text published now.
//
// Keep it equal to the frontend's `checkout.confirm.cancellationValue` and to
// article 7 of its terms of service (src/locales/ja/translation.json), and move
// the date when either changes.
const disputeRefundTerms = `Refund policy shown before payment, on the purchase confirmation screen of Liverty Music (item "キャンセル・返金"):
"公演が中止になった場合を除き、購入後のキャンセル・返金はできません。クーリングオフの対象外です。公式リセールは、この公演でその席種が完売した場合にのみ開始されます。"
(No cancellation or refund after purchase unless the event is cancelled. No cooling-off period applies. Official resale opens only when the seat type is sold out.)

Terms of service, article 7 (公式リセール), last updated 2026-11-05:
"完売しなかった席種には公式リセールはなく、参加できなくなった場合でも、公演が中止になった場合を除き返金はありません。"
(A seat type that did not sell out has no official resale, and there is no refund, even for a fan who cannot attend, unless the event is cancelled.)`
