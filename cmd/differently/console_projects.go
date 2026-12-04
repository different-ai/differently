package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

// A project is an organization's project on the server. A plan is a setup
// file the console wrote on this machine. The console says a project owns a
// plan only when it recorded that itself at save time, for a project the
// server confirmed; every other setup file is listed apart, unowned.

// planOwner is the project a plan was saved for.
type planOwner struct {
	// Server is the server's installation ID, or its address when it has none.
	Server string `json:"server"`
	ID     string `json:"id"`
	// Name is the project's name when the plan was saved.
	Name string `json:"name"`
}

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
	SetupFiles []string `json:"setupFiles"`
}

func planOwnerPath(file string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(file)))
	return filepath.Join(differentlyHome(), "plan-projects", hex.EncodeToString(sum[:])+".json")
}

func readPlanOwner(file string) *planOwner {
	var rec struct {
		File string `json:"file"`
		planOwner
	}
	data, err := os.ReadFile(planOwnerPath(file))
	if err != nil || json.Unmarshal(data, &rec) != nil || rec.File != filepath.Clean(file) || rec.ID == "" || rec.Server == "" {
		return nil
	}
	return &rec.planOwner
}

func writePlanOwner(file string, owner planOwner) error {
	path := planOwnerPath(file)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(struct {
		File string `json:"file"`
		planOwner
	}{filepath.Clean(file), owner})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".owner-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// serverIdentity names the server the console talks to, "" when it does not
// answer. A plan saved for a project on another server is not this one's.
func (a *localConsole) serverIdentity(ctx context.Context) string {
	upstream := a.connection()
	if upstream.URL == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c := client.New(upstream.URL, upstream.APIKey)
	c.Retries = 0
	var v api.VersionInfo
	if err := c.Do(ctx, "GET", "/version", nil, &v); err != nil {
		return ""
	}
	if v.Installation != "" {
		return v.Installation
	}
	return upstream.URL
}

var projectIDForm = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// projectOwner asks the server for the project with the CLI's key, so a plan
// is only ever recorded for a project that key can see.
func (a *localConsole) projectOwner(ctx context.Context, id string) (*planOwner, error) {
	missing := errors.New("this project is not visible to the saved key. Return to Projects and choose one")
	if !projectIDForm.MatchString(id) {
		return nil, missing
	}
	server := a.serverIdentity(ctx)
	if server == "" {
		return nil, errors.New("the Differently server does not answer, so the plan cannot be saved to a project. Start the server and try again")
	}
	upstream := a.connection()
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	c := client.New(upstream.URL, upstream.APIKey)
	c.Retries = 0
	var p api.Project
	if err := c.Do(ctx, "GET", "/v1/projects/"+id, nil, &p); err != nil || p.ID != id {
		return nil, missing
	}
	return &planOwner{Server: server, ID: p.ID, Name: p.Name}, nil
}

// describeSaved reads a plan back from its files: the outline comes from the
// setup file on disk, never from what the page last showed.
func describeSaved(file string) *environmentPlan {
	p := savedEnvironment(file)
	if p == nil {
		return nil
	}
	if m, err := manifest.Load(file); err == nil {
		p.Outline = outlinePlan(*p, m)
	}
	p.Project = readPlanOwner(file)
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
	out := planList{Server: a.serverIdentity(ctx), Plans: []savedPlan{}, SetupFiles: []string{}}
	open, _ := a.currentSetupFile()
	for _, file := range a.knownSetupFiles() {
		p := describeSaved(file)
		if p == nil {
			out.SetupFiles = append(out.SetupFiles, file)
			continue
		}
		p.YAML = ""
		plan := savedPlan{environmentPlan: *p, Name: filepath.Base(filepath.Dir(file)), Open: open != "" && filepath.Clean(open) == file}
		plan.Owned = p.Project != nil && out.Server != "" && p.Project.Server == out.Server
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
	// Ready and Desired count the release's replicas, when they could be read.
	Ready   int `json:"ready"`
	Desired int `json:"desired"`
	// Workloads says the replica counts were read.
	Workloads bool `json:"workloads"`
	// Reason says why nothing could be read: no-tools, no-context or
	// unreachable. SignIn names the cloud to sign in to when that is why.
	Reason string `json:"reason,omitempty"`
	SignIn string `json:"signIn,omitempty"`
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
	o := planObservation{Deployment: "unknown"}
	for _, tool := range []string{"kubectl", "helm"} {
		if _, err := toolLook(tool); err != nil {
			o.Reason = "no-tools"
			return o
		}
	}
	if !slices.Contains(environmentContexts(ctx), p.Context) {
		// A planned cloud cluster gets its context when it is created from
		// here. Without one, nothing was deployed from this machine.
		o.Reason = "no-context"
		return o
	}
	release, stack := openWorkRelease, "openwork"
	if p.Preset == "custom" {
		release, stack = "environment-services", p.Namespace
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	data, err := toolRun(ctx, "helm", "list", "--kube-context", p.Context, "--namespace", p.Namespace, "--filter", "^"+regexp.QuoteMeta(release)+"$", "--deployed", "--failed", "--pending", "--uninstalling", "-o", "json")
	var releases []struct{ Name, Status string }
	if err != nil || json.Unmarshal([]byte(data), &releases) != nil || releases == nil {
		o.Reason = "unreachable"
		if p.Cloud != "" && !cloudSignedIn(ctx, p.Cloud) {
			o.SignIn = p.Cloud
		}
		return o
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
	}
	if o.Deployment == "none" {
		return o
	}
	seen := map[string]bool{}
	for _, sel := range []string{"app.kubernetes.io/instance=" + release, "differently.dev/stack=" + stack} {
		data, err = toolRun(ctx, "kubectl", "--context", p.Context, "-n", p.Namespace, "get", "deployments,statefulsets", "-l", sel, "-o", "json")
		var list struct {
			Items []struct {
				Kind     string
				Metadata struct{ Name string }
				Spec     struct{ Replicas *int }
				Status   struct{ ReadyReplicas int }
			}
		}
		if err != nil || json.Unmarshal([]byte(data), &list) != nil || list.Items == nil {
			continue
		}
		o.Workloads = true
		for _, item := range list.Items {
			if key := item.Kind + "/" + item.Metadata.Name; item.Spec.Replicas != nil && !seen[key] {
				seen[key] = true
				o.Desired += *item.Spec.Replicas
				o.Ready += min(item.Status.ReadyReplicas, *item.Spec.Replicas)
			}
		}
	}
	return o
}

// checkConnection verifies one provider's access on request. It returns a
// state only, never what the CLI printed.
func checkConnection(ctx context.Context, provider string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	tool := map[string]string{"gcp": "gcloud", "azure": "az", "aws": "aws", "kubernetes": "kubectl"}[provider]
	if tool == "" {
		return "", errors.New("choose a provider to check")
	}
	if _, err := toolLook(tool); err != nil {
		return "missing", nil
	}
	if provider == "kubernetes" {
		current, err := toolRun(ctx, "kubectl", "config", "view", "-o", "jsonpath={.current-context}")
		if err != nil || strings.TrimSpace(current) == "" {
			return "no-context", nil
		}
		out, err := toolRun(ctx, "kubectl", "get", "--raw=/readyz", "--request-timeout=5s")
		if err == nil && strings.TrimSpace(out) == "ok" {
			return "verified", nil
		}
		return "unknown", nil
	}
	if cloudSignedIn(ctx, provider) {
		return "verified", nil
	}
	// Tell a missing sign-in from one the cloud did not accept.
	selected := map[string][]string{
		"gcp":   {"auth", "list", "--filter=status:ACTIVE", "--format=value(account)", "--quiet"},
		"azure": {"account", "show", "--query", "id", "-o", "tsv", "--only-show-errors"},
		"aws":   {"configure", "list-profiles"},
	}[provider]
	if out, err := toolRun(ctx, tool, selected...); err != nil || strings.TrimSpace(out) == "" {
		return "no-account", nil
	}
	return "unknown", nil
}

func (a *localConsole) projectRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /local/projects/plans", func(w http.ResponseWriter, r *http.Request) {
		writeLocalJSON(w, a.planList(r.Context()))
	})
	// Only a plan the list above shows can be observed or opened: the page
	// names a file, and the server checks it is one of its own.
	known := func(w http.ResponseWriter, file string) *environmentPlan {
		if file == "" || !slices.Contains(a.knownSetupFiles(), filepath.Clean(file)) {
			refuseJSON(w, http.StatusNotFound, "this plan is no longer on this machine. Refresh the project")
			return nil
		}
		p := describeSaved(filepath.Clean(file))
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
		state, err := checkConnection(r.Context(), req.Provider)
		if err != nil {
			refuseJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		writeLocalJSON(w, map[string]string{"provider": req.Provider, "state": state})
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
