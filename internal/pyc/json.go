package pyc

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// JSONError mirrors Python's json.JSONDecodeError: Msg is e.msg, Error() is str(e).
type JSONError struct {
	Msg    string
	Pos    int
	Lineno int
	Colno  int
}

func (e *JSONError) Error() string {
	return fmt.Sprintf("%s: line %d column %d (char %d)", e.Msg, e.Lineno, e.Colno, e.Pos)
}

func jsonErr(msg string, doc []rune, pos int) *JSONError {
	line, last := 1, -1
	for i := 0; i < pos && i < len(doc); i++ {
		if doc[i] == '\n' {
			line++
			last = i
		}
	}
	return &JSONError{Msg: msg, Pos: pos, Lineno: line, Colno: pos - last}
}

type stopIteration struct{ idx int }

type decoder struct {
	s []rune
}

func isWS(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '\r' }

// Loads parses a JSON document like Python's json.loads(str): same accepted inputs
// (including NaN and Infinity), same results and the same error messages and positions.
func Loads(text string) (v any, err error) {
	d := &decoder{s: []rune(text)}
	if len(d.s) > 0 && d.s[0] == 0xFEFF {
		return nil, jsonErr("Unexpected UTF-8 BOM (decode using utf-8-sig)", d.s, 0)
	}
	defer func() {
		if r := recover(); r != nil {
			switch e := r.(type) {
			case stopIteration:
				v, err = nil, jsonErr("Expecting value", d.s, e.idx)
			case *JSONError:
				v, err = nil, e
			default:
				panic(r)
			}
		}
	}()
	idx := d.skipWS(0)
	v, end := d.scanOnce(idx)
	end = d.skipWS(end)
	if end != len(d.s) {
		return nil, jsonErr("Extra data", d.s, end)
	}
	return v, nil
}

func (d *decoder) skipWS(i int) int {
	for i < len(d.s) && isWS(d.s[i]) {
		i++
	}
	return i
}

func (d *decoder) at(i int, want string) bool {
	r := []rune(want)
	if i+len(r) > len(d.s) {
		return false
	}
	for k, c := range r {
		if d.s[i+k] != c {
			return false
		}
	}
	return true
}

func (d *decoder) scanOnce(idx int) (any, int) {
	n := len(d.s)
	if idx >= n {
		panic(stopIteration{idx})
	}
	switch d.s[idx] {
	case '"':
		return d.scanString(idx + 1)
	case '{':
		return d.parseObject(idx + 1)
	case '[':
		return d.parseArray(idx + 1)
	case 'n':
		if idx+3 < n && d.at(idx, "null") {
			return nil, idx + 4
		}
	case 't':
		if idx+3 < n && d.at(idx, "true") {
			return true, idx + 4
		}
	case 'f':
		if idx+4 < n && d.at(idx, "false") {
			return false, idx + 5
		}
	case 'N':
		if idx+2 < n && d.at(idx, "NaN") {
			return math.NaN(), idx + 3
		}
	case 'I':
		if idx+7 < n && d.at(idx, "Infinity") {
			return math.Inf(1), idx + 8
		}
	case '-':
		if idx+8 < n && d.at(idx, "-Infinity") {
			return math.Inf(-1), idx + 9
		}
	}
	return d.matchNumber(idx)
}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

func (d *decoder) matchNumber(start int) (any, int) {
	s, end := d.s, len(d.s)-1
	idx := start
	isFloat := false
	if s[idx] == '-' {
		idx++
		if idx > end {
			panic(stopIteration{start})
		}
	}
	if s[idx] >= '1' && s[idx] <= '9' {
		idx++
		for idx <= end && isDigit(s[idx]) {
			idx++
		}
	} else if s[idx] == '0' {
		idx++
	} else {
		panic(stopIteration{start})
	}
	if idx < end && s[idx] == '.' && isDigit(s[idx+1]) {
		isFloat = true
		idx += 2
		for idx <= end && isDigit(s[idx]) {
			idx++
		}
	}
	if idx < end && (s[idx] == 'e' || s[idx] == 'E') {
		eStart := idx
		idx++
		if idx < end && (s[idx] == '-' || s[idx] == '+') {
			idx++
		}
		for idx <= end && isDigit(s[idx]) {
			idx++
		}
		if isDigit(s[idx-1]) {
			isFloat = true
		} else {
			idx = eStart
		}
	}
	lit := string(s[start:idx])
	if isFloat {
		f, err := strconv.ParseFloat(lit, 64)
		if err != nil { // out of range: Python gives inf or 0.0, as does ParseFloat's value
			return f, idx
		}
		return f, idx
	}
	if lit == "-0" {
		lit = "0"
	}
	return json.Number(lit), idx
}

func hexVal(r rune) (rune, bool) {
	switch {
	case r >= '0' && r <= '9':
		return r - '0', true
	case r >= 'a' && r <= 'f':
		return r - 'a' + 10, true
	case r >= 'A' && r <= 'F':
		return r - 'A' + 10, true
	}
	return 0, false
}

func (d *decoder) scanString(end int) (any, int) {
	s, n := d.s, len(d.s)
	begin := end - 1
	var b strings.Builder
	for {
		var c rune
		next := end
		for ; next < n; next++ {
			c = s[next]
			if c == '"' || c == '\\' {
				break
			} else if c <= 0x1f {
				panic(jsonErr("Invalid control character at", s, next))
			}
		}
		if !(next < n && (c == '"' || c == '\\')) {
			panic(jsonErr("Unterminated string starting at", s, begin))
		}
		b.WriteString(string(s[end:next]))
		next++
		if c == '"' {
			end = next
			break
		}
		if next == n {
			panic(jsonErr("Unterminated string starting at", s, begin))
		}
		c = s[next]
		if c != 'u' {
			end = next + 1
			switch c {
			case '"', '\\', '/':
			case 'b':
				c = '\b'
			case 'f':
				c = '\f'
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			case 't':
				c = '\t'
			default:
				c = 0
			}
			if c == 0 {
				panic(jsonErr("Invalid \\escape", s, end-2))
			}
		} else {
			c = 0
			next++
			end = next + 4
			if end >= n {
				panic(jsonErr("Invalid \\uXXXX escape", s, next-1))
			}
			for ; next < end; next++ {
				h, ok := hexVal(s[next])
				if !ok {
					panic(jsonErr("Invalid \\uXXXX escape", s, end-5))
				}
				c = c<<4 | h
			}
			if c >= 0xd800 && c <= 0xdbff && end+6 < n && s[next] == '\\' && s[next+1] == 'u' {
				next += 2
				var c2 rune
				end += 6
				for ; next < end; next++ {
					h, ok := hexVal(s[next])
					if !ok {
						panic(jsonErr("Invalid \\uXXXX escape", s, end-5))
					}
					c2 = c2<<4 | h
				}
				if c2 >= 0xdc00 && c2 <= 0xdfff {
					c = 0x10000 + ((c - 0xd800) << 10) + (c2 - 0xdc00)
				} else {
					end -= 6
				}
			}
		}
		b.WriteRune(c)
	}
	return b.String(), end
}

func (d *decoder) parseObject(idx int) (any, int) {
	s, end := d.s, len(d.s)-1
	obj := NewObject()
	idx = d.skipWS(idx)
	if idx > end || s[idx] != '}' {
		for {
			if idx > end || s[idx] != '"' {
				panic(jsonErr("Expecting property name enclosed in double quotes", s, idx))
			}
			kv, next := d.scanString(idx + 1)
			idx = d.skipWS(next)
			if idx > end || s[idx] != ':' {
				panic(jsonErr("Expecting ':' delimiter", s, idx))
			}
			idx = d.skipWS(idx + 1)
			val, next2 := d.scanOnce(idx)
			obj.Set(kv.(string), val)
			idx = d.skipWS(next2)
			if idx <= end && s[idx] == '}' {
				break
			}
			if idx > end || s[idx] != ',' {
				panic(jsonErr("Expecting ',' delimiter", s, idx))
			}
			comma := idx
			idx = d.skipWS(idx + 1)
			if idx <= end && s[idx] == '}' {
				panic(jsonErr("Illegal trailing comma before end of object", s, comma))
			}
		}
	}
	return obj, idx + 1
}

func (d *decoder) parseArray(idx int) (any, int) {
	s, end := d.s, len(d.s)-1
	arr := []any{}
	idx = d.skipWS(idx)
	if idx > end || s[idx] != ']' {
		for {
			val, next := d.scanOnce(idx)
			arr = append(arr, val)
			idx = d.skipWS(next)
			if idx <= end && s[idx] == ']' {
				break
			}
			if idx > end || s[idx] != ',' {
				panic(jsonErr("Expecting ',' delimiter", s, idx))
			}
			comma := idx
			idx = d.skipWS(idx + 1)
			if idx <= end && s[idx] == ']' {
				panic(jsonErr("Illegal trailing comma before end of array", s, comma))
			}
		}
	}
	return arr, idx + 1
}

// DumpOpts are the json.dumps options the Python code uses.
type DumpOpts struct {
	Indent      int // 0 means no indent (Python indent=None)
	SortKeys    bool
	EnsureASCII bool
}

// Dumps serializes v like Python's json.dumps with the given options.
func Dumps(v any, o DumpOpts) string {
	var b strings.Builder
	encode(&b, v, o, 0)
	return b.String()
}

// DumpsDefault is json.dumps(v) with Python's defaults (ensure_ascii=True).
func DumpsDefault(v any) string { return Dumps(v, DumpOpts{EnsureASCII: true}) }

// DumpsUnicode is json.dumps(v, ensure_ascii=False).
func DumpsUnicode(v any) string { return Dumps(v, DumpOpts{}) }

func encode(b *strings.Builder, v any, o DumpOpts, level int) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		encodeString(b, x, o.EnsureASCII)
	case json.Number, int, int64:
		s, _ := IntString(x)
		b.WriteString(s)
	case float64:
		switch {
		case math.IsNaN(x):
			b.WriteString("NaN")
		case math.IsInf(x, 1):
			b.WriteString("Infinity")
		case math.IsInf(x, -1):
			b.WriteString("-Infinity")
		default:
			b.WriteString(FloatRepr(x))
		}
	case []any:
		if len(x) == 0 {
			b.WriteString("[]")
			return
		}
		b.WriteByte('[')
		sep := ", "
		if o.Indent > 0 {
			sep = "," + newline(o.Indent, level+1)
			b.WriteString(newline(o.Indent, level+1))
		}
		for i, e := range x {
			if i > 0 {
				b.WriteString(sep)
			}
			encode(b, e, o, level+1)
		}
		if o.Indent > 0 {
			b.WriteString(newline(o.Indent, level))
		}
		b.WriteByte(']')
	case []string:
		a := make([]any, len(x))
		for i, s := range x {
			a[i] = s
		}
		encode(b, a, o, level)
	case *Object:
		if x.Len() == 0 {
			b.WriteString("{}")
			return
		}
		keys := x.Keys()
		if o.SortKeys {
			sort.Strings(keys)
		}
		b.WriteByte('{')
		sep := ", "
		if o.Indent > 0 {
			sep = "," + newline(o.Indent, level+1)
			b.WriteString(newline(o.Indent, level+1))
		}
		for i, k := range keys {
			if i > 0 {
				b.WriteString(sep)
			}
			encodeString(b, k, o.EnsureASCII)
			b.WriteString(": ")
			val, _ := x.Get(k)
			encode(b, val, o, level+1)
		}
		if o.Indent > 0 {
			b.WriteString(newline(o.Indent, level))
		}
		b.WriteByte('}')
	default:
		panic(fmt.Sprintf("pyc.Dumps: unsupported type %T", v))
	}
}

func newline(indent, level int) string {
	return "\n" + strings.Repeat(" ", indent*level)
}

func encodeString(b *strings.Builder, s string, ascii bool) {
	b.WriteByte('"')
	for _, r := range s {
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
			case r < 0x20:
				fmt.Fprintf(b, `\u%04x`, r)
			case ascii && r > 0x7e:
				if r >= 0x10000 {
					r -= 0x10000
					fmt.Fprintf(b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
				} else {
					fmt.Fprintf(b, `\u%04x`, r)
				}
			default:
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// ValidUTF8 replaces invalid bytes with U+FFFD, the way the port reads text it did not write.
func ValidUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return strings.ToValidUTF8(s, "\uFFFD")
}

// MustLoads is Loads for literals in tests and fixed data; it panics on bad JSON.
func MustLoads(text string) any {
	v, err := Loads(text)
	if err != nil {
		panic(err)
	}
	return v
}

// MustObject is MustLoads for an object literal.
func MustObject(text string) *Object { return MustLoads(text).(*Object) }
