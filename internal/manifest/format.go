package manifest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/different-ai/differently/pkg/api"
)

var (
	rootType   = reflect.TypeOf(Manifest{})
	policyType = reflect.TypeOf(api.PlacementPolicy{})
)

// typeOf is the Go type a top-level key decodes into.
func typeOf(key string) reflect.Type {
	order, types := fieldOrder(rootType)
	if _, ok := order[key]; ok {
		return types[key]
	}
	return nil
}

// elemType is the type of one resource file of kind k.
func elemType(k kind) reflect.Type {
	t := typeOf(k.key)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Map {
		return t.Elem()
	}
	return t
}

// fieldOrder lists a struct's JSON field names in declaration order,
// flattening embedded structs.
func fieldOrder(t reflect.Type) (map[string]int, map[string]reflect.Type) {
	order, types := map[string]int{}, map[string]reflect.Type{}
	var walk func(reflect.Type)
	walk = func(t reflect.Type) {
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			tag := f.Tag.Get("json")
			name, _, _ := strings.Cut(tag, ",")
			if name == "-" {
				continue
			}
			if f.Anonymous && name == "" {
				ft := f.Type
				for ft.Kind() == reflect.Pointer {
					ft = ft.Elem()
				}
				if ft.Kind() == reflect.Struct {
					walk(ft)
					continue
				}
			}
			if !f.IsExported() {
				continue
			}
			if name == "" {
				name = f.Name
			}
			if _, ok := order[name]; !ok {
				order[name] = len(order)
				types[name] = f.Type
			}
		}
	}
	walk(t)
	return order, types
}

// lookup matches a key to a field the way encoding/json does: exact, then
// without regard to case.
func lookup(order map[string]int, key string) (string, bool) {
	if _, ok := order[key]; ok {
		return key, true
	}
	for k := range order {
		if strings.EqualFold(k, key) {
			return k, true
		}
	}
	return "", false
}

// reorder puts a node's mapping keys in canonical order for type t: a
// struct's fields in declaration order, a map's keys sorted. Comments move
// with their keys.
func reorder(n *yaml.Node, t reflect.Type) {
	if n == nil || t == nil {
		return
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if n.Kind == yaml.DocumentNode {
		for _, c := range n.Content {
			reorder(c, t)
		}
		return
	}
	switch t.Kind() {
	case reflect.Struct:
		if n.Kind != yaml.MappingNode {
			return
		}
		order, types := fieldOrder(t)
		rank := func(key string) int {
			if k, ok := lookup(order, key); ok {
				return order[k]
			}
			return len(order)
		}
		sortPairs(n, func(a, b string) bool { return rank(a) < rank(b) })
		for i := 0; i+1 < len(n.Content); i += 2 {
			if k, ok := lookup(order, n.Content[i].Value); ok {
				reorder(n.Content[i+1], types[k])
			}
		}
	case reflect.Map:
		if n.Kind != yaml.MappingNode {
			return
		}
		sortPairs(n, func(a, b string) bool { return a < b })
		for i := 0; i+1 < len(n.Content); i += 2 {
			reorder(n.Content[i+1], t.Elem())
		}
	case reflect.Slice:
		if n.Kind != yaml.SequenceNode {
			return
		}
		for _, c := range n.Content {
			reorder(c, t.Elem())
		}
	}
}

func sortPairs(n *yaml.Node, less func(a, b string) bool) {
	type pair struct{ k, v *yaml.Node }
	pairs := make([]pair, 0, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		pairs = append(pairs, pair{n.Content[i], n.Content[i+1]})
	}
	sort.SliceStable(pairs, func(i, j int) bool { return less(pairs[i].k.Value, pairs[j].k.Value) })
	n.Content = n.Content[:0]
	for _, p := range pairs {
		n.Content = append(n.Content, p.k, p.v)
	}
}

func encode(n *yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(n); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// parseDoc reads a file as a document node, keeping its comments.
func parseDoc(path string) (*yaml.Node, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if doc.Kind == 0 {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	return &doc, nil
}

// canonical returns the canonical text of one file of type t.
func canonical(path string, t reflect.Type) (have, want []byte, err error) {
	have, err = os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	doc, err := parseDoc(path)
	if err != nil {
		return nil, nil, err
	}
	reorder(doc, t)
	want, err = encode(doc)
	return have, want, err
}

// files lists every file of a loaded project with its type, root first.
func files(path string, m *Manifest) []fileType {
	root := RootFile(path)
	out := []fileType{{root, rootType}}
	seen := map[string]bool{root: true}
	ids := make([]string, 0, len(m.Sources))
	for id := range m.Sources {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		src := m.Sources[id]
		if _, ok := collection(id); ok || seen[src.File] {
			continue
		}
		seen[src.File] = true
		kindKey, _, _ := strings.Cut(id, "/")
		t := policyType
		for _, c := range collections {
			if c.singular == kindKey {
				t = elemType(c)
			}
		}
		out = append(out, fileType{src.File, t})
	}
	return out
}

type fileType struct {
	path string
	t    reflect.Type
}

// Format rewrites every file of the project at path in canonical form
// (fixed key order, maps sorted by name, two-space indent) and returns the
// files that were not canonical. With check, nothing is written.
func Format(path string, check bool) ([]string, error) {
	m, err := Load(path)
	if err != nil {
		return nil, err
	}
	var changed []string
	for _, f := range files(path, m) {
		have, want, err := canonical(f.path, f.t)
		if err != nil {
			return changed, err
		}
		if bytes.Equal(have, want) {
			continue
		}
		changed = append(changed, f.path)
		if !check {
			if err := writeFile(f.path, want); err != nil {
				return changed, err
			}
		}
	}
	return changed, nil
}

func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// Split moves every collection entry and singleton out of the root file
// into its own file (pools/<name>.yaml, policy.yaml, ...) and returns the
// files written. Comments travel with their resources.
func Split(path string) ([]string, error) {
	if _, err := Load(path); err != nil {
		return nil, err
	}
	root := RootFile(path)
	dir := filepath.Dir(root)
	doc, err := parseDoc(root)
	if err != nil {
		return nil, err
	}
	top := doc.Content[0]
	writes := map[string][]byte{}
	var order []string
	kept := top.Content[:0:0]
	for i := 0; i+1 < len(top.Content); i += 2 {
		k, v := top.Content[i], top.Content[i+1]
		if c, ok := collection(k.Value); ok && v.Kind == yaml.MappingNode {
			for j := 0; j+1 < len(v.Content); j += 2 {
				name := v.Content[j].Value
				file := filepath.Join(dir, c.file, name+".yaml")
				d := &yaml.Node{Kind: yaml.DocumentNode, HeadComment: joinComments(v.Content[j].HeadComment, v.Content[j].LineComment), Content: []*yaml.Node{v.Content[j+1]}}
				reorder(d, elemType(c))
				b, err := encode(d)
				if err != nil {
					return nil, err
				}
				writes[file] = b
				order = append(order, file)
			}
			continue
		}
		if s, ok := singleton(k.Value); ok {
			file := filepath.Join(dir, s.file)
			d := &yaml.Node{Kind: yaml.DocumentNode, HeadComment: joinComments(k.HeadComment, k.LineComment), Content: []*yaml.Node{v}}
			reorder(d, elemType(s))
			b, err := encode(d)
			if err != nil {
				return nil, err
			}
			writes[file] = b
			order = append(order, file)
			continue
		}
		kept = append(kept, k, v)
	}
	if len(order) == 0 {
		return nil, nil
	}
	for _, f := range order {
		if _, err := os.Stat(f); err == nil {
			return nil, fmt.Errorf("%s already exists; nothing was written", f)
		}
	}
	top.Content = kept
	reorder(doc, rootType)
	rootText, err := encode(doc)
	if err != nil {
		return nil, err
	}
	for _, f := range order {
		if err := writeFile(f, writes[f]); err != nil {
			return nil, err
		}
	}
	if err := writeFile(root, rootText); err != nil {
		return nil, err
	}
	return order, nil
}

func joinComments(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "\n" + b
}

// Join moves every resource file back into the root file, removes the
// resource files (and their folders when empty) and returns the files it
// removed.
func Join(path string) ([]string, error) {
	if _, err := Load(path); err != nil {
		return nil, err
	}
	root := RootFile(path)
	dir := filepath.Dir(root)
	doc, err := parseDoc(root)
	if err != nil {
		return nil, err
	}
	top := doc.Content[0]
	entries, err := folderEntries(dir)
	if err != nil {
		return nil, err
	}
	keyNode := func(key string) *yaml.Node {
		for i := 0; i+1 < len(top.Content); i += 2 {
			if top.Content[i].Value == key {
				v := top.Content[i+1]
				if v.Kind != yaml.MappingNode {
					*v = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
				}
				return v
			}
		}
		v := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		top.Content = append(top.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, v)
		return v
	}
	var removed []string
	for _, e := range entries {
		if e.node == nil {
			continue
		}
		head := ""
		if d, err := parseDoc(e.src.File); err == nil {
			head = d.HeadComment
		}
		if e.name == "" {
			top.Content = append(top.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: e.kind.key, HeadComment: head}, e.node)
		} else {
			m := keyNode(e.kind.key)
			m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: e.name, HeadComment: head}, e.node)
		}
		removed = append(removed, e.src.File)
	}
	reorder(doc, rootType)
	b, err := encode(doc)
	if err != nil {
		return nil, err
	}
	if err := writeFile(root, b); err != nil {
		return nil, err
	}
	for _, f := range removed {
		if err := os.Remove(f); err != nil {
			return removed, err
		}
	}
	for _, c := range collections {
		_ = os.Remove(filepath.Join(dir, c.file)) // only when empty
	}
	return removed, nil
}

// Marshal writes a model as canonical YAML in the single-file layout.
func Marshal(m *Manifest) ([]byte, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	n, err := jsonToNode(b)
	if err != nil {
		return nil, err
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i].Value, n.Content[i+1]
		if _, ok := collection(k); !ok || v.Kind != yaml.MappingNode {
			continue
		}
		for j := 1; j < len(v.Content); j += 2 {
			e := v.Content[j]
			dropKey(e, "name")
			if k == "pools" {
				credentialString(e)
			}
			if k == "organizations" {
				if ps := mapGet(e, "projects"); ps != nil {
					for p := 1; p < len(ps.Content); p += 2 {
						dropKey(ps.Content[p], "name")
					}
				}
			}
		}
	}
	doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{n}}
	reorder(doc, rootType)
	return encode(doc)
}

func mapGet(n *yaml.Node, key string) *yaml.Node {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func dropKey(n *yaml.Node, key string) {
	if n.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			n.Content = append(n.Content[:i], n.Content[i+2:]...)
			return
		}
	}
}

// credentialString writes a pool's credentials as env:/file:/secret:.
func credentialString(pool *yaml.Node) {
	c := mapGet(pool, "credentials")
	if c == nil || c.Kind != yaml.MappingNode || len(c.Content) != 2 {
		return
	}
	prefix := map[string]string{"env": "env:", "file": "file:", "secret": "secret:"}[c.Content[0].Value]
	if prefix == "" {
		return
	}
	*c = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: prefix + c.Content[1].Value}
}

// jsonToNode turns JSON into a YAML node, keeping key order.
func jsonToNode(b []byte) (*yaml.Node, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return readJSON(dec)
}

func readJSON(dec *json.Decoder) (*yaml.Node, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if t == '[' {
			n = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		}
		for dec.More() {
			if n.Kind == yaml.MappingNode {
				k, err := dec.Token()
				if err != nil {
					return nil, err
				}
				n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k.(string)})
			}
			v, err := readJSON(dec)
			if err != nil {
				return nil, err
			}
			n.Content = append(n.Content, v)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return n, nil
	case string:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: t}, nil
	case json.Number:
		tag := "!!int"
		if strings.ContainsAny(t.String(), ".eE") {
			tag = "!!float"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: t.String()}, nil
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: fmt.Sprint(t)}, nil
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
}
