package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

// A sandboxes need gives an application what it takes to ask this
// installation for sandboxes: a project of its own, found by name and
// created when missing, and a key that works in that project alone.
//
// The key's value exists in two places only: the server, which keeps its
// hash, and the application's Secret. It is made once. Which key the Secret
// holds is recorded on the Secret by the key's ID, which is not a secret,
// so that applying again makes no second key and a need that is taken away
// has its key revoked. No policy is written: the project is governed by
// the installation's policy and by whatever the setup file says under
// `organizations`, so a stack never widens where work may run.

// sandboxKeysAnnotation is where the main Secret records, as JSON, the ID
// of the key made for each sandboxes need.
const sandboxKeysAnnotation = "differently.dev/sandbox-keys"

// The organization an application's project is kept in unless the stack
// names another.
const applicationsOrg = "applications"

// stackServer is the control plane as a stack may need it. Nothing is read
// from it unless a stack has a sandboxes need, or had one.
type stackServer struct {
	c *client.Client
	// pools and templates are the ones the setup file names: apply makes
	// them before it deploys a stack. pools gives each one's adapter.
	pools     map[string]string
	templates map[string]bool
}

// sandboxNeed is one sandboxes need and what the server has for it.
type sandboxNeed struct {
	name                   string
	org, project           string // names
	keyName, url, template string
	// orgID and projectID are "" until they exist.
	orgID, projectID string
	// keyID is the live key the Secret holds, "" when one must be made;
	// token is that key, read from the Secret and never shown.
	keyID, token string
}

// stackSandboxes is a stack's sandboxes needs.
type stackSandboxes struct {
	c     *client.Client
	stack string
	needs []*sandboxNeed
	// recorded is the key ID the Secret records for each need.
	recorded map[string]string
	// revoke are the needs the stack no longer has, with the key each left.
	revoke map[string]string
	// pools are the installation's pools as diff names them, "name
	// (adapter)": where the installation's policy may place the sandboxes.
	pools []string
}

func sandboxKeyName(stack, need string) string { return "stack-" + stack + "-" + need }

// sandboxScopes is what an application's key may do: create, run and read
// sandboxes in its own project. It cannot make keys, projects or policies.
var sandboxScopes = []string{auth.ScopeSandboxesRead, auth.ScopeSandboxesWrite, auth.ScopeSandboxesExec}

// readSandboxes works out what the stack's sandboxes needs take. secrets
// holds the chart's Secrets as the cluster has them, by name; annotations
// are the main Secret's. It changes nothing. An error is why the stack
// cannot be deployed.
func readSandboxes(ctx context.Context, srv *stackServer, w *stackWork, secrets map[string]map[string][]byte, annotations map[string]string) (*stackSandboxes, error) {
	sb := &stackSandboxes{stack: w.name, recorded: map[string]string{}, revoke: map[string]string{}}
	if raw := annotations[sandboxKeysAnnotation]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &sb.recorded); err != nil {
			return nil, fmt.Errorf("the Secret %s has an annotation %s that does not read; it records which key each sandboxes need was given", w.dep.Secret, sandboxKeysAnnotation)
		}
	}
	used := map[string]bool{}
	for _, n := range w.dep.Needs {
		if n.How != chart.Provided {
			continue
		}
		used[n.Name] = true
		need := &sandboxNeed{name: n.Name, org: n.Settings.Organization, project: n.Settings.Project,
			keyName: sandboxKeyName(w.name, n.Name), url: strings.TrimRight(n.Settings.URL, "/"), template: n.Settings.Template}
		if need.org == "" {
			need.org = applicationsOrg
		}
		if need.project == "" {
			need.project = w.name
		}
		sb.needs = append(sb.needs, need)
	}
	for need, id := range sb.recorded {
		if !used[need] {
			sb.revoke[need] = id
		}
	}
	if len(sb.needs) == 0 && len(sb.revoke) == 0 {
		return nil, nil
	}
	if srv == nil || srv.c == nil {
		return nil, errors.New("a sandboxes need is met by this installation's server, and there is none to ask")
	}
	sb.c = srv.c
	if len(sb.needs) == 0 {
		return sb, nil
	}

	// What the server has. Every read needs an operator's key, as making
	// the project and the key will.
	c := srv.c
	reading := func(what string, err error) error {
		return fmt.Errorf("needs.%s: the application gets a project and a key on this installation, and reading its %s failed: %w. It takes an operator's key (differently login)", sb.needs[0].name, what, err)
	}
	var pools api.List[api.Pool]
	if err := c.Do(ctx, http.MethodGet, "/v1/admin/pools", nil, &pools); err != nil {
		return nil, reading("pools", err)
	}
	templates, err := c.ListTemplates(ctx)
	if err != nil {
		return nil, reading("templates", err)
	}
	var orgs api.List[api.Organization]
	if err := c.Do(ctx, http.MethodGet, "/v1/admin/organizations", nil, &orgs); err != nil {
		return nil, reading("organizations", err)
	}
	keys, err := c.ListAPIKeys(ctx)
	if err != nil {
		return nil, reading("keys", err)
	}

	var problems []string
	bad := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }
	// Where the stack runs says what can serve its sandboxes: off a
	// cluster, OpenSandbox has nowhere beside it to run.
	runsOn := platform.Cluster
	if w.platform != nil {
		runsOn = w.platform.Name()
	}
	seen := map[string]bool{}
	for _, p := range pools.Items {
		seen[p.Name] = true
		sb.pools = append(sb.pools, fmt.Sprintf("%s (%s)", p.Name, p.Adapter))
	}
	for _, name := range sortedKeysOf(srv.pools) {
		if !seen[name] {
			sb.pools = append(sb.pools, fmt.Sprintf("%s (%s, registered by this apply)", name, srv.pools[name]))
		}
	}
	sort.Strings(sb.pools)
	switch {
	case len(sb.pools) > 0:
	case runsOn == platform.Cluster:
		bad("needs.%s: this installation has no pool, so the application could not be given a sandbox. Add one first: `differently cloud apply` installs OpenSandbox on a target's cluster when the file has runtime.opensandbox, and the installation's chart registers it as the pool opensandbox (opensandbox.enabled, the default); `pools` in this file registers a runtime that is already running", sb.needs[0].name)
	default:
		bad("needs.%s: this installation has no pool, so the application could not be given a sandbox. The stack runs on %s, with no cluster beside it for OpenSandbox: register a pool under `pools` that runs elsewhere (a Daytona or Freestyle account, a machine of your own with devhost, or another installation with remote), or give a target a cluster with runtime.openSandbox", sb.needs[0].name, runsOn.Title())
	}
	for _, need := range sb.needs {
		if need.url == "" {
			need.url = strings.TrimRight(c.BaseURL, "/")
		}
		if isLoopbackURL(need.url) {
			reader := "a pod in the cluster"
			if runsOn != platform.Cluster {
				reader = "the application on " + runsOn.Title()
			}
			bad("needs.%s.url: this installation is reached at %s from here, which %s cannot open. Say the address the application uses, such as https://differently.acme.com", need.name, need.url, reader)
		}
		wantsTemplate := false
		for _, v := range w.dep.Values {
			wantsTemplate = wantsTemplate || (v.Need == need.name && v.Field == "template")
		}
		for _, s := range w.dep.AllSecrets() {
			for _, k := range s.Keys {
				wantsTemplate = wantsTemplate || (k.From == chart.FromNeed && k.Need == need.name && k.Field == "template")
				if k.From == chart.FromNeed && k.Need == need.name && k.Field == "key" && need.token == "" {
					need.token = string(secrets[s.Name][k.Key])
				}
			}
		}
		switch known := srv.templates[need.template]; {
		case need.template == "" && wantsTemplate:
			bad("needs.%s.template: the chart asks which template its sandboxes start from; name one of this installation's templates (differently templates)", need.name)
		case need.template != "" && !known:
			for _, t := range templates {
				known = known || t.Name == need.template
			}
			if !known {
				bad("needs.%s.template: this installation has no template %s; add it under `templates`, or see differently templates", need.name, need.template)
			}
		}
		for _, o := range orgs.Items {
			if o.Name != need.org {
				continue
			}
			need.orgID = o.ID
			var projects api.List[api.Project]
			if err := c.Do(ctx, http.MethodGet, "/v1/projects?orgId="+url.QueryEscape(o.ID), nil, &projects); err != nil {
				return nil, reading("projects", err)
			}
			for _, p := range projects.Items {
				if p.Name == need.project {
					need.projectID = p.ID
				}
			}
		}
		// The Secret's key is the one to keep only when the server still
		// has it, live, for this project.
		if id := sb.recorded[need.name]; id != "" && need.token != "" && need.projectID != "" {
			for _, k := range keys {
				if k.ID == id && !k.Revoked && k.ProjectID == need.projectID && k.Name == need.keyName {
					need.keyID = id
				}
			}
		}
		if need.keyID == "" {
			need.token = ""
		}
	}
	if len(problems) > 0 {
		return nil, errors.New(strings.Join(problems, "\n"))
	}
	return sb, nil
}

func (sb *stackSandboxes) need(name string) *sandboxNeed {
	if sb == nil {
		return nil
	}
	for _, n := range sb.needs {
		if n.name == name {
			return n
		}
	}
	return nil
}

// words is the line a first install shows for a need.
func (sb *stackSandboxes) words(name string) string {
	n := sb.need(name)
	if n == nil {
		return "sandboxes from this installation"
	}
	project := fmt.Sprintf("project %s in organization %s", n.project, n.org)
	switch {
	case n.projectID != "":
		project += ", which is there already"
	case n.orgID != "":
		project += ", the project created"
	default:
		project += ", both created"
	}
	template := ""
	if n.template != "" {
		template = ", template " + n.template
	}
	pools := ""
	if len(sb.pools) > 0 {
		pools = "; placed by the installation's policy in one of its pools: " + strings.Join(sb.pools, ", ")
	}
	return fmt.Sprintf("sandboxes from this installation at %s: %s; a key for that project alone (%s), made once and kept in the Secret%s%s", n.url, project, n.keyName, template, pools)
}

// changes are what apply would do for the needs of a stack that is
// installed, and for a need that was taken away. Nothing when all is there.
func (sb *stackSandboxes) changes(installed bool) []string {
	if sb == nil {
		return nil
	}
	var lines []string
	for _, n := range sb.needs {
		if !installed {
			continue
		}
		if n.projectID == "" {
			lines = append(lines, fmt.Sprintf("needs.%s: project %s/%s: (missing) → created", n.name, n.org, n.project))
		}
		if n.keyID == "" {
			lines = append(lines, fmt.Sprintf("needs.%s: key %s: (missing or revoked) → made anew and kept in the Secret; the services restart to read it", n.name, n.keyName))
		}
	}
	for _, need := range sortedKeysOf(sb.revoke) {
		lines = append(lines, fmt.Sprintf("needs.%s: no longer used: its key %s is revoked. The project and its sandboxes are left as they are", need, sb.revoke[need]))
	}
	return lines
}

// connections are the needs whose project and key already exist: what the
// Secret can be compared with, without changing anything.
func (sb *stackSandboxes) connections() map[string]chart.Connection {
	out := map[string]chart.Connection{}
	if sb == nil {
		return out
	}
	for _, n := range sb.needs {
		if n.orgID != "" && n.projectID != "" && n.keyID != "" {
			out[n.name] = chart.Connection{URL: n.url, Key: n.token, Organization: n.orgID, Project: n.projectID, Template: n.template}
		}
	}
	return out
}

// apply makes the server match: the key of a need taken away is revoked,
// and each need has its project and one live key. It returns what each
// need hands the application, and the key IDs to record on the Secret. A
// key's value is returned and never said.
func (sb *stackSandboxes) apply(ctx context.Context, say func(string, ...any)) (map[string]chart.Connection, map[string]string, error) {
	connections, recorded := map[string]chart.Connection{}, map[string]string{}
	if sb == nil {
		return connections, recorded, nil
	}
	revoke := func(id string) error {
		err := sb.c.Do(ctx, http.MethodDelete, "/v1/api-keys/"+url.PathEscape(id), nil, nil)
		var gone *api.Error
		if errors.As(err, &gone) && gone.Code == api.CodeNotFound {
			return nil
		}
		return err
	}
	for _, need := range sortedKeysOf(sb.revoke) {
		say("Revoking the key %s: the stack no longer has the need %s", sb.revoke[need], need)
		if err := revoke(sb.revoke[need]); err != nil {
			return nil, nil, fmt.Errorf("needs.%s: revoke its key %s: %w", need, sb.revoke[need], err)
		}
	}
	for _, n := range sb.needs {
		org, project, err := applicationProject(ctx, sb.c, n.org, n.project)
		if err != nil {
			return nil, nil, fmt.Errorf("needs.%s: %w", n.name, err)
		}
		if n.projectID == "" {
			say("Created project %s in organization %s for %s", n.project, n.org, sb.stack)
		}
		keys, err := sb.c.ListAPIKeys(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("needs.%s: read the keys: %w", n.name, err)
		}
		// One live key under this name: the one the Secret holds. Any other
		// is one whose value was lost before it reached the Secret.
		id, token := "", ""
		var stale []string
		for _, k := range keys {
			if k.Name != n.keyName || k.ProjectID != project.ID || k.Revoked {
				continue
			}
			if k.ID == n.keyID && n.token != "" {
				id, token = k.ID, n.token
				continue
			}
			stale = append(stale, k.ID)
		}
		sort.Strings(stale)
		for _, old := range stale {
			if err := revoke(old); err != nil {
				return nil, nil, fmt.Errorf("needs.%s: revoke the key %s, whose value is in no Secret: %w", n.name, old, err)
			}
		}
		if id == "" {
			made, err := sb.c.CreateAPIKey(ctx, api.CreateAPIKeyRequest{Name: n.keyName, OrgID: org.ID, ProjectID: project.ID, Scopes: sandboxScopes})
			if err != nil {
				return nil, nil, fmt.Errorf("needs.%s: create a key for project %s: %w", n.name, n.project, err)
			}
			id, token = made.ID, made.Token
			say("Created the key %s for project %s (%s)", n.keyName, n.project, strings.Join(sandboxScopes, ", "))
		}
		recorded[n.name] = id
		connections[n.name] = chart.Connection{URL: n.url, Key: token, Organization: org.ID, Project: project.ID, Template: n.template}
	}
	return connections, recorded, nil
}
