package cloudrun

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// hcl writes Terraform configuration in `tofu fmt` style: two-space
// indents, and the equals signs of a run of single-line attributes lined up.
type hcl struct {
	b     strings.Builder
	depth int
}

// expr is a value written as it is: a reference, a function call, a list
// of references.
type expr string

func (w *hcl) indent() string { return strings.Repeat("  ", w.depth) }
func (w *hcl) raw(s string)   { w.b.WriteString(s) }
func (w *hcl) blank()         { w.b.WriteString("\n") }

// comment writes s as comment lines of at most 80 columns.
func (w *hcl) comment(s string) {
	width := 80 - len(w.indent()) - 2
	line := ""
	for _, word := range strings.Fields(s) {
		if line != "" && len(line)+1+len(word) > width {
			fmt.Fprintf(&w.b, "%s# %s\n", w.indent(), line)
			line = ""
		}
		if line != "" {
			line += " "
		}
		line += word
	}
	fmt.Fprintf(&w.b, "%s# %s\n", w.indent(), line)
}

func (w *hcl) open(header string) {
	fmt.Fprintf(&w.b, "%s%s {\n", w.indent(), header)
	w.depth++
}

func (w *hcl) close() {
	w.depth--
	// An empty block is written `name {}`, as the formatter leaves it.
	s := w.b.String()
	if strings.HasSuffix(s, " {\n") {
		w.b.Reset()
		w.b.WriteString(strings.TrimSuffix(s, "\n") + "}\n")
		return
	}
	fmt.Fprintf(&w.b, "%s}\n", w.indent())
}

func (w *hcl) attr(key string, value any) {
	fmt.Fprintf(&w.b, "%s%s = %s\n", w.indent(), key, w.value(value))
}

func (w *hcl) value(value any) string {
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
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		b.WriteString("{\n")
		for _, k := range keys {
			fmt.Fprintf(&b, "%s  %s = %s\n", w.indent(), quote(k), quote(v[k]))
		}
		b.WriteString(w.indent() + "}")
		return b.String()
	}
	panic(fmt.Sprintf("cloudrun: no HCL form for %T", value))
}

func (w *hcl) String() string { return alignHCL(w.b.String()) }

// attrRE is an attribute on one line. One whose value opens over several
// lines stands alone, as `tofu fmt` leaves it.
var attrRE = regexp.MustCompile(`^(\s*)([A-Za-z0-9_"./-]+) = (.*[^{\[(])$`)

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
			width = max(width, len(n[2]))
		}
		for k := i; k < j; k++ {
			n := attrRE.FindStringSubmatch(lines[k])
			lines[k] = fmt.Sprintf("%s%-*s = %s", n[1], width, n[2], n[3])
		}
		i = j
	}
	return strings.Join(lines, "\n")
}

// quote writes a string literal. Template sequences are escaped so no value
// from a chart is ever read as an expression.
func quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`, "${", "$${", "%{", "%%{")
	return `"` + r.Replace(s) + `"`
}
