package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
	"github.com/pannpers/go-logging/logging"
	"google.golang.org/genai"
)

// breakContextLen is how many characters of a broken text are logged on each
// side of the place where it breaks.
const breakContextLen = 500

// unreadableError says that a response ended normally but cannot be read: it
// has no text, or its text is not the JSON asked for. It does not mean that
// nothing was found, which the model answers with JSON too.
type unreadableError struct {
	// kind is the error kind of the generation: errorKindNoText or
	// errorKindInvalidJSON.
	kind string
	// text is the response's text.
	text string
	// offset is the number of bytes of text read when reading failed.
	offset int
	cause  error
}

// Error implements error.
func (e *unreadableError) Error() string { return e.cause.Error() }

// Unwrap returns the error of reading the text.
func (e *unreadableError) Unwrap() error { return e.cause }

// appErr returns e as the Internal error a search fails with when the
// repeated request did not help either (see sendUntilRead).
func (e *unreadableError) appErr(attrs ...slog.Attr) error {
	return apperr.Wrap(e, codes.Internal, "gemini response cannot be read",
		append(slices.Clone(attrs), slog.String("error_kind", e.kind))...)
}

// decodeAnswer reads the JSON of a response's text into out. Whitespace and a
// Markdown code fence around it are tolerated. It returns nil when it
// succeeds.
func decodeAnswer(text string, out any) *unreadableError {
	if strings.TrimSpace(text) == "" {
		return &unreadableError{kind: errorKindNoText, text: text, cause: errors.New("the response ended normally without text")}
	}
	body := strings.TrimLeftFunc(text, unicode.IsSpace)
	body = strings.TrimPrefix(body, "```json")
	body = strings.TrimPrefix(body, "```")
	body = strings.TrimLeftFunc(body, unicode.IsSpace)
	start := len(text) - len(body)
	body = strings.TrimSuffix(strings.TrimRightFunc(body, unicode.IsSpace), "```")
	body = strings.TrimRightFunc(body, unicode.IsSpace)

	err := json.Unmarshal([]byte(body), out)
	if err == nil {
		return nil
	}
	e := &unreadableError{kind: errorKindInvalidJSON, text: text, offset: start, cause: err}
	if syntaxErr, ok := errors.AsType[*json.SyntaxError](err); ok {
		e.offset += int(syntaxErr.Offset)
	} else if typeErr, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		e.offset += int(typeErr.Offset)
	}
	return e
}

// answerTexts returns the texts of the parts that make up the answer: neither
// thoughts nor tool calls.
func answerTexts(parts []*genai.Part) []string {
	var texts []string
	for _, p := range parts {
		if p != nil && p.ToolCall == nil && !p.Thought && p.Text != "" {
			texts = append(texts, p.Text)
		}
	}
	return texts
}

// logUnreadable logs what shows why a response could not be read: how long
// its text and the parts it arrived in are, where reading failed and the text
// around that place. Lengths and the position are in characters; the position
// counts from 1, and is the last character of a text that ends too early.
func logUnreadable(ctx context.Context, logger *logging.Logger, resp *genai.GenerateContentResponse, e *unreadableError, attrs []slog.Attr) {
	partLengths := []int{}
	if c := resp.Candidates[0]; c.Content != nil {
		for _, text := range answerTexts(c.Content.Parts) {
			partLengths = append(partLengths, utf8.RuneCountInString(text))
		}
	}
	chars := []rune(e.text)
	fields := append(slices.Clone(attrs),
		slog.String("response_id", resp.ResponseID),
		slog.String("error_kind", e.kind),
		slog.String("error", e.Error()),
		slog.Int("text_length", len(chars)),
		slog.Any("text_part_lengths", partLengths),
	)
	if e.kind == errorKindInvalidJSON {
		position := utf8.RuneCountInString(e.text[:min(e.offset, len(e.text))])
		from, to := max(position-1-breakContextLen, 0), min(position+breakContextLen, len(chars))
		fields = append(fields,
			slog.Int("break_position", position),
			slog.String("text_around_break", string(chars[from:to])),
		)
	}
	logger.Warn(ctx, "gemini response cannot be read", fields...)
}

// sendUntilRead sends a request with send, which returns the error of the
// call or of its response, and sends it again in two cases, each at most
// once:
//
//   - The service rejects it as invalid while it asks for the report of the
//     server-side tool calls: some pages break that Preview report after URL
//     context reads them (backend #542). It is sent without the report from
//     then on, and attrs say so.
//   - Its response cannot be read ([unreadableError]): the model breaks the
//     JSON of an answer now and then. It is sent again at once, because the
//     service is not busy. Only once, because every answer is billed: a model
//     that breaks every answer must fail the search, not repeat it for hours
//     as a busy service does.
//
// A caller that has given up gets the error of its context instead of a
// second answer.
func sendUntilRead(
	ctx context.Context,
	logger *logging.Logger,
	attrs []slog.Attr,
	cfg *genai.GenerateContentConfig,
	send func(cfg *genai.GenerateContentConfig, attrs []slog.Attr) error,
) error {
	repeated := false
	for {
		err := send(cfg, attrs)
		_, unreadable := errors.AsType[*unreadableError](err)
		switch {
		case cfg.ToolConfig != nil && isInvalidRequest(err):
			logger.Warn(ctx, "gemini rejected the request as invalid, sending it once more without the tool-invocation report",
				append(slices.Clone(attrs), slog.String("error", err.Error()))...)
			reduced := *cfg
			reduced.ToolConfig = nil
			cfg = &reduced
			attrs = append(slices.Clone(attrs), slog.Bool("tool_report_dropped", true))
		case unreadable && ctx.Err() != nil:
			return toAppErr(ctx.Err(), "caller's context ended before gemini gave a readable response", attrs...)
		case unreadable && !repeated:
			repeated = true
		default:
			return err
		}
	}
}
