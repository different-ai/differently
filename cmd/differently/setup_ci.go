package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"text/template"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	githubactions "github.com/different-ai/differently/deploy/github-actions"
	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/dnsrecord"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// differently setup ci github writes a GitHub Actions workflow that deploys
// stacks from the repository holding the setup file (docs/stacks/ci.md):
// differently diff on each pull request, posted as a comment, and
// differently apply on each merge. Each target gets its own jobs, signed in
// with GitHub's OIDC token as two identities on the target's cloud: one for
// diff, trusted by the repository's pull requests, and one for apply,
// trusted by its branch alone. The command prints that trust, or creates it
// with --create; it never grants the identities rights, which a person
// decides.

// ciWorkflowPath is where the workflow is written, from the repository's
// root.
const ciWorkflowPath = ".github/workflows/differently-stacks.yml"

// GitHub's OIDC issuer, and the audiences each cloud takes.
const (
	githubOIDCIssuer = "https://token.actions.githubusercontent.com"
	githubOIDCHost   = "token.actions.githubusercontent.com"
	awsOIDCAudience  = "sts.amazonaws.com"
	azureOIDCAudence = "api://AzureADTokenExchange"
	// gcpPool is the Workload Identity pool every repository's provider
	// is in, one per Google Cloud project.
	gcpPool = "differently-github"
)

// The versions the workflow installs: the same as this repository's own CI.
const (
	ciHelmVersion = "v3.19.0"
	ciTofuVersion = "1.13.11"
)

// githubSecretName is a name GitHub takes for a secret, and so for the
// env: reference a workflow fills from one.
var githubSecretName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,199}$`)

// ciIdentity is one of the two identities a target's jobs sign in as.
type ciIdentity struct {
	// Job is diff or apply.
	Job string
	// Subject is the sub claim of GitHub's token that the identity trusts:
	// the repository's pull requests, or its branch.
	Subject string
	// Name is the role, service account or managed identity.
	Name string
	// Credential is the name of an Azure federated credential.
	Credential string
}

// ciTarget is the jobs of one target.
type ciTarget struct {
	Target infraTarget
	Stacks []string
	// DiffEnv and ApplyEnv are the environment variables each job's
	// differently reads: the stacks' env: references, each filled from the
	// repository's secret of the same name. diff reads only what it needs
	// to compare (the registry sign-in, the needs' connections).
	DiffEnv, ApplyEnv []string
	Plan, Apply       ciIdentity
	// NoDiff is why the target has no diff job, "" when it has one: a
	// stack of the target may run on its cluster, where the rights Helm
	// needs read every Secret of the stacks' namespaces, and no identity a
	// pull request can sign in as may read a secret value.
	NoDiff string
	// DNS is each DNS entry that names one of the target's stacks: diffed
	// by its diff job, or left out.
	DNS []ciDNS
}

// ciDNS is a DNS entry of a stack the workflow deploys. The diff job runs
// cloud dns diff for it only when the diff identity reads its zone with
// the rights it already has; otherwise Out says why not and Needs what it
// would take.
type ciDNS struct {
	Entry, Stack string
	// Reads is what the diff identity reads the zone with, for an entry
	// it diffs.
	Reads string
	Out   string
	Needs string
}

// DiffedDNS are the entries the target's diff job diffs.
func (ct ciTarget) DiffedDNS() []string {
	var out []string
	for _, d := range ct.DNS {
		if d.Out == "" {
			out = append(out, d.Entry)
		}
	}
	return out
}

// ciDNSEntryName is a DNS entry's name the workflow can hold in a shell
// word and a YAML comment as it is.
var ciDNSEntryName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)

// ciDNSRead says whether target t's diff identity reads a DNS entry's zone
// with the rights setup ci github already tells a person to give it
// (ciRights), and why not. A provider read with a token is left out: the
// token would be a repository secret that any pull request can read, and
// Vercel's tokens can also write.
func ciDNSRead(m *manifest.Manifest, ct ciTarget, name string, s dnsrecord.Spec) ciDNS {
	t := ct.Target
	d := ciDNS{Entry: name, Stack: s.Stack}
	cloud := map[string]string{"route53": "aws", "google": "gcp", "azure": "azure"}[s.Provider]
	switch {
	case !ciDNSEntryName.MatchString(name):
		d.Out = "its name is not a plain word (letters, digits, '.', '_' and '-') that the workflow can hold as it is"
		d.Needs = "a name of that form"
	case ct.NoDiff != "":
		d.Out = fmt.Sprintf("target %s has no diff job", t.Name)
	case s.Provider == "cloudflare":
		d.Out = "Cloudflare is read with an API token, which the diff job would hold as a repository secret, and any pull request can read the job's secrets"
		d.Needs = fmt.Sprintf("a Cloudflare API token with Zone Read and DNS Read on zone %s alone, as a repository secret the diff job gets as CLOUDFLARE_API_TOKEN, accepting that any pull request can read the zone with it", s.Zone)
	case s.Provider == "vercel":
		d.Out = "Vercel is read with a token, and a Vercel token can also change the team's DNS; the diff job would hold it as a repository secret, which any pull request can read"
		d.Needs = "a Vercel token that can only read DNS records, which Vercel does not offer"
	case cloud != t.Cloud:
		d.Out = fmt.Sprintf("its zone is on %s, and the diff identity of target %s is on %s", dnsProviderTitle(s.Provider), t.Name, cloudTitle(t.Cloud))
		d.Needs = fmt.Sprintf("an identity on %s that the diff job also signs in as, with read access to the zone", cloudTitle(cloud))
	case s.Provider == "route53":
		have := ""
		if mt, ok := m.Targets[t.Name]; ok {
			have = mt.Profile
		}
		if s.Profile != have {
			d.Out = fmt.Sprintf("the entry signs in with %s and target %s with %s, so its hosted zone %s may be in another account than %s, and a role reads only its own account's hosted zones", profileWords(s.Profile), t.Name, profileWords(have), s.ZoneID, t.Account)
			d.Needs = fmt.Sprintf("the hosted zone in account %s, and the entry's profile the same as the target's; a zone in another account needs a role there with route53:GetHostedZone and route53:ListResourceRecordSets that the diff role may assume, which the workflow does not do", t.Account)
			break
		}
		d.Reads = fmt.Sprintf("ReadOnlyAccess, which reads hosted zone %s in account %s (route53:GetHostedZone, route53:ListResourceRecordSets)", s.ZoneID, t.Account)
	case s.Provider == "google":
		if s.Project != t.Account {
			d.Out = fmt.Sprintf("its managed zone %s is in project %s, and the diff identity of target %s reads project %s", s.ManagedZone, s.Project, t.Name, t.Account)
			d.Needs = fmt.Sprintf("roles/dns.reader on project %s for %s", s.Project, ct.Plan.Name+"@"+t.Account+".iam.gserviceaccount.com")
			break
		}
		d.Reads = fmt.Sprintf("roles/viewer on project %s, which reads managed zone %s (dns.managedZones.get, dns.resourceRecordSets.list)", t.Account, s.ManagedZone)
	case s.Provider == "azure":
		if !strings.EqualFold(s.Subscription, t.Account) || !strings.EqualFold(s.ResourceGroup, t.ResourceGroup) {
			d.Out = fmt.Sprintf("its zone is in resource group %s of subscription %s, and the diff identity of target %s reads resource group %s of subscription %s", s.ResourceGroup, s.Subscription, t.Name, t.ResourceGroup, t.Account)
			d.Needs = fmt.Sprintf("Reader on resource group %s of subscription %s for %s", s.ResourceGroup, s.Subscription, ct.Plan.Name)
			break
		}
		d.Reads = fmt.Sprintf("Reader on resource group %s, which reads the DNS zone %s in it", t.ResourceGroup, s.Zone)
	}
	return d
}

func profileWords(p string) string {
	if p == "" {
		return "the default AWS credentials"
	}
	return "AWS profile " + p
}

func dnsProviderTitle(p string) string {
	switch p {
	case "route53":
		return "Route 53"
	case "google":
		return "Cloud DNS"
	case "azure":
		return "Azure DNS"
	}
	return p
}

// identities are the target's identities: diff's, when it has a diff job,
// and apply's.
func (ct ciTarget) identities() []ciIdentity {
	if ct.NoDiff != "" {
		return []ciIdentity{ct.Apply}
	}
	return []ciIdentity{ct.Plan, ct.Apply}
}

// ciNoDiff is why a target's stacks get no diff job: one of them does not
// name a container service in runsOn, so it may run on the target's
// cluster (a target with a cluster keeps its stacks).
func ciNoDiff(m *manifest.Manifest, stacks []string) string {
	for _, n := range stacks {
		s := m.Stacks[n]
		switch {
		case s.RunsOn == platform.Cluster:
			return fmt.Sprintf("stack %s runs on the target's cluster (runsOn: cluster)", n)
		case !onContainerService(s.RunsOn):
			return fmt.Sprintf("stack %s names no container service in runsOn, so it may run on the target's cluster", n)
		}
	}
	return ""
}

// ciSetup is the workflow and the trust it needs.
type ciSetup struct {
	Repository string
	Branch     string
	// File is the setup file, from the repository's root.
	File string
	// Version and SHA256 are the Differently release the workflow runs.
	Version, SHA256 string
	Targets         []ciTarget
}

// repoKey names a repository in the cloud: short, stable and the same in
// every cloud, so its identities are found again.
func repoKey(repo string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(repo)))
	return hex.EncodeToString(sum[:4])
}

func ciIdentities(cloud, repo, branch string) (plan, apply ciIdentity) {
	key := repoKey(repo)
	plan = ciIdentity{Job: "diff", Subject: "repo:" + repo + ":pull_request", Credential: "github-pull-requests"}
	apply = ciIdentity{Job: "apply", Subject: "repo:" + repo + ":ref:refs/heads/" + branch, Credential: "github-" + strings.NewReplacer("/", "-", ".", "-", "_", "-").Replace(branch)}
	switch cloud {
	case "gcp":
		// A service account's ID is 6 to 30 characters.
		plan.Name, apply.Name = "dfy-ci-"+key+"-diff", "dfy-ci-"+key+"-apply"
	default:
		plan.Name, apply.Name = "differently-ci-"+key+"-diff", "differently-ci-"+key+"-apply"
	}
	if len(apply.Credential) > 120 {
		apply.Credential = apply.Credential[:120]
	}
	return plan, apply
}

// envVar is a target's repository variable, such as
// DIFFERENTLY_PROD_GCP_PROVIDER.
func envVar(target, what string) string {
	return "DIFFERENTLY_" + strings.ToUpper(strings.ReplaceAll(target, "-", "_")) + "_" + what
}

// stackRefs are a stack's credential references: those diff reads, and the
// rest, which only apply reads.
func stackRefs(s chart.Stack) (diff, apply map[string]string) {
	diff, apply = map[string]string{}, map[string]string{}
	if r := s.Registry; r != nil {
		diff["registry.username"], diff["registry.password"] = r.Username, r.Password
	}
	for _, name := range sortedKeysOf(s.Needs) {
		n := s.Needs[name]
		diff["needs."+name+".existing"] = n.Existing
		if n.Bucket != nil {
			diff["needs."+name+".existing.accessKey"], diff["needs."+name+".existing.secretKey"] = n.Bucket.AccessKey, n.Bucket.SecretKey
		}
		if n.Cloudflare != nil {
			diff["needs."+name+".cloudflare.token"] = n.Cloudflare.Token
		}
		if n.Vercel != nil {
			diff["needs."+name+".vercel.token"] = n.Vercel.Token
		}
	}
	for k, v := range s.Secrets {
		apply["secrets."+k] = v
	}
	for k, v := range diff {
		if v == "" {
			delete(diff, k)
		}
	}
	return diff, apply
}

// ciEnv is the environment variables a stack's references name, for each
// job. A reference that is not env:NAME, or names a variable GitHub cannot
// hold as a secret, is refused: in CI a value comes from the repository's
// secrets, never from a file in it.
func ciEnv(name string, s chart.Stack) (diff, apply []string, err error) {
	d, a := stackRefs(s)
	var bad []string
	check := func(field, ref string) string {
		env, ok := strings.CutPrefix(ref, "env:")
		switch {
		case !ok:
			bad = append(bad, fmt.Sprintf("stack/%s %s: %s is not env:NAME; in CI a credential comes from the repository's secrets, never from a file or the server's stored secrets", name, field, refKind(ref)))
		case !githubSecretName.MatchString(env) || strings.HasPrefix(strings.ToUpper(env), "GITHUB_"):
			bad = append(bad, fmt.Sprintf("stack/%s %s: env:%s names no variable a GitHub secret can fill (letters, digits and underscores, not starting with GITHUB_)", name, field, env))
		default:
			return env
		}
		return ""
	}
	for _, field := range sortedKeysOf(d) {
		if env := check(field, d[field]); env != "" {
			diff = append(diff, env)
			apply = append(apply, env)
		}
	}
	for _, field := range sortedKeysOf(a) {
		if env := check(field, a[field]); env != "" {
			apply = append(apply, env)
		}
	}
	if len(bad) > 0 {
		return nil, nil, errors.New(strings.Join(bad, "\n"))
	}
	return diff, apply, nil
}

// refKind says what a reference is without its value.
func refKind(ref string) string {
	switch {
	case strings.HasPrefix(ref, "file:"):
		return "a file: reference"
	case strings.HasPrefix(ref, "secret:"):
		return "a secret: reference"
	}
	return "not a credential reference"
}

func sortedUnique(in []string) []string {
	out := slices.Clone(in)
	sort.Strings(out)
	return slices.Compact(out)
}

// ciChoice is which stacks the workflow deploys: those named; else those
// whose ci already names the repository; else every stack in the file.
func ciChoice(m *manifest.Manifest, names []string, repo string) ([]string, error) {
	if len(names) > 0 {
		for _, n := range names {
			if _, ok := m.Stacks[n]; !ok {
				return nil, fmt.Errorf("--stack %s: the setup file has no such stack (it has %s)", n, strings.Join(manifest.Names(m.Stacks), ", "))
			}
		}
		// The workflow keeps deploying the stacks it already did.
		for _, n := range manifest.Names(m.Stacks) {
			if c := m.Stacks[n].CI; c != nil && strings.EqualFold(c.GitHub, repo) {
				names = append(names, n)
			}
		}
		return sortedUnique(names), nil
	}
	for _, n := range manifest.Names(m.Stacks) {
		if c := m.Stacks[n].CI; c != nil && strings.EqualFold(c.GitHub, repo) {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		names = manifest.Names(m.Stacks)
	}
	if len(names) == 0 {
		return nil, errors.New("the setup file has no stacks to deploy")
	}
	return names, nil
}

// ciRefusals is why a stack cannot be set up for CI from repo: the updater
// keeps it (unless move takes it from the updater), or another repository
// deploys it.
func ciRefusals(m *manifest.Manifest, names []string, repo string, move bool) error {
	var lines []string
	for _, n := range names {
		s := m.Stacks[n]
		if c := s.CI; c != nil && !strings.EqualFold(c.GitHub, repo) {
			lines = append(lines, fmt.Sprintf("stack %s is deployed from GitHub Actions in %s (its ci): remove that first, or set it up from that repository", n, c.GitHub))
		}
		if s.Updates != nil && s.Updates.Auto && !move {
			// The updater is the updater wherever it runs: a CronJob beside
			// the stack, or differently update --due on a schedule of the
			// person's own, a scheduled GitHub workflow included.
			runner, after := "the updater in its cluster", "the workflow's first apply removes the updater from the cluster"
			if s.Updates.RunnerOf() == chart.RunnerExternal {
				runner = "the updater (differently update --due, run on a schedule of yours: updates.runner: external)"
				after = "differently update --due leaves a stack without it alone, so the job that runs it stops moving this stack once it reads the file; remove that job if no other stack needs it"
			}
			lines = append(lines, fmt.Sprintf("stack %s is kept up to date by %s (updates.auto), and a stack is deployed by CI or by the updater, not both. To move it to CI, run this again with --move: it takes updates.auto out of the setup file, and %s", n, runner, after))
		}
	}
	if len(lines) > 0 {
		return errors.New(strings.Join(lines, "\n"))
	}
	return nil
}

// markForCI writes each stack's ci into the setup file, and with move
// takes updates.auto out, one entry at a time and in place, so comments
// and everything else stay as written.
func markForCI(file string, names []string, repo, branch string, move bool) ([]string, error) {
	root := manifest.RootFile(file)
	var changed []string
	for _, n := range names {
		var did []string
		change := func(entry *yaml.Node) error {
			want := map[string]any{"github": repo}
			if branch != chart.DefaultCIBranch {
				want["branch"] = branch
			}
			var have chart.StackCI
			if c := yamlChild(entry, "ci"); c != nil {
				_ = c.Decode(&have)
			}
			if have.GitHub != repo || have.BranchOf() != branch {
				if err := yamlSet(entry, []string{"ci"}, want); err != nil {
					return err
				}
				did = append(did, "ci")
			}
			if move {
				if auto := yamlChild(yamlChild(entry, "updates"), "auto"); auto != nil {
					yamlDelete(entry, []string{"updates", "auto"})
					did = append(did, "updates.auto removed")
				}
			}
			return nil
		}
		// The entry's own file, which editConsoleStack names by digest.
		holder := root
		if d, err := readStackDoc(root); err != nil {
			return changed, err
		} else if yamlChild(yamlChild(d.top(), "stacks"), n) == nil {
			holder = stackFilePath(root, n)
		}
		raw, err := os.ReadFile(holder)
		if err != nil {
			return changed, err
		}
		if _, err := editConsoleStack(root, n, fileDigest(raw), func(entry *yaml.Node) error {
			if err := change(entry); err != nil {
				return err
			}
			if len(did) == 0 {
				return errNothingToMark
			}
			return nil
		}); err != nil {
			if errors.Is(err, errNothingToMark) {
				continue
			}
			return changed, err
		}
		changed = append(changed, fmt.Sprintf("stack %s: %s", n, strings.Join(did, ", ")))
	}
	return changed, nil
}

var errNothingToMark = errors.New("nothing to change")

// githubRepositoryOf reads owner/name from a git remote's address.
func githubRepositoryOf(remote string) (string, error) {
	r := strings.TrimSpace(remote)
	for _, prefix := range []string{"https://github.com/", "http://github.com/", "ssh://git@github.com/", "git@github.com:"} {
		if rest, ok := strings.CutPrefix(r, prefix); ok {
			rest = strings.TrimSuffix(strings.TrimSuffix(rest, "/"), ".git")
			if manifest.GitHubRepository.MatchString(rest) {
				return rest, nil
			}
		}
	}
	return "", fmt.Errorf("the git remote %q is not a GitHub repository; give it with --repository owner/name", r)
}

func setupCICmd() *cobra.Command {
	cmd := &cobra.Command{Use: "ci", Short: "Deploy stacks from a repository's CI"}
	cmd.AddCommand(setupCIGitHubCmd())
	return cmd
}

func setupCIGitHubCmd() *cobra.Command {
	var file, repo, branch, dir, release, sum string
	var stacks []string
	var create, move bool
	cmd := &cobra.Command{
		Use:   "github",
		Short: "Write a GitHub Actions workflow that deploys stacks from this repository, and the cloud trust it signs in with",
		Long: `Writes .github/workflows/differently-stacks.yml into the repository that
holds the setup file, and the kit it uses beside it (deploy/github-actions).
On a pull request the workflow runs differently diff for the stacks and
posts it as a comment. On a merge to the branch it runs differently apply.
A change that needs downtime is applied only when a person runs the
workflow with "accept downtime" ticked (apply --accept-downtime).

Each target's jobs sign in with GitHub's OIDC token, so no cloud key is
stored. diff signs in as an identity that trusts the repository's pull
requests, and apply as one that trusts only the branch. The command prints
that trust for each target's cloud: an AWS IAM role, a Google service
account through Workload Identity Federation, or an Azure managed
identity's federated credential. Each names the repository and branch,
never a wildcard. With --create it creates them with the cloud's CLI as you
are signed in. It grants them no rights. It prints what to grant.

A stack's credential references must be env:NAME. The workflow fills each
from the repository's secret of the same name, never from a file.

Each stack gets ci in the setup file, which differently diff then shows. A
stack is deployed by CI or by the updater, not both. One with updates.auto
is refused unless --move takes it out.

The workflow runs this CLI's release, or the one --release names. It is
checked by its SHA-256 from the release's checksums.txt, or by --sha256.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			out := cmd.OutOrStdout()
			file, err := setupFilePath(cmd, "file")
			if err != nil {
				return err
			}
			if !manifest.IsManifest(file) {
				return fmt.Errorf("%s is not differently.yaml version %d, which holds stacks", file, manifest.Version)
			}
			root := manifest.RootFile(file)
			if dir == "" {
				top, err := toolRun(ctx, "git", "-C", filepath.Dir(root), "rev-parse", "--show-toplevel")
				if err != nil {
					return fmt.Errorf("the setup file is not in a git repository (%v); give the repository's folder with --dir", firstLine(err.Error()))
				}
				dir = strings.TrimSpace(top)
			}
			if repo == "" {
				remote, err := toolRun(ctx, "git", "-C", dir, "remote", "get-url", "origin")
				if err != nil {
					return fmt.Errorf("could not read the git remote origin (%v); give the repository with --repository owner/name", firstLine(err.Error()))
				}
				if repo, err = githubRepositoryOf(remote); err != nil {
					return err
				}
			}
			if !manifest.GitHubRepository.MatchString(repo) {
				return fmt.Errorf("--repository: owner/name, such as acme/infra, not %q", repo)
			}
			rel, err := relativeTo(dir, root)
			if err != nil || !filepath.IsLocal(rel) {
				return fmt.Errorf("the setup file %s is not inside the repository %s", root, dir)
			}
			m, err := manifest.Load(file)
			if err != nil {
				return err
			}
			names, err := ciChoice(m, stacks, repo)
			if err != nil {
				return err
			}
			if !cmd.Flags().Changed("branch") {
				branch = ""
				for _, n := range names {
					if c := m.Stacks[n].CI; c != nil && strings.EqualFold(c.GitHub, repo) {
						branch = c.BranchOf()
					}
				}
				if branch == "" {
					branch = chart.DefaultCIBranch
				}
			}
			if p := manifest.CIBranchProblem(branch); p != "" {
				return errors.New("--branch: " + p)
			}
			if err := ciRefusals(m, names, repo, move); err != nil {
				return err
			}
			if release, err = bootstrapRelease(release); err != nil {
				return err
			}
			if sum == "" {
				if sum, err = bootstrapChecksum(ctx, release); err != nil {
					return fmt.Errorf("%w; give it with --sha256 (the line for differently_%s_linux_amd64.tar.gz in the release's checksums.txt)", err, release)
				}
			}
			if !bootstrapSHA256RE.MatchString(sum) {
				return fmt.Errorf("--sha256: 64 lowercase hex digits, not %q", sum)
			}
			setup, err := planCI(m, names, repo, branch, filepath.ToSlash(rel), strings.TrimPrefix(release, "v"), sum)
			if err != nil {
				return err
			}
			// Every check passed: write the setup file's ci, then the files.
			changed, err := markForCI(file, names, repo, branch, move)
			if err != nil {
				return err
			}
			if _, err := manifest.Load(file); err != nil {
				return fmt.Errorf("the setup file does not load after its ci was written: %w", err)
			}
			for _, line := range changed {
				fmt.Fprintf(out, "%s: %s\n", rel, line)
			}
			workflow, err := ciWorkflow(setup)
			if err != nil {
				return err
			}
			for _, f := range []struct {
				path string
				data []byte
				mode os.FileMode
			}{
				{ciWorkflowPath, workflow, 0o644},
				{githubactions.SignInPath, githubactions.SignIn, 0o644},
				{githubactions.FetchReleasePath, githubactions.FetchRelease, 0o755},
			} {
				said, err := writeKitFile(filepath.Join(dir, filepath.FromSlash(f.path)), f.data, f.mode)
				if err != nil {
					return err
				}
				fmt.Fprintf(out, "%s %s\n", said, f.path)
			}
			fmt.Fprintln(out)
			for _, t := range setup.Targets {
				commands := ciTrustCommands(setup, t)
				if create {
					if err := createCITrust(cmd, setup, t); err != nil {
						return err
					}
				} else {
					fmt.Fprintf(out, "Trust for target %s on %s, to run as yourself (or run this again with --create):\n\n", t.Target.Name, cloudTitle(t.Target.Cloud))
					for _, c := range commands {
						fmt.Fprintln(out, shellLine(c))
					}
					fmt.Fprintln(out)
				}
				printCIFollowUps(out, setup, t)
			}
			fmt.Fprintf(out, "Commit %s, %s and the kit, open a pull request, and its diff is posted on it.\n", rel, ciWorkflowPath)
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", defaultApplyFile, "the setup file (default: the installation's differently.yaml)")
	cmd.Flags().StringArrayVar(&stacks, "stack", nil, "a stack to deploy (repeat for more; default: those whose ci names the repository, else every stack)")
	cmd.Flags().StringVar(&repo, "repository", "", "the GitHub repository as owner/name (default: the git remote origin)")
	cmd.Flags().StringVar(&branch, "branch", chart.DefaultCIBranch, "the branch whose merges are applied")
	cmd.Flags().StringVar(&dir, "dir", "", "the repository's folder (default: the git repository holding the setup file)")
	cmd.Flags().BoolVar(&create, "create", false, "create the trust on each target's cloud with its CLI, as you are signed in, instead of printing it")
	cmd.Flags().BoolVar(&move, "move", false, "take a stack the updater keeps (updates.auto) from the updater, to CI")
	cmd.Flags().StringVar(&release, "release", "", "the Differently release the workflow runs (default: this CLI's)")
	cmd.Flags().StringVar(&sum, "sha256", "", "the SHA-256 of the release's linux_amd64 archive (default: read from its checksums.txt)")
	return cmd
}

// planCI is the workflow's targets and identities.
func planCI(m *manifest.Manifest, names []string, repo, branch, file, version, sum string) (ciSetup, error) {
	setup := ciSetup{Repository: repo, Branch: branch, File: file, Version: version, SHA256: sum}
	// The trust is set up from this machine: the targets as the person's
	// own sign-ins read them.
	f, err := infraFromManifest(m)
	if err != nil {
		return setup, err
	}
	byTarget := map[string]*ciTarget{}
	var problems []string
	for _, n := range names {
		s := m.Stacks[n]
		if s.Target == "" {
			problems = append(problems, fmt.Sprintf("stack %s names only a kubectl context (%s), which a workflow cannot reach; give it a target", n, s.Context))
			continue
		}
		if s.Context != "" {
			problems = append(problems, fmt.Sprintf("stack %s deploys to the kubectl context %s, which a workflow cannot reach; leave context out, so its target's cluster is used", n, s.Context))
			continue
		}
		diff, apply, err := ciEnv(n, s)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		ct := byTarget[s.Target]
		if ct == nil {
			i := slices.IndexFunc(f.Targets, func(t infraTarget) bool { return t.Name == s.Target })
			if i < 0 {
				problems = append(problems, fmt.Sprintf("stack %s: target %s is not one of the file's targets", n, s.Target))
				continue
			}
			ct = &ciTarget{Target: f.Targets[i]}
			ct.Plan, ct.Apply = ciIdentities(ct.Target.Cloud, repo, branch)
			byTarget[s.Target] = ct
		}
		ct.Stacks = append(ct.Stacks, n)
		ct.DiffEnv = append(ct.DiffEnv, diff...)
		ct.ApplyEnv = append(ct.ApplyEnv, apply...)
	}
	if len(problems) > 0 {
		return setup, errors.New(strings.Join(problems, "\n"))
	}
	for _, name := range sortedKeysOf(byTarget) {
		ct := byTarget[name]
		sort.Strings(ct.Stacks)
		ct.NoDiff = ciNoDiff(m, ct.Stacks)
		for _, entry := range manifest.Names(m.DNS) {
			if d := m.DNS[entry]; d.Stack != "" && slices.Contains(ct.Stacks, d.Stack) {
				ct.DNS = append(ct.DNS, ciDNSRead(m, *ct, entry, d))
			}
		}
		ct.DiffEnv, ct.ApplyEnv = sortedUnique(ct.DiffEnv), sortedUnique(ct.ApplyEnv)
		if ct.Target.Cloud == "gcp" {
			// google.subject holds at most 127 bytes.
			if len(ct.Apply.Subject) > 127 {
				return setup, fmt.Errorf("on Google Cloud the trusted subject %q is longer than 127 bytes; use a shorter branch name", ct.Apply.Subject)
			}
		}
		setup.Targets = append(setup.Targets, *ct)
	}
	return setup, nil
}

// relativeTo is path from dir, both with their links resolved, as git
// names a repository's folder.
func relativeTo(dir, path string) (string, error) {
	real := func(p string) (string, error) {
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", err
		}
		if r, err := filepath.EvalSymlinks(abs); err == nil {
			return r, nil
		}
		return abs, nil
	}
	d, err := real(dir)
	if err != nil {
		return "", err
	}
	p, err := real(path)
	if err != nil {
		return "", err
	}
	return filepath.Rel(d, p)
}

// writeKitFile writes one file of the workflow, saying whether it was
// written, changed or already the same.
func writeKitFile(path string, data []byte, mode os.FileMode) (string, error) {
	said := "Wrote"
	if have, err := os.ReadFile(path); err == nil {
		if bytes.Equal(have, data) {
			return "Unchanged", nil
		}
		said = "Updated"
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		return "", err
	}
	return said, os.Chmod(path, mode)
}

// ciWorkflowText is the workflow, filled in per target. Everything in it is
// known from the setup file and the release; what only the cloud knows (a
// Google project's number, an Azure identity's client ID) is a repository
// variable the command prints.
const ciWorkflowText = `# Deploys the stacks of {{.File}} from this repository. Written by
# differently setup ci github ({{.Version}}); run it again to change this file.
# How it works: docs/stacks/ci.md.
#
# - A pull request into {{.Branch}}: differently diff, posted on it as a comment.
# - A merge into {{.Branch}}: differently apply.
# - A change that needs downtime is not applied on a merge: diff says why,
#   and a person runs this workflow on {{.Branch}} from the Actions tab with
#   "accept downtime" ticked.
#
# Each target's jobs sign in with GitHub's OIDC token: diff as an identity
# that trusts this repository's pull requests, apply as one that trusts only
# {{.Branch}}. No cloud key is stored. The diff identity may read no secret
# value and write nothing: diff plans with --no-state-lock, so a diff taken
# while an apply runs can be stale. A target's profile or identity in the
# setup file is a person's own sign-in and means nothing here, so the CLI
# leaves it out (DIFFERENTLY_CLOUD_SIGN_IN); the account, project or
# subscription still decides where anything runs.
#
# Credentials come from this repository's secrets, each named as the setup
# file's env: reference names it; nothing secret is in this file or the
# setup file.
name: Deploy stacks

on:
  pull_request:
    branches: [{{.Branch}}]
  push:
    branches: [{{.Branch}}]
  workflow_dispatch:
    inputs:
      accept_downtime:
        description: Apply changes that need downtime (diff says which, and why)
        type: boolean
        default: false

permissions:
  contents: read

env:
  CLI_VERSION: {{.Version}}
  CLI_SHA: {{.SHA256}}
  SETUP_FILE: {{.File}}
  DIFFERENTLY_CLOUD_SIGN_IN: environment

defaults:
  run:
    shell: bash

jobs:
{{- range $t := .Targets}}
{{- if $t.NoDiff}}
  # Target {{$t.Target.Name}} has no diff job: {{$t.NoDiff}}. On a cluster,
  # the rights Helm needs read every Secret of the stacks' namespaces, and no
  # identity a pull request can sign in as may read a secret value.
{{- else}}
  diff-{{$t.Target.Name}}:
    name: diff (target {{$t.Target.Name}})
    # A pull request from a fork gets no OIDC token, and is not diffed.
    if: github.event_name == 'pull_request' && github.event.pull_request.head.repo.full_name == github.repository
    runs-on: ubuntu-latest
    timeout-minutes: 30
    concurrency:
      group: differently-diff-{{$t.Target.Name}}-${{"{{"}} github.event.pull_request.number {{"}}"}}
      cancel-in-progress: true
    permissions:
      contents: read
      id-token: write
      pull-requests: write
    steps:
{{- template "prepare" $t}}
{{- template "signin" (identity $t $t.Plan)}}
      - name: differently diff
        id: diff
{{- template "env" $t.DiffEnv}}
        run: |
          set +e
          "$RUNNER_TEMP/differently" diff -f "$SETUP_FILE"{{range $t.Stacks}} --stack {{.}}{{end}} --no-state-lock > "$RUNNER_TEMP/diff.txt" 2>&1
          code=$?
          set -e
          cat "$RUNNER_TEMP/diff.txt"
          echo "code=$code" >> "$GITHUB_OUTPUT"
{{- if $t.DiffedDNS}}
      # The DNS entries of the target's stacks whose zone the diff identity
      # reads with its own rights. A record that differs is reported, never
      # written: cloud dns apply is a person's, with the review value.
      - name: differently cloud dns diff
        run: |
          : > "$RUNNER_TEMP/dns.txt"
          entries=({{range $i, $e := $t.DiffedDNS}}{{if $i}} {{end}}{{$e}}{{end}})
          for entry in "${entries[@]}"; do
            {
              echo "dns entry $entry:"
              if "$RUNNER_TEMP/differently" cloud dns diff "$entry" -f "$SETUP_FILE"; then
                :
              else
                echo "not read (exit $?): the stack's diff above does not depend on it"
              fi
              echo
            } >> "$RUNNER_TEMP/dns.txt" 2>&1
          done
          cat "$RUNNER_TEMP/dns.txt"
{{- end}}
{{- range $t.DNS}}{{if .Out}}
      # DNS entry {{.Entry}} is not diffed here: {{.Out}}.
{{- end}}{{end}}
      - name: Post the diff on the pull request
        env:
          GH_TOKEN: ${{"{{"}} github.token {{"}}"}}
          PR: ${{"{{"}} github.event.pull_request.number {{"}}"}}
          CODE: ${{"{{"}} steps.diff.outputs.code {{"}}"}}
        run: |
          marker='<!-- differently diff: target {{$t.Target.Name}} -->'
          body="$RUNNER_TEMP/comment.md"
          {
            echo "$marker"
            echo "### differently diff: target \` + "`" + `{{$t.Target.Name}}\` + "`" + `"
            echo
            if [[ "$CODE" == 0 ]]; then
              echo "What a merge into \` + "`" + `{{$.Branch}}\` + "`" + ` applies:"
            else
              echo "diff failed (exit $CODE):"
            fi
            echo
            echo '` + "````" + `text'
            # A comment holds 65536 characters. A longer diff keeps its start
            # and its end, where diff sums up and names what it did not
            # compare; only whole lines are kept.
            if (( $(wc -c < "$RUNNER_TEMP/diff.txt") <= 60000 )); then
              cat "$RUNNER_TEMP/diff.txt"
            else
              head -c 48000 "$RUNNER_TEMP/diff.txt" | sed '$d'
              echo "[... the middle is cut to fit a comment; the whole diff is in this job's log ...]"
              tail -c 8000 "$RUNNER_TEMP/diff.txt" | sed '1d'
            fi
            echo
            echo '` + "````" + `'
{{- if $t.DiffedDNS}}
            if [[ -s "$RUNNER_TEMP/dns.txt" ]]; then
              echo
              echo "DNS entries, as \` + "`" + `differently cloud dns diff\` + "`" + ` reads them now. A merge writes no record: a person runs \` + "`" + `cloud dns apply\` + "`" + ` with the review value."
              echo
              echo '` + "````" + `text'
              if (( $(wc -c < "$RUNNER_TEMP/dns.txt") <= 4000 )); then
                cat "$RUNNER_TEMP/dns.txt"
              else
                head -c 4000 "$RUNNER_TEMP/dns.txt" | sed '$d'
                echo "[... cut to fit a comment; the whole read is in this job's log ...]"
              fi
              echo '` + "````" + `'
            fi
{{- end}}
          } > "$body"
          id=$(gh api "repos/$GITHUB_REPOSITORY/issues/$PR/comments" --paginate \
            --jq ".[] | select(.user.login == \"github-actions[bot]\" and (.body | startswith(\"$marker\"))) | .id" | tail -n 1)
          if [[ -n "$id" ]]; then
            gh api --method PATCH "repos/$GITHUB_REPOSITORY/issues/comments/$id" -F "body=@$body" > /dev/null
          else
            gh pr comment "$PR" --repo "$GITHUB_REPOSITORY" --body-file "$body"
          fi
          exit "$CODE"
{{- end}}

  apply-{{$t.Target.Name}}:
    name: apply (target {{$t.Target.Name}})
    if: github.ref == 'refs/heads/{{$.Branch}}' && (github.event_name == 'push' || github.event_name == 'workflow_dispatch')
    runs-on: ubuntu-latest
    timeout-minutes: 90
    concurrency:
      group: differently-apply-{{$t.Target.Name}}
      cancel-in-progress: false
    permissions:
      contents: read
      id-token: write
    steps:
{{- template "prepare" $t}}
{{- template "signin" (identity $t $t.Apply)}}
{{- template "connect" $t}}
      - name: differently apply
{{- template "env" (accept $t.ApplyEnv)}}
        run: |
          flags=()
          if [[ "$ACCEPT_DOWNTIME" == true ]]; then flags+=(--accept-downtime); fi
          "$RUNNER_TEMP/differently" apply -f "$SETUP_FILE"{{range $t.Stacks}} --stack {{.}}{{end}} "${flags[@]}" | tee -a "$GITHUB_STEP_SUMMARY"
{{end}}`

const ciWorkflowParts = `
{{- define "prepare"}}
      - uses: actions/checkout@v7
        with:
          persist-credentials: false
      - uses: azure/setup-helm@v5
        with:
          version: ` + ciHelmVersion + `
      - uses: opentofu/setup-opentofu@v2
        with:
          tofu_version: ` + ciTofuVersion + `
          tofu_wrapper: false
      - name: Fetch the Differently CLI, checked by its SHA-256
        run: bash deploy/github-actions/fetch-release.sh cli
{{- end}}

{{- define "signin"}}
      - name: Sign in to {{cloudTitle .T.Target.Cloud}} as {{.I.Name}}, with GitHub's OIDC token
        uses: ./deploy/github-actions/sign-in
        with:
          cloud: {{.T.Target.Cloud}}
{{- if eq .T.Target.Cloud "aws"}}
          aws-role: arn:aws:iam::{{.T.Target.Account}}:role/{{.I.Name}}
          aws-region: {{.T.Target.Location}}
{{- else if eq .T.Target.Cloud "gcp"}}
          gcp-identity-provider: ${{"{{"}} vars.{{envVar .T.Target.Name "GCP_PROVIDER"}} {{"}}"}}
          gcp-service-account: {{.I.Name}}@{{.T.Target.Account}}.iam.gserviceaccount.com
          setup-gcloud: gke-gcloud-auth-plugin
{{- else if eq .T.Target.Cloud "azure"}}
          azure-client-id: ${{"{{"}} vars.{{envVar .T.Target.Name (printf "AZURE_%s_CLIENT_ID" (upper .I.Job))}} {{"}}"}}
          azure-tenant-id: {{if .T.Target.Tenant}}{{.T.Target.Tenant}}{{else}}${{"{{"}} vars.{{envVar .T.Target.Name "AZURE_TENANT_ID"}} {{"}}"}}{{end}}
          azure-subscription-id: {{.T.Target.Account}}
{{- end}}
{{- end}}

{{- define "connect"}}
      - name: Connect kubectl, when target {{.Target.Name}} has a cluster
        run: '"$RUNNER_TEMP/differently" cloud connect -f "$SETUP_FILE" --target {{.Target.Name}}'
{{- end}}

{{- define "env"}}
{{- if .}}
        env:
{{- range .}}
{{- if eq . "ACCEPT_DOWNTIME"}}
          ACCEPT_DOWNTIME: ${{"{{"}} github.event_name == 'workflow_dispatch' && inputs.accept_downtime {{"}}"}}
{{- else}}
          {{.}}: ${{"{{"}} secrets.{{.}} {{"}}"}}
{{- end}}
{{- end}}
{{- end}}
{{- end}}
`

func ciWorkflow(s ciSetup) ([]byte, error) {
	type withIdentity struct {
		T ciTarget
		I ciIdentity
	}
	funcs := template.FuncMap{
		"identity":   func(t ciTarget, i ciIdentity) withIdentity { return withIdentity{t, i} },
		"envVar":     envVar,
		"upper":      strings.ToUpper,
		"cloudTitle": cloudTitle,
		// ACCEPT_DOWNTIME first: the job's own input, then the secrets.
		"accept": func(env []string) []string { return append([]string{"ACCEPT_DOWNTIME"}, env...) },
	}
	tpl, err := template.New("workflow").Funcs(funcs).Parse(ciWorkflowText + ciWorkflowParts)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := tpl.Execute(&b, s); err != nil {
		return nil, err
	}
	return append(bytes.TrimRight(b.Bytes(), "\n"), '\n'), nil
}

func cloudTitle(cloud string) string {
	switch cloud {
	case "aws":
		return "AWS"
	case "gcp":
		return "Google Cloud"
	case "azure":
		return "Azure"
	}
	return cloud
}

// gcpProjectNumberVar stands for the Google Cloud project's number in the
// trust's commands: createCITrust puts the number in its place, and
// shellLine prints it as $PROJECT_NUMBER, which a line before reads. It
// holds a NUL, which no command-line argument can, so no value from the
// setup file or a flag is ever mistaken for it.
const gcpProjectNumberVar = "\x00PROJECT_NUMBER\x00"

// projectNumberShell is how a printed command names the number.
const projectNumberShell = "$PROJECT_NUMBER"

// gcpRepositoryCondition is the provider's attribute condition: tokens of
// the repository only. createCITrust compares an existing provider's
// condition with it, so what is read back is what would be written.
func gcpRepositoryCondition(repo string) string {
	return "assertion.repository == " + celString(repo)
}

// celString is s as a single-quoted CEL string literal. A backslash, the
// quote and a line break are escaped, so no value can end the literal.
func celString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`, "\r", `\r`).Replace(s) + "'"
}

// awsTrustPolicy is the IAM role's trust: GitHub's OIDC provider in the
// account, for one subject exactly.
func awsTrustPolicy(account, subject string) string {
	doc := map[string]any{
		"Version": "2012-10-17",
		"Statement": []any{map[string]any{
			"Effect":    "Allow",
			"Principal": map[string]any{"Federated": "arn:aws:iam::" + account + ":oidc-provider/" + githubOIDCHost},
			"Action":    "sts:AssumeRoleWithWebIdentity",
			"Condition": map[string]any{"StringEquals": map[string]any{
				githubOIDCHost + ":aud": awsOIDCAudience,
				githubOIDCHost + ":sub": subject,
			}},
		}},
	}
	b, _ := json.Marshal(doc)
	return string(b)
}

// gcpPrincipal is the Workload Identity principal of one subject.
func gcpPrincipal(number, subject string) string {
	return "principal://iam.googleapis.com/projects/" + number + "/locations/global/workloadIdentityPools/" + gcpPool + "/subject/" + subject
}

// gcpProvider is the provider of a repository, as the workflow names it.
func gcpProvider(number, repo string) string {
	return "projects/" + number + "/locations/global/workloadIdentityPools/" + gcpPool + "/providers/ci-" + repoKey(repo)
}

func gcpArgs(t infraTarget, args ...string) []string {
	args = append(args, "--project="+t.Account)
	if t.Identity != "" {
		args = append(args, "--account="+t.Identity)
	}
	return append(args, "--quiet")
}

func azArgs(t infraTarget, args ...string) []string {
	return append(args, "--subscription", t.Account, "--only-show-errors")
}

// ciTrustCommands is the trust of one target, as the commands that create
// it with the cloud's CLI. On Google Cloud the first reads the project's
// number into $PROJECT_NUMBER, which the others name.
func ciTrustCommands(s ciSetup, ct ciTarget) [][]string {
	t := ct.Target
	var out [][]string
	ids := ct.identities()
	switch t.Cloud {
	case "aws":
		out = append(out, awsArgs(t, "aws", "iam", "create-open-id-connect-provider", "--url", githubOIDCIssuer, "--client-id-list", awsOIDCAudience))
		for _, id := range ids {
			out = append(out, awsArgs(t, "aws", "iam", "create-role", "--role-name", id.Name,
				"--description", fmt.Sprintf("differently %s from GitHub Actions: %s (%s)", id.Job, s.Repository, id.Subject),
				"--max-session-duration", "3600", "--tags", "Key=differently-ci,Value="+s.Repository,
				"--assume-role-policy-document", awsTrustPolicy(t.Account, id.Subject)))
		}
	case "gcp":
		out = append(out, gcpArgs(t, "gcloud", "projects", "describe", t.Account, "--format=value(projectNumber)"))
		out = append(out, gcpArgs(t, "gcloud", "iam", "workload-identity-pools", "create", gcpPool, "--location=global", "--display-name=Differently GitHub Actions"))
		out = append(out, gcpArgs(t, "gcloud", "iam", "workload-identity-pools", "providers", "create-oidc", "ci-"+repoKey(s.Repository),
			"--location=global", "--workload-identity-pool="+gcpPool, "--issuer-uri="+githubOIDCIssuer,
			"--description=GitHub Actions in "+s.Repository,
			"--attribute-mapping=google.subject=assertion.sub,attribute.repository=assertion.repository",
			"--attribute-condition="+gcpRepositoryCondition(s.Repository)))
		for _, id := range ids {
			email := id.Name + "@" + t.Account + ".iam.gserviceaccount.com"
			out = append(out, gcpArgs(t, "gcloud", "iam", "service-accounts", "create", id.Name,
				fmt.Sprintf("--display-name=differently %s from GitHub Actions: %s", id.Job, s.Repository)))
			out = append(out, gcpArgs(t, "gcloud", "iam", "service-accounts", "add-iam-policy-binding", email,
				"--role=roles/iam.workloadIdentityUser", "--member="+gcpPrincipal(gcpProjectNumberVar, id.Subject)))
		}
	case "azure":
		for _, id := range ids {
			out = append(out, azArgs(t, "az", "identity", "create", "--name", id.Name, "--resource-group", t.ResourceGroup,
				"--location", t.Location, "--tags", "differently-ci="+s.Repository, "differently-job="+id.Job))
			out = append(out, azArgs(t, "az", "identity", "federated-credential", "create", "--name", id.Credential,
				"--identity-name", id.Name, "--resource-group", t.ResourceGroup,
				"--issuer", githubOIDCIssuer, "--subject", id.Subject, "--audiences", azureOIDCAudence))
		}
	}
	return out
}

// shellLine is a command a person can paste: each argument quoted unless
// it needs none, and $PROJECT_NUMBER left for the shell.
func shellLine(args []string) string {
	safe := regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)
	var parts []string
	for _, a := range args {
		switch {
		case safe.MatchString(a):
			parts = append(parts, a)
		case strings.Contains(a, gcpProjectNumberVar):
			parts = append(parts, shellDoubleQuoted(a))
		default:
			parts = append(parts, "'"+strings.ReplaceAll(a, "'", `'\''`)+"'")
		}
	}
	line := strings.Join(parts, " ")
	if len(args) > 3 && args[0] == "gcloud" && args[1] == "projects" && args[2] == "describe" {
		return "PROJECT_NUMBER=$(" + line + ")"
	}
	return line
}

// shellDoubleQuoted is a in double quotes, with each gcpProjectNumberVar
// written as $PROJECT_NUMBER for the shell to expand and everything else
// literal: a backslash, a double quote, a backtick and every $ are escaped.
func shellDoubleQuoted(a string) string {
	escape := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", "$", `\$`)
	pieces := strings.Split(a, gcpProjectNumberVar)
	var b strings.Builder
	b.WriteByte('"')
	for i, p := range pieces {
		if i > 0 {
			// Braces keep a name character after it out of the variable.
			if p != "" && (p[0] == '_' || 'A' <= p[0] && p[0] <= 'Z' || 'a' <= p[0] && p[0] <= 'z' || '0' <= p[0] && p[0] <= '9') {
				b.WriteString("${" + projectNumberShell[1:] + "}")
			} else {
				b.WriteString(projectNumberShell)
			}
		}
		b.WriteString(escape.Replace(p))
	}
	b.WriteByte('"')
	return b.String()
}

// createCITrust creates a target's trust with the cloud's CLI, as the
// person is signed in. What exists already is checked, not created again:
// an identity that trusts something else is refused, never widened.
func createCITrust(cmd *cobra.Command, s ciSetup, ct ciTarget) error {
	ctx := cmd.Context()
	out := cmd.OutOrStdout()
	t := ct.Target
	run := func(args []string) (string, error) { return toolRun(ctx, args[0], args[1:]...) }
	commands := ciTrustCommands(s, ct)
	if _, err := toolLook(commands[0][0]); err != nil {
		return fmt.Errorf("target %s: %s is not installed, and creating its trust needs it", t.Name, commands[0][0])
	}
	fmt.Fprintf(out, "Creating the trust for target %s on %s:\n", t.Name, cloudTitle(t.Cloud))
	done := func(what string) { fmt.Fprintf(out, "  %s\n", what) }
	switch t.Cloud {
	case "aws":
		if problem := infraAWSAccountProblem(ctx, t); problem != "" {
			return fmt.Errorf("target %s: %s", t.Name, problem)
		}
		providers, err := run(awsArgs(t, "aws", "iam", "list-open-id-connect-providers", "--output", "json"))
		if err != nil {
			return fmt.Errorf("target %s: %w", t.Name, err)
		}
		if strings.Contains(providers, ":oidc-provider/"+githubOIDCHost+`"`) {
			done("GitHub's OIDC provider is in account " + t.Account)
		} else {
			if _, err := run(commands[0]); err != nil {
				return fmt.Errorf("target %s: %w", t.Name, err)
			}
			done("created GitHub's OIDC provider in account " + t.Account)
		}
		for i, id := range ct.identities() {
			raw, err := run(awsArgs(t, "aws", "iam", "get-role", "--role-name", id.Name, "--output", "json"))
			if err == nil {
				var role struct {
					Role struct{ AssumeRolePolicyDocument json.RawMessage }
				}
				if json.Unmarshal([]byte(raw), &role) != nil || !samePolicy(role.Role.AssumeRolePolicyDocument, awsTrustPolicy(t.Account, id.Subject)) {
					return fmt.Errorf("target %s: the IAM role %s exists and trusts something other than %s; nothing was changed. Delete it, or give it that trust", t.Name, id.Name, id.Subject)
				}
				done(fmt.Sprintf("IAM role %s trusts %s", id.Name, id.Subject))
				continue
			}
			if !strings.Contains(strings.ToLower(err.Error()), "nosuchentity") {
				return fmt.Errorf("target %s: %w", t.Name, err)
			}
			if _, err := run(commands[1+i]); err != nil {
				return fmt.Errorf("target %s: %w", t.Name, err)
			}
			done(fmt.Sprintf("created IAM role %s, trusting %s", id.Name, id.Subject))
		}
	case "gcp":
		number, err := run(commands[0])
		number = strings.TrimSpace(number)
		if err != nil || !projectNoRE.MatchString(number) {
			return fmt.Errorf("target %s: could not read the number of project %s: %v", t.Name, t.Account, err)
		}
		exists := func(args ...string) (bool, error) {
			_, err := run(gcpArgs(t, args...))
			if err == nil {
				return true, nil
			}
			if strings.Contains(strings.ToLower(err.Error()), "not_found") || strings.Contains(strings.ToLower(err.Error()), "not found") {
				return false, nil
			}
			return false, err
		}
		create := func(what string, cmd []string, check ...string) error {
			ok, err := exists(check...)
			if err != nil {
				return fmt.Errorf("target %s: %w", t.Name, err)
			}
			if ok {
				done(what + " exists")
				return nil
			}
			if _, err := run(cmd); err != nil {
				return fmt.Errorf("target %s: %w", t.Name, err)
			}
			done("created " + what)
			return nil
		}
		if err := create("Workload Identity pool "+gcpPool, commands[1], "gcloud", "iam", "workload-identity-pools", "describe", gcpPool, "--location=global"); err != nil {
			return err
		}
		provider := "ci-" + repoKey(s.Repository)
		if ok, err := exists("gcloud", "iam", "workload-identity-pools", "providers", "describe", provider, "--location=global", "--workload-identity-pool="+gcpPool); err != nil {
			return fmt.Errorf("target %s: %w", t.Name, err)
		} else if ok {
			raw, err := run(gcpArgs(t, "gcloud", "iam", "workload-identity-pools", "providers", "describe", provider, "--location=global", "--workload-identity-pool="+gcpPool, "--format=value(attributeCondition)"))
			if err != nil {
				return fmt.Errorf("target %s: %w", t.Name, err)
			}
			if strings.TrimSpace(raw) != gcpRepositoryCondition(s.Repository) {
				return fmt.Errorf("target %s: the provider %s exists and accepts something other than %s; nothing was changed", t.Name, provider, s.Repository)
			}
			done("provider " + provider + " accepts " + s.Repository + " only")
		} else {
			if _, err := run(commands[2]); err != nil {
				return fmt.Errorf("target %s: %w", t.Name, err)
			}
			done("created provider " + provider + ", accepting " + s.Repository + " only")
		}
		for i, id := range ct.identities() {
			email := id.Name + "@" + t.Account + ".iam.gserviceaccount.com"
			if err := create("service account "+email, commands[3+2*i], "gcloud", "iam", "service-accounts", "describe", email); err != nil {
				return err
			}
			bind := slices.Clone(commands[4+2*i])
			for j, a := range bind {
				bind[j] = strings.ReplaceAll(a, gcpProjectNumberVar, number)
			}
			if _, err := run(bind); err != nil {
				return fmt.Errorf("target %s: %w", t.Name, err)
			}
			done(fmt.Sprintf("%s is taken only by %s", email, id.Subject))
		}
		fmt.Fprintf(out, "\n  %s\n", shellLine([]string{"gh", "variable", "set", envVar(t.Name, "GCP_PROVIDER"), "--repo", s.Repository, "--body", gcpProvider(number, s.Repository)}))
	case "azure":
		ids := ct.identities()
		for i, id := range ids {
			raw, err := run(azArgs(t, "az", "identity", "show", "--name", id.Name, "--resource-group", t.ResourceGroup, "--output", "json"))
			if err != nil && !strings.Contains(strings.ToLower(err.Error()), "notfound") && !strings.Contains(strings.ToLower(err.Error()), "was not found") {
				return fmt.Errorf("target %s: %w", t.Name, err)
			}
			if err != nil {
				if raw, err = run(commands[2*i]); err != nil {
					return fmt.Errorf("target %s: %w", t.Name, err)
				}
				done("created managed identity " + id.Name)
			} else {
				done("managed identity " + id.Name + " exists")
			}
			var ident struct {
				ClientID string `json:"clientId"`
				TenantID string `json:"tenantId"`
			}
			_ = json.Unmarshal([]byte(raw), &ident)
			creds, err := run(azArgs(t, "az", "identity", "federated-credential", "list", "--identity-name", id.Name, "--resource-group", t.ResourceGroup, "--output", "json"))
			if err != nil {
				return fmt.Errorf("target %s: %w", t.Name, err)
			}
			var list []struct {
				Name, Issuer, Subject string
			}
			_ = json.Unmarshal([]byte(creds), &list)
			found := false
			for _, c := range list {
				if c.Issuer != githubOIDCIssuer || c.Subject != id.Subject {
					return fmt.Errorf("target %s: the managed identity %s has the federated credential %s, which trusts %s; nothing was changed. Remove it first", t.Name, id.Name, c.Name, c.Subject)
				}
				found = true
			}
			if found {
				done(fmt.Sprintf("%s is taken only by %s", id.Name, id.Subject))
			} else {
				if _, err := run(commands[2*i+1]); err != nil {
					return fmt.Errorf("target %s: %w", t.Name, err)
				}
				done(fmt.Sprintf("%s is taken only by %s", id.Name, id.Subject))
			}
			if ident.ClientID != "" {
				fmt.Fprintf(out, "\n  %s\n", shellLine([]string{"gh", "variable", "set", envVar(t.Name, "AZURE_"+strings.ToUpper(id.Job)+"_CLIENT_ID"), "--repo", s.Repository, "--body", ident.ClientID}))
			}
			if t.Tenant == "" && ident.TenantID != "" && i == len(ids)-1 {
				fmt.Fprintf(out, "  %s\n", shellLine([]string{"gh", "variable", "set", envVar(t.Name, "AZURE_TENANT_ID"), "--repo", s.Repository, "--body", ident.TenantID}))
			}
		}
	}
	fmt.Fprintln(out)
	return nil
}

func samePolicy(have json.RawMessage, want string) bool {
	var a, b any
	if json.Unmarshal(have, &a) != nil || json.Unmarshal([]byte(want), &b) != nil {
		return false
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// printCIFollowUps says what is left to do for a target: the repository's
// variables and secrets, and the rights to grant each identity.
func printCIFollowUps(out io.Writer, s ciSetup, ct ciTarget) {
	t := ct.Target
	var vars []string
	switch t.Cloud {
	case "gcp":
		vars = append(vars, shellLine([]string{"gh", "variable", "set", envVar(t.Name, "GCP_PROVIDER"), "--repo", s.Repository, "--body", gcpProvider(gcpProjectNumberVar, s.Repository)}))
	case "azure":
		for _, id := range ct.identities() {
			vars = append(vars, shellLine([]string{"gh", "variable", "set", envVar(t.Name, "AZURE_"+strings.ToUpper(id.Job)+"_CLIENT_ID"), "--repo", s.Repository})+
				` --body "$(`+shellLine(azArgs(t, "az", "identity", "show", "--name", id.Name, "--resource-group", t.ResourceGroup, "--query", "clientId", "--output", "tsv"))+`)"`)
		}
		if t.Tenant == "" {
			vars = append(vars, shellLine([]string{"gh", "variable", "set", envVar(t.Name, "AZURE_TENANT_ID"), "--repo", s.Repository})+
				` --body "$(az account show --query tenantId --output tsv)"`)
		}
	}
	if len(vars) > 0 {
		fmt.Fprintf(out, "Repository variables for target %s (not secret; what only the cloud knows):\n\n", t.Name)
		for _, v := range vars {
			fmt.Fprintln(out, v)
		}
		fmt.Fprintln(out)
	}
	if len(ct.ApplyEnv) > 0 {
		fmt.Fprintf(out, "Repository secrets for target %s, one per env: reference (gh asks for each value):\n\n", t.Name)
		for _, e := range ct.ApplyEnv {
			note := ""
			if ct.NoDiff == "" && !slices.Contains(ct.DiffEnv, e) {
				note = "   # apply only"
			}
			fmt.Fprintln(out, shellLine([]string{"gh", "secret", "set", e, "--repo", s.Repository})+note)
		}
		fmt.Fprintln(out)
	}
	fmt.Fprintf(out, "Rights for target %s: the trust above grants none. Give each identity what its job does, as narrowly as you know how (none of this has been checked against a real account):\n", t.Name)
	for _, line := range ciRights(t, ct) {
		fmt.Fprintf(out, "  - %s\n", line)
	}
	if ct.NoDiff != "" {
		fmt.Fprintf(out, "  Target %s gets no diff job on pull requests: %s. On a cluster, the rights Helm needs to read its releases also read every Secret in the stacks' namespaces, and no identity that any pull request can sign in as may read a secret value. Give each of its stacks runsOn: %s to diff them on pull requests; merges are applied either way.\n", t.Name, ct.NoDiff, platform.Service(t.Cloud))
	} else {
		fmt.Fprintf(out, "  Any pull request can sign in as the diff identity, so it is given no right to a secret value and none to write the state: the diff job plans with --no-state-lock. On a container service, diff compares everything but the stack's stored secrets and registry sign-in, which this identity may not read, and ends with a line naming the stacks whose secrets were not compared; the apply job compares them.\n")
	}
	fmt.Fprintln(out)
	if len(ct.DNS) > 0 {
		fmt.Fprintf(out, "DNS entries of target %s's stacks. The diff job reads an entry's zone only with the rights above, and writes no record (not checked against a real account):\n", t.Name)
		for _, d := range ct.DNS {
			switch {
			case d.Out == "":
				fmt.Fprintf(out, "  - %s: the diff job runs differently cloud dns diff %s and posts it under the diff. The diff identity reads the zone with %s.\n", d.Entry, d.Entry, d.Reads)
			case d.Needs == "":
				fmt.Fprintf(out, "  - %s: not diffed on pull requests: %s.\n", d.Entry, d.Out)
			default:
				fmt.Fprintf(out, "  - %s: not diffed on pull requests: %s. It would need %s.\n", d.Entry, d.Out, d.Needs)
			}
		}
		fmt.Fprintln(out)
	}
}

// ciRights is what each identity needs, in the cloud's words: apply does
// what a person's differently apply does on the target; diff only reads,
// for it plans without the state lock and reads no secret value.
func ciRights(t infraTarget, ct ciTarget) []string {
	var lines []string
	switch t.Cloud {
	case "aws":
		lines = []string{
			fmt.Sprintf("%s (apply): what your own differently apply uses in account %s. With nothing narrower, the AWS managed policy AdministratorAccess, since apply creates IAM roles for each stack; on a cluster, an EKS access entry with AmazonEKSClusterAdminPolicy.", ct.Apply.Name, t.Account),
			fmt.Sprintf("%s (diff): the AWS managed policy ReadOnlyAccess, which reads the state bucket's objects and no secret value. Nothing more.", ct.Plan.Name),
		}
	case "gcp":
		lines = []string{
			fmt.Sprintf("%s (apply): what your own differently apply uses in project %s. With nothing narrower, roles/editor and roles/resourcemanager.projectIamAdmin, since apply creates a service account for each stack and grants it roles.", ct.Apply.Name, t.Account),
			fmt.Sprintf("%s (diff): roles/viewer, and roles/storage.objectViewer on the target's state bucket, which roles/viewer does not read.", ct.Plan.Name),
		}
	case "azure":
		lines = []string{
			fmt.Sprintf("%s (apply): what your own differently apply uses. With nothing narrower, Contributor and Role Based Access Control Administrator on the resource group %s (apply assigns roles to each stack's identity), as the bootstrap's runner has, and Storage Blob Data Contributor on the target's state account; on a cluster, Azure Kubernetes Service RBAC Cluster Admin.", ct.Apply.Name, t.ResourceGroup),
			fmt.Sprintf("%s (diff): Reader on the resource group %s, and Storage Blob Data Reader on the target's state account, which Reader does not read.", ct.Plan.Name, t.ResourceGroup),
		}
	}
	if ct.NoDiff != "" && len(lines) > 1 {
		lines = lines[:1]
	}
	return lines
}
