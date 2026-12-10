package main

import (
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
)

func reviewLines(t *testing.T, p consoleStackPlan) map[string]consoleReviewLine {
	t.Helper()
	if p.Review == nil {
		t.Fatalf("no review: %+v", p)
	}
	out := map[string]consoleReviewLine{}
	for _, l := range p.Review.Answer {
		out[l.ID] = l
	}
	return out
}

// settingKeys are the chart values a review puts in its settings, each as
// many times as it is there.
func settingKeys(r *consoleStackReview) map[string]int {
	out := map[string]int{}
	for _, g := range r.Settings {
		for _, s := range g.Items {
			out[s.Key]++
		}
	}
	return out
}

func groupOf(r *consoleStackReview, key string) string {
	for _, g := range r.Settings {
		for _, s := range g.Items {
			if s.Key == key {
				return g.Title
			}
		}
	}
	return ""
}

// The review leads with what applying does, in a few plain lines: what it
// deploys, where it runs, what it creates or changes. Every chart value
// diff prints is in the settings once, grouped by where it comes from;
// every other line is said by the answer, shown with the images, or said in
// words under details. No chart value or Kubernetes word is in the answer.
func TestTheReviewLeadsWithItsAnswer(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t, "lab")
	c, base, _ := stackConsole(t, stackFile(notesChart(t), evaluation), nil)

	p := consoleReview(t, c, base, "notes")
	lines := reviewLines(t, p)
	if l := lines["deploys"]; l.Text != "notes 1.4.2, a first install" || l.Why != "The evaluation profile, for trying it out." {
		t.Errorf("deploys = %+v", l)
	}
	if l := lines["runs"]; l.Text != "Your Kubernetes cluster" || !strings.Contains(l.Why, "kubectl context lab") {
		t.Errorf("runs = %+v", l)
	}
	if l := lines["changes"]; l.Title != "What it creates" || l.Text != "The application, with MySQL 8.4 in a container in its cluster, for trying it out, with no backups" ||
		l.Why != "Nothing of it exists yet, so nothing is replaced." || l.Warn {
		t.Errorf("creates = %+v", l)
	}
	if l, ok := lines["cost"]; ok {
		t.Errorf("a cost without a managed service: %+v", l)
	}
	for _, l := range p.Review.Answer {
		if strings.Contains(l.Text+l.Why, "values.") || strings.Contains(l.Text+l.Why, "Secret") || strings.Contains(l.Text+l.Why, "namespace") {
			t.Errorf("the answer says %+v", l)
		}
	}
	if p.Review.Apply != "Apply installs notes 1.4.2 as reviewed here, and nothing else in the setup file." || p.Review.SettingsTitle != "Settings it sets" {
		t.Errorf("apply %q, settings %q", p.Review.Apply, p.Review.SettingsTitle)
	}

	// Every chart value diff printed, once, by where it comes from.
	keys := settingKeys(p.Review)
	printed := 0
	for _, line := range strings.Split(p.Raw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "values.") {
			continue
		}
		printed++
		key, _, _ := strings.Cut(line, " = ")
		if keys[key] != 1 {
			t.Errorf("%s is in the settings %d times", key, keys[key])
		}
	}
	if printed == 0 || printed != len(keys) {
		t.Errorf("diff printed %d chart values, the settings have %d", printed, len(keys))
	}
	for key, want := range map[string]string{
		"values.publicUrl":             "From its public address",
		"values.ingress.enabled":       "Set by the chart's description",
		"values.secret.existingSecret": "Set by Differently to connect it",
		"values.mysql.enabled":         "Set by Differently to connect it",
	} {
		if got := groupOf(p.Review, key); got != want {
			t.Errorf("%s is under %q, want %q", key, got, want)
		}
	}
	// The rest of what diff printed: the keys, said in words.
	if also := strings.Join(p.Review.Also, "\n"); !strings.Contains(also, "3 secret keys: 2 generated once and kept, 1 from a need's connection") || strings.Contains(also, "values.") {
		t.Errorf("also = %q", p.Review.Also)
	}

	// An update says what it changes, and that it needs no downtime.
	if code, text := postStack(t, c, base+"/local/stacks/apply", change{"stack": "notes", "plan": p.ID}, nil); code != 200 {
		t.Fatalf("apply: %d %s", code, text)
	}
	if run := waitRunOf(t, c, base, "notes"); run.State != "done" {
		t.Fatalf("apply: %s %+v", run.State, run.Stopped)
	}
	st, _ := getStacks(t, c, base)
	if code, text, _ := setStack(t, c, base, "notes", st, []string{"inputs", "address"}, "notes.example.com"); code != 200 {
		t.Fatalf("set address: %d %s", code, text)
	}
	p = consoleReview(t, c, base, "notes")
	lines = reviewLines(t, p)
	if l := lines["deploys"]; l.Text != "notes 1.4.2, as it runs now" {
		t.Errorf("deploys after the address changed = %+v", l)
	}
	if l := lines["changes"]; l.Title != "What it changes" || !strings.HasSuffix(l.Text, "settings") || l.Why != "It needs no downtime." {
		t.Errorf("changes = %+v", l)
	}
	if g := groupOf(p.Review, "values.publicUrl"); g != "From its public address" || p.Review.SettingsTitle != "Settings it changes" {
		t.Errorf("publicUrl under %q, settings %q", g, p.Review.SettingsTitle)
	}
	for _, g := range p.Review.Settings {
		for _, s := range g.Items {
			if s.Key == "values.publicUrl" && s.Value != "https://notes.acme.com → https://notes.example.com" {
				t.Errorf("publicUrl = %+v", s)
			}
		}
	}
}

// A blocked stack has no answer: the refusal is the review.
func TestABlockedStackHasNoAnswer(t *testing.T) {
	needHelm(t)
	newFakeCluster(t, "lab")
	c, base, _ := stackConsole(t, stackFile(notesChart(t), "    profile: evaluation\n"), nil)
	if p := consoleReview(t, c, base, "notes"); p.Review != nil || len(p.Refusals) != 1 {
		t.Errorf("a blocked stack: review %+v, refusals %+v", p.Review, p.Refusals)
	}
}

// A chart value's key is said in words, with the short forms people write
// in capitals.
func TestChartValueLabels(t *testing.T) {
	for key, want := range map[string]string{
		"config.public.corsOrigins":          "Public: CORS origins",
		"config.tenancy.allowPublicSignup":   "Tenancy: allow public signup",
		"config.public.mcpResourceUrl":       "Public: MCP resource URL",
		"fullnameOverride":                   "Fullname override",
		"config.provisioner.mode":            "Provisioner: mode",
		"secret.existingSecret":              "Secret: existing secret",
		"runner.differently.url":             "Differently: URL",
		"database_url":                       "Database URL",
		"config.public.betterAuthTrustedIDs": "Public: better auth trusted IDs",
	} {
		if got := chartValueLabel(key); got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
}

// A managed service is named in what a first install creates, and as what
// the cloud bills while it exists.
func TestTheReviewNamesWhatTheCloudBills(t *testing.T) {
	w := &stackWork{
		m:     &manifest.Manifest{Targets: map[string]manifest.Target{"prod": {Cloud: "aws"}}},
		stack: chart.Stack{Target: "prod"},
		dep: &chart.Deployment{Needs: []chart.NeedUse{
			{Name: "database", Type: "mysql", Version: "8.4", How: chart.Managed},
			{Name: "cache", Type: "redis", How: chart.Unused},
		}},
		needs: &stackNeeds{res: needs.Resolution{Needs: []needs.ResolvedNeed{{Role: "database", Provider: "managed", Product: "Amazon RDS for MySQL"}}}},
	}
	if got := reviewCreates(w); got != "The application, with the cloud's own MySQL 8.4 (Amazon RDS for MySQL)" {
		t.Errorf("creates %q", got)
	}
	if got := reviewBilled(w); got != "Amazon RDS for MySQL, billed by AWS while it exists" {
		t.Errorf("billed %q", got)
	}
	w.needs = nil
	if got := reviewBilled(w); got != "" {
		t.Errorf("billed with no managed service: %q", got)
	}
}
