package containerapps

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// hcl writes Terraform configuration in `tofu fmt` style. It is the same
// writer the needs' recipes use (internal/needs), with object and list
// values, which the request bodies of azapi resources are made of.
type hcl struct {
	b     strings.Builder
	depth int
}

// expr is a value written as it is, not quoted: a reference or a type.
type expr string

// obj is an object value whose keys keep the order they are given in, so a
// request body reads in the order Azure documents it. A nil value leaves
// its key out.
type obj []field

type field struct {
	k string
	v any
}

// with returns o with the key set, or left out when v is nil.
func (o obj) with(k string, v any) obj { return append(o, field{k, v}) }

func (w *hcl) indent() string { return strings.Repeat("  ", w.depth) }
func (w *hcl) raw(s string)   { w.b.WriteString(s) }
func (w *hcl) blank()         { w.b.WriteString("\n") }
func (w *hcl) String() string { return alignHCL(w.b.String()) }

func (w *hcl) open(header string) {
	fmt.Fprintf(&w.b, "%s%s {\n", w.indent(), header)
	w.depth++
}

func (w *hcl) close() {
	w.depth--
	fmt.Fprintf(&w.b, "%s}\n", w.indent())
}

func (w *hcl) comment(format string, a ...any) {
	fmt.Fprintf(&w.b, "%s# %s\n", w.indent(), fmt.Sprintf(format, a...))
}

func (w *hcl) attr(key string, value any) {
	fmt.Fprintf(&w.b, "%s%s = %s\n", w.indent(), objectKey(key), w.value(value, w.depth))
}

// value writes v at the given depth: what follows the "key = " of a line
// at that depth.
func (w *hcl) value(value any, depth int) string {
	pad := strings.Repeat("  ", depth)
	switch v := value.(type) {
	case expr:
		return string(v)
	case string:
		return quote(v)
	case int:
		return strconv.Itoa(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	case []string:
		parts := make([]string, len(v))
		for i, s := range v {
			parts[i] = quote(s)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case []expr:
		parts := make([]string, len(v))
		for i, s := range v {
			parts[i] = string(s)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]string:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) == 0 {
			return "{}"
		}
		var b strings.Builder
		b.WriteString("{\n")
		for _, k := range keys {
			fmt.Fprintf(&b, "%s  %s = %s\n", pad, quote(k), quote(v[k]))
		}
		b.WriteString(pad + "}")
		return b.String()
	case obj:
		var b strings.Builder
		n := 0
		for _, f := range v {
			if f.v == nil {
				continue
			}
			if n == 0 {
				b.WriteString("{\n")
			}
			n++
			fmt.Fprintf(&b, "%s  %s = %s\n", pad, objectKey(f.k), w.value(f.v, depth+1))
		}
		if n == 0 {
			return "{}"
		}
		b.WriteString(pad + "}")
		return b.String()
	case []obj:
		if len(v) == 0 {
			return "[]"
		}
		var b strings.Builder
		b.WriteString("[\n")
		for _, o := range v {
			fmt.Fprintf(&b, "%s  %s,\n", pad, w.value(o, depth+1))
		}
		b.WriteString(pad + "]")
		return b.String()
	}
	panic(fmt.Sprintf("containerapps: no HCL form for %T", value))
}

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// objectKey writes a key bare when it can be, quoted when it cannot.
func objectKey(k string) string {
	if identRE.MatchString(k) {
		return k
	}
	return quote(k)
}

// quote writes a string literal. Template sequences are escaped, so no value
// from a chart can be read as an expression, and control characters are
// written as escapes.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\':
			b.WriteString(`\\`)
		case c == '"':
			b.WriteString(`\"`)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\r':
			b.WriteString(`\r`)
		case c == '\t':
			b.WriteString(`\t`)
		case c < 0x20 || c == 0x7f:
			fmt.Fprintf(&b, `\u%04x`, c)
		case (c == '$' || c == '%') && i+1 < len(s) && s[i+1] == '{':
			b.WriteByte(c)
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// An attribute on one line. One whose value opens over several lines stands
// alone, as `tofu fmt` leaves it.
var attrRE = regexp.MustCompile(`^(\s*)([A-Za-z0-9_"-]+) = (.*[^{\[(])$`)

// alignHCL lines up the equals signs of neighbouring attributes, as
// `tofu fmt` does: a run of attribute lines at one depth, ended by a blank
// line, a comment, a block or the inside of a value that spans lines.
func alignHCL(text string) string {
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); {
		m := attrRE.FindStringSubmatch(lines[i])
		if m == nil {
			i++
			continue
		}
		j, width := i, 0
		for ; j < len(lines); j++ {
			n := attrRE.FindStringSubmatch(lines[j])
			if n == nil || n[1] != m[1] {
				break
			}
			if len(n[2]) > width {
				width = len(n[2])
			}
		}
		for k := i; k < j; k++ {
			n := attrRE.FindStringSubmatch(lines[k])
			lines[k] = fmt.Sprintf("%s%-*s = %s", n[1], width, n[2], n[3])
		}
		i = j
	}
	return strings.Join(lines, "\n")
}
