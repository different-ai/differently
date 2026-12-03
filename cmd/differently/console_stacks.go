package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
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
}

// stackEngineEnv chooses the engine; "sample" makes up a cloud to try the
// page with.
const stackEngineEnv = "DIFFERENTLY_STACKS_ENGINE"

func (s *consoleStacks) eng() consoleStackEngine {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.engine == nil {
		s.engine = recipeStackEngine{}
		if os.Getenv(stackEngineEnv) == "sample" {
			s.engine = &sampleStackEngine{Pause: 900 * time.Millisecond}
		}
	}
	return s.engine
}

type consoleStacksState struct {
	// File is the open setup file, "" when none is.
	File    string               `json:"file"`
	Problem string               `json:"problem,omitempty"`
	Stacks  []consoleStackView   `json:"stacks"`
	Targets []consoleStackTarget `json:"targets"`
}

// consoleStackView is one stack as the page shows it: what the file says,
// then what the engine adds.
type consoleStackView struct {
	Name         string   `json:"name"`
	File         string   `json:"file"`
	Line         int      `json:"line"`
	Digest       string   `json:"digest"`
	Release      string   `json:"release"`
	Version      string   `json:"version"`
	Target       string   `json:"target"`
	TargetDetail string   `json:"targetDetail,omitempty"`
	Profile      string   `json:"profile"`
	Parts        []string `json:"parts,omitempty"`
	Problem      string   `json:"problem,omitempty"`
	consoleStackDescription
	Run *consoleStackRun `json:"run,omitempty"`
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

func (a *localConsole) stackView(ctx context.Context, f *consoleStackFile, e consoleStackEntry) consoleStackView {
	v := consoleStackView{Name: e.Name, File: e.File, Line: e.Line, Digest: e.Digest, Release: e.Release, Version: e.Version,
		Target: e.Target, Profile: e.Profile, Parts: e.Parts, Problem: e.Problem}
	if t, ok := f.Targets[e.Target]; ok {
		v.TargetDetail = targetDetail(t)
	}
	v.consoleStackDescription = a.stacks.eng().Describe(ctx, f, e)
	v.Run = a.stacks.run(e.Name)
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
	for _, name := range sortedMapKeys(f.Targets) {
		st.Targets = append(st.Targets, f.Targets[name])
	}
	for _, e := range f.Stacks {
		st.Stacks = append(st.Stacks, a.stackView(ctx, f, e))
	}
	return st
}

// stackChange is one key of a stack's entry and its new value; a null value
// takes the key out, which means "as the profile has it".
type stackChange struct {
	Path  []string `json:"path"`
	Value any      `json:"value"`
}

var (
	stackVersion   = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,63}$`)
	stackInputName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)
	stackSecretKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	stackWindow    = regexp.MustCompile(`^(sun|mon|tue|wed|thu|fri|sat) ([01][0-9]|2[0-3]):[0-5][0-9]$`)
)

const notAReference = "That is not a credential reference. Write where the value is (env:NAME, file:/path or secret:NAME); the setup file never holds the value itself."

// checkStackChange decides whether c may be written and returns the edits:
// each a path and a value, nil meaning the key is removed. It never puts the
// refused value into its message.
func checkStackChange(f *consoleStackFile, d consoleStackDescription, c stackChange) ([]stackChange, error) {
	str, isStr := c.Value.(string)
	set := func(v any) []stackChange { return []stackChange{{c.Path, v}} }
	switch {
	case len(c.Path) == 1 && c.Path[0] == "profile":
		for _, p := range d.Profiles {
			if isStr && p == str {
				return set(str), nil
			}
		}
		return nil, fmt.Errorf("profile is one of %s", strings.Join(d.Profiles, ", "))
	case len(c.Path) == 1 && c.Path[0] == "target":
		if _, ok := f.Targets[str]; !isStr || !ok {
			return nil, fmt.Errorf("that target is not in the setup file. Add it under targets, or choose one of: %s", strings.Join(sortedMapKeys(f.Targets), ", "))
		}
		return set(str), nil
	case len(c.Path) == 1 && c.Path[0] == "version":
		if !isStr || !stackVersion.MatchString(str) {
			return nil, errors.New("version is the release's version, such as 0.18.46")
		}
		return set(str), nil
	case len(c.Path) == 2 && c.Path[0] == "inputs":
		if !stackInputName.MatchString(c.Path[1]) {
			return nil, errors.New("that is not an input's name")
		}
		if c.Value == nil || str == "" {
			return set(nil), nil
		}
		if !isStr || len(str) > 500 || strings.ContainsAny(str, "\r\n") {
			return nil, errors.New("an input is one line of text")
		}
		return set(str), nil
	case len(c.Path) == 2 && c.Path[0] == "secrets":
		if !stackSecretKey.MatchString(c.Path[1]) {
			return nil, errors.New("that is not a Secret key's name")
		}
		if c.Value == nil {
			return set(nil), nil
		}
		if !isStr || !credentialReference.MatchString(str) {
			return nil, errors.New(notAReference)
		}
		return set(str), nil
	case len(c.Path) == 3 && c.Path[0] == "needs":
		return checkNeedChange(d, c)
	}
	return nil, errors.New("that is not a setting this page changes; edit the setup file for it")
}

func checkNeedChange(d consoleStackDescription, c stackChange) ([]stackChange, error) {
	role, key := c.Path[1], c.Path[2]
	var need *consoleStackNeedV
	for i := range d.Needs {
		if d.Needs[i].Role == role {
			need = &d.Needs[i]
		}
	}
	if need == nil && !(key == "existing" && stackInputName.MatchString(role)) {
		return nil, fmt.Errorf("this stack has no need %q", role)
	}
	at := []string{"needs", role}
	str, isStr := c.Value.(string)
	switch key {
	case "existing":
		if c.Value == nil {
			return []stackChange{{c.Path, nil}}, nil
		}
		if !isStr || !credentialReference.MatchString(str) {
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
				if str == need.ProviderDefault {
					v = nil // the profile's own choice is not written
				}
				return []stackChange{{append(at, "existing"), nil}, {c.Path, v}}, nil
			}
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
		return nil, fmt.Errorf("this build does not know the overrides of need %q; edit the setup file for them", role)
	}
	return nil, fmt.Errorf("%s is not an override of need %q (overrides: %s)", key, role, strings.Join(names, ", "))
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
	return nil, fmt.Errorf("this build does not know how to check %s; edit the setup file for it", o.Name)
}

// reviewStack is the plan for one stack: what the file itself rules out,
// then what the engine says.
func (a *localConsole) reviewStack(ctx context.Context, f *consoleStackFile, e consoleStackEntry) (consoleStackPlan, error) {
	d := a.stacks.eng().Describe(ctx, f, e)
	var refusals []consoleStackRefusal
	refuse := func(problem, fix string) { refusals = append(refusals, consoleStackRefusal{problem, fix}) }
	where := fmt.Sprintf("%s:%d", e.File, e.Line)
	if e.Problem != "" {
		refuse("The stack's entry cannot be used as written.", e.Problem)
	}
	if e.Release == "" || e.Version == "" {
		refuse("The stack does not say which release and version to run.", "Set release and version at "+where+".")
	}
	if _, ok := f.Targets[e.Target]; !ok {
		fix := "Add a target under targets in the setup file, then choose it here."
		if len(f.Targets) > 0 {
			fix = "Choose one of the setup file's targets: " + strings.Join(sortedMapKeys(f.Targets), ", ") + "."
		}
		refuse(fmt.Sprintf("The stack's target %q is not in the setup file.", e.Target), fix)
	}
	for _, in := range d.Inputs {
		if in.Required && in.Value == "" {
			refuse("The input "+in.Name+" has no answer.", "Fill it in above. "+in.Help)
		}
	}
	for _, n := range d.Needs {
		if n.Problem != "" {
			refuse("The need "+n.Role+" cannot be supplied.", n.Problem)
		}
	}
	for _, s := range d.Secrets {
		if s.Problem != "" {
			refuse("The secret "+s.Key+" is not usable.", s.Problem)
		}
	}
	p, err := a.stacks.eng().Plan(ctx, f, e)
	if err != nil {
		return p, err
	}
	p.Stack = e.Name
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

// startRun records a run for the plan's stack, unless one is running.
func (s *consoleStacks) startRun(p consoleStackPlan) (*consoleStackRun, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.runs[p.Stack]; r != nil && r.State == "running" {
		return nil, false
	}
	r := &consoleStackRun{Stack: p.Stack, Plan: p.ID, State: "running", Started: time.Now().UTC()}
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
		d := a.stacks.eng().Describe(r.Context(), f, e)
		var edits []stackChange
		for _, c := range req.Changes {
			more, err := checkStackChange(f, d, c)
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
			return nil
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
			refuseJSON(w, http.StatusConflict, "Nothing to apply: the stack is already as the setup file says.")
			return
		case len(p.Irreversible) > 0 && !req.Understood:
			refuseJSON(w, http.StatusBadRequest, "Confirm that you have read what cannot be undone, then apply.")
			return
		}
		run, ok := a.stacks.startRun(p)
		if !ok {
			refuseJSON(w, http.StatusConflict, "This stack is being applied. Wait for it to finish.")
			return
		}
		ctx := a.run
		if ctx == nil {
			ctx = context.Background()
		}
		engine := a.stacks.eng()
		go func() {
			err := engine.Apply(ctx, f, e, func(step, state, detail string) { a.stacks.report(run, step, state, detail) })
			a.stacks.finish(run, err)
		}()
		writeLocalJSON(w, a.stacks.run(p.Stack))
	})
	mux.HandleFunc("GET /local/stacks/run", func(w http.ResponseWriter, r *http.Request) {
		writeLocalJSON(w, map[string]any{"run": a.stacks.run(r.URL.Query().Get("stack"))})
	})
}
