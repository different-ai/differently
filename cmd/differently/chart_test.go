package main

import (
	"bytes"
	"encoding/json"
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

// The example runs on every platform, and the runner, which no Ingress
// reaches, gets the note about readiness on ECS.
func TestChartCheckSaysTheExampleRunsEverywhere(t *testing.T) {
	needHelm(t)
	out, err := runChartCheck(t, "../../examples/stacks/notes")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{
		"The chart meets the contract.\n\nWhere it can run (https://different-ai.github.io/differently/docs/stacks/platforms/):",
		"  cluster          can run",
		"  ecs              can run\n     note: Deployment check-runner, container runner: no Ingress reaches it",
		"  cloud-run        can run",
		"  container-apps   can run",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// A chart only a cluster can run meets the contract all the same, and the
// report names what keeps it off each container service, in the text and
// in the JSON.
func TestChartCheckSaysWhereTheChartCanRun(t *testing.T) {
	needHelm(t)
	dir := filepath.Join(t.TempDir(), "notes")
	if err := os.CopyFS(dir, os.DirFS("../../examples/stacks/notes")); err != nil {
		t.Fatal(err)
	}
	web := filepath.Join(dir, "templates", "web.yaml")
	b, err := os.ReadFile(web)
	if err != nil {
		t.Fatal(err)
	}
	// The web service calls itself by a host and port with no scheme.
	changed := strings.Replace(string(b), "            - name: PUBLIC_URL\n", "            - name: SELF\n              value: {{ include \"notes.name\" . }}-web:80\n            - name: PUBLIC_URL\n", 1)
	if changed == string(b) {
		t.Fatal("the example's web service has no PUBLIC_URL to put a value before")
	}
	if err := os.WriteFile(web, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	// And the chart ships a NetworkPolicy of its own.
	policy := "apiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata:\n  name: {{ .Release.Name }}-deny\nspec:\n  podSelector: {}\n"
	if err := os.WriteFile(filepath.Join(dir, "templates", "policy.yaml"), []byte(policy), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runChartCheck(t, dir)
	if err != nil {
		t.Fatalf("a chart only a cluster can run still meets the contract: %v\n%s", err, out)
	}
	for _, want := range []string{
		"  cluster          can run",
		"  ecs              cannot run\n     - NetworkPolicy check-deny: a NetworkPolicy the chart ships itself",
		"  cloud-run        cannot run\n",
		`     - Deployment check-web, container web, env SELF: "check-web:80" names Service check-web in a form Cloud Run cannot rewrite`,
		"  container-apps   cannot run\n     - NetworkPolicy check-deny",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	old := flagOutput
	t.Cleanup(func() { flagOutput = old })
	var buf bytes.Buffer
	cmd := chartCmd()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"check", dir})
	flagOutput = "json"
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Met       bool `json:"met"`
		Platforms []struct {
			Platform string   `json:"platform"`
			Runs     bool     `json:"runs"`
			Reasons  []string `json:"reasons"`
		} `json:"platforms"`
	}
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil {
		t.Fatalf("%v\n%s", err, buf.String())
	}
	runs := map[string]bool{}
	for _, p := range report.Platforms {
		runs[p.Platform] = p.Runs
	}
	if !report.Met || len(report.Platforms) != 4 || !runs["cluster"] || runs["ecs"] || runs["cloud-run"] || runs["container-apps"] {
		t.Errorf("json: met %v, platforms %+v", report.Met, report.Platforms)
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
