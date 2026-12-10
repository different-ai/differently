package cloudadmin

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestFreshInventoryAndComparison(t *testing.T) {
	m := New()
	m.run = func(_ context.Context, cli string, args ...string) (string, error) {
		if cli == "aws" {
			return "", errors.New("not signed in")
		}
		if cli == "gcloud" {
			if args[0] == "projects" {
				return `[{"projectId":"demo-cloud"},{"projectId":"locked-project"}]`, nil
			}
			if strings.Contains(strings.Join(args, " "), "locked-project") {
				return "", errors.New("private provider diagnostic")
			}
			return `[{"name":"//compute/projects/1/zones/eu/instances/vm","displayName":"vm","assetType":"compute","state":"RUNNING","labels":{"managed-by":"differently"}}]`, nil
		}
		switch args[0] {
		case "account":
			return `["` + subscription + `"]`, nil
		case "group":
			return `[{"id":"group","name":"team","tags":{"differently-installation":"main"}}]`, nil
		case "rest":
			return `{"value":[{"id":"/subscriptions/s/resourceGroups/team/providers/type/vm","name":"worker","state":"Succeeded"},{"id":"legacy","name":"dly-legacy"},{"id":"foreign","name":"unrelated"}]}`, nil
		}
		t.Fatalf("unexpected %s %v", cli, args)
		return "", nil
	}
	i := m.Scan(t.Context())
	d := i.Definition()
	if len(i.Coverage) != 4 || len(i.Resources) != 4 || len(d.Resources) != 3 {
		t.Fatalf("inventory %+v, definition %+v", i, d)
	}
	if i.Coverage[0].Provider != "AWS" || i.Coverage[0].Problem == "" || strings.Contains(i.Coverage[0].Problem, "not signed in") {
		t.Fatal(i.Coverage)
	}
	if i.Coverage[3].Problem == "" || strings.Contains(i.Coverage[3].Problem, "private") {
		t.Fatal(i.Coverage)
	}
	diff, err := d.Compare(i)
	if err != nil || len(diff) != 0 {
		t.Fatal(diff, err)
	}
	d.Resources = d.Resources[1:]
	d.Resources[len(d.Resources)-1].State = "STOPPED"
	d.Resources = append(d.Resources, ResourceSpec{Provider: "GCP", Scope: "locked-project", ID: "secret"}, ResourceSpec{Provider: "GCP", Scope: "demo-cloud", ID: "gone"})
	diff, err = d.Compare(i)
	if err != nil {
		t.Fatal(err)
	}
	statuses := map[string]bool{}
	for _, row := range diff {
		statuses[row.Status] = true
	}
	for _, s := range []string{"Remote only", "Changed", "Not discovered", "Not verified"} {
		if !statuses[s] {
			t.Fatal(diff)
		}
	}
}

func TestUntaggedVaultExposesOnlyMarkedSecretMetadata(t *testing.T) {
	m := New()
	m.run = func(_ context.Context, _ string, args ...string) (string, error) {
		switch args[0] {
		case "group":
			return "[]", nil
		case "rest":
			return `{"value":[{"id":"vault","name":"team-vault","type":"Microsoft.KeyVault/vaults"}]}`, nil
		case "keyvault":
			if args[1] != "secret" || args[2] != "list" {
				t.Fatal(args)
			}
			return `[{"name":"api-key","tags":{"Managed-By":"differently"},"enabled":true},{"name":"other-app"}]`, nil
		}
		t.Fatal(args)
		return "", nil
	}
	rows, err := m.azureResources(t.Context(), subscription)
	if err != nil || len(rows) != 1 || rows[0].ID != "vault/secrets/api-key" || rows[0].State != "Enabled" {
		t.Fatal(rows, err)
	}
}

func TestAdapterOwnershipConventions(t *testing.T) {
	e, install := ownership(rawResource{Tags: map[string]string{"dly-installation": "inst_old"}})
	if e != "Ownership metadata" || install != "inst_old" {
		t.Fatal(e, install)
	}
	for name, want := range map[string]bool{"dly:inst_a:sbx_1": true, "dly:snapshot": false, "dly::unrelated": false} {
		if named(name) != want {
			t.Errorf("name %q should match: %v", name, want)
		}
	}
}

// A cloud that returns nothing to scan says which role lets the account
// see a project or subscription, not only that nothing came back.
func TestNoScopesNamesTheRoleThatShowsAProject(t *testing.T) {
	got := noScopes("GCP", "dev-runner@acme-prod.iam.gserviceaccount.com")
	for _, want := range []string{"dev-runner@acme-prod.iam.gserviceaccount.com can see no project", "resourcemanager.projects.get", "--member=serviceAccount:dev-runner@acme-prod.iam.gserviceaccount.com --role=roles/browser", "roles/cloudasset.viewer"} {
		if !strings.Contains(got, want) {
			t.Errorf("GCP lacks %q: %s", want, got)
		}
	}
	if got := noScopes("GCP", ""); !strings.Contains(got, "This account can see no project") || !strings.Contains(got, "--member=user:ACCOUNT") {
		t.Errorf("GCP with no account: %s", got)
	}
	if got := noScopes("Azure", ""); !strings.Contains(got, "Reader role") {
		t.Errorf("Azure: %s", got)
	}
}
