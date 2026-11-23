package pyc

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// IntString returns the decimal text of an integer value (json.Number, int, int64).
func IntString(v any) (string, bool) {
	switch x := v.(type) {
	case json.Number:
		return string(x), true
	case int:
		return strconv.Itoa(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	}
	return "", false
}

// Number returns v as a float64 when v is a Python number (bool counts, as in Python).
func Number(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := strconv.ParseFloat(string(x), 64)
		return f, err == nil || math.IsInf(f, 0)
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

// IsNumber reports whether v is a JSON number (not a bool).
func IsNumber(v any) bool {
	switch v.(type) {
	case float64, int, int64, json.Number:
		return true
	}
	return false
}

// IsInt reports whether v is a Python int (not a float, not a bool).
func IsInt(v any) bool {
	_, ok := IntString(v)
	return ok
}

// F returns the float value of a number, or 0.
func F(v any) float64 {
	f, _ := Number(v)
	return f
}

// TypeName is Python's type(v).__name__ for JSON values.
func TypeName(v any) string {
	switch v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case string:
		return "str"
	case json.Number, int, int64:
		return "int"
	case float64:
		return "float"
	case []any, []string:
		return "list"
	case *Object:
		return "dict"
	}
	return fmt.Sprintf("%T", v)
}

// FloatRepr is Python's repr(float).
func FloatRepr(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	s := strconv.FormatFloat(f, 'e', -1, 64)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	mant, expStr, _ := strings.Cut(s, "e")
	exp, _ := strconv.Atoi(expStr)
	digits := strings.Replace(mant, ".", "", 1)
	var out string
	if exp >= -4 && exp < 16 {
		decpt := exp + 1
		switch {
		case decpt <= 0:
			out = "0." + strings.Repeat("0", -decpt) + digits
		case decpt >= len(digits):
			out = digits + strings.Repeat("0", decpt-len(digits)) + ".0"
		default:
			out = digits[:decpt] + "." + digits[decpt:]
		}
	} else {
		out = digits[:1]
		if len(digits) > 1 {
			out += "." + digits[1:]
		}
		sign := "+"
		if exp < 0 {
			sign, exp = "-", -exp
		}
		out += fmt.Sprintf("e%s%02d", sign, exp)
	}
	if neg {
		out = "-" + out
	}
	return out
}

func special(f float64, plus bool) (string, bool) {
	switch {
	case math.IsNaN(f):
		if plus {
			return "+nan", true
		}
		return "nan", true
	case math.IsInf(f, 1):
		if plus {
			return "+inf", true
		}
		return "inf", true
	case math.IsInf(f, -1):
		return "-inf", true
	}
	return "", false
}

// FormatG is Python's format(x, 'g').
func FormatG(f float64) string {
	if s, ok := special(f, false); ok {
		return s
	}
	return strconv.FormatFloat(f, 'g', 6, 64)
}

// FmtF is Python's format(x, '.Nf') or '+.Nf' when plus is set.
func FmtF(f float64, prec int, plus bool) string {
	if s, ok := special(f, plus); ok {
		return s
	}
	if plus {
		return fmt.Sprintf("%+.*f", prec, f)
	}
	return fmt.Sprintf("%.*f", prec, f)
}

// FmtPct is Python's format(x, '.N%').
func FmtPct(f float64, prec int) string {
	return FmtF(f*100, prec, false) + "%"
}

// Round is Python's round(x, nd): integers stay integers, floats are correctly rounded.
func Round(v any, nd int) any {
	if IsInt(v) {
		return v
	}
	f := F(v)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return f
	}
	r, _ := strconv.ParseFloat(strconv.FormatFloat(f, 'f', nd, 64), 64)
	return r
}

// RoundF is Round for a float64.
func RoundF(f float64, nd int) float64 { return Round(f, nd).(float64) }

// Sum is Python 3.13's builtin sum() over numbers: integers add exactly, and once a
// float appears the rest is added with the same compensated summation CPython uses.
func Sum(vals []any) any {
	var iSum int64
	i := 0
	for ; i < len(vals); i++ {
		s, ok := IntString(vals[i])
		if !ok {
			break
		}
		n, _ := strconv.ParseInt(s, 10, 64)
		iSum += n
	}
	if i == len(vals) {
		return iSum
	}
	hi := float64(iSum) + F(vals[i])
	lo := 0.0
	for _, v := range vals[i+1:] {
		x := F(v)
		if IsInt(v) {
			hi += x
			continue
		}
		t := hi + x
		if math.Abs(hi) >= math.Abs(x) {
			lo += (hi - t) + x
		} else {
			lo += (x - t) + hi
		}
		hi = t
	}
	if lo != 0 && !math.IsInf(lo, 0) && !math.IsNaN(lo) {
		return hi + lo
	}
	return hi
}

// Truthy is Python's bool(v).
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case json.Number, int, int64:
		s, _ := IntString(x)
		return s != "0"
	case []any:
		return len(x) > 0
	case []string:
		return len(x) > 0
	case *Object:
		return x.Len() > 0
	}
	return true
}

// Equal is Python's == for JSON values (True == 1, 1 == 1.0, dicts ignore order).
func Equal(a, b any) bool {
	an, aNum := Number(a)
	bn, bNum := Number(b)
	if aNum && bNum {
		as, aInt := intOrBool(a)
		bs, bInt := intOrBool(b)
		if aInt && bInt {
			return as == bs
		}
		return an == bn
	}
	switch x := a.(type) {
	case nil:
		return b == nil
	case string:
		y, ok := b.(string)
		return ok && x == y
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !Equal(x[i], y[i]) {
				return false
			}
		}
		return true
	case *Object:
		y, ok := b.(*Object)
		if !ok || x.Len() != y.Len() {
			return false
		}
		for _, k := range x.Keys() {
			yv, ok := y.Get(k)
			xv, _ := x.Get(k)
			if !ok || !Equal(xv, yv) {
				return false
			}
		}
		return true
	}
	return false
}

func intOrBool(v any) (string, bool) {
	if b, ok := v.(bool); ok {
		if b {
			return "1", true
		}
		return "0", true
	}
	return IntString(v)
}

// Repr is Python's repr() for JSON values.
func Repr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return StrRepr(x)
	case json.Number, int, int64:
		s, _ := IntString(x)
		return s
	case float64:
		return FloatRepr(x)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = Repr(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case []string:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = StrRepr(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case []float64:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = FloatRepr(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *Object:
		parts := make([]string, 0, x.Len())
		for _, k := range x.Keys() {
			val, _ := x.Get(k)
			parts = append(parts, StrRepr(k)+": "+Repr(val))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return fmt.Sprintf("%v", v)
}

// Str is Python's str() for JSON values.
func Str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return Repr(v)
}

// StrRepr is Python's repr(str).
func StrRepr(s string) string {
	quote := '\''
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		quote = '"'
	}
	var b strings.Builder
	b.WriteRune(quote)
	for _, r := range s {
		switch {
		case r == quote || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r < 0x7f:
			b.WriteRune(r)
		case unicode.IsPrint(r):
			b.WriteRune(r)
		case r <= 0xff:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r <= 0xffff:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			fmt.Fprintf(&b, `\U%08x`, r)
		}
	}
	b.WriteRune(quote)
	return b.String()
}

func isPySpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

// Strip is Python's str.strip().
func Strip(s string) string { return strings.TrimFunc(s, isPySpace) }

// Lower is Python's str.lower().
func Lower(s string) string { return strings.ToLower(s) }

// Len is Python's len(str): code points.
func Len(s string) int { return len([]rune(s)) }

// Slice is Python's s[i:j] on code points, with Python's handling of negative and
// out-of-range bounds.
func Slice(s string, i, j int) string {
	r := []rune(s)
	n := len(r)
	norm := func(k int) int {
		if k < 0 {
			k += n
		}
		return max(0, min(n, k))
	}
	i, j = norm(i), norm(j)
	if i >= j {
		return ""
	}
	return string(r[i:j])
}

// IsWord is Python's re \w for one character in a str pattern.
func IsWord(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
}

// IsDecimal is Python's re \d for one character in a str pattern.
func IsDecimal(r rune) bool { return unicode.IsDigit(r) }

// SortStable sorts numbers by value, keeping the order of equal values (Python sorted()).
func SortStable(vals []any) []any {
	out := append([]any(nil), vals...)
	sort.SliceStable(out, func(i, j int) bool { return F(out[i]) < F(out[j]) })
	return out
}

// List is Python's list(v) for the values Python code passes to list(): lists are
// copied, strings become characters and dicts become their keys.
func List(v any) ([]any, error) {
	switch x := v.(type) {
	case []any:
		return append([]any(nil), x...), nil
	case string:
		out := []any{}
		for _, r := range x {
			out = append(out, string(r))
		}
		return out, nil
	case *Object:
		out := []any{}
		for _, k := range x.Keys() {
			out = append(out, k)
		}
		return out, nil
	}
	return nil, fmt.Errorf("'%s' object is not iterable", TypeName(v))
}
