package main

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/different-ai/differently/internal/cloudadmin"
	"github.com/different-ai/differently/pkg/client"
	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

// Export only global placement settings. Backend config is open-ended, so an
// allowlist here keeps credentials, provider config and runtime readings out.
func placementSetup(s serverState) map[string]any {
	pools := []map[string]any{}
	for _, name := range sortedKeys(s.pools) {
		p := s.pools[name]
		row := map[string]any{"name": p.Name, "adapter": p.Adapter, "trust": p.Trust, "region": p.Region, "enabled": p.Enabled, "maxConcurrency": p.MaxConcurrency, "labels": p.Labels, "costModel": p.CostModel, "preemption": p.Preemption, "budget": p.Budget}
		attestations := map[string]any{}
		for key, a := range p.Attestations {
			attestations[key] = map[string]any{"evidence": a.Evidence, "validUntil": a.ValidUntil}
		}
		row["attestations"] = attestations
		pools = append(pools, row)
	}
	templates := []fileTemplate{}
	for _, name := range sortedKeys(s.templates) {
		t := s.templates[name]
		templates = append(templates, fileTemplate{Name: name, Description: &t.Description, Pools: &t.Pools, Images: t.Images})
	}
	out := map[string]any{"pools": pools, "templates": templates}
	if s.hasPolicy {
		// Keep all policy settings, omitting the server-owned audit fields.
		fields := map[string]json.RawMessage{}
		b, _ := json.Marshal(s.policy)
		_ = json.Unmarshal(b, &fields)
		for _, key := range []string{"scope", "updatedAt", "updatedBy"} {
			delete(fields, key)
		}
		out["policy"] = fields
	}
	return out
}

func exportPlacement(ctx context.Context, c *client.Client) ([]byte, error) {
	s, err := readServer(ctx, c, false)
	if err != nil {
		return nil, err
	}
	return yaml.Marshal(placementSetup(s))
}

func setupCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "setup",
		Short: "Configure installation placement, providers and workspace storage",
		Long: `Use the setup commands from a terminal or agent.

  differently discover                   Inspect available local tools
  differently setup install              Open the install wizard
  differently setup helm-values FILE     Generate a Helm values overlay
  differently setup connect --help       Connect Daytona or Freestyle
  differently setup workspace-storage    Find storage setup commands
  differently setup export               Export live placement settings
  differently setup ci github            Deploy stacks from GitHub Actions

Use "differently diff -f FILE" to review placement changes before applying.
"differently console" shows the installation in a window, when you want one.`,
	}
	root.AddCommand(setupCICmd(), installWizardCmd(), helmValuesCmd(), providerConnectCmd(), workspaceStorageCmd(cloudadmin.NewWorkspaceStorage()), &cobra.Command{Use: "export", Short: "Print pools, templates and global placement policy as setup YAML", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		b, err := exportPlacement(cmd.Context(), cli())
		if err != nil {
			return err
		}
		_, err = cmd.OutOrStdout().Write(b)
		return err
	}})
	return root
}

func (a *localConsole) downloadPlacement(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	b, err := exportPlacement(ctx, a.client())
	if err != nil {
		http.Error(w, "Could not export placement settings. Check the server connection and operator key.", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/yaml")
	w.Header().Set("Content-Disposition", `attachment; filename="differently.yaml"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}
