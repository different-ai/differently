package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// clusterFixture wraps installFixture: listing in project "off-project"
// fails because the API is off, "empty-project" has no cluster, and
// "loose-project" has a running cluster kubectl has no context for.
func clusterFixture(t *testing.T) {
	t.Helper()
	installFixture(t)
	base := toolRun
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		command := name + " " + strings.Join(args, " ")
		switch {
		case strings.HasPrefix(command, "gcloud projects list"):
			return `[{"projectId":"fixture-project","name":"Fixture Project"},{"projectId":"off-project","name":"Off"},{"projectId":"empty-project"},{"projectId":"loose-project"}]`, nil
		case strings.HasPrefix(command, "gcloud container clusters list --project=off-project"):
			return "", errors.New("ERROR: (gcloud.container.clusters.list) ResponseError: code=403, message=Kubernetes Engine API has not been used in project off-project before or it is disabled.")
		case strings.HasPrefix(command, "gcloud container clusters list --project=stale-project"):
			return "", errors.New("ERROR: (gcloud.container.clusters.list) There was a problem refreshing your current auth tokens: Reauthentication failed.")
		case strings.HasPrefix(command, "gcloud container clusters list --project=empty-project"):
			return `[]`, nil
		case strings.HasPrefix(command, "gcloud container clusters list --project=loose-project"):
			return `[{"name":"loose","location":"europe-west1","status":"RUNNING","endpoint":"loose.example.test"}]`, nil
		case strings.HasPrefix(command, "az aks list --subscription other-subscription"):
			return "", errors.New("(MissingSubscriptionRegistration) The subscription is not registered to use namespace 'Microsoft.ContainerService'.")
		case strings.HasPrefix(command, "kubectl --context gke_fixture-project_us-central1_private-gke -n opensandbox-system get service"):
			return "service/opensandbox-server", nil
		case strings.HasPrefix(command, "kubectl --context private-aks -n opensandbox-system get service"):
			return "", errors.New(`Error from server (NotFound): services "opensandbox-server" not found`)
		}
		return base(ctx, name, args...)
	}
}

func fixIDs(host installHost) []string {
	var ids []string
	for _, fix := range host.Fixes {
		ids = append(ids, fix.ID)
	}
	return ids
}

func TestInstallDiscoveryExplainsListFailuresAndOffersFixes(t *testing.T) {
	clusterFixture(t)
	gcp := func(project string) installHost {
		return installCloudHost(t.Context(), "gcp", installCloudSelection{Platform: "gcp", Account: project, Identity: "operator@example.test"})
	}
	off := gcp("off-project")
	if !strings.Contains(off.Message, "Kubernetes Engine API is turned off in project Off (off-project)") ||
		!slices.Equal(fixIDs(off), []string{fixEnableAPI, fixCreate}) {
		t.Fatalf("API off: %+v", off)
	}
	if got := strings.Join(off.Fixes[0].Commands[0], " "); got != "gcloud services enable container.googleapis.com --project=off-project --account=operator@example.test --quiet" {
		t.Fatalf("enable command: %s", got)
	}
	stale := gcp("stale-project")
	if !stale.SignInExpired || !strings.Contains(stale.Message, "sign-in expired") {
		t.Fatalf("expired sign-in: %+v", stale)
	}
	if off.SignInExpired {
		t.Fatalf("a disabled API is not an expired sign-in: %+v", off)
	}
	empty := gcp("empty-project")
	if empty.Ready || !strings.Contains(empty.Message, "No running Kubernetes cluster") || !slices.Equal(fixIDs(empty), []string{fixCreate}) {
		t.Fatalf("empty project: %+v", empty)
	}
	loose := gcp("loose-project")
	if loose.Ready || !strings.Contains(loose.Message, "kubectl is not connected") || !slices.Equal(fixIDs(loose), []string{fixConnect, fixCreate}) ||
		loose.Fixes[0].Cluster != "loose" || loose.Fixes[0].Location != "europe-west1" {
		t.Fatalf("unconnected cluster: %+v", loose)
	}
	ready := gcp("fixture-project")
	if !ready.Ready || len(ready.Fixes) != 0 || ready.Targets[0].Runtime != "ready" {
		t.Fatalf("ready project: %+v", ready)
	}
	azure := installCloudHost(t.Context(), "azure", installCloudSelection{Platform: "azure"})
	if !azure.Ready || azure.Targets[0].Runtime != "missing" {
		t.Fatalf("Azure without OpenSandbox: %+v", azure)
	}
	unregistered := installCloudHost(t.Context(), "azure", installCloudSelection{Platform: "azure", Account: "other-subscription"})
	if !strings.Contains(unregistered.Message, "not registered for AKS") || !slices.Equal(fixIDs(unregistered), []string{fixRegisterProvider, fixCreate}) {
		t.Fatalf("unregistered subscription: %+v", unregistered)
	}
	toolLook = func(name string) (string, error) {
		if name == "gke-gcloud-auth-plugin" {
			return "", errors.New("missing")
		}
		return "/tool/" + name, nil
	}
	if plugin := gcp("fixture-project"); !slices.Equal(fixIDs(plugin), []string{fixAuthPlugin}) {
		t.Fatalf("missing auth plugin: %+v", plugin)
	}
}

func TestInstallFixRunsOnlyWhatDiscoveryOffers(t *testing.T) {
	clusterFixture(t)
	resolve := func(req installFixRequest) ([][]string, error) {
		req.Identity = "operator@example.test"
		if req.Cloud == "" {
			req.Cloud = "gcp"
		}
		_, commands, err := resolveInstallFix(t.Context(), req)
		return commands, err
	}
	if _, err := resolve(installFixRequest{Account: "fixture-project", Fix: fixEnableAPI}); err == nil {
		t.Fatal("ran a fix discovery did not offer")
	}
	if _, err := resolve(installFixRequest{Account: "fixture-project", Fix: fixCreate, Cluster: "extra", Location: "us-east1-b"}); err == nil {
		t.Fatal("offered cluster creation where a target exists")
	}
	if _, err := resolve(installFixRequest{Account: "loose-project", Fix: fixConnect, Cluster: "other", Location: "europe-west1"}); err == nil {
		t.Fatal("connected a cluster discovery did not list")
	}
	commands, err := resolve(installFixRequest{Account: "loose-project", Fix: fixConnect, Cluster: "loose", Location: "europe-west1"})
	if err != nil || len(commands) != 1 || !slices.Contains(commands[0], "get-credentials") || !slices.Contains(commands[0], "--location=europe-west1") {
		t.Fatalf("connect: %v %v", commands, err)
	}
	for _, bad := range []installFixRequest{
		{Account: "empty-project", Fix: fixCreate, Cluster: "Bad_Name", Location: "us-central1-a"},
		{Account: "empty-project", Fix: fixCreate, Cluster: "ok", Location: "us central1"},
		{Account: "empty-project", Fix: fixCreate, Cluster: "ok", Location: "--impersonate-service-account=x"},
		{Account: "empty-project; rm", Fix: fixCreate, Cluster: "ok", Location: "us-central1-a"},
		{Cloud: "aws", Account: "empty-project", Fix: fixCreate, Cluster: "ok", Location: "us-central1-a"},
	} {
		if _, err := resolve(bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	commands, err = resolve(installFixRequest{Account: "off-project", Fix: fixCreate, Cluster: "pilot", Location: "us-east1-b"})
	if err != nil || len(commands) != 3 || commands[0][1] != "services" || commands[1][3] != "create" || commands[1][4] != "pilot" ||
		!slices.Contains(commands[1], "--location=us-east1-b") || !slices.Contains(commands[1], "--enable-dataplane-v2") || commands[2][3] != "get-credentials" {
		t.Fatalf("GKE create: %v %v", commands, err)
	}
	_, commands, err = resolveInstallFix(t.Context(), installFixRequest{Cloud: "azure", Account: "other-subscription", Fix: fixCreate, Cluster: "pilot", Location: "westus", ResourceGroup: "sandboxes"})
	if err != nil || len(commands) != 4 || commands[0][1] != "provider" || commands[1][1] != "group" || commands[2][2] != "create" ||
		!slices.Contains(commands[2], "sandboxes") || !slices.Contains(commands[2], "--no-ssh-key") || commands[3][2] != "get-credentials" {
		t.Fatalf("AKS create: %v %v", commands, err)
	}
	if _, _, err := resolveInstallFix(t.Context(), installFixRequest{Cloud: "azure", Account: "other-subscription", Fix: fixCreate, Cluster: "pilot", Location: "westus", ResourceGroup: "-bad group"}); err == nil {
		t.Fatal("accepted a bad resource group")
	}
}

func TestInstallFixRouteRunsTheStepsInTheBackground(t *testing.T) {
	clusterFixture(t)
	var mu sync.Mutex
	var ran []string
	oldRun := runInstallCommand
	t.Cleanup(func() { runInstallCommand = oldRun })
	runInstallCommand = func(_ context.Context, _ []byte, binary string, args ...string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		ran = append(ran, binary+" "+strings.Join(args, " "))
		return nil, nil
	}
	session := &installWizardSession{ctx: t.Context(), management: map[string]installManagement{}}
	mux := http.NewServeMux()
	session.fixRoutes(mux)
	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/local/install/fix", bytes.NewBufferString(body)))
		return w
	}
	if w := post(`{"cloud":"gcp","account":"off-project","fix":"enable-api","command":["sh"]}`); w.Code != 400 {
		t.Fatalf("accepted a client command: %d", w.Code)
	}
	if w := post(`{"cloud":"gcp","account":"fixture-project","identity":"operator@example.test","fix":"enable-api"}`); w.Code != 409 {
		t.Fatalf("ran an unoffered fix: %d %s", w.Code, w.Body)
	}
	if w := post(`{"cloud":"gcp","account":"off-project","identity":"operator@example.test","fix":"enable-api"}`); w.Code != 200 {
		t.Fatalf("enable API: %d %s", w.Code, w.Body)
	}
	deadline := time.Now().Add(5 * time.Second)
	var job installJob
	for time.Now().Before(deadline) {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/local/install/fix", nil))
		_ = json.Unmarshal(w.Body.Bytes(), &job)
		if job.Status != "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if job.Status != "ready" || len(ran) != 1 || !strings.HasPrefix(ran[0], "gcloud services enable container.googleapis.com --project=off-project") {
		t.Fatalf("job %+v ran %v", job, ran)
	}
}
