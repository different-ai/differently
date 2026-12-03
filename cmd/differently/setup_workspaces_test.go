package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/cloudadmin"
	"sigs.k8s.io/yaml"
)

func TestSetupWorkspaceStorageS3HelmValues(t *testing.T) {
	var stderr, stdout bytes.Buffer
	cmd := workspaceStorageCmd(cloudadmin.NewWorkspaceStorage())
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"s3", "--endpoint", "https://objects.example.test", "--bucket", "workspace-bucket",
		"--prefix", "portable", "--existing-secret", "workspace-s3", "--secret-key", "keys.json",
		"--relay-pools", "pool-a,pool-b", "--helm-values",
	})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var values struct {
		Config struct {
			Workspaces struct {
				Region, Prefix, CredentialRef string
				RelayPools                    []string
			}
		}
		Server struct {
			ExtraEnv []struct {
				Name      string
				ValueFrom struct {
					SecretKeyRef struct{ Name, Key string }
				}
			}
		}
	}
	if err := yaml.Unmarshal(stdout.Bytes(), &values); err != nil {
		t.Fatal(err)
	}
	w := values.Config.Workspaces
	if w.Region != "us-east-1" || w.Prefix != "portable" || w.CredentialRef != "env:DIFFERENTLY_WORKSPACE_S3" || strings.Join(w.RelayPools, ",") != "pool-a,pool-b" {
		t.Fatalf("wrong workspace Helm values: %+v", w)
	}
	var env = values.Server.ExtraEnv
	if len(env) != 1 || env[0].Name != "DIFFERENTLY_WORKSPACE_S3" || env[0].ValueFrom.SecretKeyRef.Name != "workspace-s3" ||
		env[0].ValueFrom.SecretKeyRef.Key != "keys.json" {
		t.Fatalf("wrong Kubernetes Secret reference: %+v", env)
	}
	for _, label := range []string{"https://objects.example.test/workspace-bucket", "us-east-1", "Retention", "Cloud changes\n  None"} {
		if !strings.Contains(stderr.String(), label) {
			t.Errorf("plan is missing %q", label)
		}
	}
}

func TestWorkspaceRetentionFlagMatchesProvider(t *testing.T) {
	cmd := workspaceStorageCmd(cloudadmin.NewWorkspaceStorage())
	for _, provider := range []string{"azure", "gcs", "aws", "s3"} {
		t.Run(provider, func(t *testing.T) {
			sub, _, err := cmd.Find([]string{provider})
			if err != nil {
				t.Fatal(err)
			}
			err = sub.ParseFlags([]string{"--soft-delete-days", "30"})
			if provider == "azure" || provider == "gcs" {
				if err != nil {
					t.Fatalf("custom retention should be supported: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "unknown flag") {
				t.Fatalf("unsupported retention option should be rejected: %v", err)
			}
		})
	}
}
