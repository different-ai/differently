package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/dnsrecord"
	"github.com/different-ai/differently/internal/platform"
)

// rootOnly are the top-level keys that live only in the root file.
var rootOnly = []string{"version", "installation", "server", "defaults", "cluster", "runtime"}

// entry is one resource as found in a file.
type entry struct {
	kind kind
	name string // "" for a singleton
	node *yaml.Node
	src  Source
}

// RootFile returns the root file for path: path itself when it is a file,
// else path/differently.yaml.
func RootFile(path string) string {
	if fi, err := os.Stat(path); err == nil && fi.IsDir() {
		return filepath.Join(path, FileName)
	}
	return path
}

// IsManifest reports whether path (a file or a setup folder) is in the
// version 2 form: its root file says version: 2.
func IsManifest(path string) bool {
	b, err := os.ReadFile(RootFile(path))
	if err != nil {
		return false
	}
	var v struct {
		Version int `yaml:"version"`
	}
	_ = yaml.Unmarshal(b, &v)
	return v.Version == Version
}

// parseFile reads one YAML document and returns its top node, or nil when
// the file is empty.
func parseFile(path string) (*yaml.Node, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseBytes(path, b)
}

func parseBytes(path string, b []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, fmt.Errorf("%s: %s", path, strings.TrimPrefix(err.Error(), "yaml: "))
	}
	var more yaml.Node
	if err := dec.Decode(&more); err == nil {
		return nil, fmt.Errorf("%s:%d: one document per file", path, more.Line)
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	return doc.Content[0], nil
}

// Load reads either layout: path is the root file or the folder holding
// it. Resource files next to the root file (pools/<name>.yaml, ...) are
// read too.
func Load(path string) (*Manifest, error) {
	root := RootFile(path)
	dir := filepath.Dir(root)
	top, err := parseFile(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s does not exist; create it, or run differently config migrate", root)
		}
		return nil, err
	}
	if top == nil {
		return nil, fmt.Errorf("%s is empty; it needs at least version: %d", root, Version)
	}
	if top.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: expected a mapping of resources", root, top.Line)
	}
	m := &Manifest{Sources: map[string]Source{}, PoolKeys: map[string]map[string][]byte{}, Layout: "file"}

	var entries []entry
	versionSeen := false
	for i := 0; i+1 < len(top.Content); i += 2 {
		k, v := top.Content[i], top.Content[i+1]
		at := Source{root, k.Line}
		switch key := k.Value; {
		case key == "version":
			versionSeen = true
			if err := decodeStrict(v, root, &m.Version, nil); err != nil {
				return nil, err
			}
		case key == "installation":
			if err := decodeStrict(v, root, &m.Installation, nil); err != nil {
				return nil, err
			}
		case key == "server":
			m.Sources["server"] = at
			if err := decodeStrict(v, root, &m.Server, nil); err != nil {
				return nil, err
			}
		case key == "defaults":
			m.Sources["defaults"] = at
			if err := decodeStrict(v, root, &m.Defaults, nil); err != nil {
				return nil, err
			}
		case key == "cluster":
			m.Sources["cluster"] = at
			if err := decodeStrict(v, root, &m.Cluster, nil); err != nil {
				return nil, err
			}
		case key == "runtime":
			m.Sources["runtime"] = at
			if err := decodeStrict(v, root, &m.Runtime, nil); err != nil {
				return nil, err
			}
		default:
			if c, ok := collection(key); ok {
				// The key itself, even empty, says the file manages this
				// collection (apply compares organizations only then).
				m.Sources[key] = at
				if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
					continue
				}
				if v.Kind != yaml.MappingNode {
					return nil, fmt.Errorf("%s:%d: %s is a map keyed by name in version %d, not a list (differently config migrate converts a list)", root, v.Line, key, Version)
				}
				for j := 0; j+1 < len(v.Content); j += 2 {
					entries = append(entries, entry{c, v.Content[j].Value, v.Content[j+1], Source{root, v.Content[j].Line}})
				}
				continue
			}
			if s, ok := singleton(key); ok {
				entries = append(entries, entry{s, "", v, at})
				continue
			}
			return nil, fmt.Errorf("%s:%d: unknown key %q (known: %s)", root, k.Line, key, strings.Join(knownKeys(), ", "))
		}
	}
	if !versionSeen || m.Version != Version {
		return nil, fmt.Errorf("%s: set version: %d (a file without it is the older setup file; differently config migrate converts it)", root, Version)
	}

	folder, err := folderEntries(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range folder {
		if e.node != nil {
			m.Layout = "folder"
		}
	}
	entries = append(entries, folder...)

	for _, e := range entries {
		if e.node == nil {
			if _, ok := m.Sources[e.kind.key]; !ok {
				m.Sources[e.kind.key] = e.src
			}
			continue
		}
		id := resourceID(e.kind, e.name)
		if prev, ok := m.Sources[id]; ok {
			return nil, fmt.Errorf("%s: %s is defined twice; it is also at %s", e.src, id, prev)
		}
		m.Sources[id] = e.src
		if err := m.decodeEntry(e); err != nil {
			return nil, err
		}
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	return m, nil
}

func knownKeys() []string {
	keys := slicesClone(rootOnly)
	for _, c := range collections {
		keys = append(keys, c.key)
	}
	for _, s := range singletons {
		keys = append(keys, s.key)
	}
	return keys
}

func slicesClone(s []string) []string { return append([]string(nil), s...) }

// A stack's name is a Helm release, a namespace and a Secret's name.
var stackName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,38}[a-z0-9]$`)

// StackNameProblem says why name cannot be a stack's name, "" when it can.
// Everything that takes a stack's name, the local console included, asks
// here, so no two of them disagree.
func StackNameProblem(name string) string {
	if stackName.MatchString(name) {
		return ""
	}
	return "is not a name Kubernetes takes: lower-case letters, digits and hyphens, starting with a letter and ending with a letter or digit, 2 to 40 characters"
}

// DecodeStack reads one entry of `stacks` the way Load does: a key the
// entry does not have is refused, with its line. file is named in the error.
func DecodeStack(n *yaml.Node, file string) (chart.Stack, error) {
	var st chart.Stack
	err := decodeStrict(n, file, &st, nil)
	return st, err
}

var resourceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// folderEntries reads the resource files next to the root file.
func folderEntries(dir string) ([]entry, error) {
	var out []entry
	for _, c := range collections {
		sub := filepath.Join(dir, c.file)
		items, err := os.ReadDir(sub)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		out = append(out, entry{kind: c, name: "", src: Source{sub, 0}}) // marks the folder
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			name := it.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			path := filepath.Join(sub, name)
			ext := filepath.Ext(name)
			base := strings.TrimSuffix(name, ext)
			if it.IsDir() || (ext != ".yaml" && ext != ".yml") || !resourceName.MatchString(base) {
				return nil, fmt.Errorf("%s: only <name>.yaml files belong in %s/, one %s each", path, c.file, c.singular)
			}
			n, err := parseFile(path)
			if err != nil {
				return nil, err
			}
			if n == nil {
				return nil, fmt.Errorf("%s: empty; delete it or describe the %s", path, c.singular)
			}
			out = append(out, entry{c, base, n, Source{path, n.Line}})
		}
	}
	for _, s := range singletons {
		for _, name := range []string{s.file, strings.TrimSuffix(s.file, ".yaml") + ".yml"} {
			path := filepath.Join(dir, name)
			n, err := parseFile(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if n == nil {
				return nil, fmt.Errorf("%s: empty; delete it or describe the %s", path, s.singular)
			}
			out = append(out, entry{s, "", n, Source{path, n.Line}})
		}
	}
	return out, nil
}

// named prepares a collection entry: the name is the key, never a field.
func named(name string) func(map[string]any) error {
	return func(v map[string]any) error {
		if _, ok := v["name"]; ok {
			return errors.New("name is the key (or the file name); remove the name field")
		}
		v["name"] = name
		return nil
	}
}

func (m *Manifest) decodeEntry(e entry) error {
	file := e.src.File
	switch e.kind.key {
	case "policy":
		return decodeStrict(e.node, file, &m.Policy, nil)
	case "classifications":
		var c = m.Classifications[e.name]
		if err := decodeStrict(e.node, file, &c, named(e.name)); err != nil {
			return err
		}
		setMap(&m.Classifications, e.name, c)
	case "profiles":
		var p = m.Profiles[e.name]
		if err := decodeStrict(e.node, file, &p, named(e.name)); err != nil {
			return err
		}
		setMap(&m.Profiles, e.name, p)
	case "targets":
		var t Target
		if err := decodeStrict(e.node, file, &t, named(e.name)); err != nil {
			return err
		}
		setMap(&m.Targets, e.name, t)
		setMap(&m.targetNodes, e.name, entryNode{file, e.node})
	case "templates":
		var t Template
		if err := decodeStrict(e.node, file, &t, named(e.name)); err != nil {
			return err
		}
		setMap(&m.Templates, e.name, t)
	case "organizations":
		var o Organization
		fix := func(v map[string]any) error {
			if err := named(e.name)(v); err != nil {
				return err
			}
			if ps, ok := v["projects"].(map[string]any); ok {
				for pn, pv := range ps {
					p, ok := pv.(map[string]any)
					if pv == nil {
						p, ok = map[string]any{}, true
						ps[pn] = p
					}
					if !ok {
						return fmt.Errorf("project %s must be a mapping", pn)
					}
					if err := named(pn)(p); err != nil {
						return fmt.Errorf("project %s: %w", pn, err)
					}
				}
			}
			return nil
		}
		if err := decodeStrict(e.node, file, &o, fix); err != nil {
			return err
		}
		setMap(&m.Organizations, e.name, o)
	case "dns":
		var r dnsrecord.Spec
		if err := decodeStrict(e.node, file, &r, nil); err != nil {
			return err
		}
		setMap(&m.DNS, e.name, r)
	case "stacks":
		st, err := DecodeStack(e.node, file)
		if err != nil {
			return err
		}
		setMap(&m.Stacks, e.name, st)
		setMap(&m.stackNodes, e.name, entryNode{file, e.node})
	case "pools":
		var p config.PoolConfig
		var keys map[string][]byte
		fix := func(v map[string]any) error {
			if err := named(e.name)(v); err != nil {
				return err
			}
			if s, ok := v["credentials"].(string); ok {
				ref := config.ParseCredentialRef(s)
				if ref.String() == "" {
					return fmt.Errorf("credentials %q must be env:NAME, file:/path or secret:name", s)
				}
				v["credentials"] = ref
			}
			keys = map[string][]byte{}
			for k, val := range v {
				b, err := json.Marshal(val)
				if err != nil {
					return err
				}
				keys[k] = b
			}
			return nil
		}
		if err := decodeStrict(e.node, file, &p, fix); err != nil {
			return err
		}
		setMap(&m.Pools, e.name, p)
		m.PoolKeys[e.name] = keys
	}
	return nil
}

func setMap[V any](m *map[string]V, k string, v V) {
	if *m == nil {
		*m = map[string]V{}
	}
	(*m)[k] = v
}

var unknownField = regexp.MustCompile(`unknown field "([^"]+)"`)

// decodeStrict decodes a YAML node into out through JSON, so the types'
// json tags apply, refusing unknown fields and reporting file:line. fix,
// when given, adjusts the entry (a mapping) before it is decoded.
func decodeStrict(n *yaml.Node, file string, out any, fix func(map[string]any) error) error {
	var v any
	if err := n.Decode(&v); err != nil {
		return fmt.Errorf("%s:%d: %s", file, n.Line, strings.TrimPrefix(err.Error(), "yaml: "))
	}
	if fix != nil {
		if v == nil {
			v = map[string]any{}
		}
		mv, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%s:%d: expected a mapping", file, n.Line)
		}
		if err := fix(mv); err != nil {
			return fmt.Errorf("%s:%d: %w", file, n.Line, err)
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("%s:%d: %w", file, n.Line, err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		line, msg := n.Line, strings.TrimPrefix(err.Error(), "json: ")
		var te *json.UnmarshalTypeError
		switch {
		case errors.As(err, &te):
			if f := findPath(n, strings.Split(te.Field, ".")); f != nil {
				line = f.Line
			}
			msg = fmt.Sprintf("%s: expected %s, got %s", te.Field, te.Type, te.Value)
		case unknownField.MatchString(err.Error()):
			key := unknownField.FindStringSubmatch(err.Error())[1]
			if f := findKey(n, key); f != nil {
				line = f.Line
			}
		}
		return fmt.Errorf("%s:%d: %s", file, line, msg)
	}
	return nil
}

// findPath follows mapping keys from n.
func findPath(n *yaml.Node, path []string) *yaml.Node {
	cur := n
	for _, p := range path {
		if cur == nil || cur.Kind != yaml.MappingNode {
			return cur
		}
		var next *yaml.Node
		for i := 0; i+1 < len(cur.Content); i += 2 {
			if strings.EqualFold(cur.Content[i].Value, p) {
				next = cur.Content[i+1]
				if len(path) == 1 {
					return cur.Content[i]
				}
				break
			}
		}
		if next == nil {
			return cur
		}
		cur = next
	}
	return cur
}

// findKey finds the first mapping key named key under n.
func findKey(n *yaml.Node, key string) *yaml.Node {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == key {
				return n.Content[i]
			}
		}
	}
	for _, c := range n.Content {
		if f := findKey(c, key); f != nil {
			return f
		}
	}
	return nil
}

func (m *Manifest) validate() error {
	var errs []error
	bad := func(id, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: %s: %s", m.Sources[id], id, fmt.Sprintf(format, args...)))
	}
	for _, name := range sortedKeys(m.Pools) {
		p := m.Pools[name]
		if p.Adapter == "" {
			bad("pool/"+name, "has no adapter")
		}
	}
	for _, name := range sortedKeys(m.Templates) {
		t := m.Templates[name]
		if t.Description == nil && t.Pools == nil && len(t.Images) == 0 {
			bad("template/"+name, "says nothing: give images (pool: image), pools or a description")
		}
	}
	for _, name := range sortedKeys(m.Targets) {
		t := m.Targets[name]
		if t.Cloud == "" || t.Account == "" || t.Location == "" {
			bad("target/"+name, "needs cloud, account and location")
		}
		// Whether the target has a cluster is known here only when the
		// runtime puts one in every target; otherwise differently cloud diff
		// and apply check the rest once they know.
		placement := EitherWay
		if m.Runtime != nil && m.Runtime.OpenSandbox {
			placement = WithCluster
		}
		for _, p := range slices.Concat(NetworkProblems(t.Cloud, t.Network, placement), ExistingProblems(t, placement)) {
			at := m.Sources["target/"+name]
			if n, ok := m.targetNodes[name]; ok {
				if f := findPath(n.node, strings.Split(p.Field, ".")); f != nil {
					at = Source{n.file, f.Line}
				}
			}
			errs = append(errs, fmt.Errorf("%s: target/%s: %s", at, name, p))
		}
	}
	for _, name := range sortedKeys(m.DNS) {
		d := m.DNS[name]
		if err := d.Validate(); err != nil {
			bad("dns/"+name, "%v", err)
		} else if _, ok := m.Stacks[d.Stack]; d.Stack != "" && !ok {
			bad("dns/"+name, "stack %s is not a stack of the setup file. If it was taken down, the records cloud dns apply wrote for this entry still point at its old address, which may be given to someone else: Differently never deletes a record, so remove them with the provider's own tools, and this entry from the file", d.Stack)
		}
	}
	for _, name := range sortedKeys(m.Stacks) {
		s := m.Stacks[name]
		// The name is the Helm release, the namespace and the Secret.
		if problem := StackNameProblem(name); problem != "" {
			bad("stack/"+name, "%s", problem)
		}
		switch _, ok := m.Targets[s.Target]; {
		case s.Release == "":
			bad("stack/"+name, "needs release: the chart, as an oci:// address or a folder beside this file")
		case s.Target == "" && s.Context != "":
			// A cluster Differently did not create, named by its kubectl context.
		case s.Target == "":
			bad("stack/"+name, "needs target: which of the targets runs it (%s)", strings.Join(sortedKeys(m.Targets), ", "))
		case !ok:
			bad("stack/"+name, "target %s is not one of the targets (%s)", s.Target, strings.Join(sortedKeys(m.Targets), ", "))
		}
		for _, p := range StackUpdateProblems(s) {
			bad("stack/"+name, "%s", p)
		}
		for _, p := range StackCIProblems(s) {
			bad("stack/"+name, "%s", p)
		}
		if p := m.runsOnProblem(s); p != "" {
			// The line of runsOn itself.
			at := m.Sources["stack/"+name]
			if n, ok := m.stackNodes[name]; ok {
				if f := findPath(n.node, []string{"runsOn"}); f != nil {
					at = Source{n.file, f.Line}
				}
			}
			errs = append(errs, fmt.Errorf("%s: stack/%s: %s", at, name, p))
		}
	}
	if p := m.Policy; p != nil {
		if p.Scope != "" && p.Scope != "global" {
			bad("policy", "is the global placement policy; scope %q belongs under an organization", p.Scope)
		}
		if !p.UpdatedAt.IsZero() || p.UpdatedBy != "" {
			bad("policy", "updatedAt and updatedBy are the server's to write")
		}
	}
	return errors.Join(errs...)
}

// runsOnProblem says what is wrong with a stack's runsOn, known from the
// file alone: a platform that does not exist, or a container service of
// another cloud than its target's. A platform that is not built yet is a
// stack differently diff blocks, not a file that does not load.
func (m *Manifest) runsOnProblem(s chart.Stack) string {
	if s.RunsOn == "" {
		return ""
	}
	if _, err := platform.Parse(string(s.RunsOn)); err != nil {
		return "runsOn: " + err.Error()
	}
	return platform.Problem(PlatformStack(m, s))
}

// PlatformStack is what the platform rules read of one stack.
func PlatformStack(m *Manifest, s chart.Stack) platform.Stack {
	return platform.Stack{Target: s.Target, Cloud: m.Targets[s.Target].Cloud, Context: s.Context, RunsOn: s.RunsOn}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
