package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/gateway"
)

const openWorkChart = "oci://ghcr.io/different-ai/charts/openwork-ee"
const openWorkRelease = "openwork-ee"

var openWorkVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9]+([.-][A-Za-z0-9]+)*)?$`)
var kubeLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

type openWorkRequest struct {
	PlanID       string `json:"planId"`
	Version      string `json:"version"`
	WebHost      string `json:"webHost"`
	APIHost      string `json:"apiHost"`
	AdminEmail   string `json:"adminEmail"`
	Namespace    string `json:"namespace"`
	Secrets      string `json:"secrets"`
	IngressClass string `json:"ingressClass"`
	TLSSecret    string `json:"tlsSecret"`
}

type openWorkJob struct {
	Status     string          `json:"status"`
	Error      string          `json:"error,omitempty"`
	Request    openWorkRequest `json:"-"`
	SetupURL   string          `json:"setupURL,omitempty"`
	InstallURL string          `json:"installURL,omitempty"`
}

func (o openWorkRequest) validate(p installRequest) error {
	if p.Context == "" || (p.Cloud != "gcp" && p.Cloud != "azure") {
		return fmt.Errorf("deploy OpenWork from a ready Google Cloud or Azure Kubernetes installation")
	}
	if !openWorkVersion.MatchString(o.Version) || len(o.Version) > 80 {
		return fmt.Errorf("enter an exact OpenWork chart and image version, such as 0.17.1")
	}
	for _, host := range []string{o.WebHost, o.APIHost} {
		if !gateway.ValidDomain(host) || net.ParseIP(host) != nil {
			return fmt.Errorf("enter DNS hostnames for OpenWork web and API")
		}
		if host == p.IngressHost || host == p.WorkerDomain {
			return fmt.Errorf("give OpenWork its own DNS hostnames")
		}
	}
	if o.WebHost == o.APIHost {
		return fmt.Errorf("enter separate hostnames for OpenWork web and API")
	}
	email, err := mail.ParseAddress(o.AdminEmail)
	if err != nil || email.Address != o.AdminEmail || strings.ContainsAny(o.AdminEmail, ",;") {
		return fmt.Errorf("enter one administrator email address")
	}
	for _, v := range []string{o.Namespace, o.Secrets, o.IngressClass, o.TLSSecret} {
		if !kubeLabel.MatchString(v) {
			return fmt.Errorf("enter valid Kubernetes names for the namespace, Secrets and ingress class")
		}
	}
	if o.Namespace == p.Name || o.Secrets == o.TLSSecret {
		return fmt.Errorf("use a separate namespace for OpenWork and separate credentials and TLS Secrets")
	}
	return nil
}

func (o openWorkRequest) values() ([]byte, error) {
	web, api := "https://"+o.WebHost, "https://"+o.APIHost
	return json.Marshal(map[string]any{
		"image":  map[string]string{"tag": o.Version},
		"secret": map[string]any{"create": false, "existingSecret": o.Secrets},
		"config": map[string]any{
			"tenancy": map[string]string{"mode": "single_org", "ownerEmails": o.AdminEmail, "allowPublicSignup": "false"},
			"public": map[string]string{
				"webOrigin": web, "apiOrigin": api, "mcpResourceUrl": api + "/mcp",
				"mcpClaimNamespace": web, "corsOrigins": web + "," + api, "betterAuthTrustedOrigins": web,
				"webAppHosts": o.WebHost, "bootstrapAdminEmails": o.AdminEmail, "authCallbackUrl": web,
				"automationsEnabled": "false", "automationsRuntimeEnabled": "false",
			},
			"provisioner": map[string]string{"mode": "stub"},
		},
		"inference":  map[string]bool{"enabled": false},
		"migrations": map[string]bool{"enabled": true, "hook": true},
		"ingress": map[string]any{
			"enabled": true, "className": o.IngressClass,
			"web": map[string]string{"host": o.WebHost}, "api": map[string]any{"enabled": true, "host": o.APIHost},
			"tls": []map[string]any{{"secretName": o.TLSSecret, "hosts": []string{o.WebHost, o.APIHost}}},
		},
	})
}

func deployOpenWork(ctx context.Context, p installRequest, o openWorkRequest) error {
	host := installCloudHost(ctx, p.Cloud, p.cloudSelection())
	if !host.matches(p) || !slices.ContainsFunc(host.Targets, func(t installTarget) bool {
		return t.Context == p.Context && t.Region == p.Region
	}) {
		return fmt.Errorf("the reviewed Kubernetes context is unavailable in the selected cloud account")
	}
	kube := func(resource ...string) ([]byte, error) {
		return runInstallCommand(ctx, nil, "kubectl", append([]string{"--context", p.Context, "--namespace", o.Namespace, "get"}, resource...)...)
	}
	if _, err := kube("ingressclass", o.IngressClass, "-o", "name"); err != nil {
		return fmt.Errorf("check that ingress class %s exists and is readable", o.IngressClass)
	}
	// Print only whether the expected keys are present. No credential bytes leave kubectl's template.
	const credentialKeys = `{{if and .data.DATABASE_URL .data.BETTER_AUTH_SECRET .data.DEN_DB_ENCRYPTION_KEY .data.DEN_INITIAL_ADMIN_BOOTSTRAP_CODE}}ok{{end}}`
	got, err := kube("secret", o.Secrets, "-o", "go-template="+credentialKeys)
	if err != nil || string(got) != "ok" {
		return fmt.Errorf("check that Secret %s/%s exists and contains DATABASE_URL, BETTER_AUTH_SECRET, DEN_DB_ENCRYPTION_KEY and DEN_INITIAL_ADMIN_BOOTSTRAP_CODE", o.Namespace, o.Secrets)
	}
	const tlsKeys = `{{if and (eq .type "kubernetes.io/tls") (index .data "tls.crt") (index .data "tls.key")}}ok{{end}}`
	got, err = kube("secret", o.TLSSecret, "-o", "go-template="+tlsKeys)
	if err != nil || string(got) != "ok" {
		return fmt.Errorf("check that Secret %s/%s contains a TLS certificate and key for both OpenWork hostnames", o.Namespace, o.TLSSecret)
	}
	values, err := o.values()
	if err != nil {
		return err
	}
	// Install a new release only. Helm's wait includes the migration Job.
	output, err := runInstallCommand(ctx, values, "helm", "install", openWorkRelease, openWorkChart,
		"--version", o.Version, "--kube-context", p.Context, "--namespace", o.Namespace,
		"--values", "-", "--wait", "--wait-for-jobs", "--timeout", "15m")
	if err != nil {
		// Helm and Kubernetes output can include deployment details. The operator can inspect it locally.
		if strings.Contains(string(output), "ghcr.io") && strings.Contains(string(output), "403") {
			return fmt.Errorf("GHCR denied access to the OpenWork chart. Check its release version and sign in to GHCR through Helm with package read access")
		}
		return fmt.Errorf("Helm could not install OpenWork in %s on %s. Check helm status %s and the migration Job in that namespace. To retry a failed release, resolve the error and remove the failed Helm release first", o.Namespace, p.Context, openWorkRelease)
	}
	return nil
}

func (s *installWizardSession) openWorkRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /local/install/openwork/deploy", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Install  installRequest  `json:"install"`
			OpenWork openWorkRequest `json:"openwork"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) {
			installReply(w, 400, fmt.Errorf("invalid OpenWork deployment request"))
			return
		}
		o := input.OpenWork
		plan, err := makeInstallPlan(input.Install)
		if err != nil || plan.ID != o.PlanID {
			installReply(w, 409, fmt.Errorf("the Differently installation changed. Review and deploy that plan first"))
			return
		}
		if err := o.validate(plan.Request); err != nil {
			installReply(w, 422, err)
			return
		}
		s.mu.Lock()
		if s.job.PlanID != plan.ID || s.job.Status != "ready" {
			s.mu.Unlock()
			installReply(w, 409, fmt.Errorf("finish deploying Differently before installing OpenWork"))
			return
		}
		if s.openWork.Status == "running" || s.openWork.Status == "installed" {
			s.mu.Unlock()
			installReply(w, 409, fmt.Errorf("an OpenWork deployment has already started in this session"))
			return
		}
		s.openWork = openWorkJob{Status: "running", Request: o}
		s.mu.Unlock()
		go func() {
			ctx, cancel := context.WithTimeout(s.ctx, 22*time.Minute)
			defer cancel()
			err := deployOpenWork(ctx, plan.Request, o)
			s.mu.Lock()
			defer s.mu.Unlock()
			s.openWork.Status = "installed"
			if err != nil {
				s.openWork.Status, s.openWork.Error = "failed", err.Error()
			}
		}()
		writeLocalJSON(w, map[string]bool{"started": true})
	})
	mux.HandleFunc("GET /local/install/openwork/job", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		job := s.openWork
		s.mu.Unlock()
		if sID := r.URL.Query().Get("planId"); sID == "" || sID != job.Request.PlanID {
			installReply(w, 404, fmt.Errorf("no OpenWork deployment for this plan"))
			return
		}
		if job.Status == "installed" && r.URL.Query().Get("verify") == "true" {
			err := checkOpenWorkSetup(r.Context(), &job, probeOpenWork)
			if err != nil {
				job.Error = err.Error()
			}
		}
		writeLocalJSON(w, job)
	})
}

func probeOpenWork(ctx context.Context, host, path string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+path, nil)
	if err != nil {
		return nil, err
	}
	transport := publicInstallTransport(host)
	defer transport.CloseIdleConnections()
	client := http.Client{Timeout: 6 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	res, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("waiting for HTTPS on %s. Check DNS, ingress and TLS, then try again", host)
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		return nil, fmt.Errorf("%s%s returned HTTP %d", host, path, res.StatusCode)
	}
	defer res.Body.Close()
	if path == "/setup" {
		return nil, nil
	}
	return io.ReadAll(io.LimitReader(res.Body, 4096))
}

func checkOpenWorkSetup(ctx context.Context, job *openWorkJob, probe func(context.Context, string, string) ([]byte, error)) error {
	web, api := job.Request.WebHost, job.Request.APIHost
	body, err := probe(ctx, api, "/v1/auth/bootstrap/status")
	if err != nil {
		return err
	}
	var bootstrap struct{ Status string }
	if json.Unmarshal(body, &bootstrap) != nil ||
		(bootstrap.Status != "available" && bootstrap.Status != "complete") {
		return fmt.Errorf("OpenWork's administrator setup is unavailable. Check the Den API chart version, owner email, and setup Secret")
	}
	_, err = probe(ctx, web, "/setup")
	if err != nil {
		return err
	}
	job.InstallURL = "https://" + web + "/install"
	if bootstrap.Status == "available" {
		job.SetupURL = "https://" + web + "/setup"
	}
	return nil
}
