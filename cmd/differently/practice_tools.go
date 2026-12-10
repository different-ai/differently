package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/prereq"
	"github.com/different-ai/differently/internal/tfrun"
)

// In practice mode this file is gcloud, az, aws, kubectl, helm and tofu. It
// answers the commands the console runs from the practice state and changes
// that state the way the real program would change the cloud or the cluster.
// No process is started and nothing outside the practice folder is read.

const (
	practiceIdentity = "you@practice.example"
	practiceProject  = "practice-project"
	// practiceProjectNumber is the practice project's number.
	practiceProjectNumber = "000000000000"
	practiceSubscription  = "00000000-0000-4000-8000-000000000001"
	practiceAWSAccount    = "000000000000"
	practiceContext       = "practice-cluster"
)

var practiceClouds = map[string]string{"gcloud": "gcp", "az": "azure", "aws": "aws"}

// practiceCluster is a cluster a simulated cloud holds.
type practiceCluster struct {
	Cloud    string            `json:"cloud"`
	Account  string            `json:"account"`
	Location string            `json:"location"`
	Group    string            `json:"group,omitempty"`
	Name     string            `json:"name"`
	Nodes    int               `json:"nodes"`
	Machine  string            `json:"machine,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
	Endpoint string            `json:"endpoint"`
	// Terraform says the simulated Terraform tool created it, so its state
	// has outputs.
	Terraform bool `json:"terraform,omitempty"`
}

// practiceContextEntry is one kubectl context: the server it points at and
// the cloud whose sign-in reaches it, "" for a cluster the person runs.
type practiceContextEntry struct {
	Name   string `json:"name"`
	Server string `json:"server"`
	Cloud  string `json:"cloud,omitempty"`
}

type practiceRelease struct {
	Context   string          `json:"context"`
	Namespace string          `json:"namespace"`
	Name      string          `json:"name"`
	Chart     string          `json:"chart"`
	Version   string          `json:"version"`
	Status    string          `json:"status"`
	Detail    string          `json:"detail,omitempty"`
	Values    json.RawMessage `json:"values,omitempty"`
	// Previous is the chart-version of the revision before a failed update.
	Previous string `json:"previous,omitempty"`
	// Revision and Updated are what Helm numbers and dates a revision with,
	// and PreviousAt is when the one before it was made.
	Revision   int       `json:"revision,omitempty"`
	Updated    time.Time `json:"updated,omitzero"`
	PreviousAt time.Time `json:"previousAt,omitzero"`
}

type practiceWorkload struct {
	Context   string            `json:"context"`
	Namespace string            `json:"namespace"`
	Kind      string            `json:"kind"`
	Name      string            `json:"name"`
	Replicas  int               `json:"replicas"`
	Labels    map[string]string `json:"labels,omitempty"`
	Started   time.Time         `json:"started"`
	// Stuck replicas never become ready.
	Stuck bool `json:"stuck,omitempty"`
}

// ready counts the replicas that answer now. A namespace's workloads come
// up one after another: the first replica after four seconds, the next
// workload's three seconds later, and so on.
func (w practiceWorkload) ready(now time.Time, order int) int {
	if w.Stuck {
		return 0
	}
	since := now.Sub(w.Started) - time.Duration(4+3*order)*time.Second
	if since < 0 {
		return 0
	}
	return min(w.Replicas, 1+int(since/(3*time.Second)))
}

func flagValue(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v
		}
	}
	return ""
}

func hasArgs(args []string, want ...string) bool {
	for i := 0; i+len(want) <= len(args); i++ {
		if slices.Equal(args[i:i+len(want)], want) {
			return true
		}
	}
	return false
}

// positional returns the arguments that are not flags or a flag's value.
func positional(args []string, valued ...string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if slices.Contains(valued, a) {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		out = append(out, a)
	}
	return out
}

type practiceToolError struct{ text string }

func (e practiceToolError) Error() string { return e.text }

func toolFails(format string, args ...any) error {
	return practiceToolError{fmt.Sprintf(format, args...)}
}

// look is exec.LookPath for the simulated machine.
func (p *practice) look(name string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lookLocked(name)
}

func (p *practice) lookLocked(name string) (string, error) {
	switch name {
	case "gcloud", "az", "aws", "gke-gcloud-auth-plugin":
		if p.st.Scenario.NoCLI {
			return "", fmt.Errorf("%s: executable file not found in $PATH", name)
		}
	case "kubectl", "helm", "tofu":
	default:
		return "", fmt.Errorf("%s: executable file not found in $PATH", name)
	}
	return "/practice/bin/" + name, nil
}

// practiceTempDir is replaced in tests, whose own folders are temporary ones.
var practiceTempDir = os.TempDir

// practiceFile is a path a simulated tool was given, if it is one the
// simulation may touch: inside the practice folder or the system's temporary
// folder, where the console keeps what it hands its tools. A simulated tool
// reads and writes nothing anywhere else, whatever its arguments say.
func practiceFile(name string) (string, bool) {
	if practiceRun == nil || name == "" {
		return "", false
	}
	abs, err := filepath.Abs(name)
	if err != nil {
		return "", false
	}
	// Abs cleans the path, so one that still holds ".." names no real place.
	if strings.Contains(abs, "..") {
		return "", false
	}
	for _, root := range []string{practiceRun.home, practiceTempDir()} {
		root, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		if strings.HasPrefix(abs, root+string(filepath.Separator)) {
			return abs, true
		}
	}
	return "", false
}

// toolRun and install are the two seams the console runs tools through.
func (p *practice) toolRun(ctx context.Context, name string, args ...string) (string, error) {
	out, err := p.exec(ctx, nil, "", name, args)
	if err != nil {
		return "", errors.New(firstLine(err.Error()))
	}
	return out, nil
}

func (p *practice) install(ctx context.Context, input []byte, name string, args ...string) ([]byte, error) {
	out, err := p.exec(ctx, input, "", name, args)
	if err != nil {
		// Like CombinedOutput: what the tool printed, and that it failed.
		return []byte(err.Error()), errors.New("exit status 1")
	}
	return []byte(out), nil
}

// practiceRunner is the simulated machine as the Terraform engine and the
// prerequisite checks see it.
type practiceRunner struct{ p *practice }

func (r practiceRunner) LookPath(name string) (string, error) { return r.p.look(name) }

func (r practiceRunner) Run(ctx context.Context, c needs.Command) ([]byte, []byte, error) {
	return r.p.runCommand(ctx, c.Dir, c.Name, c.Args, c.Progress)
}

type practiceTerraformRunner struct{ p *practice }

func (r practiceTerraformRunner) LookPath(name string) (string, error) { return r.p.look(name) }

func (r practiceTerraformRunner) Run(ctx context.Context, c tfrun.Command) ([]byte, []byte, error) {
	return r.p.runCommand(ctx, c.Dir, c.Name, c.Args, c.Progress)
}

func (p *practice) runCommand(ctx context.Context, dir, name string, args []string, progress io.Writer) ([]byte, []byte, error) {
	if progress != nil {
		ctx = context.WithValue(ctx, practiceProgressKey{}, progress)
	}
	out, err := p.exec(ctx, nil, dir, name, args)
	if err != nil {
		return nil, []byte(err.Error()), errors.New("exit status 1")
	}
	return []byte(out), nil, nil
}

type practiceProgressKey struct{}

func practiceSay(ctx context.Context, format string, args ...any) {
	if w, ok := ctx.Value(practiceProgressKey{}).(io.Writer); ok && w != nil {
		fmt.Fprintf(w, format+"\n", args...)
	}
}

// practiceInstaller stands in for installing tofu, terraform or helm.
func (p *practice) installer(ctx context.Context, m prereq.Method, _ io.Reader, out io.Writer) error {
	fmt.Fprintf(out, "Practice: nothing is installed. %s is already simulated on this machine.\n", prereq.Product(m.Program))
	return p.wait(ctx, time.Second)
}

// exec answers one command. dir is the working directory, for tofu.
func (p *practice) exec(ctx context.Context, input []byte, dir, name string, args []string) (string, error) {
	p.mu.Lock()
	p.ran = append(p.ran, name+" "+strings.Join(args, " "))
	if _, err := p.lookLocked(name); err != nil {
		p.mu.Unlock()
		return "", err
	}
	p.mu.Unlock()
	switch name {
	case "gcloud":
		return p.gcloud(ctx, args)
	case "az":
		return p.az(ctx, args)
	case "aws":
		return p.aws(ctx, args)
	case "kubectl":
		return p.kubectl(ctx, input, args)
	case "helm":
		return p.helm(ctx, input, args)
	case "tofu":
		return p.tofu(ctx, dir, args)
	}
	return "", p.unanswered(name, args)
}

// unanswered records a command the simulation has no answer for, so a test
// can fail on it and a person sees why a step stopped.
func (p *practice) unanswered(name string, args []string) error {
	command := name + " " + strings.Join(args, " ")
	p.mu.Lock()
	p.missed = append(p.missed, command)
	p.mu.Unlock()
	return toolFails("practice mode does not simulate: %s", command)
}

// signIn reports why a cloud CLI call is refused, nil when it is signed in.
func (p *practice) signInLocked(cloud string) error {
	switch {
	case p.st.SignedIn[cloud] && !p.st.Expired[cloud]:
		return nil
	case cloud == "gcp" && p.st.Expired[cloud]:
		return toolFails("ERROR: (gcloud) There was a problem refreshing your current auth tokens: Reauthentication failed. Please run: gcloud auth login")
	case cloud == "gcp":
		return toolFails("ERROR: (gcloud) You do not currently have an active account selected. Please run: gcloud auth login")
	case cloud == "azure" && p.st.Expired[cloud]:
		return toolFails("ERROR: AADSTS700082: The refresh token has expired due to inactivity. Please run 'az login'.")
	case cloud == "azure":
		return toolFails("ERROR: Please run 'az login' to setup account.")
	case p.st.Expired[cloud]:
		return toolFails("An error occurred (ExpiredToken) when calling the operation: The security token included in the request is expired")
	}
	return toolFails("Unable to locate credentials. You can configure credentials by running \"aws configure\".")
}

func clusterKey(cloud, account, location, name string) string {
	return strings.Join([]string{cloud, account, location, name}, "/")
}

func (p *practice) findClusterLocked(cloud, account, name string) *practiceCluster {
	for _, c := range p.st.Clusters {
		if c.Cloud == cloud && c.Name == name && (account == "" || c.Account == account) {
			return c
		}
	}
	return nil
}

func (p *practice) addClusterLocked(c practiceCluster) *practiceCluster {
	key := clusterKey(c.Cloud, c.Account, c.Location, c.Name)
	if old := p.st.Clusters[key]; old != nil {
		return old
	}
	p.st.Serial++
	switch c.Cloud {
	case "gcp":
		c.Endpoint = fmt.Sprintf("203.0.113.%d", 10+p.st.Serial%200)
	case "azure":
		c.Endpoint = fmt.Sprintf("%s-%d.hcp.%s.azmk8s.practice.example", c.Name, p.st.Serial, c.Location)
	default:
		c.Endpoint = fmt.Sprintf("%d.gr7.%s.eks.practice.example", p.st.Serial, c.Location)
	}
	if c.Nodes == 0 {
		c.Nodes = 2
	}
	p.st.Clusters[key] = &c
	return &c
}

func (p *practice) connectLocked(name string, c *practiceCluster) {
	entry := practiceContextEntry{Name: name, Server: "https://" + c.Endpoint, Cloud: c.Cloud}
	for i, old := range p.st.Contexts {
		if old.Name == name {
			p.st.Contexts[i] = entry
			return
		}
	}
	p.st.Contexts = append(p.st.Contexts, entry)
	p.st.Current = name
}

func (p *practice) gcloud(ctx context.Context, args []string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.saveLocked()
	account := flagValue(args, "--project")
	switch {
	case hasArgs(args, "auth", "list"):
		if !p.st.SignedIn["gcp"] {
			if slices.Contains(args, "--format=json") {
				return "[]", nil
			}
			return "", nil
		}
		if slices.Contains(args, "--format=json") {
			return `[{"account":"` + practiceIdentity + `","status":"ACTIVE"}]`, nil
		}
		return practiceIdentity + "\n", nil
	case hasArgs(args, "config", "get-value"):
		if !p.st.SignedIn["gcp"] {
			return "(unset)\n", nil
		}
		if args[len(args)-1] == "account" {
			return practiceIdentity + "\n", nil
		}
		return practiceProject + "\n", nil
	}
	if err := p.signInLocked("gcp"); err != nil {
		return "", err
	}
	switch {
	case hasArgs(args, "auth", "print-access-token"):
		return "practice-access-token\n", nil
	case hasArgs(args, "projects", "list"):
		return `[{"projectId":"` + practiceProject + `","name":"Practice project"}]`, nil
	case hasArgs(args, "container", "clusters", "list"):
		list := []map[string]any{}
		for _, c := range p.clustersLocked("gcp", account) {
			list = append(list, map[string]any{"name": c.Name, "location": c.Location, "status": "RUNNING", "endpoint": c.Endpoint})
		}
		return practiceJSON(list), nil
	case hasArgs(args, "container", "clusters", "describe"):
		name := positional(args[3:])[0]
		p.asked = practiceCluster{Cloud: "gcp", Account: account, Location: flagValue(args, "--location"), Name: name}
		c := p.findClusterLocked("gcp", account, name)
		if c == nil {
			return "", toolFails("ERROR: (gcloud.container.clusters.describe) ResponseError: code=404, message=Not found: projects/%s/locations/%s/clusters/%s.", account, flagValue(args, "--location"), name)
		}
		// A regional cluster has its nodes in each of three zones.
		zones := []string{c.Location}
		if !practiceZone.MatchString(c.Location) {
			zones = []string{c.Location + "-a", c.Location + "-b", c.Location + "-c"}
		}
		return practiceJSON(map[string]any{
			"status": "RUNNING", "location": c.Location, "endpoint": c.Endpoint, "currentNodeCount": c.Nodes * len(zones),
			"selfLink":  "https://container.practice.example/v1/projects/" + c.Account + "/locations/" + c.Location + "/clusters/" + c.Name,
			"locations": zones, "resourceLabels": c.Labels,
			"nodePools": []map[string]any{{"config": map[string]string{"machineType": c.Machine}}},
		}), nil
	case hasArgs(args, "container", "clusters", "get-credentials"):
		name := positional(args[3:])[0]
		c := p.findClusterLocked("gcp", account, name)
		if c == nil {
			return "", toolFails("ERROR: (gcloud.container.clusters.get-credentials) ResponseError: code=404, message=Not found: cluster %s.", name)
		}
		p.connectLocked(strings.Join([]string{"gke", c.Account, c.Location, c.Name}, "_"), c)
		return "kubeconfig entry generated for " + name + ".\n", nil
	case hasArgs(args, "container", "clusters", "create"):
		name := positional(args[3:])[0]
		c := p.addClusterLocked(practiceCluster{Cloud: "gcp", Account: account, Location: flagValue(args, "--location"), Name: name,
			Machine: flagValue(args, "--machine-type"), Labels: practiceLabels(flagValue(args, "--labels"))})
		p.mu.Unlock()
		err := p.wait(ctx, 5*time.Second)
		p.mu.Lock()
		_ = c
		return "Created cluster " + name + ".\n", err
	case hasArgs(args, "container", "clusters", "update"):
		return "", nil
	case hasArgs(args, "storage", "buckets", "describe"):
		bucket := positional(args[3:])[0]
		if !slices.Contains(p.st.Buckets, bucket) {
			return "", toolFails("ERROR: (gcloud.storage.buckets.describe) %s not found: 404.", bucket)
		}
		return strings.TrimPrefix(bucket, "gs://") + "\n", nil
	case hasArgs(args, "storage", "buckets", "create"):
		p.st.Buckets = append(p.st.Buckets, positional(args[3:])[0])
		return "", nil
	case hasArgs(args, "storage", "buckets", "update"), hasArgs(args, "services", "enable"), hasArgs(args, "components", "install"):
		return "", nil
	case hasArgs(args, "storage", "objects", "describe"):
		object := positional(args[3:])[0]
		if !p.needsStateLocked(object) {
			return "", toolFails("ERROR: (gcloud.storage.objects.describe) No URLs matched: %s", object)
		}
		return object + "\n", nil
	case hasArgs(args, "secrets", "versions", "access"):
		return practiceSecretValue(flagValue(args, "--secret")) + "\n", nil
	case hasArgs(args, "projects", "describe"):
		return practiceProjectNumber + "\n", nil
	case hasArgs(args, "run", "services", "list"), hasArgs(args, "run", "revisions", "list"), hasArgs(args, "run", "jobs", "list"):
		// Practice deploys nothing to Cloud Run: a stack on a cluster asks
		// whether it runs there before its first install.
		return "[]", nil
	case hasArgs(args, "memorystore", "instances", "token-auth-users", "auth-tokens", "describe"):
		return practiceSecretValue("cache") + "\n", nil
	case hasArgs(args, "sql", "backups", "create"):
		practiceSay(ctx, "Creating backup (practice: nothing is copied)")
		return "", nil
	}
	p.mu.Unlock()
	err := p.unanswered("gcloud", args)
	p.mu.Lock()
	return "", err
}

func practiceLabels(s string) map[string]string {
	out := map[string]string{}
	for _, pair := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		if k, v, ok := strings.Cut(pair, "="); ok {
			out[k] = v
		}
	}
	return out
}

// practiceTime is a time as Helm writes one, and nothing for a release made
// before practice dated them.
func practiceTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func practiceJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (p *practice) clustersLocked(cloud, account string) []*practiceCluster {
	var out []*practiceCluster
	for _, c := range p.st.Clusters {
		if c.Cloud == cloud && (account == "" || c.Account == account) {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (p *practice) az(ctx context.Context, args []string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.saveLocked()
	if hasArgs(args, "account", "list") {
		if !p.st.SignedIn["azure"] {
			return "[]", nil
		}
		return practiceJSON([]map[string]any{{"id": practiceSubscription, "name": "Practice subscription", "isDefault": true, "user": map[string]string{"name": practiceIdentity}}}), nil
	}
	if err := p.signInLocked("azure"); err != nil {
		return "", err
	}
	account, group, name := flagValue(args, "--subscription"), flagValue(args, "--resource-group"), flagValue(args, "--name")
	if account == "" {
		account = practiceSubscription
	}
	aks := func(c *practiceCluster) map[string]any {
		return map[string]any{"id": "/subscriptions/" + c.Account + "/resourceGroups/" + c.Group + "/providers/Microsoft.ContainerService/managedClusters/" + c.Name,
			"name": c.Name, "location": c.Location, "provisioningState": "Succeeded", "fqdn": c.Endpoint, "resourceGroup": c.Group, "tags": c.Labels,
			"agentPoolProfiles": []map[string]any{{"vmSize": c.Machine, "count": c.Nodes}}}
	}
	switch {
	case hasArgs(args, "account", "get-access-token"):
		return "2099-01-01 00:00:00.000000\n", nil
	case hasArgs(args, "account", "show"):
		return practiceSubscription + "\n", nil
	case hasArgs(args, "ad", "signed-in-user", "show"):
		return "00000000-0000-4000-8000-0000000000aa\n", nil
	case hasArgs(args, "aks", "list"):
		list := []map[string]any{}
		for _, c := range p.clustersLocked("azure", account) {
			list = append(list, aks(c))
		}
		return practiceJSON(list), nil
	case hasArgs(args, "aks", "show"):
		p.asked = practiceCluster{Cloud: "azure", Account: account, Group: group, Name: name}
		c := p.findClusterLocked("azure", account, name)
		if c == nil {
			return "", toolFails("ERROR: (ResourceNotFound) The Resource 'Microsoft.ContainerService/managedClusters/%s' under resource group '%s' was not found.", name, group)
		}
		return practiceJSON(aks(c)), nil
	case hasArgs(args, "aks", "get-credentials"):
		c := p.findClusterLocked("azure", account, name)
		if c == nil {
			return "", toolFails("ERROR: (ResourceNotFound) The Resource 'Microsoft.ContainerService/managedClusters/%s' was not found.", name)
		}
		context := flagValue(args, "--context")
		if context == "" {
			context = name
		}
		p.connectLocked(context, c)
		return "", nil
	case hasArgs(args, "aks", "create"):
		p.addClusterLocked(practiceCluster{Cloud: "azure", Account: account, Location: flagValue(args, "--location"), Group: group, Name: name,
			Machine: flagValue(args, "--node-vm-size")})
		p.mu.Unlock()
		err := p.wait(ctx, 5*time.Second)
		p.mu.Lock()
		return "", err
	case hasArgs(args, "group", "exists"):
		return fmt.Sprint(slices.Contains(p.st.Buckets, "group:"+name)) + "\n", nil
	case hasArgs(args, "group", "create"):
		p.st.Buckets = append(p.st.Buckets, "group:"+name)
		return "", nil
	case hasArgs(args, "storage", "account", "show"):
		if !slices.Contains(p.st.Buckets, name) {
			return "", toolFails("ERROR: (ResourceNotFound) The Resource 'Microsoft.Storage/storageAccounts/%s' under resource group '%s' was not found.", name, group)
		}
		return "/subscriptions/" + account + "/resourceGroups/" + group + "/providers/Microsoft.Storage/storageAccounts/" + name + "\n", nil
	case hasArgs(args, "storage", "account", "create"):
		p.st.Buckets = append(p.st.Buckets, name)
		return "/subscriptions/" + account + "/resourceGroups/" + group + "/providers/Microsoft.Storage/storageAccounts/" + name + "\n", nil
	case hasArgs(args, "storage", "blob", "exists"):
		return fmt.Sprint(p.needsStateLocked(name)) + "\n", nil
	case hasArgs(args, "keyvault", "secret", "show"):
		return practiceSecretValue(name) + "\n", nil
	case hasArgs(args, "redisenterprise", "database", "list-keys"):
		return practiceSecretValue("cache") + "\n", nil
	case hasArgs(args, "mysql", "flexible-server", "backup", "create"), hasArgs(args, "postgres", "flexible-server", "backup", "create"):
		practiceSay(ctx, "Creating backup (practice: nothing is copied)")
		return "", nil
	case hasArgs(args, "storage"), hasArgs(args, "role", "assignment"), hasArgs(args, "provider", "register"), hasArgs(args, "tag"):
		return "", nil
	}
	p.mu.Unlock()
	err := p.unanswered("az", args)
	p.mu.Lock()
	return "", err
}

func (p *practice) aws(ctx context.Context, args []string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.saveLocked()
	if hasArgs(args, "configure", "list-profiles") {
		if !p.st.SignedIn["aws"] {
			return "", nil
		}
		return "default\n", nil
	}
	if err := p.signInLocked("aws"); err != nil {
		return "", err
	}
	name := flagValue(args, "--name")
	if name == "" {
		name = flagValue(args, "--cluster-name")
	}
	region := flagValue(args, "--region")
	switch {
	case hasArgs(args, "sts", "get-caller-identity"):
		if flagValue(args, "--output") == "json" {
			return practiceJSON(map[string]string{"Account": practiceAWSAccount, "Arn": "arn:aws:iam::" + practiceAWSAccount + ":user/practice"}), nil
		}
		return practiceAWSAccount + "\n", nil
	case hasArgs(args, "eks", "describe-cluster"):
		p.asked = practiceCluster{Cloud: "aws", Account: practiceAWSAccount, Location: region, Name: name}
		c := p.findClusterLocked("aws", "", name)
		if c == nil {
			return "", toolFails("An error occurred (ResourceNotFoundException) when calling the DescribeCluster operation: No cluster found for name: %s.", name)
		}
		if q := flagValue(args, "--query"); q != "" {
			return practiceJSON(map[string]any{"vpcId": "vpc-practice", "subnetIds": []string{"subnet-practice-a", "subnet-practice-b"}}), nil
		}
		return practiceJSON(map[string]any{"cluster": map[string]any{"name": c.Name, "status": "ACTIVE", "endpoint": "https://" + c.Endpoint,
			"arn": "arn:aws:eks:" + c.Location + ":" + c.Account + ":cluster/" + c.Name, "tags": c.Labels}}), nil
	case hasArgs(args, "eks", "list-nodegroups"):
		return `{"nodegroups":["default"]}`, nil
	case hasArgs(args, "eks", "describe-nodegroup"):
		c := p.findClusterLocked("aws", "", name)
		if c == nil {
			return "", toolFails("An error occurred (ResourceNotFoundException): No cluster found for name: %s.", name)
		}
		return practiceJSON(map[string]any{"nodegroup": map[string]any{"status": "ACTIVE", "instanceTypes": []string{c.Machine},
			"scalingConfig": map[string]int{"desiredSize": c.Nodes, "minSize": c.Nodes, "maxSize": c.Nodes}, "subnets": []string{"subnet-practice-a", "subnet-practice-b"}}}), nil
	case hasArgs(args, "eks", "update-kubeconfig"):
		c := p.findClusterLocked("aws", "", name)
		if c == nil {
			return "", toolFails("An error occurred (ResourceNotFoundException): No cluster found for name: %s.", name)
		}
		alias := flagValue(args, "--alias")
		if alias == "" {
			alias = name
		}
		p.connectLocked(alias, c)
		return "", nil
	case hasArgs(args, "s3api", "head-bucket"):
		if !slices.Contains(p.st.Buckets, flagValue(args, "--bucket")) {
			return "", toolFails("An error occurred (404) when calling the HeadBucket operation: Not Found")
		}
		return "", nil
	case hasArgs(args, "s3api", "create-bucket"):
		p.st.Buckets = append(p.st.Buckets, flagValue(args, "--bucket"))
		return "", nil
	case hasArgs(args, "s3api", "head-object"):
		if !p.needsStateLocked(flagValue(args, "--key")) {
			return "", toolFails("An error occurred (404) when calling the HeadObject operation: Not Found")
		}
		return "{}", nil
	case hasArgs(args, "s3", "cp") && slices.Contains(args, "-") && slices.ContainsFunc(args, func(a string) bool { return strings.HasSuffix(a, "/"+ecsReleaseKey) }):
		// Practice deploys nothing on ECS, so no stack has a record there.
		return "", toolFails("fatal error: An error occurred (404) when calling the HeadObject operation: Key does not exist")
	case hasArgs(args, "secretsmanager", "get-secret-value"):
		return practiceSecretValue(flagValue(args, "--secret-id")) + "\n", nil
	case hasArgs(args, "rds", "wait"):
		return "", nil
	case hasArgs(args, "rds", "create-db-snapshot"):
		practiceSay(ctx, "Creating snapshot (practice: nothing is copied)")
		return practiceJSON(map[string]any{"DBSnapshot": map[string]string{"DBSnapshotIdentifier": flagValue(args, "--db-snapshot-identifier"), "Status": "creating"}}), nil
	case hasArgs(args, "s3api"), hasArgs(args, "eks", "tag-resource"):
		return "", nil
	case hasArgs(args, "ec2", "describe-subnets"):
		if flagValue(args, "--query") == "Subnets[].[SubnetId,AvailabilityZone]" {
			// Each subnet with its zone, as ECS asks where its tasks run.
			region := flagValue(args, "--region")
			return practiceJSON([][]string{{"subnet-practice-a", region + "a"}, {"subnet-practice-b", region + "b"}}), nil
		}
		return `{"Subnets":[{"SubnetId":"subnet-practice-a","VpcId":"vpc-practice"},{"SubnetId":"subnet-practice-b","VpcId":"vpc-practice"}]}`, nil
	case hasArgs(args, "ec2", "describe-instances"):
		return `{"Reservations":[]}`, nil
	}
	p.mu.Unlock()
	err := p.unanswered("aws", args)
	p.mu.Lock()
	return "", err
}

// reachLocked says why a context cannot be used, nil when the simulated
// cluster answers.
func (p *practice) reachLocked(name string) error {
	for _, c := range p.st.Contexts {
		if c.Name != name {
			continue
		}
		if c.Cloud != "" {
			if _, err := p.lookLocked(map[string]string{"gcp": "gcloud", "azure": "az", "aws": "aws"}[c.Cloud]); err != nil {
				return toolFails("Unable to connect to the server: getting credentials: exec: executable not found")
			}
			if p.signInLocked(c.Cloud) != nil {
				return toolFails("Unable to connect to the server: getting credentials: the sign-in expired, log in again")
			}
		}
		return nil
	}
	return toolFails("error: context %q does not exist", name)
}

var practiceSelector = regexp.MustCompile(`^([^=!, ]+)=([^=!, ]+)$`)

func (p *practice) kubectl(ctx context.Context, input []byte, args []string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.saveLocked()
	valued := []string{"--context", "-n", "--namespace", "-o", "-l", "-f", "--timeout", "--request-timeout", "--address", "--type", "-p", "--field-manager"}
	words := positional(args, valued...)
	kube := flagValue(args, "--context")
	namespace := flagValue(args, "--namespace")
	if namespace == "" {
		namespace = flagValue(args, "-n")
	}
	if len(words) > 0 && words[0] == "config" {
		switch {
		case hasArgs(args, "config", "get-contexts"):
			var names []string
			for _, c := range p.st.Contexts {
				names = append(names, c.Name)
			}
			return strings.Join(names, "\n"), nil
		case slices.Contains(args, "jsonpath={.current-context}"):
			return p.st.Current, nil
		case slices.Contains(args, "jsonpath={.clusters[0].cluster.server}"):
			for _, c := range p.st.Contexts {
				if c.Name == kube {
					return c.Server, nil
				}
			}
			return "", toolFails("error: context %q does not exist", kube)
		}
		p.mu.Unlock()
		err := p.unanswered("kubectl", args)
		p.mu.Lock()
		return "", err
	}
	if kube == "" {
		kube = p.st.Current
	}
	if kube == "" {
		return "", toolFails("error: current-context is not set")
	}
	if err := p.reachLocked(kube); err != nil {
		return "", err
	}
	output := flagValue(args, "-o")
	verb := ""
	if len(words) > 0 {
		verb = words[0]
	}
	switch verb {
	case "get":
		if raw := flagValue(args, "--raw"); raw != "" || slices.Contains(args, "--raw") {
			if raw == "" && len(words) > 1 {
				raw = words[1]
			}
			if raw == "/readyz" {
				return "ok", nil
			}
			return "", toolFails("Error from server (NotFound): the server could not find the requested resource")
		}
		if len(words) < 2 {
			break
		}
		kind, name := words[1], ""
		if len(words) > 2 {
			name = words[2]
		}
		if k, n, ok := strings.Cut(kind, "/"); ok {
			kind, name = k, n
		}
		missing := func() (string, error) {
			if slices.Contains(args, "--ignore-not-found") {
				return "", nil
			}
			return "", toolFails("Error from server (NotFound): %s %q not found", kind, name)
		}
		switch kind {
		case "deployments,statefulsets":
			return p.workloadsJSONLocked(kube, namespace, flagValue(args, "-l")), nil
		case "nodes":
			return practiceNodesJSON, nil
		case "pods":
			return p.podsJSONLocked(kube, namespace), nil
		case "storageclass", "storageclasses":
			return `{"items":[{"metadata":{"name":"standard","annotations":{"storageclass.kubernetes.io/is-default-class":"true"}}}]}`, nil
		case "service", "svc", "services":
			release := map[string]string{"opensandbox-server": "opensandbox-server", clusterIngressService: clusterIngressService}[name]
			if release != "" && p.releaseLocked(kube, namespace, release) != nil {
				if strings.HasPrefix(output, "jsonpath") {
					return "LoadBalancer", nil
				}
				return "service/" + name, nil
			}
			return missing()
		case "secret", "secrets":
			values, ok := p.secrets[kube+"/"+namespace+"/"+name]
			if !ok {
				return missing()
			}
			if key, found := strings.CutPrefix(output, "jsonpath={.data."); found {
				return base64.StdEncoding.EncodeToString([]byte(values.data[strings.TrimSuffix(key, "}")])), nil
			}
			if output == "name" {
				return "secret/" + name, nil
			}
			data := map[string]string{}
			for k, v := range values.data {
				data[k] = base64.StdEncoding.EncodeToString([]byte(v))
			}
			return practiceJSON(map[string]any{"metadata": map[string]any{"name": name, "namespace": namespace, "annotations": values.annotations}, "data": data}), nil
		case "ingress", "ingresses":
			return `{"items":[]}`, nil
		}
		if name == "" && output == "json" {
			return `{"items":[]}`, nil
		}
		return missing()
	case "top":
		// What the Metrics Server would report: a light, steady load.
		switch {
		case len(words) > 1 && words[1] == "nodes":
			return "practice-node-1   410m   10%   3120Mi   19%\npractice-node-2   260m   6%   2480Mi   15%\n", nil
		case len(words) > 1 && words[1] == "pods":
			var lines []string
			for _, pod := range p.podsLocked(kube, namespace) {
				if pod.ready {
					lines = append(lines, pod.name+"   "+pod.container+"   20m   96Mi")
				}
			}
			return strings.Join(lines, "\n") + "\n", nil
		}
	case "apply", "create":
		if len(words) > 1 && words[1] == "namespace" {
			return "namespace/" + words[len(words)-1] + " created", nil
		}
		p.applyLocked(kube, namespace, input)
		return "applied", nil
	case "rollout":
		if len(words) > 1 && words[1] == "status" {
			// The rollout is finished when the workload's replicas are ready.
			target := words[len(words)-1]
			_, workload, _ := strings.Cut(target, "/")
			p.mu.Unlock()
			err := p.untilReady(ctx, kube, namespace, workload)
			p.mu.Lock()
			if err != nil {
				return "", toolFails("error: timed out waiting for the condition")
			}
		}
		return "", nil
	case "patch":
		if len(words) > 2 && (words[1] == "secret" || words[1] == "secrets") && flagValue(args, "--type") == "merge" {
			p.patchSecretLocked(kube+"/"+namespace+"/"+words[2], flagValue(args, "-p"))
		}
		return "", nil
	case "label", "annotate", "delete", "wait", "scale", "set":
		return "", nil
	}
	p.mu.Unlock()
	err := p.unanswered("kubectl", args)
	p.mu.Lock()
	return "", err
}

type practiceSecret struct {
	data        map[string]string
	annotations map[string]string
}

// patchSecretLocked applies a merge patch to a Secret held in memory: a
// null takes a key or an annotation away, as the API server does.
func (p *practice) patchSecretLocked(id, raw string) {
	secret, ok := p.secrets[id]
	if !ok {
		return
	}
	var patch struct {
		Metadata struct {
			Annotations map[string]*string `json:"annotations"`
		} `json:"metadata"`
		Data map[string]*string `json:"data"`
	}
	if json.Unmarshal([]byte(raw), &patch) != nil {
		return
	}
	for k, v := range patch.Data {
		if v == nil {
			delete(secret.data, k)
		} else if b, err := base64.StdEncoding.DecodeString(*v); err == nil {
			secret.data[k] = string(b)
		}
	}
	for k, v := range patch.Metadata.Annotations {
		if secret.annotations == nil {
			secret.annotations = map[string]string{}
		}
		if v == nil {
			delete(secret.annotations, k)
		} else {
			secret.annotations[k] = *v
		}
	}
	p.secrets[id] = secret
}

// applyLocked keeps what kubectl apply was given: workloads, and Secrets in
// memory only, never in the practice folder.
func (p *practice) applyLocked(kube, namespace string, input []byte) {
	type object struct {
		Kind     string `json:"kind"`
		Metadata struct {
			Name        string            `json:"name"`
			Namespace   string            `json:"namespace"`
			Labels      map[string]string `json:"labels"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			Replicas *int `json:"replicas"`
		} `json:"spec"`
		Data       map[string]string `json:"data"`
		StringData map[string]string `json:"stringData"`
		Items      []json.RawMessage `json:"items"`
	}
	var objects []object
	var add func(raw []byte)
	add = func(raw []byte) {
		var o object
		if json.Unmarshal(raw, &o) != nil && yaml.Unmarshal(raw, &o) != nil {
			return
		}
		for _, item := range o.Items {
			add(item)
		}
		if o.Kind != "" && o.Kind != "List" {
			objects = append(objects, o)
		}
	}
	if json.Valid(input) {
		add(input)
	} else {
		for _, doc := range strings.Split("\n"+string(input), "\n---") {
			add([]byte(doc))
		}
	}
	for _, o := range objects {
		ns := o.Metadata.Namespace
		if ns == "" {
			ns = namespace
		}
		switch o.Kind {
		case "Secret":
			s := practiceSecret{data: map[string]string{}, annotations: o.Metadata.Annotations}
			for k, v := range o.Data {
				b, _ := base64.StdEncoding.DecodeString(v)
				s.data[k] = string(b)
			}
			for k, v := range o.StringData {
				s.data[k] = v
			}
			p.secrets[kube+"/"+ns+"/"+o.Metadata.Name] = s
		case "Deployment", "StatefulSet":
			replicas := 1
			if o.Spec.Replicas != nil {
				replicas = *o.Spec.Replicas
			}
			p.workloadLocked(practiceWorkload{Context: kube, Namespace: ns, Kind: o.Kind, Name: o.Metadata.Name, Replicas: replicas, Labels: o.Metadata.Labels})
		}
	}
}

// workloadLocked adds a workload, or keeps the one already there with its
// replicas as they are.
func (p *practice) workloadLocked(w practiceWorkload) {
	for i, old := range p.st.Workloads {
		if old.Context == w.Context && old.Namespace == w.Namespace && old.Kind == w.Kind && old.Name == w.Name {
			if old.Stuck && !p.st.Scenario.NeverReady {
				old.Stuck, old.Started = false, p.now()
			}
			old.Replicas = w.Replicas
			for k, v := range w.Labels {
				if old.Labels == nil {
					old.Labels = map[string]string{}
				}
				old.Labels[k] = v
			}
			p.st.Workloads[i] = old
			return
		}
	}
	w.Started, w.Stuck = p.now(), p.st.Scenario.NeverReady
	p.st.Workloads = append(p.st.Workloads, w)
}

func (p *practice) workloadsJSONLocked(kube, namespace, selector string) string {
	items := []map[string]any{}
	order := 0
	for _, w := range p.st.Workloads {
		if w.Context != kube || w.Namespace != namespace {
			continue
		}
		at := order
		order++
		if m := practiceSelector.FindStringSubmatch(selector); m != nil && w.Labels[m[1]] != m[2] {
			continue
		}
		items = append(items, map[string]any{"kind": w.Kind, "metadata": map[string]any{"name": w.Name, "namespace": w.Namespace, "labels": w.Labels},
			"spec": map[string]any{"replicas": w.Replicas}, "status": map[string]any{"readyReplicas": w.ready(p.now(), at)}})
	}
	return practiceJSON(map[string]any{"items": items})
}

// practiceNodesJSON is the practice cluster's two nodes, ready and under no
// pressure.
var practiceNodesJSON = practiceJSON(map[string]any{"items": []map[string]any{practiceNode("practice-node-1"), practiceNode("practice-node-2")}})

func practiceNode(name string) map[string]any {
	conditions := []map[string]string{{"type": "Ready", "status": "True"}}
	for _, c := range []string{"MemoryPressure", "DiskPressure", "PIDPressure"} {
		conditions = append(conditions, map[string]string{"type": c, "status": "False"})
	}
	return map[string]any{"metadata": map[string]string{"name": name},
		"status": map[string]any{"allocatable": map[string]string{"cpu": "4", "memory": "16Gi"}, "conditions": conditions}}
}

type practicePod struct {
	name, container, owner, ownerKind string
	ready                             bool
}

// podsLocked is one pod per replica of the namespace's workloads, ready as
// the workload's replicas are.
func (p *practice) podsLocked(kube, namespace string) []practicePod {
	var out []practicePod
	order := 0
	for _, w := range p.st.Workloads {
		if w.Context != kube || w.Namespace != namespace {
			continue
		}
		ready := w.ready(p.now(), order)
		order++
		for i := range w.Replicas {
			pod := practicePod{name: fmt.Sprintf("%s-%d", w.Name, i), container: w.Name, owner: w.Name, ownerKind: w.Kind, ready: i < ready}
			if w.Kind == "Deployment" {
				// A Deployment's pods belong to its ReplicaSet: its name and a hash.
				pod.owner, pod.ownerKind = w.Name+"-practice", "ReplicaSet"
				pod.name = fmt.Sprintf("%s-practice-%d", w.Name, i)
			}
			out = append(out, pod)
		}
	}
	return out
}

func (p *practice) podsJSONLocked(kube, namespace string) string {
	items := []map[string]any{}
	for _, pod := range p.podsLocked(kube, namespace) {
		state := map[string]any{"running": map[string]string{}}
		if !pod.ready {
			state = map[string]any{"waiting": map[string]string{"reason": "ContainerCreating"}}
		}
		items = append(items, map[string]any{
			"metadata": map[string]any{"name": pod.name, "namespace": namespace, "ownerReferences": []map[string]string{{"kind": pod.ownerKind, "name": pod.owner}}},
			"spec": map[string]any{"nodeName": "practice-node-1", "containers": []map[string]any{{"name": pod.container,
				"resources": map[string]any{"requests": map[string]string{"cpu": "100m", "memory": "128Mi"}, "limits": map[string]string{"cpu": "500m", "memory": "512Mi"}}}}},
			"status": map[string]any{"phase": "Running", "conditions": []map[string]string{{"type": "PodScheduled", "status": "True"}},
				"containerStatuses": []map[string]any{{"name": pod.container, "restartCount": 0, "state": state}}},
		})
	}
	return practiceJSON(map[string]any{"items": items})
}

// untilReady waits for one workload's replicas, or all of a namespace's
// when name is "".
func (p *practice) untilReady(ctx context.Context, kube, namespace, name string) error {
	deadline := p.now().Add(20 * time.Second)
	for {
		p.mu.Lock()
		ready, order := true, 0
		for _, w := range p.st.Workloads {
			if w.Context != kube || w.Namespace != namespace {
				continue
			}
			if (name == "" || w.Name == name) && w.ready(p.now(), order) < w.Replicas {
				ready = false
			}
			order++
		}
		stuck := p.now().After(deadline)
		p.mu.Unlock()
		if ready {
			return nil
		}
		if stuck {
			return errors.New("timed out")
		}
		if err := p.wait(ctx, 500*time.Millisecond); err != nil {
			return err
		}
	}
}

func (p *practice) releaseLocked(kube, namespace, name string) *practiceRelease {
	for _, r := range p.st.Releases {
		if r.Context == kube && r.Name == name && (namespace == "" || r.Namespace == namespace) {
			return r
		}
	}
	return nil
}

func (p *practice) helm(ctx context.Context, input []byte, args []string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.saveLocked()
	valued := []string{"--kube-context", "--namespace", "-n", "--filter", "-o", "--output", "--values", "-f", "--version", "--timeout", "--description", "--max",
		"--registry-config", "--untardir", "--username", "--set", "--set-string", "--template", "--repository-config", "--repository-cache", "--destination", "--history-max", "--post-renderer"}
	words := positional(args, valued...)
	if len(words) == 0 {
		return "", toolFails("Error: no command")
	}
	kube := flagValue(args, "--kube-context")
	namespace := flagValue(args, "--namespace")
	if namespace == "" {
		namespace = flagValue(args, "-n")
	}
	switch words[0] {
	case "version":
		return "v3.17.3", nil
	case "registry":
		if file, ok := practiceFile(flagValue(args, "--registry-config")); ok {
			_ = os.WriteFile(file, []byte(`{"auths":{}}`), 0o600)
		}
		return "Login Succeeded", nil
	case "repo", "dependency":
		return "", nil
	case "pull":
		if len(words) < 2 {
			return "", toolFails("Error: no chart to pull")
		}
		dir, ok := practiceFile(filepath.Join(flagValue(args, "--untardir"), path.Base(words[1])))
		if !ok {
			return "", toolFails("Error: practice mode keeps charts in its own folder, not in %s", flagValue(args, "--untardir"))
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", toolFails("Error: %v", err)
		}
		meta := fmt.Sprintf("apiVersion: v2\nname: %s\nversion: %s\ntype: application\n", path.Base(words[1]), flagValue(args, "--version"))
		if err := os.WriteFile(filepath.Join(dir, "Chart.yaml"), []byte(meta), 0o600); err != nil {
			return "", toolFails("Error: %v", err)
		}
		return "", nil
	case "show", "template", "lint":
		return "", nil
	}
	if kube == "" {
		kube = p.st.Current
	}
	if err := p.reachLocked(kube); err != nil {
		return "", toolFails("Error: Kubernetes cluster unreachable: %s", err)
	}
	switch words[0] {
	case "list":
		filter := flagValue(args, "--filter")
		list := []map[string]string{}
		for _, r := range p.st.Releases {
			if r.Context != kube || (namespace != "" && r.Namespace != namespace) {
				continue
			}
			if filter != "" && !practiceFilter(filter, r.Name) {
				continue
			}
			if slices.Contains(args, "--deployed") && !slices.Contains(args, "--failed") && r.Status != "deployed" {
				continue
			}
			list = append(list, map[string]string{"name": r.Name, "namespace": r.Namespace, "chart": r.Chart + "-" + r.Version, "status": r.Status})
		}
		return practiceJSON(list), nil
	case "history":
		r := p.releaseLocked(kube, namespace, words[1])
		if r == nil {
			return "", toolFails("Error: release: not found")
		}
		// What Helm answers: a number and a time for each revision, and
		// "superseded" for the one a later revision replaced.
		revision := max(r.Revision, 1)
		history := []map[string]any{}
		if r.Previous != "" {
			revision = max(revision, 2)
			status := "deployed"
			if r.Status == "deployed" {
				status = "superseded"
			}
			history = append(history, map[string]any{"revision": revision - 1, "updated": practiceTime(r.PreviousAt), "chart": r.Previous, "status": status})
		}
		history = append(history, map[string]any{"revision": revision, "updated": practiceTime(r.Updated), "chart": r.Chart + "-" + r.Version, "status": r.Status, "description": r.Detail})
		return practiceJSON(history), nil
	case "get":
		if len(words) < 3 {
			break
		}
		r := p.releaseLocked(kube, namespace, words[2])
		if r == nil {
			return "", toolFails("Error: release: not found")
		}
		if words[1] == "values" {
			if len(r.Values) == 0 {
				return "null", nil
			}
			return string(r.Values), nil
		}
		var manifest strings.Builder
		for _, w := range p.st.Workloads {
			if w.Context == kube && w.Namespace == r.Namespace && w.Labels["app.kubernetes.io/instance"] == r.Name {
				fmt.Fprintf(&manifest, "---\napiVersion: apps/v1\nkind: %s\nmetadata:\n  name: %s\n", w.Kind, w.Name)
			}
		}
		return manifest.String(), nil
	case "status":
		if r := p.releaseLocked(kube, namespace, words[1]); r != nil {
			return practiceJSON(map[string]any{"name": r.Name, "info": map[string]string{"status": r.Status}}), nil
		}
		return "", toolFails("Error: release: not found")
	case "uninstall":
		p.st.Releases = slices.DeleteFunc(p.st.Releases, func(r *practiceRelease) bool {
			return r.Context == kube && r.Namespace == namespace && r.Name == words[1]
		})
		p.st.Workloads = slices.DeleteFunc(p.st.Workloads, func(w practiceWorkload) bool {
			return w.Context == kube && w.Namespace == namespace && w.Labels["app.kubernetes.io/instance"] == words[1]
		})
		return "", nil
	case "install", "upgrade":
		if len(words) < 3 {
			return "", toolFails("Error: %s needs a release name and a chart", words[0])
		}
		return p.helmDeployLocked(ctx, kube, namespace, words[0], words[1], words[2], args)
	}
	p.mu.Unlock()
	err := p.unanswered("helm", args)
	p.mu.Lock()
	return "", err
}

// practiceFilter is helm list's --filter for the two forms the console
// sends: a whole name between ^ and $ with its special characters escaped,
// or a plain part of a name. Helm's filter is a regular expression; the
// simulation compiles none from what it is given.
func practiceFilter(filter, name string) bool {
	whole := strings.HasPrefix(filter, "^") && strings.HasSuffix(filter, "$")
	want := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(filter, "^"), "$"), `\`, "")
	if whole {
		return name == want
	}
	return strings.Contains(name, want)
}

// helmDeployLocked is helm install and helm upgrade: it records the release,
// starts the chart's workloads and, with --wait, returns when their replicas
// are ready, as Helm does.
func (p *practice) helmDeployLocked(ctx context.Context, kube, namespace, verb, name, chartRef string, args []string) (string, error) {
	failed := strings.ToUpper(map[string]string{"install": "installation", "upgrade": "upgrade"}[verb]) + " FAILED"
	chartName, version := path.Base(chartRef), flagValue(args, "--version")
	var meta struct{ Name, Version string }
	if file, ok := practiceFile(filepath.Join(chartRef, "Chart.yaml")); ok {
		if b, err := os.ReadFile(file); err == nil && yaml.Unmarshal(b, &meta) == nil {
			chartName, version = meta.Name, meta.Version
		}
	}
	old := p.releaseLocked(kube, namespace, name)
	if verb == "install" && old != nil {
		return "", toolFails("Error: INSTALLATION FAILED: cannot re-use a name that is still in use")
	}
	values := map[string]any{}
	for i, a := range args {
		if (a == "--values" || a == "-f") && i+1 < len(args) {
			var more map[string]any
			if file, ok := practiceFile(args[i+1]); ok {
				if b, err := os.ReadFile(file); err == nil && yaml.Unmarshal(b, &more) == nil {
					mergeValues(values, more)
				}
			}
		}
	}
	r := &practiceRelease{Context: kube, Namespace: namespace, Name: name, Chart: chartName, Version: version, Revision: 1, Updated: p.now(),
		Status: "pending-" + verb, Detail: flagValue(args, "--description"), Values: json.RawMessage(practiceJSON(values))}
	if old != nil {
		r.Revision = max(old.Revision, 1) + 1
		if old.Status == "deployed" {
			r.Previous, r.PreviousAt = old.Chart+"-"+old.Version, old.Updated
		} else {
			r.Previous, r.PreviousAt = old.Previous, old.PreviousAt
		}
		*old = *r
		r = old
	} else {
		p.st.Releases = append(p.st.Releases, r)
	}
	fail := p.st.Scenario.FailDeploy
	// A release the cluster refuses starts nothing.
	for _, w := range practiceChartWorkloads(chartRef, chartName, name) {
		if fail {
			break
		}
		w.Context, w.Namespace = kube, namespace
		if w.Labels == nil {
			w.Labels = map[string]string{}
		}
		w.Labels["app.kubernetes.io/instance"] = name
		p.workloadLocked(w)
	}
	p.saveLocked()
	p.mu.Unlock()
	err := p.wait(ctx, 2*time.Second)
	if err == nil && !fail && slices.Contains(args, "--wait") {
		err = p.untilReady(ctx, kube, namespace, "")
	}
	p.mu.Lock()
	defer p.saveLocked()
	switch {
	case fail:
		r.Status = "failed"
		return "", toolFails("Error: %s: the cluster refused the release (simulated: the practice option \"Deployments fail\" is on)", failed)
	case err != nil:
		r.Status = "failed"
		return "", toolFails("Error: %s: context deadline exceeded (simulated: the replicas did not become ready)", failed)
	}
	r.Status = "deployed"
	return fmt.Sprintf("Release %q has been deployed (practice).", name), nil
}

// practiceChartWorkloads are the workloads a chart starts. A chart folder
// with plain workload manifests is read; a chart the simulation knows by
// name gets that product's workloads; any other gets one Deployment.
func practiceChartWorkloads(dir, chartName, release string) []practiceWorkload {
	var out []practiceWorkload
	var files []string
	if inside, ok := practiceFile(dir); ok {
		files, _ = filepath.Glob(filepath.Join(inside, "templates", "*.yaml"))
	}
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		// Helm's own lines are not YAML; what is left are the plain objects.
		var plain []string
		for _, line := range strings.Split(string(b), "\n") {
			if !strings.Contains(line, "{{") {
				plain = append(plain, line)
			}
		}
		for _, doc := range strings.Split("\n"+strings.Join(plain, "\n"), "\n---") {
			var o struct {
				Kind     string
				Metadata struct {
					Name   string
					Labels map[string]string
				}
				Spec struct{ Replicas *int }
			}
			if yaml.Unmarshal([]byte(doc), &o) != nil || (o.Kind != "Deployment" && o.Kind != "StatefulSet") || o.Metadata.Name == "" || strings.Contains(o.Metadata.Name, "{{") {
				continue
			}
			replicas := 1
			if o.Spec.Replicas != nil {
				replicas = *o.Spec.Replicas
			}
			out = append(out, practiceWorkload{Kind: o.Kind, Name: o.Metadata.Name, Replicas: replicas, Labels: o.Metadata.Labels})
		}
	}
	if len(out) > 0 {
		return out
	}
	switch {
	case strings.HasPrefix(chartName, "openwork"):
		return []practiceWorkload{{Kind: "Deployment", Name: release + "-den-api", Replicas: 1}, {Kind: "Deployment", Name: release + "-den-web", Replicas: 1},
			{Kind: "Deployment", Name: release + "-den-worker", Replicas: 1}}
	case chartName == "base":
		return nil
	}
	return []practiceWorkload{{Kind: "Deployment", Name: release, Replicas: 1}}
}

// tofu is the simulated Terraform tool. Its plan creates the cluster the
// console last asked the cloud about, and its apply makes that cluster.
func (p *practice) tofu(ctx context.Context, dir string, args []string) (string, error) {
	words := positional(args)
	if len(words) == 0 {
		return "", toolFails("Error: no command")
	}
	dir = strings.TrimSuffix(filepath.Clean(dir), string(filepath.Separator)+".preview")
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.saveLocked()
	if stack := needsStack(dir); stack != "" && words[0] != "version" {
		return p.tofuNeeds(ctx, dir, stack, words, args)
	}
	switch words[0] {
	case "version":
		return `{"terraform_version":"1.11.1","platform":"practice"}`, nil
	case "init":
		practiceSay(ctx, "Initializing the backend (practice: nothing is downloaded)")
		return "", nil
	case "plan":
		want := p.asked
		practiceReadFiles(dir, &want)
		p.st.Plans[dir] = want
		if file := flagValue(args, "-out"); file != "" {
			if !filepath.IsAbs(file) {
				file = filepath.Join(dir, file)
			}
			file, ok := practiceFile(file)
			if !ok {
				return "", toolFails("Error: practice mode writes a plan only inside its own folder")
			}
			if err := os.WriteFile(file, []byte(practiceJSON(want)), 0o600); err != nil {
				return "", toolFails("Error: %v", err)
			}
		}
		practiceSay(ctx, "Plan: practice mode reads no real cloud")
		return "", nil
	case "show":
		want, ok := p.st.Plans[dir]
		if !ok || p.findClusterLocked(want.Cloud, want.Account, want.Name) != nil {
			return `{"resource_changes":[]}`, nil
		}
		return practicePlanJSON(want), nil
	case "output":
		want, ok := p.st.Plans[dir]
		c := p.findClusterLocked(want.Cloud, want.Account, want.Name)
		if !ok {
			// The state is in the target's bucket, so any folder with the
			// cluster's files reads it: a stack's needs read the network so.
			c = p.renderedClusterLocked(dir)
		}
		if c == nil || !c.Terraform {
			return "{}", nil
		}
		return practiceOutputs(c), nil
	case "apply":
		want, ok := p.st.Plans[dir]
		if !ok {
			return "", toolFails("Error: no plan was made in %s", dir)
		}
		steps := []string{"Creating the network", "Creating cluster " + want.Name, "Still creating cluster " + want.Name, "Creating the node pool", "Apply complete (practice: nothing was created)"}
		for _, step := range steps {
			practiceSay(ctx, "%s", step)
			p.mu.Unlock()
			err := p.wait(ctx, 1200*time.Millisecond)
			p.mu.Lock()
			if err != nil {
				return "", toolFails("Error: the apply was interrupted")
			}
		}
		want.Terraform = true
		p.addClusterLocked(want)
		return "", nil
	}
	p.mu.Unlock()
	err := p.unanswered("tofu", args)
	p.mu.Lock()
	return "", err
}

var (
	practiceMachine      = regexp.MustCompile(`(?m)^\s*(?:machine_type|vm_size)\s*=\s*"([^"]+)"|instance_types\s*=\s*\["([^"]+)"`)
	practiceNodes        = regexp.MustCompile(`(?m)^\s*(?:node_count|desired_size)\s*=\s*(\d+)`)
	practiceInstallation = regexp.MustCompile(`differently-installation"?\s*=\s*"([^"]+)"`)
	practiceGroup        = regexp.MustCompile(`(?m)^\s*resource_group_name\s*=\s*"([^"]+)"`)
	practiceZone         = regexp.MustCompile(`-[a-z]$`)
)

// practiceReadFiles takes from the generated Terraform files what the
// cluster will look like: its nodes, their size and its ownership labels.
func practiceReadFiles(dir string, c *practiceCluster) {
	file, ok := practiceFile(filepath.Join(dir, tfrun.MainFile))
	if !ok {
		return
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return
	}
	if m := practiceMachine.FindSubmatch(b); m != nil {
		c.Machine = string(m[1]) + string(m[2])
	}
	if m := practiceNodes.FindSubmatch(b); m != nil {
		fmt.Sscan(string(m[1]), &c.Nodes)
	}
	if m := practiceInstallation.FindSubmatch(b); m != nil {
		c.Labels = map[string]string{"differently-installation": string(m[1]), "managed-by": "differently"}
	}
	if m := practiceGroup.FindSubmatch(b); m != nil && c.Group == "" {
		c.Group = string(m[1])
	}
}

// renderedClusterLocked is the cluster Terraform created whose files are in
// dir, nil when there is none.
func (p *practice) renderedClusterLocked(dir string) *practiceCluster {
	file, ok := practiceFile(filepath.Join(dir, tfrun.MainFile))
	if !ok {
		return nil
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	for _, c := range p.st.Clusters {
		if c.Terraform && bytes.Contains(b, []byte(`"`+c.Name+`"`)) && bytes.Contains(b, []byte(c.Account)) {
			return c
		}
	}
	return nil
}

func practicePlanJSON(c practiceCluster) string {
	type change struct {
		Actions []string       `json:"actions"`
		After   map[string]any `json:"after"`
	}
	type resource struct {
		Address string `json:"address"`
		Mode    string `json:"mode"`
		Type    string `json:"type"`
		Name    string `json:"name"`
		Change  change `json:"change"`
	}
	kinds := map[string][][2]string{
		"gcp": {{"google_container_cluster", c.Name}, {"google_container_node_pool", "default"}, {"google_compute_network", c.Name}, {"google_compute_subnetwork", c.Name + "-nodes"},
			{"google_service_account", ""}, {"google_project_iam_member", ""}, {"google_compute_router", ""}, {"google_compute_router_nat", ""}},
		"azure": {{"azurerm_kubernetes_cluster", c.Name}, {"azurerm_virtual_network", c.Name}, {"azurerm_subnet", "nodes"}, {"azurerm_subnet", "private-endpoints"},
			{"azurerm_resource_group", ""}, {"azurerm_role_assignment", ""}},
		"aws": {{"aws_eks_cluster", c.Name}, {"aws_eks_node_group", "default"}, {"aws_vpc", c.Name}, {"aws_subnet", "private-a"}, {"aws_subnet", "private-b"},
			{"aws_nat_gateway", ""}, {"aws_iam_role", ""}, {"aws_iam_role", ""}, {"aws_iam_role_policy_attachment", ""}, {"aws_security_group", ""}},
	}[c.Cloud]
	var out []resource
	for i, k := range kinds {
		after := map[string]any{}
		if k[1] != "" {
			after["name"] = k[1]
		}
		out = append(out, resource{Address: fmt.Sprintf("%s.practice[%d]", k[0], i), Mode: "managed", Type: k[0], Name: "practice", Change: change{Actions: []string{"create"}, After: after}})
	}
	return practiceJSON(map[string]any{"resource_changes": out})
}

func practiceOutputs(c *practiceCluster) string {
	value := func(v any) map[string]any { return map[string]any{"value": v} }
	out := map[string]any{tfrun.ToolVariable: value("tofu")}
	switch c.Cloud {
	case "gcp":
		out["cluster"] = value(map[string]string{"name": c.Name, "id": "projects/" + c.Account + "/locations/" + c.Location + "/clusters/" + c.Name,
			"endpoint": c.Endpoint, "location": c.Location, "workload_pool": c.Account + ".svc.id.goog"})
		out["network"] = value(map[string]string{"network": c.Name, "subnetwork": c.Name + "-nodes", "region": c.Location})
	case "azure":
		out["cluster"] = value(map[string]string{"name": c.Name, "id": "/subscriptions/" + c.Account + "/practice/" + c.Name, "resource_group": c.Group,
			"oidc_issuer_url": "https://oidc.practice.example/" + c.Name})
		// A target with a cluster has the Container Apps subnet in its own
		// network, as renderAKS outputs it.
		out["network"] = value(map[string]any{"network_id": "/practice/network", "nodes_subnet_id": "/practice/nodes", "private_endpoint_subnet_id": "/practice/private-endpoints",
			"container_apps_subnet_id": "/practice/container-apps", "private_dns_zones": map[string]string{}})
	default:
		out["cluster"] = value(map[string]string{"name": c.Name, "arn": "arn:aws:eks:" + c.Location + ":" + c.Account + ":cluster/" + c.Name,
			"endpoint": "https://" + c.Endpoint, "oidc_provider_arn": "arn:aws:iam::" + c.Account + ":oidc-provider/practice"})
		out["network"] = value(map[string]any{"vpc_id": "vpc-practice", "private_subnets": []string{"subnet-practice-a", "subnet-practice-b"}, "node_security_groups": []string{"sg-practice"}})
	}
	return practiceJSON(out)
}
