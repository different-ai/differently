package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/rights"
	"github.com/different-ai/differently/internal/version"
)

// The declarations are committed beside the template. Regenerate after a
// deliberate change with
//
//	DIFFERENTLY_UPDATE_GOLDEN=1 go test ./cmd/differently -run TestBootstrapRightsAreCommitted
func TestBootstrapRightsAreCommitted(t *testing.T) {
	want := bootstrapRightsDocument()
	path := "../../" + bootstrapRightsFile
	if os.Getenv("DIFFERENTLY_UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s is out of date (rerun with DIFFERENTLY_UPDATE_GOLDEN=1)", bootstrapRightsFile)
	}
	var doc map[string]map[string]map[string]json.RawMessage
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatal(err)
	}
	for cloud, kinds := range doc[rights.Runner] {
		for kind, raw := range kinds {
			s, err := rights.Parse(raw)
			if err != nil {
				t.Fatalf("%s/%s: %v", cloud, kind, err)
			}
			if s.Holder != rights.Runner || s.Cloud != cloud {
				t.Fatalf("%s/%s is for %s on %s", cloud, kind, s.Holder, s.Cloud)
			}
		}
	}
}

// templateGrants reads back what the template grants the runner, as a
// declared set: every role assignment and the custom role's actions.
func templateGrants(t *testing.T, template map[string]any) rights.Set {
	t.Helper()
	names := map[string]string{}
	for name, id := range azureBuiltInRoles {
		names[id] = name
	}
	idRE := regexp.MustCompile(`'([0-9a-f-]{36})'`)
	const runner = "99999999-9999-4999-8999-999999999999"
	principal := "reference(resourceId('Microsoft.ManagedIdentity/userAssignedIdentities', parameters('identity')), '2023-01-31').principalId"
	set := rights.Set{Format: rights.Format, Holder: rights.Runner, Cloud: "azure"}
	var custom, group []string
	armWalk(t, template, nil, func(r, holder map[string]any) {
		switch r["type"] {
		case "Microsoft.Authorization/roleDefinitions":
			for _, a := range r["properties"].(map[string]any)["permissions"].([]any)[0].(map[string]any)["actions"].([]any) {
				if strings.Contains(r["name"].(string), "'differently-runner-container-apps'") {
					group = append(group, a.(string))
					continue
				}
				custom = append(custom, a.(string))
			}
		case "Microsoft.Authorization/roleAssignments":
			props := r["properties"].(map[string]any)
			id := props["roleDefinitionId"].(string)
			m := idRE.FindStringSubmatch(id)
			if m == nil {
				return // the custom role, below
			}
			g := rights.Grant{Role: names[m[1]], Scope: scopeResourceGroup}
			if g.Role == "" {
				t.Fatalf("an assignment of a role no declaration names: %s", id)
			}
			if r["scope"] != nil {
				if r["scope"] != "[format('Microsoft.Storage/storageAccounts/{0}', parameters('stateAccount'))]" {
					t.Fatalf("an assignment at %v", r["scope"])
				}
				g.Scope = scopeStateAccount
			}
			if c, ok := props["condition"].(string); ok {
				for _, set := range regexp.MustCompile(`GuidEquals \{([^}]*)\}`).FindAllStringSubmatch(armConcat(t, c, map[string]string{principal: runner}), -1) {
					for _, assigned := range strings.Split(set[1], ", ") {
						g.Assigns = append(g.Assigns, names[assigned])
					}
				}
			}
			set.Grants = append(set.Grants, g)
		}
	})
	set.Grants = append(set.Grants, rights.Grant{Scope: scopeSubscription, Actions: custom})
	if group != nil {
		set.Grants = append(set.Grants, rights.Grant{Scope: scopeResourceGroup, Actions: group})
	}
	return rights.Set{Format: set.Format, Holder: set.Holder, Cloud: set.Cloud, Grants: set.Grants}.Canonical()
}

// The template grants exactly what the release declares, records it as
// the approval, and the declaration names no wildcard and no
// administrator.
func TestTheTemplateGrantsWhatTheReleaseDeclares(t *testing.T) {
	for _, kind := range runnerKinds {
		t.Run(kind, func(t *testing.T) { templateGrantsWhatTheReleaseDeclares(t, kind) })
	}
}

func templateGrantsWhatTheReleaseDeclares(t *testing.T, kind string) {
	declared := runnerRights("azure", kind)
	if err := declared.Validate(); err != nil {
		t.Fatal(err)
	}
	template := readAzureTemplate(t, kind)
	if got := templateGrants(t, template); got.Digest() != declared.Digest() {
		t.Fatalf("the template grants\n%s\nand the release declares\n%s", got.JSON(), declared.JSON())
	}
	recorded, err := json.Marshal(template["variables"].(map[string]any)["rights"])
	if err != nil {
		t.Fatal(err)
	}
	back, err := rights.Parse(recorded)
	if err != nil || back.Digest() != declared.Digest() {
		t.Fatalf("the template records %s (%v)", recorded, err)
	}
	// Where the runner reads the record: the state deployment's outputs.
	var state map[string]any
	armWalk(t, template, nil, func(r, holder map[string]any) {
		if holder == nil && strings.Contains(r["name"].(string), "-state'") {
			state = r
		}
	})
	props := state["properties"].(map[string]any)
	if props["parameters"].(map[string]any)["rights"].(map[string]any)["value"] != "[variables('rights')]" ||
		props["template"].(map[string]any)["outputs"].(map[string]any)["rights"].(map[string]any)["value"] != "[parameters('rights')]" {
		t.Fatalf("the state deployment does not record the rights: %v", props["parameters"])
	}
	for _, g := range declared.Grants {
		for _, role := range append([]string{g.Role}, g.Assigns...) {
			if role == "Owner" || role == "User Access Administrator" || strings.Contains(role, "*") {
				t.Errorf("the runner is declared %s", role)
			}
		}
	}
}

// fakeRunnerCloud answers the runner's one read, the approval's record,
// and counts every other call.
type fakeRunnerCloud struct {
	record string // what az prints; "" for no output
	err    error
	calls  []string
}

func (f *fakeRunnerCloud) install(t *testing.T) {
	t.Helper()
	old := toolRun
	t.Cleanup(func() { toolRun = old })
	toolRun = func(_ context.Context, name string, args ...string) (string, error) {
		call := name + " " + strings.Join(args, " ")
		f.calls = append(f.calls, call)
		if strings.HasPrefix(call, "az deployment group show ") {
			return f.record, f.err
		}
		return "", errors.New("the runner asked something else: " + call)
	}
}

// runnerSetup writes the setup the example's Azure target would carry for
// release, and makes this binary that release.
func runnerSetup(t *testing.T, release string) (string, bootstrapSetup) {
	t.Helper()
	old := version.Version
	t.Cleanup(func() { version.Version = old })
	version.Version = release
	f := exampleInfra(t)
	target, err := bootstrapTarget(f, "azure")
	if err != nil {
		t.Fatal(err)
	}
	s, err := makeBootstrapSetup(f, target, bootstrapWork{Kind: runnerCluster}, release, exampleSum)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "setup.json")
	if err := os.WriteFile(path, []byte(s.encode()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, s
}

func runBootstrapRun(t *testing.T, setupFile string) (applied []string, out string, err error) {
	t.Helper()
	old := bootstrapCloudApply
	t.Cleanup(func() { bootstrapCloudApply = old })
	bootstrapCloudApply = func(_ *cobra.Command, file, target string) error {
		applied = append(applied, file+" "+target)
		return nil
	}
	cmd := bootstrapCmd()
	var b bytes.Buffer
	cmd.SetOut(&b)
	cmd.SetErr(&b)
	cmd.SetArgs([]string{"run", "--setup", setupFile})
	err = cmd.Execute()
	return applied, b.String(), err
}

// A release whose runner needs more than the target's approval gave stops
// before it changes anything, and hands a person the approval link of its
// own template with the same setup. Nothing but the record is read.
func TestTheRunnerStopsWhenItNeedsMoreThanWasApproved(t *testing.T) {
	declared := runnerRights("azure", runnerCluster)
	narrower := *declared
	narrower.Grants = nil
	for _, g := range declared.Grants {
		if g.Scope == scopeSubscription {
			g.Actions = g.Actions[1:] // an older release registered one provider fewer
		}
		narrower.Grants = append(narrower.Grants, g)
	}
	other := *declared
	other.Holder = rights.Updater
	for name, tc := range map[string]struct {
		record string
		err    error
		want   string
	}{
		"a narrower approval":     {record: string(narrower.JSON()), want: declared.Grants[3].Actions[0]},
		"no record":               {record: "", want: "the approval recorded no rights"},
		"a null record":           {record: "null", want: "the approval recorded no rights"},
		"no state deployment":     {err: errors.New("ERROR: (DeploymentNotFound) Deployment 'differently-azure-state' could not be found."), want: "the approval recorded no rights"},
		"an approval for another": {record: string(other.JSON()), want: "the approval is for the updater on azure, not the runner on azure"},
	} {
		t.Run(name, func(t *testing.T) {
			setupFile, s := runnerSetup(t, "v0.1.0-rc.8")
			cloud := &fakeRunnerCloud{record: tc.record, err: tc.err}
			cloud.install(t)
			applied, out, err := runBootstrapRun(t, setupFile)
			var approval *bootstrapApproval
			if !errors.As(err, &approval) {
				t.Fatalf("not refused with an approval (%v):\n%s", err, out)
			}
			if len(applied) != 0 {
				t.Fatalf("cloud apply ran: %v", applied)
			}
			if len(cloud.calls) != 1 || !strings.Contains(cloud.calls[0], "--name differently-azure-state") || !strings.Contains(cloud.calls[0], "--query properties.outputs.rights.value") {
				t.Fatalf("the runner did more than read the record: %v", cloud.calls)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(setupFile), "infrastructure.yaml")); err == nil {
				t.Fatal("the runner wrote the setup file it would apply")
			}
			msg := err.Error()
			for _, want := range []string{tc.want, "Nothing was changed", "never widens its own rights",
				azureBootstrapLink(s.File.Targets[0].Tenant, "v0.1.0-rc.8", runnerCluster), s.encode(), "Review + create"} {
				if !strings.Contains(msg, want) {
					t.Errorf("the refusal lacks %q:\n%s", want, msg)
				}
			}
			if approval.Release != "v0.1.0-rc.8" || approval.Setup != s.encode() || !strings.Contains(approval.Link, "v0.1.0-rc.8%2Fdeploy%2Fbootstrap%2Fazure.json") {
				t.Fatalf("approval: %+v", approval)
			}
		})
	}

	// A record that cannot be read exactly is not an approval either, and
	// a cloud that cannot be asked stops the runner with what it said.
	setupFile, _ := runnerSetup(t, "v0.1.0-rc.8")
	(&fakeRunnerCloud{record: `{"format":1,"holder":"runner","cloud":"azure","grants":[{"scope":"subscription","actions":["*"]}]}`}).install(t)
	if applied, _, err := runBootstrapRun(t, setupFile); err == nil || len(applied) != 0 || !strings.Contains(err.Error(), "wildcard") {
		t.Fatalf("a wildcard record: %v %v", applied, err)
	}
	(&fakeRunnerCloud{err: errors.New("ERROR: (AuthorizationFailed) the client does not have authorization")}).install(t)
	if applied, _, err := runBootstrapRun(t, setupFile); err == nil || len(applied) != 0 || !strings.Contains(err.Error(), "AuthorizationFailed") {
		t.Fatalf("an unreadable record: %v %v", applied, err)
	}
}

// With the rights it needs approved, the runner deploys the setup's one
// target, and says which approved rights it no longer uses.
func TestTheRunnerDeploysWithinItsApproval(t *testing.T) {
	setupFile, s := runnerSetup(t, "v0.1.0-rc.8")
	declared := runnerRights("azure", runnerCluster)
	wider := *declared
	wider.Grants = append(wider.Grants, rights.Grant{Scope: scopeSubscription, Actions: []string{"Microsoft.Compute/register/action", "Microsoft.Sql/register/action"}})
	(&fakeRunnerCloud{record: string(wider.JSON())}).install(t)
	applied, out, err := runBootstrapRun(t, setupFile)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	file := filepath.Join(filepath.Dir(setupFile), "infrastructure.yaml")
	if len(applied) != 1 || applied[0] != file+" azure" {
		t.Fatalf("applied: %v", applied)
	}
	back, _, err := loadInfra(file, io.Discard)
	if err != nil || len(back.Targets) != 1 || back.Targets[0].Account != s.File.Targets[0].Account {
		t.Fatalf("the runner applies the setup's target: %+v %v", back.Targets, err)
	}
	// The wider grant merges with the declared one; nothing extra is used
	// and nothing is removed by the runner itself.
	if strings.Contains(out, "does not use") {
		t.Fatalf("a merged grant is not unused:\n%s", out)
	}
	extra := *declared
	extra.Grants = append(extra.Grants, rights.Grant{Scope: scopeResourceGroup, Role: "Key Vault Secrets Officer"})
	(&fakeRunnerCloud{record: string(extra.JSON())}).install(t)
	if _, out, err = runBootstrapRun(t, setupFile); err != nil || !strings.Contains(out, "Key Vault Secrets Officer on resourceGroup, which v0.1.0-rc.8 does not use") || !strings.Contains(out, "never deletes a role assignment") {
		t.Fatalf("an unused right is said (%v):\n%s", err, out)
	}
	// The runner is the release the setup names, and no other.
	version.Version = "v0.1.0-rc.9"
	if applied, _, err := runBootstrapRun(t, setupFile); err == nil || len(applied) != 0 || !strings.Contains(err.Error(), "the setup names v0.1.0-rc.8") {
		t.Fatalf("another release ran: %v %v", applied, err)
	}
}
