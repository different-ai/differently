package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	yamlv3 "go.yaml.in/yaml/v3"

	"github.com/different-ai/differently/internal/chart"
)

// differently render writes what differently apply would do for one stack
// into a folder (docs/stacks/render.md): each OpenTofu or Terraform
// configuration with its variables filled in, by the same renderers apply
// uses; Helm's values and rendered manifests on a cluster; and steps.yaml,
// the order apply takes and what it does between the configurations. It
// never holds a secret value: a Secret is written as its keys, each with
// where its value comes from (a reference, a need, generated once). The
// same stack renders the same bytes, so the folder diffs cleanly in git.
//
// differently apply --from takes the folder back, possibly edited: the
// same apply runs, in the same order and with the same checks, and every
// configuration and values file it hands to OpenTofu or Helm carries the
// edits (stack_render_edits.go).

const (
	renderManifestFile = "render.json"
	renderStepsFile    = "steps.yaml"
)

// stackRendering is one stack as render writes it.
type stackRendering struct {
	w     *stackWork
	files map[string][]byte
	steps []renderStep
	// standIns are the configurations rendered with a stand-in for what
	// only an earlier step makes (a group, a certificate, a need's
	// address): apply fills them in.
	standIns map[string]bool
}

// renderStep is one step of steps.yaml.
type renderStep struct {
	// Do says what the step does, in a sentence.
	Do string `yaml:"do"`
	// Config is the configuration it applies, a folder of the render;
	// Targets limit the plan to these addresses, as apply limits it.
	Config  string   `yaml:"config,omitempty"`
	Targets []string `yaml:"targets,omitempty"`
	// Vars are values the step gives the configuration that only an
	// earlier step knows.
	Vars map[string]string `yaml:"vars,omitempty"`
	// When is the condition the step runs on; empty for always.
	When string `yaml:"when,omitempty"`
	// Secrets are the Secrets the step writes: names, keys and where each
	// value comes from, never a value.
	Secrets []renderSecret `yaml:"secrets,omitempty"`
}

// renderSecret is one of the chart's Secrets as steps.yaml names it.
type renderSecret struct {
	Name  string      `yaml:"name"`
	Store string      `yaml:"store"`
	Keys  []renderKey `yaml:"keys"`
}

// renderKey is one key and where its value comes from.
type renderKey struct {
	Key  string `yaml:"key"`
	From string `yaml:"from"`
	// StoredAs is the secret the value is kept in, where the platform
	// keeps one secret per key.
	StoredAs string `yaml:"storedAs,omitempty"`
}

// renderManifest is render.json: what the folder was rendered from, and
// each file as it was rendered, which apply --from checks the folder and
// the stack against.
type renderManifest struct {
	Stack  string `json:"stack"`
	RunsOn string `json:"runsOn"`
	Why    string `json:"why"`
	Where  string `json:"where"`
	Chart  struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Release string `json:"release"`
		Digest  string `json:"digest,omitempty"`
	} `json:"chart"`
	// Images are the chart's images, each by the digest it is deployed as.
	Images map[string]string `json:"images,omitempty"`
	// Downtime is why applying stops the application for a while.
	Downtime []string `json:"downtime,omitempty"`
	// StandIns are the configurations that hold a stand-in for what an
	// earlier step makes; apply fills them in.
	StandIns []string `json:"standIns,omitempty"`
	// Files is each file the render wrote, by its sha256.
	Files map[string]string `json:"files"`
}

// stackRenderer is a platform that renders what its Apply does.
type stackRenderer interface {
	Render(ctx context.Context, w *stackWork, r *stackRendering) error
}

func renderCmd() *cobra.Command {
	var file, out string
	var overwrite bool
	cmd := &cobra.Command{
		Use:   "render STACK --out DIR",
		Short: "Write what differently apply would do for a stack: its Terraform, Helm's manifests and the steps",
		Long: `Writes what "differently apply" would do for one stack of the setup file
into a folder, for whichever platform it runs on (a Kubernetes cluster,
Amazon ECS, Google Cloud Run or Azure Container Apps):

  terraform/NAME/   each OpenTofu or Terraform configuration apply plans,
                    with its variables filled in: the one that holds
                    the needs and, on a container service, the platform's own
  helm/             on a cluster, the values Differently gives Helm and
                    the manifests Helm renders from them
  steps.yaml        the order apply takes, and what it does that Terraform
                    cannot do alone: the Secrets to the secret store, the
                    migration between two applies, the record of the version
  render.json       what the folder was rendered from, and each file's hash

It reads what diff reads and changes nothing. No file holds a secret
value. A Secret is written as its keys and where each value comes from.
The same stack renders the same bytes, so the folder can be committed and
reviewed.

differently apply --from DIR applies the folder, edited or not, in the
same order and with the same checks. You may also take the folder over and
run OpenTofu yourself, in the order steps.yaml gives. From then on, keeping
the stack working is yours (docs/stacks/render.md).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if out == "" {
				return errors.New("--out: name the folder to write the stack into")
			}
			file, err := setupFilePath(cmd, "file")
			if err != nil {
				return err
			}
			r, err := renderNamedStack(ctx(), file, args[0])
			if err != nil {
				return err
			}
			if err := r.write(out, overwrite); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Rendered stack %s on %s into %s: %d files.\n", args[0], r.w.platform.Name().Title(), out, len(r.files)+2)
			if len(r.standIns) > 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "%s hold a stand-in for what an earlier step makes; apply fills it in.\n", strings.Join(sortedKeysOf(r.standIns), ", "))
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", defaultApplyFile, "the setup file (default: the installation's differently.yaml)")
	cmd.Flags().StringVar(&out, "out", "", "the folder to write into: empty, or an earlier render of the same stack")
	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "replace files of an earlier render that were edited since")
	return cmd
}

// renderNamedStack reads one stack of the file as diff does and renders it.
func renderNamedStack(ctx context.Context, file, name string) (*stackRendering, error) {
	w, err := readStackForRender(ctx, file, name)
	if err != nil {
		return nil, err
	}
	return renderStack(ctx, w)
}

// readStackForRender reads one stack of the setup file as diff reads it.
func readStackForRender(ctx context.Context, file, name string) (*stackWork, error) {
	d, err := readApplyFile(file)
	if err != nil {
		return nil, err
	}
	if d.manifest == nil || len(d.manifest.Stacks) == 0 {
		return nil, fmt.Errorf("%s names no stacks", file)
	}
	if _, ok := d.manifest.Stacks[name]; !ok {
		return nil, fmt.Errorf("%s has no stack %s; it has %s", file, name, strings.Join(sortedKeysOf(d.manifest.Stacks), ", "))
	}
	w, _, err := readStack(ctx, d.manifest, file, name, stackServerFor(d))
	return w, err
}

// stackServerFor is the control plane a stack with a sandboxes need asks,
// with the pools and templates the file names.
func stackServerFor(d desired) *stackServer {
	srv := &stackServer{c: cli(), pools: map[string]string{}, templates: map[string]bool{}}
	for name, p := range d.manifest.Pools {
		srv.pools[name] = p.Adapter
	}
	for name := range d.manifest.Templates {
		srv.templates[name] = true
	}
	return srv
}

// renderStack renders a stack that was read: the needs, then the platform.
func renderStack(ctx context.Context, w *stackWork) (*stackRendering, error) {
	p, ok := w.platform.(stackRenderer)
	if !ok {
		return nil, fmt.Errorf("render does not know %s yet", w.platform.Name().Title())
	}
	r := &stackRendering{w: w, files: map[string][]byte{}, standIns: map[string]bool{}}
	if err := p.Render(ctx, w, r); err != nil {
		return nil, err
	}
	if err := r.checkNoSecrets(ctx); err != nil {
		return nil, err
	}
	return r, nil
}

// renderPath is where a configuration is written in the render, from the
// key of its state: stacks/S/NAME.tfstate is terraform/NAME, and
// shared/NAME.tfstate, which the target's stacks share, is
// terraform/shared/NAME.
func renderPath(key string) string {
	name := strings.TrimSuffix(filepath.Base(key), ".tfstate")
	if strings.HasPrefix(key, "shared/") {
		return "terraform/shared/" + name
	}
	return "terraform/" + name
}

// config adds a configuration's files under the key of its state.
func (r *stackRendering) config(key string, files map[string][]byte, standIn bool) string {
	dir := renderPath(key)
	for name, b := range files {
		r.files[dir+"/"+name] = b
	}
	if standIn {
		r.standIns[dir] = true
	}
	return dir
}

// step adds a step.
func (r *stackRendering) step(s renderStep) { r.steps = append(r.steps, s) }

// needs adds the needs' configuration, and the step that applies it, when
// the stack has one: its managed needs, and on a container service the
// stack identity the platform attaches.
func (r *stackRendering) needs() error {
	n := r.w.needs
	if n == nil || n.engine.InCluster {
		return nil
	}
	_, files, err := n.engine.Render(n.req)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return nil
	}
	dir := r.config("stacks/"+r.w.name+"/needs.tfstate", files, false)
	what := "Apply the needs: " + strings.Join(renderNeedWords(n), "; ")
	r.step(renderStep{Do: what, Config: dir})
	return nil
}

// renderNeedWords say what the needs' configuration makes.
func renderNeedWords(n *stackNeeds) []string {
	var out []string
	for _, role := range sortedKeysOf(n.words) {
		out = append(out, role+": "+n.words[role])
	}
	if id, ok, err := n.stackIdentity(); err == nil && ok {
		out = append(out, "the stack identity "+id.Name)
	}
	if len(out) == 0 {
		out = append(out, "the stack identity")
	}
	return out
}

// snapshotStep is the snapshot of each managed database before an update.
func (r *stackRendering) snapshotStep() {
	if r.w.needs == nil || r.w.dep.Profile == "evaluation" || len(r.w.needs.req.Needs) == 0 {
		return
	}
	r.step(renderStep{Do: "Snapshot each managed database before anything of the update touches it", When: "an update: the chart version, its source or a database setting changes"})
}

// secrets are the stack's Secrets as steps.yaml names them. store says
// where the platform keeps a Secret; storedAs, for a platform that keeps
// one secret per key, names it.
func (r *stackRendering) secrets(store func(secret string) string, storedAs func(secret, key string) string) []renderSecret {
	var out []renderSecret
	for _, s := range r.w.dep.AllSecrets() {
		rs := renderSecret{Name: s.Name, Store: store(s.Name)}
		for _, k := range s.Keys {
			rk := renderKey{Key: k.Key, From: keyFrom(k)}
			if storedAs != nil {
				rk.StoredAs = storedAs(s.Name, k.Key)
			}
			rs.Keys = append(rs.Keys, rk)
		}
		out = append(out, rs)
	}
	return out
}

// keyFrom says where a key's value comes from: never the value.
func keyFrom(k chart.KeyUse) string {
	switch k.From {
	case chart.Generated:
		return "generated once and kept"
	case chart.FromNeed:
		need := k.Need
		if len(k.Needs) > 0 {
			need = strings.Join(k.Needs, ", ")
		}
		return fmt.Sprintf("the %s of need %s", k.Field, need)
	case chart.Supplied:
		return k.Ref
	case chart.FromInput:
		return "an input of the stack"
	case chart.Empty:
		return "left empty"
	}
	return k.From
}

// connectionSteps are what apply does between the needs and the Secrets:
// the edge functions, the buckets' access keys and the sandboxes' project,
// each when the stack has one.
func (r *stackRendering) connectionSteps() {
	w := r.w
	for _, n := range w.dep.Needs {
		switch n.How {
		case "cloudflare", "vercel":
			r.step(renderStep{Do: fmt.Sprintf("Deploy the edge function of need %s on %s", n.Name, n.How)})
		case chart.Provided:
			r.step(renderStep{Do: fmt.Sprintf("Make the application's project and key for need %s on this installation", n.Name)})
		}
	}
	if w.needs != nil && len(w.needs.keyUsers) > 0 {
		r.step(renderStep{Do: "Make each managed bucket's access key, or keep the one in the stack's Secret when the cloud still has it", When: "a managed bucket hands out S3-compatible keys"})
	}
}

// retireStep is the last of every platform's apply.
func (r *stackRendering) retireStep() {
	if r.w.needs != nil && len(r.w.needs.keyUsers) > 0 {
		r.step(renderStep{Do: "Retire each bucket's older access keys, once every service runs with the new one", When: "a new access key was made"})
	}
}

// standInConnections are the connections render renders the chart with:
// each need's as far as it can be read without changing anything, and a
// stand-in for one only apply makes. standIn says a chart value takes one.
func renderConnections(ctx context.Context, w *stackWork) (map[string]chart.Connection, bool, error) {
	out := standInConnections(w.dep)
	real := map[string]bool{}
	for _, n := range w.dep.Needs {
		switch n.How {
		case chart.Existing:
			c, err := existingConnection(n)
			if err != nil {
				return nil, false, err
			}
			out[n.Name], real[n.Name] = c, true
		case chart.Container:
			// Only its address reaches a value; the password is made at
			// apply and goes to the Secret.
			c, err := chart.RunInCluster(w.name, n.Name, n.Type, w.dep.Namespace, "stand-in")
			if err != nil {
				return nil, false, fmt.Errorf("needs.%s: %w", n.Name, err)
			}
			out[n.Name], real[n.Name] = c.Connection, true
		case "cloudflare", "vercel":
			if e, ok := w.edges[n.Name]; ok && e.status.URL != "" {
				out[n.Name], real[n.Name] = chart.Connection{URL: e.status.URL}, true
			}
		}
	}
	if w.needs.exists() {
		managed, err := w.needs.connections(ctx, wantsCertificate(w.dep))
		if err != nil {
			return nil, false, fmt.Errorf("needs: %w", err)
		}
		for role, c := range managed {
			out[role], real[role] = c, true
		}
	}
	standIn := false
	for _, v := range w.dep.Values {
		if v.Need != "" && !real[v.Need] {
			standIn = true
		}
	}
	return out, standIn, nil
}

// manifest is render.json for the files rendered.
func (r *stackRendering) manifest() renderManifest {
	w := r.w
	var m renderManifest
	m.Stack, m.RunsOn, m.Why, m.Where = w.name, string(w.platform.Name()), w.choice.Why, w.at.Where
	m.Chart.Name, m.Chart.Version, m.Chart.Release, m.Chart.Digest = w.chartName, w.chartVersion, w.stack.Release, w.digest
	if len(w.images) > 0 {
		m.Images = map[string]string{}
		for ref, im := range w.images {
			m.Images[ref] = im.Ref
		}
	}
	for _, d := range w.downtime {
		m.Downtime = append(m.Downtime, d.Why)
	}
	m.StandIns = sortedKeysOf(r.standIns)
	m.Files = map[string]string{}
	for path, b := range r.all() {
		if path != renderManifestFile {
			m.Files[path] = fileHash(b)
		}
	}
	return m
}

func fileHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// stepsFile is steps.yaml.
func (r *stackRendering) stepsFile() []byte {
	w := r.w
	head := fmt.Sprintf(`# What differently apply does for stack %s on %s, in order.
# Written by differently render; differently apply --from <this folder> runs
# these steps with the files beside this one. Steps are what apply does, not
# an input: edit the configurations or the values, never the steps.
`, w.name, w.platform.Name().Title())
	var terraform, helm bool
	for path := range r.files {
		terraform = terraform || strings.HasPrefix(path, "terraform/")
		helm = helm || strings.HasPrefix(path, helmDir+"/")
	}
	if terraform || helm {
		head += "#\n# To run a step yourself (docs/stacks/render.md, no support promise):\n"
	}
	if terraform {
		head += "#   tofu -chdir=terraform/NAME init -backend-config=backend.hcl\n#   tofu -chdir=terraform/NAME apply -var differently_tool=tofu\n"
	}
	if helm {
		head += "#   the Helm step's command, from this folder\n"
	}
	var buf bytes.Buffer
	enc := yamlv3.NewEncoder(&buf)
	enc.SetIndent(2)
	doc := struct {
		Stack  string       `yaml:"stack"`
		RunsOn string       `yaml:"runsOn"`
		Steps  []renderStep `yaml:"steps"`
	}{w.name, string(w.platform.Name()), r.steps}
	if err := enc.Encode(doc); err != nil {
		panic(err) // plain strings and lists
	}
	return append([]byte(head), buf.Bytes()...)
}

// all is every file of the render but render.json.
func (r *stackRendering) all() map[string][]byte {
	out := map[string][]byte{renderStepsFile: r.stepsFile()}
	for path, b := range r.files {
		out[path] = b
	}
	return out
}

// write writes the render into dir: an empty or missing folder, or an
// earlier render of the same stack. A file an earlier render wrote and
// this one does not is removed; a file edited since the earlier render is
// replaced only with overwrite; a file no render wrote is left alone.
// Every file is read, written and removed through dir as a root, so
// nothing outside it is touched: not by a path in a render.json changed by
// hand, and not through a link inside the folder.
func (r *stackRendering) write(dir string, overwrite bool) error {
	files := r.all()
	m := r.manifest()
	mb, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	files[renderManifestFile] = append(mb, '\n')

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var old *renderManifest
	if b, err := root.ReadFile(renderManifestFile); err == nil {
		old = &renderManifest{}
		if err := json.Unmarshal(b, old); err != nil {
			return fmt.Errorf("%s: %s is not a render's: %w", dir, renderManifestFile, err)
		}
		if old.Stack != r.w.name {
			return fmt.Errorf("%s holds a render of stack %s; render stack %s into another folder", dir, old.Stack, r.w.name)
		}
		if err := checkRenderPaths(dir, old); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s: %w", dir, err)
	} else if entries, err := os.ReadDir(dir); err != nil {
		return err
	} else if len(entries) > 0 {
		return fmt.Errorf("%s is not empty and holds no render: name an empty folder", dir)
	}
	if old != nil {
		var edited []string
		for path, sum := range old.Files {
			b, err := root.ReadFile(filepath.FromSlash(path))
			if err == nil && fileHash(b) != sum && !bytes.Equal(b, files[path]) {
				edited = append(edited, path)
			}
		}
		sort.Strings(edited)
		if len(edited) > 0 && !overwrite {
			return fmt.Errorf("%s: %s %s edited since it was rendered, and rendering again replaces it. Commit or copy the edits, then render again with --overwrite", dir, strings.Join(edited, ", "), map[bool]string{true: "was", false: "were"}[len(edited) == 1])
		}
		for path := range old.Files {
			if _, still := files[path]; !still {
				if err := root.Remove(filepath.FromSlash(path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
			}
		}
	}
	for _, path := range sortedKeysOf(files) {
		name := filepath.FromSlash(path)
		if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		if err := root.WriteFile(name, files[path], 0o644); err != nil {
			return err
		}
	}
	return nil
}

// renderLayoutRE is the shape of every file a render writes but
// render.json: steps.yaml, Helm's two files, and the files of each
// configuration under terraform/.
var renderLayoutRE = regexp.MustCompile(`^(steps\.yaml|helm/(values|manifests)\.yaml|terraform/(shared/)?[a-z0-9-]+/[A-Za-z0-9_][A-Za-z0-9_.-]*)$`)

// checkRenderPaths refuses an earlier render whose render.json names a
// file a render does not write, such as one outside the folder: its paths
// are read and removed when the stack is rendered again.
func checkRenderPaths(dir string, old *renderManifest) error {
	var bad []string
	for path := range old.Files {
		if !renderLayoutRE.MatchString(path) || !filepath.IsLocal(filepath.FromSlash(path)) {
			bad = append(bad, fmt.Sprintf("%q", path))
		}
	}
	if len(bad) == 0 {
		return nil
	}
	sort.Strings(bad)
	return fmt.Errorf("%s: %s names %s, which a render does not write (steps.yaml, helm/, terraform/): it was changed by hand. Nothing was changed; restore %s from version control, or render into an empty folder", dir, renderManifestFile, strings.Join(bad, ", "), renderManifestFile)
}

// checkNoSecrets refuses a render that holds a value apply would write to
// a Secret: a supplied reference's value, a need's password or a
// connection's secret part, or a registry password. It is a check on the
// renderers, which put none there.
func (r *stackRendering) checkNoSecrets(ctx context.Context) error {
	var values []string
	add := func(v string) {
		if v = strings.TrimSpace(v); len(v) >= 6 {
			values = append(values, v)
		}
	}
	for _, s := range r.w.dep.AllSecrets() {
		for _, k := range s.Keys {
			if k.From == chart.Supplied && chart.IsReference(k.Ref) && !strings.HasPrefix(k.Ref, "secret:") {
				if v, err := readCredential(k.Ref); err == nil {
					add(v)
				}
			}
		}
	}
	for _, n := range r.w.dep.Needs {
		if n.How == chart.Existing && n.Bucket == nil && n.Existing != "" {
			if raw, err := readCredential(n.Existing); err == nil {
				if c, err := chart.ParseConnection(raw); err == nil {
					add(c.Password)
					if c.Password != "" {
						add(raw)
					}
				}
			}
		}
		if n.How == chart.Existing && n.Bucket != nil {
			if c, err := n.Bucket.Connection(readCredential); err == nil {
				add(c.SecretKey)
			}
		}
	}
	if r.w.stack.Registry != nil {
		if _, _, password, err := registrySignIn(r.w.stack); err == nil {
			add(password)
		}
	}
	if r.w.needs.exists() {
		if managed, err := r.w.needs.connections(ctx, nil); err == nil {
			for _, c := range managed {
				add(c.Password)
				add(c.SecretKey)
			}
		}
	}
	for path, b := range r.all() {
		for _, v := range values {
			if bytes.Contains(b, []byte(v)) {
				return fmt.Errorf("the render of %s would hold a secret value in %s, and was not written. This is a bug in Differently: please report it", r.w.name, path)
			}
		}
	}
	return nil
}

// applyFrom applies one stack from a folder render wrote: the stack is
// read and rendered again, the folder checked against it, then planned
// and applied as differently apply does, with the folder's edits carried
// onto what apply plans.
func applyFrom(cmd *cobra.Command, file, dir string, acceptDowntime bool) error {
	cx := ctx()
	b, err := os.ReadFile(filepath.Join(dir, renderManifestFile))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s holds no %s: give a folder differently render wrote", dir, renderManifestFile)
		}
		return err
	}
	var was renderManifest
	if err := json.Unmarshal(b, &was); err != nil || was.Stack == "" {
		return fmt.Errorf("%s/%s is not what differently render writes", dir, renderManifestFile)
	}
	d, err := readApplyFile(file)
	if err != nil {
		return err
	}
	if d.manifest == nil || d.manifest.Stacks[was.Stack].Release == "" {
		return fmt.Errorf("%s is a render of stack %s, which %s does not have", dir, was.Stack, file)
	}
	if why := ciNamedProblem(d.manifest.Stacks[was.Stack]); why != "" {
		return fmt.Errorf("stack %s cannot be applied from %s, and nothing was changed: %s", was.Stack, dir, why)
	}
	srv := stackServerFor(d)

	// The stack as it is now, rendered again: the folder must show it.
	w, _, err := readStack(cx, d.manifest, file, was.Stack, srv)
	if err != nil {
		return fmt.Errorf("stack %s cannot be deployed as written, and nothing was changed:\n%w", was.Stack, err)
	}
	now, err := renderStack(cx, w)
	if err != nil {
		return err
	}
	edits, err := loadRenderEdits(dir, now)
	if err != nil {
		return err
	}

	// Planned and applied as apply does, with the edits.
	stackEdits = edits
	defer func() { stackEdits = nil }()
	out := cmd.OutOrStdout()
	item, _, _ := planStack(cx, d.manifest, file, was.Stack, srv, true)
	items := []planned{item}
	if item.Action == actBlocked {
		printPlan(out, items)
		return fmt.Errorf("stack %s cannot be applied from %s; nothing was changed", was.Stack, dir)
	}
	if len(edits.edited) > 0 {
		fmt.Fprintf(out, "Applying stack %s from %s, with your edits to %s.\n", was.Stack, dir, strings.Join(sortedKeysOf(edits.edited), ", "))
	} else {
		fmt.Fprintf(out, "Applying stack %s from %s, as rendered.\n", was.Stack, dir)
	}
	if err := ciApplyProblems(items); err != nil {
		return err
	}
	if err := acceptItemsDowntime(cmd, items, acceptDowntime); err != nil {
		return err
	}
	if _, err := runPlan(cx, cli(), items, func(it planned) { printPlan(out, []planned{it}) }); err != nil {
		return err
	}
	if unused := edits.unused(); len(unused) > 0 {
		return fmt.Errorf("stack %s was applied, and no step planned %s, so %s not applied: check the folder against steps.yaml", was.Stack, strings.Join(unused, ", "), map[bool]string{true: "that edit was", false: "those edits were"}[len(unused) == 1])
	}
	fmt.Fprintf(out, "Applied stack %s from %s.\n", was.Stack, dir)
	printAppliedNext(cx, out, items)
	return nil
}
