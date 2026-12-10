package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/needs"
)

// A version the updater in the cluster cannot read because a cloud call
// failed waits as a hold that status and the console show, and points at
// the updater's own identity, which a person's run does not use.
func TestARefusalFromTheCloudPointsAtTheUpdatersIdentity(t *testing.T) {
	err := errors.New("needs: gcloud: ERROR: (gcloud.storage.hmac.list) [updater@acme.iam.gserviceaccount.com] does not have permission")
	h := refusedHold(holdWords{stack: "notes", auto: true, inCluster: true}, "1.1.2", err)
	if h.Reason != holdRefused || !strings.HasPrefix(h.Why, "1.1.2 cannot be installed: needs: gcloud: ") || len(h.Do) != 2 ||
		h.Do[1] != "If that reads it from your machine, the updater's identity on the cloud lacks a right it was given, or its binding was removed: differently apply --stack notes gives it again" {
		t.Fatalf("hold: %+v", h)
	}
	if !strings.Contains(h.line(), "differently apply --stack notes gives it again") {
		t.Errorf("the record's line lacks the step: %s", h.line())
	}
	// A refusal the needs explain says its own fix, and only that.
	wi := fmt.Errorf("needs: %w", &needs.Refusal{Message: "The updater could not take its Google service account u@p.iam.gserviceaccount.com through Workload Identity: GKE's metadata server refused it a token.", Fix: "A person runs differently diff, which shows that binding among the updater's changes, and differently apply, which puts it back."})
	if h := refusedHold(holdWords{stack: "notes", auto: true, inCluster: true}, "1.1.2", wi); len(h.Do) != 1 || strings.Count(h.line(), "differently apply") != 1 {
		t.Errorf("two messages for a Workload Identity refusal: %+v\n%s", h, h.line())
	}
	// Without the updater in the cluster, nothing names its identity.
	if h := refusedHold(holdWords{stack: "notes"}, "1.1.2", err); len(h.Do) != 1 {
		t.Errorf("no updater in the cluster: %+v", h.Do)
	}
}

// A refusal from the cluster says who was refused and what gives it back:
// the updater's own Role for the updater, which apply puts back, and never
// the edit role to a check, which only reads.
func TestARefusedUpdateNamesWhoWasRefused(t *testing.T) {
	needHelm(t)
	realServer(t)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	t.Setenv("DIFFERENTLY_UPDATER_IMAGE", "registry.example.com/differently-updater:test")
	f := newFakeCluster(t, "lab")
	p := newPublisher(t, f, testRef)
	p.release("1.4.2", nil)
	file := setup(t, rangedStack("^1.4.0", p.updatesBlock("      auto: true\n      window: {days: [sat], start: \"02:00\", hours: 3}\n")))
	mustCLI(t, "apply", "-f", file)
	p.release("1.5.0", nil)

	refused := `Error: list: failed to list: secrets is forbidden: User "%s" cannot list resource "secrets" in API group "" in the namespace "notes"`
	f.forbidden = fmt.Sprintf(refused, "system:serviceaccount:notes:notes-updater")
	t.Setenv("DIFFERENTLY_UPDATER", "cluster")
	out, _, err := runCLI(t, "", "update", "-f", file, "--due")
	if err == nil || !strings.Contains(out, "The updater of stack notes was refused: Kubernetes user system:serviceaccount:notes:notes-updater may not list secrets in namespace notes.") ||
		!strings.Contains(out, "differently apply --stack notes puts it back") || strings.Contains(out, "--clusterrole=edit") || f.version != "1.4.2" {
		t.Errorf("the updater refused: %v\n%s", err, out)
	}

	t.Setenv("DIFFERENTLY_UPDATER", "")
	f.forbidden = fmt.Sprintf(refused, "bob")
	out, _, _ = runCLI(t, "", "update", "notes", "-f", file, "--check")
	if !strings.Contains(out, "Kubernetes user bob may not list secrets in namespace notes.") || strings.Contains(out, "--clusterrole=edit") {
		t.Errorf("update --check as a viewer:\n%s", out)
	}
	out, _, _ = runCLI(t, "", "update", "notes", "-f", file)
	if !strings.Contains(out, "kubectl create rolebinding differently-bob-edit --clusterrole=edit --user=bob --namespace=notes") {
		t.Errorf("update as a viewer:\n%s", out)
	}
}
