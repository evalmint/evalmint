package pyc

import (
	"errors"
	"strings"
)

// ShlexSplit is Python's shlex.split(s) (POSIX mode, no comments).
func ShlexSplit(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	inTok := false
	r := []rune(s)
	n := len(r)
	isSpace := func(c rune) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' }
	for i := 0; i < n; i++ {
		c := r[i]
		switch {
		case isSpace(c):
			if inTok {
				out = append(out, cur.String())
				cur.Reset()
				inTok = false
			}
		case c == '\\':
			if i+1 >= n {
				return nil, errors.New("No escaped character")
			}
			i++
			cur.WriteRune(r[i])
			inTok = true
		case c == '\'':
			inTok = true
			i++
			for ; i < n && r[i] != '\''; i++ {
				cur.WriteRune(r[i])
			}
			if i >= n {
				return nil, errors.New("No closing quotation")
			}
		case c == '"':
			inTok = true
			i++
			for ; i < n && r[i] != '"'; i++ {
				if r[i] == '\\' {
					if i+1 >= n {
						return nil, errors.New("No escaped character")
					}
					if r[i+1] == '"' || r[i+1] == '\\' {
						i++
						cur.WriteRune(r[i])
						continue
					}
				}
				cur.WriteRune(r[i])
			}
			if i >= n {
				return nil, errors.New("No closing quotation")
			}
		default:
			cur.WriteRune(c)
			inTok = true
		}
	}
	if inTok {
		out = append(out, cur.String())
	}
	return out, nil
}

func pathParts(s string) (root string, parts []string) {
	switch {
	case strings.HasPrefix(s, "//") && !strings.HasPrefix(s, "///"):
		root = "//"
	case strings.HasPrefix(s, "/"):
		root = "/"
	}
	for _, p := range strings.Split(s, "/") {
		if p != "" && p != "." {
			parts = append(parts, p)
		}
	}
	return root, parts
}

// Path is str(pathlib.Path(s)) on POSIX.
func Path(s string) string {
	root, parts := pathParts(s)
	out := root + strings.Join(parts, "/")
	if out == "" {
		return "."
	}
	return out
}

// PathName is pathlib.Path(s).name.
func PathName(s string) string {
	_, parts := pathParts(s)
	if len(parts) == 0 {
		return ""
	}
	return parts[len(parts)-1]
}

// PathJoin is str(pathlib.Path(dir) / name).
func PathJoin(dir, name string) string {
	p := Path(dir)
	if p == "." {
		return Path(name)
	}
	if strings.HasSuffix(p, "/") {
		return p + name
	}
	return p + "/" + name
}
