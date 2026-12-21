package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/platform"
)

// discover looks at the tools already installed and signed in on this
// machine (gcloud, kubectl, helm, docker, az, aws) and says what they can
// see and what Differently could run on it. It needs no Differently server,
// it only reads, and it uses each tool's own session: Differently never sees
// a cloud credential.

const docsBase = "https://different-ai.github.io/differently/docs/"

// toolTimeout bounds one external command. A cluster that does not answer
// must not hold the whole report.
const toolTimeout = 10 * time.Second

// toolRun runs one external command and returns its standard output.
// Tests replace it and toolLook with fakes.
var (
	toolRun  func(ctx context.Context, name string, args ...string) (string, error)
	toolLook = exec.LookPath
)

// toolRun is set here and not by its declaration: execTool reads a
// release's history through it before it runs helm upgrade again
// (helmUntouched), a cycle a variable's initializer may not have.
func init() { toolRun = execTool }

func execTool(ctx context.Context, name string, args ...string) (string, error) {
	if practiceRun != nil {
		return "", errPracticeOnly
	}
	started := time.Now()
	for attempt := 1; ; attempt++ {
		out, errOut, err := execToolOnce(ctx, name, args)
		if err == nil {
			return out, nil
		}
		// A read of a cluster whose connection broke on the way is asked
		// again (transient.go).
		if !tryAgain(ctx, attempt, name, args, errOut+"\n"+err.Error(), started) {
			return "", err
		}
	}
}

// execToolOnce runs the command once, within toolTimeout, and returns its
// standard output and error.
func execToolOnce(ctx context.Context, name string, args []string) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	var out, errOut bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", errOut.String(), fmt.Errorf("no answer in %s", toolTimeout)
		}
		if msg := firstLine(errOut.String()); msg != "" {
			return "", errOut.String(), errors.New(msg)
		}
		return "", errOut.String(), err
	}
	return out.String(), errOut.String(), nil
}

// toolProblem is a tool's complaint, short enough for one table cell.
func toolProblem(err error) string {
	msg := err.Error()
	if r := []rune(msg); len(r) > 100 {
		msg = string(r[:100]) + "..."
	}
	return msg
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

type toolFinding struct {
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
	Version   string `json:"version,omitempty"`
	// PointedAt is the account, project, context or daemon the tool uses now.
	PointedAt string `json:"pointedAt,omitempty"`
	Note      string `json:"note,omitempty"`
}

type foundResource struct {
	Tool   string `json:"tool"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"`
}

type possibility struct {
	What string `json:"what"`
	Why  string `json:"why"`
	Next string `json:"next"`
}

// serviceFinding is whether a signed-in account can use its cloud's
// container service, where a stack with runsOn: ecs, cloud-run or
// container-apps would run.
type serviceFinding struct {
	Platform platform.Name `json:"platform"`
	Account  string        `json:"account"`
	// Usable says the service's API is on and the account may call it.
	Usable bool   `json:"usable"`
	Detail string `json:"detail"`
	Next   string `json:"next,omitempty"`
}

type discovery struct {
	Tools    []toolFinding   `json:"tools"`
	Found    []foundResource `json:"found"`
	Possible []possibility   `json:"possible"`
	// Services are the container services the signed-in accounts reach.
	Services []serviceFinding `json:"services"`
	// Commands is every external command that was run, as typed.
	Commands []string `json:"commands"`
}

// discoverer collects one report. Every external command goes through run,
// so the report can list exactly what was executed.
type discoverer struct {
	ctx context.Context
	d   discovery
}

func (x *discoverer) run(name string, args ...string) (string, error) {
	x.d.Commands = append(x.d.Commands, name+" "+strings.Join(args, " "))
	return toolRun(x.ctx, name, args...)
}

func (x *discoverer) found(tool, kind, name, detail string) {
	x.d.Found = append(x.d.Found, foundResource{Tool: tool, Kind: kind, Name: name, Detail: detail})
}

func (x *discoverer) service(n platform.Name, account string, usable bool, detail, next string) {
	x.d.Services = append(x.d.Services, serviceFinding{Platform: n, Account: account, Usable: usable, Detail: detail, Next: next})
}

func (x *discoverer) possible(what, why, next string) {
	x.d.Possible = append(x.d.Possible, possibility{What: what, Why: why, Next: next})
}

// tool records a tool as installed or not; it reports whether to go on.
func (x *discoverer) tool(name string) (*toolFinding, bool) {
	x.d.Tools = append(x.d.Tools, toolFinding{Name: name})
	t := &x.d.Tools[len(x.d.Tools)-1]
	if _, err := toolLook(name); err != nil {
		return t, false
	}
	t.Installed = true
	return t, true
}

func discover(ctx context.Context) discovery {
	x := &discoverer{ctx: ctx, d: discovery{Found: []foundResource{}, Possible: []possibility{}, Services: []serviceFinding{}}}
	dockerUp := x.docker()
	clusters := x.gcloud()
	clusters = append(clusters, x.aws()...)
	x.kubectl(clusters)
	x.helm()
	x.az()
	if !dockerUp && len(x.d.Possible) == 0 {
		x.possible("Try Differently on this machine in dev mode",
			"you can explore application setup locally or try trusted sandbox commands in dev mode without isolation",
			"differently run -- echo hello   (starts a local server for the command; "+docsBase+"guides/quickstart/)")
	}
	return x.d
}

func (x *discoverer) docker() (up bool) {
	t, ok := x.tool("docker")
	if !ok {
		return false
	}
	if v, err := x.run("docker", "--version"); err == nil {
		t.Version = strings.TrimSuffix(strings.TrimPrefix(firstLine(v), "Docker version "), ",")
		if i := strings.IndexByte(t.Version, ','); i >= 0 {
			t.Version = t.Version[:i]
		}
	}
	v, err := x.run("docker", "info", "--format", "{{.ServerVersion}}")
	if err != nil || firstLine(v) == "" {
		t.Note = "no Docker daemon answers; start one to run the stack here"
		return false
	}
	t.PointedAt = "a running daemon, version " + firstLine(v)
	x.found("docker", "Docker host", "this machine", "daemon "+firstLine(v))
	x.possible("Run the whole stack on this Docker host",
		"a Docker daemon is running: one Compose file starts OpenSandbox and Differently, with no database to run",
		docsBase+"deploy/docker/")
	return true
}

// cloudCluster is a managed cluster a cloud CLI lists, with the kubectl
// context its credentials command creates and that command.
type cloudCluster struct {
	Kind, Name, Context, Fetch string
}

func (x *discoverer) gcloud() []cloudCluster {
	t, ok := x.tool("gcloud")
	if !ok {
		return nil
	}
	if v, err := x.run("gcloud", "version", "--format=json"); err == nil {
		var ver map[string]any
		if json.Unmarshal([]byte(v), &ver) == nil {
			t.Version, _ = ver["Google Cloud SDK"].(string)
		}
	}
	out, err := x.run("gcloud", "config", "list", "--format=json")
	if err != nil {
		t.Note = "could not read its configuration: " + toolProblem(err)
		return nil
	}
	var cfg struct {
		Core struct{ Account, Project string } `json:"core"`
	}
	_ = json.Unmarshal([]byte(out), &cfg)
	if cfg.Core.Account == "" {
		t.Note = "not signed in; run: gcloud auth login"
		return nil
	}
	t.PointedAt = "account " + cfg.Core.Account
	if cfg.Core.Project == "" {
		t.Note = "no project set; run: gcloud config set project <id>"
		return nil
	}
	project := cfg.Core.Project
	t.PointedAt += ", project " + project
	defer x.cloudRun(project)

	out, err = x.run("gcloud", "container", "clusters", "list", "--project", project, "--format=json")
	if err != nil {
		t.Note = "could not list GKE clusters: " + toolProblem(err)
		if strings.Contains(strings.ToLower(err.Error()), "auth") {
			t.Note = "the sign-in has expired; run: gcloud auth login"
		}
		return nil
	}
	var list []struct {
		Name, Location, Status string
		CurrentNodeCount       int
		Autopilot              struct{ Enabled bool }
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Note = "could not read the GKE cluster list"
		return nil
	}
	var clusters []cloudCluster
	for _, c := range list {
		mode := fmt.Sprintf("%d nodes", c.CurrentNodeCount)
		if c.Autopilot.Enabled {
			mode = "Autopilot"
		}
		x.found("gcloud", "GKE cluster", c.Name, strings.Join([]string{c.Location, mode, strings.ToLower(c.Status)}, ", "))
		// A GKE context is named gke_<project>_<location>_<cluster>.
		clusters = append(clusters, cloudCluster{Kind: "GKE", Name: c.Name, Context: "gke_" + project + "_" + c.Location + "_" + c.Name,
			Fetch: fmt.Sprintf("gcloud container clusters get-credentials %s --location %s --project %s", c.Name, c.Location, project)})
	}
	if len(clusters) == 0 {
		x.possible("Run Differently on two Compute Engine VMs in project "+project,
			"gcloud is signed in and the project has no GKE cluster; this layout is documented but has not been run",
			docsBase+"deploy/gcp-vms/")
	}
	return clusters
}

func (x *discoverer) kubectl(clusters []cloudCluster) {
	t, ok := x.tool("kubectl")
	if !ok {
		if len(clusters) > 0 {
			x.possible("Install kubectl to look inside your "+clusters[0].Kind+" clusters",
				"your cloud CLI lists clusters, but what is installed on them is read with kubectl", "https://kubernetes.io/docs/tasks/tools/")
		}
		return
	}
	if v, err := x.run("kubectl", "version", "--client", "-o", "json"); err == nil {
		var ver struct {
			ClientVersion struct{ GitVersion string } `json:"clientVersion"`
		}
		if json.Unmarshal([]byte(v), &ver) == nil {
			t.Version = strings.TrimPrefix(ver.ClientVersion.GitVersion, "v")
		}
	}
	current := ""
	if v, err := x.run("kubectl", "config", "current-context"); err == nil {
		current = firstLine(v)
	}
	if v, err := x.run("kubectl", "config", "get-contexts", "-o", "name"); err == nil {
		for _, name := range strings.Fields(v) {
			detail := ""
			if name == current {
				detail = "current"
			}
			x.found("kubectl", "Kubernetes context", name, detail)
		}
	}
	for _, c := range clusters {
		if current == c.Context {
			continue
		}
		x.possible("Look inside "+c.Kind+" cluster "+c.Name,
			"kubectl is not pointed at it, so what it already runs is unknown",
			c.Fetch+"   then: differently discover")
	}
	if current == "" {
		t.Note = "no current context"
		return
	}
	t.PointedAt = "context " + current

	out, err := x.run("kubectl", "--request-timeout=5s", "get", "crd", "-o", "name")
	if err != nil {
		t.Note = "the cluster did not answer: " + toolProblem(err)
		return
	}
	crds := strings.ToLower(out)
	hasOpenSandbox := strings.Contains(crds, "batchsandbox")
	hasAgentSandbox := strings.Contains(crds, ".agents.x-k8s.io")
	hasPodSnapshots := strings.Contains(crds, ".podsnapshot.gke.io")
	if hasOpenSandbox {
		x.found("kubectl", "Sandbox runtime", "OpenSandbox", "in context "+current)
		x.possible("Register the OpenSandbox on "+current+" as a private pool",
			"its resource definitions are installed there; OpenSandbox is the default private runtime",
			docsBase+"guides/opensandbox-pools/")
	}
	if hasAgentSandbox {
		detail, why := "in context "+current, "its resource definitions are installed there; the adapter is experimental and needs a server built with -tags experimental_adapters"
		next := docsBase + "providers/agent-sandbox/"
		if hasPodSnapshots {
			detail += ", with GKE Pod Snapshots"
			why += "; Pod Snapshots add pause, resume and snapshots, tested with fakes and not yet run on GKE"
			next = docsBase + "providers/gke-agent-sandbox/"
		}
		x.found("kubectl", "Sandbox runtime", "agent-sandbox", detail)
		x.possible("Register agent-sandbox on "+current+" as a pool", why, next)
	}
	if !hasOpenSandbox && !hasAgentSandbox {
		x.possible("Install OpenSandbox and Differently on "+current+" with Helm",
			"the cluster answers and has no sandbox runtime Differently knows",
			docsBase+"deploy/kubernetes/")
	}
	x.possible("Plan an application stack on "+current,
		"kubectl can read this cluster; review a compatible Helm chart and its database, cache or storage needs with differently diff",
		docsBase+"stacks/deploy/")
}

func (x *discoverer) helm() {
	t, ok := x.tool("helm")
	if !ok {
		return
	}
	if v, err := x.run("helm", "version", "--short"); err == nil {
		t.Version = strings.TrimPrefix(firstLine(v), "v")
		if i := strings.IndexByte(t.Version, '+'); i >= 0 {
			t.Version = t.Version[:i]
		}
	}
}

func (x *discoverer) az() {
	t, ok := x.tool("az")
	if !ok {
		return
	}
	if v, err := x.run("az", "version", "-o", "json"); err == nil {
		var ver map[string]any
		if json.Unmarshal([]byte(v), &ver) == nil {
			t.Version, _ = ver["azure-cli"].(string)
		}
	}
	out, err := x.run("az", "account", "show", "-o", "json")
	if err != nil {
		t.Note = "not signed in; run: az login"
		return
	}
	var acct struct {
		Name string
		User struct{ Name string }
	}
	_ = json.Unmarshal([]byte(out), &acct)
	t.PointedAt = "account " + acct.User.Name + ", subscription " + acct.Name
	t.Note = "resources are not listed yet"
	x.containerApps(acct.Name)
	x.possible("Run Differently on Azure VMs in subscription "+acct.Name,
		"az is signed in; this layout (k3s, OpenSandbox with microVMs, managed Postgres) ran on 2026-10-29",
		docsBase+"deploy/azure-vms/")
}

func (x *discoverer) aws() []cloudCluster {
	t, ok := x.tool("aws")
	if !ok {
		return nil
	}
	if v, err := x.run("aws", "--version"); err == nil {
		t.Version = strings.TrimPrefix(strings.Fields(firstLine(v) + " ")[0], "aws-cli/")
	}
	out, err := x.run("aws", "sts", "get-caller-identity", "--output", "json", "--no-cli-pager")
	var id struct{ Account, Arn string }
	if err != nil || json.Unmarshal([]byte(out), &id) != nil || id.Account == "" {
		t.Note = "not signed in; run: aws configure or aws sso login"
		if err != nil && strings.Contains(strings.ToLower(err.Error()), "expired") {
			t.Note = "the sign-in has expired; run: aws sso login"
		}
		return nil
	}
	t.PointedAt = "account " + id.Account
	region := ""
	if v, err := x.run("aws", "configure", "get", "region"); err == nil {
		region = firstLine(v)
	}
	if region == "" {
		t.Note = "no region set; run: aws configure set region <region>"
		return nil
	}
	t.PointedAt += ", region " + region
	defer x.ecs(id.Account, region)

	out, err = x.run("aws", "eks", "list-clusters", "--region", region, "--output", "json", "--no-cli-pager")
	var list struct{ Clusters []string }
	if err != nil {
		t.Note = "could not list EKS clusters: " + toolProblem(err)
		return nil
	}
	if json.Unmarshal([]byte(out), &list) != nil {
		t.Note = "could not read the EKS cluster list"
		return nil
	}
	partition := "aws"
	if parts := strings.SplitN(id.Arn, ":", 3); len(parts) == 3 && strings.HasPrefix(parts[1], "aws") {
		partition = parts[1]
	}
	var clusters []cloudCluster
	for _, name := range list.Clusters {
		x.found("aws", "EKS cluster", name, region)
		// aws eks update-kubeconfig names the context after the cluster's ARN.
		clusters = append(clusters, cloudCluster{Kind: "EKS", Name: name,
			Context: "arn:" + partition + ":eks:" + region + ":" + id.Account + ":cluster/" + name,
			Fetch:   fmt.Sprintf("aws eks update-kubeconfig --name %s --region %s", name, region)})
	}
	if len(clusters) == 0 {
		x.possible("Run Differently on two EC2 instances in account "+id.Account,
			"aws is signed in and "+region+" has no EKS cluster; this layout is documented but has not been run",
			docsBase+"deploy/aws-vms/")
	}
	return clusters
}

// The container services: is the API on, and may the signed-in account
// call it? Each check reads only. Whether the account may create what a
// platform's recipe creates is checked by that platform, when it is built.

// cloudRun checks Cloud Run in gcloud's project.
func (x *discoverer) cloudRun(project string) {
	account := "project " + project
	out, err := x.run("gcloud", "services", "list", "--enabled", "--project", project, "--filter=config.name=run.googleapis.com", "--format=value(config.name)")
	if err != nil {
		x.service(platform.CloudRun, account, false, "could not read the project's APIs: "+toolProblem(err), "")
		return
	}
	if !strings.Contains(out, "run.googleapis.com") {
		x.service(platform.CloudRun, account, false, "the Cloud Run Admin API (run.googleapis.com) is not enabled",
			"gcloud services enable run.googleapis.com --project "+project)
		return
	}
	if _, err := x.run("gcloud", "run", "services", "list", "--project", project, "--limit=1", "--format=value(metadata.name)", "--quiet"); err != nil {
		x.service(platform.CloudRun, account, false, "run.googleapis.com is enabled, and the account may not use it: "+toolProblem(err),
			"an owner of the project grants the account a Cloud Run role, such as roles/run.admin")
		return
	}
	x.service(platform.CloudRun, account, true, "run.googleapis.com is enabled and the account can call it", "")
}

// ecs checks ECS in the AWS CLI's account and region. AWS has no switch
// for an API: the call answers whether the identity may use it.
func (x *discoverer) ecs(accountID, region string) {
	account := "account " + accountID + ", " + region
	if _, err := x.run("aws", "ecs", "list-clusters", "--region", region, "--max-items", "1", "--output", "json", "--no-cli-pager"); err != nil {
		next := ""
		if strings.Contains(strings.ToLower(err.Error()), "accessdenied") || strings.Contains(strings.ToLower(err.Error()), "not authorized") {
			next = "an administrator of the account grants the identity ECS permissions, such as the policy AmazonECS_FullAccess"
		}
		x.service(platform.ECS, account, false, "the identity may not call ECS: "+toolProblem(err), next)
		return
	}
	x.service(platform.ECS, account, true, "the identity can call ECS in "+region, "")
}

// containerApps checks Container Apps in az's subscription: the resource
// provider is registered, and the account may read its environments.
func (x *discoverer) containerApps(subscription string) {
	account := "subscription " + subscription
	out, err := x.run("az", "provider", "show", "--namespace", "Microsoft.App", "--query", "registrationState", "-o", "tsv", "--only-show-errors")
	if err != nil {
		x.service(platform.ContainerApps, account, false, "could not read the subscription's resource providers: "+toolProblem(err), "")
		return
	}
	if state := firstLine(out); state != "Registered" {
		x.service(platform.ContainerApps, account, false, "the resource provider Microsoft.App is "+orDash(strings.ToLower(state)),
			"az provider register --namespace Microsoft.App")
		return
	}
	if _, err := x.run("az", "rest", "--method", "get", "--url", "/subscriptions/{subscriptionId}/providers/Microsoft.App/managedEnvironments?api-version=2024-03-01", "--only-show-errors"); err != nil {
		x.service(platform.ContainerApps, account, false, "Microsoft.App is registered, and the account may not use it: "+toolProblem(err),
			"an owner of the subscription grants the account a role that covers Microsoft.App, such as Contributor")
		return
	}
	x.service(platform.ContainerApps, account, true, "Microsoft.App is registered and the account can call it", "")
}

func discoverCmd() *cobra.Command {
	var showCommands bool
	cmd := &cobra.Command{
		Use:   "discover",
		Short: "See what your cloud tools can reach and what Differently could run there",
		Long: `Looks at the tools installed and signed in on this machine (gcloud, kubectl,
helm, docker, az, aws), lists what they can see, and says which Differently
setups are possible from here.

It needs no Differently server and changes nothing. Every command it runs
only reads, through each tool's own session, and --show-commands lists them.

Discovery lists GKE clusters in gcloud's current project, EKS clusters in the
AWS CLI's current account and region, kubectl's contexts, the sandbox
runtimes on the current context and the local Docker daemon. For each
signed-in cloud it says whether its container service (ECS, Cloud Run,
Container Apps) can be used, which means the API is on and the account may
call it.

To preview the cluster infrastructure for a setup file, run differently
cloud render from its folder. It writes Terraform files on this machine and
deploys nothing.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			d := discover(cmd.Context())
			out := cmd.OutOrStdout()
			if flagOutput == "json" {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(d)
			}
			printDiscovery(out, d, showCommands)
			return nil
		},
	}
	cmd.Flags().BoolVar(&showCommands, "show-commands", false, "list every command that was run")
	return cmd
}

func printDiscovery(out io.Writer, d discovery, showCommands bool) {
	var rows [][]string
	for _, t := range d.Tools {
		if !t.Installed {
			rows = append(rows, []string{t.Name, "-", "not installed"})
			continue
		}
		at := t.PointedAt
		if t.Note != "" {
			at = strings.TrimPrefix(at+" ("+t.Note+")", " ")
		}
		rows = append(rows, []string{t.Name, orDash(t.Version), orDash(at)})
	}
	tableTo(out, "TOOL\tVERSION\tPOINTED AT", rows)

	fmt.Fprintln(out)
	if len(d.Found) == 0 {
		fmt.Fprintln(out, "These tools reported no cluster, runtime or local Docker host.")
	} else {
		rows = nil
		for _, f := range d.Found {
			rows = append(rows, []string{f.Kind, f.Name, orDash(f.Detail), f.Tool})
		}
		tableTo(out, "FOUND\tNAME\tDETAIL\tSEEN BY", rows)
	}

	if len(d.Services) > 0 {
		fmt.Fprintln(out)
		rows = nil
		for _, s := range d.Services {
			can := "no"
			if s.Usable {
				can = "yes"
			}
			detail := s.Detail
			if s.Next != "" {
				detail += "; next: " + s.Next
			}
			rows = append(rows, []string{s.Platform.Title(), s.Account, can, detail})
		}
		tableTo(out, "CONTAINER SERVICE\tACCOUNT\tCAN BE USED\tDETAIL", rows)
		fmt.Fprintf(out, "A stack runs on its cloud's container service unless something needs a cluster: runsOn: cluster, OpenSandbox, or what the stack or its chart asks (%sstacks/platforms/).\n", docsBase)
	}

	fmt.Fprintln(out, "\nPossible from here:")
	for i, p := range d.Possible {
		fmt.Fprintf(out, "%d. %s\n   why:  %s\n   next: %s\n", i+1, p.What, p.Why, p.Next)
	}
	if showCommands {
		fmt.Fprintln(out, "\nCommands run (all read-only):")
		for _, c := range d.Commands {
			fmt.Fprintln(out, "  "+c)
		}
	} else {
		fmt.Fprintf(out, "\nRan %d read-only commands; --show-commands lists them.\n", len(d.Commands))
	}
}
