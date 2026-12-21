package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/manifest"
)

// installFix is one step the wizard can take for the user when a cloud is not
// ready to receive Differently: turn on an API, register a resource
// provider, install the GKE auth plugin, connect kubectl to a cluster, or
// create a cluster. Discovery offers fixes; the server runs only a fix that
// discovery offers again for the same account when it is asked to run it,
// and it builds every command itself.
type installFix struct {
	ID       string     `json:"id"`
	Label    string     `json:"label"`
	Detail   string     `json:"detail"`
	Cluster  string     `json:"cluster,omitempty"`
	Location string     `json:"location,omitempty"`
	Context  string     `json:"context,omitempty"`
	Commands [][]string `json:"commands,omitempty"`
	// Defaults prefill the create form: cluster name, location and, on
	// Azure, the resource group.
	Defaults map[string]string `json:"defaults,omitempty"`
	// Link, Setup and Steps are an approval step's (fixBootstrap): the
	// cloud console's link, the value to paste there, and what to do.
	Link  string   `json:"link,omitempty"`
	Setup string   `json:"setup,omitempty"`
	Steps []string `json:"steps,omitempty"`
}

const (
	fixEnableAPI        = "enable-api"
	fixRegisterProvider = "register-provider"
	fixAuthPlugin       = "install-auth-plugin"
	fixConnect          = "connect-cluster"
	fixCreate           = "create-cluster"
	fixOpenSandbox      = "install-opensandbox"
)

// installFixRequest asks the wizard to run one offered fix.
type installFixRequest struct {
	Cloud         string `json:"cloud"`
	Account       string `json:"account"`
	Identity      string `json:"identity,omitempty"`
	Fix           string `json:"fix"`
	Cluster       string `json:"cluster,omitempty"`
	Location      string `json:"location,omitempty"`
	ResourceGroup string `json:"resourceGroup,omitempty"`
}

var (
	installClusterName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,38}[a-z0-9]$`)
	installLocation    = regexp.MustCompile(`^[a-z][a-z0-9-]{1,38}[a-z0-9]$`)
	installGroupName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.()-]{0,88}[A-Za-z0-9_()-]$`)
)

// installListProblem turns a failed cluster listing into what the user can do
// about it, offering a fix when the wizard can take that step itself.
func installListProblem(host *installHost, err error) {
	reason := "the cloud CLI returned no cluster list"
	if err != nil {
		reason = err.Error()
	}
	lower := strings.ToLower(reason)
	switch {
	case host.Platform == "gcp" && (strings.Contains(lower, "has not been used in project") ||
		strings.Contains(lower, "service_disabled") || strings.Contains(lower, "api is disabled") ||
		(strings.Contains(lower, "container.googleapis.com") && strings.Contains(lower, "disabled"))):
		host.Message = "The Kubernetes Engine API is turned off in project " + installAccountLabel(*host) + "."
		host.Fixes = append(host.Fixes, installFix{ID: fixEnableAPI, Label: "Turn on Kubernetes Engine API",
			Detail:   "Runs gcloud to enable container.googleapis.com in " + host.Account + ". It can take a minute to take effect.",
			Commands: [][]string{gcpEnableAPI(host.Account, host.Identity)}})
	case host.Platform == "azure" && (strings.Contains(lower, "missingsubscriptionregistration") ||
		strings.Contains(lower, "not registered to use namespace")):
		host.Message = "This Azure subscription is not registered for AKS (Microsoft.ContainerService)."
		host.Fixes = append(host.Fixes, installFix{ID: fixRegisterProvider, Label: "Register AKS for this subscription",
			Detail:   "Runs az to register the Microsoft.ContainerService resource provider. It can take a few minutes.",
			Commands: [][]string{azureRegisterProvider(host.Account)}})
	case strings.Contains(lower, "billing"):
		host.Message = "Billing is not enabled for " + installAccountLabel(*host) + ". Link a billing account in the cloud console, then refresh."
	case strings.Contains(lower, "permission") || strings.Contains(lower, "authorizationfailed") || strings.Contains(lower, "403"):
		host.Message = "Your CLI account cannot list Kubernetes clusters in " + installAccountLabel(*host) + ". Ask for cluster viewer access or choose another destination. The CLI said: " + toolProblem(err)
	case strings.Contains(lower, "reauthentication") || strings.Contains(lower, "refresh token") || strings.Contains(lower, "az login") || strings.Contains(lower, "expired"):
		host.Message = "Your CLI sign-in expired. Sign in again, then refresh."
		host.SignInExpired = true
	default:
		host.Message = "Could not list Kubernetes clusters in " + installAccountLabel(*host) + ". The CLI said: " + toolProblem(err)
	}
}

// installAccountLabel names the selected project or subscription the way
// the user knows it.
func installAccountLabel(host installHost) string {
	for _, account := range host.Accounts {
		if account.ID == host.Account && account.Name != "" && account.Name != account.ID {
			return account.Name + " (" + account.ID + ")"
		}
	}
	return host.Account
}

func gcpEnableAPI(project, identity string) []string {
	return gcpEnableService("container.googleapis.com", project, identity)
}

// gcpEnableService turns on one Google API in a Google Cloud project as the
// given gcloud account. The install wizard and the Cloud resources page
// build their steps with it.
func gcpEnableService(service, project, identity string) []string {
	return []string{"gcloud", "services", "enable", service, "--project=" + project, "--account=" + identity, "--quiet"}
}

func azureRegisterProvider(subscription string) []string {
	return []string{"az", "provider", "register", "--namespace", "Microsoft.ContainerService", "--subscription", subscription, "--wait", "--only-show-errors"}
}

func installConnectCommand(host installHost, cluster, location, group string) []string {
	if host.Platform == "azure" {
		return []string{"az", "aks", "get-credentials", "--resource-group", group, "--name", cluster, "--subscription", host.Account, "--only-show-errors"}
	}
	return []string{"gcloud", "container", "clusters", "get-credentials", cluster, "--location=" + location, "--project=" + host.Account, "--account=" + host.Identity, "--quiet"}
}

// installCreateCommands is the whole reviewed sequence for a new cluster.
// It enables the API (or registers the provider) first, because both are
// idempotent and a fresh project or subscription usually needs them.
func installCreateCommands(host installHost, cluster, location, group string) [][]string {
	return clusterCreateCommands(host, clusterShape{Name: cluster, Location: location, Group: group, CreateGroup: true})
}

// clusterShape is what a new cluster looks like. Empty fields take the
// wizard's defaults: two nodes of the standard size.
type clusterShape struct {
	Name, Location, Group string
	MachineType           string
	Nodes                 int
	// Labels become GKE resource labels or Azure tags on what is created.
	Labels map[string]string
	// CreateGroup creates (or updates) the Azure resource group first.
	CreateGroup bool
	// Network is an existing network the cluster joins; nil leaves the
	// network to the cloud's default (infra_network.go).
	Network *manifest.Network
}

// clusterCreateCommands builds the create sequence for either cloud from one
// shape, so the wizard and the infrastructure file make the same cluster.
func clusterCreateCommands(host installHost, shape clusterShape) [][]string {
	nodes := shape.Nodes
	if nodes == 0 {
		nodes = 2
	}
	keys := slices.Sorted(maps.Keys(shape.Labels))
	if host.Platform == "azure" {
		machine := cmp.Or(shape.MachineType, "Standard_D4s_v5")
		var tags []string
		for _, key := range keys {
			tags = append(tags, key+"="+shape.Labels[key])
		}
		withTags := func(args []string) []string {
			if len(tags) == 0 {
				return args
			}
			return append(append(args, "--tags"), tags...)
		}
		commands := [][]string{azureRegisterProvider(host.Account)}
		if shape.CreateGroup {
			commands = append(commands, withTags([]string{"az", "group", "create", "--name", shape.Group, "--location", shape.Location,
				"--subscription", host.Account, "--output", "none", "--only-show-errors"}))
		}
		create := []string{"az", "aks", "create", "--resource-group", shape.Group, "--name", shape.Name, "--location", shape.Location, "--subscription", host.Account,
			"--node-count", strconv.Itoa(nodes), "--node-vm-size", machine, "--network-plugin", "azure", "--network-plugin-mode", "overlay",
			"--network-dataplane", "cilium", "--no-ssh-key", "--output", "none", "--only-show-errors"}
		if n := shape.Network; n != nil {
			// The nodes join the existing subnet; az gives the cluster's
			// identity Network Contributor on it, as the rendered files do.
			_, subnet, _ := aksNetworkIDs(host.Account, shape.Group, n)
			pods, services, dns := manifest.AzureOverlay(n)
			create = append(create, "--vnet-subnet-id", subnet, "--pod-cidr", pods, "--service-cidr", services, "--dns-service-ip", dns)
		}
		return append(commands, withTags(create), installConnectCommand(host, shape.Name, shape.Location, shape.Group))
	}
	create := []string{"gcloud", "container", "clusters", "create", shape.Name, "--location=" + shape.Location, "--project=" + host.Account, "--account=" + host.Identity,
		"--num-nodes=" + strconv.Itoa(nodes), "--machine-type=" + cmp.Or(shape.MachineType, "e2-standard-4"), "--release-channel=regular", "--enable-dataplane-v2",
		"--workload-pool=" + host.Account + ".svc.id.goog"}
	if n := shape.Network; n != nil {
		network, subnetwork := gkeNetworkPaths(host.Account, shape.Location, n)
		create = append(create, "--enable-ip-alias", "--network="+network, "--subnetwork="+subnetwork,
			"--cluster-secondary-range-name="+n.PodRange, "--services-secondary-range-name="+n.ServiceRange)
	}
	if len(keys) > 0 {
		var labels []string
		for _, key := range keys {
			labels = append(labels, key+"="+shape.Labels[key])
		}
		create = append(create, "--labels="+strings.Join(labels, ","))
	}
	return [][]string{
		gcpEnableAPI(host.Account, host.Identity),
		append(create, "--quiet"),
		installConnectCommand(host, shape.Name, shape.Location, shape.Group),
	}
}

func installCreateFix(host installHost) installFix {
	defaults := map[string]string{"cluster": "differently", "location": "us-central1-a"}
	detail := "Creates a GKE Standard cluster in " + host.Account + " with two e2-standard-4 nodes and Dataplane V2 (NetworkPolicy), then connects kubectl to it. " +
		"Google bills the nodes and the GKE cluster fee to this project until you delete the cluster. Creation takes about 5–10 minutes."
	if host.Platform == "azure" {
		defaults = map[string]string{"cluster": "differently", "location": "eastus", "resourceGroup": "differently"}
		detail = "Creates an AKS cluster with two Standard_D4s_v5 nodes and Cilium (NetworkPolicy) in a resource group of this subscription, then connects kubectl to it. " +
			"Azure bills the nodes to this subscription until you delete the cluster. Creation takes about 5–15 minutes."
	}
	fix := installFix{ID: fixCreate, Label: "Create a Kubernetes cluster", Detail: detail, Defaults: defaults}
	fix.Commands = installCreateCommands(host, defaults["cluster"], defaults["location"], defaults["resourceGroup"])
	return fix
}

// resolveInstallFix checks a request against what discovery offers now for
// the same account and returns the commands to run.
func resolveInstallFix(ctx context.Context, req installFixRequest) (installFix, [][]string, error) {
	if req.Fix == fixBootstrap {
		return installFix{}, nil, fmt.Errorf("this step happens in the cloud's console, not here: open its link and approve it there")
	}
	if req.Cloud != "gcp" && req.Cloud != "azure" {
		return installFix{}, nil, fmt.Errorf("choose Azure or Google Cloud")
	}
	if req.Account == "" || !installNamePart.MatchString(req.Account) {
		return installFix{}, nil, fmt.Errorf("choose a project or subscription first")
	}
	host := installCloudHost(ctx, req.Cloud, installCloudSelection{Platform: req.Cloud, Account: req.Account, Identity: req.Identity})
	if !host.SignedIn || host.Account != req.Account || (req.Identity != "" && host.Identity != req.Identity) {
		return installFix{}, nil, fmt.Errorf("the selected cloud account is not available in this session. Sign in again and refresh")
	}
	index := slices.IndexFunc(host.Fixes, func(f installFix) bool {
		perCluster := req.Fix == fixConnect || req.Fix == fixOpenSandbox
		return f.ID == req.Fix && (!perCluster || (f.Cluster == req.Cluster && f.Location == req.Location))
	})
	if index < 0 {
		return installFix{}, nil, fmt.Errorf("this step is no longer needed or available. Refresh connections")
	}
	fix := host.Fixes[index]
	if req.Fix != fixCreate {
		return fix, fix.Commands, nil
	}
	if !installClusterName.MatchString(req.Cluster) {
		return fix, nil, fmt.Errorf("use a cluster name with 2–40 lowercase letters, digits or hyphens, starting with a letter")
	}
	if !installLocation.MatchString(req.Location) {
		return fix, nil, fmt.Errorf("use a location such as us-central1-a or eastus")
	}
	if req.Cloud == "azure" && !installGroupName.MatchString(req.ResourceGroup) {
		return fix, nil, fmt.Errorf("use a resource group name with letters, digits, hyphens, underscores or periods")
	}
	if req.Cloud == "gcp" {
		req.ResourceGroup = ""
	}
	return fix, installCreateCommands(host, req.Cluster, req.Location, req.ResourceGroup), nil
}

// installFixTools are the only programs a setup step may run. The program
// comes from this table, never from a request.
var installFixTools = map[string]string{"gcloud": "gcloud", "az": "az", "helm": "helm", "kubectl": "kubectl"}

// runInstallFix runs a resolved fix's commands in order, reporting each.
func runInstallFix(ctx context.Context, fix installFix, commands [][]string, progress func(string)) error {
	if fix.ID == fixOpenSandbox {
		if err := installOpenSandbox(ctx, fix.Context, nil, progress); err != nil {
			return err
		}
		progress(fix.Label + ": done")
		return nil
	}
	for _, command := range commands {
		if len(command) == 0 {
			return fmt.Errorf("empty setup command")
		}
		tool, ok := installFixTools[command[0]]
		if !ok {
			return fmt.Errorf("setup steps cannot run %s", command[0])
		}
		progress(installFixStep(command))
		if _, err := installExec(ctx, installFixStep(command), nil, tool, command[1:]...); err != nil {
			return err
		}
	}
	progress(fix.Label + ": done")
	return nil
}

func installFixStep(command []string) string {
	words := []string{}
	for _, word := range command {
		if strings.HasPrefix(word, "-") {
			break
		}
		words = append(words, word)
	}
	return "Running " + strings.Join(words, " ")
}

func installFixTimeout(fix string) time.Duration {
	if fix == fixCreate || fix == fixOpenSandbox {
		return 30 * time.Minute
	}
	return 10 * time.Minute
}

func (s *installWizardSession) fixRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /local/install/fix", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		writeLocalJSON(w, s.fix)
	})
	mux.HandleFunc("POST /local/install/fix", func(w http.ResponseWriter, r *http.Request) {
		var req installFixRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			installReply(w, 400, fmt.Errorf("invalid setup request"))
			return
		}
		if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
			installReply(w, 400, fmt.Errorf("provide one setup request"))
			return
		}
		s.mu.Lock()
		running := s.fix.Status == "running"
		s.mu.Unlock()
		if running {
			installReply(w, 409, fmt.Errorf("a setup step is running"))
			return
		}
		fix, commands, err := resolveInstallFix(r.Context(), req)
		if err != nil {
			installReply(w, 409, err)
			return
		}
		s.mu.Lock()
		if s.fix.Status == "running" {
			s.mu.Unlock()
			installReply(w, 409, fmt.Errorf("a setup step is running"))
			return
		}
		s.fix = installJob{PlanID: req.Fix, Status: "running", Steps: []string{"Started: " + fix.Label}}
		s.mu.Unlock()
		go func() {
			ctx, cancel := context.WithTimeout(s.ctx, installFixTimeout(req.Fix))
			defer cancel()
			err := runInstallFix(ctx, fix, commands, func(step string) {
				s.mu.Lock()
				defer s.mu.Unlock()
				s.fix.Steps = append(s.fix.Steps, step)
			})
			s.mu.Lock()
			defer s.mu.Unlock()
			s.fix.Status = "ready"
			if err != nil {
				s.fix.Status, s.fix.Error = "failed", err.Error()
			}
		}()
		writeLocalJSON(w, map[string]any{"started": true, "commands": commands})
	})
}

// installFixCmd is the CLI form of the wizard's setup steps, for people and
// agents working without the browser.
func installFixCmd() *cobra.Command {
	var req installFixRequest
	var list, yes bool
	cmd := &cobra.Command{
		Use:   "prepare [FIX]",
		Short: "Show or run the steps that make a cloud ready: enable-api, register-provider, install-auth-plugin, connect-cluster, create-cluster, install-opensandbox",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			host := installCloudHost(cmd.Context(), req.Cloud, installCloudSelection{Platform: req.Cloud, Account: req.Account, Identity: req.Identity})
			if len(args) == 0 || list {
				return writeJSON(cmd.OutOrStdout(), host)
			}
			if req.Account == "" {
				req.Account, req.Identity = host.Account, host.Identity
			}
			req.Fix = args[0]
			fix, commands, err := resolveInstallFix(cmd.Context(), req)
			if err != nil {
				return err
			}
			for _, command := range commands {
				fmt.Fprintln(cmd.OutOrStdout(), strings.Join(command, " "))
			}
			if !yes {
				// Exit 3: nothing ran, which a script must not take for done.
				return notApplied(errors.New("nothing was run: review the commands above, then run again with --yes to run them"))
			}
			run, cancel := context.WithTimeout(cmd.Context(), installFixTimeout(req.Fix))
			defer cancel()
			return runInstallFix(run, fix, commands, func(step string) { fmt.Fprintln(cmd.ErrOrStderr(), step) })
		},
	}
	cmd.Flags().StringVar(&req.Cloud, "cloud", "gcp", "gcp or azure")
	cmd.Flags().StringVar(&req.Account, "account", "", "Google Cloud project or Azure subscription ID")
	cmd.Flags().StringVar(&req.Identity, "identity", "", "Google Cloud CLI account (default: the active one)")
	cmd.Flags().StringVar(&req.Cluster, "cluster", "", "cluster name (connect-cluster, create-cluster, install-opensandbox)")
	cmd.Flags().StringVar(&req.Location, "location", "", "zone or region (connect-cluster, create-cluster, install-opensandbox)")
	cmd.Flags().StringVar(&req.ResourceGroup, "resource-group", "", "Azure resource group (create-cluster)")
	cmd.Flags().BoolVar(&list, "list", false, "print discovery with the offered steps as JSON")
	cmd.Flags().BoolVar(&yes, "yes", false, "run the printed commands")
	return cmd
}
