package healthjob

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// hcl writes Terraform configuration in `tofu fmt` style: two spaces per
// level, and the equals signs of neighbouring one-line attributes lined up.
type hcl struct {
	b     strings.Builder
	depth int
}

// expr is a value written as it is: a reference, a function call or a type.
type expr string

// object is an HCL object written over several lines, its keys sorted.
type object map[string]any

// list is an HCL list of values; objects in it span several lines.
type list []any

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

func (w *hcl) comment(s string) { fmt.Fprintf(&w.b, "%s# %s\n", w.indent(), s) }

func (w *hcl) attr(key string, value any) {
	fmt.Fprintf(&w.b, "%s%s = %s\n", w.indent(), key, value2(value, w.depth))
}

// block writes a nested block whose body is the attributes of o, sorted.
func (w *hcl) block(header string, o object) {
	w.open(header)
	for _, k := range sortedKeys(o) {
		w.attr(k, o[k])
	}
	w.close()
}

// value2 writes a value at a depth, for the lines it spans.
func value2(value any, depth int) string {
	pad := strings.Repeat("  ", depth)
	switch v := value.(type) {
	case expr:
		return string(v)
	case string:
		return quote(v)
	case int:
		return strconv.Itoa(v)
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
		o := object{}
		for k, s := range v {
			o[k] = s
		}
		return value2(o, depth)
	case object:
		if len(v) == 0 {
			return "{}"
		}
		var b strings.Builder
		b.WriteString("{\n")
		for _, k := range sortedKeys(v) {
			fmt.Fprintf(&b, "%s  %s = %s\n", pad, objectKey(k), value2(v[k], depth+1))
		}
		b.WriteString(pad + "}")
		return b.String()
	case list:
		if len(v) == 0 {
			return "[]"
		}
		simple := true
		for _, item := range v {
			switch item.(type) {
			case object, list:
				simple = false
			}
		}
		if simple {
			parts := make([]string, len(v))
			for i, item := range v {
				parts[i] = value2(item, depth)
			}
			return "[" + strings.Join(parts, ", ") + "]"
		}
		var b strings.Builder
		b.WriteString("[\n")
		for _, item := range v {
			fmt.Fprintf(&b, "%s  %s,\n", pad, value2(item, depth+1))
		}
		b.WriteString(pad + "]")
		return b.String()
	}
	panic(fmt.Sprintf("healthjob: no HCL form for %T", value))
}

var bareKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// objectKey writes an object's key: bare when it can be, quoted otherwise.
func objectKey(k string) string {
	if bareKey.MatchString(k) {
		return k
	}
	return quote(k)
}

// quote writes a string literal. Template sequences are escaped, so a
// chart's value that holds ${ or %{ stays the text it is.
func quote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	s = strings.ReplaceAll(s, "\r", `\r`)
	s = strings.ReplaceAll(s, "\t", `\t`)
	s = strings.ReplaceAll(s, "${", "$${")
	s = strings.ReplaceAll(s, "%{", "%%{")
	return `"` + s + `"`
}

// An attribute on one line. One whose value opens over several lines stands
// alone, as `tofu fmt` leaves it.
var attrRE = regexp.MustCompile(`^(\s*)("[^"]*"|[A-Za-z0-9_-]+) = (.*[^{\[(])$`)

// alignHCL lines up the equals signs of neighbouring attributes, as
// `tofu fmt` does: a run of attribute lines at one depth, ended by a blank
// line, a comment, a block or a value that spans lines.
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

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
