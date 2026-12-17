package entity

// ReferralCode is the code a link to a concert page carries in `?ref=`: 1 to
// 32 characters, each a lowercase ASCII letter, a digit or a hyphen. It is
// free-form: not registered in advance, it grants no access and pays no
// reward. An Order keeps it as its referral code, set when the fan applies.
// The fan app lowercases a link's code before it keeps it, so `Member-A` and
// `member-a` in links are one code. The protovalidate rule on the proto
// message and chk_orders_referral_code hold the format.
//
// Mirrors liverty_music.entity.v1.ReferralCode.value.
type ReferralCode string

// ReferralCodeStats counts the Paid Orders of one event that have one referral
// code.
type ReferralCodeStats struct {
	// Code is the referral code; nil for the direct group, the Orders without
	// a referral code.
	Code *ReferralCode
	// OrderCount is the number of Paid Orders.
	OrderCount int
	// TicketCount is the sum of the Orders' ticket counts.
	TicketCount int
	// Amount is the sum of the Orders' amounts, in whole yen.
	Amount int64
}
