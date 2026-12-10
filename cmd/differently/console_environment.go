package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/different-ai/differently/examples/stacks/openwork/install/local"
	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/gateway"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/tfrun"
	"sigs.k8s.io/yaml"
)

type environmentRequest struct {
	// ProjectID and Installation name the project a saved plan belongs to
	// and the server it is on; both or neither.
	ProjectID    string `json:"projectId,omitempty"`
	Installation string `json:"installation,omitempty"`
	Preset       string `json:"preset,omitempty"`
	ChartDir     string `json:"chartDir,omitempty"`
	Address      string `json:"address,omitempty"`
	Computers    bool   `json:"computers,omitempty"`
	Model        string `json:"model,omitempty"`
	Protocol     string `json:"protocol,omitempty"`
	Organization string `json:"organization,omitempty"`
	SandboxURL   string `json:"sandboxURL,omitempty"`
	Template     string `json:"template,omitempty"`
	Name         string `json:"name"`
	Destination  string `json:"destination"`
	Context      string `json:"context"`
	Account      string `json:"account"`
	Location     string `json:"location"`
	AdminEmail   string `json:"adminEmail"`
	Database     string `json:"database"`
	Cache        string `json:"cache"`
}

type environmentPlan struct {
	// Outline says what the plan includes, worked out from the generated file.
	Outline *planOutline `json:"outline,omitempty"`
	// Project is the project recorded beside a saved plan, when it is read back.
	Project *environmentProject `json:"project,omitempty"`
	// project is the project a plan is being saved for.
	project *environmentProject
	// stack is the stack this plan reads in a setup file the console did
	// not write (setupStackPlan): its release is the stack's own name.
	stack    string
	Location string `json:"location,omitempty"`
	Preset   string `json:"preset,omitempty"`
	// Template is the sandbox template a plan was started from, when it was.
	Template  string `json:"template,omitempty"`
	Database  string `json:"database,omitempty"`
	Cache     string `json:"cache,omitempty"`
	Address   string `json:"address,omitempty"`
	Computers bool   `json:"computers,omitempty"`
	Target    string `json:"target,omitempty"`
	Cluster   string `json:"cluster,omitempty"`
	File      string `json:"file"`
	YAML      string `json:"yaml,omitempty"`
	Context   string `json:"context"`
	Namespace string `json:"namespace"`
	Version   string `json:"version"`
	Cloud     string `json:"cloud,omitempty"`
	Account   string `json:"account,omitempty"`
}

func planEnvironment(req environmentRequest) (environmentPlan, error) {
	var p environmentPlan
	if !installClusterName.MatchString(req.Name) {
		return p, errors.New("use 2 to 40 lowercase letters, digits or hyphens for the environment name, starting with a letter and ending with a letter or digit")
	}
	// Omitted by older clients, which only planned the OpenWork starter.
	if req.Preset == "" {
		req.Preset = "openwork"
	}
	// The notes example is a practice run's alone: outside one it is no preset.
	notes := req.Preset == practiceNotesPreset && practiceRun != nil
	if req.Preset != "openwork" && req.Preset != "custom" && req.Preset != "sandboxes" && !notes {
		return p, errors.New("choose an environment preset")
	}
	p.Preset, p.Namespace, p.Database, p.Cache = req.Preset, req.Name, req.Database, req.Cache
	m := manifest.Manifest{Version: manifest.Version, Installation: req.Name}
	if req.Destination == "context" {
		if req.Context == "" || strings.HasPrefix(req.Context, "-") || len(strings.Fields(req.Context)) != 1 || strings.TrimSpace(req.Context) != req.Context || strings.ContainsRune(req.Context, 0) {
			return p, errors.New("choose a kubectl context or enter the name you will connect before deploying")
		}
		p.Context = req.Context
	} else {
		m.Cluster = &manifest.Cluster{Name: req.Name, Nodes: &manifest.Nodes{Size: "standard", Count: 2}}
		m.Runtime = &manifest.Runtime{OpenSandbox: true}
		m.Targets = map[string]manifest.Target{req.Destination: {Cloud: req.Destination, Account: req.Account, Location: req.Location}}
		infra, err := infraFromManifest(&m)
		if err != nil {
			return p, err
		}
		p.Location = req.Location
		p.Cloud, p.Account, p.Target, p.Cluster = req.Destination, req.Account, req.Destination, req.Name
		p.Context = infra.infraContext(infra.Targets[0])
	}
	if req.Preset == "sandboxes" {
		return planSandboxes(req, p, &m)
	}
	if notes {
		return planPracticeNotes(req, p, &m)
	}
	if req.Preset == "custom" {
		if req.ChartDir != "" || req.Computers {
			return p, errors.New("OpenWork chart options require the OpenWork preset")
		}
		if (req.Database != "off" && req.Database != "container") || (req.Cache != "off" && req.Cache != "container") || (req.Cache == "off" && req.Database == "off") {
			return p, errors.New("choose MySQL, Redis or both for a custom services chart")
		}
		return finishEnvironmentPlan(p, &m)
	}
	email, err := mail.ParseAddress(req.AdminEmail)
	if err != nil || email.Address != req.AdminEmail || strings.ContainsAny(req.AdminEmail, ",;") {
		return p, errors.New("enter the email of the person who will claim the first administrator account")
	}
	var starterManifest manifest.Manifest
	if err := yaml.UnmarshalStrict(starter.Setup, &starterManifest); err != nil {
		return p, err
	}
	m.Stacks = starterManifest.Stacks
	s := m.Stacks["openwork"]
	s.Inputs["adminEmail"], s.Namespace, s.Target = req.AdminEmail, req.Name, p.Target
	s.Context = ""
	if p.Target == "" {
		s.Context = p.Context
	}
	s.Needs = map[string]chart.StackNeed{}
	for _, need := range []struct{ role, how, ref string }{{"database", req.Database, "OPENWORK_DATABASE_URL"}, {"cache", req.Cache, "OPENWORK_REDIS_URL"}} {
		switch need.how {
		case "off":
			if need.role == "database" {
				return p, errors.New("OpenWork requires a MySQL database")
			}
		case "existing":
			s.Needs[need.role] = chart.StackNeed{Existing: "env:" + need.ref}
		case chart.Managed, chart.Container:
			if need.how == chart.Managed && s.Target == "" {
				return p, errors.New("a managed service needs a cloud target, so choose a cloud, an existing connection or an evaluation container")
			}
			s.Needs[need.role] = chart.StackNeed{Provider: need.how}
		default:
			return p, fmt.Errorf("choose how to supply the %s", need.role)
		}
	}
	if req.Cache == chart.Container {
		s.Values = map[string]any{"redis.allowInsecureInternal": true}
	}
	if req.ChartDir != "" {
		if err := configureRunnerChart(req, &s); err != nil {
			return p, err
		}
		p.Address, p.Computers = req.Address, req.Computers
		if m.Runtime != nil {
			m.Runtime.Ingress = &manifest.Ingress{Certificates: "letsencrypt", Email: req.AdminEmail}
		}
	} else if req.Computers {
		return p, errors.New("choose a compatible OpenWork chart to plan Workbot computers")
	}
	m.Stacks["openwork"] = s
	p.Version = s.Version
	return finishEnvironmentPlan(p, &m)
}

func finishEnvironmentPlan(p environmentPlan, m *manifest.Manifest) (environmentPlan, error) {
	b, err := manifest.Marshal(m)
	if err != nil {
		return p, err
	}
	p.File = filepath.Join(managedInstallationsDir(), m.Installation, manifest.FileName)
	p.YAML = managedNote + string(b)
	_, stack := planRelease(p)
	p.Outline = outlinePlan(p, m, filePlatform(m, stack))
	return p, nil
}

// A local chart supplies its own contract. Read it before offering Workbot
// and leave cluster access, Helm rendering and live permissions to Review.
var gatewayModelAlias = regexp.MustCompile(`^gwm_[0-7][0-9a-hjkmnp-tv-z]{25}_[0-7][0-9a-hjkmnp-tv-z]{25}_[0-7][0-9a-hjkmnp-tv-z]{25}$`)

func configureRunnerChart(req environmentRequest, s *chart.Stack) error {
	dir, err := typedDir(req.ChartDir)
	if err != nil {
		return err
	}
	version, d, err := readOpenWorkChart(dir)
	if err != nil {
		return err
	}
	if !gateway.ValidDomain(req.Address) || net.ParseIP(req.Address) != nil {
		return errors.New("enter the DNS hostname people will use for OpenWork")
	}
	s.Release, s.Version, s.Description, s.Registry.Host = dir, version, "", "ghcr.io"
	s.Inputs["address"] = req.Address
	s.Parts = []string{"gateway"}
	if req.Computers {
		u, err := url.Parse(req.SandboxURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("enter the reachable HTTPS Differently API URL without credentials, a query or a fragment")
		}
		if !gatewayModelAlias.MatchString(req.Model) || !strings.HasPrefix(req.Organization, "org_") || req.Template == "" {
			return errors.New("enter the gateway model alias, OpenWork organization ID and Differently template, or add computers after first sign-in")
		}
		if !slices.Contains([]string{"anthropic", "openai", "openai-responses"}, req.Protocol) {
			return errors.New("choose the protocol of the connected gateway model")
		}
		s.Parts = []string{"computers"}
		s.Inputs["runnerModel"], s.Inputs["runnerModelProtocol"], s.Inputs["openworkOrganization"] = req.Model, req.Protocol, req.Organization
		s.Needs["sandboxes"] = chart.StackNeed{Organization: "openwork", Project: "workbot", Template: req.Template, URL: req.SandboxURL}
	}
	if problems := d.Plan("openwork", *s, platform.Cluster).Problems; len(problems) > 0 {
		return errors.New(strings.Join(problems, ". "))
	}
	return nil
}

// Read the chart metadata and contract within the directory the operator chose.
func readOpenWorkChart(dir string) (string, *chart.Description, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", nil, errors.New("choose the unpacked OpenWork chart folder containing Chart.yaml and stack.yaml")
	}
	defer root.Close()
	data, err := root.ReadFile("Chart.yaml")
	if err != nil {
		return "", nil, errors.New("choose the unpacked OpenWork chart folder containing Chart.yaml and stack.yaml")
	}
	var meta struct{ Name, Version string }
	if yaml.Unmarshal(data, &meta) != nil || meta.Name != "openwork-ee" || !openWorkVersion.MatchString(meta.Version) {
		return "", nil, errors.New("choose an openwork-ee chart with an exact release version in Chart.yaml")
	}
	description, err := root.ReadFile("stack.yaml")
	d := validDescription(description, meta.Version)
	if err != nil || d == nil || d.Release != "openwork" || d.Parts["computers"].Needs["sandboxes"].Type != "sandboxes" {
		return "", nil, errors.New("this chart needs a compatible stack.yaml with the computers part and a sandboxes need. Choose a compatible chart or use the published Den release")
	}
	return meta.Version, d, nil
}

// publishedOpenWorkChart says the stack deploys a published OpenWork release
// with the stack.yaml that release carries, rather than one beside the file.
func publishedOpenWorkChart(s chart.Stack) bool {
	return s.Release == openWorkChart && s.Description == "" && openWorkVersion.MatchString(s.Version)
}

// pulledOpenWorkDescription is the description inside a published release
// that diff or apply has already pulled into the cache; nil before that, or
// when the pulled chart is not that release or carries no compatible one.
func pulledOpenWorkDescription(file string, s chart.Stack) *chart.Description {
	_, into, err := stackChartCache(file, "openwork", s)
	if err != nil {
		return nil
	}
	dir := pulledChart(into)
	if dir == "" {
		return nil
	}
	version, d, err := readOpenWorkChart(dir)
	if err != nil || version != s.Version {
		return nil
	}
	return d
}

var errEnvironmentExists = errors.New("an installation folder already exists")

// Reserve a new directory exclusively. Publish the root manifest last so a
// reader never opens an installation with its description missing.
func (a *localConsole) saveEnvironment(p environmentPlan) error {
	if a.setupFile != "" {
		return errors.New("this console is pinned to a setup file. Open a console without -f to save a new environment, or continue in Applications with the pinned file")
	}
	if err := os.MkdirAll(managedInstallationsDir(), 0700); err != nil {
		return err
	}
	dir := filepath.Dir(p.File)
	if err := os.Mkdir(dir, 0700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w at %s. Open it in Installation or choose another environment name", errEnvironmentExists, dir)
		}
		return err
	}
	description := filepath.Join(dir, "stack.yaml")
	if p.Preset == "custom" {
		if err := writeEnvironmentServices(dir, p); err != nil {
			_ = os.RemoveAll(dir)
			return err
		}
	} else if p.Address == "" && p.Preset == "openwork" {
		if err := os.WriteFile(description, starter.Description, 0600); err != nil {
			_ = os.Remove(description)
			_ = os.Remove(dir)
			return err
		}
	} else if p.Preset == practiceNotesPreset {
		// The example chart, beside the plan that names its folder.
		if err := writePracticeNotes(dir); err != nil {
			_ = os.RemoveAll(dir)
			return err
		}
	}
	if err := os.WriteFile(p.File, []byte(p.YAML), 0600); err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	if p.project != nil {
		data, err := json.Marshal(p.project)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, environmentProjectFile), data, 0600)
		}
		if err != nil {
			_ = os.RemoveAll(dir)
			return err
		}
	}
	inst, err := newInstallation(p.File, "init")
	if err != nil {
		return err
	}
	if err := rememberSetupFile(inst.File, ""); err != nil {
		return fmt.Errorf("saved %s but could not remember it: %w. Open the file from Installation", p.File, err)
	}
	a.setInstallation(inst)
	return nil
}

func environmentContexts(ctx context.Context) []string {
	if _, err := toolLook("kubectl"); err != nil {
		return nil
	}
	names, err := toolRun(ctx, "kubectl", "config", "get-contexts", "-o", "name")
	if err != nil || strings.TrimSpace(names) == "" {
		return nil
	}
	return strings.Split(strings.TrimSpace(names), "\n")
}

// Recognize the saved starter even in a fresh browser session. The live file
// supplies the destination, including edits made after the first save.
func savedEnvironment(file string) *environmentPlan {
	if file == "" {
		return nil
	}
	m, err := manifest.Load(file)
	if err != nil {
		return nil
	}
	s, ok := m.Stacks["openwork"]
	if !ok {
		if p := readSandboxPlan(file, m); p != nil {
			return p
		}
		if p := readPracticeNotes(file, m); p != nil {
			return p
		}
		return readEnvironmentServices(file, m)
	}
	supply := func(role string) string {
		need, ok := s.Needs[role]
		if !ok {
			return "off"
		}
		if need.Existing != "" {
			return "existing"
		}
		return need.Provider
	}
	p := environmentPlan{Preset: "openwork", Database: supply("database"), Cache: supply("cache"), File: file, Context: s.Context, Namespace: s.Namespace, Version: s.Version, Target: s.Target}
	switch {
	case s.Description == "./stack.yaml" && s.Release == "oci://ghcr.io/different-ai/charts/openwork-ee":
		desc, err := os.ReadFile(filepath.Join(filepath.Dir(manifest.RootFile(file)), "stack.yaml"))
		if err != nil || !bytes.Equal(desc, starter.Description) {
			return nil
		}
	case filepath.IsAbs(s.Release) && s.Description == "" && gateway.ValidDomain(s.Inputs["address"]):
		version, _, err := readOpenWorkChart(s.Release)
		if err != nil || version != s.Version {
			return nil
		}
		p.Address, p.Computers = s.Inputs["address"], slices.Contains(s.Parts, "computers")
	case publishedOpenWorkChart(s) && gateway.ValidDomain(s.Inputs["address"]):
		p.Address, p.Computers = s.Inputs["address"], slices.Contains(s.Parts, "computers")
	default:
		return nil
	}
	if p.Namespace == "" {
		p.Namespace = "openwork"
	}
	return planOnTarget(p, m, s)
}

// planOnTarget fills where a saved plan's stack runs: its target's cloud and
// cluster, or the kubectl context it names. nil when it names neither.
func planOnTarget(p environmentPlan, m *manifest.Manifest, s chart.Stack) *environmentPlan {
	if s.Target != "" {
		f, err := infraFromManifest(m)
		if err != nil {
			return nil
		}
		for _, t := range f.Targets {
			if t.Name == s.Target {
				p.Cluster = f.Cluster.Name
				p.Cloud, p.Location = t.Cloud, t.Location
				p.Account = t.Account
				p.Context = f.infraContext(t)
				break
			}
		}
	}
	if p.Context == "" {
		return nil
	}
	return &p
}

func (a *localConsole) reviewEnvironmentCloud(w http.ResponseWriter, r *http.Request) {
	var req struct {
		File   string
		Target string
	}
	if !decodeLocalBody(w, r, &req) {
		return
	}
	file, _ := a.currentSetupFile()
	if file == "" || req.File != file {
		refuseJSON(w, 409, "the open installation changed. Return to project setup and select the intended file")
		return
	}
	f, source, err := loadInfra(file, io.Discard)
	if err != nil {
		refuseJSON(w, 400, err.Error())
		return
	}
	if req.Target == "" {
		refuseJSON(w, 400, "choose one cloud target")
		return
	}
	plan, err := planInfra(r.Context(), f, req.Target)
	if err != nil {
		refuseJSON(w, 400, err.Error())
		return
	}
	dir, err := infraRenderDir(file)
	if err != nil {
		refuseJSON(w, 400, err.Error())
		return
	}
	unlock, err := tfrun.LockDir(r.Context(), dir)
	if err != nil {
		refuseJSON(w, 409, err.Error())
		return
	}
	defer unlock()
	plan = planInfraFiles(r.Context(), f, plan, infraFilesOptions{Dir: dir, Source: source})
	var out bytes.Buffer
	writeInfraPlan(&out, plan)
	result := map[string]any{"review": out.String()}
	if len(plan.Targets) == 1 {
		result["problem"] = plan.Targets[0].Problem
		result["actions"] = len(plan.Targets[0].Actions)
	}
	writeLocalJSON(w, result)
}

// A distribution can place a matching unpacked chart beside the CLI. Offer
// it as an editable path only when the operator selects the compatible chart.
func adjacentOpenWorkChart() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	dir := filepath.Join(filepath.Dir(resolved(exe)), "openwork-ee")
	if info, err := os.Stat(filepath.Join(dir, "stack.yaml")); err == nil && info.Mode().IsRegular() {
		return dir
	}
	return ""
}

func (a *localConsole) environmentRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /local/projects/{id}/environments", func(w http.ResponseWriter, r *http.Request) {
		project, err := a.environmentProject(r.Context(), r.PathValue("id"), r.URL.Query().Get("installation"))
		if err != nil {
			refuseJSON(w, 403, err.Error())
			return
		}
		a.applyMu.Lock()
		defer a.applyMu.Unlock()
		items, err := projectEnvironments(project)
		if err != nil {
			refuseJSON(w, 500, "Could not read saved environment plans.")
			return
		}
		writeLocalJSON(w, items)
	})
	mux.HandleFunc("GET /local/provider/setup", func(w http.ResponseWriter, r *http.Request) {
		provider := r.URL.Query().Get("provider")
		switch provider {
		case "azure", "gcp":
			http.Redirect(w, r, "/providers/setup?cloud="+provider, http.StatusSeeOther)
		case "aws", "context":
			http.Redirect(w, r, "/projects/new?provider="+provider, http.StatusSeeOther)
		case "opensandbox", "daytona", "freestyle":
			http.Redirect(w, r, "/providers/setup?provider="+provider, http.StatusSeeOther)
		default:
			refuseJSON(w, 400, "choose a provider or cluster")
		}
	})
	mux.HandleFunc("POST /local/environment/review-services", a.reviewOrDeployServices)
	mux.HandleFunc("POST /local/environment/deploy-services", a.reviewOrDeployServices)
	mux.HandleFunc("GET /local/environment/cluster-status", a.clusterStatus)
	mux.HandleFunc("GET /local/environment/dns-status", a.dnsStatus)
	mux.HandleFunc("POST /local/environment/estimate", a.saveComponentEstimate)
	mux.HandleFunc("GET /local/environment/inventory", func(w http.ResponseWriter, r *http.Request) {
		v, err := a.environmentInventory()
		if err != nil {
			refuseJSON(w, 409, "The open setup file could not be read.")
			return
		}
		writeLocalJSON(w, v)
	})
	mux.HandleFunc("GET /local/environment/service-status", a.serviceStatus)
	mux.HandleFunc("POST /local/environment/cloud-review", a.reviewEnvironmentCloud)
	mux.HandleFunc("GET /local/environment", func(w http.ResponseWriter, r *http.Request) {
		tools := map[string]bool{}
		for _, name := range []string{"kubectl", "helm", "tofu", "terraform", "az", "aws", "gcloud"} {
			_, err := toolLook(name)
			tools[name] = err == nil
		}
		refs := map[string]bool{}
		for _, name := range []string{"OPENWORK_REGISTRY_USERNAME", "OPENWORK_REGISTRY_TOKEN", "OPENWORK_DATABASE_URL", "OPENWORK_REDIS_URL"} {
			refs[name] = os.Getenv(name) != ""
		}
		file, _ := a.currentSetupFile()
		writeLocalJSON(w, map[string]any{"contexts": environmentContexts(r.Context()), "tools": tools, "references": refs, "file": file, "pinned": a.setupFile, "saved": describeSaved(file), "chartDir": adjacentOpenWorkChart()})
	})
	mux.HandleFunc("GET /local/environment/access", func(w http.ResponseWriter, r *http.Request) {
		cloud, account := r.URL.Query().Get("cloud"), r.URL.Query().Get("account")
		if cloud == "aws" && account == "" {
			writeLocalJSON(w, awsSignedInAccount(r.Context()))
			return
		}
		if (cloud != "azure" && cloud != "gcp") || (account != "" && !installNamePart.MatchString(account)) {
			refuseJSON(w, 400, "choose a Google Cloud project or Azure subscription")
			return
		}
		writeLocalJSON(w, installCloudHost(r.Context(), cloud, installCloudSelection{Platform: cloud, Account: account}))
	})
	for _, action := range []string{"preview", "save"} {
		mux.HandleFunc("POST /local/environment/"+action, func(w http.ResponseWriter, r *http.Request) {
			var req environmentRequest
			if !decodeLocalBody(w, r, &req) {
				return
			}
			p, err := planEnvironment(req)
			if err != nil {
				refuseJSON(w, 400, err.Error())
				return
			}
			if req.ProjectID != "" || req.Installation != "" {
				project, err := a.environmentProject(r.Context(), req.ProjectID, req.Installation)
				if err != nil {
					refuseJSON(w, 403, err.Error())
					return
				}
				p.project = &project
				// A project has one environment. Another place is another project.
				if have, err := projectEnvironments(project); err == nil && len(have) > 0 && action == "save" {
					writeLocalStatus(w, http.StatusConflict, map[string]string{"problem": "This project already has its environment, " + have[0].Name +
						". A second region or a staging copy is a project of its own. Start a new project for it."})
					return
				}
			}
			if action == "save" {
				a.applyMu.Lock()
				defer a.applyMu.Unlock()
				if err := a.saveEnvironment(p); err != nil {
					if errors.Is(err, errEnvironmentExists) {
						writeLocalStatus(w, http.StatusConflict, map[string]string{"problem": err.Error(), "field": "name"})
						return
					}
					refuseJSON(w, 409, err.Error())
					return
				}
				p.Project = p.project
			}
			writeLocalJSON(w, p)
		})
	}
}

// awsSignedInAccount is the account the aws CLI is signed in to, so a plan
// can name it without the person looking it up. AWS has one account per
// sign-in, so there is no list to choose from.
func awsSignedInAccount(ctx context.Context) installHost {
	host := installHost{Platform: "aws", Targets: []installTarget{}}
	if _, err := toolLook("aws"); err != nil {
		return host
	}
	host.Installed = true
	out, err := toolRun(ctx, "aws", "sts", "get-caller-identity", "--query", "Account", "--output", "text", "--no-cli-pager")
	if account := strings.TrimSpace(out); err == nil && installNamePart.MatchString(account) {
		host.SignedIn, host.Account = true, account
	}
	return host
}
