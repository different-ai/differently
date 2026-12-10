package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

// The updater's rights are its ServiceAccount, Role, ClusterRole and their
// bindings. One deleted or changed in the cluster after apply leaves the
// updater failing in its Job's log only, so diff names it and apply puts
// it back.
func TestTheUpdaterGetsItsRightsBack(t *testing.T) {
	needHelm(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	t.Setenv("DIFFERENTLY_UPDATER_IMAGE", "registry.example.com/differently-updater:test")
	f := newFakeCluster(t, "lab")
	p := newPublisher(t, f, testRef)
	p.release("1.4.2", nil)
	file := setup(t, rangedStack("^1.4.0", p.updatesBlock("      auto: true\n")))
	mustCLI(t, "apply", "-f", file)
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Fatalf("applied, nothing changes:\n%s", out)
	}

	delete(f.objects, "Role notes/notes-updater")
	f.objects["ClusterRoleBinding /differently-updater-notes-notes"] = strings.Replace(
		f.objects["ClusterRoleBinding /differently-updater-notes-notes"], `"name":"notes-updater"`, `"name":"someone-else"`, 1)
	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"updater: its Role notes-updater is missing from the cluster; apply puts it back",
		"updater: the subjects of its ClusterRoleBinding differently-updater-notes-notes were changed in the cluster; apply puts back what it gives",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff does not say %q:\n%s", want, out)
		}
	}
	mustCLI(t, "apply", "-f", file)
	if f.objects["Role notes/notes-updater"] == "" {
		t.Fatal("apply did not put the Role back")
	}
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Fatalf("put back, nothing changes:\n%s", out)
	}

	// A binding given another role cannot be changed back in place: the
	// API server refuses a new roleRef, so apply deletes it first. The
	// rights apply gives are the same as last time, so the hash on the
	// CronJob still matches: what the cluster holds is enough to give them
	// all again, and diff asks the cluster first.
	grantsHash := func() string {
		var cj struct {
			Metadata struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		}
		_ = json.Unmarshal([]byte(f.objects["CronJob notes/notes-updater"]), &cj)
		return cj.Metadata.Annotations[updaterGrantsAnnotation]
	}
	hash := grantsHash()
	if hash == "" {
		t.Fatal("the CronJob keeps no hash of the updater's rights")
	}
	var ran []string
	run := runInstallCommand
	t.Cleanup(func() { runInstallCommand = run })
	runInstallCommand = func(ctx context.Context, input []byte, name string, args ...string) ([]byte, error) {
		ran = append(ran, name+" "+strings.Join(args, " "))
		return run(ctx, input, name, args...)
	}
	f.objects["RoleBinding notes/notes-updater"] = strings.Replace(
		f.objects["RoleBinding notes/notes-updater"], `"kind":"Role","name":"notes-updater"`, `"kind":"ClusterRole","name":"view"`, 1)
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out,
		"updater: its RoleBinding notes-updater was given another role in the cluster; apply deletes it and makes it again, since Kubernetes changes no binding's role in place") {
		t.Fatalf("diff does not name the binding's role:\n%s", out)
	}
	if !slices.ContainsFunc(ran, func(c string) bool { return strings.Contains(c, " apply --dry-run=server ") }) {
		t.Errorf("diff did not ask the cluster whether it may give the rights again: %q", ran)
	}
	ran, applied := nil, len(f.applied)
	mustCLI(t, "apply", "-f", file)
	if !strings.Contains(f.objects["RoleBinding notes/notes-updater"], `"kind":"Role","name":"notes-updater"`) {
		t.Fatalf("apply did not give the binding its role back: %s", f.objects["RoleBinding notes/notes-updater"])
	}
	if !slices.Contains(ran, "kubectl --context lab --namespace notes delete --ignore-not-found rolebinding.rbac.authorization.k8s.io/notes-updater") {
		t.Errorf("apply did not delete the binding first: %q", ran)
	}
	for _, want := range []string{"Role notes/notes-updater", "RoleBinding notes/notes-updater", "ClusterRole /differently-updater-notes-notes", "ClusterRoleBinding /differently-updater-notes-notes"} {
		if !slices.Contains(f.applied[applied:], want) {
			t.Errorf("apply did not give the updater its %s again: %q", want, f.applied[applied:])
		}
	}
	if grantsHash() != hash {
		t.Errorf("the hash of the rights changed with the same rights: %q, was %q", grantsHash(), hash)
	}
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Fatalf("given its role back, nothing changes:\n%s", out)
	}

	// A kubectl context that may not read the ClusterRole, as one whose
	// role covers only the namespace: what it cannot read is not compared.
	read := toolRun
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		if name == "kubectl" && strings.Contains(strings.Join(args, " "), " get clusterrole") {
			return "", errors.New(`Error from server (Forbidden): clusterroles.rbac.authorization.k8s.io "differently-updater-notes-notes" is forbidden: User "alice" cannot get resource "clusterroles" in API group "rbac.authorization.k8s.io" at the cluster scope`)
		}
		return read(ctx, name, args...)
	}
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Fatalf("a context that may not read the ClusterRole:\n%s", out)
	}
}
