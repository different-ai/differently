package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/containerapps"
	"github.com/different-ai/differently/internal/platform/ecs"
)

// ecsPlanFixture saves an OpenWork plan on AWS for a project and rewrites
// its setup file the way someone moves it to ECS: the target names its VPC,
// an ECS cluster and a load balancer listener of theirs, and the stack says
// runsOn: ecs with a public address. sandboxes keeps the OpenSandbox runtime
// the plan was saved with, which keeps a cluster in the target for it.
func ecsPlanFixture(t *testing.T, sandboxes bool) (*localConsole, environmentPlan, func(path string, body any) (int, string)) {
	t.Helper()
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	server := fakeProjectServer(t, "inst_one", "prj_one")
	a, base := startLocalConsole(t, settings{URL: server.URL, APIKey: "local-test"})
	c := signedIn(t, a, base)
	var p environmentPlan
	req := change{"name": "shop", "preset": "openwork", "destination": "aws", "account": "123456789012", "location": "us-east-1",
		"adminEmail": "owner@example.test", "database": "managed", "cache": "off", "installation": "inst_one", "projectId": "prj_one"}
	if code, msg := postStack(t, c, base+"/local/environment/save", req, &p); code != 200 {
		t.Fatalf("save: %d %s", code, msg)
	}
	file, err := os.ReadFile(p.File)
	if err != nil {
		t.Fatal(err)
	}
	next := regexp.MustCompile(`(?m)^(\s+)location: us-east-1$`).ReplaceAllString(string(file), `${1}location: us-east-1
${1}network:
${1}  vpc: vpc-0123456789abcdef0
${1}  privateSubnets: [subnet-0123456789abcdef0, subnet-0123456789abcdef1]
${1}existing:
${1}  ecsCluster: shared-apps
${1}  listener: arn:aws:elasticloadbalancing:us-east-1:123456789012:listener/app/web/50dc6c495c0c9188/f2f7dc8efc522ab2
${1}  listenerPriorities: 1000-1099`)
	next = regexp.MustCompile(`(?m)^(\s+)target: (\S+)$`).ReplaceAllString(next, "${1}target: $2\n${1}runsOn: ecs")
	next = regexp.MustCompile(`(?m)^(\s+)adminEmail: (\S+)$`).ReplaceAllString(next, "${1}adminEmail: $2\n${1}address: shop.example.test")
	if !sandboxes {
		next = regexp.MustCompile(`(?m)^runtime:\n(\s+.*\n)+`).ReplaceAllString(next, "")
	}
	if err := os.WriteFile(p.File, []byte(next), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manifest.Load(p.File); err != nil {
		t.Fatalf("the ECS setup file does not load: %v\n%s", err, next)
	}
	return a, p, func(path string, body any) (int, string) { return postStack(t, c, base+path, body, nil) }
}

// On ECS the project page describes the ECS service, the load balancer and
// the managed services: no cluster, no node and no Kubernetes word. Its
// costs price the managed services and name what they leave out, and its
// status says why ECS could not be read rather than guessing.
func TestProjectPageOnECSDescribesNoCluster(t *testing.T) {
	a, p, post := ecsPlanFixture(t, false)
	fakeTools(t, nil, nil)
	page := a.projectPage(context.Background(), "prj_one")
	if page.RunsOn == nil || page.RunsOn.Platform != "ecs" || page.RunsOn.Kubernetes {
		t.Fatalf("runs on = %+v", page.RunsOn)
	}
	for id, want := range map[string]struct{ supply, state string }{
		"app":      {"create", "Release"},
		"service":  {"existing", "Your ECS cluster"},
		"balancer": {"existing", "Your load balancer"},
		"database": {"create", "Managed service"},
	} {
		c := pageComponentByID(t, page, id)
		if c.Supply != want.supply || c.Purpose == "" || c.SupplyText == "" {
			t.Errorf("%s: %+v", id, c)
		}
		// Only the application's services are read on ECS: the other
		// parts have no state of their own to show.
		if want := (pageState{"idle", "Not checked, because Amazon ECS on AWS Fargate could not be read."}); id == "app" && c.State != want || id != "app" && c.State != (pageState{}) {
			t.Errorf("%s has the state %+v", id, c.State)
		}
	}
	for _, c := range page.Components {
		if c.ID == "compute" || c.ID == "sandboxes" {
			t.Errorf("a stack on ECS with no sandboxes has no cluster: %+v", c)
		}
	}
	if s := pageComponentByID(t, page, "service").Summary; !strings.Contains(s, "tasks on AWS Fargate, in your ECS cluster shared-apps") {
		t.Errorf("compute summary %q", s)
	}
	if s := pageComponentByID(t, page, "balancer").Summary; s != "Adds rules for https://shop.example.test to the HTTPS listener of your load balancer web, at priorities 1000 to 1099. It changes nothing else there." {
		t.Errorf("load balancer summary %q", s)
	}
	if c := pageComponentByID(t, page, "service"); len(c.Notes) != 0 || !strings.Contains(strings.Join(c.Details, " "), "Fargate bills each running task") {
		t.Errorf("how Fargate bills is under details, not on the card: %q %q", c.Notes, c.Details)
	}
	notesLeaveBillingToDetails(t, page)
	said, _ := json.Marshal(page.Components)
	for _, word := range []string{"Kubernetes", "namespace", "pod", "Helm", "node", "cluster's", "New cluster", "port forward"} {
		if strings.Contains(string(said), word) {
			t.Errorf("the components name %q off a cluster: %s", word, said)
		}
	}

	// Costs: the database is priced, Fargate is named as missing, and the
	// note says what the estimate leaves out.
	costs := page.Costs
	if db := pageComponentByID(t, page, "database"); db.Cost.Monthly == "" || db.Cost.Basis == "" {
		t.Errorf("the managed database is priced as diff resolves it: %+v", db.Cost)
	}
	if c := pageComponentByID(t, page, "service"); c.Cost.Missing != "the Fargate tasks" {
		t.Errorf("compute on Fargate is named as unpriced: %+v", c.Cost)
	}
	if c := pageComponentByID(t, page, "balancer"); c.Cost.Included == "" || c.Cost.Missing != "" {
		t.Errorf("rules on a load balancer of yours add none of its own: %+v", c.Cost)
	}
	if strings.Join(costs.Proposed.Missing, ",") != "Compute" {
		t.Errorf("the total is a subtotal without Compute: %+v", costs.Proposed)
	}
	if !strings.Contains(costs.Note, "leaves out the Fargate tasks and CloudWatch Logs") {
		t.Errorf("the note says what the estimate leaves out: %q", costs.Note)
	}
	runsOn := map[string]string{}
	for _, alt := range costs.Alternatives {
		runsOn[alt.Cloud] = alt.RunsOn
		for _, r := range alt.Rows {
			if alt.Cloud == "aws" && (r.ID == "compute" || r.ID == "service" && r.Proposed.Monthly != "") {
				t.Errorf("ECS compute is priced like a cluster: %+v", r)
			}
		}
	}
	// Elsewhere it runs where the rules would put it: that cloud's
	// container service once this build deploys there, a new cluster before.
	for cloud, want := range map[string]string{"aws": "On Amazon ECS on AWS Fargate",
		"gcp": "On a new Google Kubernetes Engine cluster", "azure": "On a new Azure Kubernetes Service cluster"} {
		if service := platform.Service(cloud); platformBuilt(service) {
			want = "On " + service.Title()
		}
		if runsOn[cloud] != want {
			t.Errorf("on %s the comparison says %q, want %q", cloud, runsOn[cloud], want)
		}
	}

	// Status: ECS is read with the aws CLI, which this machine lacks; no
	// kubectl is asked.
	if st := page.Status; st.Deployment != "unknown" || st.Reason != "no-tools" || st.Headline.Text != "Couldn't check, because the aws CLI is needed on this machine to read Amazon ECS on AWS Fargate." {
		t.Errorf("status = %+v", st)
	}
	if page.Environment.Line != "Planned for AWS · us-east-1" {
		t.Errorf("line = %q", page.Environment.Line)
	}

	// The list reads the file alone: runsOn: ecs is enough to describe it there.
	if saved := describeSaved(p.File); saved == nil || saved.Outline.Platform != platform.ECS {
		t.Errorf("the saved plan is described on %+v", saved)
	}

	// Where it runs: there is no cluster to name, so an empty one keeps the
	// file's cluster block as it was. (The listener's ARN holds the region,
	// so the move first does without it.)
	before, _ := os.ReadFile(p.File)
	before = regexp.MustCompile(`(?m)^\s+(existing|ecsCluster|listener|listenerPriorities):.*\n`).ReplaceAll(before, nil)
	if err := os.WriteFile(p.File, before, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, msg := post("/local/projects/where", change{"project": "prj_one", "account": "123456789012", "location": "us-west-2", "cluster": ""}); code != 200 {
		t.Fatalf("move without a cluster: %d %s", code, msg)
	}
	after, _ := os.ReadFile(p.File)
	if !strings.Contains(string(after), "location: us-west-2") || strings.Count(string(after), "name:") != strings.Count(string(before), "name:") {
		t.Fatalf("the move rewrites the region and nothing else:\n%s\n---\n%s", before, after)
	}
	if code, _ := post("/local/projects/where", change{"project": "prj_one", "account": "123456789012", "location": "us-west-2", "cluster": "Not A Name"}); code != 400 {
		t.Fatalf("a cluster name that is given is still checked, got %d", code)
	}
}

// The outline is shaped by its platform: a stack with no address gets no
// load balancer, one with an address and no listener of the customer's gets
// its own, a container need is refused off a cluster, and a container service
// with no entry of its own is said in general words.
func TestPlanOutlineIsShapedByItsPlatform(t *testing.T) {
	_, p, _ := ecsPlanFixture(t, false)
	load := func(edit func(string) string) *manifest.Manifest {
		t.Helper()
		b, _ := os.ReadFile(p.File)
		if err := os.WriteFile(p.File, []byte(edit(string(b))), 0o600); err != nil {
			t.Fatal(err)
		}
		m, err := manifest.Load(p.File)
		if err != nil {
			t.Fatalf("%v\n%s", err, edit(string(b)))
		}
		return m
	}
	part := func(o *planOutline, id string) planPart {
		t.Helper()
		for _, part := range o.Parts {
			if part.ID == id {
				return part
			}
		}
		t.Fatalf("no %s part: %+v", id, o.Parts)
		return planPart{}
	}

	// Its own load balancer, and the ECS cluster apply creates.
	m := load(func(s string) string {
		s = regexp.MustCompile(`(?m)^\s+(ecsCluster|listener|listenerPriorities): .*\n`).ReplaceAllString(s, "")
		return regexp.MustCompile(`(?m)^\s+existing:\n`).ReplaceAllString(s, "")
	})
	o := outlinePlan(p, m, platform.ECS)
	if b := part(o, "balancer"); b.Supply != "create" || !b.Billable || !strings.Contains(b.Summary, "https://shop.example.test") {
		t.Errorf("own load balancer = %+v", b)
	}
	if c := part(o, "service"); c.Supply != "create" || !strings.Contains(c.Summary, "the ECS cluster "+m.Installation+"-"+p.Target+", which apply creates") {
		t.Errorf("compute = %+v", c)
	}
	if !strings.Contains(strings.Join(o.Details, " "), "Secrets Manager secret differently/"+m.Installation+"/"+p.Target+"/openwork") || strings.Contains(strings.Join(o.Details, " "), "Kubernetes") {
		t.Errorf("details say where the stack's credentials are kept on ECS: %v", o.Details)
	}
	// The plan page's first sign-in reads the key from there, and from the
	// chart's own Secret on a cluster.
	if want := "the Secrets Manager secret differently/" + m.Installation + "/" + p.Target + "/openwork"; o.Secret != want {
		t.Errorf("where the keys are kept on ECS = %q, want %q", o.Secret, want)
	}
	if on := outlinePlan(p, m, platform.Cluster); on.Secret != "" {
		t.Errorf("where the keys are kept on a cluster = %q, want the chart's own Secret, said by the page", on.Secret)
	}

	// No address: no load balancer.
	m = load(func(s string) string { return regexp.MustCompile(`(?m)^\s+address: .*\n`).ReplaceAllString(s, "") })
	if b := part(outlinePlan(p, m, platform.ECS), "balancer"); !b.Off || b.Billable {
		t.Errorf("no address, no load balancer: %+v", b)
	}

	// A container database cannot run beside the application on ECS.
	m = load(func(s string) string {
		return regexp.MustCompile(`(?m)^(\s+)database:\n(\s+)provider: managed`).ReplaceAllString(s, "${1}database:\n${2}provider: container")
	})
	if db := part(outlinePlan(p, m, platform.ECS), "database"); db.Supply != "blocked" || db.Billable || !strings.Contains(db.Summary, "only on a cluster") {
		t.Errorf("a container database on ECS = %+v", db)
	}
	// The same on a cluster runs there.
	if db := part(outlinePlan(p, m, platform.Cluster), "database"); db.Supply != "shared" {
		t.Errorf("a container database on a cluster = %+v", db)
	}

	// A container service with no entry yet is said in general words.
	generic := genericServicePlan(platform.CloudRun).compute("inst", "web", manifest.Target{Cloud: "gcp"})
	if generic.State != "Google Cloud Run" || !strings.Contains(generic.Summary, "Google Cloud's managed container service") || strings.Contains(generic.Summary, "cluster") {
		t.Errorf("generic compute = %+v", generic)
	}
}

// A stack on ECS in an installation that runs OpenSandbox keeps the
// target's cluster for the sandboxes alone: the page shows both, and prices
// the cluster as before.
func TestProjectPageOnECSKeepsTheSandboxCluster(t *testing.T) {
	a, _, _ := ecsPlanFixture(t, true)
	fakeTools(t, nil, nil)
	page := a.projectPage(context.Background(), "prj_one")
	service, cluster, sandboxes := pageComponentByID(t, page, "service"), pageComponentByID(t, page, "compute"), pageComponentByID(t, page, "sandboxes")
	if service.Title != "Compute" || cluster.Title != "Sandbox cluster" || cluster.Cost.Monthly == "" || !strings.Contains(cluster.Details[0], "Only the sandbox runtime runs on these nodes") {
		t.Errorf("service %+v\ncluster %+v", service, cluster)
	}
	if !strings.Contains(strings.Join(sandboxes.Details, " "), "The application runs on Amazon ECS on AWS Fargate, apart from them.") || sandboxes.Cost.Included == "" {
		t.Errorf("sandboxes %+v", sandboxes)
	}
	if app := pageComponentByID(t, page, "app"); strings.Contains(app.Summary+strings.Join(app.Notes, " "), "cluster") {
		t.Errorf("the application on ECS names a cluster: %q %q", app.Summary, app.Notes)
	}
}

// containerAppsPlanFixture saves an OpenWork plan on Azure for a project
// and rewrites its setup file to run on Container Apps with a public
// address, without the OpenSandbox runtime. existing names a Container Apps
// environment of the customer's for the target, "" for none.
func containerAppsPlanFixture(t *testing.T, existing string) (*localConsole, environmentPlan) {
	t.Helper()
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	server := fakeProjectServer(t, "inst_one", "prj_one")
	a, base := startLocalConsole(t, settings{URL: server.URL, APIKey: "local-test"})
	c := signedIn(t, a, base)
	var p environmentPlan
	req := change{"name": "shop", "preset": "openwork", "destination": "azure", "account": "00000000-0000-0000-0000-000000000000", "location": "eastus",
		"adminEmail": "owner@example.test", "database": "managed", "cache": "off", "installation": "inst_one", "projectId": "prj_one"}
	if code, msg := postStack(t, c, base+"/local/environment/save", req, &p); code != 200 {
		t.Fatalf("save: %d %s", code, msg)
	}
	file, err := os.ReadFile(p.File)
	if err != nil {
		t.Fatal(err)
	}
	where := "${1}location: eastus"
	if !strings.Contains(string(file), "resourceGroup:") {
		where += "\n${1}resourceGroup: differently"
	}
	if existing != "" {
		where += "\n${1}network:\n${1}  resourceGroup: network\n${1}  virtualNetwork: corp-eastus\n${1}  endpointSubnet: private-endpoints\n${1}  mysqlSubnet: mysql" +
			"\n${1}existing:\n${1}  containerAppsEnvironment: " + existing
	}
	next := regexp.MustCompile(`(?m)^(\s+)location: eastus$`).ReplaceAllString(string(file), where)
	next = regexp.MustCompile(`(?m)^(\s+)target: (\S+)$`).ReplaceAllString(next, "${1}target: $2\n${1}runsOn: container-apps")
	next = regexp.MustCompile(`(?m)^(\s+)adminEmail: (\S+)$`).ReplaceAllString(next, "${1}adminEmail: $2\n${1}address: shop.example.test")
	next = regexp.MustCompile(`(?m)^runtime:\n(\s+.*\n)+`).ReplaceAllString(next, "")
	if err := os.WriteFile(p.File, []byte(next), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manifest.Load(p.File); err != nil {
		t.Fatalf("the Container Apps setup file does not load: %v\n%s", err, next)
	}
	return a, p
}

// On Container Apps the project page says the environment the apps run in,
// the environment's ingress as the public address, the stack's Key Vault
// and what stays unpriced, with no cluster and no Kubernetes word.
func TestProjectPageOnContainerAppsSaysItsOwnWords(t *testing.T) {
	a, p := containerAppsPlanFixture(t, "")
	fakeTools(t, nil, nil)
	page := a.projectPage(context.Background(), "prj_one")
	if page.RunsOn == nil || page.RunsOn.Platform != "container-apps" || page.RunsOn.Kubernetes {
		t.Fatalf("runs on = %+v", page.RunsOn)
	}
	service := pageComponentByID(t, page, "service")
	if service.Supply != "create" || service.Summary != "Runs the application's services as container apps, in the Container Apps environment differently-"+p.Target+", which apply creates for the target, on its serverless Consumption profile. There are no servers to look after." ||
		service.Cost.Missing != "what the apps use" || !strings.Contains(strings.Join(service.Details, " "), "Log Analytics workspace") {
		t.Errorf("compute = %+v", service)
	}
	ingress := pageComponentByID(t, page, "ingress")
	if ingress.Title != "Public address" || ingress.Supply != "create" || ingress.Cost.Included == "" || ingress.Cost.Missing != "" ||
		!strings.Contains(ingress.Summary, "https://shop.example.test on the environment's own ingress") {
		t.Errorf("ingress = %+v", ingress)
	}
	if app := pageComponentByID(t, page, "app"); !strings.Contains(app.Summary, "as container apps on Azure Container Apps") {
		t.Errorf("app = %q", app.Summary)
	}
	notesLeaveBillingToDetails(t, page)
	said, _ := json.Marshal(page.Components)
	for _, word := range []string{"Kubernetes", "namespace", "pod", "Helm", "node", "cluster", "load balancer of yours", "Fargate"} {
		if strings.Contains(string(said), word) {
			t.Errorf("the components name %q on Container Apps: %s", word, said)
		}
	}
	m, err := manifest.Load(p.File)
	if err != nil {
		t.Fatal(err)
	}
	vault := containerapps.VaultName(m.Installation, p.Target, m.Targets[p.Target].Account, "openwork")
	if details := strings.Join(outlinePlan(p, m, platform.ContainerApps).Details, " "); !strings.Contains(details, "the stack's Key Vault "+vault) || strings.Contains(details, "Kubernetes") {
		t.Errorf("details say the stack's Key Vault: %s", details)
	}
	if !strings.Contains(page.Costs.Note, "leaves out what the apps use, the Log Analytics workspace and Key Vault, which Azure bills by use") {
		t.Errorf("costs note = %q", page.Costs.Note)
	}
	if st := page.Status; st.Reason != "no-tools" || st.Headline.Text != "Couldn't check, because the Azure CLI is needed on this machine to read Azure Container Apps." {
		t.Errorf("status = %+v", st)
	}
}

// An environment the target names is the customer's: the apps join it and
// its logs are its own.
func TestProjectPageOnContainerAppsJoinsTheTargetsEnvironment(t *testing.T) {
	a, _ := containerAppsPlanFixture(t, "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/apps/providers/Microsoft.App/managedEnvironments/shared")
	fakeTools(t, nil, nil)
	page := a.projectPage(context.Background(), "prj_one")
	service := pageComponentByID(t, page, "service")
	if service.Supply != "existing" || !strings.Contains(service.Summary, "in your Container Apps environment shared,") || strings.Contains(strings.Join(service.Details, " "), "Log Analytics") {
		t.Errorf("compute in the target's environment = %+v", service)
	}
}

// A managed bucket a chart reaches over S3 is served on Container Apps by a
// gateway that is one more app of the stack; a chart that speaks Azure Blob
// is given the account itself.
func TestContainerAppsSaysABucketsGateway(t *testing.T) {
	notes := servicePlans[platform.ContainerApps].needDetails
	if got := notes(chart.NeedUse{Name: "files", Type: chart.ObjectStorage, How: chart.Managed, API: chart.APIs{"s3"}}); len(got) != 1 || !strings.Contains(got[0], "gateway that runs as one more app of the stack") {
		t.Errorf("an S3 bucket = %v", got)
	}
	if got := notes(chart.NeedUse{Name: "files", Type: chart.ObjectStorage, How: chart.Managed, API: chart.APIs{"s3", "azure-blob"}}); got != nil {
		t.Errorf("a chart that speaks Azure Blob gets no gateway: %v", got)
	}
	if got := notes(chart.NeedUse{Name: "database", Type: "mysql", How: chart.Managed}); got != nil {
		t.Errorf("a database gets no gateway: %v", got)
	}
}

// Fargate is priced from each service's task size and count: vCPU-hours
// and GB-hours at the reference rates, a service that scales at its fewest
// tasks. With no task to price there is no estimate, never a guess.
func TestFargateEstimateCountsEachServicesTasks(t *testing.T) {
	tr := &ecs.Translation{Services: []ecs.Service{
		{Key: "web", Desired: 2, Task: ecs.Task{CPU: 512, Memory: 1024}},
		{Key: "api", Desired: 1, Scale: &chart.PortableAutoscale{Min: 1, Max: 4}, Task: ecs.Task{CPU: 1024, Memory: 2048}},
		{Key: "idle", Desired: 0, Task: ecs.Task{CPU: 4096, Memory: 8192}},
	}}
	e := fargateEstimate(tr)
	if e == nil || e.Monthly != "72.08" || e.Quantity != "3 tasks · 2 vCPU, 4 GB in all" || e.Rate != "USD 0.04048/vCPU-hour + USD 0.004445/GB-hour" {
		t.Fatalf("estimate = %+v", e)
	}
	for _, want := range []string{"web 2 × 0.5 vCPU, 1 GB; api 1 × 1 vCPU, 2 GB", "counted at its fewest tasks", "us-east-1 reference rates", "CloudWatch Logs extra"} {
		if !strings.Contains(e.Basis, want) {
			t.Errorf("basis lacks %q: %s", want, e.Basis)
		}
	}
	if fargateEstimate(nil) != nil || fargateEstimate(&ecs.Translation{Services: []ecs.Service{{Key: "idle"}}}) != nil {
		t.Error("nothing to price gives no estimate")
	}
}

// ecsOwnNetwork takes the target's network and existing pieces out of an
// ECS fixture's setup file: Differently then creates the VPC with its NAT
// gateway, and a load balancer of the stack's own.
func ecsOwnNetwork(t *testing.T, file string) {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	next := regexp.MustCompile(`(?m)^(\s+)(network|existing):\n(\s+\S.*\n)+?(\s+location|\s+existing:|stacks:|\S)`).ReplaceAllStringFunc(string(b), func(block string) string {
		lines := strings.Split(block, "\n")
		return lines[len(lines)-1]
	})
	next = regexp.MustCompile(`(?m)^\s+(vpc|privateSubnets|ecsCluster|listener|listenerPriorities):.*\n`).ReplaceAllString(next, "")
	next = regexp.MustCompile(`(?m)^\s+(network|existing):\n`).ReplaceAllString(next, "")
	if err := os.WriteFile(file, []byte(next), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manifest.Load(file); err != nil {
		t.Fatalf("the setup file does not load: %v\n%s", err, next)
	}
}

// When Differently creates the network and the load balancer, both are
// priced: the NAT gateway and the load balancer by the hour. The tasks stay
// named as unpriced while the chart cannot be rendered here.
func TestProjectPageOnECSPricesTheNetworkAndLoadBalancer(t *testing.T) {
	a, p, _ := ecsPlanFixture(t, false)
	ecsOwnNetwork(t, p.File)
	fakeTools(t, nil, nil)
	page := a.projectPage(context.Background(), "prj_one")
	network := pageComponentByID(t, page, "network")
	if network.Supply != "create" || network.Cost.Monthly != "32.85" || network.Cost.Rate != "USD 0.045/hour" || !strings.Contains(network.Cost.Basis, "shared by the target's stacks") {
		t.Errorf("network = %+v", network)
	}
	balancer := pageComponentByID(t, page, "balancer")
	if balancer.Supply != "create" || balancer.Cost.Monthly != "16.43" || !strings.Contains(balancer.Cost.Basis, "LCUs") {
		t.Errorf("load balancer = %+v", balancer)
	}
	if c := pageComponentByID(t, page, "service"); c.Cost.Missing != "the Fargate tasks" {
		t.Errorf("tasks the chart did not size stay unpriced: %+v", c.Cost)
	}
	if strings.Join(page.Costs.Proposed.Missing, ",") != "Compute" || !strings.Contains(page.Costs.Note, "leaves out the Fargate tasks and CloudWatch Logs") {
		t.Errorf("costs = %+v, note %q", page.Costs.Proposed, page.Costs.Note)
	}
}

// What ECS would run is the chart as the real Helm renders it for the
// stack's values, read by the ECS recipe: the production profile's two web
// tasks at the smallest Fargate size, kept until the chart or entry changes.
func TestECSTasksAreTheChartRenderedForTheStack(t *testing.T) {
	needHelm(t)
	isolate(t)
	t.Setenv(homeEnv, t.TempDir())
	file := filepath.Join(t.TempDir(), "differently.yaml")
	content := notesTargets + notesChart(t) + "\n    runsOn: ecs\n    profile: production\n    inputs:\n      address: notes.example.test\n"
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := startLocalConsole(t, settings{})
	tr := a.ecsTasks(context.Background(), file, m, "notes")
	if tr == nil {
		t.Fatal("the notes chart gives no ECS tasks")
	}
	var web *ecs.Service
	for i := range tr.Services {
		if tr.Services[i].Key == "notes-web" {
			web = &tr.Services[i]
		}
	}
	if web == nil || web.Desired != 2 || web.Task.CPU != 256 || web.Task.Memory != 512 {
		t.Fatalf("services = %+v", tr.Services)
	}
	if e := fargateEstimate(tr); e == nil || !strings.Contains(e.Basis, "notes-web 2 × 0.25 vCPU, 0.5 GB") {
		t.Errorf("estimate = %+v", e)
	}
	if again := a.ecsTasks(context.Background(), file, m, "notes"); again != tr {
		t.Error("the chart is rendered again although nothing changed")
	}
}

// With the tasks known, the page prices them, and nothing in the total is
// missing: only CloudWatch Logs, billed by use, is left out. The same plan
// on AWS in the comparison is priced in full too.
func TestProjectPageOnECSPricesTheChartsTasks(t *testing.T) {
	a, p, _ := ecsPlanFixture(t, false)
	ecsOwnNetwork(t, p.File)
	fakeTools(t, nil, nil)
	tr := &ecs.Translation{Services: []ecs.Service{{Key: "den-web", Desired: 1, Task: ecs.Task{CPU: 512, Memory: 1024}},
		{Key: "den-api", Desired: 1, Task: ecs.Task{CPU: 1024, Memory: 2048}}}}
	was := ecsTasksOf
	ecsTasksOf = func(*localConsole, context.Context, string, *manifest.Manifest, string) *ecs.Translation { return tr }
	t.Cleanup(func() { ecsTasksOf = was })
	page := a.projectPage(context.Background(), "prj_one")
	service := pageComponentByID(t, page, "service")
	if service.Cost.Monthly != "54.06" || service.Cost.Missing != "" || service.Cost.Quantity != "2 tasks · 1.5 vCPU, 3 GB in all" {
		t.Errorf("the tasks are priced: %+v", service.Cost)
	}
	if len(page.Costs.Proposed.Missing) != 0 || !strings.Contains(page.Costs.Note, "On Amazon ECS on AWS Fargate it leaves out CloudWatch Logs, which AWS bills by use.") {
		t.Errorf("costs = %+v, note %q", page.Costs.Proposed, page.Costs.Note)
	}
	for _, alt := range page.Costs.Alternatives {
		if alt.Cloud == "aws" && len(alt.Total.Missing) != 0 {
			t.Errorf("the comparison's AWS card is priced in full: %+v", alt.Total)
		}
	}
}
