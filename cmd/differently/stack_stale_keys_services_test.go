package main

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform/cloudrun"
	"github.com/different-ai/differently/internal/platform/containerapps"
)

// The container services take a key the chart no longer reads away as the
// cluster does (stack_stale_keys_test.go), each in its own way: ECS writes
// its one secret again without the key, Container Apps deletes the key's
// Key Vault secret, Cloud Run lets its configuration destroy the key's
// Secret Manager secret. Each does so only after the rollout, never for a
// generated key, never for one no record names.

// staleKeys are the keys the first version of the chart reads and the next
// one does not: one written from an input, one generated.
var staleKeys = map[string]string{"SITE_URL": "{address: web}", "OLD_TOKEN": "{generate: 32-bytes, rotate: restart}"}

// applyHeld applies stack notes as differently update does: the keys the
// new version no longer reads stay through the rollout. The work it
// returns takes them away with removeStaleKeys, which update runs once
// the new version stayed healthy for its watch.
func applyHeld(t *testing.T, file string) *stackWork {
	t.Helper()
	m, err := manifest.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	w, _, err := readStack(context.Background(), m, file, "notes", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.holdStale = true
	if err := deployStack(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	return w
}

// staleKeyThroughAnUpdate takes SITE_URL out of the chart in dir, as a new
// version, 1.5.0, whose migration can be undone, and applies it as
// differently update does. The key stays while the new version is
// watched, and when it is rolled back, since the old version reads it;
// once a retry stayed healthy, removeStaleKeys takes it away. there says
// whether the platform still holds the key.
func staleKeyThroughAnUpdate(t *testing.T, file, dir string, originals map[string][]byte, there func() bool) {
	t.Helper()
	rewrite(t, dir, nil, originals)
	setChartVersion(t, dir, "1.5.0")
	path := filepath.Join(dir, "stack.yaml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Replace(b, []byte("reversible: false"), []byte("reversible: true"), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	w := applyHeld(t, file)
	if !there() {
		t.Fatal("the key went before the new version stayed healthy")
	}
	if err := w.platform.Rollback(ctx, w.at); err != nil {
		t.Fatal(err)
	}
	if !there() {
		t.Fatal("the key went with the rollback, and the version rolled back to reads it")
	}
	// The removal the rolled back version left keeps the key: what runs
	// now is not what that apply rolled out.
	var progress bytes.Buffer
	stackProgress = &progress
	if err := w.removeStaleKeys(ctx); err != nil {
		t.Fatal(err)
	}
	if !there() {
		t.Fatal("the key went after the rollback, and the version rolled back to reads it")
	}
	if !strings.Contains(progress.String(), "Leaving SITE_URL in Secret notes: the stack changed since this version rolled out") {
		t.Errorf("the removal after the rollback did not say why it left the key:\n%s", progress.String())
	}
	w = applyHeld(t, file)
	if !there() {
		t.Fatal("the key went before the retried version stayed healthy")
	}
	if err := w.removeStaleKeys(ctx); err != nil {
		t.Fatal(err)
	}
	if there() {
		t.Error("the key stayed once the new version stayed healthy")
	}
}

// secretEnvEnd ends the chart's list of the main Secret's keys its
// containers read.
const secretEnvEnd = "      key: {{ $key }}\n{{- end }}\n{{- end -}}"

// withHooks gives the chart in dir a part, hooks, with a Secret of its
// own, notes-hooks, which the containers read while the part is on.
func withHooks(t *testing.T, dir string) {
	t.Helper()
	editChart(t, dir, "stack.yaml", "\nparts:\n", "\nparts:\n  hooks:\n    description: Signs the notes' webhooks.\n"+
		"    values:\n      hooks.enabled: true\n    secrets:\n      hooks:\n        value: hooks.existingSecret\n"+
		"        keys:\n          HOOK_URL: {address: web}\n          HOOK_TOKEN: {generate: 32-bytes, rotate: restart}\n")
	editChart(t, dir, "values.yaml", "\nrunner:\n", "\nhooks:\n  enabled: false\n  existingSecret: \"\"\n\nrunner:\n")
	editChart(t, dir, "templates/_helpers.tpl", secretEnvEnd, "      key: {{ $key }}\n{{- end }}\n"+
		"{{- if .Values.hooks.enabled }}\n{{- range $key := list \"HOOK_URL\" \"HOOK_TOKEN\" }}\n- name: {{ $key }}\n"+
		"  valueFrom:\n    secretKeyRef:\n      name: {{ $.Values.hooks.existingSecret | quote }}\n      key: {{ $key }}\n"+
		"{{- end }}\n{{- end }}\n{{- end -}}")
}

// staleDiff checks diff's lines for SITE_URL and OLD_TOKEN once the chart
// stopped reading them.
func staleDiff(t *testing.T, out string) {
	t.Helper()
	for _, want := range []string{
		"secret keys: SITE_URL → (removed); the description no longer reads them, and they go once the new version runs without them",
		"secret keys: OLD_TOKEN kept; the description no longer reads them, and Differently never takes away a value it generated",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "HAND_KEY") {
		t.Errorf("diff names a key Differently did not write:\n%s", out)
	}
}

// --- Amazon ECS: every Secret's keys are one Secrets Manager secret.

const ecsStackSecret = "differently/acme/prod/notes"

// ecsSecret is the stack's secret as JSON, and the records beside it.
func ecsSecret(t *testing.T, raw string) (map[string]string, map[string]map[string]string) {
	t.Helper()
	var all map[string]string
	if err := json.Unmarshal([]byte(raw), &all); err != nil {
		t.Fatal(err)
	}
	notes := map[string]map[string]string{}
	if err := json.Unmarshal([]byte(all[ecsNotes]), &notes); err != nil {
		t.Fatal(err)
	}
	return all, notes
}

func putECSSecret(t *testing.T, f *fakeECS, all map[string]string, notes map[string]map[string]string) {
	t.Helper()
	b, _ := json.Marshal(notes)
	all[ecsNotes] = string(b)
	b, _ = json.Marshal(all)
	f.secrets[ecsStackSecret] = string(b)
}

func TestECSTakesAStaleKeyOutOfItsSecretAfterTheRollout(t *testing.T) {
	f := ecsSetup(t)
	dir := notesChart(t)
	originals := map[string][]byte{}
	rewrite(t, dir, staleKeys, originals)
	file := setup(t, ecsNotesFile(dir, ""))
	mustCLI(t, "apply", "-f", file)
	all, notes := ecsSecret(t, f.secrets[ecsStackSecret])
	if got := notes["notes"][writtenAnnotation]; got != "DATABASE_URL,SITE_URL" {
		t.Fatalf("the record of written keys is %q", got)
	}
	// A key put there by a person, which no record names.
	all["notes/HAND_KEY"] = "by-hand"
	putECSSecret(t, f, all, notes)
	token := all["notes/OLD_TOKEN"]

	rewrite(t, dir, nil, originals)
	staleDiff(t, mustCLI(t, "diff", "-f", file))

	var progress bytes.Buffer
	stackProgress = &progress
	f.events = nil
	mustCLI(t, "apply", "-f", file)
	all, notes = ecsSecret(t, f.secrets[ecsStackSecret])
	if _, there := all["notes/SITE_URL"]; there {
		t.Error("SITE_URL is still in the secret")
	}
	if all["notes/OLD_TOKEN"] != token || all["notes/HAND_KEY"] != "by-hand" || all["notes/DATABASE_URL"] == "" {
		t.Errorf("a key that is not stale was changed or taken away: %v", sortedKeysOf(all))
	}
	if got := notes["notes"][writtenAnnotation]; got != "DATABASE_URL" {
		t.Errorf("the record after the key went: %q", got)
	}
	if got := notes["notes"][madeAnnotation]; got != "ENCRYPTION_KEY,SESSION_SECRET" {
		t.Errorf("the generated record still names OLD_TOKEN: %q", got)
	}
	// The services rolled out with the key there; it went after, with no
	// restart: no task reads it.
	if !strings.Contains(f.atWait, `"notes/SITE_URL"`) {
		t.Error("SITE_URL was gone while the services rolled out")
	}
	waited, wrote := slices.Index(f.events, "wait for services"), -1
	for i, e := range f.events {
		if e == "write secret "+ecsStackSecret {
			wrote = i
		}
		if strings.HasPrefix(e, "restart ") {
			t.Errorf("taking a key away restarted a service: %s", e)
		}
	}
	if waited < 0 || wrote < waited {
		t.Errorf("the key must go after the services rolled out: %v", f.events)
	}
	for _, want := range []string{"Taking SITE_URL out of Secret notes", "Keeping OLD_TOKEN in Secret notes"} {
		if !strings.Contains(progress.String(), want) {
			t.Errorf("apply did not say %q:\n%s", want, progress.String())
		}
	}
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "SITE_URL") || strings.Contains(out, "OLD_TOKEN") {
		t.Errorf("diff after the key went:\n%s", out)
	}
}

// A secret written before Differently kept the record of written keys
// keeps every key: the first apply says once which ones the description
// does not read, and how to take them out.
func TestECSASecretFromBeforeTheRecordKeepsItsKeys(t *testing.T) {
	f := ecsSetup(t)
	dir := notesChart(t)
	file := setup(t, ecsNotesFile(dir, ""))
	mustCLI(t, "apply", "-f", file)
	all, notes := ecsSecret(t, f.secrets[ecsStackSecret])
	delete(notes["notes"], writtenAnnotation)
	all["notes/SMTP_HOST"] = "smtp.acme.com"
	putECSSecret(t, f, all, notes)

	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "SMTP_HOST") {
		t.Errorf("diff counts a key it has no record of:\n%s", out)
	}
	// A new version, so apply writes the secret.
	setChartVersion(t, dir, "1.4.3")
	var progress bytes.Buffer
	stackProgress = &progress
	mustCLI(t, "apply", "-f", file)
	all, notes = ecsSecret(t, f.secrets[ecsStackSecret])
	if all["notes/SMTP_HOST"] != "smtp.acme.com" {
		t.Error("a key with no record was taken away")
	}
	hint := "Secret notes holds SMTP_HOST, which the description does not read. They were there before Differently recorded the keys it writes, so it leaves them; if nothing else reads them, take notes/SMTP_HOST out of the JSON of Secrets Manager secret differently/acme/prod/notes with a new version of it"
	if !strings.Contains(progress.String(), hint) {
		t.Errorf("apply did not say how to take it out:\n%s", progress.String())
	}
	if got, recorded := notes["notes"][writtenAnnotation]; !recorded || got != "DATABASE_URL" {
		t.Errorf("the record is %q (%v)", got, recorded)
	}
	progress.Reset()
	setChartVersion(t, dir, "1.4.4")
	mustCLI(t, "apply", "-f", file)
	if strings.Contains(progress.String(), "SMTP_HOST") {
		t.Errorf("the hint is said again:\n%s", progress.String())
	}
}

func TestECSAnUpdateKeepsAStaleKeyUntilItStayedHealthy(t *testing.T) {
	f := ecsSetup(t)
	dir := notesChart(t)
	originals := map[string][]byte{}
	rewrite(t, dir, map[string]string{"SITE_URL": "{address: web}"}, originals)
	file := setup(t, ecsNotesFile(dir, ""))
	mustCLI(t, "apply", "-f", file)
	staleKeyThroughAnUpdate(t, file, dir, originals, func() bool {
		all, _ := ecsSecret(t, f.secrets[ecsStackSecret])
		_, there := all["notes/SITE_URL"]
		return there
	})
	if _, notes := ecsSecret(t, f.secrets[ecsStackSecret]); notes["notes"][writtenAnnotation] != "DATABASE_URL" {
		t.Errorf("the record after the update: %q", notes["notes"][writtenAnnotation])
	}
}

// --- Azure Container Apps: each key is a Key Vault secret.

const caRecordName = "stacks/notes/container-apps.json"

// caNotes is the fake Azure with the real Helm, and the notes stack on it
// from the chart in dir.
func caNotes(t *testing.T, dir string) (*caFake, string) {
	t.Helper()
	needHelm(t)
	realServer(t)
	c := newCAFake(t)
	c.helm = execTool
	oldRunner, oldSubnet, oldResolver := toolRunner, caSubnetOf, caResolver
	toolRunner, caResolver = c, noDNS{}
	caSubnetOf = func(context.Context, infraTarget, string) (string, error) {
		return "/subscriptions/sub-1/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/container-apps", nil
	}
	t.Cleanup(func() { toolRunner, caSubnetOf, caResolver = oldRunner, oldSubnet, oldResolver })
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	return c, setup(t, "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: azure, account: sub-1, location: westeurope, resourceGroup: acme-prod}\n"+
		"stacks:\n  notes:\n    target: prod\n    runsOn: container-apps\n    release: "+dir+"\n"+
		"    profile: production\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n")
}

func (c *caFake) releaseRecord(t *testing.T) caRecord {
	t.Helper()
	var r caRecord
	if err := json.Unmarshal(c.records[caRecordName], &r); err != nil {
		t.Fatalf("the record: %v", err)
	}
	return r
}

func TestContainerAppsDeletesAStaleKeysSecretAfterTheRollout(t *testing.T) {
	dir := notesChart(t)
	originals := map[string][]byte{}
	rewrite(t, dir, staleKeys, originals)
	c, file := caNotes(t, dir)
	mustCLI(t, "apply", "-f", file)
	if got := c.releaseRecord(t).Written["notes"]; !slices.Equal(got, []string{"DATABASE_URL", "SITE_URL"}) {
		t.Fatalf("the record of written keys is %v", got)
	}
	site, old, hand := containerapps.SecretName("notes", "SITE_URL"), containerapps.SecretName("notes", "OLD_TOKEN"), containerapps.SecretName("notes", "HAND_KEY")
	c.vault[hand] = "by-hand"
	token := c.vault[old]

	rewrite(t, dir, nil, originals)
	staleDiff(t, mustCLI(t, "diff", "-f", file))

	var progress bytes.Buffer
	stackProgress = &progress
	c.ran = nil
	mustCLI(t, "apply", "-f", file)
	if _, there := c.vault[site]; there {
		t.Error("SITE_URL's secret is still in the vault")
	}
	if c.deleted[site] == "" {
		t.Error("SITE_URL's secret was not deleted the way the vault keeps it")
	}
	if c.vault[old] != token || c.vault[hand] != "by-hand" {
		t.Error("a key that is not stale was changed or taken away")
	}
	if got := c.releaseRecord(t).Written["notes"]; !slices.Equal(got, []string{"DATABASE_URL"}) {
		t.Errorf("the record after the key went: %v", got)
	}
	// After the apps run their new revisions, with its name only.
	waited, deleted := -1, -1
	for i, l := range c.ran {
		if strings.HasPrefix(l, "az containerapp revision show --name notes-web") {
			waited = i
		}
		if strings.HasPrefix(l, "az keyvault secret delete") {
			deleted = i
			if !strings.Contains(l, "--name "+site+" ") {
				t.Errorf("deleted another secret: %s", l)
			}
		}
	}
	if deleted < 0 || deleted < waited {
		t.Errorf("the key must go after the new revisions are healthy (wait %d, delete %d):\n%s", waited, deleted, strings.Join(c.ran, "\n"))
	}
	for _, want := range []string{"Taking SITE_URL out of Secret notes", "Keeping OLD_TOKEN in Secret notes"} {
		if !strings.Contains(progress.String(), want) {
			t.Errorf("apply did not say %q:\n%s", want, progress.String())
		}
	}
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "SITE_URL") || strings.Contains(out, "OLD_TOKEN") {
		t.Errorf("diff after the key went:\n%s", out)
	}

	// A version that reads the key again writes it to the secret the
	// vault still keeps, recovered.
	rewrite(t, dir, map[string]string{"SITE_URL": "{address: web}"}, originals)
	mustCLI(t, "apply", "-f", file)
	if c.vault[site] != "https://notes.acme.com" || c.deleted[site] != "" {
		t.Errorf("SITE_URL is not back: %q, deleted %q", c.vault[site], c.deleted[site])
	}
	if len(c.lines("az keyvault secret recover")) != 1 {
		t.Errorf("the deleted secret was not recovered: %v", c.lines("az keyvault secret"))
	}
}

func TestContainerAppsAnUpdateKeepsAStaleKeyUntilItStayedHealthy(t *testing.T) {
	dir := notesChart(t)
	originals := map[string][]byte{}
	rewrite(t, dir, map[string]string{"SITE_URL": "{address: web}"}, originals)
	c, file := caNotes(t, dir)
	mustCLI(t, "apply", "-f", file)
	site := containerapps.SecretName("notes", "SITE_URL")
	staleKeyThroughAnUpdate(t, file, dir, originals, func() bool {
		_, there := c.vault[site]
		return there
	})
	if got := c.releaseRecord(t).Written["notes"]; !slices.Equal(got, []string{"DATABASE_URL"}) {
		t.Errorf("the record after the update: %v", got)
	}
}

// --- Cloud Run: each key is a Secret Manager secret the configuration
// makes.

func cloudRunNotes(t *testing.T, dir string) (*fakeGoogle, string) {
	t.Helper()
	needHelm(t)
	realServer(t)
	newFakeCluster(t)
	g := newFakeGoogle(t)
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2-secret@db.acme.internal:3306/notes")
	return g, setup(t, cloudRunFile(dir))
}

func (g *fakeGoogle) releaseRecord(t *testing.T) cloudRunRecord {
	t.Helper()
	var r cloudRunRecord
	if err := json.Unmarshal([]byte(g.record), &r); err != nil {
		t.Fatalf("the record: %v", err)
	}
	return r
}

// Before, the configuration destroyed a key's secret as soon as no
// container read it: in the first targeted apply, before the services
// moved, and a generated key's with it.
func TestCloudRunTakesAStaleKeysSecretAwayAfterTheRollout(t *testing.T) {
	dir := notesChart(t)
	originals := map[string][]byte{}
	rewrite(t, dir, staleKeys, originals)
	g, file := cloudRunNotes(t, dir)
	mustCLI(t, "apply", "-f", file)
	if got := g.releaseRecord(t).Secrets["notes"].Written; !slices.Equal(got, []string{"DATABASE_URL", "SITE_URL"}) {
		t.Fatalf("the record of written keys is %v", got)
	}
	site, old := "notes-notes-SITE_URL", "notes-notes-OLD_TOKEN"
	token := slices.Clone(g.secrets[old])
	if len(token) == 0 || !slices.Contains(g.keys, site) {
		t.Fatalf("the first version's keys have no secrets: %v", g.keys)
	}

	rewrite(t, dir, nil, originals)
	g.stepsSoFar()
	out := mustCLI(t, "diff", "-f", file)
	staleDiff(t, out)
	if !strings.Contains(out, `cloud run: destroy google_secret_manager_secret.key["notes-notes-SITE_URL"]`) || strings.Contains(out, old) {
		t.Errorf("the plan in diff:\n%s", out)
	}

	var progress bytes.Buffer
	stackProgress = &progress
	mustCLI(t, "apply", "-f", file)
	steps := g.stepsSoFar()
	services := strings.Index(steps, "apply services")
	if gone := strings.Index(steps, "destroy secret "+site); gone < 0 || gone < services {
		t.Errorf("SITE_URL's secret must go after the services moved: %s", steps)
	}
	if strings.Count(steps, "destroy secret") != 1 {
		t.Errorf("more than SITE_URL's secret went: %s", steps)
	}
	if _, there := g.secrets[site]; there {
		t.Error("SITE_URL's secret is still there")
	}
	if !slices.Equal(g.secrets[old], token) {
		t.Errorf("OLD_TOKEN's secret changed: %d versions", len(g.secrets[old]))
	}
	r := g.releaseRecord(t).Secrets["notes"]
	if _, there := r.Versions["SITE_URL"]; there || !slices.Equal(r.Written, []string{"DATABASE_URL"}) || r.Versions["OLD_TOKEN"] == "" {
		t.Errorf("the record after the key went: written %v, versions %v", r.Written, r.Versions)
	}
	for _, want := range []string{"Taking SITE_URL out of Secret notes", "Keeping OLD_TOKEN in Secret notes"} {
		if !strings.Contains(progress.String(), want) {
			t.Errorf("apply did not say %q:\n%s", want, progress.String())
		}
	}

	// A generated key keeps its secret for good.
	mustCLI(t, "apply", "-f", file)
	if steps := g.stepsSoFar(); strings.Contains(steps, "destroy secret") || !slices.Equal(g.secrets[old], token) {
		t.Errorf("a later apply took a secret away: %s", steps)
	}
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "SITE_URL") || strings.Contains(out, "OLD_TOKEN") {
		t.Errorf("diff after the key went:\n%s", out)
	}
}

// A record from before the written keys were kept takes no key's secret
// away: the first apply says once how to, and keeps the record from then
// on.
func TestCloudRunASecretFromBeforeTheRecordKeepsItsKeys(t *testing.T) {
	dir := notesChart(t)
	originals := map[string][]byte{}
	rewrite(t, dir, map[string]string{"SITE_URL": "{address: web}"}, originals)
	g, file := cloudRunNotes(t, dir)
	mustCLI(t, "apply", "-f", file)
	r := g.releaseRecord(t)
	s := r.Secrets["notes"]
	s.Written = nil
	r.Secrets["notes"] = s
	b, _ := json.Marshal(r)
	if g.record = string(b); strings.Contains(g.record, `"written":[`) {
		t.Fatalf("the record still keeps the written keys: %s", g.record)
	}

	rewrite(t, dir, nil, originals)
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "SITE_URL") {
		t.Errorf("diff counts a key it has no record of:\n%s", out)
	}
	g.stepsSoFar()
	var progress bytes.Buffer
	stackProgress = &progress
	mustCLI(t, "apply", "-f", file)
	if steps := g.stepsSoFar(); strings.Contains(steps, "destroy secret") || len(g.secrets["notes-notes-SITE_URL"]) == 0 {
		t.Errorf("a key with no record lost its secret: %s", steps)
	}
	hint := "Secret notes holds SITE_URL, which the description does not read. They were there before Differently recorded the keys it writes, so it leaves them; if nothing else reads them, take them out, every version for good, with: gcloud secrets delete notes-notes-SITE_URL --project=acme-prod"
	if !strings.Contains(progress.String(), hint) {
		t.Errorf("apply did not say how to take it out:\n%s", progress.String())
	}
	if got := g.releaseRecord(t).Secrets["notes"].Written; !slices.Equal(got, []string{"DATABASE_URL"}) {
		t.Errorf("the record is %v", got)
	}
	progress.Reset()
	mustCLI(t, "apply", "-f", file)
	if strings.Contains(progress.String(), "SITE_URL") || len(g.secrets["notes-notes-SITE_URL"]) == 0 {
		t.Errorf("the hint is said again, or the secret went:\n%s", progress.String())
	}
}

func TestCloudRunAnUpdateKeepsAStaleKeyUntilItStayedHealthy(t *testing.T) {
	dir := notesChart(t)
	originals := map[string][]byte{}
	rewrite(t, dir, map[string]string{"SITE_URL": "{address: web}"}, originals)
	g, file := cloudRunNotes(t, dir)
	mustCLI(t, "apply", "-f", file)
	staleKeyThroughAnUpdate(t, file, dir, originals, func() bool {
		return len(g.secrets["notes-notes-SITE_URL"]) > 0
	})
	if got := g.releaseRecord(t).Secrets["notes"].Written; !slices.Equal(got, []string{"DATABASE_URL"}) {
		t.Errorf("the record after the update: %v", got)
	}
}

// Every key a record names keeps its secret while it is there, whether the
// description lists it or not and whether a container reads it or not: a
// value that turns a secretKeyRef off, or a Secret the description drops,
// never destroys one. Only a key removeStaleKeys takes away goes. (The
// chart contract refuses a stack whose pods read no key the description
// lists, so the first case reaches apply only through a chart value the
// check does not see.)
func TestCloudRunKeepsEveryRecordedKeyThatIsThere(t *testing.T) {
	record := &cloudRunRecord{Secrets: map[string]cloudRunSecret{
		// SITE_URL is listed, its secretKeyRef switched off by a value;
		// GONE_KEY's secret was taken out by hand.
		"notes": {Written: []string{"DATABASE_URL", "SITE_URL"}, Made: []string{"OLD_TOKEN"},
			Versions: map[string]string{"DATABASE_URL": "1", "SITE_URL": "1", "OLD_TOKEN": "1", "GONE_KEY": "2"}},
		// A Secret the description no longer has.
		"notes-hooks": {Written: []string{"HOOK_URL"}, Made: []string{"HOOK_TOKEN"}},
		// One this identity may not read: every key stays.
		"notes-denied": {Written: []string{"X"}},
	}}
	found := map[string][]string{"notes": {"DATABASE_URL", "OLD_TOKEN", "SITE_URL"}, "notes-hooks": {"HOOK_TOKEN", "HOOK_URL"}}
	want := map[string][]string{
		"notes":        {"DATABASE_URL", "OLD_TOKEN", "SITE_URL"},
		"notes-hooks":  {"HOOK_TOKEN", "HOOK_URL"},
		"notes-denied": {"X"},
	}
	if got := cloudRunKeep(record, found, nil); !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("kept %v, want %v", got, want)
	}
	want["notes"] = []string{"DATABASE_URL", "OLD_TOKEN"}
	if got := cloudRunKeep(record, found, map[string][]string{"notes": {"SITE_URL"}}); !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("with SITE_URL taken away, kept %v, want %v", got, want)
	}
}

// A Secret the description no longer has keeps every key: nothing says
// the services that run once the apply is done do not read them.
var hookRead = regexp.MustCompile(`google_secret_manager_secret\.key\["notes-notes-hooks-[A-Z_]+"\]\.secret_id`)

func TestCloudRunASecretTheDescriptionDropsKeepsItsKeys(t *testing.T) {
	dir := notesChart(t)
	withHooks(t, dir)
	g, file := cloudRunNotes(t, dir)
	if err := os.WriteFile(file, []byte(cloudRunFile(dir)+"    parts: [hooks]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustCLI(t, "apply", "-f", file)
	hooks := map[string][]string{}
	for _, k := range []string{"HOOK_URL", "HOOK_TOKEN"} {
		id := cloudrun.SecretID("notes", "notes-hooks", k)
		if len(g.secrets[id]) == 0 || !slices.Contains(g.keys, id) {
			t.Fatalf("%s has no secret: %v", k, g.keys)
		}
		hooks[id] = slices.Clone(g.secrets[id])
	}
	if !hookRead.MatchString(g.applied) {
		t.Fatalf("no service reads the part's Secret:\n%s", g.applied)
	}

	// The part goes, and its Secret with it.
	if err := os.WriteFile(file, []byte(cloudRunFile(dir)), 0o600); err != nil {
		t.Fatal(err)
	}
	g.stepsSoFar()
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "destroy google_secret_manager_secret.key") {
		t.Errorf("diff plans to destroy a dropped Secret's keys:\n%s", out)
	}
	for range 2 {
		mustCLI(t, "apply", "-f", file)
		if steps := g.stepsSoFar(); strings.Contains(steps, "destroy secret") {
			t.Errorf("a dropped Secret's keys lost their secrets: %s", steps)
		}
		for id, versions := range hooks {
			if !slices.Equal(g.secrets[id], versions) || !slices.Contains(g.keys, id) {
				t.Errorf("%s went or changed", id)
			}
		}
		if hookRead.MatchString(g.applied) {
			t.Errorf("a service still reads the dropped Secret:\n%s", g.applied)
		}
	}
	if r := g.releaseRecord(t).Secrets["notes-hooks"]; !slices.Equal(r.Written, []string{"HOOK_URL"}) {
		t.Errorf("the dropped Secret's record: %+v", r)
	}
}

func TestECSASecretTheDescriptionDropsKeepsItsKeys(t *testing.T) {
	f := ecsSetup(t)
	dir := notesChart(t)
	withHooks(t, dir)
	file := setup(t, ecsNotesFile(dir, "    parts: [hooks]\n"))
	mustCLI(t, "apply", "-f", file)
	before, _ := ecsSecret(t, f.secrets[ecsStackSecret])
	for _, k := range []string{"notes-hooks/HOOK_URL", "notes-hooks/HOOK_TOKEN"} {
		if before[k] == "" {
			t.Fatalf("the secret has no %s: %v", k, slices.Sorted(maps.Keys(before)))
		}
	}

	if err := os.WriteFile(file, []byte(ecsNotesFile(dir, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	setChartVersion(t, dir, "1.4.3")
	mustCLI(t, "apply", "-f", file)
	after, notes := ecsSecret(t, f.secrets[ecsStackSecret])
	for _, k := range []string{"notes-hooks/HOOK_URL", "notes-hooks/HOOK_TOKEN"} {
		if after[k] != before[k] {
			t.Errorf("%s went or changed once the description dropped its Secret", k)
		}
	}
	if notes["notes-hooks"][writtenAnnotation] != "HOOK_URL" {
		t.Errorf("the dropped Secret's record: %v", notes["notes-hooks"])
	}
}
