package cloudrun

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/registry"
)

// go test ./internal/platform/cloudrun -update writes the goldens again.
// make infra-validate checks each with OpenTofu or Terraform.
var update = flag.Bool("update", false, "write the recipe goldens again")

func needsHelm(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("DIFFERENTLY_TEST_HELM_REQUIRED") != "" {
			t.Fatal("helm is required and not installed")
		}
		t.Skip("helm is not installed")
	}
}

// settings are a made-up target's: nothing in them is a real project.
func settings(stack string) Settings {
	return Settings{
		Installation: "example", Target: "gcp-prod", Stack: stack,
		Project: "differently-example", ProjectNumber: "123456789012", Region: "us-central1", Zone: "us-central1-b",
		Network: "projects/differently-example/global/networks/differently", Subnet: "projects/differently-example/regions/us-central1/subnetworks/differently",
		Identity: "dfy-app-0123456789ab@differently-example.iam.gserviceaccount.com",
		Chart:    stack, Version: "1.0.0", BackupDays: DefaultBackupDays,
	}
}

// pinned is s with a made-up digest for every image p runs, as
// cmd/differently gives Translate the digests the registry resolved.
func pinned(t *testing.T, p *chart.Portable, s Settings) Settings {
	t.Helper()
	s.Images = map[string]string{}
	for _, o := range p.Objects {
		if o.Workload == nil {
			continue
		}
		for _, c := range append(slices.Clone(o.Workload.Containers), o.Workload.Init...) {
			ref, err := registry.Parse(c.Image)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte(c.Image))
			s.Images[c.Image] = ref.Pinned("sha256:" + hex.EncodeToString(sum[:]))
		}
	}
	return s
}

// portable renders a chart the way the check renders it, every part on.
func portable(t *testing.T, dir string) *chart.Portable {
	t.Helper()
	r, err := chart.Check(context.Background(), chart.Options{Dir: dir, Render: chart.Helm})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Met {
		t.Fatalf("%s does not meet the contract: %+v", dir, r.Items)
	}
	label := r.Renders[0]
	for _, l := range r.Renders {
		if strings.Contains(l, " and parts ") {
			label = l
			break
		}
	}
	return r.Portable[label]
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name, "main.tf")
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (go test ./internal/platform/cloudrun -update writes it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("the recipe for %s differs from %s; go test ./internal/platform/cloudrun -update writes it again, then read the diff", name, path)
	}
}

// The goldens are each chart's recipe, with a registry sign-in for the
// synthetic chart's registry and every secret at a version.
func TestRecipeGoldens(t *testing.T) {
	needsHelm(t)
	for name, dir := range map[string]string{
		"hello":     "../../../test/stacks/hello",
		"notes":     "../../../examples/stacks/notes",
		"platforms": "../../../test/stacks/platforms",
	} {
		t.Run(name, func(t *testing.T) {
			s := settings("check")
			if name == "platforms" {
				s.Registry = &Registry{Host: "registry.example.com", Username: "deploy"}
				s.SecretVersions = map[string]string{RegistrySecret("check"): "2"}
			}
			form := portable(t, dir)
			r, err := Translate(form, pinned(t, form, s))
			if err != nil {
				t.Fatal(err)
			}
			golden(t, name, r.Main)
		})
	}
}

// What remove applies: nothing of the stack's, with its secrets, its
// volumes and their backups left out of the state and in the project.
func TestRemovedGolden(t *testing.T) {
	golden(t, "removed", Empty(settings("check"), []string{"google_filestore_instance.check_files", "google_backup_dr_backup_plan_association.check_files"}))
}

var resourceRE = regexp.MustCompile(`(?m)^resource "(\w+)" "(\w+)"`)

// A removal keeps the data: every resource the recipe writes is either one
// that holds data or backs it up, which the removed configuration leaves
// (a removed block that does not destroy), or one a new apply makes again.
// A new type of resource in the recipe has to be put on one side here.
func TestARemovalLeavesWhatHoldsData(t *testing.T) {
	madeAgain := map[string]bool{
		"google_secret_manager_secret_iam_member": true, "google_artifact_registry_repository": true, "google_storage_bucket_iam_member": true,
		"google_cloud_run_v2_service": true, "google_cloud_run_v2_service_iam_member": true, "google_cloud_run_v2_job": true, "google_cloud_run_v2_job_iam_member": true,
		"google_cloud_scheduler_job": true, "google_compute_global_address": true, "google_compute_managed_ssl_certificate": true,
		"google_compute_region_network_endpoint_group": true, "google_compute_backend_service": true, "google_compute_url_map": true,
		"google_compute_target_https_proxy": true, "google_compute_target_http_proxy": true, "google_compute_global_forwarding_rule": true,
	}
	data := map[string]bool{}
	for _, name := range []string{"hello", "notes", "platforms"} {
		main, err := os.ReadFile(filepath.Join("testdata", name, "main.tf"))
		if err != nil {
			t.Fatal(err)
		}
		var kept []string
		for _, m := range resourceRE.FindAllStringSubmatch(string(main), -1) {
			switch {
			case HoldsData(m[1]):
				kept = append(kept, m[1]+"."+m[2])
				data[m[1]] = true
			case !madeAgain[m[1]]:
				t.Errorf("%s: %s.%s is neither data a removal leaves nor on the list of what a new apply makes again", name, m[1], m[2])
			}
		}
		removed := string(Empty(settings("check"), kept))
		for _, address := range kept {
			if !regexp.MustCompile(`removed \{\n\s+from = ` + regexp.QuoteMeta(address) + `\n\n\s+lifecycle \{\n\s+destroy = false`).MatchString(removed) {
				t.Errorf("%s: a removal does not leave %s:\n%s", name, address, removed)
			}
		}
		if strings.Contains(removed, "\nresource ") {
			t.Errorf("%s: the removed configuration still makes something:\n%s", name, removed)
		}
	}
	// The fixtures have each kind of data but a bucket, which the recipe
	// writes for a claim several pods share.
	for _, kind := range []string{"google_secret_manager_secret", "google_filestore_instance", "google_backup_dr_backup_vault", "google_backup_dr_backup_plan", "google_backup_dr_backup_plan_association"} {
		if !data[kind] {
			t.Errorf("no fixture has a %s, so this test did not see it left", kind)
		}
	}
	if !HoldsData("google_storage_bucket") {
		t.Error("a bucket is a volume, and a removal would destroy it")
	}
}
