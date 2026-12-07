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

// What remove applies: nothing of the stack's, its secrets and its backup
// vault left out of the state and in the project.
func TestRemovedGolden(t *testing.T) {
	golden(t, "removed", Empty(settings("check")))
}
