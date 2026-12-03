package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/manifest"
)

// A stack is an application deployed from its Helm chart onto a target's
// cluster (the setup file's `stacks`). differently diff compares each one
// with its cluster; differently apply writes its Secret and runs Helm.
//
// Helm runs the containers and the chart's migration hook. Differently
// adds what the chart cannot do alone: where each need's connection comes
// from, the generated secrets, and the order of the steps. Secret values
// reach kubectl on its standard input and are never in an argument, a
// file or a line of output.

var (
	// chartRender renders a chart for the contract check.
	chartRender chart.Renderer = chart.Helm
	// stackProgress is where apply says what it is doing to a cluster.
	stackProgress io.Writer = os.Stderr
)

// stackWork is one stack, read and compared with its cluster.
type stackWork struct {
	name     string
	stack    chart.Stack
	dep      *chart.Deployment
	chartDir string
	// chartVersion is the version in the chart's own Chart.yaml.
	chartVersion string
	kube         string
	files        []string
	// installed is the chart version running now, "" when there is none.
	installed string
	// needs is the stack's managed needs, nil when it has none.
	needs *stackNeeds
}

// planStacks compares every stack in the file with its cluster. A stack
// that cannot be deployed as written is blocked, with the reason, like any
// other item apply cannot make match.
func planStacks(ctx context.Context, m *manifest.Manifest, file string) []planned {
	var items []planned
	for _, name := range manifest.Names(m.Stacks) {
		item := planned{Kind: "stack", Name: name}
		w, details, err := readStack(ctx, m, file, name)
		switch {
		case err != nil:
			item.Action, item.Details = actBlocked, strings.Split(err.Error(), "\n")
		case details == nil:
			continue // deployed and the same
		default:
			item.Action, item.Details = actCreate, details
			if w.installed != "" {
				item.Action = actChange
			}
			item.steps = []step{{run: func(ctx context.Context) error { return deployStack(ctx, w) }}}
		}
		items = append(items, item)
	}
	return items
}

// readStack works out what deploying one stack takes and what differs from
// the cluster. It returns nil details when nothing does. An error is why
// the stack cannot be deployed; it may hold several lines.
func readStack(ctx context.Context, m *manifest.Manifest, file, name string) (*stackWork, []string, error) {
	s := m.Stacks[name]
	w := &stackWork{name: name, stack: s}
	for _, tool := range []string{"helm", "kubectl"} {
		if _, err := toolLook(tool); err != nil {
			return nil, nil, fmt.Errorf("%s is not installed, and deploying a stack needs it", tool)
		}
	}
	root := filepath.Dir(manifest.RootFile(file))
	var err error
	if w.chartDir, err = stackChart(ctx, file, root, name, s); err != nil {
		return nil, nil, err
	}

	// The chart must meet the contract before anything is deployed from it.
	description := ""
	if s.Description != "" {
		description = beside(root, s.Description)
	}
	report, err := chart.Check(ctx, chart.Options{Dir: w.chartDir, Description: description, Render: chartRender})
	if err != nil {
		return nil, nil, err
	}
	w.chartVersion = report.Version
	if !report.Met {
		again := "differently chart check " + w.chartDir
		if description != "" {
			again += " --description " + description
		}
		lines := []string{fmt.Sprintf("the chart %s %s does not meet the chart contract (%s):", report.Chart, report.Version, again)}
		for _, it := range report.Items {
			for _, p := range it.Problems {
				lines = append(lines, fmt.Sprintf("%d. %s: %s", it.Number, it.Title, p))
			}
			if it.Status == chart.NotChecked {
				lines = append(lines, fmt.Sprintf("%d. %s: not checked, %s", it.Number, it.Title, it.Summary))
			}
		}
		return nil, nil, errors.New(strings.Join(lines, "\n"))
	}
	b, err := os.ReadFile(report.Description)
	if err != nil {
		return nil, nil, err
	}
	d, err := chart.Parse(b)
	if err != nil {
		return nil, nil, err
	}

	w.dep = d.Plan(name, s)
	problems := append([]string{}, w.dep.Problems...)
	for _, n := range w.dep.Needs {
		switch {
		case n.Type == "sandboxes":
			problems = append(problems, fmt.Sprintf("needs.%s: handing an application its own project and key on this installation is not built yet", n.Name))
		case n.How == chart.Container && !chart.CanRunInCluster(n.Type):
			problems = append(problems, fmt.Sprintf("needs.%s: Differently has no container for %s; give existing:", n.Name, n.Type))
		case n.How == chart.Existing && strings.HasPrefix(n.Existing, "secret:"):
			problems = append(problems, fmt.Sprintf("needs.%s.existing: a stored secret can be written to the server and never read back, so apply cannot copy it into the cluster. Use env:NAME or file:/path", n.Name))
		}
	}
	for _, k := range w.dep.Keys {
		if k.From == chart.Supplied && strings.HasPrefix(k.Ref, "secret:") {
			problems = append(problems, fmt.Sprintf("secrets.%s: a stored secret can be written to the server and never read back, so apply cannot copy it into the cluster. Use env:NAME or file:/path", k.Key))
		}
	}
	for _, f := range s.Files {
		path := beside(root, f)
		if _, err := os.Stat(path); err != nil {
			problems = append(problems, fmt.Sprintf("files: %s is not there", f))
		}
		w.files = append(w.files, path)
	}
	if len(problems) > 0 {
		return nil, nil, errors.New(strings.Join(problems, "\n"))
	}

	// The cluster.
	where := "kubectl context " + s.Context
	w.kube = s.Context
	if w.kube == "" {
		f, err := infraFromManifest(m)
		if err != nil {
			return nil, nil, err
		}
		for _, t := range f.Targets {
			if t.Name == s.Target {
				w.kube = f.infraContext(t)
			}
		}
		where = fmt.Sprintf("target %s (kubectl context %s)", s.Target, w.kube)
	}
	contexts, err := toolRun(ctx, "kubectl", "config", "get-contexts", "-o", "name")
	if err != nil {
		return nil, nil, fmt.Errorf("kubectl could not list its contexts: %w", err)
	}
	if !slices.Contains(strings.Fields(contexts), w.kube) {
		if s.Context != "" {
			return nil, nil, fmt.Errorf("kubectl has no context %s", w.kube)
		}
		return nil, nil, fmt.Errorf("kubectl is not connected to the cluster of target %s (no context %s): differently cloud apply creates the cluster and connects kubectl", s.Target, w.kube)
	}

	// What the cloud's own services would have to create or change.
	if w.needs, err = readNeeds(ctx, m, file, name, w.chartVersion, w.dep, s); err != nil {
		return nil, nil, fmt.Errorf("needs: %w", err)
	}
	needLines, refused := w.needs.details()
	if refused != nil {
		return nil, nil, refused
	}

	// What is there now.
	release, err := helmRelease(ctx, w.kube, w.dep.Namespace, name)
	if err != nil {
		return nil, nil, err
	}
	have, err := readSecret(ctx, w.kube, w.dep.Namespace, w.dep.Secret)
	if err != nil {
		return nil, nil, err
	}
	want, pending, err := w.staticValues()
	if err != nil {
		return nil, nil, err
	}

	if release == nil {
		return w, append(w.describe(where, want, pending), needLines...), nil
	}
	if release.status != "deployed" && release.status != "failed" {
		return nil, nil, fmt.Errorf("Helm says the release is %s: another install or update of it has not finished. helm status %s --kube-context %s -n %s shows it; if nothing is running, helm rollback %s --kube-context %s -n %s ends it",
			release.status, name, w.kube, w.dep.Namespace, name, w.kube, w.dep.Namespace)
	}
	w.installed = release.version
	if w.installed == "" {
		// The first install failed: nothing of the application runs.
		return w, append(append(w.describe(where, want, pending), needLines...), fmt.Sprintf("the last install, of %s, failed: applying tries again", release.attempt)), nil
	}
	var details []string
	if release.status == "failed" {
		details = append(details, fmt.Sprintf("last update: to %s, failed; %s is still running", release.attempt, w.installed))
	}
	if w.installed != w.chartVersion {
		if oldest := strings.TrimSpace(strings.TrimPrefix(d.Update.From, ">=")); olderThan(w.installed, oldest) {
			return nil, nil, fmt.Errorf("version %s is installed and this chart takes updates from %s on: update to %s first", w.installed, oldest, oldest)
		}
		details = append(details, fmt.Sprintf("version: %s → %s", w.installed, w.chartVersion))
	}
	now, err := releaseValues(ctx, w.kube, w.dep.Namespace, name)
	if err != nil {
		return nil, nil, err
	}
	for _, path := range sortedUnion(want, now) {
		a, inNow := now[path]
		b, inWant := want[path]
		switch {
		case pending[path]:
			// Known only once the need's connection is read, at apply.
		case inNow && !inWant:
			details = append(details, fmt.Sprintf("values.%s: %s → (unset)", path, a))
		case !inNow:
			details = append(details, fmt.Sprintf("values.%s: (unset) → %s", path, b))
		case a != b:
			details = append(details, fmt.Sprintf("values.%s: %s → %s", path, a, b))
		}
	}
	var missing []string
	for _, k := range w.dep.Keys {
		if _, ok := have[k.Key]; !ok {
			missing = append(missing, k.Key)
		}
	}
	if len(missing) > 0 {
		details = append(details, fmt.Sprintf("secret keys: (missing) → %s", strings.Join(missing, ", ")))
	}
	details = append(details, needLines...)
	if len(details) > 0 && w.installed != w.chartVersion {
		details = append(details, "migration: "+migrationWords(d))
	}
	return w, details, nil
}

// describe says what a first install does, a line for each thing a person
// would want to check before agreeing to it.
func (w *stackWork) describe(where string, values map[string]string, pending map[string]bool) []string {
	p := w.dep
	version := w.chartVersion
	lines := []string{fmt.Sprintf("chart %s %s on %s, namespace %s", w.stack.Release, version, where, p.Namespace)}
	size := "profile " + p.Profile
	if p.Profile == "" {
		size = "the chart's default size"
	}
	if len(p.Parts) > 0 {
		size += ", with " + strings.Join(p.Parts, ", ")
	}
	lines = append(lines, size)
	for _, n := range p.Needs {
		what := strings.TrimSpace(n.Type + " " + n.Version)
		switch n.How {
		case chart.Existing:
			lines = append(lines, fmt.Sprintf("%s: your own %s, its connection read from %s; nothing is created", n.Name, what, n.Existing))
		case chart.Container:
			lines = append(lines, fmt.Sprintf("%s: %s in a container in the cluster, for trying the application out: one pod, no backups", n.Name, what))
		case chart.Managed:
			lines = append(lines, fmt.Sprintf("%s: %s", n.Name, w.needs.words[n.Name]))
		case chart.Unused:
			lines = append(lines, fmt.Sprintf("%s: not used", n.Name))
		}
	}
	count := map[string]int{}
	for _, k := range p.Keys {
		count[k.From]++
	}
	var kinds []string
	for _, kv := range []struct{ from, words string }{
		{chart.Generated, "generated once and kept"}, {chart.FromNeed, "from a need's connection"}, {chart.Supplied, "from your references"},
		{chart.FromInput, "from the inputs"}, {chart.Empty, "left empty"},
	} {
		if n := count[kv.from]; n > 0 {
			kinds = append(kinds, fmt.Sprintf("%d %s", n, kv.words))
		}
	}
	lines = append(lines, fmt.Sprintf("Secret %s: %d keys (%s)", p.Secret, len(p.Keys), strings.Join(kinds, ", ")))
	for _, path := range sortedKeysOf(values) {
		lines = append(lines, fmt.Sprintf("values.%s = %s", path, values[path]))
	}
	for _, path := range sortedKeysOf(pending) {
		lines = append(lines, fmt.Sprintf("values.%s = (from the need, read at apply)", path))
	}
	if len(w.files) > 0 {
		lines = append(lines, "then your values files: "+strings.Join(w.stack.Files, ", "))
	}
	return lines
}

func migrationWords(d *chart.Description) string {
	m := d.Update.Migration
	if m == nil {
		return "none: the application has no database"
	}
	words := "runs to completion before the new version starts"
	if m.Rolling != nil && !*m.Rolling {
		words += "; the old version's code does not work on the new schema"
	}
	if m.Reversible != nil && !*m.Reversible {
		words += "; it cannot be undone, so going back means restoring a backup"
	}
	return words
}

// staticValues is the chart values Helm will be given, flattened to
// path → text, with the customer's files merged last as Helm merges them.
// pending names the paths whose value comes from a need's connection.
func (w *stackWork) staticValues() (map[string]string, map[string]bool, error) {
	nested := map[string]any{}
	pending := map[string]bool{}
	for _, v := range w.dep.Values {
		if v.Need != "" {
			pending[v.Path] = true
			continue
		}
		setValue(nested, v.Path, v.Value)
	}
	for _, f := range w.files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, nil, err
		}
		var more map[string]any
		if err := yaml.Unmarshal(b, &more); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", f, err)
		}
		mergeValues(nested, more)
	}
	flat := map[string]string{}
	flattenValues("", nested, flat)
	for path := range pending {
		delete(flat, path)
	}
	return flat, pending, nil
}

func setValue(m map[string]any, path string, v any) {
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

// mergeValues merges src over dst the way Helm merges values files: maps
// key by key, anything else replaced.
func mergeValues(dst, src map[string]any) {
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				mergeValues(dm, sm)
				continue
			}
		}
		dst[k] = v
	}
}

func flattenValues(prefix string, v any, out map[string]string) {
	if m, ok := v.(map[string]any); ok && len(m) > 0 {
		for k, x := range m {
			key := k
			if prefix != "" {
				key = prefix + "." + k
			}
			flattenValues(key, x, out)
		}
		return
	}
	if prefix == "" {
		return
	}
	switch x := v.(type) {
	case string:
		out[prefix] = x
	case nil:
		out[prefix] = "null"
	default:
		b, _ := json.Marshal(x)
		out[prefix] = string(b)
	}
}

func sortedKeysOf[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedUnion(a, b map[string]string) []string {
	seen := map[string]bool{}
	for k := range a {
		seen[k] = true
	}
	for k := range b {
		seen[k] = true
	}
	return sortedKeysOf(seen)
}

// olderThan compares two versions by major, minor and patch.
func olderThan(version, than string) bool {
	parse := func(s string) [3]int {
		var out [3]int
		s = strings.TrimPrefix(s, "v")
		s, _, _ = strings.Cut(s, "-")
		s, _, _ = strings.Cut(s, "+")
		for i, part := range strings.SplitN(s, ".", 3) {
			fmt.Sscanf(part, "%d", &out[i])
		}
		return out
	}
	a, b := parse(version), parse(than)
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// stackChart returns the folder of the stack's chart: a folder beside the
// setup file, or an oci:// chart pulled into the cache.
//
// beside is a path the setup file names: as written when it is absolute,
// else from the setup file's folder.
func beside(root, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(root, path)
}

func stackChart(ctx context.Context, file, root, name string, s chart.Stack) (string, error) {
	if !strings.HasPrefix(s.Release, "oci://") {
		dir := beside(root, s.Release)
		if _, err := os.Stat(filepath.Join(dir, "Chart.yaml")); err != nil {
			return "", fmt.Errorf("release: %s holds no Chart.yaml; give a chart's folder, or an oci:// address with a version", s.Release)
		}
		return dir, nil
	}
	if s.Version == "" {
		return "", errors.New("version: say which chart version to deploy")
	}
	cache, err := manifest.CacheDir(file)
	if err != nil {
		return "", err
	}
	into := filepath.Join(cache, "charts", name, s.Version)
	if dir := pulledChart(into); dir != "" {
		return dir, nil
	}
	if err := os.MkdirAll(into, 0o755); err != nil {
		return "", err
	}
	fmt.Fprintf(stackProgress, "Pulling %s %s\n", s.Release, s.Version)
	if _, err := installExec(ctx, "pull the chart "+s.Release, nil, "helm", "pull", s.Release, "--version", s.Version, "--untar", "--untardir", into); err != nil {
		return "", err
	}
	if dir := pulledChart(into); dir != "" {
		return dir, nil
	}
	return "", fmt.Errorf("helm pulled %s %s and left no chart in %s", s.Release, s.Version, into)
}

// pulledChart finds the chart helm untarred into dir: one folder, named
// for the chart.
func pulledChart(dir string) string {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() {
			if _, err := os.Stat(filepath.Join(dir, e.Name(), "Chart.yaml")); err == nil {
				return filepath.Join(dir, e.Name())
			}
		}
	}
	return ""
}

// installedRelease is a release as Helm has it.
type installedRelease struct {
	// version is the chart version of the last revision that deployed, ""
	// when none did. After a failed update it is the version still running.
	version string
	// status is the latest revision's: deployed, failed, pending-upgrade...
	status string
	// attempt is the chart version of the latest revision.
	attempt string
}

// chartVersionOf takes "openwork-ee-0.18.46" apart: the version is what
// follows the first hyphen that a digit comes after.
func chartVersionOf(chartName string) string {
	for i := 1; i < len(chartName); i++ {
		if chartName[i-1] == '-' && chartName[i] >= '0' && chartName[i] <= '9' {
			return chartName[i:]
		}
	}
	return chartName
}

// helmRelease is the release as Helm has it, nil when there is none.
func helmRelease(ctx context.Context, kube, namespace, name string) (*installedRelease, error) {
	// Helm 3 hides some states without --all and Helm 4 has no --all, so
	// the states are named.
	out, err := toolRun(ctx, "helm", "list", "--kube-context", kube, "--namespace", namespace, "--filter", "^"+name+"$", "--deployed", "--failed", "--pending", "--uninstalling", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("helm could not read the cluster: %w", err)
	}
	var list []struct {
		Name   string `json:"name"`
		Chart  string `json:"chart"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("helm list answered something that is not a list of releases: %w", err)
	}
	if len(list) == 0 {
		return nil, nil
	}
	r := &installedRelease{status: list[0].Status, attempt: chartVersionOf(list[0].Chart)}
	if r.status == "deployed" {
		r.version = r.attempt
		return r, nil
	}
	// The list shows the latest revision. After an update that failed, the
	// one before it is still what runs.
	out, err = toolRun(ctx, "helm", "history", name, "--kube-context", kube, "--namespace", namespace, "--max", "50", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("helm could not read the history of %s: %w", name, err)
	}
	var history []struct {
		Chart  string `json:"chart"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(out), &history); err != nil {
		return nil, fmt.Errorf("helm history answered something that is not a list of revisions: %w", err)
	}
	for _, h := range history {
		if h.Status == "deployed" {
			r.version = chartVersionOf(h.Chart)
		}
	}
	return r, nil
}

// releaseValues is the values the release was last given, flattened.
func releaseValues(ctx context.Context, kube, namespace, name string) (map[string]string, error) {
	out, err := toolRun(ctx, "helm", "get", "values", name, "--kube-context", kube, "--namespace", namespace, "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("helm could not read the release's values: %w", err)
	}
	var nested map[string]any
	_ = json.Unmarshal([]byte(out), &nested)
	flat := map[string]string{}
	flattenValues("", nested, flat)
	return flat, nil
}

// readSecret returns a Secret's data, nil when it does not exist. The
// values stay in memory: the caller compares and re-writes them, and
// prints only key names.
func readSecret(ctx context.Context, kube, namespace, name string) (map[string][]byte, error) {
	out, err := toolRun(ctx, "kubectl", "--context", kube, "--namespace", namespace, "get", "secret", name, "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("kubectl could not read the cluster: %w", err)
	}
	if strings.TrimSpace(out) == "" {
		return nil, nil
	}
	var secret struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &secret); err != nil {
		return nil, fmt.Errorf("kubectl's answer for Secret %s does not read", name)
	}
	data := map[string][]byte{}
	for k, v := range secret.Data {
		b, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			return nil, fmt.Errorf("Secret %s, key %s: not base64", name, k)
		}
		data[k] = b
	}
	return data, nil
}

// kubectlApply applies objects given on standard input, so a Secret's
// values are never in an argument.
func kubectlApply(ctx context.Context, step, kube string, objects ...map[string]any) error {
	list := map[string]any{"apiVersion": "v1", "kind": "List", "items": objects}
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	_, err = installExec(ctx, step, b, "kubectl", "--context", kube, "apply", "-f", "-")
	return err
}

func secretObject(namespace, name, stack string, data map[string][]byte) map[string]any {
	encoded := map[string]any{}
	for k, v := range data {
		encoded[k] = base64.StdEncoding.EncodeToString(v)
	}
	return map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata": map[string]any{"name": name, "namespace": namespace, "labels": map[string]any{
			"app.kubernetes.io/managed-by": "differently", "differently.dev/stack": stack}},
		"data": encoded}
}

// deployStack makes the cluster match one stack: the namespace, the needs
// that run as containers, the Secret, then Helm.
func deployStack(ctx context.Context, w *stackWork) error {
	p := w.dep
	say := func(format string, a ...any) { fmt.Fprintf(stackProgress, "  "+format+"\n", a...) }

	if err := kubectlApply(ctx, "create the namespace "+p.Namespace, w.kube,
		map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": p.Namespace}}); err != nil {
		return err
	}

	read := func(ref string) (string, error) { return config.ParseCredentialRef(ref).Resolve() }
	connections := map[string]chart.Connection{}
	if w.needs != nil {
		// The chart asks for a need's certificate bundle by naming the field.
		wants := map[string]bool{}
		for _, k := range p.Keys {
			wants[k.Need] = wants[k.Need] || k.Field == "caCertificate"
		}
		managed, err := w.needs.apply(ctx, say, wants)
		if err != nil {
			return fmt.Errorf("needs: %w", err)
		}
		for role, c := range managed {
			connections[role] = c
		}
	}
	for _, n := range p.Needs {
		switch n.How {
		case chart.Existing:
			raw, err := read(n.Existing)
			if err != nil {
				return fmt.Errorf("needs.%s.existing: %w", n.Name, err)
			}
			c, err := chart.ParseConnection(raw)
			if err != nil {
				return fmt.Errorf("needs.%s.existing (%s): %w", n.Name, n.Existing, err)
			}
			connections[n.Name] = c
		case chart.Container:
			c, err := runContainerNeed(ctx, w, n, say)
			if err != nil {
				return err
			}
			connections[n.Name] = c
		}
	}

	have, err := readSecret(ctx, w.kube, p.Namespace, p.Secret)
	if err != nil {
		return err
	}
	data, changed, err := p.SecretData(have, connections, read)
	if err != nil {
		return err
	}
	if len(changed) > 0 || have == nil {
		say("Writing Secret %s (%s)", p.Secret, strings.Join(changed, ", "))
		if err := kubectlApply(ctx, "write the Secret "+p.Secret, w.kube, secretObject(p.Namespace, p.Secret, w.name, data)); err != nil {
			return err
		}
	}

	values, err := p.HelmValues(connections)
	if err != nil {
		return err
	}
	b, err := yaml.Marshal(values)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp("", "differently-stack-values-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	args := []string{"upgrade", "--install", w.name, w.chartDir, "--kube-context", w.kube, "--namespace", p.Namespace, "--values", f.Name()}
	for _, file := range w.files {
		args = append(args, "--values", file)
	}
	args = append(args, "--wait", "--timeout", "15m")
	switch w.installed {
	case "":
		say("Installing %s %s with Helm; the migration runs first", w.name, w.chartVersion)
	case w.chartVersion:
		say("Changing %s %s with Helm", w.name, w.chartVersion)
	default:
		say("Updating %s from %s to %s with Helm; the migration runs first", w.name, w.installed, w.chartVersion)
	}
	// A snapshot of each managed database before a migration may change it.
	// A trial has no data worth one.
	snapshots := ""
	if w.needs != nil && w.installed != "" && w.installed != w.chartVersion && p.Profile != "evaluation" {
		taken, err := w.needs.snapshot(ctx, say)
		if err != nil {
			return err
		}
		for _, role := range sortedKeysOf(taken) {
			snapshots += fmt.Sprintf(". The %s as it was before this update is in the snapshot %s", role, taken[role])
		}
	}
	if _, err := installExec(ctx, "helm upgrade --install "+w.name, nil, "helm", args...); err != nil {
		return fmt.Errorf("%w. Nothing is rolled back: helm status %s --kube-context %s -n %s says where it stopped, and a failed migration Job keeps its log%s", err, w.name, w.kube, p.Namespace, snapshots)
	}

	// A Secret that changed under a running release restarts nothing by
	// itself, and the pods read it only when they start.
	if w.installed != "" && len(changed) > 0 {
		say("Restarting the services so they read the new Secret")
		if _, err := installExec(ctx, "restart the services of "+w.name, nil, "kubectl", "--context", w.kube, "--namespace", p.Namespace,
			"rollout", "restart", "deployment,statefulset", "--selector", "app.kubernetes.io/instance="+w.name); err != nil {
			return err
		}
	}
	return nil
}

// runContainerNeed runs a need as a container in the stack's namespace
// and waits for it. The password is made once and kept in the container's
// own Secret.
func runContainerNeed(ctx context.Context, w *stackWork, n chart.NeedUse, say func(string, ...any)) (chart.Connection, error) {
	p := w.dep
	name := w.name + "-" + n.Name
	have, err := readSecret(ctx, w.kube, p.Namespace, name)
	if err != nil {
		return chart.Connection{}, err
	}
	password := string(have["password"])
	if password == "" {
		if password, err = chart.NewPassword(); err != nil {
			return chart.Connection{}, err
		}
	}
	c, err := chart.RunInCluster(w.name, n.Name, n.Type, p.Namespace, password)
	if err != nil {
		return chart.Connection{}, fmt.Errorf("needs.%s: %w", n.Name, err)
	}
	say("Running %s as a container (%s)", n.Name, c.Workload)
	if c.Secret != nil && have == nil {
		if err := kubectlApply(ctx, "write the Secret "+name, w.kube, c.Secret); err != nil {
			return chart.Connection{}, err
		}
	}
	if err := kubectlApply(ctx, "run "+c.Workload, w.kube, c.Objects...); err != nil {
		return chart.Connection{}, err
	}
	if _, err := installExec(ctx, "wait for "+c.Workload, nil, "kubectl", "--context", w.kube, "--namespace", p.Namespace,
		"rollout", "status", c.Workload, "--timeout", "5m"); err != nil {
		return chart.Connection{}, err
	}
	return c.Connection, nil
}
