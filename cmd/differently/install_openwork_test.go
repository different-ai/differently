package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func openWorkExample() openWorkRequest {
	return openWorkRequest{
		Version: "0.17.1", WebHost: "openwork.example.test", APIHost: "api.openwork.example.test",
		AdminEmail: "admin@example.test", Namespace: "openwork-ee", Secrets: "openwork-credentials",
		IngressClass: "public-ingress", TLSSecret: "openwork-tls", Publish: true,
	}
}

func TestDeployOpenWorkWaitsForHelmAndUsesTheSelectedCloud(t *testing.T) {
	installFixture(t)
	saved := runInstallCommand
	t.Cleanup(func() { runInstallCommand = saved })
	for _, cloud := range []string{"gcp", "azure"} {
		t.Run(cloud, func(t *testing.T) {
			p := wizardExample(cloud, "opensandbox")
			o := openWorkExample()
			o.ImagePullSecret = "openwork-registry"
			var helmCalls int
			registryReady := false
			secretsReady := false
			runInstallCommand = func(_ context.Context, input []byte, tool string, args ...string) ([]byte, error) {
				argsText := strings.Join(args, " ")
				switch tool {
				case "kubectl":
					if !strings.Contains(argsText, "--context "+p.Context+" --namespace "+o.Namespace) {
						t.Fatalf("unexpected kubectl target %v", args)
					}
					switch {
					case strings.Contains(argsText, "get secret openwork-registry") && !registryReady:
						return nil, nil
					case strings.Contains(argsText, "get ingressclass "+o.IngressClass):
						return nil, nil
					case strings.Contains(argsText, "get secret "+o.Secrets) && !secretsReady:
						return []byte("synthetic secret output"), errors.New("unreadable")
					default:
						return []byte("ok"), nil
					}
				case "helm":
					helmCalls++
					if !strings.Contains(argsText, "install "+openWorkRelease+" "+openWorkChart+" --version "+o.Version) ||
						!strings.Contains(argsText, "--kube-context "+p.Context+" --namespace "+o.Namespace) ||
						!strings.Contains(argsText, "--values - --wait --wait-for-jobs") {
						t.Fatalf("unexpected Helm invocation %v", args)
					}
					for _, required := range []string{`"imagePullSecrets":[{"name":"openwork-registry"}]`, `"allowPublicSignup":"false"`, `"create":false`, `"existingSecret":"openwork-credentials"`, `"webOrigin":"https://openwork.example.test"`, `"className":"public-ingress"`} {
						if !bytes.Contains(input, []byte(required)) {
							t.Errorf("values missing %s", required)
						}
					}
					return nil, nil
				default:
					t.Fatalf("unexpected tool %s", tool)
					return nil, nil
				}
			}
			if err := deployOpenWork(t.Context(), p, o); err == nil || strings.Contains(err.Error(), "synthetic") || helmCalls != 0 {
				t.Fatalf("missing Secret: %v / %d Helm calls", err, helmCalls)
			}
			secretsReady = true
			if err := deployOpenWork(t.Context(), p, o); err == nil || !strings.Contains(err.Error(), "openwork-registry") || helmCalls != 0 {
				t.Fatalf("missing registry Secret: %v / %d Helm calls", err, helmCalls)
			}
			registryReady = true
			if err := deployOpenWork(t.Context(), p, o); err != nil || helmCalls != 1 {
				t.Fatalf("deployment: %v / %d Helm calls", err, helmCalls)
			}
			p.Context = "different-cluster"
			if err := deployOpenWork(t.Context(), p, o); err == nil || helmCalls != 1 {
				t.Fatalf("unreviewed target: %v / %d Helm calls", err, helmCalls)
			}
		})
	}
}

func TestOpenWorkInstallNeedsReadyPlanAndAnExplicitDeployRequest(t *testing.T) {
	p, err := makeInstallPlan(wizardExample("azure", "opensandbox"))
	if err != nil {
		t.Fatal(err)
	}
	o := openWorkExample()
	o.PlanID = p.ID
	payload, err := json.Marshal(map[string]any{"install": p.Request, "openwork": o})
	if err != nil {
		t.Fatal(err)
	}
	wizard := installWizardSession{ctx: t.Context(), job: installJob{PlanID: p.ID, Status: "running"}}
	router := http.NewServeMux()
	wizard.openWorkRoutes(router)
	request := httptest.NewRequest("POST", "/local/install/openwork/deploy", bytes.NewReader(payload))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusConflict || wizard.openWork.Status != "" {
		t.Fatalf("deploy before ready: %d %s", response.Code, response.Body.String())
	}

	o.WebHost = "127.0.0.1"
	if err := o.validate(p.Request); err == nil {
		t.Fatal("accepted an IP for the public host")
	}
	o = openWorkExample()
	o.Namespace = p.Request.Name
	if err := o.validate(p.Request); err == nil {
		t.Fatal("accepted the Differently namespace")
	}
}

func TestOpenWorkImagePullSecretName(t *testing.T) {
	p := wizardExample("gcp", "opensandbox")
	for _, name := range []string{"", "registry.openwork", "not/a/name", "--token", strings.Repeat("a", 254)} {
		o := openWorkExample()
		o.ImagePullSecret = name
		wantValid := name == "" || name == "registry.openwork"
		if err := o.validate(p); (err == nil) != wantValid {
			t.Errorf("image pull Secret %q: validation returned %v", name, err)
		}
	}
}

func TestCheckOpenWorkSetupOnlySharesVerifiedLinks(t *testing.T) {
	for _, test := range []struct {
		name, apiStatus string
		webError        error
		wantSetup       bool
		wantInstall     bool
	}{
		{name: "first run", apiStatus: "available", wantSetup: true, wantInstall: true},
		{name: "already complete", apiStatus: "complete", wantInstall: true},
		{name: "bootstrap disabled", apiStatus: "unavailable"},
		{name: "web DNS pending", apiStatus: "available", webError: errors.New("waiting for HTTPS")},
	} {
		t.Run(test.name, func(t *testing.T) {
			o := openWorkExample()
			job := openWorkJob{Request: o}
			err := checkOpenWorkSetup(t.Context(), &job, func(_ context.Context, host, path string) ([]byte, error) {
				switch host + path {
				case o.APIHost + "/v1/auth/bootstrap/status":
					return []byte(`{"status":"` + test.apiStatus + `"}`), nil
				case o.WebHost + "/setup":
					return nil, test.webError
				default:
					t.Fatalf("unexpected probe of %s%s", host, path)
					return nil, nil
				}
			})
			if (err == nil) != test.wantInstall ||
				(job.InstallURL == "https://"+o.WebHost+"/install") != test.wantInstall ||
				(job.SetupURL == "https://"+o.WebHost+"/setup") != test.wantSetup {
				t.Fatalf("URL handoff: setup %q install %q error %v", job.SetupURL, job.InstallURL, err)
			}
		})
	}
}

func TestOpenWorkDefaultPlanUsesOnlyLoopbackAndVerifiedCORS(t *testing.T) {
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/setup" {
			t.Errorf("unexpected web path %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer web.Close()
	denAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/auth/bootstrap/status" || r.Header.Get("Origin") != web.URL {
			t.Errorf("unexpected Den API bootstrap request")
		}
		w.Header().Set("Access-Control-Allow-Origin", web.URL)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		_, _ = w.Write([]byte(`{"status":"available"}`))
	}))
	defer denAPI.Close()
	request := openWorkExample()
	request.Publish = false
	request.WebHost, request.APIHost, request.IngressClass, request.TLSSecret = "", "", "", ""
	for i, target := range []string{web.URL, denAPI.URL} {
		parsed, _ := url.Parse(target)
		port, _ := strconv.Atoi(parsed.Port())
		if i == 0 {
			request.LocalWebPort = port
		} else {
			request.LocalAPIPort = port
		}
	}
	if err := request.validate(wizardExample("gcp", "opensandbox")); err != nil {
		t.Fatal(err)
	}
	values, err := request.values()
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		`"ingress":{"enabled":false}`,
		`"webOrigin":"` + web.URL + `"`,
		`"apiOrigin":"` + denAPI.URL + `"`,
		`"corsOrigins":"` + web.URL + `,` + denAPI.URL + `"`,
		`"betterAuthTrustedOrigins":"` + web.URL + `"`,
		`"bootstrapAdminEmails":"admin@example.test"`,
	} {
		if !bytes.Contains(values, []byte(expected)) {
			t.Errorf("missing local value %s", expected)
		}
	}
	job := openWorkJob{Request: request, Local: true}
	if err := checkOpenWorkSetup(t.Context(), &job, loopbackOpenWorkProbe(request)); err != nil ||
		job.SetupURL != web.URL+"/setup" || job.InstallURL != web.URL+"/install" {
		t.Fatalf("local setup handoff: %+v %v", job, err)
	}
}
