package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runChartCheck(t *testing.T, args ...string) (string, error) {
	t.Helper()
	old := flagOutput
	flagOutput = "table"
	t.Cleanup(func() { flagOutput = old })
	var out bytes.Buffer
	cmd := chartCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetArgs(append([]string{"check"}, args...))
	err := cmd.Execute()
	return out.String(), err
}

func needHelm(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("DIFFERENTLY_TEST_HELM_REQUIRED") != "" {
			t.Fatal("helm is required and not installed")
		}
		t.Skip("helm is not installed")
	}
}

func TestChartCheckPrintsTheSixItems(t *testing.T) {
	needHelm(t)
	out, err := runChartCheck(t, "../../examples/stacks/notes")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{
		"notes 1.4.2 (application 1.4.2)",
		"Rendered with profile evaluation; profile evaluation and parts runner; profile production; profile production and parts runner; profile small; profile small and parts runner",
		"1  Secrets come from an existing Secret              met: 5 keys read from 2 Secrets, each named in a chart value",
		"2  A bundled database or cache can be switched off   met: 1 bundled need switched off",
		"     note: database: the chart's own copy is StatefulSet check-mysql, left out when mysql.enabled is false",
		"3  The migration runs before the upgrade             met: Job check-migrate (pre-install, pre-upgrade)",
		"5  Images are pinned                                 met: 1 image, all by digest",
		"The chart meets the contract.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// A chart with no description still gets a report, and the command fails.
func TestChartCheckFailsWhenAnItemIsNotMet(t *testing.T) {
	needHelm(t)
	dir := t.TempDir()
	src := "../../examples/stacks/notes"
	for _, name := range []string{"Chart.yaml", "values.yaml", "templates/_helpers.tpl", "templates/web.yaml", "templates/secret.yaml"} {
		b, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runChartCheck(t, dir)
	if !errors.Is(err, errChartNotMet) {
		t.Fatalf("err = %v\n%s", err, out)
	}
	for _, want := range []string{
		"1  Secrets come from an existing Secret              not checked: needs the description",
		"     note: with its default values the chart renders Secret check-secret with 3 keys",
		"6  The description file says the rest                not met",
		"     - there is no stack.yaml beside Chart.yaml",
		"4 of 6 items are not met or could not be checked.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestChartCheckSaysWhenHelmIsMissing(t *testing.T) {
	old := toolLook
	t.Cleanup(func() { toolLook = old })
	toolLook = func(string) (string, error) { return "", errors.New("missing") }
	_, err := runChartCheck(t, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "helm is not installed") {
		t.Fatalf("err = %v", err)
	}
}
