package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/cloudrun"
	"github.com/different-ai/differently/internal/tfrun"
)

// cloudRunPlatform runs a stack on Google Cloud Run in the target's
// project (docs/stacks/platforms.md). internal/platform/cloudrun writes the
// OpenTofu or Terraform configuration from the chart as it renders with the
// stack's values; this plans and applies it through internal/tfrun, with
// its state in the target's bucket, writes each secret's value with gcloud
// from a file only the user can read, runs the migration as a Cloud Run job
// and waits for it, and reads what Cloud Run reports.
//
// What is installed is what Cloud Run serves: each revision carries the
// chart, its version and its source as annotations. The values the release
// was given, the keys generated in each Secret and the secret versions the
// services read are kept beside the state, in the release record.
type cloudRunPlatform struct{}

func (cloudRunPlatform) Name() platform.Name { return platform.CloudRun }

func (cloudRunPlatform) Tools() []string { return []string{"gcloud"} }

// cloudPlace is where on the target's cloud a stack off a cluster runs.
type cloudPlace struct {
	Installation string
	// Target is the target as OpenTofu and the cloud's CLI reach it.
	Target tfrun.Target
	// Number is the project's number; Region and Zone are where the stack
	// runs and where a Filestore share is.
	Number, Region, Zone string
}

var (
	gcpZoneOf   = regexp.MustCompile(`^([a-z]+-[a-z]+[0-9]+)-[a-z]$`)
	projectNoRE = regexp.MustCompile(`^[0-9]{1,20}$`)
)

// Locate is the target's project, its number and its region. A location
// that is a zone is where a Filestore share goes; a region's is its zone b.
func (cloudRunPlatform) Locate(ctx context.Context, m *manifest.Manifest, name string, s chart.Stack) (stackPlace, error) {
	if s.Target == "" {
		return stackPlace{}, fmt.Errorf("Cloud Run runs a stack in a target's Google Cloud project, and stack %s names no target", name)
	}
	f, err := infraFromManifest(m)
	if err != nil {
		return stackPlace{}, err
	}
	var t *infraTarget
	for i := range f.Targets {
		if f.Targets[i].Name == s.Target {
			t = &f.Targets[i]
		}
	}
	if t == nil {
		return stackPlace{}, fmt.Errorf("target %s is not one of the file's targets", s.Target)
	}
	if t.Cloud != "gcp" {
		return stackPlace{}, fmt.Errorf("target %s is on %s, and Cloud Run is Google Cloud's", t.Name, t.Cloud)
	}
	at := &cloudPlace{Installation: m.Installation,
		Target: tfrun.Target{Name: t.Name, Cloud: t.Cloud, Account: t.Account, Location: t.Location, Identity: t.Identity}}
	at.Region, at.Zone = t.Location, t.Location+"-b"
	if z := gcpZoneOf.FindStringSubmatch(t.Location); z != nil {
		at.Region, at.Zone = z[1], t.Location
	}
	out, err := toolRun(ctx, "gcloud", at.gcloud("projects", "describe", t.Account, "--format=value(projectNumber)")...)
	if err != nil {
		return stackPlace{}, fmt.Errorf("gcloud could not read the project %s of target %s: %w", t.Account, t.Name, err)
	}
	if at.Number = strings.TrimSpace(out); !projectNoRE.MatchString(at.Number) {
		return stackPlace{}, fmt.Errorf("gcloud gave %q for the number of project %s", at.Number, t.Account)
	}
	return stackPlace{Platform: platform.CloudRun, Stack: name, Namespace: stackNamespace(name, s), Target: s.Target, Cloud: at,
		Where: fmt.Sprintf("target %s (Cloud Run, project %s, %s)", t.Name, t.Account, at.Region)}, nil
}

// gcloud is args for the target's project and sign-in, which never asks.
func (c *cloudPlace) gcloud(args ...string) []string {
	out := append(slices.Clone(args), "--project="+c.Target.Account, "--quiet")
	if c.Target.Identity != "" {
		out = append(out, "--account="+c.Target.Identity)
	}
	return out
}

// run is args for a Cloud Run command in the stack's region.
func (c *cloudPlace) run(args ...string) []string {
	return c.gcloud(append([]string{"run"}, append(args, "--region="+c.Region)...)...)
}

// tf is the stack's configuration on Cloud Run: dir's files, its state in
// the target's bucket.
func (c *cloudPlace) tf(stack, dir string) tfrun.Config {
	return tfrun.Config{Installation: c.Installation, Target: c.Target, Key: "stacks/" + stack + "/cloud-run.tfstate", Dir: dir,
		What: "stack " + stack + " on Cloud Run"}
}

// record is the address of the stack's release record, beside its state.
func (c *cloudPlace) record(stack string) string {
	return "gs://" + tfrun.StateBucket(c.tf(stack, "")) + "/stacks/" + stack + "/cloud-run/release.json"
}

func cloudRunEngine() *tfrun.Engine {
	return &tfrun.Engine{Run: infraTerraformRunner, Tool: cliTerraformTool(), Progress: stackProgress}
}

// cloudRunRecord is what Differently keeps of a stack on Cloud Run that
// Cloud Run does not: never a secret's value.
type cloudRunRecord struct {
	// Values are the chart values the release was last given, flattened.
	Values map[string]string `json:"values,omitempty"`
	// Secrets are, by Secret, the keys generated in it, the sandboxes
	// needs' key IDs and the version of each key's secret.
	Secrets map[string]cloudRunSecret `json:"secrets,omitempty"`
	// Registry is the version of the registry password's secret.
	Registry string `json:"registry,omitempty"`
	// Hosts are the names the load balancer answers, and Address its
	// address, as the last apply left them: what a DNS entry naming the
	// stack points at it.
	Hosts   []string `json:"hosts,omitempty"`
	Address string   `json:"address,omitempty"`
}

type cloudRunSecret struct {
	Made   []string `json:"made,omitempty"`
	KeyIDs string   `json:"keyIDs,omitempty"`
	// Written is the record of written keys (writtenAnnotation), always
	// written, even empty: nil means a record from before it was kept.
	Written []string `json:"written"`
	// Versions are the version of each key's secret the services read:
	// every key whose secret Differently made and wrote.
	Versions map[string]string `json:"versions,omitempty"`
}

func readCloudRunRecord(ctx context.Context, at stackPlace) (*cloudRunRecord, error) {
	out, err := toolRun(ctx, "gcloud", at.Cloud.gcloud("storage", "cat", at.Cloud.record(at.Stack))...)
	if err != nil {
		if googleNotFound(err) {
			return &cloudRunRecord{}, nil
		}
		return nil, fmt.Errorf("gcloud could not read the release record of stack %s: %w", at.Stack, err)
	}
	var r cloudRunRecord
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return nil, fmt.Errorf("%s is not a release record: %w", at.Cloud.record(at.Stack), err)
	}
	return &r, nil
}

func writeCloudRunRecord(ctx context.Context, at stackPlace, r *cloudRunRecord) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	path, done, err := privateFile(b)
	if err != nil {
		return err
	}
	defer done()
	_, err = installExec(ctx, "write the release record of stack "+at.Stack, nil, "gcloud", at.Cloud.gcloud("storage", "cp", path, at.Cloud.record(at.Stack))...)
	return err
}

// privateFile writes b to a file only the user can read, for a command
// that takes a file, and returns it with what removes it.
func privateFile(b []byte) (string, func(), error) {
	f, err := os.CreateTemp("", "differently-cloud-run-*")
	if err != nil {
		return "", nil, err
	}
	done := func() { os.Remove(f.Name()) }
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		done()
		return "", nil, err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		done()
		return "", nil, err
	}
	if err := f.Close(); err != nil {
		done()
		return "", nil, err
	}
	return f.Name(), done, nil
}

// googleNotFound says a gcloud error is Google Cloud saying the thing is not
// there.
// googleAPIOff says gcloud refused because the project has the API turned
// off, in any of the ways gcloud words it.
func googleAPIOff(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "SERVICE_DISABLED") || strings.Contains(msg, "has not been used in project") || strings.Contains(msg, "not enabled on project")
}

func googleNotFound(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "NOT_FOUND") || strings.Contains(msg, "not found") || strings.Contains(msg, "No URLs matched") || strings.Contains(msg, "404")
}

// cloudRunObject is what gcloud's JSON says of a service, a revision or a
// job: Cloud Run's Knative-style objects.
type cloudRunObject struct {
	Metadata struct {
		Name        string            `json:"name"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
		Created     time.Time         `json:"creationTimestamp"`
	} `json:"metadata"`
	Spec struct {
		Template struct {
			Metadata struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		Conditions []struct {
			Type, Status, Message string
		} `json:"conditions"`
		LatestReady   string `json:"latestReadyRevisionName"`
		LatestCreated string `json:"latestCreatedRevisionName"`
		Traffic       []struct {
			Revision string `json:"revisionName"`
			Percent  int    `json:"percent"`
		} `json:"traffic"`
		Succeeded int `json:"succeededCount"`
		Failed    int `json:"failedCount"`
	} `json:"status"`
}

func (o cloudRunObject) ready() (bool, string) {
	for _, c := range o.Status.Conditions {
		if c.Type == "Ready" || c.Type == "Completed" {
			return c.Status == "True", c.Message
		}
	}
	return false, "Cloud Run reports no Ready condition"
}

// serving is the revision a service sends its requests to, "" when it
// splits them.
func (o cloudRunObject) serving() string {
	for _, t := range o.Status.Traffic {
		if t.Percent == 100 {
			return t.Revision
		}
	}
	return ""
}

// cloudRunList lists the stack's services, revisions or jobs.
func cloudRunList(ctx context.Context, at stackPlace, what string) ([]cloudRunObject, error) {
	out, err := toolRun(ctx, "gcloud", at.Cloud.run(what, "list", "--filter=metadata.labels."+cloudrun.StackLabel+"="+at.Stack, "--format=json")...)
	if err != nil && googleAPIOff(err) {
		// Nothing runs on Cloud Run in a project where its API is off: a
		// stack on a cluster asks before its first install.
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("gcloud could not list the %s of stack %s: %w", what, at.Stack, err)
	}
	var all []cloudRunObject
	if err := json.Unmarshal([]byte(out), &all); err != nil {
		return nil, fmt.Errorf("gcloud run %s list: %w", what, err)
	}
	var mine []cloudRunObject
	for _, o := range all {
		if o.Metadata.Labels[cloudrun.InstallationLabel] == at.Cloud.Installation {
			mine = append(mine, o)
		}
	}
	sort.Slice(mine, func(i, j int) bool { return mine[i].Metadata.Name < mine[j].Metadata.Name })
	return mine, nil
}

// Installed is what the stack's services serve, as their revisions'
// annotations say: the version of the revision each serves, and the
// version of the one each last made. A stack of jobs alone is its jobs'.
func (cloudRunPlatform) Installed(ctx context.Context, at stackPlace, _ string) (*installedRelease, error) {
	services, err := cloudRunList(ctx, at, "services")
	if err != nil {
		return nil, err
	}
	if len(services) == 0 {
		jobs, err := cloudRunList(ctx, at, "jobs")
		if err != nil || len(jobs) == 0 {
			return nil, err
		}
		a := jobs[0].Spec.Template.Metadata.Annotations
		return &installedRelease{version: a[cloudrun.VersionAnnotation], status: "deployed", attempt: a[cloudrun.VersionAnnotation], source: a[cloudrun.SourceAnnotation]}, nil
	}
	revisions, err := cloudRunList(ctx, at, "revisions")
	if err != nil {
		return nil, err
	}
	byName := map[string]cloudRunObject{}
	for _, r := range revisions {
		byName[r.Metadata.Name] = r
	}
	rel := &installedRelease{status: "deployed"}
	for i, s := range services {
		serving, latest := byName[s.serving()], byName[s.Status.LatestCreated]
		version := serving.Metadata.Annotations[cloudrun.VersionAnnotation]
		if i == 0 {
			rel.version, rel.source = version, serving.Metadata.Annotations[cloudrun.SourceAnnotation]
			rel.attempt = latest.Metadata.Annotations[cloudrun.VersionAnnotation]
		}
		if version != rel.version || s.serving() != s.Status.LatestCreated || s.Status.LatestReady != s.Status.LatestCreated {
			// The last revision made is not the one serving: the update
			// stopped, or was rolled back.
			rel.status = "failed"
		}
	}
	return rel, nil
}

// cloudRunStack is what Cloud Run and Secret Manager have of one stack, for
// the shared half of Diff.
type cloudRunStack struct {
	w      *stackWork
	at     stackPlace
	record *cloudRunRecord
	// found, when not nil, keeps each Secret as it was read, by name.
	found map[string]map[string][]byte
}

func (c cloudRunStack) release(ctx context.Context) (*installedRelease, error) {
	return cloudRunPlatform{}.Installed(ctx, c.at, c.w.chartName)
}

func (c cloudRunStack) values(context.Context) (map[string]string, error) {
	if c.record.Values == nil {
		return map[string]string{}, nil
	}
	return c.record.Values, nil
}

// secret reads each key of one of the stack's Secrets from its secret:
// those the description reads, and those the record names, which may no
// longer be read. The values stay in memory: they are compared, never
// printed.
func (c cloudRunStack) secret(ctx context.Context, name string) (map[string][]byte, map[string]string, error) {
	var keys []string
	for _, s := range c.w.dep.AllSecrets() {
		if s.Name == name {
			for _, k := range s.Keys {
				keys = append(keys, k.Key)
			}
		}
	}
	r := c.record.Secrets[name]
	keys = append(keys, recordKeys(r)...)
	slices.Sort(keys)
	var data map[string][]byte
	for _, key := range slices.Compact(keys) {
		value, ok, err := readSecretVersion(ctx, c.at, cloudrun.SecretID(c.at.Stack, name, key), "latest")
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			continue
		}
		if data == nil {
			data = map[string][]byte{}
		}
		data[key] = value
	}
	notes := map[string]string{madeAnnotation: strings.Join(r.Made, ",")}
	if r.Written != nil {
		notes[writtenAnnotation] = strings.Join(r.Written, ",")
	}
	if r.KeyIDs != "" {
		notes[sandboxKeysAnnotation] = r.KeyIDs
	}
	if c.found != nil {
		c.found[name] = data
	}
	return data, notes, nil
}

// recordKeys are the keys a Secret's record names: those with a secret
// Differently wrote, generated or wrote from the description, sorted.
func recordKeys(r cloudRunSecret) []string {
	keys := slices.Concat(slices.Collect(maps.Keys(r.Versions)), r.Made, r.Written)
	slices.Sort(keys)
	return slices.Compact(keys)
}

// cloudRunKeep are the keys whose secrets the configuration keeps
// whether a container reads them or not (cloudrun.Settings.Keep): each key
// the record names, of every Secret it names, the description's or not,
// unless gone names it. A chart that stops reading a key, a value that
// turns its reading off, a Secret the description drops: none takes a
// secret away; only removeStaleKeys does. found are the Secrets as they
// were read, by name: a key not there has no secret to keep. A Secret not
// read keeps every key its record names.
func cloudRunKeep(record *cloudRunRecord, found, gone map[string][]string) map[string][]string {
	keep := map[string][]string{}
	for name, r := range record.Secrets {
		there, wasRead := found[name]
		for _, k := range recordKeys(r) {
			if slices.Contains(gone[name], k) || wasRead && !slices.Contains(there, k) {
				continue
			}
			keep[name] = append(keep[name], k)
		}
	}
	return keep
}

// readRecorded reads, through r, each Secret the record names that was not
// read yet: a Secret the description no longer has, or one the chart
// renders itself. Its keys keep their secrets only if they are there. A
// Secret this identity may not read stays unread, and keeps every key.
func readRecorded(ctx context.Context, r cloudRunStack) error {
	for _, name := range slices.Sorted(maps.Keys(r.record.Secrets)) {
		if _, read := r.found[name]; read {
			continue
		}
		if _, _, err := r.secret(ctx, name); err != nil && !errors.Is(err, errSecretsDenied) {
			return err
		}
	}
	return nil
}

// cloudRunServing is what each of the stack's services serves, as Cloud
// Run says: removeStaleKeys takes nothing away once it is no longer what
// the Apply that left the keys saw.
func cloudRunServing(ctx context.Context, at stackPlace) (string, error) {
	services, err := cloudRunList(ctx, at, "services")
	if err != nil {
		return "", err
	}
	var serving []string
	for _, s := range services {
		serving = append(serving, s.Metadata.Name+"="+s.serving())
	}
	slices.Sort(serving)
	return strings.Join(serving, ","), nil
}

// foundKeys are the keys of each Secret read, by name.
func foundKeys(found map[string]map[string][]byte) map[string][]string {
	out := map[string][]string{}
	for name, data := range found {
		out[name] = slices.Sorted(maps.Keys(data))
	}
	return out
}

// cloudRunStaleKeys are the keys of each Secret that are stale, as diff
// shows them going: from the Secrets as read, or, for one not read, from
// its record alone.
func cloudRunStaleKeys(w *stackWork, record *cloudRunRecord, found map[string]map[string][]byte) map[string][]string {
	gone := map[string][]string{}
	for _, secret := range w.dep.AllSecrets() {
		r := record.Secrets[secret.Name]
		data, read := found[secret.Name]
		if !read {
			data = map[string][]byte{}
			for _, k := range r.Written {
				data[k] = nil
			}
		}
		if stale, _ := chart.Stale(secret.Keys, data, r.Written, r.Made); len(stale) > 0 {
			gone[secret.Name] = stale
		}
	}
	return gone
}

// cloudRunRollout is what the last Apply on Cloud Run rolled out: the
// settings, with the secrets' versions, and the chart as rendered.
// removeStaleKeys translates it again without the stale keys' secrets.
type cloudRunRollout struct {
	settings cloudrun.Settings
	rendered []byte
}

// removeStaleFromCloudRun takes away the secret of each stale key that the
// record, read again, still names as written and not generated: the
// configuration as rolled out, without those secrets, applied to those
// secrets alone, which destroys them, every version with them, for good.
// The record then drops them. Once the services serve something else than
// this Apply left, another apply or a rollback came since, and nothing is
// taken away.
func (w *stackWork) removeStaleFromCloudRun(ctx context.Context) error {
	last := w.cloudRun
	if last == nil {
		return nil
	}
	if now, err := cloudRunServing(ctx, w.at); err != nil {
		return err
	} else if now != w.staleAt {
		sayChanged(w.stale)
		return nil
	}
	record, err := readCloudRunRecord(ctx, w.at)
	if err != nil {
		return err
	}
	gone := map[string][]string{}
	for _, s := range w.stale {
		r := record.Secrets[s.name]
		if r.Written == nil {
			continue
		}
		if keys := stillWritten(s.stale, map[string]string{writtenAnnotation: strings.Join(r.Written, ","), madeAnnotation: strings.Join(r.Made, ",")}); len(keys) > 0 {
			gone[s.name] = keys
		}
	}
	if len(gone) == 0 {
		return nil
	}
	settings := last.settings
	settings.Keep = map[string][]string{}
	for name, keys := range last.settings.Keep {
		settings.Keep[name] = without(keys, gone[name])
	}
	form, err := chart.PortableOf(last.rendered, w.dep.Namespace)
	if err != nil {
		return err
	}
	recipe, err := cloudrun.Translate(form, settings)
	if err != nil {
		return err
	}
	cfg, err := writeCloudRunFiles(w, recipe.Main)
	if err != nil {
		return err
	}
	var ids []string
	for _, name := range slices.Sorted(maps.Keys(gone)) {
		sayTaking(name, gone[name], "Secret Manager deletes their secrets, and every version, for good")
		for _, k := range gone[name] {
			ids = append(ids, cloudrun.SecretID(w.name, name, k))
		}
	}
	engine := cloudRunEngine()
	plan, err := engine.Plan(ctx, cfg, tfrun.PlanOptions{CreateState: true, Targets: cloudrun.KeyTargets(ids)})
	if err != nil {
		return err
	}
	if err := engine.Apply(ctx, cfg, plan); err != nil {
		return err
	}
	for name, keys := range gone {
		r := record.Secrets[name]
		r.Written = append([]string{}, without(r.Written, keys)...)
		for _, k := range keys {
			delete(r.Versions, k)
		}
		record.Secrets[name] = r
	}
	return writeCloudRunRecord(ctx, w.at, record)
}

func (c cloudRunStack) unfinished(r *installedRelease) error {
	return fmt.Errorf("Cloud Run says the update to %s has not finished. gcloud run services list --project=%s --region=%s shows where it is", r.attempt, c.at.Cloud.Target.Account, c.at.Cloud.Region)
}

func (c cloudRunStack) restore(secret string) string {
	return fmt.Sprintf("Put the old value back as a new version of its secret in Secret Manager (gcloud secrets list --project=%s --filter=name:%s-%s shows them); an older version may still be there. If that data is gone for good, add a version with a value of your own: apply keeps a value it finds",
		c.at.Cloud.Target.Account, c.at.Stack, secret)
}

// readSecretVersion reads one version of a secret; ok is false when the
// secret or the version is not there.
func readSecretVersion(ctx context.Context, at stackPlace, id, version string) ([]byte, bool, error) {
	out, err := toolRun(ctx, "gcloud", at.Cloud.gcloud("secrets", "versions", "access", version, "--secret="+id)...)
	if err != nil {
		// A refusal first: Google's says the secret "may not exist", which
		// is not the secret missing.
		if needs.AccessDenied("gcp", err.Error()) {
			return nil, false, fmt.Errorf("%w: gcloud could not read the secret %s: %v", errSecretsDenied, id, err)
		}
		if googleNotFound(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("gcloud could not read the secret %s: %w", id, err)
	}
	return []byte(out), true, nil
}

// cloudRunIdentity is the stack identity's email: the Google service
// account the stack's needs make for every stack on Cloud Run, which every
// service and job runs as. A stack whose needs give none is refused, never
// run as the project's default service account.
func cloudRunIdentity(w *stackWork) (string, error) {
	id, ok, err := w.needs.stackIdentity()
	if err != nil {
		return "", err
	}
	if !ok || id.Name == "" {
		return "", fmt.Errorf("stack %s has no stack identity on target %s to run as on Cloud Run, and Cloud Run would run it as the project's default service account", w.name, w.stack.Target)
	}
	return id.Name, nil
}

// cloudRunNetwork is the network and subnet Direct VPC egress uses: the
// target's, as the needs read it. A target without a cluster that cloud
// apply has not applied has no network yet, and the stack is refused:
// nothing here guesses one from the file.
var cloudRunNetwork = func(ctx context.Context, w *stackWork) (network, subnet string, err error) {
	f, err := infraFromManifest(w.m)
	if err != nil {
		return "", "", err
	}
	for _, t := range f.Targets {
		if t.Name != w.stack.Target {
			continue
		}
		has, _ := targetHasCluster(ctx, w.m, t.Name)
		n, _, err := targetNetwork(ctx, f, t, w.file, has)
		if err != nil {
			return "", "", err
		}
		if n.ID == "" || len(n.PrivateSubnets) == 0 || n.PrivateSubnets[0] == "" {
			return "", "", fmt.Errorf("target %s has no network recorded for Cloud Run's Direct VPC egress. Run differently cloud apply for target %s first: it creates the target's network", t.Name, t.Name)
		}
		return n.ID, n.PrivateSubnets[0], nil
	}
	return "", "", fmt.Errorf("target %s is not one of the file's targets", w.stack.Target)
}

// mergeValueFiles merges the stack's values files into values, in order,
// as Helm's --values does.
func mergeValueFiles(values map[string]any, files []string) error {
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		var more map[string]any
		if err := yaml.Unmarshal(b, &more); err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		mergeValues(values, more)
	}
	return nil
}

// stackRender renders the chart with the stack's values, as Helm would
// install it: the release is the stack's name, in its namespace.
var stackRender = func(release, namespace string) chart.Renderer { return chart.HelmAs(release, namespace) }

// cloudRunRecipe renders the chart with the stack's values and the needs'
// connections, and translates it. versions are the secret versions the
// services read; with none they read the latest.
func cloudRunRecipe(ctx context.Context, w *stackWork, connections map[string]chart.Connection, record *cloudRunRecord, keep map[string][]string) (*cloudrun.Recipe, cloudrun.Settings, []byte, error) {
	values, err := w.dep.HelmValues(connections)
	if err != nil {
		return nil, cloudrun.Settings{}, nil, err
	}
	if err := mergeValueFiles(values, w.files); err != nil {
		return nil, cloudrun.Settings{}, nil, err
	}
	rendered, err := stackRender(w.name, w.dep.Namespace)(ctx, w.chartDir, values)
	if err != nil {
		return nil, cloudrun.Settings{}, nil, fmt.Errorf("helm could not render the chart %s %s with the stack's values: %s", w.chartName, w.chartVersion, firstLine(err.Error()))
	}
	form, err := chart.PortableOf(rendered, w.dep.Namespace)
	if err != nil {
		return nil, cloudrun.Settings{}, nil, err
	}
	// Every image by the digest the registry gave when the stack was read
	// (#345): an image not resolved then stops here.
	images := map[string]string{}
	for _, o := range form.Objects {
		if o.Workload == nil {
			continue
		}
		for _, ct := range append(slices.Clone(o.Workload.Containers), o.Workload.Init...) {
			ref, err := w.pinnedImage(ct.Image)
			if err != nil {
				return nil, cloudrun.Settings{}, nil, err
			}
			images[ct.Image] = ref
		}
	}
	c := w.at.Cloud
	s := cloudrun.Settings{Images: images, Installation: c.Installation, Target: c.Target.Name, Stack: w.name, Project: c.Target.Account, ProjectNumber: c.Number,
		Region: c.Region, Zone: c.Zone, Chart: w.chartName, Version: w.chartVersion, BackupDays: cloudrun.DefaultBackupDays,
		SecretKeys: map[string][]string{}, SecretVersions: map[string]string{}, Keep: keep}
	if strings.HasPrefix(w.stack.Release, "oci://") {
		s.Source = w.stack.Release
	}
	if st := w.stack.Storage; st != nil && st.BackupDays != nil {
		s.BackupDays = *st.BackupDays
	}
	if s.Network, s.Subnet, err = cloudRunNetwork(ctx, w); err != nil {
		return nil, s, nil, err
	}
	if s.Identity, err = cloudRunIdentity(w); err != nil {
		return nil, s, nil, err
	}
	if w.stack.Registry != nil {
		s.Registry = &cloudrun.Registry{Host: w.stack.RegistryHost()}
		if _, user, _, err := registrySignIn(w.stack); err == nil {
			s.Registry.Username = user
		}
	}
	for _, secret := range w.dep.AllSecrets() {
		for _, k := range secret.Keys {
			s.SecretKeys[secret.Name] = append(s.SecretKeys[secret.Name], k.Key)
		}
	}
	for name, sr := range record.Secrets {
		for key, v := range sr.Versions {
			s.SecretVersions[cloudrun.SecretID(w.name, name, key)] = v
		}
	}
	if record.Registry != "" {
		s.SecretVersions[cloudrun.RegistrySecret(w.name)] = record.Registry
	}
	r, err := cloudrun.Translate(form, s)
	return r, s, rendered, err
}

// writeCloudRunFiles writes main.tf and backend.hcl where the stack's
// configuration is planned: the setup file's cache.
func writeCloudRunFiles(w *stackWork, main []byte) (tfrun.Config, error) {
	cfg, err := cloudRunConfig(w)
	if err != nil {
		return cfg, err
	}
	return cfg, writeTFFiles(cfg, main)
}

// cloudRunConfig is the stack's configuration on Cloud Run, planned in
// the setup file's cache.
func cloudRunConfig(w *stackWork) (tfrun.Config, error) {
	cache, err := manifest.CacheDir(w.file)
	if err != nil {
		return tfrun.Config{}, err
	}
	return w.at.Cloud.tf(w.name, filepath.Join(cache, "stacks", w.stack.Target, w.name, "cloud-run")), nil
}

func writeTFFiles(cfg tfrun.Config, main []byte) error {
	backend, err := tfrun.Backend(cfg)
	if err != nil {
		return err
	}
	files, err := applyStackEdits(cfg.Key, map[string][]byte{tfrun.MainFile: main, tfrun.BackendFile: backend})
	if err != nil {
		return err
	}
	return writeConfigFiles(cfg.Dir, files)
}

// cloudRunConnections are the connections Diff renders the chart with:
// each need's as far as it can be read without changing anything, and a
// stand-in, never a secret, for one that does not exist yet. A password
// the cloud refuses this identity is left out when the stack may be read
// without its secrets (withoutSecrets): the chart's values hold none.
func cloudRunConnections(ctx context.Context, w *stackWork) (map[string]chart.Connection, error) {
	out := standInConnections(w.dep)
	for _, n := range w.dep.Needs {
		if n.How == chart.Existing {
			c, err := existingConnection(n)
			if err != nil {
				return nil, err
			}
			out[n.Name] = c
		}
	}
	if w.needs.exists() {
		managed, unread, err := w.needs.connectionsForDiff(ctx, wantsCertificate(w.dep))
		if err != nil {
			return nil, fmt.Errorf("needs: %w", err)
		}
		if unread != nil {
			if err := w.withoutSecrets(ctx, unread); err != nil {
				return nil, err
			}
		}
		for role, c := range managed {
			out[role] = c
		}
	}
	return out, nil
}

// Diff is the shared half with what Cloud Run has of the stack, then what
// OpenTofu or Terraform would change in the project.
func (cloudRunPlatform) Diff(ctx context.Context, w *stackWork) ([]string, error) {
	needLines, err := w.diffNeeds(ctx)
	if err != nil {
		return nil, err
	}
	record, err := readCloudRunRecord(ctx, w.at)
	if err != nil {
		return nil, err
	}
	connections, err := cloudRunConnections(ctx, w)
	if err != nil {
		return nil, err
	}
	recipe, settings, rendered, err := cloudRunRecipe(ctx, w, connections, record, nil)
	if err != nil {
		return nil, err
	}
	// The registry's password, which Secret Manager keeps: the user name is
	// in the configuration, and the plan shows a change to it.
	for _, s := range recipe.Secrets {
		if s.Registry == "" {
			continue
		}
		// record.Registry is the version an apply wrote: none before the
		// first one that had a sign-in to write.
		registry, err := w.registryLines(ctx, record.Registry != "", func(ctx context.Context) (string, string, bool, error) {
			kept, found, err := readSecretVersion(ctx, w.at, s.ID, "latest")
			return "", string(kept), found, err
		})
		if err != nil {
			return nil, err
		}
		needLines = append(needLines, registry...)
	}
	reader := cloudRunStack{w: w, at: w.at, record: record, found: map[string]map[string][]byte{}}
	lines, err := w.diffInstalled(ctx, reader, needLines)
	if err != nil {
		return nil, err
	}
	// The plan keeps the secret of each key the record names, as apply
	// does, but for the stale ones, which go after it.
	if !w.secretsDenied {
		if err := readRecorded(ctx, reader); err != nil {
			return nil, err
		}
	}
	settings.Keep = cloudRunKeep(record, foundKeys(reader.found), cloudRunStaleKeys(w, record, reader.found))
	form, err := chart.PortableOf(rendered, w.dep.Namespace)
	if err != nil {
		return nil, err
	}
	if recipe, err = cloudrun.Translate(form, settings); err != nil {
		return nil, err
	}
	cfg, err := writeCloudRunFiles(w, recipe.Main)
	if err != nil {
		return nil, err
	}
	plan, err := cloudRunEngine().Plan(ctx, cfg, tfrun.PlanOptions{})
	if err != nil {
		return nil, err
	}
	lines = append(lines, cloudRunPlanLines(plan)...)
	if len(lines) == 0 {
		return nil, nil
	}
	// What only explains, said with a change and never alone: a stack
	// that nothing would change has no diff.
	for _, n := range recipe.Notes {
		lines = append(lines, "note: "+n)
	}
	if len(recipe.Hosts) > 0 && w.installed == "" {
		lines = append(lines, fmt.Sprintf("addresses: %s, through one load balancer; apply prints the DNS records to make. A request to it for any other name reaches %s, where a cluster answers 404", strings.Join(recipe.Hosts, ", "), recipe.OtherHosts))
	}
	return lines, nil
}

// cloudRunPlanLines say what the plan creates, changes and destroys in the
// project, by resource.
func cloudRunPlanLines(plan tfrun.Plan) []string {
	var lines []string
	for _, c := range plan.Changes {
		switch c.Action {
		case tfrun.ActionCreate:
			lines = append(lines, "cloud run: create "+c.Address)
		case tfrun.ActionChange:
			lines = append(lines, fmt.Sprintf("cloud run: change %s (%s)", c.Address, strings.Join(c.Changed(), ", ")))
		case tfrun.ActionReplace:
			lines = append(lines, "cloud run: replace "+c.Address)
		case tfrun.ActionDestroy:
			lines = append(lines, "cloud run: destroy "+c.Address)
		}
	}
	return lines
}

// Apply writes the stack's Secrets as secrets, then rolls out: everything
// but the services on the new version, the migration run and waited for,
// then the services. Only then are a bucket's old access keys retired.
func (p cloudRunPlatform) Apply(ctx context.Context, w *stackWork) error {
	if err := w.secretsRead(); err != nil {
		return err
	}
	say := func(format string, a ...any) { fmt.Fprintf(stackProgress, "  "+format+"\n", a...) }
	record, err := readCloudRunRecord(ctx, w.at)
	if err != nil {
		return err
	}
	if record.Secrets == nil {
		record.Secrets = map[string]cloudRunSecret{}
	}
	reader := cloudRunStack{w: w, at: w.at, record: record, found: map[string]map[string][]byte{}}
	connections, secrets, _, snapshots, err := w.applySecrets(ctx, reader, nil, say)
	if err != nil {
		return err
	}
	// Every key whose secret is there keeps it through the rollout,
	// whether a container still reads it or not: a stale one until
	// removeStaleKeys takes it away, any other for good.
	if err := readRecorded(ctx, reader); err != nil {
		return err
	}
	recipe, settings, rendered, err := cloudRunRecipe(ctx, w, connections, record, cloudRunKeep(record, foundKeys(reader.found), nil))
	if err != nil {
		return err
	}
	engine := cloudRunEngine()
	cfg, err := writeCloudRunFiles(w, recipe.Main)
	if err != nil {
		return err
	}
	apply := func(ctx context.Context, what string, targets []string) error {
		plan, err := engine.Plan(ctx, cfg, tfrun.PlanOptions{CreateState: true, Targets: targets})
		if err != nil {
			return err
		}
		if !plan.Empty() {
			say("Applying %s (%d changes)", what, len(plan.Changes))
		}
		return engine.Apply(ctx, cfg, plan)
	}
	c := w.at.Cloud
	err = stackRollout{
		Resources: func(ctx context.Context) error {
			say("Turning on %s in project %s", strings.Join(recipe.APIs, ", "), c.Target.Account)
			if _, err := installExec(ctx, "turn on the APIs Cloud Run uses", nil, "gcloud", c.gcloud(append([]string{"services", "enable"}, recipe.APIs...)...)...); err != nil {
				return err
			}
			if err := apply(ctx, "the secrets", recipe.SecretTargets); err != nil {
				return err
			}
			if err := writeCloudRunSecrets(ctx, w, recipe, secrets, rendered, record, say); err != nil {
				return err
			}
			if err := writeCloudRunRecord(ctx, w.at, record); err != nil {
				return err
			}
			// The services keep the revision they serve: only the rest is
			// applied, with the secrets' new versions.
			for name, sr := range record.Secrets {
				for key, v := range sr.Versions {
					settings.SecretVersions[cloudrun.SecretID(w.name, name, key)] = v
				}
			}
			if record.Registry != "" {
				settings.SecretVersions[cloudrun.RegistrySecret(w.name)] = record.Registry
			}
			form, err := chart.PortableOf(rendered, w.dep.Namespace)
			if err != nil {
				return err
			}
			if recipe, err = cloudrun.Translate(form, settings); err != nil {
				return err
			}
			if err := writeTFFiles(cfg, recipe.Main); err != nil {
				return err
			}
			return apply(ctx, "the jobs, schedules, storage and load balancer", recipe.ResourceTargets)
		},
		Migrate: func(ctx context.Context) error {
			for _, j := range recipe.Jobs {
				if j.Migration {
					return runCloudRunMigration(ctx, w, j.Name, snapshots, say)
				}
			}
			return nil
		},
		Services: func(ctx context.Context) error {
			if err := apply(ctx, "the services", nil); err != nil {
				return fmt.Errorf("%w. The services that did not change still serve %s: gcloud run services list --project=%s --region=%s shows them%s",
					err, cmpOr(w.installed, "nothing yet"), c.Target.Account, c.Region, snapshots)
			}
			h, err := p.Health(ctx, w.at)
			if err != nil {
				return err
			}
			if down := h.Down(); len(down) > 0 {
				return fmt.Errorf("%s not ready after the update%s", strings.Join(down, ", "), snapshots)
			}
			values, _, err := w.staticValues()
			if err != nil {
				return err
			}
			record.Values = values
			record.Hosts, record.Address = recipe.Hosts, ""
			if len(recipe.Hosts) > 0 {
				outputs, err := engine.Outputs(ctx, cfg)
				if err != nil {
					return err
				}
				_ = json.Unmarshal(outputs["address"], &record.Address)
			}
			if err := writeCloudRunRecord(ctx, w.at, record); err != nil {
				return err
			}
			if record.Address != "" {
				say("Reached through the load balancer at %s. Make these DNS records (a dns entry that names the stack makes them); the certificate is issued once they point there:", record.Address)
				for _, r := range recipe.Records(record.Address) {
					say("  %s", r)
				}
			}
			return nil
		},
	}.run(ctx)
	if err != nil {
		return err
	}
	// The keys the description no longer reads go once the services run
	// without them, or, in an update, once they stayed healthy.
	w.stale, w.cloudRun = staleSecrets(secrets), &cloudRunRollout{settings: settings, rendered: rendered}
	if len(w.stale) > 0 {
		if w.staleAt, err = cloudRunServing(ctx, w.at); err != nil {
			return err
		}
	}
	if !w.holdStale {
		if err := w.removeStaleKeys(ctx); err != nil {
			return err
		}
	}
	// A bucket's old access keys go once every service runs on its new
	// revision, which reads the new key's secret version.
	return w.needs.retireKeys(ctx, say)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// writeCloudRunSecrets writes each secret's value as a new version when it
// differs from the latest, from a file only the user can read, and records
// the version the services read. Values never reach an argument, the
// state or the progress.
func writeCloudRunSecrets(ctx context.Context, w *stackWork, recipe *cloudrun.Recipe, secrets []stackSecret, rendered []byte, record *cloudRunRecord, say func(string, ...any)) error {
	ours := map[string]stackSecret{}
	for _, s := range secrets {
		ours[s.name] = s
		sr := record.Secrets[s.name]
		sr.Made, sr.KeyIDs, sr.Written = s.made, s.keyIDs, append([]string{}, s.written...)
		record.Secrets[s.name] = sr
	}
	charts := renderedSecrets(rendered)
	var written []string
	for _, s := range recipe.Secrets {
		if s.Kept {
			// No container reads it: its secret stays as it is.
			continue
		}
		var value []byte
		switch {
		case s.Registry != "":
			_, _, password, err := registrySignIn(w.stack)
			if err != nil {
				return err
			}
			value = []byte(password)
		case ours[s.Secret].data != nil:
			v, ok := ours[s.Secret].data[s.Key]
			if !ok {
				return fmt.Errorf("the Secret %s holds no key %s, which the chart reads", s.Secret, s.Key)
			}
			value = v
		default:
			v, ok := charts[s.Secret][s.Key]
			if !ok {
				return fmt.Errorf("the chart reads the key %s of the Secret %s, which neither the stack nor the chart gives", s.Key, s.Secret)
			}
			value = v
		}
		version, changed, err := writeSecretVersion(ctx, w.at, s.ID, value)
		if err != nil {
			return err
		}
		if changed {
			written = append(written, s.ID)
		}
		if s.Registry != "" {
			record.Registry = version
			continue
		}
		sr := record.Secrets[s.Secret]
		if sr.Versions == nil {
			sr.Versions = map[string]string{}
		}
		sr.Versions[s.Key] = version
		record.Secrets[s.Secret] = sr
	}
	if len(written) > 0 {
		say("Wrote new versions of %s", strings.Join(written, ", "))
	}
	return nil
}

var secretVersionRE = regexp.MustCompile(`/versions/([0-9]+)`)

// writeSecretVersion makes value the secret's latest version, unless it is
// already, and returns the version.
func writeSecretVersion(ctx context.Context, at stackPlace, id string, value []byte) (string, bool, error) {
	now, ok, err := readSecretVersion(ctx, at, id, "latest")
	if err != nil {
		return "", false, err
	}
	if ok && string(now) == string(value) {
		out, err := toolRun(ctx, "gcloud", at.Cloud.gcloud("secrets", "versions", "describe", "latest", "--secret="+id, "--format=value(name)")...)
		if err != nil {
			return "", false, fmt.Errorf("gcloud could not read the latest version of the secret %s: %w", id, err)
		}
		if m := secretVersionRE.FindStringSubmatch(out); m != nil {
			return m[1], false, nil
		}
		return "", false, fmt.Errorf("gcloud gave %q for the latest version of the secret %s", strings.TrimSpace(out), id)
	}
	path, done, err := privateFile(value)
	if err != nil {
		return "", false, err
	}
	defer done()
	out, err := installExec(ctx, "write the secret "+id, nil, "gcloud", at.Cloud.gcloud("secrets", "versions", "add", id, "--data-file="+path, "--format=value(name)")...)
	if err != nil {
		return "", false, err
	}
	m := secretVersionRE.FindStringSubmatch(string(out))
	if m == nil {
		return "", false, fmt.Errorf("gcloud wrote the secret %s and named no version", id)
	}
	return m[1], true, nil
}

// renderedSecrets are the values of the Secrets the chart renders itself,
// by name and key. They stay in memory.
func renderedSecrets(rendered []byte) map[string]map[string][]byte {
	out := map[string]map[string][]byte{}
	for _, doc := range strings.Split("\n"+string(rendered), "\n---") {
		var o struct {
			Kind       string                `json:"kind"`
			Metadata   struct{ Name string } `json:"metadata"`
			Data       map[string]string     `json:"data"`
			StringData map[string]string     `json:"stringData"`
		}
		if yaml.Unmarshal([]byte(doc), &o) != nil || o.Kind != "Secret" {
			continue
		}
		data := map[string][]byte{}
		for k, v := range o.Data {
			if b, err := base64.StdEncoding.DecodeString(v); err == nil {
				data[k] = b
			}
		}
		for k, v := range o.StringData {
			data[k] = []byte(v)
		}
		out[o.Metadata.Name] = data
	}
	return out
}

// runCloudRunMigration runs the migration job, waits for it and checks it
// succeeded. The services have not changed yet, so on failure the old
// version still serves.
func runCloudRunMigration(ctx context.Context, w *stackWork, job, snapshots string, say func(string, ...any)) error {
	c := w.at.Cloud
	say("Running the migration %s and waiting for it", job)
	logs := fmt.Sprintf("gcloud run jobs executions list --job=%s --project=%s --region=%s shows it, with its logs", job, c.Target.Account, c.Region)
	old := "nothing is serving yet"
	if w.installed != "" {
		old = w.installed + " still serves"
	}
	if _, err := installExec(ctx, "the migration "+job, nil, "gcloud", c.run("jobs", "execute", job, "--wait")...); err != nil {
		return fmt.Errorf("%w. The services were not changed: %s. %s%s", err, old, logs, snapshots)
	}
	out, err := toolRun(ctx, "gcloud", c.run("jobs", "executions", "list", "--job="+job, "--limit=1", "--sort-by=~metadata.creationTimestamp", "--format=json")...)
	if err != nil {
		return fmt.Errorf("gcloud could not read how the migration %s ended: %w. The services were not changed", job, err)
	}
	var runs []cloudRunObject
	if err := json.Unmarshal([]byte(out), &runs); err != nil || len(runs) == 0 {
		return fmt.Errorf("gcloud gave no execution of the migration %s. The services were not changed", job)
	}
	if ok, why := runs[0].ready(); !ok || runs[0].Status.Succeeded < 1 {
		return fmt.Errorf("the migration %s did not succeed (%s). The services were not changed: %s. %s%s", job, cmpOr(why, "no task succeeded"), old, logs, snapshots)
	}
	return nil
}

// Health is whether each of the stack's services is ready, as Cloud Run
// reports it: one ready means its latest revision serves and answers.
func (cloudRunPlatform) Health(ctx context.Context, at stackPlace) (stackHealth, error) {
	services, err := cloudRunList(ctx, at, "services")
	if err != nil {
		return stackHealth{}, err
	}
	var h stackHealth
	for _, s := range services {
		ready := 0
		if ok, _ := s.ready(); ok {
			ready = 1
		}
		h.Services = append(h.Services, serviceHealth{Name: "service/" + s.Metadata.Name, Ready: ready, Desired: 1})
	}
	return h, nil
}

// Rollback sends each service's requests to the revision it served before
// the last update. Nothing changes unless every service has one. The jobs
// and schedules keep the new version until the next apply.
func (cloudRunPlatform) Rollback(ctx context.Context, at stackPlace) error {
	services, err := cloudRunList(ctx, at, "services")
	if err != nil {
		return err
	}
	revisions, err := cloudRunList(ctx, at, "revisions")
	if err != nil {
		return err
	}
	type move struct{ service, to string }
	var moves []move
	for _, s := range services {
		current := s.serving()
		var mine []cloudRunObject
		for _, r := range revisions {
			if r.Metadata.Labels["serving.knative.dev/service"] == s.Metadata.Name {
				mine = append(mine, r)
			}
		}
		sort.Slice(mine, func(i, j int) bool { return mine[i].Metadata.Created.After(mine[j].Metadata.Created) })
		var at time.Time
		for _, r := range mine {
			if r.Metadata.Name == current {
				at = r.Metadata.Created
			}
		}
		previous := ""
		for _, r := range mine {
			if ok, _ := r.ready(); ok && r.Metadata.Created.Before(at) {
				previous = r.Metadata.Name
				break
			}
		}
		if previous == "" {
			return fmt.Errorf("service %s has no revision before %s to go back to; nothing was changed", s.Metadata.Name, current)
		}
		moves = append(moves, move{s.Metadata.Name, previous})
	}
	for _, m := range moves {
		if _, err := installExec(ctx, "send service "+m.service+" back to "+m.to, nil, "gcloud", at.Cloud.run("services", "update-traffic", m.service, "--to-revisions="+m.to+"=100")...); err != nil {
			return err
		}
	}
	return nil
}

// Remove destroys what the stack made on Cloud Run, from its state, all
// but what holds its data: the secrets, the volumes (Filestore shares and
// buckets) and their backups leave the state and stay in the project, as
// on every platform. The needs, in a state of their own, are left alone.
func (cloudRunPlatform) Remove(ctx context.Context, at stackPlace) error {
	dir, err := os.MkdirTemp("", "differently-cloud-run-remove-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	c := at.Cloud
	cfg := c.tf(at.Stack, dir)
	settings := cloudrun.Settings{Installation: c.Installation, Target: c.Target.Name, Stack: at.Stack, Project: c.Target.Account, Region: c.Region}
	engine := cloudRunEngine()
	plan := func(kept []string) (tfrun.Plan, error) {
		if err := writeTFFiles(cfg, cloudrun.Empty(settings, kept)); err != nil {
			return tfrun.Plan{}, err
		}
		return engine.Plan(ctx, cfg, tfrun.PlanOptions{})
	}
	p, err := plan(nil)
	if err != nil {
		return err
	}
	if p.NewStateBucket != "" {
		return nil // nothing of the stack was ever applied
	}
	// A volume's resource is named after its claim, which only the state
	// knows here: what the first plan would destroy of the data is named
	// in the second, which leaves it.
	var kept []string
	for _, ch := range p.Changes {
		if cloudrun.HoldsData(ch.Type) {
			kept = append(kept, ch.Type+"."+ch.Name)
		}
	}
	if len(kept) > 0 {
		if p, err = plan(kept); err != nil {
			return err
		}
	}
	for _, ch := range p.Changes {
		switch {
		case ch.Action != tfrun.ActionDestroy:
			return errors.New("removing the stack would " + ch.Action + " " + ch.Address + ", not only destroy: nothing was changed")
		case cloudrun.HoldsData(ch.Type):
			return errors.New("removing the stack would destroy " + ch.Address + ", which holds its data: nothing was changed")
		}
	}
	return engine.Apply(ctx, cfg, p)
}
