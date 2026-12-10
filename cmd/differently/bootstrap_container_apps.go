package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
)

// The runner of an Azure target that gets no cluster, whose stacks run on
// Container Apps. Its template (deploy/bootstrap/azure-container-apps.json)
// creates the runner's identity, with the rights this release declares for
// the kind and no right to assign a role, and a Container Apps job that runs
// as that identity. The template's deployment script checks the approval,
// starts the job and waits for it. The job checks the approval again, runs
// differently cloud apply for the target's network and state, then
// differently apply for the stacks the setup carries.
//
// The runner's identity is a deploy-time identity, apart from the identity
// each stack runs as: the template creates it, and nothing the runner
// deploys runs as it.

// bootstrapWork is what a bootstrap's runner deploys on its target.
type bootstrapWork struct {
	Kind   string
	Stacks map[string]chart.Stack
}

// checkWork says whether the setup's kind and stacks can be run.
func (s bootstrapSetup) checkWork() error {
	t := s.File.Targets[0]
	switch s.Kind {
	case runnerCluster:
		if len(s.Stacks) > 0 {
			return fmt.Errorf("the setup carries stacks for target %s, which gets a cluster: its stacks are deployed with differently apply from the setup file", t.Name)
		}
	case runnerContainerApps:
		if t.Cloud != "azure" {
			return fmt.Errorf("target %s is on %s, and Container Apps is Azure's", t.Name, t.Cloud)
		}
		if err := runnerReachesNetwork(t); err != nil {
			return err
		}
		for _, name := range slices.Sorted(maps.Keys(s.Stacks)) {
			if err := carryStack(name, s.Stacks[name], t.Name); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("the setup's kind is %q; this release's runners deploy %s", s.Kind, strings.Join(runnerKinds, " or "))
	}
	return nil
}

// carryStack says whether a setup can carry stack name to a runner in the
// cloud: everything it needs must be in the stack's entry and its chart's
// registry, because the runner has no setup folder, no local credentials
// and no person to ask. A version range, and updates with runner:
// external, are carried: the runner only applies, and a person or a
// schedule of theirs updates.
func carryStack(name string, s chart.Stack, target string) error {
	refuse := func(why string) error {
		return fmt.Errorf("stack %s cannot be carried to the runner of target %s: %s. Deploy it with differently apply from a machine that has the setup folder", name, target, why)
	}
	switch {
	case s.Target != target:
		return refuse("it is on target " + s.Target)
	case s.RunsOn != "" && s.RunsOn != platform.ContainerApps:
		return refuse("it runs on " + string(s.RunsOn))
	case !strings.HasPrefix(s.Release, "oci://") || s.Version == "":
		return refuse("its chart is not an oci:// address with a version")
	case len(s.Files) > 0 || s.Description != "" || s.Context != "":
		return refuse("it reads files beside the setup file")
	case s.Registry != nil:
		return refuse("it signs in to a registry with credentials the runner does not have")
	case len(s.Secrets) > 0:
		return refuse("its secrets are references the runner cannot read")
	case updaterNeedsACluster(s, platform.ContainerApps) != "":
		return refuse(updaterNeedsACluster(s, platform.ContainerApps))
	case s.Egress != nil:
		return refuse("egress rules are kept on a cluster")
	}
	for _, role := range slices.Sorted(maps.Keys(s.Needs)) {
		n := s.Needs[role]
		if n.Existing != "" || n.Cloudflare != nil || n.Vercel != nil {
			return refuse("need " + role + " uses credentials the runner does not have")
		}
	}
	return nil
}

// runnerReachesNetwork refuses a target whose network is in another
// resource group than the target's: a Container Apps runner's rights end at
// the target's group, and joining the network (linking the needs' private
// DNS zones, their private endpoints' subnet) needs rights in the network's.
// Azure ignores case in a resource group's name, so this does too.
func runnerReachesNetwork(t infraTarget) error {
	group := aksNetworkGroup(t.ResourceGroup, t.Network)
	if t.Network == nil || strings.EqualFold(group, t.ResourceGroup) {
		return nil
	}
	return fmt.Errorf("target %s's network %s is in resource group %s, and the runner a bootstrap makes may act only in %s. "+
		"Its needs join that network (Microsoft.Network/virtualNetworks/join/action, and Microsoft.Network/virtualNetworks/subnets/join/action on subnet %s), "+
		"which needs rights in %s: deploy this target with differently cloud apply and differently apply from a machine signed in as someone who has them",
		t.Name, t.Network.VirtualNetwork, group, t.ResourceGroup, t.Network.EndpointSubnet, group)
}

// bootstrapTargetGetsCluster says whether target t of setup file m gets a
// cluster: when a rule of docs/stacks/platforms.md needs one, as for cloud
// apply (targetClusterNeed), or when the target has one already, which
// apply keeps and its stacks stay on. A cluster the cloud cannot be asked
// about counts as one. Tests replace it.
var bootstrapTargetGetsCluster = func(ctx context.Context, m *manifest.Manifest, file string, t infraTarget) bool {
	if need, _ := targetClusterNeed(ctx, m, file, t); need {
		return true
	}
	has, _ := targetHasCluster(ctx, m, t.Name)
	return has
}

// bootstrapWorkFor is what target t's runner deploys: its cluster, or, on
// an Azure target that gets none, its stacks on Container Apps.
func bootstrapWorkFor(ctx context.Context, file string, t infraTarget) (bootstrapWork, error) {
	cluster := bootstrapWork{Kind: runnerCluster}
	if t.Cloud != "azure" || !manifest.IsManifest(file) {
		return cluster, nil
	}
	m, err := manifest.Load(file)
	if err != nil {
		return bootstrapWork{}, err
	}
	if bootstrapTargetGetsCluster(ctx, m, file, t) {
		return cluster, nil
	}
	if !platformBuilt(platform.ContainerApps) {
		return bootstrapWork{}, fmt.Errorf("target %s gets no cluster, and its stacks would run on Container Apps, which this build cannot deploy yet", t.Name)
	}
	work := bootstrapWork{Kind: runnerContainerApps, Stacks: map[string]chart.Stack{}}
	for name, s := range m.Stacks {
		if s.Target != t.Name {
			continue
		}
		if err := carryStack(name, s, t.Name); err != nil {
			return bootstrapWork{}, err
		}
		work.Stacks[name] = s
	}
	return work, nil
}

// azureContainerAppsProviders are the resource providers a Container Apps
// runner uses: Container Apps and its logs, the stacks' identities, the
// state account, and every provider an Azure recipe creates in.
func azureContainerAppsProviders() []string {
	set := append(slices.Clone(containerAppsProviders), needs.AzureRegistrations()...)
	slices.Sort(set)
	return slices.Compact(set)
}

// azureContainerAppsActions are what a Container Apps runner may do in the
// target's resource group: everything with Container Apps, their logs and
// what the recipes create; the environment's diagnostic setting, which
// sends its logs to its workspace without the workspace's key; a stack's
// file share and its backups: write a storage account, its file shares and
// read its key for the environment's mount, but never delete an account,
// so the state account is never deleted; create, change and attach user-assigned
// identities but never give one a federated credential; read the resource
// group, its deployments (where its approval is recorded) and the state
// account. Of Microsoft.Authorization only reading and writing locks, for
// the CanNotDelete lock a recipe puts on a protected need: never deleting
// one, so it may add protection and never remove it. The one role it may
// assign, Key Vault Secrets User, is a separate grant (runnerRights),
// conditioned to that role and to service principals other than the
// runner, not to a scope. A write can still turn a person's ReadOnly lock
// in the resource group into CanNotDelete; the recipes write only their
// own locks. It may change any storage account in the group, the state
// account included, and read its keys, for a stack's file share, but never
// delete one, as the cluster's runner, with Contributor, may.
func azureContainerAppsActions() []string {
	actions := []string{
		"Microsoft.App/*",
		"Microsoft.Authorization/locks/read",
		"Microsoft.Authorization/locks/write",
		"Microsoft.Insights/diagnosticSettings/*",
		"Microsoft.OperationalInsights/*",
		"Microsoft.RecoveryServices/*",
		"Microsoft.ManagedIdentity/userAssignedIdentities/read",
		"Microsoft.ManagedIdentity/userAssignedIdentities/write",
		"Microsoft.ManagedIdentity/userAssignedIdentities/delete",
		"Microsoft.ManagedIdentity/userAssignedIdentities/assign/action",
		"Microsoft.Resources/deployments/read",
		"Microsoft.Resources/subscriptions/resourceGroups/read",
		"Microsoft.Resources/subscriptions/resourceGroups/resources/read",
		"Microsoft.Storage/storageAccounts/read",
		"Microsoft.Storage/storageAccounts/write",
		"Microsoft.Storage/storageAccounts/listKeys/action",
		"Microsoft.Storage/storageAccounts/fileServices/*",
	}
	for _, namespace := range needs.AzureRunnerRegistrations() {
		actions = append(actions, namespace+"/*")
	}
	slices.Sort(actions)
	return slices.Compact(actions)
}

// azureProviderActions register the given resource providers, and read them.
func azureProviderActions(namespaces []string) []string {
	actions := make([]string, 0, len(namespaces)+1)
	for _, namespace := range namespaces {
		actions = append(actions, namespace+"/register/action")
	}
	return append(actions, "Microsoft.Resources/subscriptions/providers/read")
}

// azureAppsRunnerIdentity is a Container Apps runner's user-assigned
// identity: the target's, apart from every stack's.
func azureAppsRunnerIdentity(target string) string {
	if len(target) > 40 {
		target = target[:40]
	}
	return "differently-" + target + "-runner"
}

const (
	azureManagement  = "https://management.azure.com"
	containerAppsAPI = "2024-03-01"
)

var (
	// bootstrapJobPoll is how often the deployment script asks after the
	// job, and bootstrapJobWait how long it waits: the job's own timeout
	// is two hours, as the script's.
	bootstrapJobPoll = 20 * time.Second
	bootstrapJobWait = 115 * time.Minute

	jobExecutionRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// runnerStartJob is the deployment script's part on Container Apps, after
// the approval was checked: it starts the runner's job and waits for its
// execution to end, then prints what ran as JSON, the deployment's output.
func runnerStartJob(cmd *cobra.Command, s bootstrapSetup, job string) error {
	t := s.File.Targets[0]
	ctx := cmd.Context()
	// Azure ignores case in a resource ID, and the template's resourceId()
	// may spell the group as Azure keeps it rather than as the setup does.
	prefix := "/subscriptions/" + t.Account + "/resourceGroups/" + t.ResourceGroup + "/providers/Microsoft.App/jobs/"
	ok := len(job) > len(prefix) && strings.EqualFold(job[:len(prefix)], prefix)
	name := ""
	if ok {
		name = job[len(prefix):]
	}
	if !ok || !jobExecutionRE.MatchString(name) {
		return fmt.Errorf("%s is not a Container Apps job in resource group %s of subscription %s, where the setup's target is", job, t.ResourceGroup, t.Account)
	}
	out, err := toolRun(ctx, "az", "rest", "--method", "post", "--url", azureManagement+job+"/start?api-version="+containerAppsAPI, "--output", "json")
	if err != nil {
		return fmt.Errorf("could not start the runner's job %s: %w", name, err)
	}
	var started struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(out), &started); err != nil || !jobExecutionRE.MatchString(started.Name) {
		return fmt.Errorf("starting the runner's job %s answered no execution", name)
	}
	logs := fmt.Sprintf("its log is in the Log Analytics workspace beside it: ContainerAppConsoleLogs_CL | where ContainerJobName_s == %q and ContainerGroupName_s startswith %q", name, started.Name)
	deadline := time.Now().Add(bootstrapJobWait)
	for {
		status, err := toolRun(ctx, "az", "rest", "--method", "get", "--url", azureManagement+job+"/executions/"+started.Name+"?api-version="+containerAppsAPI,
			"--query", "properties.status", "--output", "tsv")
		if err != nil {
			return fmt.Errorf("could not read the runner's job execution %s: %w; %s", started.Name, err, logs)
		}
		switch status = strings.TrimSpace(status); status {
		case "Succeeded":
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{"job": job, "execution": started.Name, "status": status})
		case "Failed", "Stopped", "Degraded":
			return fmt.Errorf("the runner's job execution %s ended %s; %s", started.Name, status, logs)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the runner's job execution %s is still %s after %s, and goes on; %s", started.Name, status, bootstrapJobWait, logs)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(bootstrapJobPoll):
		}
	}
}

// bootstrapStackApply runs differently apply for the setup file, as a
// person would. Tests replace it.
var bootstrapStackApply func(cmd *cobra.Command, file string) error

func init() { bootstrapStackApply = runnerStackApply }

func runnerStackApply(cmd *cobra.Command, file string) error {
	apply := applyCmd()
	apply.SetArgs([]string{"-f", file})
	apply.SetOut(cmd.OutOrStdout())
	apply.SetErr(cmd.ErrOrStderr())
	apply.SetContext(cmd.Context())
	return apply.Execute()
}

// stackApplierHoldsSecretsRole says whoever applies the stacks holds Key
// Vault Secrets Officer on the target's resource group: set only in a
// Container Apps runner's job, whose approval gives it that role and no
// right to assign one (needs.Request.SecretsRoleHeld).
var stackApplierHoldsSecretsRole bool

// runnerInJob is the job's part on Container Apps, after the approval was
// checked: it writes the target and its stacks as a setup file in dir and
// deploys them, the target's network and state first.
func runnerInJob(cmd *cobra.Command, s bootstrapSetup, dir string) error {
	t := s.File.Targets[0]
	target := map[string]any{}
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &target); err != nil {
		return err
	}
	delete(target, "name") // the key names it
	doc := map[string]any{
		"version": 2, "installation": s.File.Installation, "cluster": s.File.Cluster, "runtime": s.File.Runtime,
		"targets": map[string]any{t.Name: target}, "stacks": s.Stacks,
	}
	raw, err = json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	file := filepath.Join(dir, "differently.yaml")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		return err
	}
	// What cannot be read back stops here, before anything is changed.
	if _, err := manifest.Load(file); err != nil {
		return fmt.Errorf("the setup's target and stacks cannot be read as a setup file: %w", err)
	}
	if err := bootstrapCloudApply(cmd, file, t.Name); err != nil {
		return err
	}
	if len(s.Stacks) == 0 {
		return nil
	}
	stackApplierHoldsSecretsRole = true
	defer func() { stackApplierHoldsSecretsRole = false }()
	return bootstrapStackApply(cmd, file)
}
