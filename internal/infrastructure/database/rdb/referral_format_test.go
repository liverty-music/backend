package rdb_test

import (
	"context"
	"strings"
	"testing"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"buf.build/go/protovalidate"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/liverty-music/backend/internal/entity"
)

// The ReferralCode format is held twice: by the protovalidate rule that the
// RPC layer applies to a request, and by chk_orders_referral_code on the
// Order that keeps the code. Each case is checked against both.
func TestReferralCode_Format(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	f := seedStock(t, db, entity.TicketSaleMethodFirstCome, 100, 4)
	userID := nextFan(t, db)

	tests := []struct {
		name  string
		code  string
		valid bool
	}{
		// @spec components/entity/referral "Code from a link"
		{name: "code from a link", code: "member-a", valid: true},
		{name: "32 characters", code: strings.Repeat("a", 32), valid: true},
		{name: "digits only", code: "2026", valid: true},
		// @spec components/entity/referral "Empty or too long"
		{name: "empty", code: ""},
		{name: "33 characters", code: strings.Repeat("a", 33)},
		// @spec components/entity/referral "Other characters"
		{name: "underscore", code: "member_a"},
		{name: "non-ASCII", code: "メンバーA"},
		{name: "space", code: "a b"},
		{name: "uppercase", code: "Member-A"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ruleErr := protovalidate.Validate(&entityv1.ReferralCode{Value: tt.code})
			_, insertErr := db.Pool.Exec(context.Background(), `
				INSERT INTO orders (id, user_id, ticket_stock_id, ticket_count, referral_code, card_authorization_id, provider, status, amount, currency)
				VALUES ($1, $2, $3, 1, $4, $5, 1, $6, $7, 'JPY')`,
				entity.NewID(), userID, string(f.ID), tt.code, newCardAuthorizationID(db), int16(entity.OrderStatusVoid), f.Price())

			if tt.valid {
				assert.NoError(t, ruleErr)
				assert.NoError(t, insertErr)
				return
			}
			assert.Error(t, ruleErr)
			var pgErr *pgconn.PgError
			require.ErrorAs(t, insertErr, &pgErr)
			assert.Equal(t, "chk_orders_referral_code", pgErr.ConstraintName)
		})
	}
}
