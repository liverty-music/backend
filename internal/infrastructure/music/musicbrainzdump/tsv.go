package musicbrainzdump

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"strconv"

	"github.com/pannpers/go-apperr/apperr"
	"github.com/pannpers/go-apperr/apperr/codes"
)

// rowScanner reads the rows of one dump table, which the dump writes in
// PostgreSQL's COPY text format: one row per line, columns separated by tabs,
// NULL as \N, and backslash escapes for tab, newline and backslash.
type rowScanner struct {
	table   string
	columns int
	br      *bufio.Reader
	line    []byte
	fields  [][]byte
	err     error
}

func newRowScanner(table string, columns int, r io.Reader) *rowScanner {
	return &rowScanner{table: table, columns: columns, br: bufio.NewReaderSize(r, 1<<20)}
}

// scan reads the next row; false at the end of the table or on an error,
// which err then returns. The fields are valid until the next call.
func (s *rowScanner) scan() bool {
	if s.err != nil {
		return false
	}
	s.line = s.line[:0]
	for {
		chunk, err := s.br.ReadSlice('\n')
		s.line = append(s.line, chunk...)
		if err == nil {
			break
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err == io.EOF && len(s.line) == 0 {
			return false
		}
		if err == io.EOF {
			// A last line without its newline.
			break
		}
		s.err = err
		return false
	}
	line := bytes.TrimSuffix(s.line, []byte{'\n'})
	s.fields = s.fields[:0]
	for {
		i := bytes.IndexByte(line, '\t')
		if i < 0 {
			s.fields = append(s.fields, line)
			break
		}
		s.fields = append(s.fields, line[:i])
		line = line[i+1:]
	}
	if len(s.fields) != s.columns {
		s.err = apperr.New(codes.FailedPrecondition, "a table of the dump has a different number of columns than this release reads",
			slog.String("table", s.table), slog.Int("want", s.columns), slog.Int("got", len(s.fields)))
		return false
	}
	return true
}

// field returns column i as it is in the file, escapes included.
func (s *rowScanner) field(i int) []byte { return s.fields[i] }

// isNull reports whether column i is NULL.
func (s *rowScanner) isNull(i int) bool {
	f := s.fields[i]
	return len(f) == 2 && f[0] == '\\' && f[1] == 'N'
}

// text returns column i unescaped; "" for NULL.
func (s *rowScanner) text(i int) string {
	if s.isNull(i) {
		return ""
	}
	return unescape(s.fields[i])
}

// optText returns column i unescaped, nil for NULL.
func (s *rowScanner) optText(i int) *string {
	if s.isNull(i) {
		return nil
	}
	t := unescape(s.fields[i])
	return &t
}

// int32At returns column i as an integer; ok is false for NULL or a value
// that is not an integer.
func (s *rowScanner) int32At(i int) (int32, bool) {
	f := s.fields[i]
	if len(f) == 0 || len(f) > 10 {
		return 0, false
	}
	var n int64
	neg := false
	for j, c := range f {
		switch {
		case c >= '0' && c <= '9':
			n = n*10 + int64(c-'0')
		case c == '-' && j == 0 && len(f) > 1:
			neg = true
		default:
			return 0, false
		}
	}
	if neg {
		n = -n
	}
	if n > 1<<31-1 || n < -(1<<31) {
		return 0, false
	}
	return int32(n), true
}

// boolAt returns column i as a boolean ("t" or "f").
func (s *rowScanner) boolAt(i int) bool { return string(s.fields[i]) == "t" }

// mustInt32 returns column i as an integer and records a failure when it is
// not one, which the dump's schema forbids for the columns read this way.
func (s *rowScanner) mustInt32(i int) int32 {
	n, ok := s.int32At(i)
	if !ok && s.err == nil {
		s.err = apperr.New(codes.FailedPrecondition, "a column of the dump is not the integer this release reads",
			slog.String("table", s.table), slog.Int("column", i), slog.String("value", strconv.Quote(string(s.fields[i]))))
	}
	return n
}

// unescape reverses COPY text escaping.
func unescape(f []byte) string {
	if bytes.IndexByte(f, '\\') < 0 {
		return string(f)
	}
	out := make([]byte, 0, len(f))
	for i := 0; i < len(f); i++ {
		c := f[i]
		if c != '\\' || i == len(f)-1 {
			out = append(out, c)
			continue
		}
		i++
		switch e := f[i]; e {
		case 'b', 'f', 'n', 'r', 't', 'v':
			out = append(out, simpleEscapes[e])
		case 'x':
			v, next, ok := hexEscape(f, i+1)
			if !ok {
				out = append(out, 'x')
				break
			}
			out = append(out, v)
			i = next - 1
		case '0', '1', '2', '3', '4', '5', '6', '7':
			v, next := octalEscape(f, i)
			out = append(out, v)
			i = next - 1
		default:
			out = append(out, e)
		}
	}
	return string(out)
}

var simpleEscapes = map[byte]byte{'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t', 'v': '\v'}

// hexEscape reads up to two hex digits of f from start and returns the byte,
// the index after the digits and whether there was a digit.
func hexEscape(f []byte, start int) (byte, int, bool) {
	v, j := 0, start
	for ; j < len(f) && j-start < 2 && isHex(f[j]); j++ {
		v = v*16 + hexVal(f[j])
	}
	return byte(v), j, j > start
}

// octalEscape reads up to three octal digits of f from start and returns the
// byte and the index after the digits.
func octalEscape(f []byte, start int) (byte, int) {
	v, j := 0, start
	for ; j < len(f) && j-start < 3 && f[j] >= '0' && f[j] <= '7'; j++ {
		v = v*8 + int(f[j]-'0')
	}
	return byte(v), j
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	default:
		return int(c-'A') + 10
	}
}

// errorf is a FailedPrecondition about the dump's layout.
func layoutError(format string, args ...any) error {
	return apperr.New(codes.FailedPrecondition, fmt.Sprintf(format, args...))
}
