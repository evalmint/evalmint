// Package redact is the PII redaction hook. It is applied to every prompt before a model
// call (see llm.RedactingClient) and optionally to traces at import time.
//
// The default redactor is regex-based and deliberately conservative. The Python version
// also accepts a custom callable from evalmint.toml ("package.module:function"); that
// hook names Python code, so the Go port reports it as unsupported.
package redact

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/smartywak/evalmint/internal/pyc"
	"github.com/smartywak/evalmint/internal/schema"
)

// Redactor rewrites text with PII removed.
type Redactor func(string) string

var (
	email    = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`)
	iban     = regexp.MustCompile(`\b[A-Z]{2}\d{2}(?:[ ]?[A-Z0-9]{4}){2,7}(?:[ ]?[A-Z0-9]{1,4})?\b`)
	card     = regexp.MustCompile(`\b(?:\d[ -]?){13,19}\b`)
	nonDigit = regexp.MustCompile(`\D`)
)

func luhnOK(digits string) bool {
	total, alt := 0, false
	for i := len(digits) - 1; i >= 0; i-- {
		d := int(digits[i] - '0')
		if alt {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		total += d
		alt = !alt
	}
	return total%10 == 0
}

func cardRepl(m string) string {
	digits := nonDigit.ReplaceAllString(m, "")
	if n := len(digits); n >= 13 && n <= 19 && luhnOK(digits) {
		return "[CARD]"
	}
	return m
}

func isPhoneClass(r rune) bool {
	return pyc.IsDecimal(r) || r == ' ' || r == '(' || r == ')' || r == '.' || r == '-'
}

// phone reproduces the Python pattern (?<![\w])\+?\d[\d ().-]{7,}\d(?![\w]), which RE2
// cannot express, with the same backtracking choices, and replaces matches holding at
// least 9 digits with [PHONE].
func phone(text string) string {
	r := []rune(text)
	n := len(r)
	var b strings.Builder
	last := 0
	for i := 0; i < n; {
		end := matchPhone(r, i)
		if end < 0 {
			i++
			continue
		}
		b.WriteString(string(r[last:i]))
		m := string(r[i:end])
		digits := 0
		for _, c := range m {
			if pyc.IsDecimal(c) {
				digits++
			}
		}
		if digits >= 9 {
			b.WriteString("[PHONE]")
		} else {
			b.WriteString(m)
		}
		last, i = end, end
	}
	b.WriteString(string(r[last:]))
	return b.String()
}

func matchPhone(r []rune, i int) int {
	n := len(r)
	if i > 0 && pyc.IsWord(r[i-1]) {
		return -1
	}
	starts := []int{i}
	if i < n && r[i] == '+' {
		starts = []int{i + 1, i} // with the plus first, then without (which then fails on \d)
	}
	for _, j := range starts {
		if j >= n || !pyc.IsDecimal(r[j]) {
			continue
		}
		k := j + 1
		run := 0
		for k+run < n && isPhoneClass(r[k+run]) {
			run++
		}
		for l := run; l >= 7; l-- {
			e := k + l
			if e < n && pyc.IsDecimal(r[e]) && (e+1 == n || !pyc.IsWord(r[e+1])) {
				return e + 1
			}
		}
	}
	return -1
}

// Default is the default redactor: emails, IBANs, Luhn-valid card numbers and phone numbers.
func Default(text string) string {
	if text == "" {
		return text
	}
	text = email.ReplaceAllString(text, "[EMAIL]")
	text = iban.ReplaceAllString(text, "[IBAN]")
	text = card.ReplaceAllStringFunc(text, cardRepl)
	return phone(text)
}

// LoadHook returns the redactor for a config hook spec. An empty spec gives Default.
func LoadHook(spec string) (Redactor, error) {
	if spec == "" {
		return Default, nil
	}
	mod, fn, _ := strings.Cut(spec, ":")
	if fn == "" {
		return nil, fmt.Errorf("redact hook must look like 'package.module:function', got %s", pyc.StrRepr(spec))
	}
	return nil, fmt.Errorf("redact hook %s names a Python function (%s.%s); custom hooks are not supported by the Go port yet", pyc.StrRepr(spec), mod, fn)
}

// Trace redacts every text field of t in place and returns it.
func Trace(t *schema.Trace, r Redactor) *schema.Trace {
	if r == nil {
		r = Default
	}
	t.Input = r(t.Input)
	t.Output = r(t.Output)
	for i := range t.ToolCalls {
		c := &t.ToolCalls[i]
		if c.Result != nil {
			s := r(*c.Result)
			c.Result = &s
		}
		args := pyc.NewObject()
		for _, k := range c.Arguments.Keys() {
			v, _ := c.Arguments.Get(k)
			if s, ok := v.(string); ok {
				v = r(s)
			}
			args.Set(k, v)
		}
		c.Arguments = args
	}
	for i, m := range t.Messages {
		o, ok := m.(*pyc.Object)
		if !ok {
			continue
		}
		if s, ok := o.GetOr("content", nil).(string); ok {
			cp := o.Copy()
			cp.Set("content", r(s))
			t.Messages[i] = cp
		}
	}
	return t
}
