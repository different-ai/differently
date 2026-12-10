package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// Stacks in the local console. The page shows the stacks of the open setup
// file, filled in before anyone touches it; every choice made on it is one
// key written to that file, so the file stays the only source and can be
// committed. Review says what applying would do and Apply runs exactly the
// reviewed plan, step by step. No route here takes or returns a secret's
// value: a secret is a credential reference, a need or a generated key.

// consoleStacks is the page's state for one run of the console.
type consoleStacks struct {
	mu     sync.Mutex
	engine consoleStackEngine
	runs   map[string]*consoleStackRun
	// progress receives apply's own lines (console_stacks_chart.go).
	progress *stackProgressLines
}

// stackEngineEnv chooses the engine; "sample" makes up a cloud to try the
// page with.
const stackEngineEnv = "DIFFERENTLY_STACKS_ENGINE"

// eng is the engine: the code `differently diff` and `apply` run, unless
// the sample was asked for.
func (a *localConsole) stackEngine() consoleStackEngine {
	s := &a.stacks
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.engine == nil {
		s.engine = &chartStackEngine{progress: s.progress, client: a.client}
		if os.Getenv(stackEngineEnv) == "sample" {
			s.engine = &sampleStackEngine{Pause: 900 * time.Millisecond}
		}
	}
	return s.engine
}

type consoleStacksState struct {
	// File is the open setup file, "" when none is.
	File string `json:"file"`
	// Digest is of the root file's bytes; adding a stack names it.
	Digest  string               `json:"digest,omitempty"`
	Problem string               `json:"problem,omitempty"`
	Stacks  []consoleStackView   `json:"stacks"`
	Targets []consoleStackTarget `json:"targets"`
}

// consoleStackView is one stack as the page shows it: what the file says,
// then what the engine adds.
type consoleStackView struct {
	Name    string `json:"name"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	Digest  string `json:"digest"`
	Release string `json:"release"`
	Version string `json:"version"`
	Target  string `json:"target"`
	// Context is the kubectl context of a stack that names no target.
	Context      string `json:"context,omitempty"`
	TargetDetail string `json:"targetDetail,omitempty"`
	Profile      string `json:"profile"`
	Problem      string `json:"problem,omitempty"`
	consoleStackDescription
	Run *consoleStackRun `json:"run,omitempty"`
	// Updates is the stack's updates block, for the switch that keeps it
	// up to date.
	Updates *consoleStackUpdates `json:"updates,omitempty"`
	// Deploys says what deploys the stack when its repository does (ci),
	// as diff's deploys line says it.
	Deploys string `json:"deploys,omitempty"`
	// Setup is how it runs, chosen for the person, and what Customize
	// offers (console_stack_setup.go).
	Setup *consoleStackSetup `json:"setup,omitempty"`
}

// consoleStackRun is one apply, while it runs and after.
type consoleStackRun struct {
	Stack string `json:"stack"`
	Plan  string `json:"plan"`
	// State is running, done or failed.
	State string                `json:"state"`
	Steps []consoleStackRunStep `json:"steps"`
	// Stopped says where a failure stopped and what to do.
	Stopped      *consoleStackStopped `json:"stopped,omitempty"`
	StillRunning []string             `json:"stillRunning,omitempty"`
	Started      time.Time            `json:"started"`
	Finished     time.Time            `json:"finished,omitzero"`
	// File is the setup file it applies, so a project's page finds its own.
	File string `json:"-"`
}

type consoleStackRunStep struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// State is pending, running, done, failed or skipped.
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
}

type consoleStackStopped struct {
	Step    string `json:"step,omitempty"`
	Title   string `json:"title,omitempty"`
	Problem string `json:"problem"`
	Fix     string `json:"fix,omitempty"`
}

var cloudNames = map[string]string{"aws": "AWS", "gcp": "Google Cloud", "azure": "Azure"}

func targetDetail(t consoleStackTarget) string {
	name := cloudNames[t.Cloud]
	if name == "" {
		name = t.Cloud
	}
	return strings.TrimSpace(strings.Trim(name+" "+t.Account+", "+t.Location, ", "))
}

// stackView is one stack for the page. m is the setup file as its loader
// reads it, nil when loadErr says why it does not load.
func (a *localConsole) stackView(ctx context.Context, f *consoleStackFile, e consoleStackEntry, m *manifest.Manifest, loadErr error) consoleStackView {
	v := consoleStackView{Name: e.Name, File: e.File, Line: e.Line, Digest: e.Digest, Release: e.Release, Version: e.Version,
		Target: e.Target, Context: e.Stack.Context, Profile: e.Profile, Problem: e.Problem}
	if t, ok := f.Targets[e.Target]; ok {
		v.TargetDetail = targetDetail(t)
	}
	// Where it runs is chosen first: its needs are planned for there.
	e, choice := stackChoice(ctx, m, f.Root, e)
	v.consoleStackDescription = a.stackEngine().Describe(ctx, f, e)
	v.Run = a.stacks.run(e.Name)
	if e.Problem == "" {
		v.Setup = stackSetupOf(m, loadErr, e, v.consoleStackDescription, choice)
	}
	if strings.HasPrefix(e.Release, "oci://") {
		chartVersion := ""
		if v.Chart != nil {
			chartVersion = v.Chart.Version
		}
		u := consoleUpdatesOf(e, v.Feed, chartVersion)
		// What waits for a person, where the stack runs. A record that
		// cannot be reached, before the first deployment say, adds nothing.
		if reader, ok := a.stackEngine().(stackUpdateReader); ok && e.Problem == "" && (u.Ranged || e.Stack.Updates != nil) {
			if st, err := reader.updateRecord(ctx, m, e, choice); err == nil {
				u.withRecord(st, time.Now())
			}
		}
		v.Updates = &u
	}
	// What deploys it, when its repository does: diff's own line.
	if e.Problem == "" && e.Stack.CI != nil {
		v.Deploys = sentence(deploysLine(e.Stack))
	}
	return v
}

func (s *consoleStacks) run(stack string) *consoleStackRun {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.runs[stack]
	if r == nil {
		return nil
	}
	c := *r
	c.Steps = append([]consoleStackRunStep(nil), r.Steps...)
	return &c
}

// runFor is the latest apply of a stack in one setup file, nil if none ran
// since the console started.
func (s *consoleStacks) runFor(file string) *consoleStackRun {
	s.mu.Lock()
	var last *consoleStackRun
	for _, r := range s.runs {
		if r.File == file && (last == nil || r.Started.After(last.Started)) {
			last = r
		}
	}
	s.mu.Unlock()
	if last == nil {
		return nil
	}
	return s.run(last.Stack)
}

// openStackFile reads the open setup file's stacks; file is "" when no
// installation is open.
func (a *localConsole) openStackFile() (file string, f *consoleStackFile, err error) {
	file, err = a.currentSetupFile()
	if err != nil || file == "" {
		return file, nil, err
	}
	f, err = readConsoleStacks(file)
	return file, f, err
}

func (a *localConsole) stacksState(ctx context.Context) consoleStacksState {
	st := consoleStacksState{Stacks: []consoleStackView{}, Targets: []consoleStackTarget{}}
	file, f, err := a.openStackFile()
	st.File = file
	if err != nil {
		st.Problem = err.Error()
		return st
	}
	if f == nil {
		return st
	}
	if b, err := os.ReadFile(f.Root); err == nil {
		st.Digest = fileDigest(b)
	}
	for _, name := range sortedMapKeys(f.Targets) {
		st.Targets = append(st.Targets, f.Targets[name])
	}
	// Where a stack runs is chosen from the whole file, as diff reads it.
	m, loadErr := manifest.Load(f.Root)
	for _, e := range f.Stacks {
		st.Stacks = append(st.Stacks, a.stackView(ctx, f, e, m, loadErr))
	}
	return st
}

// stackChange is one key of a stack's entry and its new value; a null value
// takes the key out, which means "as the profile has it".
type stackChange struct {
	Path  []string `json:"path"`
	Value any      `json:"value"`
}

var stackWindow = regexp.MustCompile(`^(sun|mon|tue|wed|thu|fri|sat) ([01][0-9]|2[0-3]):[0-5][0-9]$`)

const notAReference = "That is not a credential reference. Write where the value is (env:NAME or file:/path); the setup file never holds the value itself."

// oneLine reports whether v is a line of text short enough to be an answer.
func oneLine(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok && s != "" && len(s) <= 500 && !strings.ContainsAny(s, "\r\n")
}

// checkStackChange says which keys of the entry c writes: each a path and a
// value, nil meaning the key is removed. It decides only what this page may
// touch and that a reference is a reference; whether the entry is then one
// the setup file's loader and the planner accept is checked on the changed
// entry itself (stackEntryProblem). It never puts a refused value into its
// message.
func checkStackChange(f *consoleStackFile, e consoleStackEntry, d consoleStackDescription, c stackChange) ([]stackChange, error) {
	str, isStr := oneLine(c.Value)
	set := func(v any) []stackChange { return []stackChange{{c.Path, v}} }
	text := func(what string) ([]stackChange, error) {
		if c.Value == nil || c.Value == "" {
			return set(nil), nil
		}
		if !isStr {
			return nil, fmt.Errorf("%s is one line of text", what)
		}
		return set(str), nil
	}
	reference := func() ([]stackChange, error) {
		if c.Value == nil {
			return set(nil), nil
		}
		if !isStr || !chart.IsReference(str) || shownReference(str) == "" {
			return nil, errors.New(notAReference)
		}
		return set(str), nil
	}
	switch {
	case len(c.Path) == 1 && c.Path[0] == "profile":
		if !isStr || !slices.Contains(d.Profiles, str) {
			return nil, fmt.Errorf("profile is one of %s", strings.Join(d.Profiles, ", "))
		}
		return set(str), nil
	case len(c.Path) == 1 && c.Path[0] == "target":
		if _, ok := f.Targets[str]; !isStr || !ok {
			return nil, fmt.Errorf("that target is not in the setup file. Add it under targets, or choose one of: %s", strings.Join(sortedMapKeys(f.Targets), ", "))
		}
		return set(str), nil
	case len(c.Path) == 1 && c.Path[0] == "version":
		if !isStr || (strings.ContainsAny(str, " \t") && !chart.IsRange(str)) {
			return nil, errors.New("version is the chart's version, such as 0.18.46, or a range such as ^0.18.0")
		}
		if chart.IsRange(str) {
			if _, err := chart.ParseRange(str); err != nil {
				return nil, err
			}
		}
		return set(str), nil
	case len(c.Path) == 1 && c.Path[0] == "runsOn":
		return checkRunsOnChange(f, e, d, c.Value)
	case len(c.Path) >= 2 && c.Path[0] == "updates":
		edits, err := checkUpdatesChange(c, set)
		if err != nil {
			return nil, err
		}
		// On a container service nothing runs the updater in a cluster, so
		// the switch writes who does: a person, or a schedule of theirs.
		if on, isOn := c.Value.(bool); len(c.Path) == 2 && c.Path[1] == "auto" && isOn && on && e.on() != platform.Cluster && e.Stack.Updates.RunnerOf() == chart.RunnerCluster {
			edits = append(edits, stackChange{[]string{"updates", "runner"}, chart.RunnerExternal})
		}
		return edits, nil
	case len(c.Path) == 2 && c.Path[0] == "storage" && c.Path[1] == "backupDays":
		return checkBackupDaysChange(c)
	case len(c.Path) == 1 && c.Path[0] == "parts":
		list, ok := c.Value.([]any)
		if c.Value != nil && !ok {
			return nil, errors.New("parts is a list of the chart's optional parts")
		}
		var parts []string
		for _, v := range list {
			name, ok := v.(string)
			if !ok || !slices.ContainsFunc(d.Parts, func(p consoleStackPart) bool { return p.Name == name }) {
				return nil, errors.New("that is not one of the chart's parts")
			}
			parts = append(parts, name)
		}
		if len(parts) == 0 {
			return set(nil), nil
		}
		return set(parts), nil
	case len(c.Path) == 2 && c.Path[0] == "inputs":
		return text("an input")
	case len(c.Path) == 2 && c.Path[0] == "secrets":
		return reference()
	case len(c.Path) == 2 && c.Path[0] == "registry" && (c.Path[1] == "username" || c.Path[1] == "password"):
		return reference()
	case len(c.Path) == 2 && c.Path[0] == "registry" && c.Path[1] == "host":
		return text("the registry's host")
	case len(c.Path) == 3 && c.Path[0] == "needs":
		return checkNeedChange(d, c)
	}
	return nil, errors.New("that is not a setting this page changes, so edit the setup file for it")
}

// stackPlaceKeeper is an engine that can say why a stack, as it would be
// written, could no longer run on the platform it runs on now.
type stackPlaceKeeper interface {
	leavesPlatform(ctx context.Context, f *consoleStackFile, e consoleStackEntry, after chart.Stack) string
}

// stackProblemLister is an engine that can say why a stack, as it would be
// written, cannot be deployed: the planner's own reasons.
type stackProblemLister interface {
	stackProblems(ctx context.Context, f *consoleStackFile, e consoleStackEntry, s chart.Stack) []string
}

// stackProblems are the planner's reasons the stack s cannot be deployed,
// nil when the chart's description cannot be read.
func (c *chartStackEngine) stackProblems(ctx context.Context, f *consoleStackFile, e consoleStackEntry, s chart.Stack) []string {
	e.Stack = s
	r := c.read(ctx, f, e)
	if r.desc == nil {
		return nil
	}
	problems, _ := stackProblems(r.desc.Plan(e.Name, s, e.on()), s, r.root)
	return problems
}

// stackEntryProblem reads the changed entry the way the setup file's loader
// does and asks the planner about it. It returns why the change must not be
// written: the loader refuses the entry, or the planner now objects to the
// very thing that was set. A problem the stack already had, or one about
// something else (an input a newly chosen part now asks for), does not stop
// a change: the page shows it.
func stackEntryProblem(ctx context.Context, engine consoleStackEngine, f *consoleStackFile, e consoleStackEntry, entry *yaml.Node, edits []stackChange) error {
	after, err := manifest.DecodeStack(entry, e.File)
	if err != nil {
		return err
	}
	// The loader's own rule on what deploys a stack, its repository or
	// the updater: a change that breaks it would write a file that does
	// not load.
	had := manifest.StackCIProblems(e.Stack)
	for _, p := range manifest.StackCIProblems(after) {
		if !slices.Contains(had, p) {
			return errors.New(p)
		}
	}
	// On a container service the updater in the cluster has nowhere to
	// run: diff refuses such a stack, so the page does not write one.
	if why := updaterNeedsACluster(after, e.on()); why != "" && updaterNeedsACluster(e.Stack, e.on()) == "" {
		return errors.New(why)
	}
	if keeper, ok := engine.(stackPlaceKeeper); ok {
		if why := keeper.leavesPlatform(ctx, f, e, after); why != "" {
			return errors.New(why)
		}
	}
	lister, ok := engine.(stackProblemLister)
	if !ok {
		return nil
	}
	before := lister.stackProblems(ctx, f, e, e.Stack)
	for _, p := range lister.stackProblems(ctx, f, e, after) {
		about, words := problemAbout(p)
		if about == "" || slices.Contains(before, p) {
			continue
		}
		for _, c := range edits {
			if c.Value == nil {
				continue // taking a key out is always allowed
			}
			path := strings.Join(c.Path, ".")
			if c.Path[0] == "needs" && len(c.Path) > 2 {
				path = strings.Join(c.Path[:2], ".")
			}
			if within(about, path) || within(path, about) {
				return errors.New(words)
			}
		}
	}
	return nil
}

func validSandboxAddress(value string) bool {
	u, err := url.Parse(value)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

func checkNeedChange(d consoleStackDescription, c stackChange) ([]stackChange, error) {
	role, key := c.Path[1], c.Path[2]
	var need *consoleStackNeedV
	for i := range d.Needs {
		if d.Needs[i].Role == role {
			need = &d.Needs[i]
		}
	}
	if need == nil {
		return nil, fmt.Errorf("this stack has no need %q", role)
	}
	if need.Type == "sandboxes" {
		if !slices.Contains([]string{"url", "organization", "project", "template"}, key) {
			return nil, errors.New("sandboxes use this installation's API, organization, project and template")
		}
		if c.Value == nil {
			return []stackChange{c}, nil
		}
		value, ok := oneLine(c.Value)
		if !ok || (key == "url" && !validSandboxAddress(value)) {
			return nil, errors.New("give a single setting value and a reachable API address without credentials, query or fragment")
		}
		return []stackChange{c}, nil
	}
	if need.NoChoice != "" {
		return nil, errors.New(need.NoChoice)
	}
	at := []string{"needs", role}
	str, isStr := c.Value.(string)
	switch key {
	case "existing":
		if c.Value == nil {
			return []stackChange{{c.Path, nil}}, nil
		}
		if need.Type == chart.ObjectStorage {
			// The stack decoder accepts exactly the same mapping in the file.
			raw, err := json.Marshal(map[string]any{"existing": c.Value})
			var ask chart.StackNeed
			if err != nil || json.Unmarshal(raw, &ask) != nil || ask.Bucket == nil {
				return nil, errors.New("Give the bucket, endpoint and credential references for its two keys")
			}
			if problems := ask.Bucket.Problems(); len(problems) > 0 {
				return nil, errors.New(strings.Join(problems, "; "))
			}
			for _, ref := range ask.Bucket.References() {
				if shownReference(ref) == "" || strings.HasPrefix(ref, "secret:") {
					return nil, errors.New(notAReference)
				}
			}
			return []stackChange{{at, nil}, c}, nil
		}
		if !isStr || !chart.IsReference(str) || shownReference(str) == "" {
			return nil, errors.New(notAReference)
		}
		// One you already run replaces the recipe: no provider and no
		// override applies to it.
		return []stackChange{{at, nil}, {c.Path, str}}, nil
	case "provider":
		if c.Value == nil {
			return []stackChange{{c.Path, nil}}, nil
		}
		for _, p := range need.Providers {
			if isStr && p == str {
				var v any = str
				// The profile's own choice is not written, unless the need
				// is optional: naming it is what turns it on.
				if str == need.ProviderDefault && !need.Optional {
					v = nil
				}
				// A container takes no settings; the ones written belong
				// to the managed one.
				if str == chart.Container {
					return []stackChange{{at, nil}, {c.Path, str}}, nil
				}
				return []stackChange{{append(at, "existing"), nil}, {c.Path, v}}, nil
			}
		}
		if isStr && str == chart.Container && chart.CanRunInCluster(need.Type) {
			// The needs are planned for where the stack runs.
			what := needWords[need.Type]
			if what == "" {
				what = need.Type
			}
			return nil, fmt.Errorf("provider: a %s in a container runs beside the application on its cluster, and this stack runs on none. Use the managed one, or give an existing one", what)
		}
		return nil, fmt.Errorf("provider is one of %s", strings.Join(need.Providers, ", "))
	}
	for _, o := range need.Overrides {
		if o.Name != key {
			continue
		}
		if c.Value == nil {
			return []stackChange{{c.Path, nil}}, nil
		}
		v, err := checkOverride(o, c.Value)
		if err != nil {
			return nil, err
		}
		if v == o.Default {
			v = nil // only what differs from the profile is written
		}
		return []stackChange{{append(at, "existing"), nil}, {c.Path, v}}, nil
	}
	var names []string
	for _, o := range need.Overrides {
		if o.Type != "written" {
			names = append(names, o.Name)
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("the need %q has no settings to change here, so edit the setup file for them", role)
	}
	return nil, fmt.Errorf("%s is not a setting of need %q (settings: %s)", key, role, strings.Join(names, ", "))
}

// checkOverride checks v against the override's type and limits.
func checkOverride(o consoleStackOverride, v any) (any, error) {
	switch o.Type {
	case "enum":
		s, _ := v.(string)
		var all []string
		for _, opt := range o.Values {
			if opt.Value == s {
				return s, nil
			}
			all = append(all, opt.Value)
		}
		return nil, fmt.Errorf("%s is one of %s", o.Name, strings.Join(all, ", "))
	case "integer":
		n, ok := v.(float64)
		if !ok || n != float64(int(n)) || int(n) < o.Min || (o.Max > 0 && int(n) > o.Max) {
			return nil, fmt.Errorf("%s is a whole number from %d to %d", o.Name, o.Min, o.Max)
		}
		return int(n), nil
	case "boolean":
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("%s is on or off", o.Name)
		}
		return b, nil
	case "window":
		s, ok := v.(string)
		if !ok || !stackWindow.MatchString(s) {
			return nil, fmt.Errorf("%s is a day and a time, such as sun 03:00", o.Name)
		}
		return s, nil
	}
	return nil, fmt.Errorf("this build does not know how to check %s, so edit the setup file for it", o.Name)
}

// reviewStack is the plan for one stack, as the engine says it.
func (a *localConsole) reviewStack(ctx context.Context, f *consoleStackFile, e consoleStackEntry) (consoleStackPlan, error) {
	var refusals []consoleStackRefusal
	if e.Problem != "" {
		refusals = append(refusals, consoleStackRefusal{"The stack's entry cannot be read.", e.Problem})
	}
	p, err := a.stackEngine().Plan(ctx, f, e)
	if err != nil {
		return p, err
	}
	p.Stack = e.Name
	if e.Stack.CI != nil {
		// Said before Apply: diff's line on what deploys the stack, and
		// what docs/stacks/ci.md says of an apply at a person's terminal.
		p.Deploys = sentence(deploysLine(e.Stack)) + " Applying from this machine still works, for example to fix something urgently. The next merge applies the file again."
	}
	p.Refusals = append(refusals, p.Refusals...)
	for _, list := range []*[]consoleStackItem{&p.New, &p.Changes, &p.Restarts} {
		if *list == nil {
			*list = []consoleStackItem{}
		}
	}
	if p.Irreversible == nil {
		p.Irreversible = []string{}
	}
	if p.Refusals == nil {
		p.Refusals = []consoleStackRefusal{}
	}
	// The identity covers the files and everything the plan says, so apply
	// runs what was reviewed or nothing.
	p.ID = ""
	body, _ := json.Marshal(p)
	root, _ := os.ReadFile(f.Root)
	p.ID = fileDigest(append(append(body, e.Digest...), root...))
	return p, nil
}

// newStackEntry is a new stack's entry, checked by the same rules the setup
// file's loader and the planner apply: the name, the chart's address with
// its version, a target of the file, and references where a credential goes.
func newStackEntry(f *consoleStackFile, name, release, version, target, description, username, password string) (map[string]any, error) {
	if problem := manifest.StackNameProblem(name); problem != "" {
		return nil, fmt.Errorf("the name %s", problem)
	}
	for _, v := range []string{release, version, target, description} {
		if len(v) > 500 || strings.ContainsAny(v, "\r\n") {
			return nil, errors.New("each answer is one line of text")
		}
	}
	entry := map[string]any{}
	switch {
	case release == "":
		return nil, errors.New("give the chart: an oci:// address, or a chart's folder beside the setup file")
	case strings.HasPrefix(release, "oci://") && version == "":
		return nil, errors.New("say which chart version to deploy")
	}
	entry["release"] = release
	if version != "" {
		entry["version"] = version
	}
	if _, ok := f.Targets[target]; !ok {
		if len(f.Targets) == 0 {
			return nil, errors.New("the setup file has no targets yet. Add one under targets (the Cloud page writes one), then add the application")
		}
		return nil, fmt.Errorf("choose which of the targets runs it: %s", strings.Join(sortedMapKeys(f.Targets), ", "))
	}
	entry["target"] = target
	if description != "" {
		entry["description"] = description
	}
	if username != "" || password != "" {
		for _, ref := range []string{username, password} {
			if !chart.IsReference(ref) || strings.HasPrefix(ref, "secret:") || shownReference(ref) == "" {
				return nil, errors.New("a private registry takes a username and a password, each as a credential reference (env:NAME or file:/path), never the value")
			}
		}
		entry["registry"] = map[string]any{"username": username, "password": password}
	}
	return entry, nil
}

// startRun records a run for the plan's stack, unless one is running.
func (s *consoleStacks) startRun(p consoleStackPlan, file string) (*consoleStackRun, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.runs[p.Stack]; r != nil && r.State == "running" {
		return nil, false
	}
	r := &consoleStackRun{Stack: p.Stack, Plan: p.ID, State: "running", Started: time.Now().UTC(), File: file}
	for _, st := range p.Steps {
		step := consoleStackRunStep{ID: st.ID, Title: st.Title, State: "pending"}
		if st.Skip != "" {
			step.State, step.Detail = "skipped", st.Skip
		}
		r.Steps = append(r.Steps, step)
	}
	if s.runs == nil {
		s.runs = map[string]*consoleStackRun{}
	}
	s.runs[p.Stack] = r
	return r, true
}

func (s *consoleStacks) report(r *consoleStackRun, step, state, detail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range r.Steps {
		if r.Steps[i].ID == step {
			r.Steps[i].State, r.Steps[i].Detail = state, detail
		}
	}
}

func (s *consoleStacks) finish(r *consoleStackRun, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.Finished = time.Now().UTC()
	if err == nil {
		r.State = "done"
		return
	}
	r.State = "failed"
	stopped := &consoleStackStopped{Problem: err.Error()}
	var fail *consoleStackFailure
	if errors.As(err, &fail) {
		stopped.Fix, r.StillRunning = fail.Fix, fail.StillRunning
	}
	for i := range r.Steps {
		if r.Steps[i].State == "running" {
			r.Steps[i].State = "failed"
			stopped.Step, stopped.Title = r.Steps[i].ID, r.Steps[i].Title
		}
	}
	r.Stopped = stopped
}

func (a *localConsole) stackRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /local/stacks", func(w http.ResponseWriter, r *http.Request) {
		writeLocalJSON(w, a.stacksState(r.Context()))
	})
	// find answers with the open file and the named stack, or refuses.
	find := func(w http.ResponseWriter, name string) (*consoleStackFile, consoleStackEntry, bool) {
		file, f, err := a.openStackFile()
		if err != nil {
			refuseJSON(w, http.StatusConflict, err.Error())
			return nil, consoleStackEntry{}, false
		}
		if file == "" {
			refuseJSON(w, http.StatusConflict, "no installation is open")
			return nil, consoleStackEntry{}, false
		}
		e, ok := f.stack(name)
		if !ok {
			refuseJSON(w, http.StatusNotFound, fmt.Sprintf("no stack %q in %s", name, file))
			return nil, consoleStackEntry{}, false
		}
		return f, e, true
	}
	// One choice, written to the setup file. The body names the file's
	// digest as the page read it: a file changed since is not replaced.
	mux.HandleFunc("POST /local/stacks/set", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stack   string        `json:"stack"`
			Digest  string        `json:"digest"`
			Changes []stackChange `json:"changes"`
		}
		if !decodeLocalBody(w, r, &req) {
			return
		}
		f, e, ok := find(w, req.Stack)
		if !ok {
			return
		}
		if e.Problem != "" {
			refuseJSON(w, http.StatusConflict, e.Problem)
			return
		}
		if len(req.Changes) == 0 || len(req.Changes) > 32 {
			refuseJSON(w, http.StatusBadRequest, "name the changes to write")
			return
		}
		// A change is checked against the needs as planned for where the
		// stack runs, as the page showed them.
		if m, err := manifest.Load(f.Root); err == nil {
			e, _ = stackChoice(r.Context(), m, f.Root, e)
		}
		d := a.stackEngine().Describe(r.Context(), f, e)
		var edits []stackChange
		for _, c := range req.Changes {
			more, err := checkStackChange(f, e, d, c)
			if err != nil {
				refuseJSON(w, http.StatusBadRequest, err.Error())
				return
			}
			edits = append(edits, more...)
		}
		written, err := editConsoleStack(f.Root, e.Name, req.Digest, func(entry *yaml.Node) error {
			for _, c := range edits {
				if c.Value == nil {
					yamlDelete(entry, c.Path)
				} else if err := yamlSet(entry, c.Path, c.Value); err != nil {
					return err
				}
			}
			return stackEntryProblem(r.Context(), a.stackEngine(), f, e, entry, edits)
		})
		if err != nil {
			code := http.StatusBadRequest
			if errors.Is(err, errStackFileChanged) {
				code = http.StatusConflict
			}
			refuseJSON(w, code, err.Error())
			return
		}
		writeLocalJSON(w, map[string]any{"written": written, "state": a.stacksState(r.Context())})
	})
	// A new application: its chart's address and where it runs, written as
	// a new entry under stacks. Everything else is asked once the chart's
	// description has been read.
	mux.HandleFunc("POST /local/stacks/add", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name        string `json:"name"`
			Digest      string `json:"digest"`
			Release     string `json:"release"`
			Version     string `json:"version"`
			Target      string `json:"target"`
			Description string `json:"description"`
			Registry    struct {
				Username string `json:"username"`
				Password string `json:"password"`
			} `json:"registry"`
		}
		if !decodeLocalBody(w, r, &req) {
			return
		}
		file, f, err := a.openStackFile()
		if err != nil || file == "" {
			problem := "no installation is open"
			if err != nil {
				problem = err.Error()
			}
			refuseJSON(w, http.StatusConflict, problem)
			return
		}
		entry, err := newStackEntry(f, req.Name, req.Release, req.Version, req.Target, req.Description, req.Registry.Username, req.Registry.Password)
		if err != nil {
			refuseJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		written, err := addConsoleStack(f.Root, req.Name, req.Digest, entry)
		if err != nil {
			code := http.StatusBadRequest
			if errors.Is(err, errStackFileChanged) {
				code = http.StatusConflict
			}
			refuseJSON(w, code, err.Error())
			return
		}
		writeLocalJSON(w, map[string]any{"written": written, "state": a.stacksState(r.Context())})
	})
	mux.HandleFunc("POST /local/stacks/plan", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stack string `json:"stack"`
		}
		if !decodeLocalBody(w, r, &req) {
			return
		}
		f, e, ok := find(w, req.Stack)
		if !ok {
			return
		}
		p, err := a.reviewStack(r.Context(), f, e)
		if err != nil {
			refuseJSON(w, http.StatusBadGateway, err.Error())
			return
		}
		writeLocalJSON(w, p)
	})
	// Apply runs the plan the page reviewed, named by its identity, and
	// nothing else: a file or a cloud that changed since means review again.
	mux.HandleFunc("POST /local/stacks/apply", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stack      string `json:"stack"`
			Plan       string `json:"plan"`
			Understood bool   `json:"understood"`
		}
		if !decodeLocalBody(w, r, &req) {
			return
		}
		f, e, ok := find(w, req.Stack)
		if !ok {
			return
		}
		p, err := a.reviewStack(r.Context(), f, e)
		if err != nil {
			refuseJSON(w, http.StatusBadGateway, err.Error())
			return
		}
		switch {
		case req.Plan == "" || p.ID != req.Plan:
			refuseJSON(w, http.StatusConflict, "What would be applied has changed since the review. Review again, then apply.")
			return
		case len(p.Refusals) > 0:
			refuseJSON(w, http.StatusConflict, p.Refusals[0].Problem+" "+p.Refusals[0].Fix)
			return
		case p.empty():
			refuseJSON(w, http.StatusConflict, "Nothing to apply. The stack is already as the setup file says.")
			return
		case len(p.Irreversible) > 0 && !req.Understood:
			refuseJSON(w, http.StatusBadRequest, "Confirm that you have read what cannot be undone, then apply.")
			return
		}
		file, _, _ := a.openStackFile()
		run, ok := a.stacks.startRun(p, file)
		if !ok {
			refuseJSON(w, http.StatusConflict, "This stack is being applied. Wait for it to finish.")
			return
		}
		ctx := a.run
		if ctx == nil {
			ctx = context.Background()
		}
		engine := a.stackEngine()
		go func() {
			err := engine.Apply(ctx, f, e, p, func(step, state, detail string) { a.stacks.report(run, step, state, detail) })
			a.stacks.finish(run, err)
		}()
		writeLocalJSON(w, a.stacks.run(p.Stack))
	})
	mux.HandleFunc("GET /local/stacks/run", func(w http.ResponseWriter, r *http.Request) {
		writeLocalJSON(w, map[string]any{"run": a.stacks.run(r.URL.Query().Get("stack"))})
	})
}
