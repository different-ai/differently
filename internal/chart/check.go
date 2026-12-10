package chart

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/platform"
)

// Renderer turns a chart and values into manifests, as `helm template` does.
type Renderer func(ctx context.Context, dir string, values map[string]any) ([]byte, error)

// Helm renders with the helm on PATH. The values it is given are the check's
// own made-up ones, never a real secret.
func Helm(ctx context.Context, dir string, values map[string]any) ([]byte, error) {
	return helmTemplate(ctx, dir, values, releaseName, releaseName)
}

// HelmAs renders as Helm installs the release in namespace, for a platform
// that runs what the chart renders without Helm. values may hold what the
// stack is given; they reach helm in a file only the user can read, which
// is removed when it returns.
func HelmAs(release, namespace string) Renderer {
	return func(ctx context.Context, dir string, values map[string]any) ([]byte, error) {
		return helmTemplate(ctx, dir, values, release, namespace)
	}
}

func helmTemplate(ctx context.Context, dir string, values map[string]any, release, namespace string) ([]byte, error) {
	b, err := yaml.Marshal(values)
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp("", "differently-chart-values-*.yaml")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	var out, errOut bytes.Buffer
	cmd := exec.CommandContext(ctx, "helm", "template", release, dir, "--namespace", namespace, "--values", f.Name())
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(errOut.String()); msg != "" {
			return nil, errors.New(msg)
		}
		return nil, err
	}
	return out.Bytes(), nil
}

const (
	// releaseName is the Helm release and namespace the check renders as.
	releaseName = "check"
	// secretName stands for the Secret Differently writes before Helm runs.
	secretName = "differently-check"
	// What stands for the cluster's ingress class, certificate issuer and
	// certificate Secret. A part's own Ingress is given the same with the
	// part's name in each (checkedIngresses).
	ingressClassName = "differently-check"
	issuerName       = "differently-check-issuer"
	tlsSecretName    = "differently-check-tls"
	// pullSecretName stands for the image pull Secret Differently writes.
	pullSecretName = "differently-check-pull"
	// serviceAccountName stands for the application's service account.
	serviceAccountName = "differently-check-sa"
)

// Options are what one check reads.
type Options struct {
	// Dir is the chart: the folder that holds Chart.yaml.
	Dir string
	// Description is the description file; empty means stack.yaml in Dir.
	Description string
	Render      Renderer
	// Stack, when set, is the profile and the parts one stack deploys the
	// chart with. The chart is then also rendered with exactly those, and
	// Report.StackFit says where that render can run: a part only a
	// cluster can run keeps there the stacks that turn it on, and no other.
	Stack *Selection
}

// Selection is the profile and the parts a stack turns on.
type Selection struct {
	Profile string
	Parts   []string
}

// The contract's six items, in the order the docs give them.
var titles = [...]string{
	1: "Secrets come from an existing Secret",
	2: "A bundled database or cache can be switched off",
	3: "The migration runs before the upgrade",
	4: "Every service has a health check",
	5: "Images are pinned",
	6: "The description file says the rest",
}

// Statuses of an item.
const (
	Met        = "met"
	NotMet     = "not met"
	NotChecked = "not checked"
)

// Report is the result of a check.
type Report struct {
	Chart      string `json:"chart"`
	Version    string `json:"version"`
	AppVersion string `json:"appVersion,omitempty"`
	// Description is the description file read, empty when there is none.
	Description string `json:"description,omitempty"`
	// Renders are the sets of values the chart was rendered with.
	Renders []string `json:"renders"`
	Items   []Item   `json:"items"`
	// Met is true when every item is.
	Met bool `json:"met"`
	// Platforms say, for each platform, whether the chart can run there
	// and why not (docs/stacks/platforms.md). They do not count toward
	// Met: a chart that only a cluster can run meets the contract.
	Platforms []PlatformFit `json:"platforms"`
	// Portable is each render in portable form, by its label in Renders.
	Portable map[string]*Portable `json:"-"`
	// StackRender is the label of the render made with Options.Stack's
	// profile and parts, "" when the check was not made for a stack or
	// the description has no such profile or part.
	StackRender string `json:"-"`
}

// StackFit is where the stack the check was made for can run: the fit of
// the one render with its profile and parts. A check made for no stack
// answers for the chart, over every render.
func (r *Report) StackFit(n platform.Name) PlatformFit {
	if p := r.Portable[r.StackRender]; r.StackRender != "" && p != nil {
		return p.Fit(n)
	}
	return r.Fit(n)
}

// Fit is the chart's fit on one platform over every render.
func (r *Report) Fit(n platform.Name) PlatformFit {
	for _, f := range r.Platforms {
		if f.Platform == n {
			return f
		}
	}
	return PlatformFit{Platform: n, Reasons: []string{"the chart was not checked for " + n.Title()}}
}

// Item is one item of the contract.
type Item struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Status string `json:"status"`
	// Summary says in a few words what was found when nothing is wrong, or
	// why the item could not be checked.
	Summary  string   `json:"summary,omitempty"`
	Problems []string `json:"problems,omitempty"`
	// Notes are worth knowing and do not fail the item.
	Notes []string `json:"notes,omitempty"`
}

type chartFile struct {
	Name       string `json:"name"`
	Version    string `json:"version"`
	AppVersion string `json:"appVersion"`
}

// Check renders the chart the way Differently will deploy it and reports
// each item of the contract. An error means the check could not start; a
// chart that falls short is a report, not an error.
func Check(ctx context.Context, o Options) (*Report, error) {
	raw, err := os.ReadFile(filepath.Join(o.Dir, "Chart.yaml"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s holds no Chart.yaml: give the folder of a Helm chart", o.Dir)
		}
		return nil, err
	}
	var meta chartFile
	if err := yaml.Unmarshal(raw, &meta); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(o.Dir, "Chart.yaml"), err)
	}
	var defaults map[string]any
	if b, err := os.ReadFile(filepath.Join(o.Dir, "values.yaml")); err == nil {
		_ = yaml.Unmarshal(b, &defaults)
	}

	c := &collector{index: map[string]*finding{}}
	r := &Report{Chart: meta.Name, Version: meta.Version, AppVersion: meta.AppVersion}

	path := o.Description
	if path == "" {
		path = filepath.Join(o.Dir, DescriptionFile)
	}
	var d *Description
	switch b, err := os.ReadFile(path); {
	case errors.Is(err, os.ErrNotExist) && o.Description != "":
		// Named and missing is a mistake to report, not a chart without one.
		return nil, fmt.Errorf("the description file %s is not there", o.Description)
	case errors.Is(err, os.ErrNotExist):
		c.problem(6, "", "there is no %s beside Chart.yaml: it says what the application needs, which Secret keys it reads and what an update involves", DescriptionFile)
	case err != nil:
		return nil, err
	default:
		r.Description = path
		if d, err = Parse(b); err != nil {
			d = nil
			c.problem(6, "", "%s does not read: %s", filepath.Base(path), strings.TrimPrefix(err.Error(), "error unmarshaling JSON: "))
		} else {
			for _, bad := range d.Validate(meta.Version) {
				c.problem(6, "", "%s", bad)
			}
		}
	}

	k := &checker{ctx: ctx, o: o, c: c, d: d, defaults: defaults}
	if d == nil {
		k.withoutDescription()
	} else {
		k.withDescription()
	}
	r.Renders = k.rendered
	c.total = len(k.rendered)
	r.Platforms, r.Portable = k.platformFits(), k.forms
	if slices.Contains(k.rendered, k.stackRender) {
		r.StackRender = k.stackRender
	}
	for n := 1; n < len(titles); n++ {
		it := Item{Number: n, Title: titles[n], Problems: c.texts(c.problems[n]), Notes: c.texts(c.notes[n])}
		switch {
		case len(it.Problems) > 0:
			it.Status = NotMet
		case c.unchecked[n] != "":
			it.Status, it.Summary = NotChecked, c.unchecked[n]
		default:
			it.Status, it.Summary = Met, c.summary[n]
		}
		r.Items = append(r.Items, it)
	}
	r.Met = true
	for _, it := range r.Items {
		r.Met = r.Met && it.Status == Met
	}
	return r, nil
}

// collector gathers what each render finds, and says once what every render
// found.
type collector struct {
	problems, notes    [7][]*finding
	index              map[string]*finding
	unchecked, summary [7]string
	total              int
}

type finding struct {
	text    string
	renders []string
}

func (c *collector) add(list *[7][]*finding, kind string, item int, render, format string, a ...any) {
	text := fmt.Sprintf(format, a...)
	key := fmt.Sprintf("%s/%d/%s", kind, item, text)
	f := c.index[key]
	if f == nil {
		f = &finding{text: text}
		c.index[key] = f
		list[item] = append(list[item], f)
	}
	if render != "" && !contains(f.renders, render) {
		f.renders = append(f.renders, render)
	}
}

func (c *collector) problem(item int, render, format string, a ...any) {
	c.add(&c.problems, "problem", item, render, format, a...)
}

func (c *collector) note(item int, render, format string, a ...any) {
	c.add(&c.notes, "note", item, render, format, a...)
}

// texts names the renders a finding came from only when it is not all of
// them.
func (c *collector) texts(list []*finding) []string {
	var out []string
	for _, f := range list {
		if len(f.renders) > 0 && len(f.renders) < c.total {
			out = append(out, f.text+" (with "+strings.Join(f.renders, "; ")+")")
			continue
		}
		out = append(out, f.text)
	}
	return out
}

type checker struct {
	ctx      context.Context
	o        Options
	c        *collector
	d        *Description
	defaults map[string]any
	rendered []string

	// What the renders saw, for the summaries.
	keysRead, secretsRead, services, containers int
	byTag, byDigest                             map[string]bool
	migrations                                  map[string]bool

	// What each render's portable form found, for each platform.
	forms      map[string]*Portable
	fitReasons map[platform.Name]*findings
	fitNotes   map[platform.Name]*findings
	// stackRender is the label of the render with Options.Stack's profile
	// and parts, "" when there is none.
	stackRender string
}

// findings are what several renders found, each said once.
type findings struct {
	list  []*finding
	index map[string]*finding
}

func (f *findings) add(render, text string) {
	if f.index == nil {
		f.index = map[string]*finding{}
	}
	x := f.index[text]
	if x == nil {
		x = &finding{text: text}
		f.index[text] = x
		f.list = append(f.list, x)
	}
	if render != "" && !contains(x.renders, render) {
		x.renders = append(x.renders, render)
	}
}

// portable reads one render's portable form.
func (k *checker) portable(label string, objects []object) {
	if k.forms == nil {
		k.forms, k.fitReasons, k.fitNotes = map[string]*Portable{}, map[platform.Name]*findings{}, map[platform.Name]*findings{}
		for _, n := range platform.All {
			k.fitReasons[n], k.fitNotes[n] = &findings{}, &findings{}
		}
	}
	p := portable(objects, releaseName)
	k.forms[label] = p
	for _, f := range p.Platforms {
		for _, r := range f.Reasons {
			k.fitReasons[f.Platform].add(label, r)
		}
		for _, n := range f.Notes {
			k.fitNotes[f.Platform].add(label, n)
		}
	}
}

// platformFits are the platforms over every render: a reason found in only
// some renders names them.
func (k *checker) platformFits() []PlatformFit {
	var out []PlatformFit
	for _, n := range platform.All {
		f := PlatformFit{Platform: n}
		if len(k.forms) == 0 {
			f.Reasons = []string{"the chart did not render, so what it holds is not known"}
			out = append(out, f)
			continue
		}
		f.Reasons, f.Notes = k.c.texts(k.fitReasons[n].list), k.c.texts(k.fitNotes[n].list)
		f.Runs = len(f.Reasons) == 0
		out = append(out, f)
	}
	return out
}

// trace is a made-up value that must appear somewhere in what the chart
// renders, or the chart value it was set through does nothing.
type trace struct{ where, path, value string }

// withoutDescription checks what can be checked from the chart alone.
func (k *checker) withoutDescription() {
	const why = "needs the description, which "
	k.c.unchecked[1] = why + "names the chart value that takes the Secret's name and the keys the chart reads"
	k.c.unchecked[2] = why + "names the value that switches each bundled need off"
	out, err := k.o.Render(k.ctx, k.o.Dir, map[string]any{})
	if err != nil {
		k.c.problem(6, "", "helm could not render the chart with its default values: %s", brief(err))
		k.uncheckedRenders()
		return
	}
	label := "default values"
	k.rendered = append(k.rendered, label)
	objects, err := parseManifests(out)
	if err != nil {
		k.c.problem(6, "", "%s", err)
		k.uncheckedRenders()
		return
	}
	k.portable(label, objects)
	ws := workloads(objects)
	for _, o := range objects {
		if o.Kind == "Secret" {
			k.c.note(1, "", "with its default values the chart renders Secret %s with %d keys", o.Name, len(secretKeys(o)))
		}
	}
	for _, w := range ws {
		for _, ct := range w.Containers {
			if what := bundledKind(ct.Image); what != "" && w.service() {
				k.c.note(2, "", "with its default values the chart runs its own %s (%s, image %s)", what, w, ct.Image)
			}
		}
	}
	if hooks := k.migration(label, ws, nil); len(hooks) == 0 {
		k.c.unchecked[3] = why + "says whether there is a database: no Job runs before an upgrade, which is right only when there is none"
	}
	k.health(label, ws)
	k.images(label, ws)
	k.summaries()
}

// selected is a stack's profile and parts as the description has them:
// the parts with what each requires, by name. ok is false when there is no
// stack or the description has no such profile or part, which Plan reports.
func (d *Description) selected(on *Selection) (Selection, bool) {
	if on == nil {
		return Selection{}, false
	}
	profile := on.Profile
	if len(d.Profiles) == 0 {
		// The chart has none: its default values are every profile's.
		profile = ""
	} else if _, known := d.Profiles[profile]; !known {
		return Selection{}, false
	}
	seen := map[string]bool{}
	var turnOn func(part string) bool
	turnOn = func(part string) bool {
		if seen[part] {
			return true
		}
		def, known := d.Parts[part]
		if !known {
			return false
		}
		seen[part] = true
		for _, r := range def.Requires {
			if !turnOn(r) {
				return false
			}
		}
		return true
	}
	for _, part := range on.Parts {
		if !turnOn(part) {
			return Selection{}, false
		}
	}
	return Selection{Profile: profile, Parts: sortedKeys(seen)}, true
}

func (k *checker) uncheckedRenders() {
	for _, n := range []int{1, 2, 3, 4, 5} {
		if k.c.unchecked[n] == "" {
			k.c.unchecked[n] = "the chart did not render"
		}
	}
}

func (k *checker) withDescription() {
	d := k.d
	profiles := sortedKeys(d.Profiles)
	if len(profiles) == 0 {
		profiles = []string{""}
	}
	parts := sortedKeys(d.Parts)
	type plan struct {
		label, profile string
		parts          []string
	}
	var plans []plan
	for _, p := range profiles {
		label := "default values"
		if p != "" {
			label = "profile " + p
		}
		plans = append(plans, plan{label, p, nil})
		if len(parts) > 0 {
			plans = append(plans, plan{label + " and parts " + strings.Join(parts, ", "), p, parts})
		}
	}
	// The stack's own profile and parts, when the check is made for one:
	// one of the renders above, or one more.
	if on, ok := d.selected(k.o.Stack); ok {
		label := "default values"
		if on.Profile != "" {
			label = "profile " + on.Profile
		}
		if len(on.Parts) > 0 {
			label += " and parts " + strings.Join(on.Parts, ", ")
		}
		k.stackRender = label
		if !slices.ContainsFunc(plans, func(p plan) bool { return p.label == label }) {
			plans = append(plans, plan{label, on.Profile, on.Parts})
		}
	}

	var base []workload // the first render's workloads, for the bundled comparison
	for i, p := range plans {
		eff := d.with(p.parts)
		values, traces := k.values(eff, p.profile, p.parts, "")
		out, err := k.o.Render(k.ctx, k.o.Dir, values)
		if err != nil {
			k.c.problem(6, "", "helm could not render the chart with %s: %s", p.label, brief(err))
			continue
		}
		objects, err := parseManifests(out)
		if err != nil {
			k.c.problem(6, "", "with %s: %s", p.label, err)
			continue
		}
		k.rendered = append(k.rendered, p.label)
		k.portable(p.label, objects)
		ws := workloads(objects)
		if i == 0 {
			base = ws
		}
		for _, t := range traces {
			if !bytes.Contains(out, []byte(t.value)) {
				k.c.problem(6, p.label, "%s: setting the chart value %s changes nothing the chart renders; check the path", t.where, t.path)
			}
		}
		k.secret(p.label, eff, objects, ws)
		k.pullSecrets(p.label, ws)
		k.serviceAccount(p.label, ws)
		k.ingress(p.label, eff, p.parts, objects)
		k.bundledLeft(p.label, ws)
		k.migration(p.label, ws, eff)
		k.health(p.label, ws)
		k.images(p.label, ws)
	}
	if len(k.rendered) == 0 {
		k.uncheckedRenders()
		return
	}
	if base != nil {
		k.bundledSwitch(d, plans[0].profile, base)
	}
	k.literals()
	k.summaries()
}

// values builds the chart values for one render: the description's own,
// then the profile's, then each part's, with every bundled need off and the
// Secret's name given. on names one bundled need to leave on.
func (k *checker) values(eff *Description, profile string, parts []string, on string) (map[string]any, []trace) {
	d := k.d
	values := map[string]any{}
	var traces []trace
	layer := func(where string, m map[string]Source) {
		for _, path := range sortedKeys(m) {
			if !pathForm.MatchString(path) {
				continue
			}
			v, traced := made(eff, m[path])
			if v == nil {
				continue
			}
			setPath(values, path, v)
			// A later layer may set the same path again.
			kept := traces[:0]
			for _, t := range traces {
				if t.path != path {
					kept = append(kept, t)
				}
			}
			traces = kept
			if traced != "" {
				traces = append(traces, trace{where + "." + path, path, traced})
			}
		}
	}
	layer("values", d.Values)
	if profile != "" {
		layer("profiles."+profile+".values", d.Profiles[profile].Values)
	}
	for _, p := range parts {
		layer("parts."+p+".values", d.Parts[p].Values)
	}
	for _, name := range sortedKeys(eff.Needs) {
		if b := eff.Needs[name].Bundled; b != nil && pathForm.MatchString(b.Value) {
			setPath(values, b.Value, name == on)
		}
	}
	for _, cs := range checkedSecrets(eff) {
		for _, path := range cs.paths {
			if pathForm.MatchString(path) {
				setPath(values, path, cs.name)
			}
		}
	}
	for _, ci := range checkedIngresses(d, parts) {
		in := ci.in
		if pathForm.MatchString(in.Class) {
			setPath(values, in.Class, ci.class)
		}
		if pathForm.MatchString(in.Annotations) {
			setPath(values, in.Annotations, map[string]any{IssuerAnnotation: ci.issuer})
		}
		if pathForm.MatchString(in.TLS) {
			var hosts []any
			for _, h := range madeHosts(eff) {
				hosts = append(hosts, h)
			}
			setPath(values, in.TLS, []any{map[string]any{"secretName": ci.secret, "hosts": hosts}})
		}
		if pathForm.MatchString(in.TLSSecret) {
			setPath(values, in.TLSSecret, ci.secret)
		}
	}
	if pathForm.MatchString(d.PullSecrets.Value) {
		setPath(values, d.PullSecrets.Value, []any{map[string]any{"name": pullSecretName}})
	}
	for _, path := range d.ServiceAccount.paths() {
		if pathForm.MatchString(path) {
			setPath(values, path, serviceAccountName)
		}
	}
	return values, traces
}

// made is the value the check renders with for a source, and the text to
// look for in the output when the value can be recognised there.
func made(d *Description, s Source) (value any, traced string) {
	switch s.kind() {
	case "plain":
		return s.Literal, ""
	case "input":
		v := d.Inputs[s.Input].Example
		if v == "" {
			v = "check-" + strings.ToLower(s.Input)
		}
		return v, v
	case "address":
		host := strings.ToLower(s.Address) + ".check.example.com"
		if s.Field == "host" {
			return host, host
		}
		return "https://" + host, host
	case "need":
		switch s.Field {
		case "host":
			v := strings.ToLower(s.Need) + ".check.internal"
			return v, v
		case "port":
			switch d.Needs[s.Need].Type {
			case "postgres":
				return 5432, ""
			case "redis":
				return 6379, ""
			}
			return 3306, ""
		case "tls", HasCACertificate:
			// The check renders what a managed need would get: TLS, and
			// authorities to trust.
			return true, ""
		case "endpoint":
			v := "https://" + strings.ToLower(s.Need) + ".check.internal"
			return v, v
		case "url":
			// Sandboxes, Workers and Functions can give a public endpoint.
			v := "https://" + strings.ToLower(s.Need) + ".check.example.com"
			return v, v
		case "pathStyle":
			return true, ""
		case "api":
			return APIS3, APIS3
		case "accountURL":
			v := "https://" + strings.ToLower(s.Need) + "check.blob.core.windows.net/"
			return v, v
		case "database", "organization", "project", "template", "bucket", "region", "container":
			v := "check-" + strings.ToLower(s.Need) + "-" + s.Field
			return v, v
		}
	}
	return nil, ""
}

// setPath sets a dotted chart value path.
func setPath(m map[string]any, path string, v any) {
	parts := strings.Split(path, ".")
	for _, p := range parts[:len(parts)-1] {
		next, ok := m[p].(map[string]any)
		if !ok {
			next = map[string]any{}
			m[p] = next
		}
		m = next
	}
	m[parts[len(parts)-1]] = v
}

func hasPath(m map[string]any, path string) bool {
	parts := strings.Split(path, ".")
	for _, p := range parts[:len(parts)-1] {
		next, ok := m[p].(map[string]any)
		if !ok {
			return false
		}
		m = next
	}
	_, ok := m[parts[len(parts)-1]]
	return ok
}

// checkedSecret is one Secret of the description as the check renders it:
// the made-up name it gave the chart, and the keys the chart should read.
type checkedSecret struct {
	// where is the description's field: secret, or secrets.NAME.
	where, name string
	paths       []string
	keys        map[string]Source
}

// checkedSecrets are the description's Secrets with the parts given on: the
// main one first.
func checkedSecrets(eff *Description) []checkedSecret {
	out := []checkedSecret{{"secret", secretName, eff.Secret.paths(), eff.Secret.Keys}}
	for _, id := range sortedKeys(eff.Secrets) {
		out = append(out, checkedSecret{"secrets." + id, secretName + "-" + id, eff.Secrets[id].paths(), eff.Secrets[id].Keys})
	}
	return out
}

// secret is item 1: with each Secret's name given, every key comes from
// that Secret and the chart renders none of its own holding them.
func (k *checker) secret(label string, eff *Description, objects []object, ws []workload) {
	if !pathForm.MatchString(k.d.Secret.Value) {
		k.c.unchecked[1] = "the description names no chart value for the Secret's name"
		return
	}
	all := checkedSecrets(eff)
	given := map[string]string{} // made-up name to the description's field
	declared := map[string]bool{}
	for _, cs := range all {
		given[cs.name] = cs.where
		for key := range cs.keys {
			declared[key] = true
		}
	}
	rendered := map[string]bool{}
	for _, o := range objects {
		if o.Kind != "Secret" {
			continue
		}
		rendered[o.Name] = true
		if where, ok := given[o.Name]; ok {
			k.c.problem(1, label, "the chart renders a Secret with the name it was given in %s.value; it must leave an existing Secret alone", where)
			continue
		}
		var held []string
		for _, key := range secretKeys(o) {
			if declared[key] {
				held = append(held, key)
			}
		}
		if len(held) > 0 {
			k.c.problem(1, label, "with %s set the chart still renders its own Secret %s holding %s, so secret values would have to be in the chart's values", k.d.Secret.Value, o.Name, strings.Join(held, ", "))
		}
	}

	read, whole := 0, 0
	for _, cs := range all {
		value := strings.Join(cs.paths, ", ")
		readers := 0
		for _, w := range ws {
			if contains(w.secrets(), cs.name) {
				readers++
			}
		}
		if readers == 0 {
			k.c.problem(1, label, "no pod reads the Secret named in %s: setting it changes nothing", value)
			continue
		}
		for _, key := range sortedKeys(cs.keys) {
			found, named := false, false
			for _, w := range ws {
				found = found || w.reads(cs.name, key)
				named = named || w.names(cs.name, key)
			}
			if !found {
				k.c.problem(1, label, "no pod reads %s from the Secret named in %s, though the description lists it", key, value)
				continue
			}
			read++
			if !named {
				whole++
			}
		}
		for _, w := range ws {
			for _, ct := range w.all() {
				for _, ref := range ct.Refs {
					if _, ok := cs.keys[ref.Key]; ref.Secret == cs.name && !ok && !ref.Optional {
						k.c.problem(1, label, "%s reads %s from the Secret named in %s and %s.keys does not list it, so the pod would not start", w, ref.Key, value, cs.where)
					}
				}
				for _, key := range sortedKeys(cs.keys) {
					if v := ct.Plain[key]; v != "" {
						k.c.problem(1, label, "%s sets %s as a plain value in the manifest; it must come from the Secret", w, key)
					}
				}
			}
		}
	}
	if whole > 0 {
		k.c.note(1, "", "some keys reach a pod only through envFrom, which gives it the whole Secret: the check sees that the pod is given the key, not that the application reads it")
	}
	if read > k.keysRead {
		k.keysRead = read
	}
	if len(all) > k.secretsRead {
		k.secretsRead = len(all)
	}
	for _, w := range ws {
		// A Secret nobody writes: a variable that must come from it keeps
		// the pod from starting, so Helm would wait and then fail.
		must := map[string]bool{}
		for _, ct := range w.all() {
			for _, ref := range ct.Refs {
				if !ref.Optional {
					must[ref.Secret] = true
				}
			}
		}
		for _, name := range w.secrets() {
			if _, ok := given[name]; ok || rendered[name] {
				continue
			}
			if must[name] {
				k.c.problem(1, label, "%s must read Secret %s, which the chart does not create and the description does not describe, so the pod would not start: describe it under secrets with the chart value that takes its name", w, name)
				continue
			}
			k.c.note(1, label, "%s also reads Secret %s, which the chart does not create and the description does not mention", w, name)
		}
		for _, name := range w.PullSecrets {
			if !rendered[name] && name != pullSecretName {
				k.c.note(1, label, "%s pulls its images with Secret %s, which the chart does not create", w, name)
			}
		}
	}
}

// madeHosts are the made-up names the check renders the addresses with.
func madeHosts(eff *Description) []string {
	var hosts []string
	for _, a := range sortedKeys(eff.Addresses) {
		if _, host := made(eff, Source{Address: a, Field: "host"}); host != "" && !slices.Contains(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

// checkedIngress is one ingress block as the check renders it: the made-up
// class, issuer and certificate Secret it gave the chart, each its own, so
// a rendered Ingress can be matched to the block it took them from.
type checkedIngress struct {
	// where is the description's field: ingress, or parts.NAME.ingress.
	where, part           string
	in                    *IngressValues
	class, issuer, secret string
}

// checkedIngresses are the description's ingress block and those of the
// parts turned on, the application's own first.
func checkedIngresses(d *Description, parts []string) []checkedIngress {
	if d.Ingress == nil {
		return nil
	}
	out := []checkedIngress{{"ingress", "", d.Ingress, ingressClassName, issuerName, tlsSecretName}}
	for _, p := range parts {
		if in := d.Parts[p].Ingress; in != nil {
			out = append(out, checkedIngress{"parts." + p + ".ingress", p, in, ingressClassName + "-" + p, "differently-check-" + p + "-issuer", "differently-check-" + p + "-tls"})
		}
	}
	return out
}

// ingress checks the chart values the description names for each
// Ingress: given the cluster's ingress class, every Ingress names it;
// given an issuer and a certificate, each Ingress carries them; a part
// turned on whose block names its own Ingress renders it; and no Service
// asks the cloud for a load balancer of its own, which would be a second
// way in.
func (k *checker) ingress(label string, eff *Description, parts []string, objects []object) {
	blocks := checkedIngresses(k.d, parts)
	if len(blocks) == 0 {
		return
	}
	top := k.d.Ingress
	certificate, _ := top.certificate()
	hosts := madeHosts(eff)
	found := false
	reached := make([]bool, len(blocks))
	for _, o := range objects {
		spec := asMap(o.raw["spec"])
		switch o.Kind {
		case "Service":
			if asString(spec["type"]) == "LoadBalancer" {
				k.c.problem(6, label, "ingress: Service %s is of type LoadBalancer, a way in beside the cluster's ingress controller; make it ClusterIP and reach it through the Ingress", o.Name)
			}
		case "Ingress":
			found = true
			class, issuer := asString(spec["ingressClassName"]), o.Annotations[IssuerAnnotation]
			var secrets, listed []string
			for _, t := range asList(spec["tls"]) {
				entry := asMap(t)
				secrets = append(secrets, asString(entry["secretName"]))
				for _, h := range asList(entry["hosts"]) {
					listed = append(listed, asString(h))
				}
			}
			byClass, byIssuer, bySecret := -1, -1, -1
			for i, b := range blocks {
				if class == b.class {
					byClass, reached[i] = i, true
				}
				if issuer == b.issuer {
					byIssuer, reached[i] = i, true
				}
				if slices.Contains(secrets, b.secret) {
					bySecret, reached[i] = i, true
				}
			}
			// The block the Ingress took its values from, by its class, its
			// certificate or its issuer. One it took none from is held to
			// every block that is set.
			took := byClass
			if took < 0 {
				took = bySecret
			}
			if took < 0 {
				took = byIssuer
			}
			at := func(field string) (where, paths string) {
				of := func(b checkedIngress) string {
					if field == "certificate" {
						f, _ := b.in.certificate()
						return f
					}
					return field
				}
				if took >= 0 {
					if b := blocks[took]; pathOf(b.in, of(b)) != "" {
						return b.where + "." + of(b), pathOf(b.in, of(b))
					}
				}
				name := field
				if name == "certificate" {
					name = certificate
				}
				var all []string
				for _, b := range blocks {
					if p := pathOf(b.in, of(b)); p != "" && !slices.Contains(all, p) {
						all = append(all, p)
					}
				}
				return "ingress." + name, strings.Join(all, " or ")
			}
			if byClass < 0 {
				where, paths := at("class")
				k.c.problem(6, label, "%s: Ingress %s does not take its class from the chart value %s", where, o.Name, paths)
			}
			if top.Annotations != "" && byIssuer < 0 {
				where, paths := at("annotations")
				k.c.problem(6, label, "%s: Ingress %s does not take its annotations from the chart value %s", where, o.Name, paths)
			}
			if certificate == "" {
				continue
			}
			where, paths := at("certificate")
			if bySecret < 0 {
				what := "tls"
				if strings.HasSuffix(where, ".tlsSecret") {
					what = "certificate Secret"
				}
				k.c.problem(6, label, "%s: Ingress %s does not take its %s from the chart value %s", where, o.Name, what, paths)
				continue
			}
			// Each Ingress asks for a certificate for the names it routes.
			for _, r := range asList(spec["rules"]) {
				if h := asString(asMap(r)["host"]); h != "" && slices.Contains(hosts, h) && !slices.Contains(listed, h) {
					k.c.problem(6, label, "%s: Ingress %s routes %s and its tls does not list it", where, o.Name, h)
				}
			}
		}
	}
	if len(hosts) == 0 {
		return
	}
	if !found {
		k.c.problem(6, label, "ingress: the description names the Ingress's chart values and the chart renders no Ingress; check that the description's values turn it on")
		return
	}
	for i, b := range blocks {
		switch {
		case reached[i]:
		case b.part == "":
			k.c.problem(6, label, "ingress: no Ingress takes the chart values the description's ingress block names; check that the description's values turn the application's Ingress on")
		default:
			k.c.problem(6, label, "%s: part %s is on and no Ingress takes the chart values of its own Ingress; check that the part's values turn it on", b.where, b.part)
		}
	}
}

// pathOf is the chart value a block names for one field.
func pathOf(in *IngressValues, field string) string {
	for _, f := range in.fields() {
		if f[0] == field {
			return f[1]
		}
	}
	return ""
}

// pullSecrets checks the chart value the description names for image pull
// Secrets: given a name, every pod must carry it, hooks and tests
// included. A pod without it cannot pull from a private registry, and the
// install stops at that pod.
func (k *checker) pullSecrets(label string, ws []workload) {
	if !pathForm.MatchString(k.d.PullSecrets.Value) {
		return
	}
	for _, w := range ws {
		if !slices.Contains(w.PullSecrets, pullSecretName) {
			k.c.problem(6, label, "pullSecrets.value: %s does not take its image pull Secrets from the chart value %s, so it could not pull from a private registry", w, k.d.PullSecrets.Value)
		}
	}
}

// serviceAccount checks the chart values the description names for the
// application's service account: given a name, some pod must run as it. The
// stack identity is federated to that account alone, so a chart whose pods
// all run as another could not reach its needs with the cloud's identity. A
// pod that reaches them with what they hand out may run as any account.
func (k *checker) serviceAccount(label string, ws []workload) {
	paths := k.d.ServiceAccount.paths()
	if len(paths) == 0 {
		return
	}
	for _, w := range ws {
		if w.Identity == serviceAccountName {
			return
		}
	}
	k.c.problem(6, label, "serviceAccount: no pod runs as the service account the chart value %s names, so none would take the stack identity", strings.Join(paths, ", "))
}

// bundledLeft is the first half of item 2: with every bundled need switched
// off, the chart runs no database or cache of its own.
func (k *checker) bundledLeft(label string, ws []workload) {
	for _, w := range ws {
		if !w.service() {
			continue
		}
		for _, ct := range w.Containers {
			if what := bundledKind(ct.Image); what != "" {
				k.c.problem(2, label, "%s runs %s (image %s) and no need in the description switches it off; add bundled.value to the need it serves", w, what, ct.Image)
			}
		}
	}
}

// bundledSwitch is the second half: each bundled.value really is the switch.
// Turning it on must add a workload the off render does not have.
func (k *checker) bundledSwitch(d *Description, profile string, off []workload) {
	has := map[string]bool{}
	for _, w := range off {
		has[w.String()] = true
	}
	for _, name := range sortedKeys(d.Needs) {
		b := d.Needs[name].Bundled
		if b == nil || !pathForm.MatchString(b.Value) {
			continue
		}
		values, _ := k.values(d.with(nil), profile, nil, name)
		out, err := k.o.Render(k.ctx, k.o.Dir, values)
		if err != nil {
			k.c.problem(2, "", "needs.%s: helm could not render the chart with %s on: %s", name, b.Value, brief(err))
			continue
		}
		objects, err := parseManifests(out)
		if err != nil {
			k.c.problem(2, "", "needs.%s: %s", name, err)
			continue
		}
		var added []workload
		for _, w := range workloads(objects) {
			if w.service() && !has[w.String()] {
				added = append(added, w)
			}
		}
		if len(added) == 0 {
			k.c.problem(2, "", "needs.%s.bundled.value: turning %s on adds no Deployment or StatefulSet, so it is not what switches the chart's own %s", name, b.Value, d.Needs[name].Type)
			continue
		}
		k.c.note(2, "", "%s: the chart's own copy is %s, left out when %s is false", name, strings.Join(names(added), ", "), b.Value)
	}
}

// migration is item 3: a Job runs before the upgrade, and reads the
// database from the Secret. It returns the Jobs found.
func (k *checker) migration(label string, ws []workload, eff *Description) []workload {
	var hooks []workload
	for _, w := range ws {
		if w.Kind == "Job" && hasHook(w.Hook, "pre-upgrade") {
			hooks = append(hooks, w)
		}
	}
	var dbKeys []string
	hasDatabase := eff == nil
	if eff != nil {
		for _, key := range sortedKeys(eff.Secret.Keys) {
			if n, ok := eff.Needs[eff.Secret.Keys[key].Need]; ok && databaseTypes[n.Type] {
				dbKeys = append(dbKeys, key)
			}
		}
		for _, n := range eff.Needs {
			hasDatabase = hasDatabase || databaseTypes[n.Type]
		}
	}
	if len(hooks) == 0 {
		if eff != nil && hasDatabase {
			k.c.problem(3, label, "no Job carries the annotation helm.sh/hook: pre-upgrade, so nothing migrates the database before the new code starts, and a failed migration cannot stop the upgrade")
		}
		return nil
	}
	for _, w := range hooks {
		if k.migrations == nil {
			k.migrations = map[string]bool{}
		}
		k.migrations[fmt.Sprintf("%s (%s)", w, strings.ReplaceAll(w.Hook, ",", ", "))] = true
		if !hasHook(w.Hook, "pre-install") {
			k.c.note(3, label, "%s runs before an upgrade and not before the first install; that is right only when the application creates its own schema on first start", w)
		}
		if hasHook(w.HookDelete, "hook-failed") {
			k.c.note(3, label, "%s is deleted when it fails (hook-delete-policy: hook-failed), which takes the log that says why", w)
		}
	}
	// When no pod reads the Secret at all, item 1 has already said so.
	given := false
	for _, w := range ws {
		given = given || contains(w.secrets(), secretName)
	}
	if len(dbKeys) > 0 && given {
		reads := false
		for _, w := range hooks {
			for _, key := range dbKeys {
				reads = reads || w.reads(secretName, key)
			}
		}
		if !reads {
			k.c.problem(3, label, "%s does not read %s from the Secret, so it cannot reach the database it is given", strings.Join(names(hooks), ", "), strings.Join(dbKeys, " or "))
		}
	}
	return hooks
}

func hasHook(annotation, hook string) bool {
	for _, h := range strings.Split(annotation, ",") {
		if strings.TrimSpace(h) == hook {
			return true
		}
	}
	return false
}

// health is item 4: every container of every service has a readiness probe,
// which is what a rolling update and `helm upgrade --wait` wait for.
func (k *checker) health(label string, ws []workload) {
	services, containers := 0, 0
	for _, w := range ws {
		if !w.service() || w.Hook != "" {
			continue
		}
		services++
		for _, ct := range w.Containers {
			containers++
			if !ct.Ready {
				k.c.problem(4, label, "%s, container %s, has no readinessProbe, so an update cannot tell when it is ready or that it never became so", w, ct.Name)
			}
		}
	}
	if services == 0 {
		k.c.problem(4, label, "the chart renders no Deployment, StatefulSet or DaemonSet")
	}
	if services > k.services {
		k.services, k.containers = services, containers
	}
}

// images is item 5: every image is fixed by the chart version.
func (k *checker) images(label string, ws []workload) {
	if k.byTag == nil {
		k.byTag, k.byDigest = map[string]bool{}, map[string]bool{}
	}
	for _, w := range ws {
		for _, ct := range w.all() {
			switch how, problem := pin(ct.Image); how {
			case "digest":
				k.byDigest[ct.Image] = true
			case "tag":
				k.byTag[ct.Image] = true
			default:
				k.c.problem(5, label, "%s, container %s: image %q %s, so the same chart version can start different code", w, ct.Name, ct.Image, problem)
			}
		}
	}
}

// literals notes the plainly written values whose path the chart's
// values.yaml does not have: Helm ignores a misspelt path without a word.
func (k *checker) literals() {
	if k.defaults == nil {
		return
	}
	check := func(where string, m map[string]Source) {
		for _, path := range sortedKeys(m) {
			if m[path].Plain && pathForm.MatchString(path) && !hasPath(k.defaults, path) {
				k.c.note(6, "", "%s.%s is not in the chart's values.yaml; Helm ignores a misspelt path silently", where, path)
			}
		}
	}
	check("values", k.d.Values)
	for _, name := range sortedKeys(k.d.Profiles) {
		check("profiles."+name+".values", k.d.Profiles[name].Values)
	}
	for _, name := range sortedKeys(k.d.Parts) {
		check("parts."+name+".values", k.d.Parts[name].Values)
	}
}

func (k *checker) summaries() {
	c := k.c
	if k.d != nil {
		c.summary[1] = fmt.Sprintf("%s read from the Secret named in %s", count(k.keysRead, "key"), k.d.Secret.Value)
		if k.secretsRead > 1 {
			c.summary[1] = fmt.Sprintf("%s read from %d Secrets, each named in a chart value", count(k.keysRead, "key"), k.secretsRead)
		}
		bundled := 0
		for _, n := range k.d.with(sortedKeys(k.d.Parts)).Needs {
			if n.Bundled != nil {
				bundled++
			}
		}
		if bundled == 0 {
			c.summary[2] = "the chart bundles none: every need is given as a connection"
		} else {
			c.summary[2] = count(bundled, "bundled need") + " switched off"
		}
		c.summary[6] = described(k.d)
	}
	if len(k.migrations) > 0 {
		c.summary[3] = strings.Join(sortedKeys(k.migrations), ", ")
	} else if k.d != nil {
		c.summary[3] = "the application has no database need, so nothing to migrate"
	}
	c.summary[4] = fmt.Sprintf("%s in %s", count(k.containers, "container"), count(k.services, "service"))
	switch tags, digests := len(k.byTag), len(k.byDigest); {
	case tags == 0 && digests > 0:
		c.summary[5] = count(digests, "image") + ", all by digest"
	case tags > 0:
		c.summary[5] = fmt.Sprintf("%s, %d by digest", count(tags+digests, "image"), digests)
		c.note(5, "", "%s fixed by tag only (%s); a registry lets a tag be moved to other code, a digest cannot", count(tags, "image is", "images are"), strings.Join(sortedKeys(k.byTag), ", "))
	}
}

// described counts what the description declares.
func described(d *Description) string {
	parts := []string{count(len(d.with(sortedKeys(d.Parts)).Needs), "need"), count(len(d.Inputs), "input")}
	if n := len(d.Profiles); n > 0 {
		parts = append(parts, count(n, "profile"))
	}
	if n := len(d.Parts); n > 0 {
		parts = append(parts, count(n, "part"))
	}
	return strings.Join(parts, ", ")
}

// count writes "1 key" or "3 keys"; a third argument is the plural when it
// is not the singular with an s.
func count(n int, noun string, plural ...string) string {
	if n == 1 {
		return "1 " + noun
	}
	if len(plural) > 0 {
		return fmt.Sprintf("%d %s", n, plural[0])
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// brief keeps the part of a Helm error that says what is wrong.
func brief(err error) string {
	lines := strings.Split(strings.TrimSpace(err.Error()), "\n")
	var kept []string
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "Use --debug") {
			continue
		}
		kept = append(kept, l)
	}
	if len(kept) > 6 {
		kept = append(kept[:6], "...")
	}
	return strings.Join(kept, " ")
}
