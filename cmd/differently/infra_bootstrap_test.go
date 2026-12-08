package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/tfrun"
	"github.com/different-ai/differently/internal/version"
)

// The template is committed where Deploy to Azure reads it from a release's
// tag. Regenerate after a deliberate change with
//
//	DIFFERENTLY_UPDATE_GOLDEN=1 go test ./cmd/differently -run TestAzureBootstrapTemplateIsCommitted
const azureBootstrapCommitted = "../../" + bootstrapAzureFile

const exampleSum = "1111111111111111111111111111111111111111111111111111111111111111"

func TestAzureBootstrapTemplateIsCommitted(t *testing.T) {
	for _, kind := range runnerKinds {
		committed := "../../" + bootstrapAzureTemplateFile(kind)
		want := azureBootstrapTemplate(kind)
		if os.Getenv("DIFFERENTLY_UPDATE_GOLDEN") != "" {
			if err := os.WriteFile(committed, want, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got, err := os.ReadFile(committed)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s is out of date (rerun with DIFFERENTLY_UPDATE_GOLDEN=1)", bootstrapAzureTemplateFile(kind))
		}
		if !bytes.Equal(azureBootstrapTemplate(kind), want) {
			t.Fatal("the template is not deterministic")
		}
	}
}

// armWalk visits every resource, nested deployments' templates included,
// with the deployment that holds it (nil at the top).
func armWalk(t *testing.T, template map[string]any, holder map[string]any, visit func(resource, holder map[string]any)) {
	t.Helper()
	for _, r := range template["resources"].([]any) {
		resource := r.(map[string]any)
		visit(resource, holder)
		if resource["type"] == "Microsoft.Resources/deployments" {
			inner := resource["properties"].(map[string]any)["template"].(map[string]any)
			armWalk(t, inner, resource, visit)
		}
	}
}

func readAzureTemplate(t *testing.T, kind ...string) map[string]any {
	t.Helper()
	of := runnerCluster
	if len(kind) > 0 {
		of = kind[0]
	}
	var template map[string]any
	if err := json.Unmarshal(azureBootstrapTemplate(of), &template); err != nil {
		t.Fatal(err)
	}
	return template
}

func TestAzureBootstrapTemplateTakesOneSetupAndDeploysWhereItSays(t *testing.T) {
	template := readAzureTemplate(t)
	if !strings.HasSuffix(template["$schema"].(string), "subscriptionDeploymentTemplate.json#") {
		t.Fatalf("deploys at subscription scope: %v", template["$schema"])
	}
	params := template["parameters"].(map[string]any)
	if names := slices.Sorted(func(yield func(string) bool) {
		for name := range params {
			if !yield(name) {
				return
			}
		}
	}); !slices.Equal(names, []string{"run", "setup"}) {
		t.Fatalf("parameters: %v", names)
	}
	setup := params["setup"].(map[string]any)
	if setup["type"] != "string" || setup["defaultValue"] != nil {
		t.Fatalf("the setup is pasted, with no default: %v", setup)
	}
	if run := params["run"].(map[string]any); run["defaultValue"] != "[utcNow()]" {
		t.Fatalf("each deployment runs again: %v", run)
	}
	// The subscription, resource group and region come from the setup, not
	// from the portal form, and every nested deployment goes there.
	vars := template["variables"].(map[string]any)
	for key, want := range map[string]string{
		"account": "[variables('target').account]", "group": "[variables('target').resourceGroup]",
		"location": "[variables('target').location]", "target": "[first(variables('setup').file.targets)]",
	} {
		if vars[key] != want {
			t.Errorf("variables.%s = %v, want %s", key, vars[key], want)
		}
	}
	var deployments int
	armWalk(t, template, nil, func(r, holder map[string]any) {
		if r["type"] == "Microsoft.Resources/deployments" && holder == nil {
			deployments++
			if r["subscriptionId"] != "[variables('account')]" {
				t.Errorf("%v deploys into the portal's subscription, not the setup's", r["name"])
			}
			if group, ok := r["resourceGroup"]; ok && group != "[variables('group')]" {
				t.Errorf("%v deploys into another resource group: %v", r["name"], group)
			}
		}
		if holder == nil && r["type"] != "Microsoft.Resources/deployments" {
			t.Errorf("%v is created in the portal's subscription", r["type"])
		}
	})
	if deployments != 4 {
		t.Fatalf("prepare, state, register and runner: %d", deployments)
	}
	// The state account is the one cloud apply would use, with its settings.
	var account map[string]any
	armWalk(t, template, nil, func(r, _ map[string]any) {
		if r["type"] == "Microsoft.Storage/storageAccounts" {
			account = r
		}
	})
	props := account["properties"].(map[string]any)
	if props["allowSharedKeyAccess"] != false || props["allowBlobPublicAccess"] != false || props["minimumTlsVersion"] != "TLS1_2" {
		t.Fatalf("state account settings: %v", props)
	}
}

func TestAzureBootstrapIdentityIsLimitedToTheInstallation(t *testing.T) {
	template := readAzureTemplate(t)
	// Owner, User Access Administrator, Contributor's subscription-wide
	// use, and every other built-in role are absent; these are all.
	forbidden := map[string]string{
		"8e3af657-a8ff-443c-a75c-2fe8c4bcb635": "Owner",
		"18d7d88d-d35e-4fb5-a5c3-7773c20a72d9": "User Access Administrator",
	}
	roles := map[string]map[string]any{}
	armWalk(t, template, nil, func(r, holder map[string]any) {
		if r["type"] != "Microsoft.Authorization/roleAssignments" {
			return
		}
		props := r["properties"].(map[string]any)
		id := props["roleDefinitionId"].(string)
		for guid, name := range forbidden {
			if strings.Contains(id, guid) {
				t.Errorf("the runner is given %s", name)
			}
		}
		if props["principalType"] != "ServicePrincipal" {
			t.Errorf("assigned to something other than the runner: %v", props)
		}
		key := id
		if m := regexp.MustCompile(`'([0-9a-f-]{36})'`).FindStringSubmatch(id); m != nil {
			key = m[1]
		}
		roles[key] = map[string]any{"assignment": r, "holder": holder}
	})
	custom := "[subscriptionResourceId('Microsoft.Authorization/roleDefinitions', guid(subscription().id, 'differently-resource-providers'))]"
	want := []string{azureRoleContributor, azureRoleAccessAdmin, azureRoleBlobContributor, custom}
	got := slices.Sorted(func(yield func(string) bool) {
		for k := range roles {
			if !yield(k) {
				return
			}
		}
	})
	if !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Fatalf("roles: %v, want %v", got, want)
	}
	inGroup := func(role string) {
		holder := roles[role]["holder"].(map[string]any)
		if holder["resourceGroup"] != "[variables('group')]" {
			t.Errorf("%s is not limited to the target's resource group: %v", role, holder["name"])
		}
	}
	// Contributor and the conditioned administrator are on the resource
	// group itself; the blob role on the state account only.
	for _, role := range []string{azureRoleContributor, azureRoleAccessAdmin, azureRoleBlobContributor} {
		inGroup(role)
	}
	for _, role := range []string{azureRoleContributor, azureRoleAccessAdmin} {
		if scope, ok := roles[role]["assignment"].(map[string]any)["scope"]; ok {
			t.Errorf("%s has scope %v; it belongs on the resource group", role, scope)
		}
	}
	if scope := roles[azureRoleBlobContributor]["assignment"].(map[string]any)["scope"]; scope != "[format('Microsoft.Storage/storageAccounts/{0}', parameters('stateAccount'))]" {
		t.Errorf("the state role's scope: %v", scope)
	}
	// The only role that may assign roles may assign Network Contributor,
	// to service principals, and nothing else.
	admin := roles[azureRoleAccessAdmin]["assignment"].(map[string]any)["properties"].(map[string]any)
	expression, _ := admin["condition"].(string)
	const runner = "99999999-9999-4999-8999-999999999999"
	condition := armConcat(t, expression, map[string]string{
		"reference(resourceId('Microsoft.ManagedIdentity/userAssignedIdentities', parameters('identity')), '2023-01-31').principalId": runner,
	})
	if admin["conditionVersion"] != "2.0" || !strings.Contains(condition, "roleAssignments/write") || !strings.Contains(condition, "roleAssignments/delete") {
		t.Fatalf("unconditioned role administrator: %v", admin)
	}
	// Never to itself, for adding or removing.
	if strings.Count(condition, "ForAnyOfAllValues:GuidNotEquals {"+runner+"}") != 2 ||
		!strings.Contains(condition, "@Request[Microsoft.Authorization/roleAssignments:PrincipalId] ForAnyOfAllValues:GuidNotEquals") ||
		!strings.Contains(condition, "@Resource[Microsoft.Authorization/roleAssignments:PrincipalId] ForAnyOfAllValues:GuidNotEquals") {
		t.Fatalf("the runner may give itself a role: %s", condition)
	}
	guids := regexp.MustCompile(`GuidEquals \{([^}]*)\}`).FindAllStringSubmatch(condition, -1)
	if len(guids) != 2 {
		t.Fatalf("condition: %s", condition)
	}
	for _, g := range guids {
		if g[1] != azureRoleNetworkContributor {
			t.Fatalf("the runner may assign %s", g[1])
		}
	}
	if strings.Count(condition, "{'ServicePrincipal'}") != 2 {
		t.Fatalf("only to service principals: %s", condition)
	}
	// The custom role only registers the cluster's providers, on the
	// subscription.
	var definition map[string]any
	armWalk(t, template, nil, func(r, _ map[string]any) {
		if r["type"] == "Microsoft.Authorization/roleDefinitions" {
			definition = r["properties"].(map[string]any)
		}
	})
	perms := definition["permissions"].([]any)
	if len(perms) != 1 {
		t.Fatal(perms)
	}
	actions := perms[0].(map[string]any)["actions"].([]any)
	if len(actions) != len(infraAKSProviders)+1 {
		t.Fatalf("actions: %v", actions)
	}
	for _, a := range actions {
		action := a.(string)
		if strings.Contains(action, "*") || strings.HasPrefix(action, "Microsoft.Authorization/") ||
			(!strings.HasSuffix(action, "/register/action") && action != "Microsoft.Resources/subscriptions/providers/read") {
			t.Errorf("the custom role may %s", action)
		}
	}
	if scopes := definition["assignableScopes"].([]any); len(scopes) != 1 || scopes[0] != "[subscription().id]" {
		t.Errorf("assignable scopes: %v", scopes)
	}
	// The script runs as the runner's identity, not as the person who
	// approved it.
	var script map[string]any
	armWalk(t, template, nil, func(r, _ map[string]any) {
		if r["type"] == "Microsoft.Resources/deploymentScripts" {
			script = r
		}
	})
	identity := script["identity"].(map[string]any)
	if identity["type"] != "UserAssigned" || len(identity["userAssignedIdentities"].(map[string]any)) != 1 {
		t.Fatalf("script identity: %v", identity)
	}
	if props := script["properties"].(map[string]any); props["azCliVersion"] != bootstrapAzureCLI || props["timeout"] != "PT2H" {
		t.Fatalf("script: %v", props)
	}
}

func TestAzureRunnerScriptChecksBeforeItRuns(t *testing.T) {
	script := azureRunnerScript(runnerCluster)
	if bash, err := exec.LookPath("bash"); err == nil {
		cmd := exec.Command(bash, "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("bash -n: %v %s", err, out)
		}
	}
	if bad := regexp.MustCompile(`\|\s*(sh|bash)\b|\beval\b|source <`).FindString(script); bad != "" {
		t.Fatalf("the script pipes or evaluates a download: %q", bad)
	}
	check := strings.Index(script, `[ "$here" = "$DIFFERENTLY_SUBSCRIPTION" ]`)
	firstFetch := strings.Index(script, "\nfetch ")
	apply := strings.Index(script, "differently cloud bootstrap run --setup setup.json")
	if check < 0 || firstFetch < check || apply < firstFetch {
		t.Fatalf("where it runs is checked first, downloads before cloud apply: %d %d %d", check, firstFetch, apply)
	}
	for _, tool := range bootstrapTools {
		if !strings.HasPrefix(tool.URL, "https://") || !bootstrapSHA256RE.MatchString(tool.SHA256) {
			t.Fatalf("pin: %+v", tool)
		}
		if !strings.Contains(script, "fetch "+tool.URL+" "+tool.SHA256+" ") {
			t.Fatalf("%s is not checked against its SHA-256", tool.Name)
		}
	}
}

// TestAzureRunnerScriptAgainstFakes runs the script with fake az and curl,
// and the real tar, sha256sum and install: it downloads, checks and runs
// the release with the setup, and stops before running anything when a
// digest or the subscription is wrong.
func TestAzureRunnerScriptAgainstFakes(t *testing.T) {
	for _, tool := range []string{"bash", "sha256sum", "cut", "tar", "install", "mktemp", "seq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not on PATH")
		}
	}
	root := t.TempDir()
	files := filepath.Join(root, "files")
	fake := filepath.Join(root, "bin")
	for _, dir := range []string{files, fake} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	record := filepath.Join(root, "ran")
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	sum := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}
	archive := func(name, member, body string) string {
		t.Helper()
		src := filepath.Join(root, "src-"+name)
		write(filepath.Join(src, member), body, 0o755)
		out := filepath.Join(files, name)
		cmd := exec.Command("tar", "-czf", out, "-C", src, strings.Split(member, "/")[0])
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(b))
		}
		return sum(out)
	}
	release := "v9.9.9"
	name := "differently_" + release + "_linux_amd64"
	releaseSum := archive(name+".tar.gz", name+"/differently",
		"#!/bin/sh\necho \"differently $*\" >>"+record+"\ncp setup.json "+filepath.Join(root, "seen.json")+"\n")
	tools := []bootstrapTool{
		{Name: "tofu", Member: "tofu", URL: "https://example.test/tofu.tar.gz", SHA256: archive("tofu.tar.gz", "tofu", "#!/bin/sh\n")},
		{Name: "helm", Member: "linux-amd64/helm", URL: "https://example.test/helm.tar.gz", SHA256: archive("helm.tar.gz", "linux-amd64/helm", "#!/bin/sh\n")},
	}
	write(filepath.Join(files, "kubectl"), "#!/bin/sh\n", 0o644)
	tools = append(tools, bootstrapTool{Name: "kubectl", URL: "https://example.test/kubectl", SHA256: sum(filepath.Join(files, "kubectl"))})
	old := bootstrapTools
	bootstrapTools = tools
	script := azureRunnerScript(runnerCluster)
	bootstrapTools = old

	// curl writes the file named by the URL's last element.
	write(filepath.Join(fake, "curl"), `#!/bin/sh
out=""; url=""
while [ $# -gt 0 ]; do
  case "$1" in --output) out="$2"; shift 2 ;; --*) shift ;; *) url="$1"; shift ;; esac
done
echo "curl $url" >>`+record+`
cp "`+files+`/$(basename "$url")" "$out"
`, 0o755)
	write(filepath.Join(fake, "az"), `#!/bin/sh
echo "az $*" >>`+record+`
case "$1 $2" in
  "account show") echo "$FAKE_SUBSCRIPTION" ;;
  "aks list") ;;
  "aks show") echo '{"cluster":"/subscriptions/x/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/differently"}' ;;
esac
`, 0o755)

	setup := `{"version":2,"release":"v9.9.9","kind":"cluster"}`
	kind := runnerCluster
	run := func(subscription, digest string) (string, error) {
		_ = os.Remove(record)
		cmd := exec.Command("bash", "-c", script)
		cmd.Env = append(os.Environ(),
			"PATH="+fake+":"+os.Getenv("PATH"),
			"FAKE_SUBSCRIPTION="+subscription,
			"DIFFERENTLY_SUBSCRIPTION=sub-1",
			"DIFFERENTLY_SETUP_VERSION=2",
			"DIFFERENTLY_KIND="+kind,
			"DIFFERENTLY_SETUP="+setup,
			"DIFFERENTLY_CLUSTER=differently",
			"DIFFERENTLY_RELEASE="+release,
			"DIFFERENTLY_RELEASE_SHA256="+digest,
			"DIFFERENTLY_RESOURCE_GROUP=differently",
			"AZ_SCRIPTS_OUTPUT_PATH="+filepath.Join(root, "outputs.json"),
		)
		out, err := cmd.CombinedOutput()
		ran, _ := os.ReadFile(record)
		return string(out) + string(ran), err
	}

	out, err := run("sub-1", releaseSum)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "differently cloud bootstrap run --setup setup.json") {
		t.Fatalf("the release's runner did not run:\n%s", out)
	}
	if seen, _ := os.ReadFile(filepath.Join(root, "seen.json")); string(seen) != setup {
		t.Fatalf("the runner read %q", seen)
	}
	if outputs, _ := os.ReadFile(filepath.Join(root, "outputs.json")); !strings.Contains(string(outputs), "managedClusters/differently") {
		t.Fatalf("outputs: %s", outputs)
	}

	out, err = run("sub-1", strings.Repeat("0", 64))
	if err == nil || strings.Contains(out, "bootstrap run") || !strings.Contains(out, "does not match its SHA-256") {
		t.Fatalf("a changed release ran:\n%s", out)
	}
	out, err = run("sub-2", releaseSum)
	if err == nil || strings.Contains(out, "curl ") || !strings.Contains(out, "not sub-1") {
		t.Fatalf("the wrong subscription downloaded or ran:\n%s", out)
	}
	// A setup of the other kind is refused before anything is downloaded.
	kind = runnerContainerApps
	out, err = run("sub-1", releaseSum)
	if err == nil || strings.Contains(out, "curl ") || !strings.Contains(out, "this template deploys a target of kind cluster") {
		t.Fatalf("a setup of another kind downloaded or ran:\n%s", out)
	}
}

func exampleInfra(t *testing.T) infraFile {
	t.Helper()
	f, _, err := loadInfra(infraExampleFile, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestBootstrapSetupCarriesTheTargetAsCloudApplyReadsIt(t *testing.T) {
	f := exampleInfra(t)
	target, err := bootstrapTarget(f, "azure")
	if err != nil {
		t.Fatal(err)
	}
	target.Tenant = "00000000-0000-0000-0000-0000000000aa"
	setup, err := makeBootstrapSetup(f, target, bootstrapWork{Kind: runnerCluster}, "v0.1.0-rc.7", exampleSum)
	if err != nil {
		t.Fatal(err)
	}
	if len(setup.File.Targets) != 1 || setup.File.Targets[0].Name != "azure" {
		t.Fatalf("one target: %+v", setup.File.Targets)
	}
	if want := tfrun.StateBucket(infraTerraformConfig(setup.File, target, ".")); setup.StateAccount != want || !strings.HasPrefix(want, "dfy") {
		t.Fatalf("state account %s, want %s", setup.StateAccount, want)
	}
	// What the template hands the runner (string(variables('setup').file))
	// is what cloud apply reads.
	var decoded struct {
		File json.RawMessage `json:"file"`
	}
	if err := json.Unmarshal([]byte(setup.encode()), &decoded); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "infrastructure.yaml")
	if err := os.WriteFile(path, decoded.File, 0o644); err != nil {
		t.Fatal(err)
	}
	back, _, err := loadInfra(path, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if back.Installation != f.Installation || back.Cluster != f.Cluster || back.Runtime.OpenSandbox != f.Runtime.OpenSandbox ||
		len(back.Targets) != 1 || back.Targets[0].Account != target.Account || back.Targets[0].Tenant != target.Tenant || back.Targets[0].ResourceGroup != "differently" {
		t.Fatalf("read back %+v", back)
	}
	if strings.Contains(setup.encode(), "\n") {
		t.Fatal("the setup is one line to paste")
	}
	for _, bad := range []struct{ release, sum string }{{"latest", exampleSum}, {"v0.1.0", "abc"}, {"v0.1.0;rm", exampleSum}} {
		if _, err := makeBootstrapSetup(f, target, bootstrapWork{Kind: runnerCluster}, bad.release, bad.sum); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestBootstrapLinkOpensTheTemplateInTheTargetsDirectory(t *testing.T) {
	f := exampleInfra(t)
	target, _ := bootstrapTarget(f, "azure")
	plan, err := makeBootstrapPlan(f, target, bootstrapWork{Kind: runnerCluster}, "v0.1.0-rc.7", exampleSum)
	if err != nil {
		t.Fatal(err)
	}
	template := "https://raw.githubusercontent.com/different-ai/differently/v0.1.0-rc.7/deploy/bootstrap/azure.json"
	if plan.Link != "https://portal.azure.com/#create/Microsoft.Template/uri/"+url.QueryEscape(template) || plan.Template != template {
		t.Fatalf("link %s", plan.Link)
	}
	target.Tenant = "00000000-0000-0000-0000-0000000000aa"
	plan, _ = makeBootstrapPlan(f, target, bootstrapWork{Kind: runnerCluster}, "v0.1.0-rc.7", exampleSum)
	if !strings.HasPrefix(plan.Link, "https://portal.azure.com/#@00000000-0000-0000-0000-0000000000aa/create/Microsoft.Template/uri/https%3A%2F%2F") {
		t.Fatalf("Entra directory: %s", plan.Link)
	}
	if len(plan.Steps) != 3 || !strings.HasPrefix(plan.Steps[0], "Sign in") || !strings.HasPrefix(plan.Steps[1], "Review") || !strings.HasPrefix(plan.Steps[2], "Approve") {
		t.Fatalf("steps: %v", plan.Steps)
	}
	if !strings.Contains(plan.Steps[1], target.Account) || !strings.Contains(plan.Steps[1], "differently-runner") {
		t.Fatalf("review names the subscription and identity: %s", plan.Steps[1])
	}
	for _, name := range []string{"aws", "gcp"} {
		other, _ := bootstrapTarget(f, name)
		if _, err := makeBootstrapPlan(f, other, bootstrapWork{Kind: runnerCluster}, "v0.1.0-rc.7", exampleSum); err == nil || !strings.Contains(err.Error(), "built for Azure targets so far") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestBootstrapReleaseAndChecksum(t *testing.T) {
	old := version.Version
	t.Cleanup(func() { version.Version = old })
	version.Version = "0.1.0-dev"
	if _, err := bootstrapRelease(""); err == nil || !strings.Contains(err.Error(), "development build") {
		t.Fatalf("dev build: %v", err)
	}
	if r, err := bootstrapRelease("0.1.0-rc.7"); err != nil || r != "v0.1.0-rc.7" {
		t.Fatalf("named: %s %v", r, err)
	}
	version.Version = "v0.1.0-rc.7"
	if r, err := bootstrapRelease(""); err != nil || r != "v0.1.0-rc.7" {
		t.Fatalf("own: %s %v", r, err)
	}
	sums := exampleSum + "  differently_v0.1.0-rc.7_darwin_arm64.tar.gz\n" +
		strings.Repeat("2", 64) + "  differently_v0.1.0-rc.7_linux_amd64.tar.gz\n"
	if got, err := bootstrapArchiveSum(strings.NewReader(sums), "v0.1.0-rc.7"); err != nil || got != strings.Repeat("2", 64) {
		t.Fatalf("sum %s %v", got, err)
	}
	if _, err := bootstrapArchiveSum(strings.NewReader(sums), "v0.1.0-rc.8"); err == nil {
		t.Fatal("found another release's archive")
	}
}

func TestBootstrapCommandWritesTheTemplateAndPrintsTheLink(t *testing.T) {
	oldVersion, oldSum := version.Version, bootstrapChecksum
	t.Cleanup(func() { version.Version, bootstrapChecksum = oldVersion, oldSum })
	version.Version = "v0.1.0-rc.7"
	asked := ""
	bootstrapChecksum = func(_ context.Context, release string) (string, error) {
		asked = release
		return exampleSum, nil
	}
	dir := t.TempDir()
	run := func(args ...string) (string, error) {
		cmd := bootstrapCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(io.Discard)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	out, err := run("-f", infraExampleFile, "--target", "azure", "--dir", dir)
	if err != nil {
		t.Fatal(err)
	}
	if asked != "v0.1.0-rc.7" || !strings.Contains(out, "https://portal.azure.com/#create/Microsoft.Template/uri/") || !strings.Contains(out, `"sha256":"`+exampleSum+`"`) ||
		!strings.Contains(out, "The runner's identity gets, and nothing more (deploy/bootstrap/rights.json):") ||
		!strings.Contains(out, "Role Based Access Control Administrator; may give others Network Contributor on resourceGroup") {
		t.Fatalf("output:\n%s", out)
	}
	written, err := os.ReadFile(filepath.Join(dir, "azure", "azure.json"))
	if err != nil || !bytes.Equal(written, azureBootstrapTemplate(runnerCluster)) {
		t.Fatalf("template written: %v", err)
	}
	out, err = run("-f", infraExampleFile, "--target", "azure", "--dir", dir, "-o", "json", "--release", "v0.1.0-rc.6", "--sha256", strings.Repeat("3", 64))
	if err != nil {
		t.Fatal(err)
	}
	var plan bootstrapPlan
	if err := json.Unmarshal([]byte(out), &plan); err != nil || plan.Release != "v0.1.0-rc.6" || !strings.Contains(plan.Setup, strings.Repeat("3", 64)) {
		t.Fatalf("json: %v %+v", err, plan)
	}
	if _, err := run("-f", infraExampleFile, "--dir", dir); err == nil || !strings.Contains(err.Error(), "--target") {
		t.Fatalf("several targets need --target: %v", err)
	}
	if _, err := run("-f", infraExampleFile, "--target", "gcp", "--dir", dir); err == nil || !strings.Contains(err.Error(), "Azure targets so far") {
		t.Fatalf("gcp: %v", err)
	}
	bootstrapChecksum = func(context.Context, string) (string, error) { return "", errors.New("offline") }
	if _, err := run("-f", infraExampleFile, "--target", "azure", "--dir", dir); err == nil || !strings.Contains(err.Error(), "--sha256") {
		t.Fatalf("offline: %v", err)
	}
}

// armConcat evaluates an ARM expression "[concat(...)]" whose arguments are
// string literals and the expressions in values, as Azure would.
func armConcat(t *testing.T, expression string, values map[string]string) string {
	t.Helper()
	if !strings.HasPrefix(expression, "[concat(") || !strings.HasSuffix(expression, ")]") {
		t.Fatalf("not a concat: %s", expression)
	}
	body := strings.TrimSuffix(strings.TrimPrefix(expression, "[concat("), ")]")
	var out strings.Builder
	for len(body) > 0 {
		body = strings.TrimLeft(body, ", ")
		if strings.HasPrefix(body, "'") {
			// A literal: '' is one quote.
			i := 1
			for ; i < len(body); i++ {
				if body[i] == '\'' {
					if i+1 < len(body) && body[i+1] == '\'' {
						out.WriteByte('\'')
						i++
						continue
					}
					break
				}
				out.WriteByte(body[i])
			}
			body = body[i+1:]
			continue
		}
		matched := false
		for expr, value := range values {
			if strings.HasPrefix(body, expr) {
				out.WriteString(value)
				body = body[len(expr):]
				matched = true
				break
			}
		}
		if !matched {
			t.Fatalf("an argument that is neither a literal nor known: %.80s", body)
		}
	}
	return out.String()
}
