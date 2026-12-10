package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/rights"
	"github.com/different-ai/differently/internal/version"
)

// The rights of a bootstrap's runner, declared by this release as data
// (internal/rights): what the template a person approves grants the
// runner's identity, generated from the same declaration, and what the
// runner checks before it acts. The declarations are committed at
// deploy/bootstrap/rights.json, so a release that widens the runner's
// rights shows it in that file's diff.
//
// A release whose runner needs more than the target's approval gave stops
// before it changes anything and hands a person a new approval: on Azure,
// the Deploy to Azure link to this release's template, with the same setup.
// The runner can never give itself a right: the one role that assigns roles
// is conditioned on the roles the release names, to service principals
// other than the runner.

// bootstrapRightsFile is where the declarations are committed.
const bootstrapRightsFile = "deploy/bootstrap/rights.json"

// Scopes the declared sets name, which each cloud's template resolves.
const (
	// scopeResourceGroup is the target's resource group (Azure).
	scopeResourceGroup = rights.ResourceGroup
	// scopeStateAccount is the target's state storage account (Azure).
	scopeStateAccount = "stateAccount"
	// scopeSubscription is the target's subscription (Azure).
	scopeSubscription = "subscription"
)

// Kinds of target a runner deploys, named for where the target's work runs
// (internal/platform). Each kind has its own declared rights, template,
// identity and record, so a target that changes kind is approved again.
const (
	// runnerCluster is a target with a cluster: the runner runs
	// differently cloud apply.
	runnerCluster = string(platform.Cluster)
	// runnerContainerApps is an Azure target with no cluster, whose stacks
	// run on Container Apps: the runner is a Container Apps job that runs
	// differently cloud apply for the target's network and state, then
	// differently apply for its stacks.
	runnerContainerApps = string(platform.ContainerApps)
)

// runnerKinds are every kind, in the order the declarations list them.
var runnerKinds = []string{runnerCluster, runnerContainerApps}

// runnerRights is what this release's runner needs on a cloud for a kind
// of target, nil when there is no runner there.
func runnerRights(cloud, kind string) *rights.Set {
	var grants []rights.Grant
	switch cloud + "/" + kind {
	case "azure/" + runnerCluster:
		grants = []rights.Grant{
			{Scope: scopeResourceGroup, Role: "Contributor",
				Why: "creates the cluster, its network and its identity in the target's resource group"},
			{Scope: scopeResourceGroup, Role: "Role Based Access Control Administrator", Assigns: []string{"Network Contributor"},
				Why: "gives the cluster's identity Network Contributor on its network"},
			{Scope: scopeStateAccount, Role: "Storage Blob Data Contributor",
				Why: "keeps cloud apply's state"},
			{Scope: scopeSubscription, Actions: azureRegisterActions(),
				Why: "registers the resource providers the cluster needs"},
		}
	case "azure/" + runnerContainerApps:
		// No Contributor, and of roles only Key Vault Secrets User to
		// assign, in the group, to service principals other than itself
		// (the recipe gives it to each stack's identity on its own
		// vault; the condition limits the role, not the scope): the resource providers the
		// stacks and their needs use, in the target's resource group, and
		// the data roles the needs' state and passwords take.
		grants = []rights.Grant{
			{Scope: scopeResourceGroup, Actions: azureContainerAppsActions(),
				Why: "creates the stacks' Container Apps, their identities, logs, file shares and backups, and what the needs' recipes create, in the target's resource group"},
			{Scope: scopeResourceGroup, Role: "Role Based Access Control Administrator", Assigns: []string{"Key Vault Secrets User"},
				Why: "gives Key Vault Secrets User on the vaults in the target's group; the recipe assigns it to each stack's identity on its own vault"},
			{Scope: scopeResourceGroup, Role: "Key Vault Secrets Officer",
				Why: "writes the passwords the needs' recipes generate into the Key Vaults they create there"},
			{Scope: scopeStateAccount, Role: "Storage Blob Data Contributor",
				Why: "keeps cloud apply's state and the needs' state"},
			{Scope: scopeSubscription, Actions: azureProviderActions(azureContainerAppsProviders()),
				Why: "registers the resource providers the stacks and their needs use"},
		}
	default:
		return nil
	}
	s := rights.Set{Format: rights.Format, Holder: rights.Runner, Cloud: cloud, Grants: grants}.Canonical()
	return &s
}

// runnerRightsFor is what this release's runner needs on target t, for a
// kind of target.
func runnerRightsFor(t infraTarget, kind string) (rights.Set, error) {
	s := runnerRights(t.Cloud, kind)
	if s == nil {
		return rights.Set{}, fmt.Errorf("target %s is on %s, where this release has no bootstrap runner for a target of kind %s", t.Name, t.Cloud, kind)
	}
	out := *s
	out.Release = "v" + strings.TrimPrefix(version.Version, "v")
	return out, nil
}

// bootstrapRightsDocument is every declaration of this release, by holder,
// cloud and kind, as committed.
func bootstrapRightsDocument() []byte {
	doc := map[string]map[string]map[string]rights.Set{rights.Runner: {}}
	for _, cloud := range []string{"aws", "azure", "gcp"} {
		for _, kind := range runnerKinds {
			if s := runnerRights(cloud, kind); s != nil {
				if doc[rights.Runner][cloud] == nil {
					doc[rights.Runner][cloud] = map[string]rights.Set{}
				}
				doc[rights.Runner][cloud][kind] = *s
			}
		}
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// bootstrapApproval is what a person opens to approve rights a release of
// the runner needs, because the target's last approval did not give them.
type bootstrapApproval struct {
	Target string `json:"target"`
	Cloud  string `json:"cloud"`
	// Release is the release that needs the rights.
	Release string `json:"release"`
	// Missing are the rights, in words.
	Missing []string `json:"missing"`
	// Link opens the approval in the cloud's console; Setup is the value
	// to paste there, and Command one to run instead of a link.
	Link    string   `json:"link,omitempty"`
	Setup   string   `json:"setup,omitempty"`
	Command string   `json:"command,omitempty"`
	Steps   []string `json:"steps"`
}

func (a *bootstrapApproval) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Differently %s needs rights on target %s that its approval did not give the runner:\n", a.Release, a.Target)
	for _, m := range a.Missing {
		fmt.Fprintf(&b, "  - %s\n", m)
	}
	b.WriteString("Nothing was changed. The runner never widens its own rights; a person approves them:\n")
	if a.Link != "" {
		fmt.Fprintf(&b, "  Approval link: %s\n", a.Link)
	}
	if a.Command != "" {
		fmt.Fprintf(&b, "  Command: %s\n", a.Command)
	}
	if a.Setup != "" {
		fmt.Fprintf(&b, "  Setup, to paste: %s\n", a.Setup)
	}
	for i, step := range a.Steps {
		fmt.Fprintf(&b, "  %d. %s\n", i+1, step)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// approvalForm is how a cloud's bootstrap is approved, and where an
// approval leaves the rights it gave. Azure is built. AWS and Google Cloud
// slot in here once their bootstraps are (docs/architecture/install-from-a-browser.md#when-a-release-needs-more-rights):
//
//   - AWS: the record is the bootstrap stack's `Rights` output (aws
//     cloudformation describe-stacks); the approval is an update of that
//     stack to the release's template, with CAPABILITY_NAMED_IAM, reviewed
//     as a change set in the CloudFormation console.
//   - Google Cloud: the record is bootstrap/rights.json in the state
//     bucket, written by the Cloud Shell command as the person who runs it;
//     the approval is the release's Cloud Shell command again.
type approvalForm interface {
	// approved reads the rights the target's last approval gave its
	// runner. With no record it returns the zero Set, which approves
	// nothing.
	approved(ctx context.Context, s bootstrapSetup) (rights.Set, error)
	// request is the approval of this release's rights, for setup s.
	request(s bootstrapSetup, missing []string) *bootstrapApproval
}

var approvalForms = map[string]approvalForm{"azure": azureApprovalForm{}}

// azureApprovalForm: an approval is a deployment of the kind's template,
// which records the rights it granted as the outputs of its nested state
// deployment in the target's resource group: differently-<target>-state
// for a cluster, differently-<target>-apps-state on Container Apps.
type azureApprovalForm struct{}

// azureBootstrapDeployment is the name of one of a kind's nested
// deployments, as its template names them, at most 64 characters.
func azureBootstrapDeployment(target, kind, step string) string {
	take, infix := azureDeploymentNaming(kind)
	if len(target) > take {
		target = target[:take]
	}
	return "differently-" + target + "-" + infix + step
}

// azureDeploymentNaming is how many characters of the target's name a
// kind's deployment names keep, and what follows them.
func azureDeploymentNaming(kind string) (take int, infix string) {
	if kind == runnerContainerApps {
		return 35, "apps-"
	}
	return 40, ""
}

func (azureApprovalForm) approved(ctx context.Context, s bootstrapSetup) (rights.Set, error) {
	t := s.File.Targets[0]
	record := azureBootstrapDeployment(t.Name, s.Kind, "state")
	out, err := toolRun(ctx, "az", "deployment", "group", "show", "--subscription", t.Account, "--resource-group", t.ResourceGroup,
		"--name", record, "--query", "properties.outputs.rights.value", "--output", "json")
	if err != nil {
		if strings.Contains(err.Error(), "DeploymentNotFound") || strings.Contains(err.Error(), "could not be found") {
			return rights.Set{}, nil
		}
		return rights.Set{}, fmt.Errorf("could not read what the approval of target %s gave the runner (deployment %s): %w", t.Name, record, err)
	}
	raw := strings.TrimSpace(out)
	if raw == "" || raw == "null" {
		return rights.Set{}, nil
	}
	return rights.Parse([]byte(raw))
}

func (azureApprovalForm) request(s bootstrapSetup, missing []string) *bootstrapApproval {
	t := s.File.Targets[0]
	return &bootstrapApproval{
		Target: t.Name, Cloud: t.Cloud, Release: s.Release, Missing: missing,
		Link: azureBootstrapLink(t.Tenant, s.Release, s.Kind), Setup: s.encode(),
		Steps: []string{
			"Sign in: open the link as someone who may assign roles in subscription " + t.Account + ". It opens the template of " + s.Release + ", which grants the rights above.",
			"Review: choose subscription " + t.Account + " and region " + t.Location + ", paste the same setup into Setup, and read the role assignments.",
			"Approve: select Review + create, then Create. The deployment gives the runner the new rights and runs it again.",
		},
	}
}

// readBootstrapSetup reads the setup a runner is given, as strictly as the
// template's author wrote it: one target, a release and its SHA-256.
func readBootstrapSetup(b []byte) (bootstrapSetup, error) {
	var s bootstrapSetup
	if err := strictJSON(bytes.TrimSpace(b), &s); err != nil {
		return bootstrapSetup{}, fmt.Errorf("the setup cannot be read: %w", err)
	}
	if s.Version != bootstrapSetupVersion {
		return bootstrapSetup{}, fmt.Errorf("the setup is version %d, and this release reads version %d: copy it again from differently cloud bootstrap", s.Version, bootstrapSetupVersion)
	}
	if !bootstrapReleaseRE.MatchString(s.Release) || !bootstrapSHA256RE.MatchString(s.SHA256) {
		return bootstrapSetup{}, fmt.Errorf("the setup names no release with its SHA-256")
	}
	if err := s.File.normalize(); err != nil {
		return bootstrapSetup{}, fmt.Errorf("the setup's target cannot be read: %w", err)
	}
	if len(s.File.Targets) != 1 {
		return bootstrapSetup{}, fmt.Errorf("the setup holds %d targets, and a bootstrap carries one", len(s.File.Targets))
	}
	if err := s.checkWork(); err != nil {
		return bootstrapSetup{}, err
	}
	return s, nil
}

// checkRunnerRights compares what this release's runner needs on the
// setup's target with what the target's approval gave it. It changes
// nothing: more needed is a *bootstrapApproval, and the rights the
// approval gives that this release no longer uses are notes.
func checkRunnerRights(ctx context.Context, s bootstrapSetup) (notes []string, err error) {
	t := s.File.Targets[0]
	needed, err := runnerRightsFor(t, s.Kind)
	if err != nil {
		return nil, err
	}
	form, ok := approvalForms[t.Cloud]
	if !ok {
		return nil, bootstrapBuilt(t)
	}
	approved, err := form.approved(ctx, s)
	if err != nil {
		return nil, err
	}
	d := rights.Compare(needed, approved)
	if d.Widens() {
		missing := d.Lines()
		if approved.Holder == "" {
			missing = append([]string{"the approval recorded no rights, so every right counts as new"}, missing...)
		}
		return nil, form.request(s, missing)
	}
	for _, g := range d.Unused {
		notes = append(notes, "The approval also gives the runner "+g.Words()+", which "+s.Release+" does not use. "+
			"Approving again records the narrower rights but never deletes a role assignment (templates deploy incrementally): a person removes it in Access control (IAM); the runner never does.")
	}
	return notes, nil
}

// bootstrapCloudApply runs differently cloud apply for the target, as a
// person would with --yes. Tests replace it.
var bootstrapCloudApply func(cmd *cobra.Command, file, target string) error

func init() { bootstrapCloudApply = runnerCloudApply }

func runnerCloudApply(cmd *cobra.Command, file, target string) error {
	var apply *cobra.Command
	for _, c := range infraCmds() {
		if c.Name() == "apply" {
			apply = c
		}
	}
	apply.SetArgs([]string{"-f", file, "--target", target, "--yes"})
	apply.SetOut(cmd.OutOrStdout())
	apply.SetErr(cmd.ErrOrStderr())
	apply.SetContext(cmd.Context())
	return apply.Execute()
}

// bootstrapRunCmd is what a bootstrap's runner runs inside the cloud
// account, as the runner's identity.
func bootstrapRunCmd() *cobra.Command {
	var setupFile, job string
	var inJob bool
	cmd := &cobra.Command{
		Use:   "run",
		Short: "What a bootstrap's runner runs in the cloud account: check its approval, then deploy the target",
		Long: `What a bootstrap's runner runs inside the target's cloud account, as the
runner's identity, after it checked this release's SHA-256.

It reads the setup, compares the rights this release's runner needs
(deploy/bootstrap/rights.json) with what the target's approval gave it,
and stops before changing anything when it needs more: it prints a new
approval link for a person, the template of this release with the same
setup. The runner never widens its own rights. Otherwise it runs
differently cloud apply --yes for the setup's one target.

A target with no cluster, whose stacks run on Container Apps, has a
Container Apps job as its runner. The deployment script runs this with
--job JOB: it checks the approval, starts the job and waits for it. The
job runs this with --in-job: it checks the approval again, runs
differently cloud apply for the target's network and state, then
differently apply for the stacks the setup carries.

On Azure the approval's record is the outputs of the deployment
differently-<target>-state (differently-<target>-apps-state on Container
Apps) in the target's resource group.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			b, err := os.ReadFile(setupFile)
			if err != nil {
				return err
			}
			s, err := readBootstrapSetup(b)
			if err != nil {
				return err
			}
			if own := "v" + strings.TrimPrefix(version.Version, "v"); own != s.Release {
				return fmt.Errorf("this is Differently %s, and the setup names %s; the runner runs the release the setup names", own, s.Release)
			}
			t := s.File.Targets[0]
			switch {
			case s.Kind == runnerCluster && (job != "" || inJob):
				return fmt.Errorf("target %s gets a cluster, and its runner is the deployment script: it has no job", t.Name)
			case s.Kind == runnerContainerApps && (job == "") == !inJob:
				return fmt.Errorf("target %s runs its stacks on Container Apps: its runner runs this with --job JOB (the deployment script, which starts the job) or with --in-job (the job)", t.Name)
			}
			notes, err := checkRunnerRights(cmd.Context(), s)
			if err != nil {
				return err
			}
			for _, n := range notes {
				fmt.Fprintln(cmd.ErrOrStderr(), n)
			}
			switch {
			case job != "":
				return runnerStartJob(cmd, s, job)
			case inJob:
				return runnerInJob(cmd, s, filepath.Dir(setupFile))
			}
			file := filepath.Join(filepath.Dir(setupFile), "infrastructure.yaml")
			raw, err := json.Marshal(s.File)
			if err != nil {
				return err
			}
			if err := os.WriteFile(file, raw, 0o600); err != nil {
				return err
			}
			return bootstrapCloudApply(cmd, file, t.Name)
		},
	}
	cmd.Flags().StringVar(&setupFile, "setup", "", "the setup the approval carries, in a file")
	cmd.Flags().StringVar(&job, "job", "", "on Container Apps: start this job, the runner, and wait for it (its resource ID)")
	cmd.Flags().BoolVar(&inJob, "in-job", false, "on Container Apps: this is the runner's job; deploy the target and its stacks")
	_ = cmd.MarkFlagRequired("setup")
	return cmd
}

// rightsLines are a set's grants in words, for the person who approves.
func rightsLines(s rights.Set) []string {
	lines := make([]string, 0, len(s.Grants))
	for _, g := range s.Grants {
		lines = append(lines, g.Words())
	}
	return slices.Clip(lines)
}
