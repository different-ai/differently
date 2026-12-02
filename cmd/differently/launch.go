// The terminal and the CLI's local console render the same fields and review
// the same pinned create request against the connected installation.
package main

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

type launchOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

type launchField struct {
	Name    string         `json:"name"`
	Label   string         `json:"label"`
	Choices []launchOption `json:"choices,omitempty"`
	Default string         `json:"default,omitempty"`
	Help    string         `json:"help,omitempty"`
	// Max is set on optional positive integer fields.
	Max         int  `json:"max,omitempty"`
	DesktopOnly bool `json:"desktopOnly,omitempty"`
}

type launchCatalog struct {
	Session     string                   `json:"session,omitempty"`
	Destination []launchField            `json:"destination"`
	Configure   map[string][]launchField `json:"configure"`
}

func launchInventory(ctx context.Context, c *client.Client, project string) (launchCatalog, error) {
	var cat launchCatalog
	var me auth.Principal
	if err := c.Do(ctx, "GET", "/v1/me", nil, &me); err != nil {
		return cat, err
	}
	for _, scope := range []string{auth.ScopeSandboxesWrite, auth.ScopeSandboxesRead} {
		if err := me.Require(scope); err != nil {
			return cat, err
		}
	}
	var projects api.List[api.Project]
	var pools api.List[poolView]
	var profiles api.List[api.Profile]
	var templates api.List[api.Template]
	for _, read := range []struct {
		path string
		out  any
	}{
		{"projects", &projects}, {"capabilities", &pools}, {"profiles", &profiles}, {"templates", &templates},
	} {
		if err := c.Do(ctx, "GET", "/v1/"+read.path, nil, read.out); err != nil {
			return cat, err
		}
	}
	pr := launchField{Name: "project", Label: "Project", Default: project}
	if me.ProjectID != "" {
		pr.Default = me.ProjectID
	}
	for _, p := range projects.Items {
		pr.Choices = append(pr.Choices, launchOption{p.ID, p.Name + " · " + p.ID})
	}
	if len(pr.Choices) == 0 {
		return cat, fmt.Errorf("this key has no visible projects. Create or select a project with differently project")
	}
	if pr.Default != "" && !slices.ContainsFunc(pr.Choices, func(o launchOption) bool { return o.Value == pr.Default }) {
		return cat, fmt.Errorf("the configured project %s is unavailable to this key. Select a visible project with --project", pr.Default)
	}
	profile := launchField{Name: "profile", Label: "Resource profile", Choices: []launchOption{{"", "Server default"}}}
	for _, p := range profiles.Items {
		profile.Choices = append(profile.Choices, launchOption{p.Name, fmt.Sprintf("%s · %d vCPU, %d MiB RAM", p.Name, p.Resources.CPU, p.Resources.MemoryMiB)})
	}
	where := launchField{Name: "pool", Label: "Execution pool"}
	cat.Configure = map[string][]launchField{}
	for _, p := range pools.Items {
		if !p.Enabled {
			continue
		}
		desc := []string{p.Pool, p.Adapter, p.Trust}
		if p.Region != "" {
			desc = append(desc, p.Region)
		}
		desc = append(desc, p.Health)
		where.Choices = append(where.Choices, launchOption{p.Pool, strings.Join(desc, " · ")})
		template := launchField{Name: "template", Label: "Sandbox template", Choices: []launchOption{{"", "Profile or pool default"}}}
		for _, t := range templates.Items {
			if ok, _ := t.Offers(p.Pool); ok {
				template.Choices = append(template.Choices, launchOption{t.Name, t.Name})
			}
		}
		fields := []launchField{profile, template, {Name: "ttl", Label: "Lifetime (seconds)", Max: 2147483647, Help: "Leave empty for the server default."}}
		if slices.Contains(p.Capabilities, adapter.FeaturePorts) {
			fields = append(fields,
				launchField{Name: "service", Label: "Application port", Max: 65535, Help: "Optional. The application must listen on this port. The provider may issue a public URL."},
				launchField{Name: "desktop", Label: "Desktop access", Choices: []launchOption{{"", "Off"}, {"viewer", "Browser VNC viewer"}, {"websocket", "VNC over WebSocket"}}, Help: "Use a template that starts a desktop and serves the chosen viewer or WebSocket bridge. Anyone with a public desktop URL may be able to control it."},
				launchField{Name: "desktopPort", Label: "Desktop web port", Default: "6080", Max: 65535, DesktopOnly: true},
				launchField{Name: "desktopPath", Label: "Viewer or WebSocket path", DesktopOnly: true, Help: "Relative to the exposed port, for example viewer.html or websockify. Leave empty for the root."})
		} else {
			fields[1].Help = "This pool does not advertise port ingress. Choose a port-capable pool for application or desktop access."
		}
		cat.Configure[p.Pool] = fields
	}
	if len(where.Choices) == 0 {
		return cat, fmt.Errorf("no enabled execution pool is visible to this key. Check differently capabilities and register or enable a pool before launching")
	}
	cat.Destination = []launchField{pr, where}
	return cat, nil
}

type launchDraft map[string]string
type launchPort struct {
	Kind string `json:"kind"`
	Port int    `json:"port"`
	Path string `json:"path,omitempty"`
}

func (p launchPort) label() string {
	switch p.Kind {
	case "viewer":
		return "Desktop viewer"
	case "websocket":
		return "VNC WebSocket"
	default:
		return "Application"
	}
}

var launchSandboxID = regexp.MustCompile(`^sbx_[A-Za-z0-9_-]+$`)

var routeSegment = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)

func (p launchPort) validate() error {
	if p.Port < 1 || p.Port > 65535 {
		return api.Errorf(api.CodeInvalidRequest, "port must be between 1 and 65535")
	}
	if p.Kind != "service" && p.Kind != "viewer" && p.Kind != "websocket" {
		return api.Errorf(api.CodeInvalidRequest, "unknown access type")
	}
	if p.Path != "" {
		for _, segment := range strings.Split(p.Path, "/") {
			if !routeSegment.MatchString(segment) || segment == "." || segment == ".." {
				return api.Errorf(api.CodeInvalidRequest, "use a relative viewer path, with plain path segments and no query or fragment")
			}
		}
	}
	return nil
}

func (p launchPort) address(raw string) (string, error) {
	if err := p.validate(); err != nil {
		return "", err
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", fmt.Errorf("the provider did not return an HTTP(S) port URL")
	}
	if p.Path != "" {
		// Preserve the original escaping of a signed gateway prefix.
		prefix := strings.TrimSuffix(u.EscapedPath(), "/")
		u.RawPath = prefix + "/" + p.Path
		u.Path, _ = url.PathUnescape(u.RawPath)
	}
	if p.Kind == "websocket" {
		if u.Scheme == "https" {
			u.Scheme = "wss"
		} else {
			u.Scheme = "ws"
		}
	}
	return u.String(), nil
}

type launchReview struct {
	Request  api.CreateSandboxRequest `json:"request"`
	Ports    []launchPort             `json:"ports"`
	Facts    []launchOption           `json:"facts"`
	Accepted bool                     `json:"accepted"`
	Outcome  string                   `json:"outcome"`
}

func reviewLaunch(ctx context.Context, c *client.Client, d launchDraft) (launchReview, error) {
	var review launchReview
	if d["pool"] == "" || d["project"] == "" {
		return review, api.Errorf(api.CodeInvalidRequest, "choose a project and an execution pool")
	}
	req := api.CreateSandboxRequest{ProjectID: d["project"], Profile: d["profile"], Template: d["template"], Placement: &api.Placement{AllowedPools: []string{d["pool"]}}}
	if d["ttl"] != "" {
		n, err := strconv.Atoi(d["ttl"])
		if err != nil || n < 1 || n > 2147483647 {
			return review, api.Errorf(api.CodeInvalidRequest, "lifetime must be a positive number of seconds up to 2147483647")
		}
		req.TTLSeconds = n
	}
	for _, p := range []struct{ kind, number, path string }{{"service", d["service"], ""}, {d["desktop"], d["desktopPort"], d["desktopPath"]}} {
		if p.kind == "" || (p.kind == "service" && p.number == "") {
			continue
		}
		n, _ := strconv.Atoi(p.number)
		port := launchPort{p.kind, n, p.path}
		if err := port.validate(); err != nil {
			return review, err
		}
		review.Ports = append(review.Ports, port)
	}
	if len(review.Ports) > 0 {
		req.Capabilities = []string{adapter.FeaturePorts}
	}
	var preview api.SandboxPreview
	if err := c.Do(ctx, "POST", "/v1/sandboxes/preview", req, &preview); err != nil {
		return review, fmt.Errorf("placement preview: %w", err)
	}
	review.Request = req
	r := preview.Resolved
	review.Facts = []launchOption{{d["project"], "Project"}, {d["pool"], "Execution pool"}}
	if r.Profile != "" {
		review.Facts = append(review.Facts, launchOption{r.Profile, "Resource profile"})
	}
	if r.Template != "" {
		review.Facts = append(review.Facts, launchOption{r.Template, "Template"})
	}
	review.Facts = append(review.Facts, launchOption{fmt.Sprintf("%d vCPU · %d MiB RAM · %d GiB disk", r.Resources.CPU, r.Resources.MemoryMiB, r.Resources.DiskGiB), "Resources"}, launchOption{fmt.Sprintf("%d seconds", r.TTLSeconds), "Lifetime"})
	for _, p := range review.Ports {
		review.Facts = append(review.Facts, launchOption{strings.TrimSpace(fmt.Sprintf("Port %d %s", p.Port, p.Path)), p.label()})
	}
	review.Accepted = preview.Accepted == 1
	switch {
	case preview.Refusal != nil:
		review.Outcome = preview.Refusal.Message
	case preview.StartNow > 0:
		review.Outcome = "Room to start now."
	case review.Accepted:
		review.Outcome = "Will queue. " + preview.Waits
	default:
		review.Outcome = "Placement refused this request."
	}
	return review, nil
}

func launchPrompt(serverURL, id string, ports []launchPort) string {
	// Only sandbox IDs issued by Differently can enter a shell command.
	if !launchSandboxID.MatchString(id) {
		return ""
	}
	var b strings.Builder
	b.WriteString("Use my existing Differently CLI connection")
	if u, err := url.Parse(serverURL); err == nil && u.Hostname() != "" && (u.Scheme == "http" || u.Scheme == "https") {
		fmt.Fprintf(&b, " to %s://%s", u.Scheme, u.Host)
	}
	fmt.Fprintf(&b, " and work in sandbox %s. Inspect it with differently sandbox get %s. Check execution with differently sandbox exec %s -- pwd, then run the requested task there.", id, id, id)
	for _, p := range ports {
		fmt.Fprintf(&b, " For %s on port %d, obtain a fresh address with differently sandbox port %s %d.", strings.ToLower(p.label()), p.Port, id, p.Port)
	}
	b.WriteString(" Keep credentials and access URLs private. Leave the sandbox running when you finish.")
	return b.String()
}
