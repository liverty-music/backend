package entity_test

import (
	"strings"
	"testing"

	entityv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	"buf.build/go/protovalidate"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/pannpers/go-apperr/apperr"
	"github.com/stretchr/testify/assert"
)

// The table of examples the proto, this rule and the fan app share.
func TestValidateDisplayName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		value string
		valid bool
	}{
		// @spec components/entity/user "Japanese name with an emoji"
		{"Japanese with an instrument", "りん🎸", true},
		{"emoji with a variation selector", "miku❤️", true},
		{"spaces inside", "ライブ 大好き", true},
		{"joined emoji", "👨‍👩‍👧", true},
		{"20 full-width characters", strings.Repeat("あ", 20), true},
		// @spec components/entity/user "Emoji newer than the server"
		{"code point Unicode had not assigned", "\U0001FAE9", true},
		{"code point never assigned", "\u0378", true},
		// @spec components/entity/user "Too long"
		{"21 characters", strings.Repeat("a", 21), false},
		{"empty", "", false},
		// @spec components/entity/user "White space at an end"
		{"leading space", " りん", false},
		{"trailing space", "りん ", false},
		{"only a full-width space", "\u3000", false},
		{"trailing full-width space", "りん\u3000", false},
		// @spec components/entity/user "Line break or direction change"
		{"line break", "り\nん", false},
		{"trailing line break", "りん\n", false},
		{"line separator", "り\u2028ん", false},
		{"right-to-left override", "り\u202Eん", false},
		{"left-to-right mark", "り\u200Eん", false},
		{"Arabic letter mark", "り\u061Cん", false},
		{"isolate", "り\u2066ん", false},
		{"control character", "り\x00ん", false},
		// @spec components/entity/user "Invisible characters only"
		{"zero width joiner alone", "\u200D", false},
		{"Hangul filler alone", "\u3164", false},
		{"variation selector alone", "\uFE0F", false},
		{"combining mark first", "\u0301a", false},
		{"blank Braille pattern inside", "a\u2800b", false},
		{"halfwidth Hangul filler at the end", "a\uFFA0", false},
		{"private use first", "\uE000", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := entity.ValidateDisplayName(&tt.value)
			// The wire contract carries the same rule, so one table holds both.
			protoErr := protovalidate.Validate(&entityv1.DisplayName{Value: tt.value})

			if tt.valid {
				assert.NoError(t, err)
				assert.NoError(t, protoErr)
				return
			}
			assert.ErrorIs(t, err, apperr.ErrInvalidArgument)
			var violation *protovalidate.ValidationError
			assert.ErrorAs(t, protoErr, &violation)
		})
	}

	t.Run("absent", func(t *testing.T) {
		t.Parallel()

		assert.NoError(t, entity.ValidateDisplayName(nil))
	})

	// @spec components/entity/user "Same name as another User"
	t.Run("the rule looks at the name alone", func(t *testing.T) {
		t.Parallel()

		first := entity.CreateUser(&entity.NewUser{ProviderUserID: "a", DisplayName: new("りん")})
		second := entity.CreateUser(&entity.NewUser{ProviderUserID: "b", DisplayName: new("りん")})

		assert.NoError(t, entity.ValidateDisplayName(first.DisplayName))
		assert.NoError(t, entity.ValidateDisplayName(second.DisplayName))
	})
}

// @spec components/entity/user "Never chosen"
func TestCreateUser_NoDisplayName(t *testing.T) {
	t.Parallel()

	user := entity.CreateUser(&entity.NewUser{ProviderUserID: "ext", Email: "hanako@example.com", PreferredLanguage: "ja"})

	assert.Nil(t, user.DisplayName)
}
