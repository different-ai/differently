package main

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/tfrun"
)

var reviewValue = regexp.MustCompile(`--review ([0-9a-f]{16})`)

// remove on a cluster with a managed database: it refuses while the state
// says the database is protected, and says how to lift it. Then it prints
// what it deletes and loses with a review value and changes nothing; only
// that value runs it. It snapshots the database first, takes the release
// away, deletes the stack's Secrets and destroys the needs, and the next
// remove finds nothing left.
func TestRemoveDeletesAStackAfterASnapshotInOneReviewedStep(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	cloud := newFakeCloud(t, f)
	file := setup(t, managedFile(notesChart(t), ""))
	mustCLI(t, "apply", "-f", file)
	if f.version != "1.4.2" || !cloud.applied || f.secrets["notes/notes"] == nil {
		t.Fatalf("apply did not deploy the stack: version %q, needs %v", f.version, cloud.applied)
	}
	applied := appliedNeedsFile(file, "prod", "notes")
	if _, err := os.Stat(applied); err != nil {
		t.Fatalf("apply left no note of the needs it made: %v", err)
	}

	// The small profile protects the database, as the state says.
	cloud.protected = true
	out, _, err := runCLI(t, "", "remove", "notes", "-f", file)
	if err == nil || !strings.Contains(out, "! needs.database (aws_db_instance acme-notes-database): deletion protection is on. Set deletionProtection: false under stacks.notes.needs.database, run differently apply, then differently remove notes again.") {
		t.Fatalf("remove of a protected database: %v\n%s", err, out)
	}
	// The same refusal as JSON: the plan, and an exit an agent can read.
	js, _, err := runCLI(t, "", "remove", "notes", "-f", file, "-o", "json")
	var refused struct {
		Refused []string `json:"refused"`
		Review  string   `json:"review"`
	}
	if err == nil || json.Unmarshal([]byte(js), &refused) != nil || len(refused.Refused) != 1 || refused.Review != "" {
		t.Fatalf("a refused plan as JSON: %v\n%s", err, js)
	}
	if reviewValue.MatchString(out) {
		t.Errorf("a refused removal printed a review value:\n%s", out)
	}
	if _, _, err := runCLI(t, "", "remove", "notes", "-f", file, "--review", "0123456789abcdef"); err == nil || !strings.Contains(err.Error(), "cannot be removed yet") {
		t.Errorf("remove --review of a protected database: %v", err)
	}

	cloud.protected = false
	out = mustCLI(t, "remove", "notes", "-f", file)
	for _, want := range []string{
		"remove stack/notes: version 1.4.2 deployed on the target's Kubernetes cluster (target prod (kubectl context differently-prod))",
		"snapshot: needs.database: Amazon RDS for MySQL, before anything is deleted.",
		"- Helm release notes (notes 1.4.2) in namespace notes on target prod (kubectl context differently-prod): helm uninstall",
		"- the stack's Secrets in namespace notes (notes)",
		"kubectl --context differently-prod --namespace notes delete --ignore-not-found secret/notes",
		"- the managed needs and the stack identity: 2 resources in the needs' state, destroyed with OpenTofu 1.11.2",
		"- aws_db_instance acme-notes-database",
		"data lost: needs.database: what is written to it after the snapshot",
		"data lost: The database of stack notes would be deleted.",
		"data lost: the keys Differently generated for the stack (notes/ENCRYPTION_KEY, notes/SESSION_SECRET)",
		"kept: namespace notes on target prod",
		"Review what is deleted and lost above, then run differently remove notes --review",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan lacks %q:\n%s", want, out)
		}
	}
	review := reviewValue.FindStringSubmatch(out)
	if review == nil {
		t.Fatalf("no review value:\n%s", out)
	}
	if f.version == "" || !cloud.applied || len(cloud.snapshots) != 0 || f.secrets["notes/notes"] == nil {
		t.Fatal("printing the plan changed something")
	}

	// The plan as JSON, for an agent: the same review.
	js = mustCLI(t, "remove", "notes", "-f", file, "-o", "json")
	var plan struct {
		Stack   string
		Review  string
		Deletes []struct{ What string }
	}
	if err := json.Unmarshal([]byte(js), &plan); err != nil || plan.Review != review[1] || len(plan.Deletes) != 3 {
		t.Fatalf("remove -o json: %v %+v\n%s", err, plan, js)
	}

	// Another value runs nothing.
	if _, _, err := runCLI(t, "", "remove", "notes", "-f", file, "--review", "0123456789abcdef"); err == nil || !strings.Contains(err.Error(), "differs or is out of date") {
		t.Fatalf("remove with another review: %v", err)
	}
	if f.version == "" || !cloud.applied {
		t.Fatal("a wrong review removed something")
	}

	out = mustCLI(t, "remove", "notes", "-f", file, "--review", review[1])
	if !strings.Contains(out, "Stack notes is removed.") || !strings.Contains(out, "snapshot kept: needs.database: acme-prod-notes-database-1-4-2-removed-") ||
		!strings.Contains(out, "take stacks.notes out, or the next differently apply deploys it again") {
		t.Errorf("remove --review:\n%s", out)
	}
	if f.release != nil || f.uninstalls != 1 {
		t.Errorf("the release is still there (%d uninstalls)", f.uninstalls)
	}
	if f.secrets["notes/notes"] != nil {
		t.Error("the stack's Secret is still there")
	}
	if cloud.applied || len(cloud.snapshots) != 1 {
		t.Errorf("needs still applied: %v, snapshots %v", cloud.applied, cloud.snapshots)
	}
	if _, err := os.Stat(applied); !os.IsNotExist(err) {
		t.Errorf("the note of the needs is still there: %v", err)
	}
	// The snapshot came before the needs were destroyed.
	snapshot, destroy := -1, -1
	for i, line := range cloud.ran {
		if strings.Contains(line, "rds create-db-snapshot") {
			snapshot = i
		}
		if strings.Contains(line, "tofu apply") {
			destroy = i
		}
	}
	if snapshot < 0 || snapshot > destroy {
		t.Errorf("the snapshot (command %d) did not come before the destroy (command %d)", snapshot, destroy)
	}

	// Nothing is left: the next plan says so and deletes nothing.
	out = mustCLI(t, "remove", "notes", "-f", file)
	if !strings.Contains(out, "Nothing of the stack is left to delete.") || !strings.Contains(out, "kept: nothing of the stack is deployed on the target's Kubernetes cluster") || reviewValue.MatchString(out) {
		t.Errorf("remove after remove:\n%s", out)
	}
}

// Cloud SQL keeps a final backup of an instance it deletes: remove keeps
// it and says so, and --no-final-backup turns it off before the destroy.
func TestRemoveKeepsCloudSQLsFinalBackupUnlessAsked(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	cloud := newFakeCloud(t, f)
	file := setup(t, managedFile(notesChart(t), ""))
	mustCLI(t, "apply", "-f", file)
	cloud.finalBackup = true

	out := mustCLI(t, "remove", "notes", "-f", file)
	kept := reviewValue.FindStringSubmatch(out)
	if !strings.Contains(out, "kept: needs.database: the final backup Cloud SQL takes of instance acme-notes-sql as it is deleted, kept 30 days and billed until it expires. differently remove notes --no-final-backup turns it off first") || kept == nil {
		t.Fatalf("the plan keeps the final backup and says so:\n%s", out)
	}
	out = mustCLI(t, "remove", "notes", "-f", file, "--no-final-backup")
	off := reviewValue.FindStringSubmatch(out)
	for _, want := range []string{
		"- needs.database: the final backup Cloud SQL would keep 30 days of instance acme-notes-sql, turned off first\n      gcloud sql instances patch acme-notes-sql --no-final-backup --project=",
		"data lost: needs.database: no final backup of instance acme-notes-sql is kept (--no-final-backup)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan lacks %q:\n%s", want, out)
		}
	}
	if off == nil || off[1] == kept[1] {
		t.Fatalf("the two plans need two review values: %v %v", kept, off)
	}
	// The value of the plan that keeps it does not turn it off.
	if _, _, err := runCLI(t, "", "remove", "notes", "-f", file, "--no-final-backup", "--review", kept[1]); err == nil || cloud.finalBackupOff {
		t.Fatalf("another plan's value ran: %v", err)
	}
	mustCLI(t, "remove", "notes", "-f", file, "--no-final-backup", "--review", off[1])
	if !cloud.finalBackupOff || cloud.applied {
		t.Fatalf("the final backup was turned off, then the needs destroyed: off %v, applied %v", cloud.finalBackupOff, cloud.applied)
	}
	patch, destroy := -1, -1
	for i, line := range f.ran {
		if strings.HasPrefix(line, "gcloud sql instances patch") {
			patch = i
		}
	}
	for i, line := range cloud.ran {
		if strings.Contains(line, "tofu apply") {
			destroy = i
		}
	}
	if patch < 0 || destroy < 0 {
		t.Errorf("the patch (%d) and the destroy (%d) both ran", patch, destroy)
	}
}

// A destroy that finds a user and a database already gone with their
// instance, as after a run that stopped half way, says how to forget them
// in the state, filled in.
func TestRemoveSaysHowToForgetWhatIsAlreadyGone(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	cloud := newFakeCloud(t, f)
	file := setup(t, managedFile(notesChart(t), ""))
	mustCLI(t, "apply", "-f", file)
	cloud.goneOnDestroy = true
	value := reviewValue.FindStringSubmatch(mustCLI(t, "remove", "notes", "-f", file))
	if value == nil {
		t.Fatal("no review value")
	}
	_, stderr, err := runCLI(t, "", "remove", "notes", "-f", file, "--review", value[1])
	if err == nil || !strings.Contains(err.Error(), "If what the cloud says is gone is gone, forget it in the state, then run differently remove again: `tofu -chdir=") ||
		!strings.Contains(err.Error(), "/rendered/prod/stacks/notes state rm 'google_sql_user.database' 'module.database.google_sql_database.default[0]'`") {
		t.Fatalf("the error says how to forget what is gone: %v\n%s", err, stderr)
	}
}

// On Cloud Run each key is its own Secret Manager secret: remove deletes
// the ones an older chart left too, found by the stack's labels, and no
// secret of another stack.
func TestRemoveDeletesTheStaleSecretsOfAStackOnCloudRun(t *testing.T) {
	old := toolRun
	t.Cleanup(func() { toolRun = old })
	var listed string
	toolRun = func(_ context.Context, name string, args ...string) (string, error) {
		listed = name + " " + strings.Join(args, " ")
		return "projects/acme-prod/secrets/notes-notes-secrets-SECRET_KEY\nprojects/acme-prod/secrets/notes-notes-secrets-OLD_TOKEN\n", nil
	}
	w := &stackWork{name: "notes", dep: &chart.Deployment{Secret: "notes-secrets", Keys: []chart.KeyUse{{Key: "SECRET_KEY", From: chart.Generated}}},
		at: stackPlace{Platform: platform.CloudRun, Cloud: &cloudPlace{Installation: "acme", Target: tfrun.Target{Name: "prod", Cloud: "gcp", Account: "acme-prod"}}}}
	commands, what, lost, _, err := removeSecrets(context.Background(), w)
	if err != nil {
		t.Fatal(err)
	}
	if listed != "gcloud secrets list --filter=labels.differently-installation=acme AND labels.differently-stack=notes --format=value(name) --project=acme-prod --quiet" {
		t.Errorf("the stack's secrets are listed by its labels: %s", listed)
	}
	var deleted []string
	for _, c := range commands {
		deleted = append(deleted, strings.Join(c, " "))
	}
	if want := []string{
		"gcloud secrets delete notes-notes-secrets-OLD_TOKEN --project=acme-prod --quiet",
		"gcloud secrets delete notes-notes-secrets-SECRET_KEY --project=acme-prod --quiet",
	}; !slices.Equal(deleted, want) || !strings.Contains(what, "2 Secret Manager secrets in project acme-prod") || len(lost) != 1 {
		t.Fatalf("both secrets go, the stale one too:\n%s\n%s\n%v", strings.Join(deleted, "\n"), what, lost)
	}
}

// A need the stack names with existing: is never deleted, and a stack
// with no managed need has no snapshot to take.
func TestRemoveLeavesAnExistingNeed(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	file := setup(t, stackFile(notesChart(t), evaluation+"    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n"))
	mustCLI(t, "apply", "-f", file)
	out := mustCLI(t, "remove", "notes", "-f", file)
	if !strings.Contains(out, "kept: needs.database: the mysql you run (existing:), which Differently did not create and never deletes") || strings.Contains(out, "snapshot:") {
		t.Errorf("remove with an existing need:\n%s", out)
	}
	review := reviewValue.FindStringSubmatch(out)
	if review == nil {
		t.Fatalf("no review value:\n%s", out)
	}
	mustCLI(t, "remove", "notes", "-f", file, "--review", review[1])
	if f.release != nil || f.secrets["notes/notes"] != nil {
		t.Error("the stack was not removed")
	}
	if strings.Contains(strings.Join(f.ran, "\n"), "hunter2") {
		t.Error("the existing database's password reached a command line")
	}
}

// On a cluster, the evaluation profile's MySQL runs as a container beside
// the stack: remove deletes it with its password and its disk, and says
// that its data is lost with no snapshot.
func TestRemoveDeletesTheContainersOfATrial(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	file := setup(t, stackFile(notesChart(t), evaluation))
	mustCLI(t, "apply", "-f", file)
	if f.labels["StatefulSet notes/notes-database"] == nil || f.secrets["notes/notes-database"] == nil {
		t.Fatalf("apply ran no database container: %v", f.applied)
	}
	out := mustCLI(t, "remove", "notes", "-f", file)
	for _, want := range []string{
		"needs.database: the mysql container Differently runs beside the stack (statefulset/notes-database), with its password and its disk",
		"kubectl --context lab --namespace notes delete --ignore-not-found networkpolicy.networking.k8s.io/notes-database service/notes-database statefulset.apps/notes-database secret/notes-database persistentvolumeclaim/data-notes-database-0",
		"needs.database: everything in the mysql container's disk: no snapshot is taken of it",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan lacks %q:\n%s", want, out)
		}
	}
	review := reviewValue.FindStringSubmatch(out)
	if review == nil {
		t.Fatalf("no review value:\n%s", out)
	}
	mustCLI(t, "remove", "notes", "-f", file, "--review", review[1])
	for _, key := range []string{"StatefulSet notes/notes-database", "Service notes/notes-database", "NetworkPolicy notes/notes-database", "PersistentVolumeClaim notes/data-notes-database-0"} {
		if _, ok := f.labels[key]; ok {
			t.Errorf("%s is still there", key)
		}
	}
	if f.release != nil || f.secrets["notes/notes"] != nil || f.secrets["notes/notes-database"] != nil {
		t.Error("the release or a Secret is still there")
	}
	if out = mustCLI(t, "remove", "notes", "-f", file); !strings.Contains(out, "Nothing of the stack is left to delete.") {
		t.Errorf("remove after remove:\n%s", out)
	}
}

func TestRemoveWantsAStackOfTheFile(t *testing.T) {
	file := setup(t, stackFile(notesChart(t), evaluation))
	if _, _, err := runCLI(t, "", "remove", "nope", "-f", file); err == nil || !strings.Contains(err.Error(), "has no stack nope (it has notes)") {
		t.Errorf("remove of a stack the file does not have: %v", err)
	}
}
