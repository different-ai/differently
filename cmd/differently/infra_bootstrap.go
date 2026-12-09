package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/tfrun"
	"github.com/different-ai/differently/internal/version"
)

// A bootstrap is what a person approves in their cloud's own console so a
// target gets its cluster with only a browser: the target's state bucket, a
// runner identity limited to the target, and a runner that acts as it. The
// runner downloads the Differently release the bootstrap names, refuses it
// unless its SHA-256 matches, and runs `differently cloud apply` for that one
// target inside the account, so the rendered Terraform, its guards and its
// state are cloud apply's own. Design: docs/architecture/install-from-a-browser.md.
//
// Azure is built: an ARM template, the same for every installation, read by
// Deploy to Azure from the release's tag. The portal fills in no parameters,
// so the template takes one value to paste, the setup.

const (
	// bootstrapRepository holds the releases the runner downloads and the
	// template the approval link opens.
	bootstrapRepository = "different-ai/differently"
	// bootstrapAzureFile is the template of a target with a cluster, at the
	// same path in every release; bootstrapAzureAppsFile is the template of
	// a target whose stacks run on Container Apps.
	bootstrapAzureFile     = "deploy/bootstrap/azure.json"
	bootstrapAzureAppsFile = "deploy/bootstrap/azure-container-apps.json"
	// bootstrapSetupVersion is the shape of the setup value.
	bootstrapSetupVersion = 2
	// bootstrapAzureCLI is the Azure CLI image the deployment script runs
	// in, and bootstrapAzureCLIImage the same release, by its digest, that
	// a Container Apps runner job runs in.
	bootstrapAzureCLI      = "2.92.0"
	bootstrapAzureCLIImage = "mcr.microsoft.com/azure-cli:" + bootstrapAzureCLI + "@sha256:a4e2660b4099b76f02001a9316a0eb0dc56e330b5f7d1d1312c932200645bf26"
)

// bootstrapAzureTemplateFile is a kind's template, as committed and as
// every release's tag holds it.
func bootstrapAzureTemplateFile(kind string) string {
	if kind == runnerContainerApps {
		return bootstrapAzureAppsFile
	}
	return bootstrapAzureFile
}

// bootstrapTool is a program the runner downloads and checks before
// running cloud apply.
type bootstrapTool struct {
	Name, Version, URL, SHA256 string
	// Member is the file inside a .tar.gz download; "" when the download
	// is the program itself.
	Member string
}

// bootstrapTools are pinned, each with the SHA-256 its publisher lists
// (checked on 2026-12-07): the OpenTofu that applies the rendered files, and
// the kubectl and Helm that install OpenSandbox. kubectl is one minor version
// from AKS's stable channel.
var bootstrapTools = []bootstrapTool{
	{Name: "tofu", Version: "1.13.11", Member: "tofu",
		URL:    "https://github.com/opentofu/opentofu/releases/download/v1.13.11/tofu_1.13.11_linux_amd64.tar.gz",
		SHA256: "a1a6709a90d0e83a8ad8108df9a1aeec7e9d33127670e5a4ccbe244125a79e44"},
	{Name: "kubectl", Version: "1.35.11",
		URL:    "https://dl.k8s.io/release/v1.35.11/bin/linux/amd64/kubectl",
		SHA256: "eeddea383a302f9a633a292af1d886054c7cf152fb407f827f12bfe286dc46d6"},
	{Name: "helm", Version: "4.3.3", Member: "linux-amd64/helm",
		URL:    "https://get.helm.sh/helm-v4.3.3-linux-amd64.tar.gz",
		SHA256: "6cdf79e68da335e67f615c89c9ff090ff4733dbfef5ee8fd5f93ffbdd7460656"},
}

var (
	bootstrapReleaseRE = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$`)
	bootstrapSHA256RE  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// bootstrapSetup is the value a bootstrap carries: the target as the setup
// file describes it, the release that runs and its SHA-256, and the state
// bucket cloud apply would use.
type bootstrapSetup struct {
	Version int    `json:"version"`
	Release string `json:"release"`
	// SHA256 is the release's differently_<release>_linux_amd64.tar.gz.
	SHA256 string `json:"sha256"`
	// StateAccount is the target's state bucket, named by tfrun.StateBucket:
	// on Azure a storage account, whose name the template cannot compute.
	StateAccount string `json:"stateAccount"`
	// File is the setup file with only this target, as the runner reads it.
	File infraFile `json:"file"`
	// Kind is what the runner deploys on the target: cluster, or
	// container-apps for a target with no cluster.
	Kind string `json:"kind"`
	// Stacks are the target's stacks, carried only for container-apps,
	// where the runner deploys them with differently apply.
	Stacks map[string]chart.Stack `json:"stacks,omitempty"`
}

// bootstrapPlan is a target's bootstrap: what the CLI prints and the
// wizard's step shows.
type bootstrapPlan struct {
	Target        string `json:"target"`
	Cloud         string `json:"cloud"`
	Account       string `json:"account"`
	Tenant        string `json:"tenant,omitempty"`
	ResourceGroup string `json:"resourceGroup,omitempty"`
	Location      string `json:"location"`
	Cluster       string `json:"cluster,omitempty"`
	Release       string `json:"release"`
	// Kind is what the runner deploys: cluster or container-apps.
	Kind     string `json:"kind"`
	Template string `json:"template"`
	Link     string `json:"link"`
	Setup    string `json:"setup"`
	// Rights are what the approval gives the runner's identity, as this
	// release declares them (deploy/bootstrap/rights.json).
	Rights []string `json:"rights"`
	Steps  []string `json:"steps"`
}

// makeBootstrapSetup takes target t out of f, with everything the runner
// needs to apply it, and checks that the runner can read it back.
func makeBootstrapSetup(f infraFile, t infraTarget, work bootstrapWork, release, sum string) (bootstrapSetup, error) {
	if !bootstrapReleaseRE.MatchString(release) {
		return bootstrapSetup{}, fmt.Errorf("%q is not a release such as v0.1.0-rc.7", release)
	}
	if !bootstrapSHA256RE.MatchString(sum) {
		return bootstrapSetup{}, fmt.Errorf("%q is not a SHA-256 in hexadecimal", sum)
	}
	one := f
	one.Version = infraFileVersion
	one.Targets = []infraTarget{t}
	// The runner reads it as cloud apply reads an infrastructure file, so
	// what cannot be read back never reaches a link.
	b, err := json.Marshal(one)
	if err != nil {
		return bootstrapSetup{}, err
	}
	var back infraFile
	if err := strictJSON(b, &back); err != nil {
		return bootstrapSetup{}, fmt.Errorf("target %s cannot be carried by a bootstrap: %w", t.Name, err)
	}
	if err := back.normalize(); err != nil {
		return bootstrapSetup{}, fmt.Errorf("target %s cannot be carried by a bootstrap: %w", t.Name, err)
	}
	s := bootstrapSetup{
		Version: bootstrapSetupVersion, Release: release, SHA256: sum,
		StateAccount: tfrun.StateBucket(infraTerraformConfig(one, t, ".")), File: one,
		Kind: work.Kind, Stacks: work.Stacks,
	}
	if err := s.checkWork(); err != nil {
		return bootstrapSetup{}, err
	}
	return s, nil
}

func strictJSON(b []byte, v any) error {
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.DisallowUnknownFields()
	return d.Decode(v)
}

// encode is the setup on one line, to paste.
func (s bootstrapSetup) encode() string {
	b, _ := json.Marshal(s)
	return string(b)
}

// bootstrapTemplateURL is a kind's template at the release's tag, which the
// portal reads from the browser.
func bootstrapTemplateURL(release, kind string) string {
	return "https://raw.githubusercontent.com/" + bootstrapRepository + "/" + release + "/" + bootstrapAzureTemplateFile(kind)
}

// azureBootstrapLink is the Deploy to Azure link. With the target's tenant,
// the portal opens in that Entra directory, which is how a person who signs
// in through Entra ID lands in the right one.
func azureBootstrapLink(tenant, release, kind string) string {
	at := ""
	if tenant != "" {
		at = "@" + tenant + "/"
	}
	return "https://portal.azure.com/#" + at + "create/Microsoft.Template/uri/" + url.QueryEscape(bootstrapTemplateURL(release, kind))
}

// makeBootstrapPlan is target t's bootstrap with the release that runs.
func makeBootstrapPlan(f infraFile, t infraTarget, work bootstrapWork, release, sum string) (bootstrapPlan, error) {
	if err := bootstrapBuilt(t); err != nil {
		return bootstrapPlan{}, err
	}
	setup, err := makeBootstrapSetup(f, t, work, release, sum)
	if err != nil {
		return bootstrapPlan{}, err
	}
	declared, err := runnerRightsFor(t, work.Kind)
	if err != nil {
		return bootstrapPlan{}, err
	}
	directory := "the Azure portal"
	if t.Tenant != "" {
		directory = "the Azure portal, in directory " + t.Tenant
	}
	plan := bootstrapPlan{
		Target: t.Name, Cloud: t.Cloud, Account: t.Account, Tenant: t.Tenant, ResourceGroup: t.ResourceGroup,
		Location: t.Location, Cluster: f.Cluster.Name, Release: release, Kind: work.Kind,
		Template: bootstrapTemplateURL(release, work.Kind), Link: azureBootstrapLink(t.Tenant, release, work.Kind), Setup: setup.encode(),
		Rights: rightsLines(declared),
		Steps: []string{
			"Sign in: open the link, which opens " + directory + ", as someone who may assign roles in subscription " + t.Account + ".",
			"Review: choose subscription " + t.Account + " and region " + t.Location + ", and paste the setup into Setup. " +
				"It creates resource group " + t.ResourceGroup + " with the state account " + setup.StateAccount + ", the identity " +
				azureRunnerIdentity(f.Cluster.Name) + " limited to that group, and a deployment script that runs Differently " + release + ".",
			"Approve: select Review + create, then Create. The deployment runs differently cloud apply for target " + t.Name +
				" (" + f.Cluster.Name + ", " + fmt.Sprint(f.Cluster.Nodes.Count) + " nodes) in 15–30 minutes and shows its log; deploying it again runs it again.",
		},
	}
	if work.Kind == runnerContainerApps {
		plan.Cluster = ""
		plan.Steps = []string{
			plan.Steps[0],
			"Review: choose subscription " + t.Account + " and region " + t.Location + ", and paste the setup into Setup. " +
				"It creates resource group " + t.ResourceGroup + " with the state account " + setup.StateAccount + ", the identity " +
				azureAppsRunnerIdentity(t.Name) + " limited to that group, which may assign only Key Vault Secrets User there, to service principals other than itself, and the Container Apps job that runs Differently " + release + ".",
			"Approve: select Review + create, then Create. The job runs differently cloud apply for target " + t.Name +
				"'s network and state, then differently apply for its stacks (" + strings.Join(slices.Sorted(maps.Keys(work.Stacks)), ", ") +
				"), and the deployment waits for it; deploying it again runs it again.",
		}
	}
	return plan, nil
}

// bootstrapBuilt says whether target t's cloud has a bootstrap yet.
func bootstrapBuilt(t infraTarget) error {
	if t.Cloud == "azure" {
		return nil
	}
	return fmt.Errorf("target %s is on %s: a bootstrap is built for Azure targets so far. differently cloud apply deploys it from a machine with the cloud CLI and OpenTofu or Terraform (docs/architecture/install-from-a-browser.md)", t.Name, infraKinds[t.Cloud].Kind)
}

// azureRunnerIdentity is the runner's user-assigned identity, beside the
// cluster's own (infraAKSIdentity).
func azureRunnerIdentity(cluster string) string { return cluster + "-runner" }

// bootstrapRelease is the release a bootstrap runs: the one named, or this
// CLI's own.
func bootstrapRelease(named string) (string, error) {
	release := named
	if release == "" {
		release = version.Version
	}
	if !strings.HasPrefix(release, "v") {
		release = "v" + release
	}
	if !bootstrapReleaseRE.MatchString(release) || strings.HasSuffix(release, "-dev") {
		if named == "" {
			return "", fmt.Errorf("this CLI is a development build (%s), and a bootstrap runs a published release: name one with --release, such as v0.1.0-rc.7", version.Version)
		}
		return "", fmt.Errorf("%q is not a release such as v0.1.0-rc.7", named)
	}
	return release, nil
}

// bootstrapChecksum returns the SHA-256 of the release's Linux archive from
// its checksums.txt. Tests replace it.
var bootstrapChecksum = func(ctx context.Context, release string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	address := "https://github.com/" + bootstrapRepository + "/releases/download/" + release + "/checksums.txt"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("could not read %s: %w", address, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("could not read %s: %s", address, res.Status)
	}
	return bootstrapArchiveSum(io.LimitReader(res.Body, 1<<20), release)
}

// bootstrapArchiveSum finds the Linux archive's line in a checksums.txt.
func bootstrapArchiveSum(r io.Reader, release string) (string, error) {
	name := "differently_" + release + "_linux_amd64.tar.gz"
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name && bootstrapSHA256RE.MatchString(fields[0]) {
			return fields[0], nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("the checksums of %s do not list %s", release, name)
}

// bootstrapTarget picks the target: the one named, or the only one.
func bootstrapTarget(f infraFile, name string) (infraTarget, error) {
	var names []string
	for _, t := range f.Targets {
		if t.Name == name {
			return t, nil
		}
		names = append(names, t.Name)
	}
	if name == "" && len(f.Targets) == 1 {
		return f.Targets[0], nil
	}
	if name == "" {
		return infraTarget{}, fmt.Errorf("name a target with --target: %s", strings.Join(names, ", "))
	}
	return infraTarget{}, fmt.Errorf("there is no target %s; the targets are %s", name, strings.Join(names, ", "))
}

func bootstrapCmd() *cobra.Command {
	var file, target, release, sum, dir, output string
	cmd := &cobra.Command{
		Use:   "bootstrap",
		Short: "Write a target's bootstrap and the link that installs it from the cloud's console",
		Long: `Writes a target's bootstrap, which is what a person approves in the cloud's
own console so the target gets its cluster with only a browser signed in.
It creates the target's state bucket, an identity limited to the target,
and a runner. The runner downloads the Differently release, checks it by
its SHA-256 and runs differently cloud apply for this target inside the
account. Nothing runs on this machine and nothing is created until someone
approves the link.

So far a bootstrap is built for Azure targets. The link opens Deploy to
Azure with the template at deploy/bootstrap/azure.json of the release, in
the target's Entra directory when it names a tenant. The portal fills in no
parameters, so paste the setup value this command prints into Setup. The
person who approves needs to assign roles in the subscription. The runner
gets Contributor on the target's resource group and nothing that could
widen it. The rights it gets are this release's declaration
(deploy/bootstrap/rights.json), which this command prints. A later release
that needs more stops before it changes anything and prints a new approval
link. The runner never widens its own rights.

A target that gets no cluster, whose stacks run on Container Apps, has its
own template (deploy/bootstrap/azure-container-apps.json). Its setup also
carries the target's stacks, and its runner is a Container Apps job. The
job runs differently cloud apply for the target's network and state, and
then differently apply for the stacks. Its identity may assign only Key
Vault Secrets User in the group, and only to service principals other than
itself.

The release is this CLI's own, or --release. Its SHA-256 comes from the
release's checksums.txt, or --sha256. The files go to the setup folder's
cache (bootstrap/<target>) unless --dir names a folder.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if output != "" && output != "json" {
				return errors.New("--output takes json")
			}
			if file == "" {
				file = infraDefaultSource()
			}
			f, _, err := loadInfra(file, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			t, err := bootstrapTarget(f, target)
			if err != nil {
				return err
			}
			if err := bootstrapBuilt(t); err != nil {
				return err
			}
			if release, err = bootstrapRelease(release); err != nil {
				return err
			}
			if sum == "" {
				if sum, err = bootstrapChecksum(cmd.Context(), release); err != nil {
					return fmt.Errorf("%w; give it with --sha256 (the line for differently_%s_linux_amd64.tar.gz in the release's checksums.txt)", err, release)
				}
			}
			work, err := bootstrapWorkFor(cmd.Context(), file, t)
			if err != nil {
				return err
			}
			plan, err := makeBootstrapPlan(f, t, work, release, sum)
			if err != nil {
				return err
			}
			if dir == "" {
				cache, err := infraRenderDir(file)
				if err != nil {
					return err
				}
				dir = filepath.Join(filepath.Dir(cache), "bootstrap")
			}
			dir = filepath.Join(dir, t.Name)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			template := filepath.Base(bootstrapAzureTemplateFile(work.Kind))
			if err := os.WriteFile(filepath.Join(dir, template), azureBootstrapTemplate(work.Kind), 0o644); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, "setup.json"), []byte(plan.Setup+"\n"), 0o644); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if output == "json" {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(plan)
			}
			fmt.Fprintf(out, "Wrote %s and setup.json.\n", filepath.Join(dir, template))
			if release != "v"+strings.TrimPrefix(version.Version, "v") {
				fmt.Fprintf(out, "The link opens the template of %s; the file written here is this CLI's (%s).\n", release, version.Version)
			}
			fmt.Fprintf(out, "\nApproval link (Deploy to Azure):\n  %s\n\nSetup, to paste into the portal:\n  %s\n\n", plan.Link, plan.Setup)
			fmt.Fprintf(out, "The runner's identity gets, and nothing more (%s):\n", bootstrapRightsFile)
			for _, line := range plan.Rights {
				fmt.Fprintf(out, "  - %s\n", line)
			}
			fmt.Fprintln(out)
			for i, step := range plan.Steps {
				fmt.Fprintf(out, "%d. %s\n", i+1, step)
			}
			return nil
		},
	}
	cmd.AddCommand(bootstrapRunCmd())
	cmd.Flags().StringVarP(&file, "file", "f", "", "differently.yaml version 2 (a file or a setup folder), or an older infrastructure.yaml (default: whichever is here)")
	cmd.Flags().StringVar(&target, "target", "", "the target (default: the only one)")
	cmd.Flags().StringVar(&release, "release", "", "the Differently release the runner downloads (default: this CLI's)")
	cmd.Flags().StringVar(&sum, "sha256", "", "the SHA-256 of the release's linux_amd64 archive (default: read from its checksums.txt)")
	cmd.Flags().StringVar(&dir, "dir", "", "write the template and setup here (default: the setup folder's cache)")
	cmd.Flags().StringVarP(&output, "output", "o", "", "json prints the link, setup and steps as JSON")
	return cmd
}
