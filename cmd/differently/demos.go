package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
	"github.com/spf13/cobra"
)

const demoLabel = "differently.gallery"

// defaultDemos are the cards shown until an installation configures them.
// The descriptions match examples/gallery/gallery.json.
var defaultDemos = []api.Demo{
	{ID: "sample-web", Title: "Open a sample web app", Description: "A small web page that shows which pool, region and sandbox served it."},
	{ID: "android", Title: "Launch Android", Description: "An Android emulator with an original sample app, in your browser."},
	{ID: "omarchy", Title: "Try Omarchy", Description: "An Arch Linux desktop with Hyprland, streamed to your browser."},
	{ID: "doom", Title: "Play DOOM", Description: "Freedoom on the Chocolate Doom engine, played in your browser."},
	{ID: "blender", Title: "Render in Blender", Description: "Render a scene on CPU and download the image."},
	{ID: "openwork", Title: "Connect to OpenWork", Description: "Use sandboxes from this installation as OpenWork computers."},
}

type demoStatus struct {
	Demo   api.Demo `json:"demo"`
	State  string   `json:"state"`
	Reason string   `json:"reason,omitempty"`
	Pools  []string `json:"pools,omitempty"`
}

type demoResult struct {
	ID        string       `json:"id"`
	Title     string       `json:"title"`
	Sandbox   *api.Sandbox `json:"sandbox,omitempty"`
	Isolation string       `json:"isolation,omitempty"`
	Runtime   string       `json:"runtimeClass,omitempty"`
	Phase     string       `json:"phase,omitempty"`
	Action    demoAction   `json:"action"`
	Local     bool         `json:"local"`
	Publish   bool         `json:"publish"`
}

func configuredDemos(ctx context.Context, c *client.Client) (api.DemoCatalog, error) {
	var catalog api.DemoCatalog
	if err := c.Do(ctx, http.MethodGet, "/v1/admin/demos", nil, &catalog); err != nil {
		return catalog, err
	}
	for _, entry := range defaultDemos {
		if !slices.ContainsFunc(catalog.Demos, func(d api.Demo) bool { return d.ID == entry.ID }) {
			catalog.Demos = append(catalog.Demos, entry)
		}
	}
	return catalog, nil
}

func demoProjects(ctx context.Context, c *client.Client, selected string) ([]api.Project, string, error) {
	var projects api.List[api.Project]
	if err := c.Do(ctx, http.MethodGet, "/v1/projects", nil, &projects); err != nil {
		return nil, "", err
	}
	if selected == "" && len(projects.Items) == 1 {
		selected = projects.Items[0].ID
	}
	sort.SliceStable(projects.Items, func(i, j int) bool { return projects.Items[i].Name < projects.Items[j].Name })
	return projects.Items, selected, nil
}

type demoAction struct {
	Kind         string `json:"kind"`
	Label        string `json:"label,omitempty"`
	Path         string `json:"path,omitempty"`
	URL          string `json:"url,omitempty"`
	Instructions string `json:"instructions,omitempty"`
}

func demoReadyAction(d api.Demo) demoAction {
	switch {
	case d.Handoff != nil:
		instructions := d.Handoff.Instructions
		if len(d.Handoff.Required) > 0 {
			instructions = strings.TrimSpace(instructions + " Required settings: " + strings.Join(d.Handoff.Required, ", ") + ".")
		}
		return demoAction{Kind: "connect", Label: d.ActionLabel, URL: d.Handoff.URL, Instructions: instructions}
	case d.Output != nil:
		return demoAction{Kind: "artifact", Label: d.ActionLabel, Path: d.Output.Path}
	default:
		return demoAction{Kind: "browser", Label: d.ActionLabel}
	}
}

func demoRequest(d api.Demo, project string, pools []string) api.CreateSandboxRequest {
	req := api.CreateSandboxRequest{
		ProjectID: project, Template: d.Template, Profile: d.Profile, Resources: d.Resources,
		TTLSeconds: d.TTLSeconds, Capabilities: slices.Clone(d.Capabilities),
		Labels:    map[string]string{demoLabel: d.ID},
		Placement: &api.Placement{AllowedPools: pools},
	}
	if d.Port != nil {
		req.PreferredCapabilities = []string{adapter.FeatureLocalPorts}
	}
	if d.Output != nil && !slices.Contains(req.Capabilities, adapter.FeatureFiles) {
		req.Capabilities = append(req.Capabilities, adapter.FeatureFiles)
	}
	if len(d.Command) > 0 && !slices.Contains(req.Capabilities, adapter.FeatureExec) {
		req.Capabilities = append(req.Capabilities, adapter.FeatureExec)
	}
	return req
}

func verifiedDemoPools(d api.Demo, templates []api.Template, verification map[string]api.DemoVerification) []string {
	i := slices.IndexFunc(templates, func(t api.Template) bool { return t.Name == d.Template })
	if i < 0 {
		return nil
	}
	var pools []string
	for pool, image := range templates[i].Images {
		evidence, ok := verification[pool]
		if !ok || image != evidence.Image {
			continue
		}
		if !slices.ContainsFunc(d.Requirements, func(requirement string) bool {
			return !slices.Contains(evidence.Requirements, requirement)
		}) {
			pools = append(pools, pool)
		}
	}
	slices.Sort(pools)
	return pools
}

func inspectDemo(ctx context.Context, c *client.Client, catalog api.DemoCatalog, d api.Demo, templates []api.Template, project string) demoStatus {
	out := demoStatus{Demo: d, State: "coming-soon"}
	if !d.Enabled {
		return out
	}
	if d.Kind == "integration" {
		out.State = "ready"
		return out
	}
	out.State = "unavailable"
	if !slices.ContainsFunc(templates, func(t api.Template) bool { return t.Name == d.Template }) {
		out.Reason = "The template " + d.Template + " is unavailable for this installation."
		return out
	}
	if project == "" {
		out.Reason = "Choose a project in the launcher or create one in management to check placement."
		return out
	}
	pools := verifiedDemoPools(d, templates, catalog.Verification[d.ID])
	if len(pools) == 0 {
		out.Reason = d.UnavailableReason
		if out.Reason == "" {
			out.Reason = "No pool has matching verification for the current template image or snapshot."
		}
		return out
	}
	var preview api.SandboxPreview
	err := c.Do(ctx, http.MethodPost, "/v1/sandboxes/preview", demoRequest(d, project, pools), &preview)
	if err != nil {
		out.Reason = err.Error()
		return out
	}
	if preview.Accepted == 0 {
		if preview.Refusal != nil {
			out.Reason = preview.Refusal.Message
		}
		if preview.Decision != nil {
			for _, candidate := range preview.Decision.Candidates {
				if !candidate.Eligible && len(candidate.Reasons) > 0 {
					out.Reason = strings.TrimSpace(out.Reason + " " + candidate.Pool + ": " + candidate.Reasons[0])
				}
				if len(out.Reason) > 350 {
					break
				}
			}
		}
		if out.Reason == "" {
			out.Reason = "Placement cannot accept this demo."
		}
		return out
	}
	if preview.Decision != nil {
		for _, candidate := range preview.Decision.Candidates {
			if candidate.Rank > 0 {
				out.Pools = append(out.Pools, candidate.Pool)
			}
		}
	}
	if preview.StartNow == 0 {
		out.Reason = preview.Waits
		if out.Reason == "" {
			out.Reason = "No eligible pool has capacity for the demo right now."
		}
		return out
	}
	if len(out.Pools) == 0 {
		out.Reason = "Placement did not select a verified pool with immediate capacity."
		return out
	}
	out.State = "ready"
	return out
}

func listDemos(ctx context.Context, c *client.Client, project string) ([]demoStatus, error) {
	catalog, err := configuredDemos(ctx, c)
	if err != nil {
		return nil, err
	}
	templates, err := c.ListTemplates(ctx)
	if err != nil {
		return nil, err
	}
	out := []demoStatus{}
	for _, d := range catalog.Demos {
		if !d.Hidden {
			out = append(out, inspectDemo(ctx, c, catalog, d, templates, project))
		}
	}
	return out, nil
}

func startDemo(ctx context.Context, c *client.Client, project, id, pool, key string) (demoResult, error) {
	catalog, err := configuredDemos(ctx, c)
	if err != nil {
		return demoResult{}, err
	}
	at := slices.IndexFunc(catalog.Demos, func(d api.Demo) bool { return d.ID == id && !d.Hidden })
	if at < 0 {
		return demoResult{}, fmt.Errorf("demo %q is unavailable", id)
	}
	d := catalog.Demos[at]
	var templates []api.Template
	if d.Kind != "integration" {
		if project == "" {
			_, project, err = demoProjects(ctx, c, "")
			if err != nil {
				return demoResult{}, err
			}
		}
		templates, err = c.ListTemplates(ctx)
		if err != nil {
			return demoResult{}, err
		}
	}
	status := inspectDemo(ctx, c, catalog, d, templates, project)
	if status.State != "ready" {
		return demoResult{}, fmt.Errorf("%s is %s. %s", d.Title, status.State, status.Reason)
	}
	if pool != "" && !slices.Contains(status.Pools, pool) {
		return demoResult{}, fmt.Errorf("pool %s is unavailable for %s under current placement policy", pool, d.Title)
	}
	result := demoResult{ID: d.ID, Title: d.Title, Action: demoReadyAction(d)}
	if d.Kind == "integration" {
		return result, nil
	}
	var sb api.Sandbox
	pools := status.Pools
	if pool != "" {
		pools = []string{pool}
	}
	req := demoRequest(d, project, pools)
	if key != "" {
		err = c.Do(ctx, http.MethodPost, "/v1/sandboxes", req, &sb, http.Header{"Idempotency-Key": {key}})
	} else {
		sb, err = c.CreateSandbox(ctx, req, false)
	}
	result.Sandbox = &sb
	return result, err
}

func demoSandbox(ctx context.Context, c *client.Client, id string) (api.Sandbox, error) {
	sb, err := c.GetSandbox(ctx, id)
	if err == nil && sb.Labels[demoLabel] == "" {
		return api.Sandbox{}, fmt.Errorf("this sandbox is not a launcher demo")
	}
	return sb, err
}

func configuredDemoRun(ctx context.Context, c *client.Client, id string) (api.Sandbox, api.Demo, bool, error) {
	sb, err := demoSandbox(ctx, c, id)
	if err != nil {
		return sb, api.Demo{}, false, err
	}
	catalog, err := configuredDemos(ctx, c)
	if err != nil {
		return sb, api.Demo{}, false, err
	}
	at := slices.IndexFunc(catalog.Demos, func(d api.Demo) bool { return d.ID == sb.Labels[demoLabel] && d.Enabled && !d.Hidden })
	if at < 0 {
		return sb, api.Demo{}, false, fmt.Errorf("this demo no longer has a configured result. You can stop the sandbox")
	}
	return sb, catalog.Demos[at], catalog.BrowserGateway, nil
}

func demoOutput(ctx context.Context, c *client.Client, id string) (demoResult, error) {
	sb, d, gatewayConfigured, err := configuredDemoRun(ctx, c, id)
	if err != nil {
		return demoResult{}, err
	}
	out := demoResult{ID: d.ID, Title: d.Title, Action: demoReadyAction(d), Sandbox: &sb}
	if sb.Decision != nil && sb.Decision.Selected != nil {
		selected := sb.Decision.Selected
		out.Runtime = selected.RuntimeClass
		var isolation []string
		for _, reported := range []struct{ capability, label string }{
			{adapter.FeatureContainer, "container"}, {adapter.FeatureGVisor, "gVisor"}, {adapter.FeatureMicroVM, "microVM"}, {adapter.FeatureNoIsolation, "unisolated"},
		} {
			if slices.Contains(selected.EffectiveCapabilities, reported.capability) {
				isolation = append(isolation, reported.label)
			}
		}
		out.Isolation = "unreported"
		if len(isolation) == 1 {
			out.Isolation = isolation[0]
		}
	}
	if d.Port != nil && sb.Decision != nil && sb.Decision.Selected != nil {
		features := sb.Decision.Selected.EffectiveCapabilities
		out.Local = slices.Contains(features, adapter.FeatureLocalPorts)
		out.Publish = gatewayConfigured && slices.Contains(features, adapter.FeaturePorts)
	}
	if sb.Status != api.StatusRunning {
		return out, nil
	}
	ready, err := prepareDemo(ctx, c, sb, d)
	if err != nil {
		return out, err
	}
	if !ready {
		out.Phase = "preparing"
		return out, nil
	}
	out.Phase = "ready"
	return out, nil
}

func publishDemo(ctx context.Context, c *client.Client, id string) (api.PortURL, error) {
	sb, d, gatewayConfigured, err := configuredDemoRun(ctx, c, id)
	if err != nil {
		return api.PortURL{}, err
	}
	if sb.Status != api.StatusRunning || d.Port == nil {
		return api.PortURL{}, fmt.Errorf("this demo has no running browser workload")
	}
	if !gatewayConfigured {
		return api.PortURL{}, fmt.Errorf("this installation has no sandbox browser gateway")
	}
	address, err := c.ExposePortWithOptions(ctx, id, api.PortRequest{Port: d.Port.Number, Mode: "gateway", TTLSeconds: min(d.TTLSeconds, 900)})
	if err != nil {
		return address, err
	}
	link, err := url.Parse(address.URL)
	if err != nil || link.Scheme != "https" || link.Hostname() == "" || link.User != nil || address.Mode != "gateway" || address.ExpiresAt == nil {
		return api.PortURL{}, fmt.Errorf("the protected gateway did not return an expiring HTTPS grant")
	}
	if d.Port.Path != "" {
		link.Path, link.RawPath = d.Port.Path, ""
	}
	address.URL = link.String()
	return address, nil
}

func revokeDemo(ctx context.Context, c *client.Client, id string) error {
	_, d, _, err := configuredDemoRun(ctx, c, id)
	if err != nil {
		return err
	}
	if d.Port == nil {
		return fmt.Errorf("this demo has no browser port")
	}
	return c.RevokePort(ctx, id, d.Port.Number)
}

func stopDemo(ctx context.Context, c *client.Client, id string) error {
	if _, err := demoSandbox(ctx, c, id); err != nil {
		return err
	}
	if err := c.DeleteSandbox(ctx, id); err != nil {
		return err
	}
	_, err := c.WaitSandbox(ctx, id, api.StatusTerminated, 75*time.Second)
	return err
}

func demoArtifact(ctx context.Context, c *client.Client, id string) ([]byte, string, error) {
	sb, demo, _, err := configuredDemoRun(ctx, c, id)
	if err != nil {
		return nil, "", err
	}
	if demo.Output == nil || sb.Status != api.StatusRunning {
		return nil, "", fmt.Errorf("the demo artifact is unavailable")
	}
	body, err := c.ReadFile(ctx, id, demo.Output.Path)
	return body, demo.Output.Path, err
}

func demosCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "demos", Short: "Try configured sandbox demos",
		Long: "List and run configured sandbox demos. Use differently console --demos to open the browser launcher."}
	cmd.AddCommand(&cobra.Command{Use: "list", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		s := load()
		c := client.New(s.URL, s.APIKey)
		_, project, err := demoProjects(cmd.Context(), c, s.Project)
		if err != nil {
			return err
		}
		out, err := listDemos(cmd.Context(), c, project)
		if err != nil {
			return err
		}
		return writeJSON(cmd.OutOrStdout(), out)
	}})
	var pool string
	var noWait bool
	launch := &cobra.Command{Use: "launch ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		s := load()
		c := client.New(s.URL, s.APIKey)
		out, err := startDemo(cmd.Context(), c, s.Project, args[0], pool, "")
		if err != nil {
			return err
		}
		if out.Sandbox == nil || noWait {
			return writeJSON(cmd.OutOrStdout(), out)
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "Waiting for sandbox %s. Stop it with differently demos stop %s.\n", out.Sandbox.ID, out.Sandbox.ID)
		if _, err := c.WaitSandbox(cmd.Context(), out.Sandbox.ID, api.StatusRunning, 2*time.Minute); err != nil {
			return err
		}
		out, err = demoOutput(cmd.Context(), c, out.Sandbox.ID)
		if err != nil {
			return err
		}
		return writeJSON(cmd.OutOrStdout(), out)
	}}
	launch.Flags().StringVar(&pool, "pool", "", "Use an eligible execution pool")
	launch.Flags().BoolVar(&noWait, "no-wait", false, "Return the sandbox as soon as the service accepts the launch")
	cmd.AddCommand(launch, demoOpenCmd(), &cobra.Command{Use: "publish SANDBOX_ID", Args: cobra.ExactArgs(1), Short: "Create an expiring link anyone holding it can open", RunE: func(cmd *cobra.Command, args []string) error {
		out, err := publishDemo(cmd.Context(), cli(), args[0])
		if err != nil {
			return err
		}
		return writeJSON(cmd.OutOrStdout(), out)
	}}, &cobra.Command{Use: "revoke SANDBOX_ID", Args: cobra.ExactArgs(1), Short: "Revoke the published demo link", RunE: func(cmd *cobra.Command, args []string) error {
		return revokeDemo(cmd.Context(), cli(), args[0])
	}}, &cobra.Command{Use: "status SANDBOX_ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		out, err := demoOutput(cmd.Context(), cli(), args[0])
		if err != nil {
			return err
		}
		return writeJSON(cmd.OutOrStdout(), out)
	}}, &cobra.Command{Use: "stop SANDBOX_ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		return stopDemo(cmd.Context(), cli(), args[0])
	}}, &cobra.Command{Use: "artifact SANDBOX_ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		out, _, err := demoArtifact(cmd.Context(), cli(), args[0])
		if err != nil {
			return err
		}
		_, err = cmd.OutOrStdout().Write(out)
		return err
	}})
	return cmd
}

func demoOpenCmd() *cobra.Command {
	var noOpen bool
	command := &cobra.Command{Use: "open SANDBOX_ID", Args: cobra.ExactArgs(1), Short: "Open the demo locally",
		RunE: func(cmd *cobra.Command, args []string) error {
			c := cli()
			sb, demo, _, err := configuredDemoRun(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			if demo.Port == nil || sb.Status != api.StatusRunning {
				return fmt.Errorf("this demo has no running browser workload")
			}
			return serveSandboxPort(cmd, c, sb, demo.Port.Number, demo.Port.Path, noOpen)
		},
	}
	command.Flags().BoolVar(&noOpen, "no-open", false, "Print the local URL without opening a browser")
	return command
}
