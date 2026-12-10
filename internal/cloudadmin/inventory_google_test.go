package cloudadmin

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	googleTestAccount = "ops@example.com"
	// What gcloud prints when Cloud Asset Inventory is turned off.
	assetAPIOff = `ERROR: (gcloud.asset.search-all-resources) PERMISSION_DENIED: Cloud Asset API has not been used in project 123456789 before or it is disabled. Enable it by visiting https://console.developers.google.com/apis/api/cloudasset.googleapis.com/overview?project=123456789 then retry.
- '@type': type.googleapis.com/google.rpc.ErrorInfo
  domain: googleapis.com
  reason: SERVICE_DISABLED`
	assetDenied = `ERROR: (gcloud.asset.search-all-resources) PERMISSION_DENIED: The caller does not have permission`
)

// googleFake answers gcloud for one Google Cloud project the way the CLI
// does: asset answers the Cloud Asset search and lists answers the direct
// reads by their first two words. Azure and AWS are signed out.
func googleFake(t *testing.T, asset func() (string, error), lists map[string]func() (string, error)) (*Manager, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	m := New()
	m.run = func(_ context.Context, cli string, args ...string) (string, error) {
		if cli != "gcloud" {
			return "", errors.New("signed out")
		}
		command := strings.Join(args, " ")
		mu.Lock()
		calls = append(calls, command)
		mu.Unlock()
		if command == "auth list --format=json --quiet" {
			return `[{"account":"other@example.com","status":""},{"account":"` + googleTestAccount + `","status":"ACTIVE"}]`, nil
		}
		if !slices.Contains(args, "--account="+googleTestAccount) {
			t.Errorf("gcloud %s does not name the scan's account", command)
		}
		switch {
		case strings.HasPrefix(command, "projects list"):
			return `[{"projectId":"openwork-rnd"}]`, nil
		case strings.HasPrefix(command, "asset search-all-resources"):
			return asset()
		}
		words := strings.Fields(command)
		if answer, ok := lists[words[0]+" "+words[1]]; ok && slices.Contains(args, "--project=openwork-rnd") {
			return answer()
		}
		t.Errorf("unexpected gcloud %s", command)
		return "", errors.New("unexpected")
	}
	return m, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

func gcloudFailure(stderr string) func() (string, error) {
	return func() (string, error) { return "", &cliError{name: "gcloud", stderr: stderr} }
}

func answer(s string) func() (string, error) { return func() (string, error) { return s, nil } }

func googleCoverage(t *testing.T, i Inventory) Coverage {
	t.Helper()
	for _, c := range i.Coverage {
		if c.Provider == "GCP" {
			return c
		}
	}
	t.Fatalf("no Google Cloud coverage in %+v", i.Coverage)
	return Coverage{}
}

func TestGoogleInventoryWithCloudAssetTurnedOff(t *testing.T) {
	m, calls := googleFake(t, gcloudFailure(assetAPIOff), map[string]func() (string, error){
		"container clusters": answer(`[
			{"name":"dly-e2e","location":"us-central1-a","status":"RUNNING","resourceLabels":{"managed-by":"differently","differently-installation":"e2e"}},
			{"name":"team-cluster","location":"us-east1","status":"RUNNING","resourceLabels":{"team":"data"}}]`),
		// The Cloud SQL Admin API is off too, so the project has no Cloud SQL instance Differently made.
		"sql instances":    gcloudFailure("ERROR: (gcloud.sql.instances.list) HTTPError 403: Cloud SQL Admin API has not been used in project 123456789 before or it is disabled."),
		"compute networks": answer(`[{"name":"differently-net"},{"name":"default"}]`),
	})
	i := m.Scan(t.Context())
	if i.GoogleAccount != googleTestAccount {
		t.Fatalf("account %q", i.GoogleAccount)
	}
	c := googleCoverage(t, i)
	if c.Scope != "openwork-rnd" || c.Blocker != BlockerAPIDisabled || !c.Partial {
		t.Fatalf("coverage %+v", c)
	}
	if !strings.Contains(c.Problem, "Cloud Asset Inventory is turned off") || !strings.Contains(c.Problem, "GKE clusters, Cloud SQL instances and VPC networks") ||
		strings.Contains(c.Problem, "123456789") || strings.Contains(c.Problem, "either") {
		t.Fatalf("problem %q", c.Problem)
	}
	byName := map[string]Resource{}
	for _, r := range i.Resources {
		byName[r.Name] = r
	}
	if len(i.Resources) != 2 {
		t.Fatalf("resources %+v", i.Resources)
	}
	cluster := byName["dly-e2e"]
	if cluster.ID != "//container.googleapis.com/projects/openwork-rnd/locations/us-central1-a/clusters/dly-e2e" || cluster.Kind != "container.googleapis.com/Cluster" ||
		cluster.Region != "us-central1-a" || cluster.State != "RUNNING" || cluster.Installation != "e2e" || cluster.Evidence != "Ownership metadata" || cluster.Scope != "openwork-rnd" {
		t.Fatalf("cluster %+v", cluster)
	}
	if n := byName["differently-net"]; n.Evidence != nameEvidence || n.Region != "global" || n.ID != "//compute.googleapis.com/projects/openwork-rnd/global/networks/differently-net" {
		t.Fatalf("network %+v", n)
	}
	for _, call := range calls() {
		if strings.HasPrefix(call, "services") || strings.Contains(call, "create") || strings.Contains(call, "delete") {
			t.Fatalf("the scan changed something: gcloud %s", call)
		}
	}
	// A partial scan cannot say a resource is gone.
	d := i.Definition()
	d.Resources = append(d.Resources, ResourceSpec{Provider: "GCP", Scope: "openwork-rnd", ID: "//sqladmin/elsewhere"})
	diff, err := d.Compare(i)
	if err != nil || len(diff) != 1 || diff[0].Status != "Not verified" {
		t.Fatal(diff, err)
	}
}

func TestGoogleInventoryWhenTheAccountCannotSearch(t *testing.T) {
	denied := gcloudFailure("ERROR: (gcloud.container.clusters.list) ResponseError: code=403, message=Required \"container.clusters.list\" permission(s) for \"projects/openwork-rnd\".")
	m, _ := googleFake(t, gcloudFailure(assetDenied), map[string]func() (string, error){
		"container clusters": denied,
		"sql instances":      denied,
		"compute networks":   denied,
	})
	c := googleCoverage(t, m.Scan(t.Context()))
	if c.Blocker != BlockerAccessDenied || c.Partial {
		t.Fatalf("coverage %+v", c)
	}
	if !strings.Contains(c.Problem, "cannot search resources") || !strings.Contains(c.Problem, "Cloud Asset Viewer") ||
		!strings.Contains(c.Problem, "Could not read GKE clusters, Cloud SQL instances and VPC networks directly either.") {
		t.Fatalf("problem %q", c.Problem)
	}
}

func TestGoogleInventoryProblems(t *testing.T) {
	for _, c := range []struct {
		name, blocker, want string
		err                 error
	}{
		{"service disabled", BlockerAPIDisabled, "turned off", &cliError{"gcloud", assetAPIOff}},
		{"access not configured", BlockerAPIDisabled, "turned off", &cliError{"gcloud", "ERROR: (gcloud.asset.search-all-resources) accessNotConfigured: Access Not Configured."}},
		{"permission denied", BlockerAccessDenied, "Cloud Asset Viewer", &cliError{"gcloud", assetDenied}},
		{"anything else", "", "Google Cloud said: INVALID_ARGUMENT: Request contains an invalid argument.",
			&cliError{"gcloud", "\nERROR: (gcloud.asset.search-all-resources) INVALID_ARGUMENT: Request contains an invalid argument.\n- more detail"}},
		{"long reason", "", "Google Cloud said: " + strings.Repeat("x", 200) + "…", &cliError{"gcloud", strings.Repeat("x", 300)}},
		{"no reason", "", "Could not read Cloud Asset Inventory.", errors.New("private diagnostic")},
	} {
		t.Run(c.name, func(t *testing.T) {
			blocker, message := googleInventoryProblem(c.err)
			if blocker != c.blocker || !strings.Contains(message, c.want) || strings.Contains(message, "(gcloud.") || strings.Contains(message, "private") {
				t.Fatalf("%q, %q", blocker, message)
			}
		})
	}
}

func TestGoogleInventoryWithoutAnAccount(t *testing.T) {
	m := New()
	m.run = func(_ context.Context, cli string, args ...string) (string, error) {
		if cli == "gcloud" && args[0] == "auth" {
			return `[{"account":"--flag@example.com","status":"ACTIVE"}]`, nil
		}
		if slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--account") }) {
			t.Errorf("named an account gcloud did not report: %v", args)
		}
		return "", errors.New("signed out")
	}
	if i := m.Scan(t.Context()); i.GoogleAccount != "" {
		t.Fatal(i.GoogleAccount)
	}
}
