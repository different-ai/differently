package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"strings"

	"github.com/different-ai/differently/examples/stacks/openwork/install/local"
	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"sigs.k8s.io/yaml"
)

type environmentRequest struct {
	Name        string `json:"name"`
	Destination string `json:"destination"`
	Context     string `json:"context"`
	Account     string `json:"account"`
	Location    string `json:"location"`
	AdminEmail  string `json:"adminEmail"`
	Database    string `json:"database"`
	Cache       string `json:"cache"`
}

type environmentPlan struct {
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
		return p, errors.New("use 2–40 lowercase letters, digits or hyphens for the environment name, starting with a letter and ending with a letter or digit")
	}
	email, err := mail.ParseAddress(req.AdminEmail)
	if err != nil || email.Address != req.AdminEmail || strings.ContainsAny(req.AdminEmail, ",;") {
		return p, errors.New("enter the email of the person who will claim the first administrator account")
	}
	var m manifest.Manifest
	if err := yaml.UnmarshalStrict(starter.Setup, &m); err != nil {
		return p, err
	}
	m.Installation = req.Name
	s := m.Stacks["openwork"]
	s.Inputs["adminEmail"] = req.AdminEmail
	s.Namespace = req.Name
	s.Needs = map[string]chart.StackNeed{}
	if req.Destination == "context" {
		if req.Context == "" || strings.HasPrefix(req.Context, "-") || strings.ContainsAny(req.Context, "\r\n\x00") {
			return p, errors.New("choose a kubectl context or enter the name you will connect before deploying")
		}
		s.Context = req.Context
		p.Context = req.Context
	} else {
		m.Cluster = &manifest.Cluster{Name: req.Name, Nodes: &manifest.Nodes{Size: "standard", Count: 2}}
		m.Runtime = &manifest.Runtime{OpenSandbox: true}
		m.Targets = map[string]manifest.Target{req.Destination: {Cloud: req.Destination, Account: req.Account, Location: req.Location}}
		infra, err := infraFromManifest(&m)
		if err != nil {
			return p, err
		}
		p.Cloud, p.Account = req.Destination, req.Account
		p.Context = infra.infraContext(infra.Targets[0])
		s.Context, s.Target = "", req.Destination
	}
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
				return p, errors.New("a managed service needs a cloud target; choose a cloud, an existing connection or an evaluation container")
			}
			s.Needs[need.role] = chart.StackNeed{Provider: need.how}
		default:
			return p, fmt.Errorf("choose how to supply the %s", need.role)
		}
	}
	if req.Cache == chart.Container {
		s.Values = map[string]any{"redis.allowInsecureInternal": true}
	}
	m.Stacks["openwork"] = s
	b, err := manifest.Marshal(&m)
	if err != nil {
		return p, err
	}
	p.File = filepath.Join(managedInstallationsDir(), req.Name, manifest.FileName)
	p.YAML, p.Version, p.Namespace = managedNote+string(b), s.Version, s.Namespace
	return p, nil
}

// Reserve a new directory exclusively. Publish the root manifest last so a
// reader never opens an installation with its description missing.
func (a *localConsole) saveEnvironment(p environmentPlan) error {
	if a.setupFile != "" {
		return errors.New("this console is pinned to a setup file. Open a console without -f to save a new environment, or continue in Stacks with the pinned file")
	}
	if err := os.MkdirAll(managedInstallationsDir(), 0700); err != nil {
		return err
	}
	dir := filepath.Dir(p.File)
	if err := os.Mkdir(dir, 0700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("an installation folder already exists at %s. Open it in Installation or choose another environment name", dir)
		}
		return err
	}
	description := filepath.Join(dir, "stack.yaml")
	if err := os.WriteFile(description, starter.Description, 0600); err != nil {
		_ = os.Remove(description)
		_ = os.Remove(dir)
		return err
	}
	if err := os.WriteFile(p.File, []byte(p.YAML), 0600); err != nil {
		_ = os.Remove(p.File)
		_ = os.Remove(description)
		_ = os.Remove(dir)
		return err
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

func (a *localConsole) environmentRoutes(mux *http.ServeMux) {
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
		writeLocalJSON(w, map[string]any{"contexts": environmentContexts(r.Context()), "tools": tools, "references": refs, "file": file, "pinned": a.setupFile})
	})
	mux.HandleFunc("GET /local/environment/access", func(w http.ResponseWriter, r *http.Request) {
		cloud, account := r.URL.Query().Get("cloud"), r.URL.Query().Get("account")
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
			if action == "save" {
				a.applyMu.Lock()
				defer a.applyMu.Unlock()
				if err := a.saveEnvironment(p); err != nil {
					refuseJSON(w, 409, err.Error())
					return
				}
			}
			writeLocalJSON(w, p)
		})
	}
}
