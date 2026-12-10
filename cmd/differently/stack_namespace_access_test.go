package main

import (
	"bytes"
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
// the namespace cannot do. What the cluster refused is said in full, though
// the same kubectl apply carries the updater's Secret, and so is the way on.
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
		`install the updater of notes: roles.rbac.authorization.k8s.io "notes-updater" is forbidden: user "carol" is attempting to grant RBAC permissions not currently held`,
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
