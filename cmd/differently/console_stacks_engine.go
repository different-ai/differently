package main

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/different-ai/differently/internal/chart"
)

// consoleStackEngine is everything the Stacks page asks of the code that
// deploys stacks: what a stack's entry means, what applying it would do, and
// doing it. The page and its routes know only this, so they work the same
// over the real commands and over the sample used to try the page.
type consoleStackEngine interface {
	// Describe says what the setup file leaves unsaid: the recipe chosen
	// for each need and why, the secrets and who reads them, and whether a
	// newer version exists. It changes nothing.
	Describe(ctx context.Context, f *consoleStackFile, e consoleStackEntry) consoleStackDescription
	// Plan says what applying the entry would do. It changes nothing.
	Plan(ctx context.Context, f *consoleStackFile, e consoleStackEntry) (consoleStackPlan, error)
	// Apply does what Plan said, reporting each step as it starts and ends.
	// A *consoleStackFailure says what to do and what is still running.
	Apply(ctx context.Context, f *consoleStackFile, e consoleStackEntry, p consoleStackPlan, report func(step, state, detail string)) error
}

// The steps of an apply, in the order they run.
var consoleStackSteps = []consoleStackStep{
	{ID: "cloud", Title: "Cloud resources"},
	{ID: "secrets", Title: "Secrets"},
	{ID: "snapshot", Title: "Database snapshot"},
	{ID: "migration", Title: "Migration"},
	{ID: "services", Title: "Services"},
	{ID: "health", Title: "Health"},
}

type consoleStackStep struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Skip says why the step does not run this time.
	Skip string `json:"skip,omitempty"`
}

type consoleStackDescription struct {
	// Sample marks made-up data: nothing it shows exists.
	Sample bool `json:"sample,omitempty"`
	// Note says what this build cannot tell about the stack.
	Note   string `json:"note,omitempty"`
	Status string `json:"status,omitempty"`
	// Chart is the stack's chart and its check against the chart contract.
	Chart    *consoleStackChart  `json:"chart,omitempty"`
	Profiles []string            `json:"profiles"`
	Parts    []consoleStackPart  `json:"parts,omitempty"`
	Inputs   []consoleStackInput `json:"inputs"`
	Needs    []consoleStackNeedV `json:"needs"`
	// Secrets are the keys of the one Secret the chart reads.
	Secrets []consoleStackSecret `json:"secrets"`
	// Problems are the planner's reasons the stack cannot be deployed as
	// written that belong to no need, input or key above.
	Problems []string            `json:"problems,omitempty"`
	Update   *consoleStackUpdate `json:"update,omitempty"`
	// Feed is the signed update feed the chart's description names, ""
	// when it names none.
	Feed string `json:"-"`
	// setup is what the stack's setup lines read of the chart.
	setup stackSetupFacts
}

// consoleStackChart is the chart a stack deploys and the six items of the
// chart contract as `differently chart check` reports them.
type consoleStackChart struct {
	Name    string                `json:"name,omitempty"`
	Version string                `json:"version,omitempty"`
	Met     bool                  `json:"met"`
	Items   []consoleContractItem `json:"items,omitempty"`
	// Check is the command that prints the same report.
	Check string `json:"check,omitempty"`
	// Problem is why the chart could not be found, pulled or checked.
	Problem string `json:"problem,omitempty"`
	// Fix is the sign-in that gives it, when a missing one is why: the
	// commands, a line each.
	Fix string `json:"fix,omitempty"`
}

type consoleContractItem struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	// Status is met, not met or not checked.
	Status   string   `json:"status"`
	Summary  string   `json:"summary,omitempty"`
	Problems []string `json:"problems,omitempty"`
	Notes    []string `json:"notes,omitempty"`
}

// consoleStackPart is one optional piece of the chart.
type consoleStackPart struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Requires    []string `json:"requires,omitempty"`
	// On says the stack has it; Written that the setup file names it (a
	// part another part requires is on without being written).
	On      bool `json:"on"`
	Written bool `json:"written"`
}

type consoleStackInput struct {
	Name     string `json:"name"`
	Value    string `json:"value"`
	Help     string `json:"help,omitempty"`
	Example  string `json:"example,omitempty"`
	Required bool   `json:"required,omitempty"`
}

// consoleStackNeedV is one need as shown: one line and one reason.
type consoleStackNeedV struct {
	Role    string `json:"role"`
	Type    string `json:"type,omitempty"`
	Version string `json:"version,omitempty"`
	// State is the planner's answer: provided, unused, blocked or missing.
	State string `json:"state,omitempty"`
	// How is what the planner chose: managed, container, existing or unused.
	How      string `json:"how,omitempty"`
	Optional bool   `json:"optional,omitempty"`
	// NoChoice says why this need offers nothing to choose.
	NoChoice string `json:"noChoice,omitempty"`
	// Provider is what supplies it: managed, container or a named provider.
	Provider string `json:"provider,omitempty"`
	// ProviderDefault is the profile's own choice, which is never written.
	ProviderDefault string   `json:"providerDefault,omitempty"`
	Providers       []string `json:"providers,omitempty"`
	Summary         string   `json:"summary"`
	Reason          string   `json:"reason,omitempty"`
	// Existing is the credential reference of an instance already run.
	Existing  string                 `json:"existing,omitempty"`
	Sandbox   map[string]string      `json:"sandbox,omitempty"`
	Bucket    *chart.Bucket          `json:"bucket,omitempty"`
	Overrides []consoleStackOverride `json:"overrides,omitempty"`
	Fixed     []consoleStackFixed    `json:"fixed,omitempty"`
	Problem   string                 `json:"problem,omitempty"`
}

// consoleStackOverride is one setting of a recipe a person may change.
type consoleStackOverride struct {
	Name    string `json:"name"`
	Type    string `json:"type"` // enum, integer, boolean, window
	Value   any    `json:"value"`
	Default any    `json:"default"`
	// Set says the setup file names it.
	Set    bool              `json:"set"`
	Values []consoleStackOpt `json:"values,omitempty"`
	Min    int               `json:"min,omitempty"`
	Max    int               `json:"max,omitempty"`
	Help   string            `json:"help,omitempty"`
	// Change says what changing it later does: online, restart or replace.
	Change string `json:"change,omitempty"`
	Costs  string `json:"costs,omitempty"`
}

type consoleStackOpt struct {
	Value string `json:"value"`
	Label string `json:"label,omitempty"`
}

type consoleStackFixed struct {
	Setting string `json:"setting"`
	Value   string `json:"value"`
	Why     string `json:"why"`
}

// consoleStackSecret says where one value comes from and who reads it. It
// has no field for the value.
type consoleStackSecret struct {
	Key string `json:"key"`
	// Source is need, generated, input, reference, unset or unused.
	Source string `json:"source"`
	From   string `json:"from"`
	// Help is what the chart's description says the key is.
	Help     string   `json:"help,omitempty"`
	Services []string `json:"services"`
	Optional bool     `json:"optional,omitempty"`
	Problem  string   `json:"problem,omitempty"`
}

type consoleStackUpdate struct {
	Version string `json:"version"`
	Note    string `json:"note,omitempty"`
}

type consoleStackRefusal struct {
	Problem string `json:"problem"`
	Fix     string `json:"fix"`
}

type consoleStackItem struct {
	What   string `json:"what"`
	Detail string `json:"detail,omitempty"`
	Billed bool   `json:"billed,omitempty"`
}

// consoleStackPlan is the review: what will happen, in plain words, with
// the engine's own output beside it.
type consoleStackPlan struct {
	item  *planned // executable steps from this specific review
	Stack string   `json:"stack"`
	// ID names this plan of this file; apply runs only the plan it is given.
	ID           string                `json:"id"`
	Sample       bool                  `json:"sample,omitempty"`
	Refusals     []consoleStackRefusal `json:"refusals"`
	New          []consoleStackItem    `json:"new"`
	Changes      []consoleStackItem    `json:"changes"`
	Restarts     []consoleStackItem    `json:"restarts"`
	Irreversible []string              `json:"irreversible"`
	// Images are what the stack deploys, each by the digest diff resolved.
	Images []stackImage `json:"images"`
	// Downtime is why applying stops the stack serving, from diff.
	Downtime []downtimeReason `json:"downtime"`
	// RunsOn is where diff says the stack runs.
	RunsOn string `json:"runsOn,omitempty"`
	// Deploys says, for a stack its repository deploys (ci), that it does
	// and what an apply from this machine is beside it.
	Deploys string `json:"deploys,omitempty"`
	// Review is the answer in a few plain lines, and the rest sorted for
	// details. Nil from an engine that reads no stack.
	Review *consoleStackReview `json:"review,omitempty"`
	Steps  []consoleStackStep  `json:"steps"`
	// Raw is what `differently diff` prints for this stack.
	Raw string `json:"raw"`
	// Command is the command that applies the same plan from a terminal.
	Command string `json:"command,omitempty"`
}

func (p consoleStackPlan) empty() bool {
	return len(p.New)+len(p.Changes)+len(p.Restarts) == 0
}

// consoleStackFailure is why an apply stopped.
type consoleStackFailure struct {
	Problem string
	Fix     string
	// StillRunning names what the failure left as it was.
	StillRunning []string
}

func (f *consoleStackFailure) Error() string { return f.Problem }

// writtenNeeds shows the needs the setup file names, for an engine that
// knows no recipes.
func writtenNeeds(e consoleStackEntry) []consoleStackNeedV {
	var out []consoleStackNeedV
	for _, role := range sortedMapKeys(e.Needs) {
		n := e.Needs[role]
		v := consoleStackNeedV{Role: role, Provider: n.Provider}
		switch {
		case n.Existing != "":
			v.Summary, v.Existing = "One you already run", shownReference(n.Existing)
			if v.Existing == "" {
				v.Problem = "existing is not a credential reference. Write env:NAME or file:/path, never the address itself."
			}
		case n.Provider != "":
			v.Summary = "Provider " + n.Provider
		default:
			v.Summary = "The profile's recipe"
		}
		for _, k := range sortedMapKeys(n.Overrides) {
			v.Overrides = append(v.Overrides, consoleStackOverride{Name: k, Type: "written", Value: n.Overrides[k], Set: true})
		}
		out = append(out, v)
	}
	return out
}

// shownReference returns s when it is a credential reference and nothing
// otherwise: a value pasted where a reference belongs must not reach a page.
func shownReference(s string) string {
	if chart.IsReference(s) && !strings.ContainsAny(s, " \t\r\n") {
		return s
	}
	return ""
}

func writtenSecrets(e consoleStackEntry) []consoleStackSecret {
	out := []consoleStackSecret{}
	for _, k := range sortedMapKeys(e.Secrets) {
		s := consoleStackSecret{Key: k, Source: "reference", From: shownReference(e.Secrets[k]), Services: []string{}}
		if s.From == "" {
			s.Problem = "Not a credential reference. Replace it with env:NAME or file:/path."
		}
		out = append(out, s)
	}
	return out
}

func writtenInputs(e consoleStackEntry) []consoleStackInput {
	out := []consoleStackInput{}
	for _, k := range sortedMapKeys(e.Inputs) {
		out = append(out, consoleStackInput{Name: k, Value: e.Inputs[k]})
	}
	return out
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

var consoleStackProfiles = []string{"evaluation", "small", "production"}

// sampleStackEngine makes up a cloud so the page can be tried and tested:
// it reads the real setup file, answers with plausible recipes and remembers
// what it "applied", in memory only. Nothing it names exists. It is chosen
// with DIFFERENTLY_STACKS_ENGINE=sample.
type sampleStackEngine struct {
	// Pause is how long each step takes.
	Pause time.Duration
	// FailAt names a step to stop at, for tests.
	FailAt string

	mu      sync.Mutex
	applied map[string]sampleApplied
}

type sampleApplied struct {
	version string
	needs   map[string]string // role → its resolved line
}

type sampleRecipe struct {
	typ, version string
	product      map[string]string // cloud → the product's name
	reason       string
	port         string
	data         bool // holds data: backups, storage, deletion protection
}

var sampleRecipes = map[string]sampleRecipe{
	"database": {typ: "mysql", version: "8.4", port: "3306", data: true,
		product: map[string]string{"aws": "Amazon RDS for MySQL", "gcp": "Cloud SQL for MySQL", "azure": "Azure Database for MySQL flexible server"},
		reason:  "Plain MySQL with the provider's backups, patching and failover."},
	"cache": {typ: "redis", version: "8", port: "6379",
		product: map[string]string{"aws": "Amazon ElastiCache for Valkey", "gcp": "Memorystore for Valkey", "azure": "Azure Managed Redis"},
		reason:  "It speaks the Redis protocol and is the provider's default for new caches."},
}

var sampleSizes = []consoleStackOpt{{"small", "2 vCPU, 4 GB"}, {"medium", "2 vCPU, 8 GB"}, {"large", "4 vCPU, 16 GB"}}

var sampleProfiles = map[string]map[string]any{
	"evaluation": {"size": "small", "storageGiB": 20, "backupDays": 1, "highAvailability": false, "deletionProtection": false},
	"small":      {"size": "small", "storageGiB": 20, "backupDays": 7, "highAvailability": false, "deletionProtection": true},
	"production": {"size": "medium", "storageGiB": 50, "backupDays": 14, "highAvailability": true, "deletionProtection": true},
}

func sampleOverrides(r sampleRecipe, profile string, written map[string]any) []consoleStackOverride {
	def := sampleProfiles[profile]
	all := []consoleStackOverride{
		{Name: "size", Type: "enum", Values: sampleSizes, Help: "Memory and CPU of the server.", Change: "restart"},
		{Name: "storageGiB", Type: "integer", Min: 20, Max: 1000, Help: "Disk for the data. It only grows.", Change: "online"},
		{Name: "backupDays", Type: "integer", Min: 1, Max: 35, Help: "How long each daily backup is kept.", Change: "online"},
		{Name: "highAvailability", Type: "boolean", Help: "A standby in a second zone that takes over by itself.", Change: "online", Costs: "about twice the server price"},
		{Name: "deletionProtection", Type: "boolean", Help: "Refuse to delete the server until this is turned off.", Change: "online"},
	}
	var out []consoleStackOverride
	for _, o := range all {
		if !r.data && (o.Name == "storageGiB" || o.Name == "backupDays" || o.Name == "deletionProtection") {
			continue
		}
		o.Default, o.Value = def[o.Name], def[o.Name]
		if v, ok := written[o.Name]; ok {
			o.Value, o.Set = v, true
		}
		out = append(out, o)
	}
	return out
}

func sampleLine(product, version string, r sampleRecipe, o []consoleStackOverride) string {
	parts := []string{product + " " + version}
	for _, x := range o {
		switch x.Name {
		case "size":
			for _, s := range sampleSizes {
				if s.Value == fmt.Sprint(x.Value) {
					parts = append(parts, s.Label)
				}
			}
		case "storageGiB":
			parts = append(parts, fmt.Sprint(x.Value)+" GiB")
		case "highAvailability":
			if x.Value == true {
				parts = append(parts, "standby in a second zone")
			} else {
				parts = append(parts, "one zone")
			}
		case "backupDays":
			parts = append(parts, "backups kept "+fmt.Sprint(x.Value)+" days")
		}
	}
	return strings.Join(parts, ", ")
}

func (s *sampleStackEngine) needs(f *consoleStackFile, e consoleStackEntry) []consoleStackNeedV {
	profile := e.Profile
	if _, ok := sampleProfiles[profile]; !ok {
		profile = "small"
	}
	cloud := f.Targets[e.Target].Cloud
	var out []consoleStackNeedV
	for _, role := range []string{"database", "cache"} {
		r, written := sampleRecipes[role], e.Needs[role]
		v := consoleStackNeedV{Role: role, Type: r.typ, Providers: []string{"managed", "container"}}
		v.ProviderDefault = "managed"
		if profile == "evaluation" {
			v.ProviderDefault = "container"
		}
		v.Provider = written.Provider
		if v.Provider == "" {
			v.Provider = v.ProviderDefault
		}
		switch {
		case written.Existing != "":
			v.Existing = shownReference(written.Existing)
			v.Summary = "One you already run. Differently creates nothing and checks that it answers as " + r.typ + " " + r.version + "."
			v.Provider = ""
			if v.Existing == "" {
				v.Problem = "existing is not a credential reference. Write env:NAME, file:/path or secret:NAME, never the address itself."
			}
		case v.Provider == "container":
			v.Summary = fmt.Sprintf("A %s %s container in the cluster, beside the services", r.typ, r.version)
			v.Reason = "Nothing to pay for and nothing to wait for. It has no backups."
			if r.data && profile != "evaluation" {
				v.Problem = "A database in a container has no backups, so only the evaluation profile may use it. Choose managed, or one you already run."
			}
		case r.product[cloud] == "":
			v.Summary = "No recipe"
			v.Problem = fmt.Sprintf("No %s recipe for target %q. Choose a target on AWS, Google Cloud or Azure, or use one you already run.", r.typ, e.Target)
		default:
			v.Overrides = sampleOverrides(r, profile, written.Overrides)
			v.Summary = sampleLine(r.product[cloud], r.version, r, v.Overrides)
			v.Reason = r.reason
			v.Fixed = []consoleStackFixed{
				{"Network", "private only; port " + r.port + " from the cluster's nodes", "A database with a public address is the commonest way to lose one."},
				{"Encryption", "at rest with the provider's key; TLS required", "Neither can be added later without replacing the server."},
			}
		}
		out = append(out, v)
	}
	return out
}

func (s *sampleStackEngine) Describe(_ context.Context, f *consoleStackFile, e consoleStackEntry) consoleStackDescription {
	d := consoleStackDescription{Sample: true, Profiles: consoleStackProfiles, Needs: s.needs(f, e), Status: "Not deployed"}
	for _, in := range []consoleStackInput{
		{Name: "address", Help: "The address people will open it at, such as openwork.acme.com.", Required: true},
		{Name: "adminEmail", Help: "The email address of the first administrator.", Required: true},
	} {
		in.Value = e.Inputs[in.Name]
		d.Inputs = append(d.Inputs, in)
	}
	for _, k := range sortedMapKeys(e.Inputs) {
		if k != "address" && k != "adminEmail" {
			d.Inputs = append(d.Inputs, consoleStackInput{Name: k, Value: e.Inputs[k]})
		}
	}
	d.Secrets = []consoleStackSecret{
		{Key: "DATABASE_URL", Source: "need", From: "the database need", Services: []string{"api"}},
		{Key: "DATABASE_REDIS_URL", Source: "need", From: "the cache need", Services: []string{"api"}},
		{Key: "BETTER_AUTH_SECRET", Source: "generated", From: "generated by Differently on the first apply, kept in the cluster", Services: []string{"api", "web"}},
		{Key: "SMTP_PASS", Source: "unset", From: "not set", Services: []string{"api"}, Optional: true},
	}
	known := map[string]bool{}
	for i := range d.Secrets {
		known[d.Secrets[i].Key] = true
	}
	for _, w := range writtenSecrets(e) {
		if !known[w.Key] {
			d.Secrets = append(d.Secrets, w)
			continue
		}
		for i := range d.Secrets {
			if d.Secrets[i].Key == w.Key {
				d.Secrets[i].Source, d.Secrets[i].From, d.Secrets[i].Problem = w.Source, w.From, w.Problem
			}
		}
	}
	s.mu.Lock()
	was, ok := s.applied[e.Name]
	s.mu.Unlock()
	if ok {
		d.Status = "Running " + was.version
		if next := nextPatch(was.version); next != "" && was.version == e.Version {
			d.Update = &consoleStackUpdate{Version: next, Note: "A newer version of this release is published."}
		}
	}
	return d
}

// nextPatch is v with its last number raised, or "" when v has none.
func nextPatch(v string) string {
	i := strings.LastIndex(v, ".")
	n, err := strconv.Atoi(v[i+1:])
	if i < 0 || err != nil {
		return ""
	}
	return v[:i+1] + strconv.Itoa(n+1)
}

// sampleRefusals are what the made-up engine rules out before it plans.
func (s *sampleStackEngine) sampleRefusals(ctx context.Context, f *consoleStackFile, e consoleStackEntry) []consoleStackRefusal {
	d := s.Describe(ctx, f, e)
	var refusals []consoleStackRefusal
	refuse := func(problem, fix string) { refusals = append(refusals, consoleStackRefusal{problem, fix}) }
	where := fmt.Sprintf("%s:%d", e.File, e.Line)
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
	for _, x := range d.Secrets {
		if x.Problem != "" {
			refuse("The secret "+x.Key+" is not usable.", x.Problem)
		}
	}
	return refusals
}

func (s *sampleStackEngine) Plan(ctx context.Context, f *consoleStackFile, e consoleStackEntry) (consoleStackPlan, error) {
	p := consoleStackPlan{Stack: e.Name, Sample: true, Refusals: s.sampleRefusals(ctx, f, e)}
	s.mu.Lock()
	was, deployed := s.applied[e.Name]
	s.mu.Unlock()
	var raw []string
	versionChanged := deployed && was.version != e.Version
	for _, n := range s.needs(f, e) {
		if n.Problem != "" {
			continue // the review refuses it, with the fix
		}
		before, had := was.needs[n.Role]
		switch {
		case !had && n.Existing == "" && n.Provider == "managed":
			p.New = append(p.New,
				consoleStackItem{What: n.Summary, Detail: "need " + n.Role, Billed: true},
				consoleStackItem{What: "A private network path from the cluster to it", Detail: "need " + n.Role})
			raw = append(raw, "+ "+n.Type+"."+n.Role, "+ network."+n.Role)
			if n.Type == "mysql" {
				p.Irreversible = append(p.Irreversible, "The database's storage only grows. It can never be made smaller.",
					"Encryption at rest is set when the database is created.")
			}
		case !had:
			p.New = append(p.New, consoleStackItem{What: n.Summary, Detail: "need " + n.Role})
			raw = append(raw, "+ "+n.Type+"."+n.Role)
		case before != n.Summary:
			p.Changes = append(p.Changes, consoleStackItem{What: "Need " + n.Role, Detail: "Was " + before + ", now " + n.Summary})
			raw = append(raw, "~ "+n.Type+"."+n.Role)
		}
	}
	steps := append([]consoleStackStep(nil), consoleStackSteps...)
	switch {
	case !deployed:
		p.New = append(p.New, consoleStackItem{What: "One Secret in the cluster holding the keys listed under Secrets", Detail: "written by this apply"},
			consoleStackItem{What: "The services api and web, version " + e.Version, Detail: "release " + e.Release})
		raw = append(raw, "+ secret."+e.Name, "+ release."+e.Name+" "+e.Version)
		steps[2].Skip, steps[3].Skip = "This is the first apply, so there is no data to snapshot.", "This is the first apply, so the release creates its own tables."
	case versionChanged:
		p.Changes = append(p.Changes, consoleStackItem{What: "Version", Detail: "From " + was.version + " to " + e.Version})
		p.Restarts = append(p.Restarts, consoleStackItem{What: "api and web", Detail: "Stopped while the migration runs, then started on " + e.Version + "."})
		p.Irreversible = append(p.Irreversible, "The migration cannot be reversed. To go back, restore the snapshot taken first into a new database.")
		raw = append(raw, "~ release."+e.Name+" "+was.version+" -> "+e.Version)
	default:
		steps[2].Skip, steps[3].Skip = "The version is unchanged.", "The version is unchanged."
		if len(p.Changes) == 0 {
			steps[4].Skip = "Nothing the services read has changed."
		} else {
			p.Restarts = append(p.Restarts, consoleStackItem{What: "The changed need's server", Detail: "A size change restarts it once."})
		}
	}
	if p.empty() && len(p.Refusals) == 0 {
		for i := range steps {
			steps[i].Skip = "Nothing to do."
		}
	}
	p.Steps = steps
	if len(raw) == 0 {
		raw = []string{"No changes."}
	}
	p.Raw = "# sample engine: nothing below exists\n" + strings.Join(raw, "\n") + "\n"
	return p, nil
}

func (s *sampleStackEngine) Apply(ctx context.Context, f *consoleStackFile, e consoleStackEntry, p consoleStackPlan, report func(step, state, detail string)) error {
	done := map[string]string{
		"cloud": "Created or already as reviewed.", "secrets": "One Secret written.", "snapshot": "Snapshot taken.",
		"migration": "Migration finished.", "services": "Running " + e.Version + ".", "health": "Every service answers.",
	}
	for _, st := range p.Steps {
		if st.Skip != "" {
			continue
		}
		report(st.ID, "running", "")
		select {
		case <-ctx.Done():
			return &consoleStackFailure{Problem: "The local console stopped before this step finished.", Fix: "Open the console and review again. It shows what is left."}
		case <-time.After(s.Pause):
		}
		if st.ID == s.FailAt {
			fail := &consoleStackFailure{Problem: "The " + strings.ToLower(st.Title) + " step failed (sample).", Fix: "Fix what it names, then review and apply again. The steps already done are not repeated."}
			s.mu.Lock()
			if was, ok := s.applied[e.Name]; ok {
				fail.StillRunning = []string{"api and web on " + was.version + ", as before"}
			}
			s.mu.Unlock()
			return fail
		}
		report(st.ID, "done", done[st.ID])
	}
	now := sampleApplied{version: e.Version, needs: map[string]string{}}
	for _, n := range s.needs(f, e) {
		now.needs[n.Role] = n.Summary
	}
	s.mu.Lock()
	if s.applied == nil {
		s.applied = map[string]sampleApplied{}
	}
	s.applied[e.Name] = now
	s.mu.Unlock()
	return nil
}
