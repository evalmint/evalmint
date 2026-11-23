package pyc

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// ReadText reads a UTF-8 file the way Python's open(path, encoding="utf-8") does:
// invalid UTF-8 is an error and newlines are translated to "\n".
func ReadText(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", &FileError{Err: err, Name: path}
	}
	if !utf8.Valid(b) {
		i := 0
		for i < len(b) {
			r, size := utf8.DecodeRune(b[i:])
			if r == utf8.RuneError && size <= 1 {
				break
			}
			i += size
		}
		return "", fmt.Errorf("'utf-8' codec can't decode byte 0x%02x in position %d: invalid start byte", b[i], i)
	}
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n"), nil
}

// Lines splits text into lines that keep their "\n", like iterating a Python text file.
func Lines(text string) []string {
	var out []string
	for text != "" {
		i := strings.IndexByte(text, '\n')
		if i < 0 {
			out = append(out, text)
			break
		}
		out = append(out, text[:i+1])
		text = text[i+1:]
	}
	return out
}

// SplitLines is Python's str.splitlines(): it also splits on \v, \f, \x1c-\x1e,
// \x85, U+2028 and U+2029.
func SplitLines(text string) []string {
	var out []string
	var cur strings.Builder
	r := []rune(text)
	for i := 0; i < len(r); i++ {
		c := r[i]
		switch c {
		case '\n', '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', 0x2028, 0x2029:
			out = append(out, cur.String())
			cur.Reset()
		case '\r':
			out = append(out, cur.String())
			cur.Reset()
			if i+1 < len(r) && r[i+1] == '\n' {
				i++
			}
		default:
			cur.WriteRune(c)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// WriteText writes a file, creating nothing else (Python's Path.write_text).
func WriteText(path, text string) error {
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return &FileError{Err: err, Name: path}
	}
	return nil
}

// MkdirAll is Path.mkdir(parents=True, exist_ok=True).
func MkdirAll(dir string) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Clean(dir), 0o755); err != nil {
		return &FileError{Err: err, Name: dir}
	}
	return nil
}
