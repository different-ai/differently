package chart

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/mod/semver"
)

// A Range is a set of chart versions written as npm writes them: an exact
// version, ^1.2.3, ~1.2.3, 1.2.x, 1.x, *, comparisons such as >=1.2.0 <2,
// and || between alternatives.
type Range struct {
	text string
	// any is a list of alternatives; each is a list of comparisons that
	// must all hold.
	any [][]comparison
	// pre are the major.minor.patch of the prereleases the range names: a
	// prerelease is in the range only when one of its comparisons names a
	// prerelease of the same version, as npm does.
	pre map[string]bool
}

type comparison struct {
	op string // =, <, <=, >, >=
	v  version
}

type version struct {
	major, minor, patch int
	pre                 string
}

func (v version) String() string {
	s := fmt.Sprintf("%d.%d.%d", v.major, v.minor, v.patch)
	if v.pre != "" {
		s += "-" + v.pre
	}
	return s
}

func (v version) core() string { return fmt.Sprintf("%d.%d.%d", v.major, v.minor, v.patch) }

func (v version) cmp(o version) int {
	return semver.Compare("v"+v.String(), "v"+o.String())
}

// IsRange says whether a stack's version is a range rather than one exact
// version.
func IsRange(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	if strings.ContainsAny(s, "^~*xX<>=| ") {
		return true
	}
	return strings.Count(strings.SplitN(strings.TrimPrefix(s, "v"), "-", 2)[0], ".") < 2
}

// ParseRange reads a range.
func ParseRange(s string) (*Range, error) {
	r := &Range{text: strings.TrimSpace(s), pre: map[string]bool{}}
	if r.text == "" {
		return nil, fmt.Errorf("an empty version range")
	}
	for _, alt := range strings.Split(r.text, "||") {
		alt = strings.TrimSpace(alt)
		// "1.2.3 - 2.3.4" is a hyphen range.
		if lo, hi, ok := strings.Cut(alt, " - "); ok {
			a, err := partial(strings.TrimSpace(lo))
			if err != nil {
				return nil, err
			}
			b, err := partial(strings.TrimSpace(hi))
			if err != nil {
				return nil, err
			}
			cs := []comparison{{">=", a.floor()}}
			cs = append(cs, b.upper(true)...)
			r.note(cs)
			r.any = append(r.any, cs)
			continue
		}
		var all []comparison
		fields := strings.Fields(alt)
		if len(fields) == 0 {
			fields = []string{"*"}
		}
		for i := 0; i < len(fields); i++ {
			f := fields[i]
			// ">= 1.2.3" with a space after the operator.
			if strings.Trim(f, "<>=") == "" && i+1 < len(fields) {
				f += fields[i+1]
				i++
			}
			cs, err := term(f)
			if err != nil {
				return nil, fmt.Errorf("version range %q: %w", r.text, err)
			}
			all = append(all, cs...)
		}
		r.note(all)
		r.any = append(r.any, all)
	}
	return r, nil
}

func (r *Range) note(cs []comparison) {
	for _, c := range cs {
		if c.v.pre != "" {
			r.pre[c.v.core()] = true
		}
	}
}

func (r *Range) String() string { return r.text }

// Contains says whether a version is in the range.
func (r *Range) Contains(s string) bool {
	v, err := exact(s)
	if err != nil {
		return false
	}
	if v.pre != "" && !r.pre[v.core()] {
		return false
	}
	for _, all := range r.any {
		ok := true
		for _, c := range all {
			d := v.cmp(c.v)
			switch c.op {
			case "=":
				ok = d == 0
			case "<":
				ok = d < 0
			case "<=":
				ok = d <= 0
			case ">":
				ok = d > 0
			case ">=":
				ok = d >= 0
			}
			if !ok {
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// Breaking is the first version after from that npm's ^ counts as
// breaking, when the range takes it or anything past it: the next major
// version, or for 0.x the next minor, or for 0.0.x the next patch. It is ""
// when the range stops before it, as ^ and ~ do.
func (r *Range) Breaking(from string) string {
	v, err := exact(from)
	if err != nil {
		return ""
	}
	var next version
	switch {
	case v.major > 0:
		next = version{major: v.major + 1}
	case v.minor > 0:
		next = version{minor: v.minor + 1}
	default:
		next = version{patch: v.patch + 1}
	}
	// A range may skip the next one and take later ones (^1.4.0 || ^3.0.0,
	// or >=1.4.0 with no end): each alternative's own bounds and a far
	// version answer for those.
	probes := []version{next, {major: next.major + 1000}}
	for _, all := range r.any {
		for _, c := range all {
			if c.op != "<" && c.op != "<=" && c.v.cmp(next) >= 0 {
				probes = append(probes, c.v)
			}
		}
	}
	for _, p := range probes {
		if r.Contains(p.String()) {
			return next.String()
		}
	}
	return ""
}

// Newest is the newest of versions in the range, "" when none is.
func (r *Range) Newest(versions []string) string {
	in := r.Filter(versions)
	if len(in) == 0 {
		return ""
	}
	return in[0]
}

// Filter is the versions in the range, newest first.
func (r *Range) Filter(versions []string) []string {
	var in []string
	for _, v := range versions {
		if r.Contains(v) {
			in = append(in, strings.TrimPrefix(v, "v"))
		}
	}
	SortVersions(in)
	return in
}

// SortVersions sorts versions newest first. One that is not a version goes
// last.
func SortVersions(vs []string) {
	sort.SliceStable(vs, func(i, j int) bool {
		return semver.Compare("v"+strings.TrimPrefix(vs[i], "v"), "v"+strings.TrimPrefix(vs[j], "v")) > 0
	})
}

// ValidVersion says whether s is one exact version, such as 1.2.3 or
// 1.2.3-rc.1.
func ValidVersion(s string) bool {
	_, err := exact(s)
	return err == nil
}

// partialVersion is a version that may leave its minor or patch out or
// write them x or *: 1, 1.2, 1.2.x.
type partialVersion struct {
	v     version
	parts int // how many of major, minor, patch are given
}

func (p partialVersion) floor() version {
	return version{p.v.major, p.v.minor, p.v.patch, p.v.pre}
}

// upper is the comparison that ends a partial version: <2.0.0 for 1.x,
// <1.3.0 for 1.2, <=1.2.3 for 1.2.3 when inclusive.
func (p partialVersion) upper(inclusive bool) []comparison {
	switch p.parts {
	case 0:
		return nil
	case 1:
		return []comparison{{"<", version{p.v.major + 1, 0, 0, "0"}}}
	case 2:
		return []comparison{{"<", version{p.v.major, p.v.minor + 1, 0, "0"}}}
	}
	if inclusive {
		return []comparison{{"<=", p.v}}
	}
	return []comparison{{"<", p.v}}
}

func exact(s string) (version, error) {
	p, err := partial(s)
	if err != nil {
		return version{}, err
	}
	if p.parts != 3 {
		return version{}, fmt.Errorf("%q is not one version", s)
	}
	return p.v, nil
}

func partial(s string) (partialVersion, error) {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "="), "v")
	if s == "" || s == "*" || s == "x" || s == "X" {
		return partialVersion{}, nil
	}
	core, pre, _ := strings.Cut(s, "-")
	core, _, _ = strings.Cut(core, "+")
	if pre != "" {
		pre, _, _ = strings.Cut(pre, "+")
	}
	nums := strings.Split(core, ".")
	if len(nums) > 3 {
		return partialVersion{}, fmt.Errorf("%q is not a version", s)
	}
	var p partialVersion
	for i, n := range nums {
		if n == "x" || n == "X" || n == "*" {
			break
		}
		v, err := strconv.Atoi(n)
		if err != nil || v < 0 || (len(n) > 1 && n[0] == '0') {
			return partialVersion{}, fmt.Errorf("%q is not a version", s)
		}
		switch i {
		case 0:
			p.v.major = v
		case 1:
			p.v.minor = v
		case 2:
			p.v.patch = v
		}
		p.parts = i + 1
	}
	if pre != "" {
		if p.parts != 3 || !semver.IsValid("v"+core+"-"+pre) {
			return partialVersion{}, fmt.Errorf("%q is not a version", s)
		}
		p.v.pre = pre
	}
	return p, nil
}

// term is one word of a range: an operator and a version, or a version
// with ^ or ~, or a partial version.
func term(f string) ([]comparison, error) {
	switch {
	case strings.HasPrefix(f, "^"):
		p, err := partial(f[1:])
		if err != nil {
			return nil, err
		}
		lo := comparison{">=", p.floor()}
		switch {
		case p.parts == 0:
			return nil, nil
		case p.v.major > 0 || p.parts == 1:
			return []comparison{lo, {"<", version{p.v.major + 1, 0, 0, "0"}}}, nil
		case p.v.minor > 0 || p.parts == 2:
			return []comparison{lo, {"<", version{0, p.v.minor + 1, 0, "0"}}}, nil
		default:
			return []comparison{lo, {"<", version{0, 0, p.v.patch + 1, "0"}}}, nil
		}
	case strings.HasPrefix(f, "~"):
		p, err := partial(strings.TrimPrefix(f[1:], ">"))
		if err != nil {
			return nil, err
		}
		lo := comparison{">=", p.floor()}
		switch p.parts {
		case 0:
			return nil, nil
		case 1:
			return []comparison{lo, {"<", version{p.v.major + 1, 0, 0, "0"}}}, nil
		default:
			return []comparison{lo, {"<", version{p.v.major, p.v.minor + 1, 0, "0"}}}, nil
		}
	}
	op := ""
	for _, o := range []string{">=", "<=", ">", "<", "="} {
		if strings.HasPrefix(f, o) {
			op = o
			break
		}
	}
	p, err := partial(strings.TrimPrefix(f, op))
	if err != nil {
		return nil, err
	}
	if p.parts == 0 {
		if op == "<" || op == ">" {
			return nil, fmt.Errorf("%q matches no version", f)
		}
		return nil, nil
	}
	switch op {
	case "", "=":
		if p.parts == 3 {
			return []comparison{{"=", p.v}}, nil
		}
		return append([]comparison{{">=", p.floor()}}, p.upper(false)...), nil
	case ">=":
		return []comparison{{">=", p.floor()}}, nil
	case "<":
		return []comparison{{"<", version{p.v.major, p.v.minor, p.v.patch, orZero(p)}}}, nil
	case ">":
		if p.parts == 3 {
			return []comparison{{">", p.v}}, nil
		}
		// >1.2 is >=1.3.0.
		u := p.upper(false)
		return []comparison{{">=", version{u[0].v.major, u[0].v.minor, u[0].v.patch, ""}}}, nil
	case "<=":
		if p.parts == 3 {
			return []comparison{{"<=", p.v}}, nil
		}
		return p.upper(false), nil
	}
	return nil, fmt.Errorf("%q is not a version comparison", f)
}

// orZero keeps <1.2.0 from taking 1.2.0-rc.1: the lowest prerelease.
func orZero(p partialVersion) string {
	if p.v.pre != "" {
		return p.v.pre
	}
	return "0"
}
