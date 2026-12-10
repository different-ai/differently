package main

import (
	"bytes"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A person whose kubectl context may change only the stack's namespace
// (the edit or admin role bound there) can install and update the stack
// in a namespace a cluster admin made: apply leaves the Namespace alone
// and does without reading the cluster's ingress and storage classes.
func TestApplyWithARoleInOneNamespace(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	f.namespaces, f.rbac = []string{"notes"}, "alice"
	var progress bytes.Buffer
	stackProgress = &progress
	file := setup(t, stackFile(notesChart(t), evaluation))

	mustCLI(t, "apply", "-f", file)
	for _, a := range f.applied {
		if strings.HasPrefix(a, "Namespace ") {
			t.Fatalf("apply changed the Namespace that was there: %v", f.applied)
		}
	}
	if f.upgrades != 1 {
		t.Fatalf("helm ran %d times", f.upgrades)
	}
	for _, want := range []string{
		"Could not check that the cluster has IngressClass differently: kubectl context lab may not read ingress classes, which belong to no namespace",
		"Could not check that the cluster has a default StorageClass: kubectl context lab may not list storage classes",
	} {
		if !strings.Contains(progress.String(), want) {
			t.Errorf("apply does not say %q:\n%s", want, progress.String())
		}
	}
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Fatalf("applied again, nothing changes:\n%s", out)
	}
}

// A namespace that is missing is created, and when the context may not,
// the cluster's refusal is what apply says.
func TestApplySaysTheClusterRefusedTheNamespace(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	f.rbac = "alice"
	file := setup(t, stackFile(notesChart(t), evaluation))

	out, _, err := runCLI(t, "", "apply", "-f", file)
	if err == nil {
		t.Fatal("apply went ahead without the namespace")
	}
	if said := out + err.Error(); !strings.Contains(said, `create the namespace notes: namespaces "notes" is forbidden: User "alice" cannot create resource "namespaces" in API group "" at the cluster scope`) {
		t.Fatalf("apply does not say what the cluster refused:\n%s", said)
	}
}

// Installing the updater grants roles, which a person who may change only
// the namespace cannot do. diff asks the cluster with a dry run, so the
// stack stops before anything is deployed, and what the cluster refused is
// said in full, with the way on.
func TestTheUpdaterRefusedByTheClusterSaysWhy(t *testing.T) {
	needHelm(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	t.Setenv("DIFFERENTLY_UPDATER_IMAGE", "registry.example.com/differently-updater:test")
	t.Setenv("REGISTRY_USER", "robot")
	t.Setenv("REGISTRY_TOKEN", "s3cret")
	f := newFakeCluster(t, "lab")
	p := newPublisher(t, f, testRef)
	p.release("1.4.2", nil)
	f.namespaces = []string{"notes"}
	signIn := "    registry: {username: env:REGISTRY_USER, password: env:REGISTRY_TOKEN}\n"
	file := setup(t, rangedStack("^1.4.0", signIn+p.updatesBlock("      auto: true\n")))
	mustCLI(t, "apply", "-f", file)
	// Take the updater away again, and come back as a namespace admin.
	f.rbac = "carol"
	delete(f.objects, "CronJob notes/notes-updater")

	out, _, err := runCLI(t, "", "apply", "-f", file)
	if err == nil {
		t.Fatal("the updater was installed though the cluster refused its roles")
	}
	said := out + err.Error()
	for _, want := range []string{
		`updater: the cluster refuses the rights it is given: roles.rbac.authorization.k8s.io "notes-updater" is forbidden: user "carol" is attempting to grant RBAC permissions not currently held`,
		`clusterroles.rbac.authorization.k8s.io "differently-updater-notes-notes" is forbidden: User "carol" cannot get resource "clusterroles"`,
		"a cluster admin applies this stack once, or set updates.runner: external",
	} {
		if !strings.Contains(said, want) {
			t.Errorf("apply does not say %q:\n%s", want, said)
		}
	}
	if strings.Contains(said, "s3cret") || strings.Contains(said, "groups=") {
		t.Fatalf("the refusal carries more than the refusal:\n%s", said)
	}
	// No role in the namespace lets a person grant the updater's rights:
	// edit and view hold no roles, so neither is suggested.
	if strings.Contains(said, "--clusterrole=") || strings.Contains(said, "kubectl create role") {
		t.Errorf("a refused grant is said as a role to ask for:\n%s", said)
	}
}

func TestRBACRefusals(t *testing.T) {
	out := `cronjob.batch/x-updater created
Error from server (Forbidden): error when retrieving current configuration of:
Resource: "rbac.authorization.k8s.io/v1, Resource=roles", GroupVersionKind: "rbac.authorization.k8s.io/v1, Kind=Role"
Name: "x-updater", Namespace: "team-a"
from server for: "STDIN": roles.rbac.authorization.k8s.io "x-updater" is forbidden: User "alice" cannot get resource "roles" in API group "rbac.authorization.k8s.io" in the namespace "team-a"
Error from server (Forbidden): error when creating "STDIN": roles.rbac.authorization.k8s.io "y" is forbidden: user "carol" (groups=["a" "system:authenticated"]) is attempting to grant RBAC permissions not currently held:
{APIGroups:["*"], Resources:["*"], Verbs:["*"]}
The Secret "z" is invalid: data[KEY]: Invalid value: "hunter2"`
	got := rbacRefusals(out)
	want := `roles.rbac.authorization.k8s.io "x-updater" is forbidden: User "alice" cannot get resource "roles" in API group "rbac.authorization.k8s.io" in the namespace "team-a"; ` +
		`roles.rbac.authorization.k8s.io "y" is forbidden: user "carol" is attempting to grant RBAC permissions not currently held`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if rbacRefusals("The Secret \"z\" is invalid: data[KEY]: Invalid value: \"hunter2\"") != "" {
		t.Fatal("a line that is not an RBAC refusal was taken")
	}
}

// A cluster admin installed the updater once. A person whose role covers
// only the namespace then changes an input: the updater's settings change
// with it, but its rights do not, so apply leaves its Role and ClusterRole
// as they are and the person's apply goes through. When the rights it is
// given do change, diff stops the stack before Helm runs.
func TestAnEditorChangesAStackWhoseUpdaterAnAdminInstalled(t *testing.T) {
	needHelm(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	t.Setenv("DIFFERENTLY_UPDATER_IMAGE", "registry.example.com/differently-updater:test")
	f := newFakeCluster(t, "lab")
	p := newPublisher(t, f, testRef)
	p.release("1.4.2", nil)
	f.namespaces = []string{"notes"}
	file := setup(t, rangedStack("^1.4.0", p.updatesBlock("      auto: true\n")))
	mustCLI(t, "apply", "-f", file)

	f.rbac = "alice"
	moveTo := func(address string) {
		t.Helper()
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(regexp.MustCompile(`address: [a-z.]+`).ReplaceAllString(string(b), "address: "+address)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	moveTo("notes.example.org")
	upgrades, applied := f.upgrades, len(f.applied)
	out, _, err := runCLI(t, "", "apply", "-f", file)
	if err != nil {
		t.Fatalf("an editor's apply of a stack whose updater exists: %v\n%s", err, out)
	}
	if f.upgrades != upgrades+1 {
		t.Fatalf("helm ran %d times, want one more than %d", f.upgrades, upgrades)
	}
	now := f.applied[applied:]
	if !slices.Contains(now, "CronJob notes/notes-updater") || !slices.Contains(now, "ConfigMap notes/notes-updater") {
		t.Fatalf("the updater's settings were not applied: %v", now)
	}
	for _, a := range now {
		if strings.HasPrefix(a, "Role ") || strings.HasPrefix(a, "ClusterRole") || strings.HasPrefix(a, "RoleBinding ") {
			t.Fatalf("apply gave the updater rights that did not change: %v", now)
		}
	}

	// The rights the updater is given change, as with a release that
	// gives it one more: the editor's diff stops before Helm runs.
	f.objects["CronJob notes/notes-updater"] = regexp.MustCompile(`"differently.dev/updater-grants":"[^"]*"`).
		ReplaceAllString(f.objects["CronJob notes/notes-updater"], `"differently.dev/updater-grants":"older"`)
	moveTo("notes.example.net")
	diff, _, _ := runCLI(t, "", "diff", "-f", file)
	for _, want := range []string{
		"! stack/notes",
		`updater: the cluster refuses the rights it is given: roles.rbac.authorization.k8s.io "notes-updater" is forbidden: user "alice" is attempting to grant RBAC permissions not currently held`,
		"a cluster admin applies this stack once",
	} {
		if !strings.Contains(diff, want) {
			t.Errorf("diff does not say %q:\n%s", want, diff)
		}
	}
	upgrades = f.upgrades
	if _, _, err := runCLI(t, "", "apply", "-f", file); err == nil || f.upgrades != upgrades {
		t.Fatalf("apply went on to Helm (%d → %d runs) though the updater's rights are refused: %v", upgrades, f.upgrades, err)
	}
}

// A step that fails after the stack was deployed says that it was: the
// release is not "unchanged".
func TestApplySaysWhatADeployedStackAlreadyDid(t *testing.T) {
	needHelm(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	t.Setenv("DIFFERENTLY_UPDATER_IMAGE", "registry.example.com/differently-updater:test")
	f := newFakeCluster(t, "lab")
	p := newPublisher(t, f, testRef)
	p.release("1.4.2", nil)
	file := setup(t, rangedStack("^1.4.0", p.updatesBlock("      auto: true\n")))
	mustCLI(t, "apply", "-f", file)

	b, _ := os.ReadFile(file)
	if err := os.WriteFile(file, []byte(strings.Replace(string(b), "notes.acme.com", "notes.example.org", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	f.failKind = "CronJob"
	upgrades := f.upgrades
	_, _, err := runCLI(t, "", "apply", "-f", file)
	if err == nil {
		t.Fatal("apply passed though the updater's CronJob was refused")
	}
	if f.upgrades != upgrades+1 {
		t.Fatalf("helm ran %d times, want %d", f.upgrades, upgrades+1)
	}
	want := "(applied 0 of 1. Before this step failed, the stack was updated with the changes above (chart 1.4.2); the rest is unchanged"
	// The webhook's words are not repeated: that kubectl apply carries the
	// updater's Secret, whose output is never shown.
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("apply does not say what it did:\n%v", err)
	}
}
