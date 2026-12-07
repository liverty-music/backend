package entity_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/liverty-music/backend/internal/entity"
)

func TestSearchName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "katakana and hiragana are the same name", in: "ヨルシカ", want: "よるしか"},
		{name: "hiragana stays", in: "よるしか", want: "よるしか"},
		{name: "full-width letters", in: "ＬｉＳＡ", want: "lisa"},
		{name: "inner white space", in: "  Mona   Lisa\tTwins ", want: "mona lisa twins"},
		{name: "half-width katakana", in: "ﾖﾙｼｶ", want: "よるしか"},
		{name: "prolonged sound mark stays", in: "ラルク・アン・シエル ー", want: "らるく・あん・しえる ー"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, entity.SearchName(tt.in))
		})
	}

	// The Search contract test of the read adapter (task 6.1) is the one that
	// verifies the scenario "Alias written in the other kana"; this checks only
	// the folding it relies on.
	t.Run("katakana and hiragana give one search name", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, entity.SearchName("ヨルシカ"), entity.SearchName("よるしか"))
	})
}

func TestKatakanaFold(t *testing.T) {
	t.Parallel()

	katakana, hiragana := entity.KatakanaFold()
	from, to := []rune(katakana), []rune(hiragana)
	assert.NotEmpty(t, from)
	assert.Len(t, to, len(from), "translate() pairs the two strings by position")
	for i := range from {
		assert.Equal(t, string(to[i]), entity.SearchName(string(from[i])), "%c", from[i])
	}
	assert.NotContains(t, katakana, "ー", "the prolonged sound mark stays")
}
