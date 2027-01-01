package gemini

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-logging/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genai"
)

// brokenText returns a text of length characters, most of them multi-byte,
// that is JSON up to the character at position (counted from 1), which ends a
// string too early: the next one cannot follow it.
func brokenText(t *testing.T, length, position int) string {
	t.Helper()
	const head = `{"title": "`
	text := head + strings.Repeat("あ", position-len(head)-2) + `"` + strings.Repeat("い", length-position+1)
	require.Len(t, []rune(text), length)
	return text
}

// unreadableLogs returns the log entries of the responses that could not be
// read.
func unreadableLogs(t *testing.T, logs []byte) []map[string]any {
	t.Helper()
	var found []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(logs))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var entry map[string]any
		require.NoError(t, json.Unmarshal(sc.Bytes(), &entry))
		if entry["msg"] == "gemini response cannot be read" {
			found = append(found, entry)
		}
	}
	require.NoError(t, sc.Err())
	return found
}

func TestLogUnreadable(t *testing.T) {
	t.Parallel()

	broken := brokenText(t, 12000, 8000)
	runes := []rune(broken)
	early := `{"series": [{"title": "` + strings.Repeat("あ", 700)
	tests := []struct {
		name  string
		parts []*genai.Part
		want  map[string]any
		kind  string
	}{
		{
			// @spec components/entity/concert/search "Broken in the middle"
			name: "Broken in the middle",
			parts: []*genai.Part{
				{Text: "thinking", Thought: true}, {Text: string(runes[:7990])}, nil, {Text: string(runes[7990:])},
			},
			want: map[string]any{
				"text_length": 12000.0, "text_part_lengths": []any{7990.0, 4010.0}, "break_position": 8000.0,
				"text_around_break": string(runes[7499:8500]),
			},
			kind: "invalid_json",
		},
		{
			name:  "ends too early",
			parts: []*genai.Part{{Text: early}},
			want: map[string]any{
				"text_length": 723.0, "text_part_lengths": []any{723.0}, "break_position": 723.0,
				"text_around_break": strings.Repeat("あ", 501),
			},
			kind: "invalid_json",
		},
		{
			name:  "another type than asked for, in a code fence",
			parts: []*genai.Part{{Text: "```json\n" + `{"series": "none"}` + "\n```"}},
			want: map[string]any{
				"text_length": 30.0, "text_part_lengths": []any{30.0}, "break_position": 25.0,
				"text_around_break": "```json\n" + `{"series": "none"}` + "\n```",
			},
			kind: "invalid_json",
		},
		{
			name:  "no text",
			parts: []*genai.Part{{Text: "thinking", Thought: true}},
			want:  map[string]any{"text_length": 0.0, "text_part_lengths": []any{}},
			kind:  "no_text",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			logger, err := logging.New(logging.WithWriter(&logs), logging.WithFormat(logging.FormatJSON))
			require.NoError(t, err)
			resp := &genai.GenerateContentResponse{
				ResponseID: "resp-1",
				Candidates: []*genai.Candidate{{Content: &genai.Content{Parts: tt.parts}}},
			}
			var out singleStepResponse

			unreadable := decodeAnswer(strings.Join(answerTexts(tt.parts), ""), &out)
			require.NotNil(t, unreadable)
			logUnreadable(t.Context(), logger, resp, unreadable, nil)

			assert.Equal(t, tt.kind, unreadable.kind)
			assert.ErrorIs(t, unreadable.appErr(), apperr.ErrInternal)
			lines := unreadableLogs(t, logs.Bytes())
			require.Len(t, lines, 1)
			assert.Equal(t, "WARN", lines[0]["level"])
			assert.Equal(t, "resp-1", lines[0]["response_id"])
			got := map[string]any{}
			for _, key := range []string{"text_length", "text_part_lengths", "break_position", "text_around_break"} {
				if v, ok := lines[0][key]; ok {
					got[key] = v
				}
			}
			assert.Equal(t, tt.want, got)
		})
	}
}
