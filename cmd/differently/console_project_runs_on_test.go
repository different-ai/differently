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
		{platform.Choice{Platform: platform.ECS, Rule: 0}, aws, "Chosen under Customize (runsOn: ecs)."},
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
