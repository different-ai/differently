package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/cloudrun"
	"github.com/different-ai/differently/internal/platform/containerapps"
	"github.com/different-ai/differently/internal/platform/ecs"
	"github.com/different-ai/differently/pkg/client"
)

// chartStackEngine is the Stacks page over the code `differently diff` and
// `differently apply` run. It has no rule of its own: the chart is found and
// pulled by stackChart, checked by chart.Check, planned by the description's
// Plan and stackProblems, reviewed by planStacks and printed by printPlan,
// and applied by the planned item's own steps. So the page cannot say one
// thing and the commands another.
type chartStackEngine struct {
	mu sync.Mutex
	// checks keeps a chart's contract check until a file of the chart
	// changes: a check renders the chart with Helm several times.
	checks map[string]*chart.Report
	// tasks keeps what ECS would run for a stack (ecsTasks) until its
	// chart or its entry changes.
	tasks map[string]*ecs.Translation
	// runs and apps keep what Cloud Run (cloudRunSizes) and Container Apps
	// (containerAppsSizes) would run for a stack the same way.
	runs   map[string][]cloudrun.Service
	apps   map[string][]containerapps.AppSize
	client func() *client.Client
	// applying is held while one stack is applied.
	applying sync.Mutex
	// progress is where apply's own lines arrive while a stack is applied.
	progress *stackProgressLines
}

// stackProgressLines receives what apply says as it works and hands each
// line to whoever is listening. The console command points stackProgress at
// one (beside the terminal) when it starts.
type stackProgressLines struct {
	mu     sync.Mutex
	listen func(line string)
	rest   []byte
}

func (p *stackProgressLines) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rest = append(p.rest, b...)
	for {
		i := bytes.IndexByte(p.rest, '\n')
		if i < 0 {
			break
		}
		line := strings.TrimSpace(string(p.rest[:i]))
		p.rest = p.rest[i+1:]
		if line != "" && p.listen != nil {
			p.listen(line)
		}
	}
	return len(b), nil
}

func (p *stackProgressLines) to(listen func(string)) {
	p.mu.Lock()
	p.listen = listen
	p.mu.Unlock()
}

// stackChartRead is a stack's chart as the commands read it.
type stackChartRead struct {
	root   string // the setup file's folder
	dir    string
	report *chart.Report
	// desc is the chart's description, nil when it does not read or is not
	// valid: nothing can be planned from it then.
	desc *chart.Description
	// problem is why the chart could not be found, pulled or checked;
	// fix is the sign-in that gives it, when a missing one is why.
	problem, fix string
}

// fail says why the chart could not be read: a sign-in's problem apart
// from the commands that give it.
func (r *stackChartRead) fail(err error) {
	r.problem = err.Error()
	if signIn := asSignIn(err); signIn != nil {
		r.problem, r.fix = signIn.Problem, consoleSignInFix(signIn)
	}
}

// chartFingerprint names the chart's files as they are now, so a chart
// being worked on is checked again when one of them changes.
func chartFingerprint(dir, description string) string {
	h := sha256.New()
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			fmt.Fprintf(h, "%s %d %d\n", path, info.Size(), info.ModTime().UnixNano())
		}
		return nil
	})
	if description != "" {
		if info, err := os.Stat(description); err == nil {
			fmt.Fprintf(h, "%s %d %d\n", description, info.Size(), info.ModTime().UnixNano())
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// read finds the stack's chart and checks it against the contract, as
// readStack does before it looks at a cluster.
func (c *chartStackEngine) read(ctx context.Context, f *consoleStackFile, e consoleStackEntry) stackChartRead {
	r := stackChartRead{root: filepath.Dir(manifest.RootFile(f.Root))}
	s := e.Stack
	if s.Release == "" {
		r.problem = "The stack names no chart. Set release: an oci:// address with a version, or a chart's folder beside the setup file."
		return r
	}
	description := ""
	if s.Description != "" {
		description = beside(r.root, s.Description)
	}
	var err error
	if chart.IsRange(s.Version) && strings.HasPrefix(s.Release, "oci://") {
		if s.Version, err = consoleRangeVersion(ctx, e.Name, s); err != nil {
			r.fail(err)
			if description != "" {
				r.desc = descriptionAlone(description, "")
			}
			return r
		}
	}
	if r.dir, err = stackChart(ctx, f.Root, r.root, e.Name, s); err != nil {
		r.fail(err)
		// A description beside the setup file still says what the
		// application needs, whether or not its chart can be pulled.
		if description != "" {
			r.desc = descriptionAlone(description, s.Version)
		}
		return r
	}
	if _, err := toolLook("helm"); err != nil {
		r.problem = "helm is not installed, so the chart was not checked against the contract and cannot be deployed. The form below is built from the chart's description alone."
		path := description
		if path == "" {
			path = filepath.Join(r.dir, chart.DescriptionFile)
		}
		r.desc = descriptionAlone(path, s.Version)
		return r
	}
	// Checked for this stack, as diff and apply check it: where it can run
	// is judged with its own profile and parts (Report.StackFit), not with
	// every part the chart has. One check is kept for each.
	parts := slices.Clone(s.Parts)
	slices.Sort(parts)
	key := r.dir + "\n" + description + "\n" + chartFingerprint(r.dir, description) + "\n" + s.Profile + "\n" + strings.Join(parts, ",")
	c.mu.Lock()
	r.report = c.checks[key]
	c.mu.Unlock()
	if r.report == nil {
		report, err := chartCheck(ctx, chart.Options{Dir: r.dir, Description: description, Render: chartRender,
			Stack: &chart.Selection{Profile: s.Profile, Parts: s.Parts}})
		if err != nil {
			r.problem = err.Error()
			return r
		}
		r.report = report
		c.mu.Lock()
		if c.checks == nil {
			c.checks = map[string]*chart.Report{}
		}
		c.checks[key] = report
		c.mu.Unlock()
	}
	// The description is planned from only when the check found nothing
	// wrong with it: item 6 is the description itself.
	for _, it := range r.report.Items {
		if it.Number == 6 && it.Status == chart.NotMet {
			return r
		}
	}
	if r.report.Description == "" {
		return r
	}
	b, err := os.ReadFile(r.report.Description)
	if err != nil {
		r.problem = err.Error()
		return r
	}
	if r.desc, err = chart.Parse(b); err != nil {
		r.desc, r.problem = nil, err.Error()
	}
	return r
}

// partsOff are the parts the stack turns on that keep it off platform n,
// by name: nil when it runs there, when it turns none on, or when its
// profile alone cannot run there, which is the chart's doing and no part's.
// With one part on, that is the one. With several, each is checked alone,
// and all are named when no single one is the reason.
func (c *chartStackEngine) partsOff(ctx context.Context, f *consoleStackFile, e consoleStackEntry, r stackChartRead, n platform.Name) []string {
	if r.report == nil || r.report.StackRender == "" || r.report.StackFit(n).Runs {
		return nil
	}
	// The stack's render is labelled with its profile and the parts on,
	// those a part requires included (chart.Check).
	base, list, _ := strings.Cut(r.report.StackRender, " and parts ")
	if list == "" {
		return nil
	}
	if alone := r.report.Portable[base]; alone == nil || !alone.Fit(n).Runs {
		return nil
	}
	parts := strings.Split(list, ", ")
	if len(parts) == 1 {
		return parts
	}
	var out []string
	for _, part := range parts {
		one := e
		one.Stack.Parts = []string{part}
		if alone := c.read(ctx, f, one); alone.report != nil && alone.report.StackRender != "" && !alone.report.StackFit(n).Runs {
			out = append(out, part)
		}
	}
	if len(out) == 0 {
		return parts
	}
	return out
}

// leavesPlatform is why the stack, written as after, could no longer run
// where it runs now, "" when it still can or when the change is not to its
// profile or parts. A stack on a container service keeps to parts that
// service can run: turning one on that it cannot would move a running
// stack to a cluster, or leave it refused, as a side effect of a tick.
func (c *chartStackEngine) leavesPlatform(ctx context.Context, f *consoleStackFile, e consoleStackEntry, after chart.Stack) string {
	on := e.on()
	same := func(a, b []string) bool {
		a, b = slices.Clone(a), slices.Clone(b)
		slices.Sort(a)
		slices.Sort(b)
		return slices.Equal(a, b)
	}
	if on == platform.Cluster || (after.Profile == e.Stack.Profile && same(after.Parts, e.Stack.Parts)) {
		return ""
	}
	// A stack that could not run there before the change is diff's to
	// refuse, and the page shows it: nothing here stops its repair.
	if before := c.read(ctx, f, e); before.report == nil || !before.report.StackFit(on).Runs {
		return ""
	}
	changed := e
	changed.Stack.Profile, changed.Stack.Parts = after.Profile, after.Parts
	r := c.read(ctx, f, changed)
	if r.report == nil || r.report.StackRender == "" || r.report.StackFit(on).Runs {
		return ""
	}
	why := strings.Join(r.report.StackFit(on).Reasons, "; ")
	if parts := c.partsOff(ctx, f, changed, r, on); len(parts) > 0 {
		return fmt.Sprintf("%s, and it runs on %s, because %s. To turn %s on, first choose the target's Kubernetes cluster under \"Run it on\"",
			partsKeepOnACluster(parts), on.Title(), why, map[bool]string{true: "it", false: "them"}[len(parts) == 1])
	}
	return fmt.Sprintf("with the %s profile the stack cannot run on %s, where it runs, because %s. To choose it, first choose the target's Kubernetes cluster under \"Run it on\"", after.Profile, on.Title(), why)
}

// partsKeepOnACluster says that the parts named keep the stack on a
// cluster, in the words the place card and a refused change share.
func partsKeepOnACluster(parts []string) string {
	if len(parts) == 1 {
		return "the " + parts[0] + " part keeps this stack on a cluster"
	}
	return "the " + andList(parts) + " parts keep this stack on a cluster"
}

// descriptionAlone reads a description without its chart, for the form
// alone; nil when it does not read or is not valid.
func descriptionAlone(path, version string) *chart.Description {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return validDescription(b, version)
}

func validDescription(b []byte, version string) *chart.Description {
	d, err := chart.Parse(b)
	if err != nil || len(d.Validate(version)) > 0 {
		return nil
	}
	return d
}

// problemAbout splits a planner's problem into what it is about and the
// words: "needs.database.existing: give a reference" is about
// needs.database.existing.
func problemAbout(problem string) (about, words string) {
	about, words, ok := strings.Cut(problem, ": ")
	if !ok || strings.ContainsAny(about, " \t") {
		return "", problem
	}
	return about, words
}

// within reports whether about is path or something under it.
func within(about, path string) bool {
	return about == path || strings.HasPrefix(about, path+".")
}

func needsProblem(err error) string {
	var r *needs.Refusal
	if errors.As(err, &r) {
		return strings.TrimSpace(r.Message + " " + r.Fix)
	}
	return err.Error()
}

// resolveManaged is the recipe a managed need comes to, from internal/needs
// alone: no tool runs and no cloud is read. settings are the stack's own for
// the need; nil is the profile alone.
func resolveManaged(f *consoleStackFile, e consoleStackEntry, n chart.NeedUse, settings *chart.StackNeed) (needs.ResolvedNeed, error) {
	t := f.Targets[e.Stack.Target]
	return resolveManagedOn(f.Installation, e.Name, e.Stack, needs.Target{Name: t.Name, Cloud: t.Cloud, Account: t.Account, Location: t.Location}, n, settings)
}

// The states of a need on the page.
const (
	needProvided = "provided" // something supplies it; the summary says what
	needUnused   = "unused"   // optional, and this stack does without
	needBlocked  = "blocked"  // cannot be supplied as written; the problem says why
	needMissing  = "missing"  // only the person installing can supply it, and has not
)

// needView is one need as the planner answered it.
func needView(f *consoleStackFile, e consoleStackEntry, d *chart.Description, def chart.Need, n chart.NeedUse, problems []string) consoleStackNeedV {
	what := strings.TrimSpace(n.Type + " " + n.Version)
	v := consoleStackNeedV{Role: n.Name, Type: n.Type, Version: n.Version, How: n.How, Optional: def.Optional, State: needProvided, Problem: strings.Join(problems, " ")}
	switch n.Type {
	case "sandboxes":
		v.Sandbox = map[string]string{"organization": n.Settings.Organization, "project": n.Settings.Project, "template": n.Settings.Template}
		if validSandboxAddress(n.Settings.URL) {
			v.Sandbox["url"] = n.Settings.URL
		}
	default:
		v.Providers = []string{chart.Managed}
		// A container runs beside the application on its cluster only.
		if chart.CanRunInCluster(n.Type) && e.on() == platform.Cluster {
			v.Providers = append(v.Providers, chart.Container)
		}
		// The profile's own choice: what the planner answers for this need
		// with nothing written about it.
		plain := e.Stack
		plain.Needs = map[string]chart.StackNeed{}
		for name, other := range e.Stack.Needs {
			plain.Needs[name] = other
		}
		plain.Needs[n.Name] = chart.StackNeed{}
		for _, p := range d.Plan(e.Name, plain, e.on()).Needs {
			if p.Name == n.Name {
				v.ProviderDefault = p.How
			}
		}
	}
	switch n.How {
	case chart.Unused:
		v.State = needUnused
		v.Summary = "Not used. It is optional, and this stack does without it."
	case chart.Existing:
		if n.Bucket != nil {
			v.Summary = "An existing S3-compatible bucket"
			if len(n.Bucket.Problems()) == 0 {
				v.Bucket = n.Bucket
				v.Summary = "Existing bucket " + n.Bucket.Bucket + " at " + n.Bucket.Endpoint
			}
			break
		}
		v.Existing = shownReference(n.Existing)
		v.Summary = fmt.Sprintf("Your own %s. Its connection is read from the reference; Differently creates nothing.", what)
	case chart.Container:
		v.Provider = chart.Container
		v.Summary = fmt.Sprintf("%s in a container Differently runs in the cluster, for trying the application out, with one pod and no backups.", what)
		if def.Bundled != nil {
			v.Reason = "The chart's own bundled copy stays switched off, so the connection is one Differently knows and writes into the Secret."
		}
	case chart.Provided:
		v.Summary = "Sandboxes from this installation"
	case chart.Managed:
		v.Provider = chart.Managed
		v.Summary = "The cloud's own " + what
		if v.NoChoice != "" {
			break
		}
		got, err := resolveManaged(f, e, n, &n.Settings)
		plain, plainErr := resolveManaged(f, e, n, nil)
		if err != nil {
			// What `differently diff` answers under "needs:" for this stack.
			v.Problem = strings.TrimSpace(v.Problem + " " + needsProblem(err))
			got = plain
			if plainErr != nil {
				break
			}
		} else {
			v.Summary, v.Reason = got.Summary, got.Reason
		}
		set := map[string]bool{}
		for _, name := range got.Overridden {
			set[name] = true
		}
		for _, o := range got.Overrides {
			x := consoleStackOverride{Name: o.Name, Type: o.Kind, Value: got.Values[o.Name], Default: plain.Values[o.Name], Set: set[o.Name],
				Min: o.Min, Max: o.Max, Help: o.Help, Change: string(o.Change)}
			if o.GrowOnly {
				x.Help = strings.TrimSpace(x.Help + " It can only grow.")
			}
			for _, val := range o.Values {
				x.Values = append(x.Values, consoleStackOpt{Value: val, Label: o.Classes[val]})
			}
			v.Overrides = append(v.Overrides, x)
		}
		for _, fx := range got.Fixed {
			v.Fixed = append(v.Fixed, consoleStackFixed{Setting: fx.Setting, Value: fx.Value, Why: fx.Why})
		}
	}
	if v.Problem != "" {
		v.State = needBlocked
		// A type with no container and no recipe here waits for the person's own.
		if n.How == chart.Container && !chart.CanRunInCluster(n.Type) {
			v.State = needMissing
		}
	}
	return v
}

var profileOrder = map[string]int{"evaluation": 0, "small": 1, "production": 2}

// Describe builds the page's form from the chart's own description and
// fills it with the planner's answers. It reads no cluster and no cloud.
func (c *chartStackEngine) Describe(ctx context.Context, f *consoleStackFile, e consoleStackEntry) consoleStackDescription {
	out := consoleStackDescription{Profiles: consoleStackProfiles, Inputs: writtenInputs(e), Needs: writtenNeeds(e), Secrets: writtenSecrets(e)}
	if e.Problem != "" {
		return out
	}
	r := c.read(ctx, f, e)
	out.Chart = &consoleStackChart{Problem: r.problem, Fix: r.fix}
	if r.report != nil {
		out.Chart.Name, out.Chart.Version, out.Chart.Met = r.report.Chart, r.report.Version, r.report.Met
		for _, it := range r.report.Items {
			out.Chart.Items = append(out.Chart.Items, consoleContractItem{Number: it.Number, Title: it.Title, Status: it.Status, Summary: it.Summary, Problems: it.Problems, Notes: it.Notes})
		}
		out.Chart.Check = "differently chart check " + r.dir
		if e.Stack.Description != "" {
			out.Chart.Check += " --description " + beside(r.root, e.Stack.Description)
		}
		if practiceRun != nil {
			// A terminal runs the real tools: no command is offered in practice.
			out.Chart.Check = ""
		}
	}
	out.setup.report = r.report
	// The parts that keep the stack off its cloud's container service.
	if service := platform.Service(f.Targets[e.Stack.Target].Cloud); service != "" {
		out.setup.partsOff = c.partsOff(ctx, f, e, r, service)
	}
	d := r.desc
	if d == nil {
		out.Note = "The chart's description could not be read, so this shows only what the setup file says. The needs, the questions and the Secret keys appear once the chart and its stack.yaml can be read."
		return out
	}
	if len(d.Update.Keys) > 0 {
		out.Feed = d.Update.Feed
	}
	dep := d.Plan(e.Name, e.Stack, e.on())
	problems, _ := stackProblems(dep, e.Stack, r.root)
	eff := d.With(dep.Parts)
	out.setup.read, out.setup.profile, out.setup.serviceAccount, out.setup.parts = true, dep.Profile, dep.ServiceAccount, dep.Parts
	out.setup.grants, out.setup.identity, out.setup.identityProblem = stackIdentityFacts(f, e, dep)

	if len(d.Profiles) > 0 {
		out.Profiles = sortedMapKeys(d.Profiles)
		slices.SortStableFunc(out.Profiles, func(a, b string) int {
			ia, oka := profileOrder[a]
			ib, okb := profileOrder[b]
			if oka && okb {
				return ia - ib
			}
			return strings.Compare(a, b)
		})
	}
	for _, name := range sortedMapKeys(d.Parts) {
		p := d.Parts[name]
		out.Parts = append(out.Parts, consoleStackPart{Name: name, Description: p.Description, Requires: p.Requires,
			On: slices.Contains(dep.Parts, name), Written: slices.Contains(e.Stack.Parts, name)})
	}

	// Each problem goes beside what it is about; the rest are listed.
	about := func(path string) (found []string) {
		for _, p := range problems {
			if a, words := problemAbout(p); a != "" && within(a, path) {
				found = append(found, words)
			}
		}
		return found
	}
	placed := map[string]bool{}

	out.Inputs = []consoleStackInput{}
	for _, name := range sortedMapKeys(eff.Inputs) {
		in := eff.Inputs[name]
		out.Inputs = append(out.Inputs, consoleStackInput{Name: name, Value: e.Stack.Inputs[name], Help: in.Description, Example: in.Example, Required: !in.Optional})
		// An unanswered input's problem is its own description, shown as help.
		placed["inputs."+name] = true
	}
	out.Needs = nil
	for _, n := range dep.Needs {
		out.Needs = append(out.Needs, needView(f, e, d, eff.Needs[n.Name], n, about("needs."+n.Name)))
		placed["needs."+n.Name] = true
	}
	out.Secrets = []consoleStackSecret{}
	for _, secret := range dep.AllSecrets() {
		sources := eff.Secret.Keys
		if secret.ID != "" {
			sources = eff.Secrets[secret.ID].Keys
		}
		for _, k := range secret.Keys {
			src := sources[k.Key]
			s := consoleStackSecret{Key: k.Key, Services: []string{}, Help: src.Description}
			switch k.From {
			case chart.Generated:
				s.Source, s.From = "generated", "Generated by Differently on the first apply, then kept"
			case chart.FromNeed:
				s.Source, s.From = "need", fmt.Sprintf("The %s need's connection (%s)", k.Need, k.Field)
			case chart.FromInput:
				s.Source, s.From = "input", "Set from the inputs, and not a secret"
			case chart.Supplied:
				s.Source, s.From = "reference", shownReference(k.Ref)
			default:
				s.Source, s.From, s.Optional = "unset", "not set", src.Optional
				if !src.Supplied() {
					// An optional need this stack does without: nothing to give.
					s.Source, s.From = "unused", fmt.Sprintf("Left empty, because the %s need is not used", src.Need)
				}
			}
			s.Problem = strings.Join(about("secrets."+k.Key), " ")
			placed["secrets."+k.Key] = true
			out.Secrets = append(out.Secrets, s)
		}
	}
	for _, p := range problems {
		a, _ := problemAbout(p)
		known := false
		for path := range placed {
			known = known || (a != "" && within(a, path))
		}
		if !known {
			out.Problems = append(out.Problems, p)
		}
	}
	if !out.Chart.Met && r.report != nil {
		out.Problems = append([]string{fmt.Sprintf("The chart %s %s does not meet the chart contract, so it cannot be deployed. The items not met are listed under The chart.", r.report.Chart, r.report.Version)}, out.Problems...)
	}
	return out
}

// planOne is what `differently diff` says about one stack: the same file
// read by the same loader, planned by planStacks, printed by printPlan.
func planOne(ctx context.Context, server *client.Client, file, name string) (item *planned, printed string, err error) {
	d, err := readApplyFile(file)
	if err != nil {
		return nil, "", err
	}
	if d.manifest == nil {
		return nil, "", fmt.Errorf("%s is the older setup file form, which has no stacks", file)
	}
	// Only this stack is planned; everything it reads of the file stays.
	only := *d.manifest
	only.Stacks = map[string]chart.Stack{}
	if s, ok := d.manifest.Stacks[name]; ok {
		only.Stacks[name] = s
	} else {
		return nil, "", fmt.Errorf("no stack %q in %s", name, file)
	}
	// This page applies only the stack. Its pools and templates must already exist.
	items := planStacks(ctx, &only, file, &stackServer{c: server})
	var out strings.Builder
	printPlan(&out, items)
	if len(items) == 0 {
		return nil, "", nil
	}
	return &items[0], out.String(), nil
}

var consoleStackDeploySteps = []consoleStackStep{{ID: "deploy", Title: "Deploy the stack"}}

const diffRefused = "differently diff says this stack cannot be applied as written."

// Plan is the review: what `differently diff` prints for this stack, and
// the same lines sorted into what is created, what changes and what cannot
// be undone. It reads the cluster and the cloud as diff does, and changes
// nothing.
func (c *chartStackEngine) Plan(ctx context.Context, f *consoleStackFile, e consoleStackEntry) (consoleStackPlan, error) {
	p := consoleStackPlan{Stack: e.Name, Steps: consoleStackDeploySteps, Command: "differently apply -f " + f.Root}
	if practiceRun != nil {
		p.Command = ""
	}
	item, printed, err := planOne(ctx, c.client(), f.Root, e.Name)
	if err != nil {
		p.Refusals = []consoleStackRefusal{{Problem: "differently diff cannot read the setup file.", Fix: err.Error()}}
		return p, nil
	}
	p.Raw = printed
	if item == nil {
		return p, nil
	}
	p.Images, p.Downtime = item.Images, item.Downtime
	if item.RunsOn != nil {
		p.RunsOn = item.RunsOn.Line()
	}
	p.Review = reviewOf(item)
	if item.SignIn != nil {
		// A sign-in is said as itself, with the commands that give it.
		p.Refusals = append(p.Refusals, consoleStackRefusal{Problem: item.SignIn.Problem, Fix: consoleSignInFix(item.SignIn)})
	} else if item.Action == actBlocked && len(item.Details) > 0 {
		// What diff says of a stack it refuses is one answer, however
		// many lines it takes: the page says once that it is refused.
		p.Refusals = append(p.Refusals, consoleStackRefusal{Problem: diffRefused, Fix: strings.Join(item.Details, "\n")})
	}
	for _, line := range item.Details {
		switch {
		case item.Action == actBlocked:
		case strings.HasPrefix(line, "before you apply: "):
			p.Irreversible = append(p.Irreversible, strings.TrimPrefix(line, "before you apply: "))
		case item.Action == actCreate:
			p.New = append(p.New, consoleStackItem{What: line})
		default:
			if strings.HasPrefix(line, "migration: ") && strings.Contains(line, "cannot be undone") {
				p.Irreversible = append(p.Irreversible, "The "+line)
			}
			p.Changes = append(p.Changes, consoleStackItem{What: line})
		}
	}
	// Downtime is accepted by a person at a terminal, or with
	// --accept-downtime; the console does not take it yet.
	for _, r := range item.Downtime {
		if item.Action != actBlocked {
			p.Refusals = append(p.Refusals, consoleStackRefusal{Problem: "This change needs downtime: " + r.Why + ".",
				Fix: "Apply it from a terminal, where differently apply asks you to accept the downtime, or with differently apply --accept-downtime."})
		}
	}
	if item.Action != actBlocked {
		p.item = item
	}
	return p, nil
}

// Apply runs the steps of the plan last made for the stack: the ones
// `differently apply` would run for it. The route plans immediately before
// and refuses a plan that is not the one reviewed.
func (c *chartStackEngine) Apply(ctx context.Context, _ *consoleStackFile, _ consoleStackEntry, p consoleStackPlan, report func(step, state, detail string)) error {
	item := p.item
	if item == nil || len(item.steps) == 0 {
		return &consoleStackFailure{Problem: "There is no reviewed plan to apply.", Fix: "Review again, then apply."}
	}
	if !c.applying.TryLock() {
		return &consoleStackFailure{Problem: "Another stack is being applied.", Fix: "Wait for it to finish, then review and apply again."}
	}
	defer c.applying.Unlock()
	// No downtime is taken here, and the images must still be the ones
	// reviewed.
	if err := readyToRun(ctx, []planned{*item}); err != nil {
		return &consoleStackFailure{Problem: err.Error(), Fix: "Review again, then apply."}
	}
	const step = "deploy"
	report(step, "running", "")
	if c.progress != nil {
		c.progress.to(func(line string) { report(step, "running", line) })
		defer c.progress.to(nil)
	}
	for _, st := range item.steps {
		if st.run == nil {
			continue
		}
		if err := st.run(ctx); err != nil {
			return &consoleStackFailure{Problem: err.Error(),
				Fix: "What was done before it stopped stays done. Review again. It shows what is left, and applying goes on from there."}
		}
	}
	report(step, "done", "The cluster matches the setup file for this stack.")
	return nil
}

// consoleStackProgress points apply's progress lines at the console as
// well as the terminal. The console command calls it once, before serving.
func (a *localConsole) consoleStackProgress(terminal io.Writer) {
	lines := &stackProgressLines{}
	a.stacks.mu.Lock()
	a.stacks.progress = lines
	a.stacks.mu.Unlock()
	stackProgress = io.MultiWriter(terminal, lines)
}

// consoleSignInFix is a sign-in's fix as the console says it: the console
// reads env: references from the shell it was started in, so a variable
// exported elsewhere reaches it only once it is started again from there.
func consoleSignInFix(e *signInError) string {
	fix := e.Fix()
	if slices.ContainsFunc(e.Commands, func(c string) bool { return strings.HasPrefix(c, "export ") }) {
		fix += "\nThe console reads env: references from the shell it was started in: run these there, then start it again with differently console."
	}
	return fix
}
