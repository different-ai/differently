package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/store/lockfile"
)

// The stacks in the setup file, as the local console reads and changes them.
// A stack is one entry under `stacks` in differently.yaml, or its own file
// stacks/<name>.yaml in a setup folder. The console reads the entry's own
// keys and changes one key at a time in place, so comments and everything it
// does not know stay as written and the result can be committed.
//
// This reads the YAML directly: the Stacks page must open a setup file whose
// other sections have a problem, and say so, not refuse it. Each entry is
// then read by the loader's own code (manifest.DecodeStack) and named by its
// rule (manifest.StackNameProblem), so an entry the page accepts is one
// `differently diff` accepts.

// consoleStackEntry is one stack as written.
type consoleStackEntry struct {
	Name string
	// File holds the entry; Digest is of that file's bytes, and a change
	// names it so an edit made elsewhere in the meantime is never lost.
	File    string
	Line    int
	Digest  string
	Release string
	Version string
	Target  string
	Profile string
	Parts   []string
	Inputs  map[string]string
	Needs   map[string]consoleStackNeed
	// Secrets maps a Secret key to what the file says, which should be a
	// credential reference. It is never sent to the page as written.
	Secrets map[string]string
	// Stack is the entry as the setup file's loader reads it: what the
	// planner is given.
	Stack chart.Stack
	// Problem says why the entry could not be read.
	Problem string
	// On is the platform its needs are planned for: where the rules run
	// it, once this build can deploy it there. "" plans them for a
	// cluster, as when where it runs is not known (on).
	On platform.Name
}

// on is the platform the planner is given for the entry.
func (e consoleStackEntry) on() platform.Name {
	if e.On == "" {
		return platform.Cluster
	}
	return e.On
}

// consoleStackNeed is what the file says about one need: nothing (the
// recipe's defaults), named overrides, another provider, or an instance that
// already exists.
type consoleStackNeed struct {
	Existing  string
	Provider  string
	Overrides map[string]any
}

type consoleStackTarget struct {
	Name     string `json:"name"`
	Cloud    string `json:"cloud"`
	Account  string `json:"account"`
	Location string `json:"location"`
}

// consoleStackFile is what the Stacks page needs of a setup file.
type consoleStackFile struct {
	Root         string
	Installation string
	Stacks       []consoleStackEntry
	Targets      map[string]consoleStackTarget
}

func (f *consoleStackFile) stack(name string) (consoleStackEntry, bool) {
	for _, e := range f.Stacks {
		if e.Name == name {
			return e, true
		}
	}
	return consoleStackEntry{}, false
}

// A process-local guard also serializes edits on platforms without flock.
var stackDocCommitMu sync.Mutex

var errStackFileChanged = errors.New("the setup file changed or another save is in progress in its folder. Read it again, then retry")

func fileDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// stackDoc is one parsed file.
type stackDoc struct {
	file string
	raw  []byte
	doc  yaml.Node
}

func readStackDoc(file string) (*stackDoc, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	d := &stackDoc{file: file, raw: b}
	if err := yaml.Unmarshal(b, &d.doc); err != nil {
		return nil, fmt.Errorf("%s: %s", file, strings.TrimPrefix(err.Error(), "yaml: "))
	}
	return d, nil
}

// top is the file's mapping, or nil.
func (d *stackDoc) top() *yaml.Node {
	if len(d.doc.Content) == 0 || d.doc.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	return d.doc.Content[0]
}

func yamlChild(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// yamlSet writes v at path under the mapping n, making the mappings on the
// way. An existing value keeps its comments.
func yamlSet(n *yaml.Node, path []string, v any) error {
	for i, key := range path {
		if n.Kind != yaml.MappingNode {
			return fmt.Errorf("line %d: expected a mapping at %s", n.Line, strings.Join(path[:i], "."))
		}
		child := yamlChild(n, key)
		last := i == len(path)-1
		if child == nil {
			child = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, child)
		}
		if last {
			var val yaml.Node
			if err := val.Encode(v); err != nil {
				return err
			}
			val.HeadComment, val.LineComment, val.FootComment = child.HeadComment, child.LineComment, child.FootComment
			*child = val
			return nil
		}
		if child.Kind == yaml.ScalarNode && (child.Tag == "!!null" || child.Value == "") {
			*child = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		}
		n = child
	}
	return nil
}

// yamlDelete removes path and every mapping it leaves empty.
func yamlDelete(n *yaml.Node, path []string) {
	if n == nil || n.Kind != yaml.MappingNode || len(path) == 0 {
		return
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value != path[0] {
			continue
		}
		child := n.Content[i+1]
		if len(path) > 1 {
			yamlDelete(child, path[1:])
			if child.Kind != yaml.MappingNode || len(child.Content) > 0 {
				return
			}
		}
		n.Content = append(n.Content[:i], n.Content[i+2:]...)
		return
	}
}

// stackFilePath is a stack's own file in a setup folder.
func stackFilePath(root, name string) string {
	return filepath.Join(filepath.Dir(root), "stacks", name+".yaml")
}

// readConsoleStacks reads the stacks and targets of the setup file at root.
func readConsoleStacks(root string) (*consoleStackFile, error) {
	d, err := readStackDoc(root)
	if err != nil {
		return nil, err
	}
	f := &consoleStackFile{Root: root, Targets: map[string]consoleStackTarget{}}
	top := d.top()
	if top == nil {
		return nil, fmt.Errorf("%s: expected a mapping of resources", root)
	}
	if n := yamlChild(top, "installation"); n != nil {
		f.Installation = n.Value
	}
	type found struct {
		name string
		node *yaml.Node
		doc  *stackDoc
	}
	collect := func(key string) ([]found, error) {
		var out []found
		if n := yamlChild(top, key); n != nil && n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				out = append(out, found{n.Content[i].Value, n.Content[i+1], d})
			}
		}
		dir := filepath.Join(filepath.Dir(root), key)
		items, err := os.ReadDir(dir)
		if err != nil {
			return out, nil // no folder of them
		}
		for _, it := range items {
			ext := filepath.Ext(it.Name())
			if it.IsDir() || strings.HasPrefix(it.Name(), ".") || (ext != ".yaml" && ext != ".yml") {
				continue
			}
			fd, err := readStackDoc(filepath.Join(dir, it.Name()))
			if err != nil {
				return nil, err
			}
			if fd.top() != nil {
				out = append(out, found{strings.TrimSuffix(it.Name(), ext), fd.top(), fd})
			}
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].name < out[j].name })
		return out, nil
	}
	targets, err := collect("targets")
	if err != nil {
		return nil, err
	}
	for _, t := range targets {
		var v consoleStackTarget
		_ = t.node.Decode(&v)
		v.Name = t.name
		f.Targets[t.name] = v
	}
	stacks, err := collect("stacks")
	if err != nil {
		return nil, err
	}
	for _, s := range stacks {
		f.Stacks = append(f.Stacks, decodeStackEntry(s.name, s.node, s.doc))
	}
	return f, nil
}

func decodeStackEntry(name string, n *yaml.Node, d *stackDoc) consoleStackEntry {
	e := consoleStackEntry{Name: name, File: d.file, Line: n.Line, Digest: fileDigest(d.raw),
		Inputs: map[string]string{}, Needs: map[string]consoleStackNeed{}, Secrets: map[string]string{}}
	var raw struct {
		Release string                    `yaml:"release"`
		Version string                    `yaml:"version"`
		Target  string                    `yaml:"target"`
		Profile string                    `yaml:"profile"`
		Parts   []string                  `yaml:"parts"`
		Inputs  map[string]any            `yaml:"inputs"`
		Needs   map[string]map[string]any `yaml:"needs"`
		Secrets map[string]any            `yaml:"secrets"`
	}
	if err := n.Decode(&raw); err != nil {
		e.Problem = fmt.Sprintf("%s:%d: %s", d.file, n.Line, strings.TrimPrefix(err.Error(), "yaml: "))
		return e
	}
	// The loader's reading decides whether the entry is one: a key it does
	// not know, or a name it does not take, is a problem here as it is in
	// `differently diff`.
	st, err := manifest.DecodeStack(n, d.file)
	if err != nil {
		e.Problem = err.Error()
		return e
	}
	if problem := manifest.StackNameProblem(name); problem != "" {
		e.Problem = fmt.Sprintf("%s:%d: stack/%s %s", d.file, n.Line, name, problem)
		return e
	}
	e.Stack = st
	e.Release, e.Version, e.Target, e.Profile, e.Parts = raw.Release, raw.Version, raw.Target, raw.Profile, raw.Parts
	for k, v := range raw.Inputs {
		e.Inputs[k] = fmt.Sprint(v)
	}
	for k, v := range raw.Secrets {
		e.Secrets[k] = fmt.Sprint(v)
	}
	for role, m := range raw.Needs {
		need := consoleStackNeed{Overrides: map[string]any{}}
		for k, v := range m {
			switch k {
			case "existing":
				need.Existing = fmt.Sprint(v)
			case "provider":
				need.Provider = fmt.Sprint(v)
			default:
				need.Overrides[k] = v
			}
		}
		e.Needs[role] = need
	}
	return e
}

// editConsoleStack changes one stack's entry in the file that holds it. The
// file is written only when its bytes are still the ones digest names, and
// through a temporary file, so a reader never sees half of it.
func editConsoleStack(root, name, digest string, change func(entry *yaml.Node) error) (string, error) {
	if problem := manifest.StackNameProblem(name); problem != "" {
		return "", fmt.Errorf("%q %s", name, problem)
	}
	var d *stackDoc
	var entry *yaml.Node
	if rd, err := readStackDoc(root); err != nil {
		return "", err
	} else if n := yamlChild(yamlChild(rd.top(), "stacks"), name); n != nil {
		d, entry = rd, n
	} else if fd, err := readStackDoc(stackFilePath(root, name)); err == nil && fd.top() != nil {
		d, entry = fd, fd.top()
	}
	if entry == nil {
		return "", fmt.Errorf("no stack %q in %s", name, root)
	}
	if entry.Kind != yaml.MappingNode {
		return "", fmt.Errorf("%s:%d: stack %q is not a mapping", d.file, entry.Line, name)
	}
	if fileDigest(d.raw) != digest {
		return "", errStackFileChanged
	}
	if err := change(entry); err != nil {
		return "", err
	}
	return writeStackDoc(d, digest)
}

// addConsoleStack writes a new entry under `stacks` in the root file.
func addConsoleStack(root, name, digest string, entry map[string]any) (string, error) {
	d, err := readStackDoc(root)
	if err != nil {
		return "", err
	}
	top := d.top()
	if top == nil {
		return "", fmt.Errorf("%s: expected a mapping of resources", root)
	}
	if fileDigest(d.raw) != digest {
		return "", errStackFileChanged
	}
	if yamlChild(yamlChild(top, "stacks"), name) != nil {
		return "", fmt.Errorf("%s already has a stack %q", root, name)
	}
	if _, err := os.Stat(stackFilePath(root, name)); err == nil {
		return "", fmt.Errorf("%s already holds a stack %q", stackFilePath(root, name), name)
	}
	if err := yamlSet(top, []string{"stacks", name}, entry); err != nil {
		return "", err
	}
	return writeStackDoc(d, digest)
}

// writeStackDoc writes a changed document over its file, only while the
// file's bytes are still the ones digest names.
func writeStackDoc(d *stackDoc, digest string) (string, error) {
	var buf strings.Builder
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&d.doc); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(d.file); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(d.file), ".differently-*.yaml")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(buf.String()); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return "", err
	}
	// The file changes inodes when replaced. Lock its directory so two
	// consoles cannot both accept edits against the same version.
	stackDocCommitMu.Lock()
	defer stackDocCommitMu.Unlock()
	lock, err := lockfile.AcquireDir(filepath.Dir(d.file))
	if errors.Is(err, lockfile.ErrLocked) {
		return "", errStackFileChanged
	}
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if now, err := os.ReadFile(d.file); err != nil || fileDigest(now) != digest {
		return "", errStackFileChanged
	}
	return d.file, os.Rename(tmp.Name(), d.file)
}
