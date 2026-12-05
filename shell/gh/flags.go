package gh

import (
	"encoding/csv"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// FlagSet parses flags with the semantics of spf13/pflag as GitHub CLI uses
// it: --name=value, --name value, -n value, -nvalue, grouped boolean
// shorthands (-dw), --bool=false, "--" to end flags, and positional
// arguments interspersed with flags. Error messages match pflag's.
type FlagSet struct {
	flags []*Flag
	long  map[string]*Flag
	short map[byte]*Flag
}

// Flag is one defined flag.
type Flag struct {
	Name      string
	Shorthand string
	Usage     string
	// ValueName is the placeholder shown in help, such as "string".
	ValueName string
	DefValue  string
	Hidden    bool
	// Inherited marks flags defined by a parent command (help, --repo).
	Inherited bool
	Changed   bool
	isBool    bool
	set       func(string) error
}

func newFlagSet() *FlagSet {
	return &FlagSet{long: map[string]*Flag{}, short: map[byte]*Flag{}}
}

func (fs *FlagSet) add(f *Flag) *Flag {
	if _, dup := fs.long[f.Name]; dup {
		panic("gh: duplicate flag --" + f.Name)
	}
	fs.long[f.Name] = f
	if f.Shorthand != "" {
		if len(f.Shorthand) != 1 {
			panic("gh: shorthand must be one character: " + f.Shorthand)
		}
		if _, dup := fs.short[f.Shorthand[0]]; dup {
			panic("gh: duplicate shorthand -" + f.Shorthand)
		}
		fs.short[f.Shorthand[0]] = f
	}
	fs.flags = append(fs.flags, f)
	return f
}

// Bool defines a boolean flag.
func (fs *FlagSet) Bool(p *bool, name, shorthand string, value bool, usage string) *Flag {
	*p = value
	return fs.add(&Flag{Name: name, Shorthand: shorthand, Usage: usage, DefValue: strconv.FormatBool(value), isBool: true,
		set: func(s string) error {
			v, err := strconv.ParseBool(s)
			if err != nil {
				return err
			}
			*p = v
			return nil
		}})
}

// String defines a string flag.
func (fs *FlagSet) String(p *string, name, shorthand, value, usage string) *Flag {
	*p = value
	return fs.add(&Flag{Name: name, Shorthand: shorthand, Usage: usage, ValueName: "string", DefValue: value,
		set: func(s string) error { *p = s; return nil }})
}

// Int defines an integer flag.
func (fs *FlagSet) Int(p *int, name, shorthand string, value int, usage string) *Flag {
	*p = value
	return fs.add(&Flag{Name: name, Shorthand: shorthand, Usage: usage, ValueName: "int", DefValue: strconv.Itoa(value),
		set: func(s string) error {
			v, err := strconv.ParseInt(s, 0, strconv.IntSize)
			if err != nil {
				return err
			}
			*p = int(v)
			return nil
		}})
}

// StringSlice defines a repeatable flag whose values are also split on
// commas, as pflag's StringSlice does (with CSV quoting).
func (fs *FlagSet) StringSlice(p *[]string, name, shorthand string, value []string, usage string) *Flag {
	*p = slices.Clone(value)
	changed := false
	return fs.add(&Flag{Name: name, Shorthand: shorthand, Usage: usage, ValueName: "strings", DefValue: "[" + strings.Join(value, ",") + "]",
		set: func(s string) error {
			values, err := readCSV(s)
			if err != nil {
				return err
			}
			if !changed {
				*p = values
				changed = true
			} else {
				*p = append(*p, values...)
			}
			return nil
		}})
}

// StringArray defines a repeatable flag whose values are kept verbatim.
func (fs *FlagSet) StringArray(p *[]string, name, shorthand string, value []string, usage string) *Flag {
	*p = slices.Clone(value)
	changed := false
	return fs.add(&Flag{Name: name, Shorthand: shorthand, Usage: usage, ValueName: "stringArray", DefValue: "[" + strings.Join(value, ",") + "]",
		set: func(s string) error {
			if !changed {
				*p = []string{s}
				changed = true
			} else {
				*p = append(*p, s)
			}
			return nil
		}})
}

// Enum defines a string flag restricted to values, like gh's
// cmdutil.StringEnumFlag.
func (fs *FlagSet) Enum(p *string, name, shorthand, value string, values []string, usage string) *Flag {
	*p = value
	return fs.add(&Flag{Name: name, Shorthand: shorthand, Usage: fmt.Sprintf("%s: {%s}", usage, strings.Join(values, "|")),
		ValueName: "string", DefValue: value,
		set: func(s string) error {
			for _, v := range values {
				if strings.EqualFold(s, v) {
					*p = v
					return nil
				}
			}
			return fmt.Errorf("valid values are {%s}", strings.Join(values, "|"))
		}})
}

// Lookup returns a flag by long name.
func (fs *FlagSet) Lookup(name string) *Flag { return fs.long[name] }

// Changed reports whether a flag was set on the command line.
func (fs *FlagSet) Changed(name string) bool {
	f := fs.long[name]
	return f != nil && f.Changed
}

func readCSV(s string) ([]string, error) {
	if s == "" {
		return []string{}, nil
	}
	reader := csv.NewReader(strings.NewReader(s))
	reader.LazyQuotes = false
	return reader.Read()
}

func (f *Flag) display() string {
	if f.Shorthand != "" {
		return "-" + f.Shorthand + ", --" + f.Name
	}
	return "--" + f.Name
}

func (f *Flag) apply(value string) error {
	if err := f.set(value); err != nil {
		return fmt.Errorf("invalid argument %q for %q flag: %w", value, f.display(), err)
	}
	f.Changed = true
	return nil
}

// Parse consumes flags and returns the positional arguments. Errors are
// FlagErrors with pflag's messages.
func (fs *FlagSet) Parse(args []string) ([]string, error) {
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			return append(positional, args[i+1:]...), nil
		case strings.HasPrefix(arg, "--"):
			name, value, hasValue := strings.Cut(arg[2:], "=")
			f := fs.long[name]
			if f == nil || name == "" {
				return nil, FlagErrorf("unknown flag: --%s", name)
			}
			switch {
			case hasValue:
			case f.isBool:
				value = "true"
			case i+1 < len(args):
				i++
				value = args[i]
			default:
				return nil, FlagErrorf("flag needs an argument: --%s", name)
			}
			if err := f.apply(value); err != nil {
				return nil, FlagErrorWrap(err)
			}
		case strings.HasPrefix(arg, "-") && len(arg) > 1:
			shorthands := arg[1:]
			for j := 0; j < len(shorthands); j++ {
				c := shorthands[j]
				f := fs.short[c]
				if f == nil {
					return nil, FlagErrorf("unknown shorthand flag: %q in -%s", c, shorthands)
				}
				rest := shorthands[j+1:]
				if f.isBool {
					value := "true"
					if strings.HasPrefix(rest, "=") {
						value, j = rest[1:], len(shorthands)
					}
					if err := f.apply(value); err != nil {
						return nil, FlagErrorWrap(err)
					}
					continue
				}
				var value string
				switch {
				case rest != "":
					value = strings.TrimPrefix(rest, "=")
				case i+1 < len(args):
					i++
					value = args[i]
				default:
					return nil, FlagErrorf("flag needs an argument: %q in -%s", c, shorthands)
				}
				if err := f.apply(value); err != nil {
					return nil, FlagErrorWrap(err)
				}
				break
			}
		default:
			positional = append(positional, arg)
		}
	}
	return positional, nil
}

// usages formats flags like pflag's FlagUsages.
func flagUsages(flags []*Flag) string {
	type line struct{ left, usage string }
	var lines []line
	width := 0
	for _, f := range flags {
		if f.Hidden {
			continue
		}
		left := "      --" + f.Name
		if f.Shorthand != "" {
			left = "  -" + f.Shorthand + ", --" + f.Name
		}
		if f.ValueName != "" {
			left += " " + f.ValueName
		}
		usage := f.Usage
		if f.DefValue != "" && !f.isBool && f.DefValue != "[]" && f.DefValue != "0" {
			usage += fmt.Sprintf(" (default %q)", f.DefValue)
			if f.ValueName == "int" {
				usage = f.Usage + " (default " + f.DefValue + ")"
			}
		}
		lines = append(lines, line{left, usage})
		width = max(width, len(left))
	}
	var b strings.Builder
	for _, l := range lines {
		fmt.Fprintf(&b, "%-*s   %s\n", width, l.left, l.usage)
	}
	return b.String()
}
