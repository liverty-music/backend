package entity_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/liverty-music/backend/internal/entity"
)

func TestEmailVerification_Code(t *testing.T) {
	t.Parallel()
	key := entity.EmailVerificationCodeKey("0123456789abcdef0123456789abcdef")
	v := &entity.EmailVerification{ID: "019b0000-0000-7000-8000-00000000000a"}

	// @spec components/entity/email-verification "Same EmailVerification"
	t.Run("is the same 6 digits each time", func(t *testing.T) {
		t.Parallel()
		first := v.Code(key)

		assert.Regexp(t, `^[0-9]{6}$`, first)
		assert.Equal(t, first, v.Code(key))
		assert.True(t, v.MatchesCode(key, first))
		assert.False(t, v.MatchesCode(key, first+"0"))
		assert.False(t, v.MatchesCode(key, ""))
	})

	// @spec components/entity/email-verification "Another key"
	t.Run("differs with another key", func(t *testing.T) {
		t.Parallel()
		other := entity.EmailVerificationCodeKey("another key of thirty-two bytes!")

		assert.NotEqual(t, v.Code(key), v.Code(other))
	})

	// The value is fixed by the algorithm: a change would stop the codes
	// already emailed from working.
	t.Run("follows from the id and the key", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "464502", v.Code(key))
	})
}

func TestEmailVerification_IsUsableAt(t *testing.T) {
	t.Parallel()
	create := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	v := &entity.EmailVerification{CreateTime: create}

	// @spec components/entity/email-verification "Within the hour"
	assert.True(t, v.IsUsableAt(create.Add(59*time.Minute)))
	// @spec components/entity/email-verification "Too old"
	assert.False(t, v.IsUsableAt(create.Add(time.Hour)))
}

func TestEmailVerification_IsChangeFrom(t *testing.T) {
	t.Parallel()
	v := &entity.EmailVerification{Email: "Fan@Example.com"}

	// @spec components/entity/email-verification "The User's own email"
	assert.False(t, v.IsChangeFrom("fan@example.com"), "letter case ignored")
	// @spec components/entity/email-verification "Another address"
	assert.True(t, v.IsChangeFrom("other@example.com"))
}
