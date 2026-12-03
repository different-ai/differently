package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/prereq"
)

// fakePrograms is a machine with some programs at some versions and a fake
// package manager: an install puts the program there at the version in
// installs, and is recorded.
type fakePrograms struct {
	versions map[string]string
	installs map[string]string
	ran      []string
}

func (f *fakePrograms) LookPath(name string) (string, error) {
	if _, ok := f.versions[name]; !ok {
		return "", errors.New("not found")
	}
	return "/fake/bin/" + name, nil
}

func (f *fakePrograms) Run(_ context.Context, c needs.Command) ([]byte, []byte, error) {
	v, ok := f.versions[c.Name]
	if !ok {
		return nil, nil, errors.New("not found")
	}
	if c.Name == "helm" {
		return []byte("v" + v), nil, nil
	}
	return []byte(fmt.Sprintf(`{"terraform_version":%q}`, v)), nil, nil
}

// useFakeTools gives the CLI a Mac with Homebrew, the programs in versions,
// and an empty config file.
func useFakeTools(t *testing.T, versions map[string]string) *fakePrograms {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv(terraformEnv, "")
	f := &fakePrograms{versions: versions, installs: map[string]string{"tofu": "1.13.0", "terraform": "1.17.3", "helm": "4.3.1"}}
	oldRunner, oldInstaller, oldMachine := toolRunner, toolInstaller, toolMachine
	t.Cleanup(func() { toolRunner, toolInstaller, toolMachine = oldRunner, oldInstaller, oldMachine })
	toolRunner = f
	toolInstaller = func(_ context.Context, m prereq.Method, _ io.Reader, _ io.Writer) error {
		f.ran = append(f.ran, m.Command())
		f.versions[m.Program] = f.installs[m.Program]
		return nil
	}
	toolMachine = func() prereq.Machine {
		return prereq.Machine{OS: "darwin", Has: func(p string) bool { return p == "brew" }}
	}
	return f
}

func TestToolsListsWhatIsInstalledAndHowToInstallTheRest(t *testing.T) {
	useFakeTools(t, map[string]string{"terraform": "1.5.7"})
	out, _, err := runCLI(t, "", "tools")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[warn] terraform at /fake/bin/terraform: Terraform 1.5.7 is older than 1.11.1",
		"brew tap hashicorp/tap",
		"brew install hashicorp/tap/terraform",
		"[--  ] helm is not installed",
		"brew install helm",
		"differently tools install helm",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "tofu") {
		t.Errorf("tofu is not installed and terraform is: nothing to say about it\n%s", out)
	}

	useFakeTools(t, map[string]string{})
	out, _, _ = runCLI(t, "", "tools")
	for _, want := range []string{"neither tofu nor terraform is installed", "brew install opentofu", "brew install hashicorp/tap/terraform"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestToolsJSONAndChoice(t *testing.T) {
	useFakeTools(t, map[string]string{"tofu": "1.13.0", "terraform": "1.17.3", "helm": "3.15.0"})
	out, _, err := runCLI(t, "", "tools", "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	var report toolReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	if report.InUse != "tofu" || report.Terraform != "" || len(report.Tools) != 3 || report.Tools[0].Methods[0].ID != "brew" {
		t.Fatalf("%+v", report)
	}

	if _, _, err := runCLI(t, "", "tools", "use", "terraform"); err != nil {
		t.Fatal(err)
	}
	if got := cliTerraformTool(); got != "terraform" {
		t.Fatalf("the choice was not saved: %q", got)
	}
	out, _, _ = runCLI(t, "", "tools")
	if !strings.Contains(out, "terraform 1.17.3 at /fake/bin/terraform (1.11.1 or later is supported), the one in use (your choice)") {
		t.Fatalf("doctor does not show the choice:\n%s", out)
	}
	// The environment wins over the saved choice.
	t.Setenv(terraformEnv, "tofu")
	if got := cliTerraformTool(); got != "tofu" {
		t.Fatalf("got %q", got)
	}
	t.Setenv(terraformEnv, "")
	if _, _, err := runCLI(t, "", "tools", "use", "pulumi"); err == nil {
		t.Fatal("pulumi was accepted")
	}
	if _, _, err := runCLI(t, "", "tools", "use", "any"); err != nil || cliTerraformTool() != "" {
		t.Fatalf("any: %v %q", err, cliTerraformTool())
	}
}

func TestToolsInstall(t *testing.T) {
	f := useFakeTools(t, map[string]string{})
	// No terminal and no --yes: the command is printed and nothing runs.
	out, _, err := runCLI(t, "", "tools", "install", "terraform")
	if !prereq.IsRefusal(err) || out != "brew tap hashicorp/tap\nbrew install hashicorp/tap/terraform\n" || len(f.ran) != 0 {
		t.Fatalf("err=%v out=%q ran=%v", err, out, f.ran)
	}
	_, errOut, err := runCLI(t, "", "tools", "install", "terraform", "--yes")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.ran) != 1 || f.ran[0] != "brew tap hashicorp/tap\nbrew install hashicorp/tap/terraform" {
		t.Fatalf("ran %v", f.ran)
	}
	if !strings.Contains(errOut, "Terraform 1.17.3 is installed") || cliTerraformTool() != "terraform" {
		t.Fatalf("not checked again or not remembered: %q\n%s", cliTerraformTool(), errOut)
	}
	if _, _, err := runCLI(t, "", "tools", "install", "helm", "--yes", "--method", "winget"); err == nil || !strings.Contains(err.Error(), "choose from brew") {
		t.Fatalf("a method for another platform: %v", err)
	}
	// An install that leaves the program missing is an error.
	f.installs["helm"] = ""
	delete(f.versions, "helm")
	toolInstaller = func(context.Context, prereq.Method, io.Reader, io.Writer) error { return nil }
	if _, _, err := runCLI(t, "", "tools", "install", "helm", "--yes"); !prereq.IsRefusal(err) || !strings.Contains(err.Error(), "still not on the PATH") {
		t.Fatalf("%v", err)
	}
}

func TestRequireTool(t *testing.T) {
	f := useFakeTools(t, map[string]string{})
	run := func(kind string, args ...string) (prereq.Status, string, error) {
		var got prereq.Status
		var runErr error
		t.Cleanup(func() { flagInstallTools = false })
		root := newRoot()
		root.AddCommand(&cobra.Command{Use: "needs-it", RunE: func(cmd *cobra.Command, _ []string) error {
			got, runErr = requireTool(cmd.Context(), cmd, kind, "a stack with a managed need")
			return runErr
		}})
		var errOut strings.Builder
		root.SetOut(io.Discard)
		root.SetErr(&errOut)
		root.SetIn(strings.NewReader(""))
		root.SetArgs(append([]string{"needs-it"}, args...))
		_ = root.Execute()
		return got, errOut.String(), runErr
	}

	// No terminal: refused with the command, nothing installed.
	_, _, err := run(prereq.Helm)
	if !prereq.IsRefusal(err) || !strings.Contains(err.Error(), "brew install helm") || !strings.Contains(err.Error(), "--install-tools") || len(f.ran) != 0 {
		t.Fatalf("%v ran=%v", err, f.ran)
	}
	// The flag installs, checks again and goes on.
	s, shown, err := run(prereq.Helm, "--install-tools")
	if err != nil || s.Program != "helm" || s.Version != "4.3.1" || !strings.Contains(shown, "brew install helm") {
		t.Fatalf("%+v %v\n%s", s, err, shown)
	}
	// Two Terraform tools and nobody to pick: the choice has to be named.
	if _, _, err := run(prereq.Terraform, "--install-tools"); err == nil || !strings.Contains(err.Error(), terraformEnv) {
		t.Fatalf("%v", err)
	}
	t.Setenv(terraformEnv, "tofu")
	s, _, err = run(prereq.Terraform, "--install-tools")
	if err != nil || s.Program != "tofu" {
		t.Fatalf("%+v %v", s, err)
	}
	t.Setenv(terraformEnv, "")
	if got := cliTerraformTool(); got != "tofu" {
		t.Fatalf("the installed tool was not remembered: %q", got)
	}
	// Installed: nothing is printed.
	if s, shown, err := run(prereq.Terraform); err != nil || s.Program != "tofu" || shown != "" {
		t.Fatalf("%+v %v %q", s, err, shown)
	}
}
