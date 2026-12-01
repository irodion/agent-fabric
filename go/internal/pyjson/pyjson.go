// Package pyjson writes JSON as Python's json.dumps does by default, so that a file or an output Python kb wrote reads
// the same byte for byte from kb-go (docs/design.md §6): ", " and ": " between items, and every character outside
// printable ASCII escaped.
package pyjson

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Isoformat writes a time as Python's datetime.isoformat does for one in UTC, as kb's files and state.db hold times.
func Isoformat(at time.Time) string {
	at = at.UTC()
	text := at.Format("2006-01-02T15:04:05")
	if micro := at.Nanosecond() / 1000; micro != 0 {
		text += fmt.Sprintf(".%06d", micro)
	}
	return text + "+00:00"
}

// Field is one key of an Object, which keeps its fields in order as a Python dict does.
type Field struct {
	Key   string
	Value any
}

// Object is a JSON object in the order its fields were written.
type Object []Field

// Dumps writes nil, a bool, a string or an Object.
func Dumps(value any) string {
	var b strings.Builder
	write(&b, value)
	return b.String()
}

func write(b *strings.Builder, value any) {
	switch v := value.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if v {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		quote(b, v)
	case Object:
		b.WriteByte('{')
		for i, field := range v {
			if i > 0 {
				b.WriteString(", ")
			}
			quote(b, field.Key)
			b.WriteString(": ")
			write(b, field.Value)
		}
		b.WriteByte('}')
	default:
		panic(fmt.Sprintf("pyjson: can't write a %T", value))
	}
}

// quote writes a string as json.dumps with ensure_ascii does. A byte that isn't UTF-8 is written as the lone
// surrogate Python decodes it to from a file name (surrogateescape), U+DC80 to U+DCFF.
func quote(b *strings.Builder, s string) {
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			fmt.Fprintf(b, `\u%04x`, 0xdc00+int(s[i]))
			i++
			continue
		}
		i += size
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r >= 0x20 && r < 0x7f:
				b.WriteRune(r)
			case r > 0xffff:
				r -= 0x10000
				fmt.Fprintf(b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
			default:
				fmt.Fprintf(b, `\u%04x`, r)
			}
		}
	}
	b.WriteByte('"')
}

// Truthy is Python's truth of a value json.Unmarshal decoded into an any: false for null, false, 0, "", [] and {}.
func Truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}
