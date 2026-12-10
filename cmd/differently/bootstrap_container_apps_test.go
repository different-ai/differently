package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/rights"
	"github.com/different-ai/differently/internal/version"
)

// carried is a stack a setup can carry to a Container Apps runner.
func carried() chart.Stack {
	return chart.Stack{Release: "oci://ghcr.io/example/charts/notes", Version: "1.2.0", Target: "azure",
		Needs: map[string]chart.StackNeed{"database": {Provider: "managed"}}}
}

// The runner of a target without a cluster may assign one role, Key Vault
// Secrets User, to service principals other than itself, and no other:
// one conditioned role that assigns roles, nothing else of
// Microsoft.Authorization but locks, no federated credential on an
// identity. It may create what every Azure recipe creates, and register
// their providers.
func TestTheContainerAppsRunnerMayAssignOnlyKeyVaultSecretsUser(t *testing.T) {
	declared := runnerRights("azure", runnerContainerApps)
	if err := declared.Validate(); err != nil {
		t.Fatal(err)
	}
	var group, subscription []string
	assigns := 0
	for _, g := range declared.Grants {
		// The one role it may assign: Key Vault Secrets User, which each
		// stack's identity takes on its own vault.
		if g.Role == "Role Based Access Control Administrator" && g.Scope == scopeResourceGroup && slices.Equal(g.Assigns, []string{"Key Vault Secrets User"}) {
			assigns++
			continue
		}
		if len(g.Assigns) > 0 {
			t.Errorf("the runner may assign %v", g.Assigns)
		}
		if slices.Contains([]string{"Owner", "User Access Administrator", "Role Based Access Control Administrator", "Contributor"}, g.Role) {
			t.Errorf("the runner is declared %s", g.Role)
		}
		for _, a := range g.Actions {
			// Of Microsoft.Authorization, only adding the locks a recipe's
			// deletion protection makes: never deleting one, never a role.
			lock := g.Scope == scopeResourceGroup && (a == "Microsoft.Authorization/locks/read" || a == "Microsoft.Authorization/locks/write")
			if (strings.HasPrefix(strings.ToLower(a), "microsoft.authorization/") && !lock) || strings.Contains(a, "federatedIdentityCredentials") {
				t.Errorf("the runner may %s", a)
			}
		}
		switch g.Scope {
		case scopeResourceGroup:
			group = append(group, g.Actions...)
		case scopeSubscription:
			subscription = append(subscription, g.Actions...)
		}
	}
	if assigns != 1 {
		t.Errorf("the runner may assign Key Vault Secrets User through %d grants, want 1", assigns)
	}
	for _, namespace := range needs.AzureRunnerRegistrations() {
		if !slices.Contains(group, namespace+"/*") {
			t.Errorf("a recipe the runner applies creates in %s, which the runner may not use", namespace)
		}
	}
	for _, namespace := range needs.AzureRegistrations() {
		if !slices.Contains(subscription, namespace+"/register/action") {
			t.Errorf("a recipe creates in %s, which the runner may not register", namespace)
		}
	}
	for _, namespace := range containerAppsProviders {
		if !slices.Contains(subscription, namespace+"/register/action") {
			t.Errorf("a stack's recipe uses %s, which the runner may not register", namespace)
		}
	}
	// A stack's file share and its backups, and the environment's logs; never
	// deleting a storage account, so the state account is never deleted. A
	// managed bucket gives the stack identity a role, which the runner may
	// not, so it is refused there and the runner gets nothing more of
	// Microsoft.Storage.
	for _, a := range []string{"Microsoft.Insights/diagnosticSettings/*", "Microsoft.RecoveryServices/*", "Microsoft.Storage/storageAccounts/write", "Microsoft.Storage/storageAccounts/listKeys/action", "Microsoft.Storage/storageAccounts/fileServices/*"} {
		if !slices.Contains(group, a) {
			t.Errorf("the runner may not %s, which a stack's recipe needs", a)
		}
	}
	if slices.Contains(group, "Microsoft.Storage/storageAccounts/delete") || slices.Contains(group, "Microsoft.Storage/*") {
		t.Error("the runner may delete the state account")
	}
	if !slices.Contains(group, "Microsoft.Resources/deployments/read") {
		t.Error("the runner cannot read its own approval")
	}
	// A protected Azure cache renders a lock, which the runner must be able
	// to create.
	if !slices.Contains(group, "Microsoft.Authorization/locks/write") || slices.Contains(group, "Microsoft.Authorization/locks/delete") {
		t.Error("the runner cannot add a recipe's lock, or may remove one")
	}

	raw := azureBootstrapTemplate(runnerContainerApps)
	for _, admin := range []string{azureRoleContributor, "8e3af657-a8ff-443c-a75c-2fe8c4bcb635", "18d7d88d-d35e-4fb5-a5c3-7773c20a72d9"} {
		if bytes.Contains(raw, []byte(admin)) {
			t.Errorf("the template names role %s", admin)
		}
	}
	// One assignment assigns roles: Role Based Access Control Administrator,
	// conditioned to Key Vault Secrets User, for service principals other
	// than the runner.
	conditioned := 0
	armWalk(t, readAzureTemplate(t, runnerContainerApps), nil, func(r, _ map[string]any) {
		if r["type"] != "Microsoft.Authorization/roleAssignments" {
			return
		}
		props := r["properties"].(map[string]any)
		condition, ok := props["condition"].(string)
		if !ok {
			if strings.Contains(fmt.Sprint(props["roleDefinitionId"]), azureRoleAccessAdmin) {
				t.Errorf("an unconditioned assignment of Role Based Access Control Administrator: %v", r["name"])
			}
			return
		}
		conditioned++
		if !strings.Contains(fmt.Sprint(props["roleDefinitionId"]), azureRoleAccessAdmin) || !strings.Contains(condition, azureRoleSecretsUser) ||
			strings.Contains(condition, azureRoleSecretsOfficer) || !strings.Contains(condition, "GuidNotEquals") || !strings.Contains(condition, "'ServicePrincipal'") {
			t.Errorf("assignment %v assigns more than Key Vault Secrets User to other service principals: %v", r["name"], condition)
		}
	})
	if conditioned != 1 {
		t.Errorf("%d assignments assign roles, want 1", conditioned)
	}
	// Its identity is its own: neither the cluster's runner's nor a stack's.
	vars := readAzureTemplate(t, runnerContainerApps)["variables"].(map[string]any)
	if vars["identity"] != "[format('differently-{0}-runner', take(variables('target').name, 40))]" {
		t.Errorf("the runner's identity: %v", vars["identity"])
	}
}

// The job is the runner: it runs the release's script, checked by its
// SHA-256, as the runner's identity, once, from the Azure CLI image by
// digest; the deployment script starts it and waits.
func TestTheRunnerJobRunsAsTheRunnerIdentity(t *testing.T) {
	template := readAzureTemplate(t, runnerContainerApps)
	var job, script, runner map[string]any
	armWalk(t, template, nil, func(r, holder map[string]any) {
		switch r["type"] {
		case "Microsoft.App/jobs":
			job = r
		case "Microsoft.Resources/deploymentScripts":
			script = r
		case "Microsoft.Resources/deployments":
			if strings.Contains(r["name"].(string), "-apps-runner'") {
				runner = r
			}
		}
	})
	if job == nil || script == nil || runner == nil {
		t.Fatal("the template has no job, deployment script or runner deployment")
	}
	ids := job["identity"].(map[string]any)["userAssignedIdentities"].(map[string]any)
	if len(ids) != 1 || ids["[parameters('identityId')]"] == nil {
		t.Fatalf("the job runs as %v", ids)
	}
	if got := runner["properties"].(map[string]any)["parameters"].(map[string]any)["identityId"].(map[string]any)["value"]; got != "[reference(resourceId(variables('account'), variables('group'), 'Microsoft.Resources/deployments', format('differently-{0}-apps-state', take(variables('target').name, 35))), '2022-09-01').outputs.identityId.value]" {
		t.Fatalf("the job's identity comes from %v", got)
	}
	props := job["properties"].(map[string]any)
	config := props["configuration"].(map[string]any)
	if config["triggerType"] != "Manual" || config["replicaRetryLimit"] != float64(0) || config["replicaTimeout"] != float64(7200) {
		t.Errorf("the job's configuration: %v", config)
	}
	containers := props["template"].(map[string]any)["containers"].([]any)
	if len(containers) != 1 {
		t.Fatalf("%d containers", len(containers))
	}
	c := containers[0].(map[string]any)
	if c["image"] != bootstrapAzureCLIImage || !strings.Contains(bootstrapAzureCLIImage, "@sha256:") {
		t.Errorf("the job runs %v", c["image"])
	}
	command, _ := c["command"].([]any)
	args, _ := c["args"].([]any)
	if len(command) != 2 || command[0] != "/bin/bash" || command[1] != "-c" || len(args) != 1 || args[0] != azureJobScript() {
		t.Fatalf("the job runs %v %v", command, args)
	}
	for _, want := range []string{
		`az login --identity --client-id "$AZURE_CLIENT_ID" --output none`,
		`[ "$DIFFERENTLY_KIND" = "container-apps" ]`,
		`does not match its SHA-256`,
		`differently cloud bootstrap run --setup setup.json --in-job`,
	} {
		if !strings.Contains(azureJobScript(), want) {
			t.Errorf("the job's script lacks %q", want)
		}
	}
	env := map[string]any{}
	for _, e := range c["env"].([]any) {
		e := e.(map[string]any)
		if e["secretRef"] != nil {
			t.Errorf("the job reads a secret: %v", e)
		}
		env[e["name"].(string)] = e["value"]
	}
	if env["AZURE_CLIENT_ID"] != "[parameters('clientId')]" || env["DIFFERENTLY_JOB"] != "[resourceId('Microsoft.App/jobs', parameters('job'))]" || env["DIFFERENTLY_KIND"] != "[parameters('kind')]" {
		t.Errorf("the job's environment: %v", env)
	}
	sprops := script["properties"].(map[string]any)
	if !strings.Contains(sprops["scriptContent"].(string), `differently cloud bootstrap run --setup setup.json --job "$DIFFERENTLY_JOB"`) {
		t.Error("the deployment script does not start the job")
	}
	if deps, _ := script["dependsOn"].([]any); len(deps) != 1 || deps[0] != "[resourceId('Microsoft.App/jobs', parameters('job'))]" {
		t.Errorf("the deployment script runs before its job exists: %v", script["dependsOn"])
	}
	if strings.Contains(sprops["scriptContent"].(string), "az aks") {
		t.Error("the deployment script looks for a cluster")
	}
}

// appsSetup writes the setup of the example's Azure target without a
// cluster, carrying one stack, for release.
func appsSetup(t *testing.T, release string) (string, bootstrapSetup) {
	t.Helper()
	old := version.Version
	t.Cleanup(func() { version.Version = old })
	version.Version = release
	f := exampleInfra(t)
	target, err := bootstrapTarget(f, "azure")
	if err != nil {
		t.Fatal(err)
	}
	s, err := makeBootstrapSetup(f, target, bootstrapWork{Kind: runnerContainerApps, Stacks: map[string]chart.Stack{"notes": carried()}}, release, exampleSum)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "setup.json")
	if err := os.WriteFile(path, []byte(s.encode()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, s
}

// fakeJobCloud answers the approval's record and the job's start and
// executions, in order.
type fakeJobCloud struct {
	record   string
	statuses []string
	calls    []string
}

func (f *fakeJobCloud) install(t *testing.T) {
	t.Helper()
	old, poll := toolRun, bootstrapJobPoll
	t.Cleanup(func() { toolRun, bootstrapJobPoll = old, poll })
	bootstrapJobPoll = 0
	toolRun = func(_ context.Context, name string, args ...string) (string, error) {
		call := name + " " + strings.Join(args, " ")
		f.calls = append(f.calls, call)
		switch {
		case strings.HasPrefix(call, "az deployment group show "):
			return f.record, nil
		case strings.HasPrefix(call, "az rest --method post "):
			return `{"id":"x","name":"dfy-runner-a1b2c"}`, nil
		case strings.HasPrefix(call, "az rest --method get ") && len(f.statuses) > 0:
			status := f.statuses[0]
			f.statuses = f.statuses[1:]
			return status + "\n", nil
		}
		return "", errors.New("the runner asked something else: " + call)
	}
}

// runRunner runs differently cloud bootstrap run with args, recording what
// it deploys.
func runRunner(t *testing.T, args ...string) (deployed []string, out string, err error) {
	t.Helper()
	oldCloud, oldStacks := bootstrapCloudApply, bootstrapStackApply
	t.Cleanup(func() { bootstrapCloudApply, bootstrapStackApply = oldCloud, oldStacks })
	bootstrapCloudApply = func(_ *cobra.Command, file, target string) error {
		deployed = append(deployed, "cloud apply "+filepath.Base(file)+" "+target)
		return nil
	}
	bootstrapStackApply = func(_ *cobra.Command, file string) error {
		m, err := manifest.Load(file)
		if err != nil {
			return err
		}
		deployed = append(deployed, "apply "+filepath.Base(file)+" "+strings.Join(slices.Sorted(func(yield func(string) bool) {
			for name, s := range m.Stacks {
				if !yield(name + "@" + s.Target) {
					return
				}
			}
		}), ",")+" held="+map[bool]string{true: "yes", false: "no"}[stackApplierHoldsSecretsRole])
		return nil
	}
	cmd := bootstrapCmd()
	var b bytes.Buffer
	cmd.SetOut(&b)
	cmd.SetErr(&b)
	cmd.SetArgs(append([]string{"run"}, args...))
	err = cmd.Execute()
	return deployed, b.String(), err
}

// The deployment script checks the approval, starts the runner's job and
// waits for it to end; it deploys nothing itself.
func TestTheRunnerStartsItsJobAndWaitsForIt(t *testing.T) {
	declared := runnerRights("azure", runnerContainerApps)
	setupFile, s := appsSetup(t, "v0.1.0-rc.8")
	tgt := s.File.Targets[0]
	job := "/subscriptions/" + tgt.Account + "/resourceGroups/" + tgt.ResourceGroup + "/providers/Microsoft.App/jobs/dfy-runner"

	cloud := &fakeJobCloud{record: string(declared.JSON()), statuses: []string{"Running", "Processing", "Succeeded"}}
	cloud.install(t)
	deployed, out, err := runRunner(t, "--setup", setupFile, "--job", job)
	if err != nil || len(deployed) != 0 {
		t.Fatalf("%v %v\n%s", err, deployed, out)
	}
	if len(cloud.calls) != 5 || !strings.Contains(cloud.calls[0], "--name differently-azure-apps-state") ||
		cloud.calls[1] != "az rest --method post --url https://management.azure.com"+job+"/start?api-version=2024-03-01 --output json" ||
		!strings.Contains(cloud.calls[4], job+"/executions/dfy-runner-a1b2c?api-version=2024-03-01") {
		t.Fatalf("calls:\n%s", strings.Join(cloud.calls, "\n"))
	}
	if !strings.Contains(out, `"status":"Succeeded"`) || !strings.Contains(out, `"execution":"dfy-runner-a1b2c"`) {
		t.Fatalf("the deployment's output:\n%s", out)
	}

	// An execution that fails fails the deployment, and says where its log is.
	cloud = &fakeJobCloud{record: string(declared.JSON()), statuses: []string{"Running", "Failed"}}
	cloud.install(t)
	if _, _, err := runRunner(t, "--setup", setupFile, "--job", job); err == nil || !strings.Contains(err.Error(), "ended Failed") || !strings.Contains(err.Error(), "ContainerAppConsoleLogs_CL") {
		t.Fatalf("a failed job: %v", err)
	}

	// A job anywhere but the target's resource group is never started.
	cloud = &fakeJobCloud{record: string(declared.JSON())}
	cloud.install(t)
	other := strings.Replace(job, "/resourceGroups/"+tgt.ResourceGroup+"/", "/resourceGroups/elsewhere/", 1)
	if _, _, err := runRunner(t, "--setup", setupFile, "--job", other); err == nil || len(cloud.calls) != 1 {
		t.Fatalf("another group's job: %v\n%s", err, strings.Join(cloud.calls, "\n"))
	}

	// Azure ignores case in a resource ID: the same group, spelled as Azure
	// keeps it, is the target's.
	cloud = &fakeJobCloud{record: string(declared.JSON()), statuses: []string{"Succeeded"}}
	cloud.install(t)
	cased := strings.Replace(job, "/resourceGroups/"+tgt.ResourceGroup+"/", "/resourceGroups/"+strings.ToUpper(tgt.ResourceGroup)+"/", 1)
	if _, out, err := runRunner(t, "--setup", setupFile, "--job", cased); err != nil || len(cloud.calls) != 3 {
		t.Fatalf("the target's group in other case: %v\n%s\n%s", err, strings.Join(cloud.calls, "\n"), out)
	}

	// More than was approved: a new approval of this kind's template, and
	// the job is never started.
	narrower := *declared
	narrower.Grants = slices.DeleteFunc(slices.Clone(narrower.Grants), func(g rights.Grant) bool { return g.Role == "Key Vault Secrets Officer" })
	cloud = &fakeJobCloud{record: string(narrower.JSON())}
	cloud.install(t)
	_, _, err = runRunner(t, "--setup", setupFile, "--job", job)
	var approval *bootstrapApproval
	if !errors.As(err, &approval) || len(cloud.calls) != 1 || !strings.Contains(approval.Link, "azure-container-apps.json") ||
		!strings.Contains(err.Error(), "Key Vault Secrets Officer") || !strings.Contains(err.Error(), "Nothing was changed") {
		t.Fatalf("a narrower approval: %v\n%s", err, strings.Join(cloud.calls, "\n"))
	}

	// An approval of the other kind approves nothing here: the cluster's
	// runner is another identity, recorded elsewhere.
	cloud = &fakeJobCloud{}
	cloud.install(t)
	if _, _, err := runRunner(t, "--setup", setupFile, "--job", job); !errors.As(err, &approval) || !strings.Contains(err.Error(), "recorded no rights") {
		t.Fatalf("no record of this kind: %v", err)
	}

	// Each kind runs in its own way only.
	clusterSetup, _ := runnerSetup(t, "v0.1.0-rc.8")
	for _, args := range [][]string{
		{"--setup", clusterSetup, "--job", job},
		{"--setup", clusterSetup, "--in-job"},
		{"--setup", setupFile},
		{"--setup", setupFile, "--job", job, "--in-job"},
	} {
		cloud = &fakeJobCloud{record: string(declared.JSON())}
		cloud.install(t)
		if deployed, _, err := runRunner(t, args...); err == nil || len(cloud.calls) != 0 || len(deployed) != 0 {
			t.Errorf("%v ran: %v %v %v", args, err, cloud.calls, deployed)
		}
	}
}

// The job checks the approval again, deploys the target's network and
// state, then its stacks, holding the vaults' role by its approval.
func TestTheRunnerJobDeploysTheTargetThenItsStacks(t *testing.T) {
	declared := runnerRights("azure", runnerContainerApps)
	setupFile, _ := appsSetup(t, "v0.1.0-rc.8")
	(&fakeJobCloud{record: string(declared.JSON())}).install(t)
	deployed, out, err := runRunner(t, "--setup", setupFile, "--in-job")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if want := []string{"cloud apply differently.yaml azure", "apply differently.yaml notes@azure held=yes"}; !slices.Equal(deployed, want) {
		t.Fatalf("deployed %v, want %v", deployed, want)
	}
	if stackApplierHoldsSecretsRole {
		t.Fatal("the held role outlives the job's apply")
	}

	narrower := *declared
	narrower.Grants = narrower.Grants[1:]
	cloud := &fakeJobCloud{record: string(narrower.JSON())}
	cloud.install(t)
	if deployed, _, err := runRunner(t, "--setup", setupFile, "--in-job"); err == nil || len(deployed) != 0 || len(cloud.calls) != 1 {
		t.Fatalf("a narrower approval deployed %v (%v)", deployed, err)
	}
}

// A target that gets no cluster carries its stacks to its runner, when
// Container Apps is built and each stack needs nothing beside the setup
// file; any other target's runner deploys its cluster.
func TestABootstrapCarriesStacksOnlyToATargetWithoutACluster(t *testing.T) {
	f := exampleInfra(t)
	target, err := bootstrapTarget(f, "azure")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "differently.yaml")
	write := func(stack string) {
		t.Helper()
		doc := "version: 2\ninstallation: acme\ncluster:\n  name: differently\ntargets:\n  azure:\n    cloud: azure\n    account: " + target.Account +
			"\n    location: " + target.Location + "\n    resourceGroup: " + target.ResourceGroup + "\nstacks:\n  notes:\n" + stack
		if err := os.WriteFile(file, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("    release: oci://ghcr.io/example/charts/notes\n    version: 1.2.0\n    target: azure\n")

	if work, err := bootstrapWorkFor(context.Background(), file, target); err != nil || work.Kind != runnerCluster || work.Stacks != nil {
		t.Fatalf("a target with a cluster: %+v %v", work, err)
	}
	old := bootstrapTargetGetsCluster
	t.Cleanup(func() { bootstrapTargetGetsCluster = old })
	bootstrapTargetGetsCluster = func(context.Context, *manifest.Manifest, string, infraTarget) bool { return false }
	built := stackPlatforms[platform.ContainerApps]
	delete(stackPlatforms, platform.ContainerApps)
	_, refused := bootstrapWorkFor(context.Background(), file, target)
	stackPlatforms[platform.ContainerApps] = built
	if refused == nil || !strings.Contains(refused.Error(), "cannot deploy yet") {
		t.Fatalf("a build without Container Apps: %v", refused)
	}
	withPlatform(t, newFakePlatform(platform.ContainerApps))
	work, err := bootstrapWorkFor(context.Background(), file, target)
	if err != nil || work.Kind != runnerContainerApps || len(work.Stacks) != 1 || work.Stacks["notes"].Version != "1.2.0" {
		t.Fatalf("a target without a cluster: %+v %v", work, err)
	}
	plan, err := makeBootstrapPlan(f, target, work, "v0.1.0-rc.7", exampleSum)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Kind != runnerContainerApps || !strings.Contains(plan.Link, "azure-container-apps.json") || plan.Cluster != "" ||
		!strings.Contains(plan.Steps[1], "differently-azure-runner") || !strings.Contains(plan.Steps[1], "may assign only Key Vault Secrets User") || !strings.Contains(plan.Steps[2], "(notes)") {
		t.Fatalf("plan: %+v", plan)
	}
	for _, line := range plan.Rights {
		if (strings.Contains(line, "Access Control Administrator") && !strings.Contains(line, "may give others Key Vault Secrets User on resourceGroup")) || strings.Contains(line, "Contributor on resourceGroup") {
			t.Errorf("the plan gives the runner %s", line)
		}
	}
	back, err := readBootstrapSetup([]byte(plan.Setup))
	if err != nil || back.Kind != runnerContainerApps || back.Stacks["notes"].Release != "oci://ghcr.io/example/charts/notes" {
		t.Fatalf("the setup reads back as %+v (%v)", back, err)
	}

	// What the runner could not do is refused when the link is made.
	for stack, why := range map[string]string{
		"    release: ./charts/notes\n    target: azure\n":                                                                           "oci://",
		"    release: oci://ghcr.io/example/charts/notes\n    version: 1.2.0\n    target: azure\n    secrets:\n      KEY: env:KEY\n": "secrets",
		"    release: oci://ghcr.io/example/charts/notes\n    version: 1.2.0\n    target: azure\n    runsOn: cluster\n":              "runs on cluster",
	} {
		write(stack)
		if _, err := bootstrapWorkFor(context.Background(), file, target); err == nil || !strings.Contains(err.Error(), "cannot be carried") || !strings.Contains(err.Error(), why) {
			t.Errorf("%q: %v", why, err)
		}
	}

	// A version range, and updates a person or a schedule of theirs runs,
	// are carried: the runner only applies. The updater in a cluster is
	// refused in the words apply uses.
	for stack, version := range map[string]string{
		"    release: oci://ghcr.io/example/charts/notes\n    version: ^1.2.0\n    target: azure\n":                                                         "^1.2.0",
		"    release: oci://ghcr.io/example/charts/notes\n    version: ^1.2.0\n    target: azure\n    updates:\n      auto: true\n      runner: external\n": "^1.2.0",
	} {
		write(stack)
		if work, err := bootstrapWorkFor(context.Background(), file, target); err != nil || work.Stacks["notes"].Version != version {
			t.Errorf("%q: %+v %v", stack, work, err)
		}
	}
	write("    release: oci://ghcr.io/example/charts/notes\n    version: ^1.2.0\n    target: azure\n    updates:\n      auto: true\n")
	m, err := manifest.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	why := updaterNeedsACluster(m.Stacks["notes"], platform.ContainerApps)
	if _, err := bootstrapWorkFor(context.Background(), file, target); why == "" || err == nil || !strings.Contains(err.Error(), "cannot be carried") || !strings.Contains(err.Error(), why) {
		t.Errorf("updates.auto with the runner in a cluster: %v", err)
	}

	// A setup is read only as its kind allows.
	s, err := makeBootstrapSetup(f, target, bootstrapWork{Kind: runnerCluster}, "v0.1.0-rc.7", exampleSum)
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*bootstrapSetup){
		"stacks on a cluster": func(s *bootstrapSetup) { s.Stacks = map[string]chart.Stack{"notes": carried()} },
		"an unknown kind":     func(s *bootstrapSetup) { s.Kind = "vm" },
		"no kind":             func(s *bootstrapSetup) { s.Kind = "" },
	} {
		bad := s
		change(&bad)
		if _, err := readBootstrapSetup([]byte(bad.encode())); err == nil {
			t.Errorf("%s was read", name)
		}
	}
}

// Without a test's answer, a bootstrap asks the rules cloud apply follows
// and then the cloud: a target no rule gives a cluster runs its stacks on
// Container Apps, unless it has a cluster already or the cloud cannot say.
func TestABootstrapAsksTheRulesAndTheCloudWhetherATargetGetsACluster(t *testing.T) {
	withPlatform(t, newFakePlatform(platform.ContainerApps))
	clouds := newFakeClouds(t)
	f := exampleInfra(t)
	target, err := bootstrapTarget(f, "azure")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "differently.yaml")
	write := func(more string) {
		t.Helper()
		doc := "version: 2\ninstallation: acme\ncluster:\n  name: differently\n" + more + "targets:\n  azure:\n    cloud: azure\n    account: " + target.Account +
			"\n    location: " + target.Location + "\n    resourceGroup: " + target.ResourceGroup + "\n"
		if err := os.WriteFile(file, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	kind := func() string {
		t.Helper()
		work, err := bootstrapWorkFor(context.Background(), file, target)
		if err != nil {
			t.Fatal(err)
		}
		return work.Kind
	}

	write("")
	if got := kind(); got != runnerContainerApps {
		t.Errorf("no rule gives the target a cluster and the cloud has none: %s", got)
	}
	clouds.clusters["azure/"+target.Account+"/differently"] = map[string]any{"provisioningState": "Succeeded", "location": target.Location,
		"id": "/subscriptions/" + target.Account + "/resourceGroups/" + target.ResourceGroup + "/providers/Microsoft.ContainerService/managedClusters/differently"}
	if got := kind(); got != runnerCluster {
		t.Errorf("a cluster the target has stays, and its runner deploys it: %s", got)
	}
	delete(clouds.clusters, "azure/"+target.Account+"/differently")
	clouds.readErr[target.Account] = "(AuthorizationFailed) The client does not have authorization to perform action 'Microsoft.ContainerService/managedClusters/read'"
	if got := kind(); got != runnerCluster {
		t.Errorf("a cluster the cloud cannot be asked about counts as one: %s", got)
	}
	delete(clouds.readErr, target.Account)
	write("runtime:\n  opensandbox: true\n")
	if got := kind(); got != runnerCluster {
		t.Errorf("OpenSandbox gives every target a cluster: %s", got)
	}
}

// A target whose network is in another resource group is refused before a
// link is made: the runner's rights end at the target's group, and the
// needs join the network. (The network's other fields are checked when the
// setup is made, by the rules of targets with or without a cluster.)
func TestTheRunnerKeepsToTheTargetsResourceGroup(t *testing.T) {
	f := exampleInfra(t)
	target, err := bootstrapTarget(f, "azure")
	if err != nil {
		t.Fatal(err)
	}
	setup := func(kind string, n *manifest.Network) bootstrapSetup {
		tt := target
		tt.Network = n
		s := bootstrapSetup{File: infraFile{Targets: []infraTarget{tt}}, Kind: kind}
		if kind == runnerContainerApps {
			s.Stacks = map[string]chart.Stack{"notes": carried()}
		}
		return s
	}
	elsewhere := &manifest.Network{ResourceGroup: "corp-network", VirtualNetwork: "corp", EndpointSubnet: "private-endpoints"}
	err = setup(runnerContainerApps, elsewhere).checkWork()
	if err == nil || !strings.Contains(err.Error(), "resource group corp-network") || !strings.Contains(err.Error(), "may act only in "+target.ResourceGroup) ||
		!strings.Contains(err.Error(), "virtualNetworks/join/action") || !strings.Contains(err.Error(), "subnets/join/action on subnet private-endpoints") {
		t.Fatalf("a network in another group: %v", err)
	}
	// The same network in the target's own group (in any case, as Azure
	// reads a group's name), or the group left out, is the runner's to
	// join; a target with a cluster keeps its own rules.
	for _, s := range []bootstrapSetup{
		setup(runnerContainerApps, &manifest.Network{ResourceGroup: target.ResourceGroup, VirtualNetwork: "corp", EndpointSubnet: "private-endpoints"}),
		setup(runnerContainerApps, &manifest.Network{ResourceGroup: strings.ToUpper(target.ResourceGroup), VirtualNetwork: "corp", EndpointSubnet: "private-endpoints"}),
		setup(runnerContainerApps, &manifest.Network{VirtualNetwork: "corp", EndpointSubnet: "private-endpoints"}),
		setup(runnerContainerApps, nil),
		setup(runnerCluster, elsewhere),
	} {
		if err := s.checkWork(); err != nil {
			t.Errorf("%s with %+v: %v", s.Kind, s.File.Targets[0].Network, err)
		}
	}
}
