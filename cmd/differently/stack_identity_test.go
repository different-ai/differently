package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
)

// identityCloud is the tool and the cloud's CLI for a stack whose needs'
// state holds only the stack identity: no state bucket yet, so the plan is
// a preview, and the preview creates the identity.
type identityCloud struct {
	cloud, kind string
	mu          sync.Mutex
	ran         []string
	planned     string
}

func (c *identityCloud) LookPath(name string) (string, error) {
	if name == "terraform" {
		return "", errors.New("not found")
	}
	return "/tool/" + name, nil
}

func (c *identityCloud) Run(_ context.Context, cmd needs.Command) ([]byte, []byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	line := cmd.Name + " " + strings.Join(cmd.Args, " ")
	c.ran = append(c.ran, line)
	has := func(words string) bool { return strings.Contains(line, words) }
	switch {
	case has("tofu version"):
		return []byte(`{"terraform_version":"1.11.2"}`), nil, nil
	case has("s3api head-bucket"):
		return nil, []byte("An error occurred (404) when calling the HeadBucket operation: Not Found"), errors.New("exit status 254")
	case has("storage buckets describe"):
		return notFound("bucket")
	case has("storage account show"):
		return nil, []byte("ResourceNotFound"), errors.New("exit status 3")
	case has("auth print-access-token"):
		return []byte("ya29.fake-token\n"), nil, nil
	case has("tofu init"):
		return nil, nil, nil
	case has("tofu plan"):
		b, err := os.ReadFile(filepath.Join(cmd.Dir, "main.tf"))
		if err != nil {
			return nil, []byte(err.Error()), err
		}
		c.planned = string(b)
		return nil, nil, os.WriteFile(strings.TrimPrefix(argWith(cmd.Args, "-out="), "-out="), []byte("plan"), 0o600)
	case has("tofu show -json"):
		return []byte(fmt.Sprintf(`{"resource_changes":[{"address":"%s.differently_application","mode":"managed","type":"%s","name":"differently_application","change":{"actions":["create"],"after":{"name":"acme-prod-notes-app"}}}]}`, c.kind, c.kind)), nil, nil
	}
	return nil, []byte("the fake cloud does not run " + line), errors.New("exit status 1")
}

// A stack on a container service gets the stack identity even with no
// managed need: diff plans it alone, with no network to read, and says how
// the platform gives it to the tasks and what right deploying them needs.
// A stack with no need on a cluster still runs nothing.
func TestAStackOnAContainerServiceGetsTheStackIdentityAlone(t *testing.T) {
	for _, tc := range []struct {
		platform     platform.Name
		target, kind string
		right        string
	}{
		{platform.ECS, `{cloud: aws, account: "123456789012", location: eu-west-1}`, "aws_iam_role", "iam:PassRole"},
		{platform.CloudRun, `{cloud: gcp, account: acme-prod-1234, location: europe-west1}`, "google_service_account", "iam.serviceAccounts.actAs"},
		{platform.ContainerApps, `{cloud: azure, account: 00000000-0000-0000-0000-000000000000, location: westeurope, resourceGroup: differently}`, "azurerm_user_assigned_identity", "userAssignedIdentities/assign/action"},
	} {
		t.Run(string(tc.platform), func(t *testing.T) {
			file := filepath.Join(t.TempDir(), manifest.FileName)
			if err := os.WriteFile(file, []byte("version: 2\ninstallation: acme\ntargets:\n  prod: "+tc.target+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			m, err := manifest.Load(file)
			if err != nil {
				t.Fatal(err)
			}
			c := &identityCloud{kind: tc.kind}
			old := toolRunner
			t.Cleanup(func() { toolRunner = old })
			toolRunner = c
			dep := &chart.Deployment{Profile: "small", Namespace: "notes", ServiceAccount: "notes"}
			s := chart.Stack{Target: "prod"}

			n, err := readNeeds(t.Context(), m, file, "notes", "1.0.0", dep, s, tc.platform, nil)
			if err != nil {
				t.Fatal(err)
			}
			if n == nil || n.req.Platform != tc.platform || n.req.Application != nil {
				t.Fatalf("needs %+v", n)
			}
			lines, refused := n.details()
			if refused != nil {
				t.Fatal(refused)
			}
			text := strings.Join(lines, "\n")
			for _, want := range []string{"needs.shared: ", "stack identity ", tc.platform.Title(), "before you apply: whoever deploys the stack needs ", tc.right} {
				if !strings.Contains(text, want) {
					t.Errorf("diff lacks %q:\n%s", want, text)
				}
			}
			if !strings.Contains(c.planned, `output "stack_identity"`) || !strings.Contains(c.planned, `resource "`+tc.kind+`" "differently_application"`) {
				t.Errorf("planned:\n%s", c.planned)
			}
			for _, line := range c.ran {
				if strings.Contains(line, "describe-cluster") || strings.Contains(line, "clusters describe") || strings.Contains(line, "aks show") {
					t.Errorf("read a cluster's network for the identity alone: %s", line)
				}
			}

			ran := len(c.ran)
			if n, err := readNeeds(t.Context(), m, file, "notes", "1.0.0", dep, s, platform.Cluster, nil); n != nil || err != nil {
				t.Errorf("a stack with no need on a cluster: %+v, %v", n, err)
			}
			if len(c.ran) != ran {
				t.Errorf("a stack with no need on a cluster ran %v", c.ran[ran:])
			}
		})
	}
}

// A container service always runs a stack on a target.
func TestAStackOnAContainerServiceWithoutATargetIsRefused(t *testing.T) {
	file := filepath.Join(t.TempDir(), manifest.FileName)
	if err := os.WriteFile(file, []byte("version: 2\ninstallation: acme\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	_, err = readNeeds(t.Context(), m, file, "notes", "1.0.0", &chart.Deployment{Profile: "small"}, chart.Stack{}, platform.ECS, nil)
	if err == nil || !strings.Contains(err.Error(), "names no target") {
		t.Errorf("err %v", err)
	}
}
