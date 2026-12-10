package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/pkg/api"
)

// A project is an organization's project on the server. A plan is a setup
// file the console wrote on this machine. The console says a project owns a
// plan only when it recorded that itself at save time, beside the plan, for a
// project the server confirmed; every other setup file is listed apart, with
// what runs of each of its stacks (console_setup_files.go).

// savedPlan is one plan on this machine, as the Summary and a project show it.
type savedPlan struct {
	environmentPlan
	Name string `json:"name"`
	// Owned says the recorded project is on the server the console talks to.
	Owned   bool      `json:"owned"`
	SavedAt time.Time `json:"savedAt,omitzero"`
	// Open says this is the installation other pages act on now.
	Open bool `json:"open,omitempty"`
}

type planList struct {
	Server string      `json:"server,omitempty"`
	Plans  []savedPlan `json:"plans"`
	// SetupFiles are setup files this machine knows that are not plans the
	// console wrote, so nothing says which project they belong to.
	SetupFiles []setupFile `json:"setupFiles"`
}

// planProject reads the project recorded beside a saved plan.
func planProject(file string) *environmentProject {
	var owner environmentProject
	data, err := os.ReadFile(filepath.Join(filepath.Dir(file), environmentProjectFile))
	if err != nil || json.Unmarshal(data, &owner) != nil || owner.ProjectID == "" || owner.Installation == "" {
		return nil
	}
	return &owner
}

// serverIdentity is the installation ID of the server the console talks to,
// "" when it does not answer. A plan saved for a project on another server is
// not this one's.
func (a *localConsole) serverIdentity(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c := a.client()
	c.Retries = 0
	var v api.VersionInfo
	if err := c.Do(ctx, "GET", "/version", nil, &v); err != nil {
		return ""
	}
	return v.Installation
}

// describeSaved reads a plan back from its files: the outline comes from the
// setup file on disk, never from what the page last showed.
func describeSaved(file string) *environmentPlan {
	p := savedEnvironment(file)
	if p == nil {
		return nil
	}
	if m, err := manifest.Load(file); err == nil {
		_, stack := planRelease(*p)
		p.Outline = outlinePlan(*p, m, filePlatform(m, stack))
	}
	p.Project = planProject(file)
	return p
}

// knownSetupFiles are the setup files this machine knows: the open one, the
// managed installations and the recent ones. Nothing else is read.
func (a *localConsole) knownSetupFiles() []string {
	var files []string
	add := func(f string) {
		if f = filepath.Clean(f); !slices.Contains(files, f) {
			if fi, err := os.Stat(f); err == nil && fi.Mode().IsRegular() {
				files = append(files, f)
			}
		}
	}
	if f, _ := a.currentSetupFile(); f != "" {
		add(f)
	}
	entries, _ := os.ReadDir(managedInstallationsDir())
	for _, e := range entries {
		if e.IsDir() {
			add(filepath.Join(managedInstallationsDir(), e.Name(), manifest.FileName))
		}
	}
	for _, p := range recentInstallations() {
		add(p.File)
	}
	return files
}

func (a *localConsole) planList(ctx context.Context) planList {
	out := planList{Server: a.serverIdentity(ctx), Plans: []savedPlan{}, SetupFiles: []setupFile{}}
	open, _ := a.currentSetupFile()
	for _, file := range a.knownSetupFiles() {
		p := describeSaved(file)
		if p == nil {
			out.SetupFiles = append(out.SetupFiles, describeSetupFile(file))
			continue
		}
		p.YAML = ""
		plan := savedPlan{environmentPlan: *p, Name: filepath.Base(filepath.Dir(file)), Open: open != "" && filepath.Clean(open) == file}
		plan.Owned = p.Project != nil && out.Server != "" && p.Project.Installation == out.Server
		if fi, err := os.Stat(file); err == nil {
			plan.SavedAt = fi.ModTime()
		}
		out.Plans = append(out.Plans, plan)
	}
	sort.SliceStable(out.Plans, func(i, j int) bool { return out.Plans[i].SavedAt.After(out.Plans[j].SavedAt) })
	return out
}

// planObservation is what a read-only look at the plan's cluster found. A
// saved file, a deployed release and ready services are three facts: each has
// its own field, and what could not be read is said, never guessed.
type planObservation struct {
	// Deployment is unknown, none, deployed, failed or in-progress.
	Deployment string `json:"deployment"`
	// Ready and Desired count the release's replicas, when they could be
	// read; on a container service what Unit says.
	Ready   int    `json:"ready"`
	Desired int    `json:"desired"`
	Unit    string `json:"unit,omitempty"`
	// Logs is where a container service's logs are, which the page does
	// not read.
	Logs string `json:"logs,omitempty"`
	// Workloads says the replica counts were read.
	Workloads bool `json:"workloads"`
	// Version is the chart version that runs, when it was read: Helm's
	// when the release's latest revision is deployed, or the release a
	// container service serves.
	Version string `json:"version,omitempty"`
	// Reason says why nothing could be read: no-tools, no-context,
	// unreachable, or platform when the stack runs on a container service
	// this page cannot read. SignIn names the cloud to sign in to when that
	// is why; Platform is the container service in words.
	Reason   string `json:"reason,omitempty"`
	SignIn   string `json:"signIn,omitempty"`
	Platform string `json:"platform,omitempty"`
	// Connected says, for a stack on a container service, that this
	// machine has the kubectl context of the target's cluster:
	// `differently cloud apply` ends by making it, so the target's
	// infrastructure was applied from here and the stack's review is
	// next. A target with no cluster has no such sign.
	Connected bool `json:"connected,omitempty"`
	// read is what a container service said is deployed, and at where
	// the stack was found on it.
	read *serviceRead
	at   *stackPlace
}

func cloudSignedIn(ctx context.Context, cloud string) bool {
	tool, args := "", []string{}
	switch cloud {
	case "gcp":
		tool, args = "gcloud", []string{"auth", "print-access-token", "--quiet"}
	case "azure":
		tool, args = "az", []string{"account", "get-access-token", "--query", "expiresOn", "-o", "tsv", "--only-show-errors"}
	case "aws":
		tool, args = "aws", []string{"sts", "get-caller-identity", "--query", "Account", "--output", "text", "--no-cli-pager"}
	default:
		return true
	}
	if _, err := toolLook(tool); err != nil {
		return false
	}
	// The answer is discarded: only whether the cloud accepted the sign-in matters.
	out, err := toolRun(ctx, tool, args...)
	return err == nil && strings.TrimSpace(out) != ""
}

func observePlan(ctx context.Context, p environmentPlan) planObservation {
	o, _ := observePlanDetail(ctx, p)
	return o
}

// observePlanDetail is observePlan with each workload it counted.
func observePlanDetail(ctx context.Context, p environmentPlan) (planObservation, []planWorkload) {
	o := planObservation{Deployment: "unknown"}
	on := outlinePlatform(p)
	if _, ok := containerReads[on]; ok {
		return observeService(ctx, p, on)
	}
	switch on {
	case platform.Cluster:
	default:
		// No cluster holds it: kubectl and Helm have nothing to say.
		o.Reason, o.Platform = "platform", on.Title()
		return o, nil
	}
	for _, tool := range []string{"kubectl", "helm"} {
		if _, err := toolLook(tool); err != nil {
			o.Reason = "no-tools"
			return o, nil
		}
	}
	if !slices.Contains(environmentContexts(ctx), p.Context) {
		// A planned cloud cluster gets its context when it is created from
		// here. Without one, nothing was deployed from this machine.
		o.Reason = "no-context"
		return o, nil
	}
	release, _ := planRelease(p)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	data, err := toolRun(ctx, "helm", "list", "--kube-context", p.Context, "--namespace", p.Namespace, "--filter", "^"+regexp.QuoteMeta(release)+"$", "--deployed", "--failed", "--pending", "--uninstalling", "-o", "json")
	var releases []struct{ Name, Status, Chart string }
	if err != nil || json.Unmarshal([]byte(data), &releases) != nil || releases == nil {
		o.Reason = "unreachable"
		if p.Cloud != "" && !cloudSignedIn(ctx, p.Cloud) {
			o.SignIn = p.Cloud
		}
		return o, nil
	}
	o.Deployment = "none"
	for _, r := range releases {
		if r.Name != release {
			continue
		}
		switch {
		case r.Status == "deployed", r.Status == "failed":
			o.Deployment = r.Status
		default:
			o.Deployment = "in-progress"
		}
		if r.Status == "deployed" && r.Chart != "" {
			o.Version = chartVersionOf(r.Chart, "")
		}
	}
	if o.Deployment == "none" {
		return o, nil
	}
	workloads, ok := planWorkloads(ctx, p)
	o.Workloads = ok
	for _, w := range workloads {
		o.Desired += w.Desired
		o.Ready += w.Ready
	}
	return o, workloads
}

// setupStep is one thing a provider needs before the console can use it,
// with whether it is done. The detail says why, in a sentence, and never
// carries what a CLI printed or an account's identifier.
type setupStep struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// State is "done", "todo" (not started, or waiting on the step before)
	// or "failed" (tried, and the provider or the machine refused).
	State  string `json:"state"`
	Detail string `json:"detail"`
	// Command is what to run in a terminal, Link where the provider explains
	// it, and SignIn says the console can start the sign-in itself.
	Command string `json:"command,omitempty"`
	Link    string `json:"link,omitempty"`
	SignIn  bool   `json:"signIn,omitempty"`
}

// connectionGuides are the three steps of each provider: its CLI, a sign-in
// or selected cluster, and an answer from the provider itself.
var connectionGuides = map[string]struct {
	tool, name, install, login string
	selected                   []string
	signIn                     bool
}{
	"gcp": {tool: "gcloud", name: "Google Cloud", install: "https://cloud.google.com/sdk/docs/install", login: "gcloud auth login", signIn: true,
		selected: []string{"auth", "list", "--filter=status:ACTIVE", "--format=value(account)", "--quiet"}},
	"azure": {tool: "az", name: "Azure", install: "https://learn.microsoft.com/cli/azure/install-azure-cli", login: "az login", signIn: true,
		selected: []string{"account", "show", "--query", "id", "-o", "tsv", "--only-show-errors"}},
	"aws": {tool: "aws", name: "AWS", install: "https://docs.aws.amazon.com/cli/latest/userguide/getting-started-install.html", login: "aws configure sso",
		selected: []string{"configure", "list-profiles"}},
	"kubernetes": {tool: "kubectl", name: "Kubernetes", install: "https://kubernetes.io/docs/tasks/tools/"},
}

// connectionSteps asks the machine and then the provider, in order, and says
// how far it got. A step after one that is not done is "todo": it was not
// tried, so nothing is claimed about it.
func connectionSteps(ctx context.Context, provider string) ([]setupStep, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	g, ok := connectionGuides[provider]
	if !ok {
		return nil, errors.New("choose a provider to check")
	}
	kube := provider == "kubernetes"
	install := setupStep{ID: "cli", Title: "Install the " + g.name + " CLI (" + g.tool + ")", State: "todo", Link: g.install,
		Detail: "Differently reaches " + g.name + " through your own " + g.tool + " on this machine. It stores no cloud credentials."}
	account := setupStep{ID: "account", Title: "Sign in to " + g.name, State: "todo", Detail: "After the CLI is installed.", Command: g.login}
	access := setupStep{ID: "access", Title: g.name + " accepts the sign-in", State: "todo", Detail: "Checked once you are signed in."}
	if kube {
		account = setupStep{ID: "account", Title: "Select a cluster", State: "todo", Detail: "After kubectl is installed."}
		access = setupStep{ID: "access", Title: "The cluster answers", State: "todo", Detail: "Checked once a cluster is selected."}
	}
	steps := func() []setupStep { return []setupStep{install, account, access} }
	if _, err := toolLook(g.tool); err != nil {
		return steps(), nil
	}
	install.State, install.Detail, install.Link = "done", g.tool+" is installed on this machine.", ""
	if kube {
		current, err := toolRun(ctx, "kubectl", "config", "view", "-o", "jsonpath={.current-context}")
		if err != nil || strings.TrimSpace(current) == "" {
			account.Detail = "kubectl has no current context. Connect a cluster with your cloud's CLI, or choose one you already have."
			account.Command = "kubectl config use-context NAME"
			return steps(), nil
		}
		account.State, account.Detail = "done", "kubectl has a current context."
		if out, err := toolRun(ctx, "kubectl", "get", "--raw=/readyz", "--request-timeout=5s"); err == nil && strings.TrimSpace(out) == "ok" {
			access.State, access.Detail = "done", "The selected cluster answered just now."
		} else {
			access.State = "failed"
			access.Detail = "The selected cluster did not answer within 5 seconds. Check your network or VPN, or sign in to the cloud that runs it, then check again."
		}
		return steps(), nil
	}
	if cloudSignedIn(ctx, provider) {
		account.State, account.Detail, account.Command = "done", "An account is signed in with "+g.tool+".", ""
		access.State, access.Detail = "done", g.name+" answered with this sign-in just now."
		return steps(), nil
	}
	// Practice simulates an AWS sign-in too; a normal run leaves it to aws sso login.
	signIn := g.signIn || (provider == "aws" && practiceRun != nil)
	account.SignIn = signIn
	// Tell a missing sign-in from one the cloud did not accept.
	if out, err := toolRun(ctx, g.tool, g.selected...); err != nil || strings.TrimSpace(out) == "" {
		account.Detail = "No account is signed in with " + g.tool + " yet."
		return steps(), nil
	}
	account.State, account.Detail, account.Command, account.SignIn = "done", "An account is selected in "+g.tool+".", "", false
	access.State, access.Command, access.SignIn = "failed", g.login, signIn
	access.Detail = g.name + " did not accept it. The sign-in has expired or was revoked, or this machine could not reach " + g.name + ". Sign in again, then check again."
	return steps(), nil
}

// connectionState is the one word Summary shows for a provider, from its steps.
func connectionState(provider string, steps []setupStep) string {
	switch {
	case steps[0].State != "done":
		return "missing"
	case steps[1].State != "done" && provider == "kubernetes":
		return "no-context"
	case steps[1].State != "done":
		return "no-account"
	case steps[2].State == "done":
		return "verified"
	}
	return "unknown"
}

// checkConnection verifies one provider's access on request. It returns a
// state only, never what the CLI printed.
func checkConnection(ctx context.Context, provider string) (string, error) {
	steps, err := connectionSteps(ctx, provider)
	if err != nil {
		return "", err
	}
	return connectionState(provider, steps), nil
}

func (a *localConsole) projectRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /local/projects/plans", func(w http.ResponseWriter, r *http.Request) {
		writeLocalJSON(w, a.planList(r.Context()))
	})
	a.setupFileRoutes(mux)
	// Only a plan the list above shows can be observed or opened. The page
	// names a file; what is read is the server's own entry for it, never the
	// path the page sent.
	known := func(w http.ResponseWriter, named string) *environmentPlan {
		files := a.knownSetupFiles()
		at := -1
		if named != "" {
			at = slices.Index(files, filepath.Clean(named))
		}
		if at < 0 {
			refuseJSON(w, http.StatusNotFound, "this plan is no longer on this machine. Refresh the project")
			return nil
		}
		p := describeSaved(files[at])
		if p == nil {
			refuseJSON(w, http.StatusNotFound, "this setup file is not a plan the console saved. Open it from Installation")
		}
		return p
	}
	mux.HandleFunc("GET /local/projects/plan-status", func(w http.ResponseWriter, r *http.Request) {
		if p := known(w, r.URL.Query().Get("file")); p != nil {
			writeLocalJSON(w, observePlan(r.Context(), *p))
		}
	})
	mux.HandleFunc("POST /local/projects/plan-open", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			File string `json:"file"`
		}
		if !decodeLocalBody(w, r, &req) {
			return
		}
		p := known(w, req.File)
		if p == nil {
			return
		}
		if a.setupFile != "" && filepath.Clean(a.setupFile) != p.File {
			refuseJSON(w, http.StatusConflict, "this console is pinned to another setup file. Start differently console without -f to open this plan")
			return
		}
		if a.setupFile == "" {
			inst, err := newInstallation(p.File, "open")
			if err != nil {
				refuseJSON(w, http.StatusBadRequest, "could not open this plan")
				return
			}
			a.setInstallation(inst)
		}
		writeLocalJSON(w, p)
	})
	mux.HandleFunc("POST /local/connections/check", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Provider string `json:"provider"`
		}
		if !decodeLocalBody(w, r, &req) {
			return
		}
		steps, err := connectionSteps(r.Context(), req.Provider)
		if err != nil {
			refuseJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		writeLocalJSON(w, map[string]any{"provider": req.Provider, "state": connectionState(req.Provider, steps), "steps": steps})
	})
	// The same plan the save would write, for the live preview: only the
	// administrator's email, which the outline never shows, may be missing.
	mux.HandleFunc("POST /local/environment/outline", func(w http.ResponseWriter, r *http.Request) {
		var req environmentRequest
		if !decodeLocalBody(w, r, &req) {
			return
		}
		if req.AdminEmail == "" {
			req.AdminEmail = "admin@example.com"
		}
		p, err := planEnvironment(req)
		if err != nil {
			refuseJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		writeLocalJSON(w, p.Outline)
	})
}
