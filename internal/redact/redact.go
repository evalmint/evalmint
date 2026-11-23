// Package redact is the PII redaction hook. It is applied to every prompt before a model
// call (see llm.RedactingClient) and optionally to traces at import time.
//
// The default redactor is regex-based and deliberately conservative. A custom hook in
// evalmint.toml ([redact] hook) is reported as unsupported for now.
package redact

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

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

// phoneRE is a phone number followed by a non-word character or the end. RE2 has no
// lookbehind, so phone checks the character before by hand.
var phoneRE = regexp.MustCompile(`(\+?[0-9][0-9 ().-]{7,}[0-9])(?:[^\pL\pN_]|$)`)

func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) }

// phone replaces phone numbers with at least 9 digits, not glued to a word, with [PHONE].
func phone(text string) string {
	var b strings.Builder
	last := 0
	for pos := 0; pos < len(text); {
		m := phoneRE.FindStringSubmatchIndex(text[pos:])
		if m == nil {
			break
		}
		start, end := pos+m[2], pos+m[3]
		prev, _ := utf8.DecodeLastRuneInString(text[:start])
		if start > 0 && isWord(prev) {
			pos = start + 1
			continue
		}
		if len(nonDigit.ReplaceAllString(text[start:end], "")) >= 9 {
			b.WriteString(text[last:start] + "[PHONE]")
			last = end
		}
		pos = end
	}
	return b.String() + text[last:]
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
		return nil, fmt.Errorf("redact hook must look like 'package.module:function', got %q", spec)
	}
	return nil, fmt.Errorf("redact hook %q names a function (%s.%s); custom hooks are not supported yet", spec, mod, fn)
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
		for k, v := range c.Arguments {
			if s, ok := v.(string); ok {
				c.Arguments[k] = r(s)
			}
		}
	}
	for _, m := range t.Messages {
		if s, ok := m["content"].(string); ok {
			m["content"] = r(s)
		}
	}
	return t
}
