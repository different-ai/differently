package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/different-ai/differently/internal/needs"
)

// differently apply --from DIR applies a stack's render, possibly edited.
// It runs the same apply as differently apply, in the same order and with
// the same checks. Before anything changes it renders the stack again and
// requires every file to be what the folder's render.json says was
// rendered: the folder describes the stack as it is now, not as it was.
// Then, wherever apply hands OpenTofu a configuration or Helm its values,
// the edits are carried onto the files apply renders: the edits a person
// made (the folder's file against the render), applied to the files of
// that step. Apply renders some configurations more than once with values
// only an earlier step knows (a secret's version, the revisions serving);
// an edit that touches what changed between them stops apply at that
// step, and nothing of that step changes.

// renderEdits are the edits of one rendered folder.
type renderEdits struct {
	dir string
	// rendered are the files as rendered now, which the folder's were
	// checked against; edited are the folder's files that differ from
	// them, and the files a person added, by path.
	rendered map[string][]byte
	edited   map[string][]byte
	mu       sync.Mutex
	used     map[string]bool
}

// stackEdits are the edits apply --from carries, nil otherwise.
var stackEdits *renderEdits

// editsHook is what a needs engine is given as its Edit.
func editsHook(key string, files map[string][]byte) (map[string][]byte, error) {
	return applyStackEdits(key, files)
}

// applyStackEdits gives the files of the configuration whose state is at
// key with the edits apply --from carries.
func applyStackEdits(key string, files map[string][]byte) (map[string][]byte, error) {
	if stackEdits == nil {
		return files, nil
	}
	return stackEdits.apply(renderPath(key), files)
}

// editedHelmValues is the values file apply gives Helm, with the edits.
func editedHelmValues(values []byte) ([]byte, error) {
	if stackEdits == nil {
		return values, nil
	}
	out, err := stackEdits.apply(helmDir, map[string][]byte{helmValuesFile: values})
	if err != nil {
		return nil, err
	}
	return out[helmValuesFile], nil
}

// apply carries the edits of the folder dir of the render onto files.
func (e *renderEdits) apply(dir string, files map[string][]byte) (map[string][]byte, error) {
	out := make(map[string][]byte, len(files))
	for name, b := range files {
		out[name] = b
	}
	for _, p := range sortedKeysOf(e.edited) {
		if path.Dir(p) != dir {
			continue
		}
		name := path.Base(p)
		rendered, ok := e.rendered[p]
		if !ok {
			out[name] = e.edited[p] // a file the person added
		} else {
			now, there := files[name]
			if !there {
				return nil, fmt.Errorf("%s: apply wrote no %s in this step, so the edit to it cannot be carried: nothing of this step was changed", p, name)
			}
			merged, err := mergeEdit(rendered, e.edited[p], now)
			if err != nil {
				return nil, fmt.Errorf("%s: %w. Apply stopped before this step changed anything: render again, carry the edit over, and apply --from again", p, err)
			}
			out[name] = merged
		}
		e.mu.Lock()
		e.used[p] = true
		e.mu.Unlock()
	}
	return out, nil
}

// unused are the edited files no step of apply took.
func (e *renderEdits) unused() []string {
	var out []string
	for p := range e.edited {
		if !e.used[p] {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// renderedRE are the files a person may edit: a configuration's own files
// and the values Differently gives Helm. backend.hcl, which says where the
// state is kept, steps.yaml and Helm's manifests are not edited: they say
// what apply does and where, and Helm renders its manifests itself.
var (
	editableRE = regexp.MustCompile(`^(terraform/(shared/)?[a-z0-9-]+/[^/]+|helm/values\.yaml)$`)
	addedRE    = regexp.MustCompile(`^terraform/(shared/)?[a-z0-9-]+/[A-Za-z0-9_-]+\.tf$`)
)

// standInMarkers are in what render writes in place of what an earlier
// step makes; an edit next to one cannot be carried onto the real value.
var standInMarkers = []string{".differently.invalid", "differently-region", standInGroup, standInClients, standInBalancerGroup, "differently-stand-in", "(made at apply)"}

// loadRenderEdits reads a rendered folder and checks it against the stack
// rendered now: the same stack, platform, chart and images, every file as
// render.json says it was rendered, and edits only where apply can carry
// them.
func loadRenderEdits(dir string, now *stackRendering) (*renderEdits, error) {
	b, err := os.ReadFile(filepath.Join(dir, renderManifestFile))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s holds no %s: give a folder differently render wrote", dir, renderManifestFile)
		}
		return nil, err
	}
	var was renderManifest
	if err := json.Unmarshal(b, &was); err != nil {
		return nil, fmt.Errorf("%s/%s: %w", dir, renderManifestFile, err)
	}
	is := now.manifest()
	again := "Render it again (differently render " + is.Stack + " --out " + dir + "), carry your edits over, and apply that"
	switch {
	case was.Stack != is.Stack:
		return nil, fmt.Errorf("%s is a render of stack %s, not %s", dir, was.Stack, is.Stack)
	case was.RunsOn != is.RunsOn:
		return nil, fmt.Errorf("%s was rendered for %s, and stack %s now runs on %s (%s). %s", dir, was.RunsOn, is.Stack, is.RunsOn, is.Why, again)
	case was.Chart != is.Chart:
		return nil, fmt.Errorf("%s was rendered from chart %s %s, and the stack now deploys %s %s. %s", dir, was.Chart.Name, was.Chart.Version, is.Chart.Name, is.Chart.Version, again)
	}
	var images []string
	for _, ref := range sortedUnion(was.Images, is.Images) {
		if was.Images[ref] != is.Images[ref] {
			images = append(images, fmt.Sprintf("%s (%s, now %s)", ref, noImage(was.Images[ref]), noImage(is.Images[ref])))
		}
	}
	if len(images) > 0 {
		return nil, fmt.Errorf("%s was rendered with other image digests: %s. %s", dir, strings.Join(images, "; "), again)
	}
	var changed []string
	for _, p := range sortedUnion(was.Files, is.Files) {
		if was.Files[p] != is.Files[p] {
			changed = append(changed, p)
		}
	}
	if len(changed) > 0 {
		return nil, fmt.Errorf("the stack renders differently now than when %s was rendered, in %s: what is applied would not be what the folder shows. %s", dir, strings.Join(changed, ", "), again)
	}

	rendered := now.all()
	e := &renderEdits{dir: dir, rendered: rendered, edited: map[string][]byte{}, used: map[string]bool{}}
	configs := map[string]bool{}
	for p := range was.Files {
		configs[path.Dir(p)] = true
	}
	var problems []string
	err = filepath.WalkDir(dir, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, full)
		p := filepath.ToSlash(rel)
		if strings.HasPrefix(d.Name(), ".") && p != "." {
			if d.IsDir() {
				return filepath.SkipDir // .terraform, .git
			}
			return nil
		}
		if d.IsDir() || p == renderManifestFile {
			return nil
		}
		top := strings.SplitN(p, "/", 2)[0]
		if top != "terraform" && top != helmDir && p != renderStepsFile {
			return nil // the team's own notes beside the render
		}
		have, err := os.ReadFile(full)
		if err != nil {
			return err
		}
		sum, ok := was.Files[p]
		switch {
		case ok && fileHash(have) == sum:
		case ok && !editableRE.MatchString(p), ok && path.Base(p) == "backend.hcl":
			problems = append(problems, p+" was edited, and it is not an input: "+notEditable(p))
		case ok:
			e.edited[p] = have
		case addedRE.MatchString(p) && configs[path.Dir(p)]:
			e.edited[p] = have
		default:
			problems = append(problems, p+" is not a file of the render; a configuration takes added .tf files only")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for p := range was.Files {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(p))); errors.Is(err, fs.ErrNotExist) {
			problems = append(problems, p+" was removed; keep every rendered file, and empty what you do not want")
		}
	}
	// An edit next to a stand-in cannot be carried onto the value apply
	// puts there.
	for _, p := range sortedKeysOf(e.edited) {
		r, ok := rendered[p]
		if !ok || !slices.Contains(was.StandIns, path.Dir(p)) {
			continue
		}
		for _, h := range lineHunks(splitLines(r), splitLines(e.edited[p])) {
			if old := strings.Join(h.context(splitLines(r)), ""); containsAny(old, standInMarkers) {
				problems = append(problems, fmt.Sprintf("%s: the edit at line %d is next to a stand-in for what an earlier step makes, which apply replaces with the real value; edit it after the first apply, rendering again then", p, h.from+1))
				break
			}
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		return nil, fmt.Errorf("%s cannot be applied, and nothing was changed:\n%s", dir, "- "+strings.Join(problems, "\n- "))
	}
	return e, nil
}

func notEditable(p string) string {
	switch {
	case p == renderStepsFile:
		return "steps.yaml says what apply does; edit a configuration or the values instead"
	case strings.HasPrefix(p, helmDir+"/"):
		return "Helm renders its manifests from the chart and helm/values.yaml; edit the values instead"
	case path.Base(p) == "backend.hcl":
		return "it says where the state is kept, which stays where Differently keeps it"
	}
	return "render writes it from the stack"
}

func noImage(s string) string {
	if s == "" {
		return "no image"
	}
	return s
}

func containsAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// --- Carrying an edit onto another rendering of the same file.

// mergeEdit carries the edit from rendered to edited onto now, another
// rendering of the same file: each changed run of lines, found in now by
// the lines it replaced and up to three lines on each side, exactly once.
// An edit whose lines changed in now, or that now holds more than once,
// is refused.
func mergeEdit(rendered, edited, now []byte) ([]byte, error) {
	if bytes.Equal(now, rendered) {
		return edited, nil
	}
	if bytes.Equal(edited, rendered) {
		return now, nil
	}
	a, b, v := splitLines(rendered), splitLines(edited), splitLines(now)
	type placed struct {
		at, end int
		with    []string
	}
	var places []placed
	for _, h := range lineHunks(a, b) {
		old := h.context(a)
		at := -1
		for i := 0; i+len(old) <= len(v); i++ {
			if slices.Equal(v[i:i+len(old)], old) {
				if at >= 0 {
					return nil, fmt.Errorf("the edit at line %d matches more than one place in what apply renders in this step", h.from+1)
				}
				at = i
			}
		}
		if at < 0 {
			return nil, fmt.Errorf("the lines around the edit at line %d are different in what apply renders in this step (a value only that step knows)", h.from+1)
		}
		before := h.from - h.ctxFrom
		with := append(append(slices.Clone(old[:before]), b[h.toFrom:h.toEnd]...), old[before+(h.end-h.from):]...)
		places = append(places, placed{at: at, end: at + len(old), with: with})
	}
	sort.Slice(places, func(i, j int) bool { return places[i].at < places[j].at })
	var out []string
	last := 0
	for _, p := range places {
		if p.at < last {
			return nil, errors.New("two edits overlap in what apply renders in this step")
		}
		out = append(out, v[last:p.at]...)
		out = append(out, p.with...)
		last = p.end
	}
	out = append(out, v[last:]...)
	return []byte(strings.Join(out, "")), nil
}

// lineHunk is one run of lines a[from:end] replaced by b[toFrom:toEnd],
// with the context kept around it: a[ctxFrom:from] and a[end:ctxEnd].
type lineHunk struct {
	from, end, toFrom, toEnd int
	ctxFrom, ctxEnd          int
}

// context is the lines the hunk replaces, with its context.
func (h lineHunk) context(a []string) []string { return a[h.ctxFrom:h.ctxEnd] }

func splitLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	return strings.SplitAfter(string(b), "\n")
}

// hunkContext is how many unchanged lines on each side place an edit.
const hunkContext = 3

// lineHunks are the runs of lines that differ from a to b, by the longest
// common run of lines between them. Beyond a size the middle is one hunk.
func lineHunks(a, b []string) []lineHunk {
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	ma, mb := a[pre:len(a)-suf], b[pre:len(b)-suf]
	// pairs are the matched lines of the middle, in order.
	var pairs [][2]int
	if n, m := len(ma), len(mb); n > 0 && m > 0 && n*m <= 4_000_000 {
		// lcs[i][j] is the longest common run of ma[i:] and mb[j:].
		lcs := make([]int32, (n+1)*(m+1))
		at := func(i, j int) *int32 { return &lcs[i*(m+1)+j] }
		for i := n - 1; i >= 0; i-- {
			for j := m - 1; j >= 0; j-- {
				if ma[i] == mb[j] {
					*at(i, j) = *at(i+1, j+1) + 1
				} else {
					*at(i, j) = max(*at(i+1, j), *at(i, j+1))
				}
			}
		}
		for i, j := 0, 0; i < n && j < m; {
			switch {
			case ma[i] == mb[j]:
				pairs = append(pairs, [2]int{i, j})
				i++
				j++
			case *at(i+1, j) >= *at(i, j+1):
				i++
			default:
				j++
			}
		}
	}
	pairs = append(pairs, [2]int{len(ma), len(mb)})
	var hunks []lineHunk
	i, j := 0, 0
	for _, p := range pairs {
		if p[0] > i || p[1] > j {
			from, end := pre+i, pre+p[0]
			h := lineHunk{from: from, end: end, toFrom: pre + j, toEnd: pre + p[1],
				ctxFrom: max(0, from-hunkContext), ctxEnd: min(len(a), end+hunkContext)}
			// Edits whose context overlaps are one edit, as in a unified
			// diff: the lines between them are the same on both sides.
			if n := len(hunks); n > 0 && h.ctxFrom <= hunks[n-1].ctxEnd {
				h.from, h.toFrom, h.ctxFrom = hunks[n-1].from, hunks[n-1].toFrom, hunks[n-1].ctxFrom
				hunks = hunks[:n-1]
			}
			hunks = append(hunks, h)
		}
		i, j = p[0]+1, p[1]+1
	}
	return hunks
}

// writeConfigFiles writes a configuration's files into dir, and removes
// the configuration files at its top that files does not hold, so a run
// plans exactly these: an added file of an earlier apply --from is not
// planned again by a later apply.
func writeConfigFiles(dir string, files map[string][]byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, en := range entries {
		if _, keep := files[en.Name()]; keep || en.IsDir() || !needs.IsConfigFile(en.Name()) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, en.Name())); err != nil {
			return err
		}
	}
	for _, name := range sortedKeysOf(files) {
		if err := os.WriteFile(filepath.Join(dir, name), files[name], 0o600); err != nil {
			return err
		}
	}
	return nil
}
