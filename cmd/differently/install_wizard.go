package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	firstParty "github.com/different-ai/differently/deploy/helm"
	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/internal/gateway"
	"github.com/different-ai/differently/internal/secrets"
	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

type installTarget struct {
	Name          string   `json:"name"`
	Region        string   `json:"region"`
	Context       string   `json:"context"`
	Installations []string `json:"installations,omitempty"`
	KVM           string   `json:"kvm,omitempty"`
	// Runtime is "ready" when the cluster has the OpenSandbox server the
	// default plan reaches, "missing" when kubectl says it has none, and
	// empty when it was not checked.
	Runtime string `json:"runtime,omitempty"`
}

type installHost struct {
	Platform  string `json:"platform"`
	Installed bool   `json:"installed"`
	SignedIn  bool   `json:"signedIn"`
	// SignInExpired says the CLI still names an account whose sign-in the
	// cloud no longer accepts.
	SignInExpired bool             `json:"signInExpired,omitempty"`
	Ready         bool             `json:"ready"`
	Account       string           `json:"account,omitempty"`
	Identity      string           `json:"identity,omitempty"`
	Identities    []string         `json:"identities,omitempty"`
	Accounts      []installAccount `json:"accounts,omitempty"`
	ZoneDiscovery bool             `json:"zoneDiscovery,omitempty"`
	Message       string           `json:"message,omitempty"`
	Targets       []installTarget  `json:"targets"`
	Fixes         []installFix     `json:"fixes,omitempty"`
}

type installAccount struct {
	ID       string `json:"id"`
	Name     string `json:"name,omitempty"`
	Identity string `json:"identity,omitempty"`
}

type installCloudSelection struct {
	Platform string
	Account  string
	Identity string
}

type installDiscovery struct {
	Hosts       []installHost `json:"hosts"`
	Worker      installHost   `json:"worker"`
	Recommended string        `json:"recommended,omitempty"`
	Existing    serverStatus  `json:"existing"`
}

func installCloudDiscovery(ctx context.Context, settings settings, selected installCloudSelection) installDiscovery {
	var result installDiscovery
	result.Hosts = make([]installHost, 2)
	var pending sync.WaitGroup
	for i, cloud := range []string{"gcp", "azure"} {
		pending.Add(1)
		go func() {
			defer pending.Done()
			selection := installCloudSelection{}
			if selected.Platform == cloud {
				selection = selected
			}
			result.Hosts[i] = installCloudHost(ctx, cloud, selection)
		}()
	}
	pending.Add(1)
	go func() {
		defer pending.Done()
		result.Worker = installCloudflareHost(ctx)
	}()
	result.Existing = readDeployment(ctx, settings)
	pending.Wait()
	for _, host := range result.Hosts {
		if !host.Ready {
			continue
		}
		if result.Recommended != "" {
			result.Recommended = ""
			break
		}
		result.Recommended = host.Platform
	}
	return result
}

func installCloudHost(ctx context.Context, cloud string, selected installCloudSelection) installHost {
	host := installHost{Platform: cloud, Targets: []installTarget{}}
	tool := "gcloud"
	if cloud == "azure" {
		tool = "az"
	}
	if _, err := toolLook(tool); err != nil {
		host.Message = "Install " + tool + " to discover clusters."
		return host
	}
	host.Installed = true
	var list string
	var err error
	var clusters []struct {
		Name              string `json:"name"`
		Location          string `json:"location"`
		Status            string `json:"status"`
		ProvisioningState string `json:"provisioningState"`
		FQDN              string `json:"fqdn"`
		PrivateFQDN       string `json:"privateFqdn"`
		Endpoint          string `json:"endpoint"`
		ResourceGroup     string `json:"resourceGroup"`
	}
	switch cloud {
	case "azure":
		installAzureAccounts(ctx, &host, selected.Account)
		if host.Account != "" {
			list, err = toolRun(ctx, tool, "aks", "list", "--subscription", host.Account, "--output", "json", "--only-show-errors")
		}
	case "gcp":
		installGoogleAccounts(ctx, &host, selected)
		if host.Identity != "" && host.Account != "" {
			list, err = toolRun(ctx, tool, "container", "clusters", "list", "--project="+host.Account, "--account="+host.Identity, "--format=json")
		}
	}
	if host.Message != "" {
		return host
	}
	if !host.SignedIn {
		host.Message = "Sign in with " + tool + " to discover your clusters."
		return host
	}
	if host.Account == "" {
		host.Message = "Select a deployment project or subscription."
		return host
	}
	if err == nil && json.Unmarshal([]byte(list), &clusters) != nil {
		err = fmt.Errorf("the cloud CLI returned an unreadable cluster list")
	}
	if err != nil {
		installListProblem(&host, err)
		// Creating a cluster first enables the API or registers the
		// provider, so it is offered whenever that was the only problem.
		if len(host.Fixes) > 0 {
			host.Fixes = append(host.Fixes, installCreateFix(host))
		}
		return host
	}
	if _, err := toolLook("gke-gcloud-auth-plugin"); err != nil && cloud == "gcp" {
		host.Fixes = append(host.Fixes, installFix{ID: fixAuthPlugin, Label: "Install the GKE auth plugin",
			Detail:   "kubectl needs gke-gcloud-auth-plugin to reach GKE clusters. Runs gcloud components install; if your gcloud came from a package manager, install the plugin with it instead.",
			Commands: [][]string{{"gcloud", "components", "install", "gke-gcloud-auth-plugin", "--quiet"}}})
	}
	kubeContexts, _ := toolRun(ctx, "kubectl", "config", "get-contexts", "-o", "name")
	contexts := strings.Fields(kubeContexts)
	for _, cluster := range clusters {
		if !strings.EqualFold(cluster.Status, "RUNNING") && !strings.EqualFold(cluster.ProvisioningState, "Succeeded") {
			continue
		}
		kubeContext := cluster.Name
		if cloud == "gcp" {
			kubeContext = strings.Join([]string{"gke", host.Account, cluster.Location, cluster.Name}, "_")
		} else if !slices.Contains(contexts, kubeContext) && slices.Contains(contexts, cluster.Name+"-azure") {
			// Project setup's AKS target uses cloud apply's alias.
			// Verify its endpoint against the subscription below, as for the default name.
			kubeContext = cluster.Name + "-azure"
		}
		if !slices.Contains(contexts, kubeContext) {
			if installNamePart.MatchString(cluster.Name) && installNamePart.MatchString(cluster.Location) &&
				(cloud == "gcp" || installGroupName.MatchString(cluster.ResourceGroup)) {
				host.Fixes = append(host.Fixes, installFix{ID: fixConnect, Label: "Connect kubectl to " + cluster.Name,
					Detail:  "Adds credentials for " + cluster.Name + " (" + cluster.Location + ") to your kubeconfig so the wizard can deploy to it.",
					Cluster: cluster.Name, Location: cluster.Location,
					Commands: [][]string{installConnectCommand(host, cluster.Name, cluster.Location, cluster.ResourceGroup)}})
			}
			continue
		}
		rawEndpoint, err := toolRun(ctx, "kubectl", "config", "view", "--context", kubeContext, "--minify", "-o", "jsonpath={.clusters[0].cluster.server}")
		endpoint, parseErr := url.Parse(strings.TrimSpace(rawEndpoint))
		if err != nil || parseErr != nil || endpoint.Hostname() == "" ||
			!slices.Contains([]string{cluster.Endpoint, cluster.FQDN, cluster.PrivateFQDN}, endpoint.Hostname()) {
			continue
		}
		target := installTarget{Name: cluster.Name, Region: cluster.Location, Context: kubeContext}
		if len(host.Targets) < 4 {
			nodes, _ := toolRun(ctx, "kubectl", "--context", kubeContext, "get", "nodes", "-o", "json")
			var inventory struct {
				Items []struct {
					Status struct {
						Allocatable map[string]string
					}
				}
			}
			if json.Unmarshal([]byte(nodes), &inventory) == nil && len(inventory.Items) > 0 {
				target.KVM = "unadvertised"
				for _, node := range inventory.Items {
					if count := node.Status.Allocatable["devices.kubevirt.io/kvm"]; count != "" && count != "0" {
						target.KVM = "advertised"
						break
					}
				}
			}
			if _, err := toolRun(ctx, "kubectl", "--context", kubeContext, "-n", "opensandbox-system", "get", "service", "opensandbox-server", "-o", "name"); err == nil {
				target.Runtime = "ready"
			} else if strings.Contains(strings.ToLower(err.Error()), "notfound") || strings.Contains(strings.ToLower(err.Error()), "not found") {
				target.Runtime = "missing"
			}
			listed, _ := toolRun(ctx, "helm", "list", "--kube-context", kubeContext, "--all-namespaces", "-o", "json")
			var releases []struct{ Name, Namespace, Chart, Status string }
			if json.Unmarshal([]byte(listed), &releases) == nil {
				for _, release := range releases {
					if release.Name == release.Namespace && strings.HasPrefix(release.Chart, "differently-") && release.Status == "deployed" {
						target.Installations = append(target.Installations, release.Name)
					}
				}
			}
		}
		host.Targets = append(host.Targets, target)
	}
	if _, err := toolLook("helm"); err != nil {
		host.Message = "Install Helm to deploy."
	} else if _, err := toolLook("kubectl"); err != nil {
		host.Message = "Install kubectl and configure a Kubernetes context."
	} else if len(host.Targets) == 0 && slices.ContainsFunc(host.Fixes, func(f installFix) bool { return f.ID == fixConnect }) {
		host.Message = "Found clusters that kubectl is not connected to yet. Connect one to deploy there."
	} else if len(host.Targets) == 0 {
		host.Message = "No running Kubernetes cluster in " + installAccountLabel(host) + ". Create one here, or export a plan for another machine."
	} else {
		host.Ready, host.Message = true, "Kubernetes target available"
	}
	if len(host.Targets) == 0 {
		host.Fixes = append(host.Fixes, installCreateFix(host))
	}
	_, helmErr := toolLook("helm")
	_, kubectlErr := toolLook("kubectl")
	for _, target := range host.Targets {
		if target.Runtime == "missing" && helmErr == nil && kubectlErr == nil {
			host.Fixes = append(host.Fixes, installFix{ID: fixOpenSandbox, Label: "Install OpenSandbox on " + target.Name,
				Detail: "Installs OpenSandbox " + openSandboxRelease.Version + " (the sandbox runtime for the private pool) into " + target.Name +
					" from charts built into this CLI: its CRDs, controller and API server in " + openSandboxSystem + ", sandboxes in namespace " + openSandboxSandboxes +
					", images from Docker Hub pinned by digest, and a generated API key kept in a Secret. Sandboxes are containers that share the node's kernel. " +
					"It uses the cluster's existing nodes and creates no load balancer. Takes a few minutes.",
				Cluster: target.Name, Location: target.Region, Context: target.Context, Commands: openSandboxReview(target.Context, nil)})
		}
	}
	return host
}

func installAzureAccounts(ctx context.Context, host *installHost, selected string) {
	var subscriptions []struct {
		ID, Name  string
		IsDefault bool
		User      struct{ Name string }
	}
	data, err := toolRun(ctx, "az", "account", "list", "--output", "json", "--only-show-errors")
	if err != nil || json.Unmarshal([]byte(data), &subscriptions) != nil {
		return
	}
	for _, sub := range subscriptions {
		if sub.ID == "" {
			continue
		}
		host.Accounts = append(host.Accounts, installAccount{ID: sub.ID, Name: sub.Name, Identity: sub.User.Name})
		if sub.ID == selected || (selected == "" && (sub.IsDefault || len(subscriptions) == 1)) {
			host.Account, host.Identity = sub.ID, sub.User.Name
		}
	}
	host.SignedIn = len(host.Accounts) > 0
	if selected != "" && host.Account == "" {
		host.Message = "The selected Azure subscription is unavailable in az. Choose another or sign in again."
	}
}

func installGoogleAccounts(ctx context.Context, host *installHost, selected installCloudSelection) {
	var accounts []struct{ Account, Status string }
	data, err := toolRun(ctx, "gcloud", "auth", "list", "--format=json")
	if err != nil || json.Unmarshal([]byte(data), &accounts) != nil {
		return
	}
	for _, account := range accounts {
		if account.Account == "" {
			continue
		}
		host.Identities = append(host.Identities, account.Account)
		if account.Account == selected.Identity || (selected.Identity == "" && strings.EqualFold(account.Status, "ACTIVE")) {
			host.Identity = account.Account
		}
	}
	host.SignedIn = len(host.Identities) > 0
	if host.Identity == "" {
		if host.SignedIn {
			host.Message = "Choose a Google Cloud CLI account or sign in again."
		}
		return
	}
	host.Account = selected.Account
	if host.Account == "" && selected.Identity == "" {
		project, _ := toolRun(ctx, "gcloud", "config", "get-value", "project")
		host.Account = strings.TrimSpace(project)
		if host.Account == "(unset)" {
			host.Account = ""
		}
	}
	var projects []struct{ ProjectID, Name string }
	list, err := toolRun(ctx, "gcloud", "projects", "list", "--account="+host.Identity, "--limit=100", "--format=json(projectId,name)")
	if err != nil || json.Unmarshal([]byte(list), &projects) != nil {
		return
	}
	for _, project := range projects {
		if project.ProjectID != "" {
			host.Accounts = append(host.Accounts, installAccount{ID: project.ProjectID, Name: project.Name})
		}
	}
}

type installRequest struct {
	Name                string `json:"name"`
	Cloud               string `json:"cloud"`
	Account             string `json:"account,omitempty"`
	CloudIdentity       string `json:"cloudIdentity,omitempty"`
	Router              string `json:"router,omitempty"`
	WorkerAccount       string `json:"workerAccount,omitempty"`
	WorkerDomain        string `json:"workerDomain,omitempty"`
	WorkerOrigin        string `json:"workerOrigin,omitempty"`
	Region              string `json:"region,omitempty"`
	Context             string `json:"context,omitempty"`
	Execution           string `json:"execution"`
	PrivateRuntime      string `json:"privateRuntime,omitempty"`
	FastSandboxTemplate string `json:"fastSandboxTemplate,omitempty"`
	SharedKernel        bool   `json:"sharedKernel,omitempty"`
	Overflow            string `json:"overflow,omitempty"`
	ExistingMode        string `json:"existingMode,omitempty"`
	MaxActive           int    `json:"maxActive,omitempty"`
	TTL                 int    `json:"ttl,omitempty"`
	StorageClass        string `json:"storageClass,omitempty"`
	OpenSandboxURL      string `json:"openSandboxURL,omitempty"`
	RuntimeSecret       string `json:"runtimeSecret,omitempty"`
	ProviderSecret      string `json:"providerSecret,omitempty"`
	ImageTag            string `json:"imageTag,omitempty"`
	NodeSelectorKey     string `json:"nodeSelectorKey,omitempty"`
	NodeSelectorValue   string `json:"nodeSelectorValue,omitempty"`
	ServiceAccount      string `json:"serviceAccount,omitempty"`
	ProviderCIDRs       string `json:"providerCIDRs,omitempty"`
	IngressHost         string `json:"ingressHost,omitempty"`
	IngressClass        string `json:"ingressClass,omitempty"`
	IngressTLSSecret    string `json:"ingressTLSSecret,omitempty"`
}

func (r installRequest) cloudSelection() installCloudSelection {
	return installCloudSelection{Platform: r.Cloud, Account: r.Account, Identity: r.CloudIdentity}
}

func (h installHost) matches(r installRequest) bool {
	return h.Ready && h.Account == r.Account && (r.CloudIdentity == "" || h.Identity == r.CloudIdentity)
}

type installPlan struct {
	ID                string          `json:"id"`
	Request           installRequest  `json:"request"`
	Runtime           string          `json:"runtime"`
	Isolation         string          `json:"isolation"`
	ExecutionLocation string          `json:"executionLocation"`
	Storage           string          `json:"storage"`
	ChartVersion      string          `json:"chartVersion,omitempty"`
	ChartSHA256       string          `json:"chartSHA256,omitempty"`
	APIURL            string          `json:"apiURL,omitempty"`
	WorkerConfig      json.RawMessage `json:"workerConfig,omitempty"`
	WorkerSHA256      string          `json:"workerSHA256,omitempty"`
	Values            string          `json:"values,omitempty"`
	Prerequisites     []string        `json:"prerequisites"`
	Resources         []string        `json:"resources"`
	Commands          [][]string      `json:"commands"`
}

var installLabel = regexp.MustCompile(`^[a-z][a-z0-9-]{0,35}[a-z0-9]$`)
var installNamePart = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,160}$`)

func embeddedInstallChart() ([]byte, string, string, error) {
	meta, err := firstParty.Files.ReadFile("differently/Chart.yaml")
	if err != nil {
		return nil, "", "", err
	}
	var chart struct {
		Version    string `json:"version"`
		AppVersion string `json:"appVersion"`
	}
	if err := yaml.Unmarshal(meta, &chart); err != nil {
		return nil, "", "", err
	}
	var output bytes.Buffer
	compressed := gzip.NewWriter(&output)
	archive := tar.NewWriter(compressed)
	err = fs.WalkDir(firstParty.Files, "differently", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, err := firstParty.Files.ReadFile(name)
		if err != nil {
			return err
		}
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0644, Size: int64(len(raw))}); err != nil {
			return err
		}
		_, err = archive.Write(raw)
		return err
	})
	if err != nil {
		return nil, "", "", err
	}
	if err := archive.Close(); err != nil {
		return nil, "", "", err
	}
	if err := compressed.Close(); err != nil {
		return nil, "", "", err
	}
	return output.Bytes(), chart.Version, chart.AppVersion, nil
}

func makeInstallPlan(req installRequest) (installPlan, error) {
	var plan installPlan
	if !installLabel.MatchString(req.Name) {
		return plan, fmt.Errorf("use a deployment name with 2–37 lowercase letters, digits or hyphens")
	}
	if req.Cloud == "cloudflare" {
		return plan, fmt.Errorf("Cloudflare VM sandboxes are not supported. Set router to cloudflare and choose Azure or Google Cloud as the sandbox environment")
	}
	if req.Cloud != "azure" && req.Cloud != "gcp" && req.Cloud != "existing" {
		return plan, fmt.Errorf("choose Azure, Google Cloud or an existing control plane")
	}
	if req.Execution != "opensandbox" && req.Execution != "daytona" && req.Execution != "freestyle" {
		return plan, fmt.Errorf("choose OpenSandbox, Daytona or Freestyle")
	}
	if req.Router != "" && (req.Router != "cloudflare" || req.Cloud == "existing" || req.Execution != "opensandbox") {
		return plan, fmt.Errorf("the Cloudflare API Worker requires an Azure or Google Cloud private sandbox environment")
	}
	if req.Router == "" && (req.WorkerAccount != "" || req.WorkerDomain != "" || req.WorkerOrigin != "") {
		return plan, fmt.Errorf("choose the Cloudflare API Worker router to use Worker settings")
	}
	if req.Overflow != "" && (req.Execution != "opensandbox" || (req.Overflow != "daytona" && req.Overflow != "freestyle")) {
		return plan, fmt.Errorf("overflow requires a private execution pool and an explicit hosted provider")
	}
	if req.MaxActive == 0 {
		req.MaxActive = 3
	}
	if req.TTL == 0 {
		req.TTL = 900
	}
	if req.MaxActive < 1 || req.MaxActive > 100 || req.TTL < 60 || req.TTL > 86_400 {
		return plan, fmt.Errorf("use 1–100 active sandboxes and a default lifetime of 60–86400 seconds")
	}
	switch req.Execution {
	case "daytona":
		plan.Runtime, plan.Isolation, plan.ExecutionLocation = "Daytona container", "External container", "Daytona"
	case "freestyle":
		plan.Runtime, plan.Isolation, plan.ExecutionLocation = "Freestyle Linux", "External microVM", "Freestyle"
	case "opensandbox":
		plan.ExecutionLocation = map[string]string{"azure": "Azure", "gcp": "Google Cloud"}[req.Cloud] + " · " + req.Region
		if req.PrivateRuntime == "" {
			req.PrivateRuntime = "kubernetes"
		}
		switch req.PrivateRuntime {
		case "kubernetes":
			plan.Runtime, plan.Isolation = "OpenSandbox Kubernetes on VM-backed nodes", "Shared-kernel container"
			if !req.SharedKernel {
				return plan, fmt.Errorf("confirm shared-kernel containers or choose a prepared Fast Sandbox microVM or hosted pool")
			}
			req.FastSandboxTemplate = ""
		case "fastsandbox":
			plan.Runtime, plan.Isolation = "OpenSandbox Fast Sandbox", "MicroVM"
			if !installNamePart.MatchString(req.FastSandboxTemplate) {
				return plan, fmt.Errorf("provide the ID of a prepared Fast Sandbox template")
			}
			req.SharedKernel = false
		default:
			return plan, fmt.Errorf("choose Kubernetes containers or a prepared Fast Sandbox microVM")
		}
	}
	if req.Execution != "opensandbox" {
		req.PrivateRuntime, req.FastSandboxTemplate = "", ""
		req.SharedKernel = false
	}
	if req.Cloud == "existing" {
		if req.Execution == "opensandbox" || req.Overflow != "" {
			return plan, fmt.Errorf("choose a hosted execution provider to connect to the existing control plane")
		}
		if req.ExistingMode != "" && req.ExistingMode != "connect" && req.ExistingMode != "only" && req.ExistingMode != "overflow" {
			return plan, fmt.Errorf("choose connect only, overflow or external-only execution")
		}
		if req.ExistingMode == "" {
			req.ExistingMode = "connect"
		}
		plan.Request = req
		plan.Storage = "Existing control-plane storage"
		plan.Prerequisites = []string{"Configured Differently URL and operator credential", "Provider API key or an existing credential reference"}
		plan.Resources = []string{"One external pool. The provider bills sandbox use under your existing account."}
		plan.Commands = [][]string{{"differently", "setup", "install", "deploy", "install-request.json", "--provider-key-file", "PROVIDER_KEY_FILE"}}
	} else {
		if req.Context == "" || req.Account == "" || req.Region == "" {
			return plan, fmt.Errorf("name the cloud account, region and Kubernetes context")
		}
		for _, part := range []string{req.Context, req.Account, req.Region} {
			if !installNamePart.MatchString(part) {
				return plan, fmt.Errorf("project or subscription ID, region or Kubernetes context contains unsupported characters")
			}
		}
		if len(req.CloudIdentity) > 320 || strings.ContainsAny(req.CloudIdentity, "\r\n\t") {
			return plan, fmt.Errorf("CLI account contains unsupported characters")
		}
		chart, chartVersion, appVersion, err := embeddedInstallChart()
		if err != nil {
			return plan, err
		}
		sum := sha256.Sum256(chart)
		plan.ChartVersion, plan.ChartSHA256 = chartVersion, hex.EncodeToString(sum[:])
		if req.ImageTag == "" {
			req.ImageTag = appVersion
		}
		if !installNamePart.MatchString(req.ImageTag) {
			return plan, fmt.Errorf("invalid image tag")
		}
		if req.OpenSandboxURL == "" {
			req.OpenSandboxURL = openSandboxDefaultURL
		}
		runtimeURL, err := url.Parse(req.OpenSandboxURL)
		if err != nil || runtimeURL.Hostname() == "" || runtimeURL.User != nil || runtimeURL.RawQuery != "" || runtimeURL.Fragment != "" ||
			(runtimeURL.Scheme != "http" && runtimeURL.Scheme != "https") {
			return plan, fmt.Errorf("OpenSandbox URL must use HTTP or HTTPS and contain no credentials, query or fragment")
		}
		if req.RuntimeSecret == "" {
			req.RuntimeSecret = req.Name + "-runtime"
		}
		if req.ProviderSecret == "" {
			req.ProviderSecret = req.Name + "-provider"
		}
		for _, name := range []string{req.RuntimeSecret, req.ProviderSecret, req.StorageClass, req.ServiceAccount, req.IngressClass, req.IngressTLSSecret} {
			if name != "" && !helmSetupName.MatchString(name) {
				return plan, fmt.Errorf("invalid Kubernetes secret or storage class name")
			}
		}
		if req.IngressHost != "" {
			host := strings.Split(req.IngressHost, ".")
			if len(host) < 2 || len(req.IngressHost) > 253 || req.IngressTLSSecret == "" {
				return plan, fmt.Errorf("external ingress requires a DNS hostname and an existing TLS Secret")
			}
			for _, part := range host {
				if !helmSetupName.MatchString(part) {
					return plan, fmt.Errorf("invalid ingress hostname")
				}
			}
		}
		var providerCIDRs []string
		for _, part := range strings.Split(req.ProviderCIDRs, ",") {
			if part = strings.TrimSpace(part); part != "" {
				if _, _, err := net.ParseCIDR(part); err != nil {
					return plan, fmt.Errorf("invalid provider CIDR %s", part)
				}
				providerCIDRs = append(providerCIDRs, part)
			}
		}
		if (req.NodeSelectorKey == "") != (req.NodeSelectorValue == "") {
			return plan, fmt.Errorf("provide both the node label and its value")
		}
		if req.NodeSelectorKey != "" && !installNamePart.MatchString(strings.ReplaceAll(req.NodeSelectorKey, "/", ".")) {
			return plan, fmt.Errorf("invalid node selector label")
		}
		plan.Request = req
		plan.Storage = "SQLite on one 10 GiB persistent volume in the selected Kubernetes cluster"
		plan.Resources = []string{"One Kubernetes control-plane pod on the selected cluster.", "One 10 GiB persistent volume. No new cluster, load balancer or separate database service."}
		plan.Prerequisites = []string{"An existing AKS or GKE cluster with Kubernetes credentials and Helm", "A provisionable ReadWriteOnce storage class", "The CLI creates or reuses Secrets " + req.Name + "-operator (bootstrap-token) and " + req.Name + "-sealing (secrets-key)"}
		private := req.Execution == "opensandbox"
		if private {
			plan.Prerequisites = append(plan.Prerequisites, "An existing OpenSandbox runtime reachable at "+req.OpenSandboxURL,
				"Secret "+req.RuntimeSecret+" with key api-key in namespace "+req.Name)
			if req.PrivateRuntime == "fastsandbox" {
				plan.Prerequisites = append(plan.Prerequisites, "KVM advertised by the selected cluster and prepared Fast Sandbox template "+req.FastSandboxTemplate)
			}
			plan.Resources = append(plan.Resources, "Sandbox execution uses the selected cloud's existing VM-backed Kubernetes workers.")
		}
		provider := req.Overflow
		external := "never"
		if !private {
			provider, external = req.Execution, "allowed"
		} else if provider != "" {
			external = "overflow"
		}
		providers := map[string]any{}
		if provider != "" {
			plan.Prerequisites = append(plan.Prerequisites, "Secret "+req.ProviderSecret+" with key api-key in namespace "+req.Name)
			plan.Resources = append(plan.Resources, "Hosted execution is billed under the selected provider account.")
			providers[provider] = map[string]any{"enabled": true, "existingSecret": req.ProviderSecret, "pool": map[string]any{"maxConcurrency": req.MaxActive}}
		}
		policy := map[string]any{"external": external}
		if provider != "" {
			policy["externalPools"] = []string{provider}
		}
		classification := "internal"
		if external == "allowed" {
			classification = "public"
		}
		runtimeConfig := map[string]any{"enabled": private, "runtime": "kubernetes", "isolation": "container",
			"apiURL": req.OpenSandboxURL, "existingSecret": req.RuntimeSecret, "egress": "none",
			// The Kubernetes runtime the Install OpenSandbox step installs
			// runs execd release-1.2.0, which keeps each line's ending:
			// without this the adapter adds a newline to output that ends
			// without one.
			"lineEndings": "kept",
			"features":    []string{"exec", "exec.stream", "files"},
			"pool": map[string]any{"region": req.Region, "maxConcurrency": req.MaxActive,
				"labels": map[string]string{"cloud": req.Cloud}}}
		if private && req.PrivateRuntime == "fastsandbox" {
			runtimeConfig["runtime"], runtimeConfig["isolation"] = "fastsandbox", "microvm"
			runtimeConfig["templateId"], runtimeConfig["useServerProxy"] = req.FastSandboxTemplate, true
			delete(runtimeConfig, "egress")
			// A Fast Sandbox template carries its own execd.
			delete(runtimeConfig, "lineEndings")
		}
		values := map[string]any{
			"fullnameOverride": req.Name,
			"auth":             map[string]any{"existingSecret": req.Name + "-operator"},
			"secrets":          map[string]any{"existingSecret": req.Name + "-sealing"},
			"console":          map[string]any{"enabled": false},
			"ingress":          map[string]any{"enabled": false},
			"server":           map[string]any{"replicas": 1, "dataClaim": req.Name + "-data", "image": map[string]any{"tag": req.ImageTag}},
			"opensandbox":      runtimeConfig,
			"providers":        providers,
			"config": map[string]any{"store": map[string]string{"driver": "sqlite"}, "policy": policy, "defaults": map[string]any{
				"ttlSeconds": req.TTL, "classification": classification, "orgQuota": map[string]int{"maxActiveSandboxes": req.MaxActive},
				"projectQuota": map[string]int{"maxActiveSandboxes": req.MaxActive},
			}},
		}
		egress := map[string]any{"runtimeProviders": true}
		if len(providerCIDRs) != 0 {
			egress["providerCIDRs"] = providerCIDRs
		}
		values["networkPolicy"] = map[string]any{"server": map[string]any{"egress": egress}}
		if req.NodeSelectorKey != "" {
			values["server"].(map[string]any)["nodeSelector"] = map[string]string{req.NodeSelectorKey: req.NodeSelectorValue}
		}
		if req.ServiceAccount != "" {
			values["serviceAccount"] = map[string]any{"create": false, "name": req.ServiceAccount}
			plan.Prerequisites = append(plan.Prerequisites, "Service account "+req.ServiceAccount+" in namespace "+req.Name)
		}
		if req.IngressHost != "" {
			values["ingress"] = map[string]any{"enabled": true, "className": req.IngressClass, "hosts": []string{req.IngressHost},
				"tls": map[string]any{"enabled": true, "secretName": req.IngressTLSSecret}}
			plan.Prerequisites = append(plan.Prerequisites, "An ingress controller, DNS, and TLS Secret "+req.IngressTLSSecret)
			plan.Resources = append(plan.Resources, "One TLS ingress rule. Your selected ingress controller determines load balancer costs.")
			plan.APIURL = "https://" + req.IngressHost
		}
		raw, err := yaml.Marshal(values)
		if err != nil {
			return plan, err
		}
		plan.Values = string(raw)
		plan.Commands = [][]string{{"differently", "setup", "install", "deploy", "install-request.json"},
			{"helm", "upgrade", "--install", req.Name, "differently-" + chartVersion + ".tgz", "--kube-context", req.Context, "--namespace", req.Name, "--values", "values.yaml", "--wait", "--timeout", "8m"}}
		if req.Router == "cloudflare" {
			config, err := installWorkerConfig(req)
			if err != nil {
				return plan, err
			}
			plan.WorkerConfig = config
			workerDigest := sha256.Sum256(gateway.APIWorker)
			plan.WorkerSHA256 = hex.EncodeToString(workerDigest[:])
			plan.APIURL = "https://" + req.WorkerDomain
			plan.Resources = append(plan.Resources, "One Cloudflare Worker and its API custom domain. Cloudflare accounts for Worker requests.")
			plan.Prerequisites = append(plan.Prerequisites,
				"Wrangler on PATH with access to the selected Cloudflare account and API domain's zone",
				"Separate HTTPS origin that reaches the selected Kubernetes deployment: "+req.WorkerOrigin)
			plan.Commands = append(plan.Commands, []string{"wrangler", "deploy", "--config", "worker/wrangler.json"})
		}
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		return plan, err
	}
	digest := sha256.Sum256(raw)
	plan.ID = hex.EncodeToString(digest[:])
	return plan, nil
}

func writeInstallExport(w io.Writer, plan installPlan) error {
	zipper := zip.NewWriter(w)
	request, _ := json.MarshalIndent(plan.Request, "", "  ")
	review, _ := json.MarshalIndent(plan, "", "  ")
	files := []struct {
		name string
		data []byte
	}{{"install-request.json", request}, {"install-plan.json", review}}
	if plan.Values != "" {
		chart, version, _, err := embeddedInstallChart()
		if err != nil {
			return err
		}
		files = append(files, struct {
			name string
			data []byte
		}{"values.yaml", []byte(plan.Values)},
			struct {
				name string
				data []byte
			}{"differently-" + version + ".tgz", chart})
	}
	if len(plan.WorkerConfig) > 0 {
		files = append(files, struct {
			name string
			data []byte
		}{"worker/wrangler.json", plan.WorkerConfig}, struct {
			name string
			data []byte
		}{"worker/worker.mjs", gateway.APIWorker})
	}
	var notes strings.Builder
	notes.WriteString("Use the same Differently CLI build for deploy. The plan JSON includes the chart SHA-256 and the planned resources.\n\nPrerequisites\n")
	for _, item := range plan.Prerequisites {
		fmt.Fprintln(&notes, "- "+item)
	}
	notes.WriteString("\nCommands\n")
	for _, command := range plan.Commands {
		fmt.Fprintln(&notes, strings.Join(command, " "))
	}
	files = append(files, struct {
		name string
		data []byte
	}{"README.txt", []byte(notes.String())})
	for _, file := range files {
		part, err := zipper.Create(file.name)
		if err != nil {
			return err
		}
		if _, err := part.Write(file.data); err != nil {
			return err
		}
	}
	return zipper.Close()
}

var runInstallCommand = func(ctx context.Context, input []byte, binary string, args ...string) ([]byte, error) {
	if practiceRun != nil {
		return nil, errPracticeOnly
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	if env := commandEnv(ctx); len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	return cmd.CombinedOutput()
}

func installExec(ctx context.Context, step string, input []byte, executable string, args ...string) ([]byte, error) {
	started := time.Now()
	data, err := runInstallCommand(ctx, input, executable, args...)
	// A step whose connection to the cluster broke on the way runs again
	// when it is safe to repeat (transient.go). The output is only searched
	// for the break, never printed.
	for attempt := 1; err != nil && tryAgain(ctx, attempt, executable, args, string(data)+"\n"+err.Error(), started); attempt++ {
		data, err = runInstallCommand(ctx, input, executable, args...)
	}
	if err != nil {
		// The cluster refusing a request is said in full, even when the
		// input holds a Secret: such a line names the user, the verb and
		// the object, never what the object holds.
		if why := rbacRefusals(string(data)); why != "" {
			return nil, fmt.Errorf("%s: %s", step, why)
		}
		if bytes.Contains(input, []byte(`"kind":"Secret"`)) || len(bytes.TrimSpace(data)) == 0 {
			return nil, fmt.Errorf("%s: %w", step, err)
		}
		return nil, fmt.Errorf("%s: %s", step, commandProblem(string(data)))
	}
	return data, nil
}

// commandProblem is the line of a failed command's output that says why.
// Helm and kubectl print what they are doing first and their error last
// ("Release \"x\" does not exist. Installing it now." then "Error: ..."),
// so the last line that starts with Error is taken, else the last line.
func commandProblem(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "Error:") || strings.HasPrefix(line, "error:") {
			return line
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return ""
}

func deployInstall(ctx context.Context, plan installPlan, providerKey string, settings settings, progress func(string)) error {
	p := plan.Request
	if p.Cloud == "existing" {

		progress("Verifying the hosted provider with the existing control plane")
		cmd := &cobra.Command{}
		cmd.SetIn(strings.NewReader(providerKey))
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		control := client.New(settings.URL, settings.APIKey)
		connect := connectOptions{provider: p.Execution, nonInteractive: true}
		if p.ProviderSecret != "" {
			connect.secret = p.ProviderSecret
		} else {
			connect.secret = onboardingSecretName(p.Execution, p.Execution)
			stored, err := control.ListSecrets(ctx)
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(stored, func(record api.Secret) bool { return record.Name == connect.secret }) {
				if providerKey == "" {
					return fmt.Errorf("provide the hosted API key through the connection form or --provider-key-file")
				}
				connect.secret, connect.stdin = "", true
			}
		}
		if err := runProviderConnect(ctx, cmd, control, connect, false, nil); err != nil {
			return err
		}
		if p.ExistingMode == "connect" {
			return nil
		}
		var list api.List[api.PlacementPolicy]
		if err := control.Do(ctx, "GET", "/v1/policies", nil, &list); err != nil {
			return fmt.Errorf("could not read global placement policy: %w", err)
		}
		var policy api.PlacementPolicy
		for _, item := range list.Items {
			if item.Scope == "global" {
				policy = item
			}
		}
		if slices.Contains(policy.DeniedPools, p.Execution) {
			return fmt.Errorf("the global placement policy denies this provider")
		}
		if err := control.Do(ctx, "PATCH", "/v1/admin/pools/"+p.Execution, map[string]any{"enabled": true, "maxConcurrency": p.MaxActive}, nil); err != nil {
			return err
		}
		if p.ExistingMode == "only" {
			policy.AllowedPools, policy.ExternalPools, policy.External = []string{p.Execution}, []string{p.Execution}, api.ExternalAllowed
		} else {
			policy.External = api.ExternalOverflow
			if !slices.Contains(policy.ExternalPools, p.Execution) {
				policy.ExternalPools = append(policy.ExternalPools, p.Execution)
			}
		}
		progress("Applying the reviewed external placement mode")
		return control.Do(ctx, "PUT", "/v1/policies/global", policy, nil)
	}
	host := installCloudHost(ctx, p.Cloud, p.cloudSelection())
	selected := slices.IndexFunc(host.Targets, func(t installTarget) bool {
		return t.Context == p.Context && t.Region == p.Region
	})
	if !host.matches(p) || selected < 0 {
		return fmt.Errorf("the reviewed CLI identity, deployment destination or Kubernetes target is unavailable in this session")
	}
	if p.PrivateRuntime == "fastsandbox" && host.Targets[selected].KVM != "advertised" {
		return fmt.Errorf("this Kubernetes target does not advertise KVM for Fast Sandbox. Check KVM on the worker or choose another execution environment")
	}
	if p.Router == "cloudflare" {
		if err := checkWorkerAccount(ctx, p.WorkerAccount); err != nil {
			return err
		}
	}
	progress("Checking Kubernetes permissions and runtime prerequisites")
	kube := func(step string, input []byte, args ...string) ([]byte, error) {
		return installExec(ctx, step, input, "kubectl", append([]string{"--context", p.Context}, args...)...)
	}
	if p.Execution == "opensandbox" && p.OpenSandboxURL == openSandboxDefaultURL {
		if _, err := kube("OpenSandbox runtime service is required", nil, "-n", "opensandbox-system", "get", "service", "opensandbox-server", "-o", "name"); err != nil {
			return err
		}
	}
	namespace := map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]string{"name": p.Name}}
	apply := func(step string, object map[string]any, args ...string) error {
		raw, err := json.Marshal(object)
		if err != nil {
			return err
		}
		_, err = kube(step, raw, args...)
		return err
	}
	if err := apply("apply namespace", namespace, "apply", "-f", "-"); err != nil {
		return err
	}
	secret := func(name, key, value string) error {
		got, err := kube("check required secret "+name, nil, "-n", p.Name, "get", "secret", name, "--ignore-not-found", "-o", "name")
		if err != nil || len(bytes.TrimSpace(got)) > 0 {
			return err
		}
		if value == "" {
			return fmt.Errorf("create secret %s with key %s in namespace %s, then retry", name, key, p.Name)
		}
		manifest := map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]string{"name": name, "namespace": p.Name},
			"type": "Opaque", "data": map[string]string{key: base64.StdEncoding.EncodeToString([]byte(value))}}
		return apply("create secret "+name, manifest, "create", "-f", "-")
	}
	if p.Execution == "opensandbox" {
		key := ""
		if p.OpenSandboxURL == openSandboxDefaultURL {
			// A runtime the wizard installed keeps its key in
			// opensandbox-system; reuse it so nobody copies it by hand.
			var err error
			if key, err = openSandboxKey(ctx, p.Context); err != nil {
				return err
			}
		}
		if err := secret(p.RuntimeSecret, "api-key", key); err != nil {
			return err
		}
	}
	if p.Execution != "opensandbox" || p.Overflow != "" {
		if err := secret(p.ProviderSecret, "api-key", providerKey); err != nil {
			return err
		}
	}
	_, token, _ := auth.NewToken()
	if err := secret(p.Name+"-operator", "bootstrap-token", token); err != nil {
		return err
	}
	if err := secret(p.Name+"-sealing", "secrets-key", secrets.NewKey()); err != nil {
		return err
	}
	progress("Preparing durable storage and applying the reviewed chart")
	volume := map[string]any{"accessModes": []string{"ReadWriteOnce"},
		"resources": map[string]any{"requests": map[string]string{"storage": "10Gi"}}}
	if p.StorageClass != "" {
		volume["storageClassName"] = p.StorageClass
	}
	pvc := map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": map[string]string{"name": p.Name + "-data", "namespace": p.Name}, "spec": volume}
	if err := apply("apply data volume", pvc, "apply", "-f", "-"); err != nil {
		return err
	}
	temp, err := os.MkdirTemp("", "differently-install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	chart, version, _, err := embeddedInstallChart()
	if err != nil {
		return err
	}
	chartPath, valuesPath := filepath.Join(temp, "differently-"+version+".tgz"), filepath.Join(temp, "values.yaml")
	if err := os.WriteFile(chartPath, chart, 0600); err != nil {
		return err
	}
	if err := os.WriteFile(valuesPath, []byte(plan.Values), 0600); err != nil {
		return err
	}
	_, err = installExec(ctx, "Helm deployment", nil, "helm", "upgrade", "--install", p.Name, chartPath, "--kube-context", p.Context, "--namespace", p.Name, "--values", valuesPath, "--wait", "--timeout", "8m")
	if err != nil {
		return err
	}
	progress("Checking the deployed control plane")
	_, err = kube("server readiness", nil, "-n", p.Name, "rollout", "status", "deployment/"+p.Name+"-server", "--timeout=120s")
	if err == nil && p.Router == "cloudflare" {
		return deployInstallWorker(ctx, plan, progress)
	}
	return err
}

func installWizardCmd() *cobra.Command {
	var headless struct{ exportFile, providerKeyFile, expected string }
	var noOpen bool
	root := &cobra.Command{Use: "install", Short: "Open the install wizard", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return serveInstallWizard(cmd, noOpen) }}
	root.Flags().BoolVar(&noOpen, "no-open", false, "print the local wizard address without opening a browser")
	for _, verb := range []string{"plan", "export", "deploy"} {
		action := &cobra.Command{Use: verb + " FILE", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			var req installRequest
			if err := yaml.UnmarshalStrict(raw, &req); err != nil {
				return err
			}
			plan, err := makeInstallPlan(req)
			if err != nil {
				return err
			}
			if headless.expected != "" && headless.expected != plan.ID {
				return fmt.Errorf("install plan changed since review")
			}
			switch verb {
			case "plan":
				return writeJSON(cmd.OutOrStdout(), plan)
			case "export":
				f, err := os.OpenFile(headless.exportFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
				if err != nil {
					return err
				}
				defer f.Close()
				return writeInstallExport(f, plan)
			}
			var key string
			if headless.providerKeyFile != "" {
				value, err := os.ReadFile(headless.providerKeyFile)
				if err != nil {
					return err
				}
				key = strings.TrimSpace(string(value))
			}
			run, cancel := context.WithTimeout(cmd.Context(), 12*time.Minute)
			defer cancel()
			return deployInstall(run, plan, key, load(), func(step string) { fmt.Fprintln(cmd.ErrOrStderr(), step) })
		}}
		action.Flags().StringVar(&headless.expected, "plan-id", "", "expected reviewed plan ID")
		if verb == "export" {
			action.Flags().StringVar(&headless.exportFile, "archive", "differently-install.zip", "write a new ZIP archive")
		}
		if verb == "deploy" {
			action.Flags().StringVar(&headless.providerKeyFile, "provider-key-file", "", "read a hosted API key from a private file")
		}
		root.AddCommand(action)
	}
	root.AddCommand(installFixCmd())
	return root
}
