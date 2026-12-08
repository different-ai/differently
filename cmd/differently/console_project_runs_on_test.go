package main

import (
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/platform"
)

// The runs-on line says why in plain words and uses no Kubernetes word
// unless the stack runs on a cluster.
func TestRunsOnWhy(t *testing.T) {
	aws := platform.Stack{Target: "prod", Cloud: "aws"}
	cases := []struct {
		c    platform.Choice
		s    platform.Stack
		want string
	}{
		{platform.Choice{Platform: platform.ECS, Rule: 0}, aws, "Chosen in the setup file (runsOn: ecs)."},
		{platform.Choice{Platform: platform.ECS, Rule: 4}, aws, "Nothing here needs a cluster, so AWS's managed container service runs it"},
		{platform.Choice{Platform: platform.Cluster, Rule: 4}, aws, "Amazon ECS on AWS Fargate is not available in this build yet"},
		{platform.Choice{Platform: platform.Cluster, Rule: 3, Why: "rule 3: this stack can only run on Kubernetes: a DaemonSet"}, aws, "This stack can only run on Kubernetes: a DaemonSet."},
	}
	for _, tc := range cases {
		got := runsOnWhy(tc.c, tc.s)
		if !strings.HasPrefix(got, tc.want) {
			t.Errorf("runsOnWhy(%+v) = %q, want prefix %q", tc.c, got, tc.want)
		}
		if tc.c.Platform != platform.Cluster && strings.Contains(strings.ToLower(got), "kube") {
			t.Errorf("%q names Kubernetes off a cluster", got)
		}
	}
}

// A runsOn this build cannot deploy is shown as refused, with the next
// step, never as where the stack runs.
func TestRunsOnRefused(t *testing.T) {
	s := platform.Stack{Target: "prod", Cloud: "aws", RunsOn: platform.ECS}
	onlyCluster := func(n platform.Name) bool { return n == platform.Cluster }
	r := runsOnOf(platform.Choice{Platform: platform.ECS, Rule: 0, Why: "runsOn"}, s, onlyCluster)
	if !r.Refused || r.Refusal == "" || r.Kubernetes {
		t.Fatalf("not refused: %+v", r)
	}
	if strings.Contains(r.Title, "ECS") || !strings.Contains(r.Why, "Remove runsOn") {
		t.Errorf("title %q, why %q", r.Title, r.Why)
	}
	if ok := runsOnOf(platform.Choice{Platform: platform.Cluster, Rule: 4}, platform.Stack{Target: "prod", Cloud: "aws"}, onlyCluster); ok.Refused {
		t.Errorf("cluster refused: %+v", ok)
	}
}

// A platform the rules chose and this build cannot deploy gives the rule's
// reason, never "the setup file asks for".
func TestRunsOnRefusedByRule(t *testing.T) {
	s := platform.Stack{Target: "prod", Cloud: "aws"}
	none := func(platform.Name) bool { return false }
	r := runsOnOf(platform.Choice{Platform: platform.Cluster, Rule: 3, Why: "rule 3: this stack can only run on Kubernetes: a DaemonSet"}, s, none)
	if !r.Refused || strings.Contains(r.Why, "setup file asks") || !strings.HasPrefix(r.Why, "This stack can only run on Kubernetes: a DaemonSet.") || !strings.Contains(r.Why, "Write runsOn") {
		t.Errorf("rule 3 refusal: %+v", r)
	}
}
