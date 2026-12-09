package healthjob

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/rights"
)

const image = "ghcr.io/different-ai/differently-updater@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func specs() map[string]Spec {
	return map[string]Spec{
		"aws": {Installation: "acme", Target: Target{Name: "prod", Cloud: "aws", Account: "123456789012", Location: "us-east-1"},
			Bucket: "differently-acme-prod-123456789012-state", Stacks: []string{"check", "notes"}, Updates: []string{"notes"}, Image: image, Setup: `{"format":1}`,
			Cluster: "acme-prod", VPC: "vpc-0123456789abcdef0", Subnets: []string{"subnet-0aaaaaaaaaaaaaaa1", "subnet-0bbbbbbbbbbbbbbb2"}},
		"gcp": {Installation: "example", Target: Target{Name: "prod", Cloud: "gcp", Account: "differently-example", Location: "us-central1"},
			Bucket: "differently-example-prod-differently-example-state", Stacks: []string{"check"}, Updates: []string{"check"}, Image: image, Setup: `{"format":1}`, Region: "us-central1"},
		"azure": {Installation: "acme", Target: Target{Name: "prod", Cloud: "azure", Account: "00000000-0000-0000-0000-000000000001", Location: "westeurope", ResourceGroup: "acme-prod"},
			Bucket: "dfy0123456789abcdef01234", Stacks: []string{"check", "notes"}, Updates: []string{"notes"}, Image: image, Setup: `{"format":1}`,
			Environment: "differently-prod", EnvironmentGroup: "acme-prod"},
	}
}

// writeGolden compares a configuration with testdata/NAME/main.tf, or
// writes it with DIFFERENTLY_UPDATE_GOLDEN=1. `make infra-validate`
// validates each directory with OpenTofu and Terraform.
func writeGolden(t *testing.T, name string, main []byte) {
	t.Helper()
	path := filepath.Join("testdata", name, "main.tf")
	if os.Getenv("DIFFERENTLY_UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, main, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (DIFFERENTLY_UPDATE_GOLDEN=1 go test ./internal/platform/healthjob writes it)", err)
	}
	if !bytes.Equal(main, want) {
		t.Errorf("%s differs; DIFFERENTLY_UPDATE_GOLDEN=1 go test ./internal/platform/healthjob writes it again, then read the diff", path)
	}
}

func TestRenderGoldens(t *testing.T) {
	for name, s := range specs() {
		main, err := Render(s)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		writeGolden(t, name, main)
		removed, err := RenderRemoved(s)
		if err != nil {
			t.Fatal(err)
		}
		writeGolden(t, name+"-removed", removed)
	}
}

// The rights are what the job may do, word for word: to read the platform
// and the update record of a stack whose feed it reads, and to write each
// watched stack's health record. No grant lets it write anything else,
// read a secret, or change what runs.
func TestRightsReadThePlatformAndWriteOnlyTheHealthRecords(t *testing.T) {
	want := map[string][]string{
		"aws": {
			"ecs:DescribeServices on arn:aws:ecs:us-east-1:123456789012:service/acme-prod/*",
			"s3:GetObject on arn:aws:s3:::differently-acme-prod-123456789012-state/stacks/check/ecs-release.json",
			"s3:PutObject on arn:aws:s3:::differently-acme-prod-123456789012-state/stacks/check/health.json",
			"s3:GetObject on arn:aws:s3:::differently-acme-prod-123456789012-state/stacks/notes/ecs-release.json",
			"s3:PutObject on arn:aws:s3:::differently-acme-prod-123456789012-state/stacks/notes/health.json",
			"s3:GetObject on arn:aws:s3:::differently-acme-prod-123456789012-state/stacks/notes/updates.json",
		},
		"gcp": {
			"roles/storage.objectUser on gs://differently-example-prod-differently-example-state when object stacks/check/health.json",
			"roles/storage.objectViewer on gs://differently-example-prod-differently-example-state when object stacks/check/updates.json",
			"roles/run.viewer on projects/differently-example",
			"roles/run.invoker on projects/differently-example/locations/us-central1/jobs/example-prod-health",
		},
		"azure": {
			"Microsoft.App/containerApps/read, Microsoft.App/containerApps/revisions/read, Microsoft.Storage/storageAccounts/read on /subscriptions/00000000-0000-0000-0000-000000000001/resourceGroups/acme-prod",
			"Storage Blob Data Reader on /subscriptions/00000000-0000-0000-0000-000000000001/resourceGroups/acme-prod/providers/Microsoft.Storage/storageAccounts/dfy0123456789abcdef01234/blobServices/default/containers/tfstate when blob stacks/check/container-apps.json",
			"Microsoft.Storage/storageAccounts/blobServices/containers/blobs/write on /subscriptions/00000000-0000-0000-0000-000000000001/resourceGroups/acme-prod/providers/Microsoft.Storage/storageAccounts/dfy0123456789abcdef01234/blobServices/default/containers/tfstate when blob stacks/check/health.json",
			"Storage Blob Data Reader on /subscriptions/00000000-0000-0000-0000-000000000001/resourceGroups/acme-prod/providers/Microsoft.Storage/storageAccounts/dfy0123456789abcdef01234/blobServices/default/containers/tfstate when blob stacks/notes/container-apps.json",
			"Microsoft.Storage/storageAccounts/blobServices/containers/blobs/write on /subscriptions/00000000-0000-0000-0000-000000000001/resourceGroups/acme-prod/providers/Microsoft.Storage/storageAccounts/dfy0123456789abcdef01234/blobServices/default/containers/tfstate when blob stacks/notes/health.json",
			"Storage Blob Data Reader on /subscriptions/00000000-0000-0000-0000-000000000001/resourceGroups/acme-prod/providers/Microsoft.Storage/storageAccounts/dfy0123456789abcdef01234/blobServices/default/containers/tfstate when blob stacks/notes/updates.json",
		},
	}
	for name, s := range specs() {
		set, err := Rights(s)
		if err != nil {
			t.Fatal(err)
		}
		if set.Holder != rights.Health || set.Cloud != s.Target.Cloud {
			t.Fatalf("%s: the set is for the %s on %s", name, set.Holder, set.Cloud)
		}
		var got []string
		for _, g := range set.Grants {
			g.Why = ""
			got = append(got, g.Words())
		}
		w := slices.Clone(want[name])
		slices.Sort(w)
		slices.Sort(got)
		if !slices.Equal(got, w) {
			t.Errorf("%s: the job's rights are\n  %s\nwant\n  %s", name, strings.Join(got, "\n  "), strings.Join(w, "\n  "))
		}
		// The Terraform grants what the set declares, and no role a
		// person did not see in it.
		main, err := Render(s)
		if err != nil {
			t.Fatal(err)
		}
		for _, never := range []string{"Contributor\"", "roles/storage.objectAdmin", "roles/run.admin", "roles/editor", "s3:*", "ecs:*", "secretsmanager", "Key Vault"} {
			if strings.Contains(string(main), never) {
				t.Errorf("%s: the job's configuration holds %q", name, never)
			}
		}
	}
}

// One more stack is one more grant: the set an earlier apply approved no
// longer covers the job's, and rights.Compare says what is missing.
func TestAStackMoreIsRightsThatWiden(t *testing.T) {
	s := specs()["aws"]
	approved, err := Rights(s)
	if err != nil {
		t.Fatal(err)
	}
	s.Stacks = []string{"check", "notes", "wiki"}
	needed, err := Rights(s)
	if err != nil {
		t.Fatal(err)
	}
	d := rights.Compare(needed, approved)
	if !d.Widens() || len(d.Missing) != 2 {
		t.Fatalf("a third stack should be two missing grants: %+v", d)
	}
	for _, g := range d.Missing {
		if !strings.Contains(g.Scope, "/stacks/wiki/") {
			t.Errorf("missing grant %s is not the new stack's", g.Words())
		}
	}
	if rights.Compare(approved, needed).Widens() {
		t.Error("fewer stacks should need nothing more")
	}
}

func TestRenderRefusesWhatItCannotNameExactly(t *testing.T) {
	for what, change := range map[string]func(*Spec){
		"a tag":          func(s *Spec) { s.Image = "ghcr.io/different-ai/differently-updater:0.9.0-aws" },
		"no stack":       func(s *Spec) { s.Stacks = nil },
		"a stack's name": func(s *Spec) { s.Stacks = []string{"Check Me"} },
		"no network":     func(s *Spec) { s.Subnets = nil },
		"no cluster":     func(s *Spec) { s.Cluster = "" },
		"no setup":       func(s *Spec) { s.Setup = "" },
		"no service":     func(s *Spec) { s.Target.Cloud = "hetzner" },
	} {
		s := specs()["aws"]
		change(&s)
		if _, err := Render(s); err == nil {
			t.Errorf("%s: rendered", what)
		}
	}
}

// Reading a stack's feed is one grant more, to read its update record:
// what an earlier apply approved does not cover it, and no grant writes.
func TestReadingAFeedIsAGrantThatWidens(t *testing.T) {
	for name, s := range specs() {
		without := s
		without.Updates = nil
		approved, err := Rights(without)
		if err != nil {
			t.Fatal(err)
		}
		needed, err := Rights(s)
		if err != nil {
			t.Fatal(err)
		}
		d := rights.Compare(needed, approved)
		if !d.Widens() || len(d.Missing) != 1 {
			t.Fatalf("%s: reading one stack's feed should be one missing grant: %+v", name, d)
		}
		g := d.Missing[0]
		if key := UpdatesKey(s.Updates[0]); !strings.HasSuffix(g.Scope, key) && !strings.HasSuffix(g.Condition, key) {
			t.Errorf("%s: the missing grant %s is not the update record's", name, g.Words())
		}
		for _, write := range []string{"Put", "write", "objectUser", "objectAdmin", "Contributor"} {
			if strings.Contains(g.Words(), write) {
				t.Errorf("%s: the grant to read the update record writes: %s", name, g.Words())
			}
		}
	}
	s := specs()["aws"]
	s.Updates = []string{"wiki"}
	if _, err := Rights(s); err == nil || !strings.Contains(err.Error(), "which it does not watch") {
		t.Errorf("the updates of a stack the job does not watch: %v", err)
	}
}
