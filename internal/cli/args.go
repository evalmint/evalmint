package cli

import (
	"fmt"
	"strconv"
	"strings"
)

// A small argparse work-alike: long options with a value (next argument or "--opt=v"),
// store-true flags, positionals anywhere, "--" to end options, unique-prefix
// abbreviations, required options and one required mutually exclusive group.

type option struct {
	name     string // "--cases"
	metavar  string
	flag     bool
	required bool
	isFloat  bool
	help     string
	def      string
}

type command struct {
	prog        string
	options     []option
	positionals []string
	group       []string // required, mutually exclusive
}

type parsed struct {
	vals  map[string]string
	set   map[string]bool
	flags map[string]bool
	pos   []string
}

func (p *parsed) str(name string) string { return p.vals[name] }

type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func (c *command) usage() string {
	parts := []string{"usage: " + c.prog, "[-h]"}
	inGroup := map[string]bool{}
	for _, g := range c.group {
		inGroup[g] = true
	}
	groupDone := false
	for _, o := range c.options {
		if inGroup[o.name] {
			if !groupDone {
				var alts []string
				for _, g := range c.group {
					for _, oo := range c.options {
						if oo.name == g {
							alts = append(alts, oo.name+" "+oo.metavar)
						}
					}
				}
				parts = append(parts, "("+strings.Join(alts, " | ")+")")
				groupDone = true
			}
			continue
		}
		s := o.name
		if !o.flag {
			s += " " + o.metavar
		}
		if !o.required {
			s = "[" + s + "]"
		}
		parts = append(parts, s)
	}
	parts = append(parts, c.positionals...)
	return strings.Join(parts, " ")
}

func (c *command) help() string {
	var b strings.Builder
	b.WriteString(c.usage() + "\n")
	if len(c.positionals) > 0 {
		b.WriteString("\npositional arguments:\n")
		for _, p := range c.positionals {
			fmt.Fprintf(&b, "  %s\n", p)
		}
	}
	b.WriteString("\noptions:\n  -h, --help            show this help message and exit\n")
	for _, o := range c.options {
		name := o.name
		if !o.flag {
			name += " " + o.metavar
		}
		if o.help != "" {
			fmt.Fprintf(&b, "  %-21s %s\n", name, o.help)
		} else {
			fmt.Fprintf(&b, "  %s\n", name)
		}
	}
	return b.String()
}

func (c *command) fail(format string, a ...any) error {
	return &usageError{fmt.Sprintf("%s\n%s: error: %s", c.usage(), c.prog, fmt.Sprintf(format, a...))}
}

func (c *command) find(arg string) (*option, error) {
	for i := range c.options {
		if c.options[i].name == arg {
			return &c.options[i], nil
		}
	}
	var matches []*option
	for i := range c.options {
		if strings.HasPrefix(c.options[i].name, arg) {
			matches = append(matches, &c.options[i])
		}
	}
	if strings.HasPrefix("--help", arg) && len(arg) > 2 {
		if len(matches) == 0 {
			return &option{name: "--help", flag: true}, nil
		}
	}
	switch len(matches) {
	case 0:
		return nil, nil
	case 1:
		return matches[0], nil
	}
	var names []string
	for _, m := range matches {
		names = append(names, m.name)
	}
	return nil, c.fail("ambiguous option: %s could match %s", arg, strings.Join(names, ", "))
}

var errHelp = &usageError{"help"}

func (c *command) parse(args []string) (*parsed, error) {
	p := &parsed{vals: map[string]string{}, set: map[string]bool{}, flags: map[string]bool{}}
	for _, o := range c.options {
		if o.def != "" {
			p.vals[o.name] = o.def
		}
	}
	var unknown []string
	onlyPos := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if onlyPos || a == "-" || !strings.HasPrefix(a, "-") {
			p.pos = append(p.pos, a)
			continue
		}
		if a == "--" {
			onlyPos = true
			continue
		}
		if a == "-h" {
			return nil, errHelp
		}
		name, val, hasVal := strings.Cut(a, "=")
		o, err := c.find(name)
		if err != nil {
			return nil, err
		}
		if o == nil {
			unknown = append(unknown, a)
			continue
		}
		if o.name == "--help" {
			return nil, errHelp
		}
		if o.flag {
			if hasVal {
				return nil, c.fail("argument %s: ignored explicit argument %s", o.name, strconv.Quote(val))
			}
			p.flags[o.name] = true
			p.set[o.name] = true
			continue
		}
		if !hasVal {
			if i+1 >= len(args) || (strings.HasPrefix(args[i+1], "-") && args[i+1] != "-" && !looksNegative(args[i+1])) {
				return nil, c.fail("argument %s: expected one argument", o.name)
			}
			i++
			val = args[i]
		}
		if o.isFloat {
			if _, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err != nil {
				return nil, c.fail("argument %s: invalid float value: '%s'", o.name, val)
			}
		}
		for _, g := range c.group {
			if g == o.name {
				for _, other := range c.group {
					if other != g && p.set[other] {
						return nil, c.fail("argument %s: not allowed with argument %s", g, other)
					}
				}
			}
		}
		p.vals[o.name] = val
		p.set[o.name] = true
	}
	var missing []string
	for _, o := range c.options {
		if o.required && !p.set[o.name] {
			missing = append(missing, o.name)
		}
	}
	for i := len(p.pos); i < len(c.positionals); i++ {
		missing = append(missing, c.positionals[i])
	}
	if len(p.pos) > len(c.positionals) {
		unknown = append(unknown, p.pos[len(c.positionals):]...)
		p.pos = p.pos[:len(c.positionals)]
	}
	if len(missing) > 0 {
		return nil, c.fail("the following arguments are required: %s", strings.Join(missing, ", "))
	}
	if len(c.group) > 0 {
		any := false
		for _, g := range c.group {
			any = any || p.set[g]
		}
		if !any {
			return nil, c.fail("one of the arguments %s is required", strings.Join(c.group, " "))
		}
	}
	if len(unknown) > 0 {
		return nil, &usageError{fmt.Sprintf("usage: evalmint [-h] [--version] {import,run,gate} ...\nevalmint: error: unrecognized arguments: %s", strings.Join(unknown, " "))}
	}
	return p, nil
}

func looksNegative(s string) bool {
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}
