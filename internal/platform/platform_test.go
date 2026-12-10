package platform

import (
	"strings"
	"testing"
)

func builtOnly(names ...Name) func(Name) bool {
	return func(n Name) bool {
		if n == Cluster {
			return true
		}
		for _, b := range names {
			if b == n {
				return true
			}
		}
		return false
	}
}

func TestParse(t *testing.T) {
	for _, n := range All {
		if got, err := Parse(string(n)); err != nil || got != n {
			t.Errorf("Parse(%s) = %v, %v", n, got, err)
		}
	}
	if _, err := Parse("lambda"); err == nil || !strings.Contains(err.Error(), "cluster, ecs, cloud-run, container-apps") {
		t.Errorf("err = %v", err)
	}
	for cloud, want := range map[string]Name{"aws": ECS, "gcp": CloudRun, "azure": ContainerApps, "kind": ""} {
		if got := Service(cloud); got != want {
			t.Errorf("Service(%s) = %q, want %q", cloud, got, want)
		}
	}
}

// The rules in order, and which one chose. While no container service is
// built, every stack without runsOn stays on its target's cluster.
func TestChooseAppliesTheRulesInOrder(t *testing.T) {
	stacks := map[string]Stack{
		"app":    {Target: "prod", Cloud: "aws"},
		"other":  {Target: "prod", Cloud: "aws"},
		"lab":    {Context: "kind-lab"},
		"gcp":    {Target: "g", Cloud: "gcp"},
		"pinned": {Target: "prod", Cloud: "aws", RunsOn: ECS},
	}
	for _, tc := range []struct {
		name     string
		stack    string
		facts    func(*Facts)
		platform Name
		rule     int
		says     string
	}{
		{"runsOn", "pinned", nil, ECS, 0, "runsOn"},
		{"a context", "lab", nil, Cluster, 1, "rule 1: the stack names the kubectl context kind-lab"},
		{"OpenSandbox", "app", func(f *Facts) { f.OpenSandbox = true; f.Built = builtOnly(ECS) }, Cluster, 2, "rule 2: the installation runs OpenSandbox"},
		{"another stack on the cluster", "app", func(f *Facts) {
			f.Stacks = copyWith(stacks, "other", Stack{Target: "prod", Cloud: "aws", RunsOn: Cluster})
			f.Built = builtOnly(ECS)
		}, Cluster, 3, "rule 3: stack other on target prod says runsOn: cluster"},
		{"its own chart", "app", func(f *Facts) {
			f.Built = builtOnly(ECS)
			f.ClusterOnly = func(s string) string {
				if s == "app" {
					return "StatefulSet db"
				}
				return ""
			}
		}, Cluster, 3, "rule 3: this stack can only run on Kubernetes: StatefulSet db"},
		{"another chart", "app", func(f *Facts) {
			f.Built = builtOnly(ECS)
			f.ClusterOnly = func(s string) string {
				if s == "other" {
					return "CustomResourceDefinition widgets.example.com"
				}
				return ""
			}
		}, Cluster, 3, "rule 3: stack other on target prod can only run on Kubernetes: CustomResourceDefinition widgets.example.com"},
		{"the container service", "app", func(f *Facts) { f.Built = builtOnly(ECS) }, ECS, 4, "rule 4: no earlier rule puts target prod's stacks on a cluster, so they run on AWS's container service"},
		{"not built yet", "gcp", nil, Cluster, 4, "rule 4 would choose cloud-run, Google Cloud Run, which is not built yet: the target's cluster, as before"},
		{"the target has a cluster", "app", func(f *Facts) {
			f.Built = builtOnly(ECS)
			f.HasCluster = func(target string) (bool, string) {
				return target == "prod", "has EKS cluster differently in us-east-1"
			}
		}, Cluster, 3, "rule 3: target prod has EKS cluster differently in us-east-1, so its stacks stay on it; runsOn: ecs moves this one"},
		{"no cluster there", "app", func(f *Facts) {
			f.Built = builtOnly(ECS)
			f.HasCluster = func(string) (bool, string) { return false, "" }
		}, ECS, 4, "rule 4: no earlier rule puts target prod's stacks on a cluster"},
		{"runsOn moves it off a cluster", "pinned", func(f *Facts) {
			f.Built = builtOnly(ECS)
			f.HasCluster = func(string) (bool, string) { return true, "EKS cluster differently" }
		}, ECS, 0, "runsOn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := Facts{Stacks: stacks, Built: builtOnly()}
			asked := false
			f.ClusterOnly = func(string) string { asked = true; return "" }
			if tc.facts != nil {
				tc.facts(&f)
			}
			c := Choose(tc.stack, f)
			if c.Platform != tc.platform || c.Rule != tc.rule || !strings.Contains(c.Why, tc.says) {
				t.Errorf("got %+v, want %s by rule %d saying %q", c, tc.platform, tc.rule, tc.says)
			}
			if tc.name == "not built yet" && asked {
				t.Error("a chart was read for a choice it could not change")
			}
			if tc.name == "the target has a cluster" && asked {
				t.Error("a chart was read for a stack its target's cluster already holds")
			}
		})
	}
}

// Building a container service never moves a stack that runs on a cluster
// today: whether the target has one is asked only when rule 4 would choose
// a built service, after the cheaper rules.
func TestHasClusterIsAskedOnlyWhenItCouldChangeTheChoice(t *testing.T) {
	stacks := map[string]Stack{"app": {Target: "prod", Cloud: "aws"}, "lab": {Context: "kind"}, "g": {Target: "g", Cloud: "gcp"}}
	asked := 0
	f := Facts{Stacks: stacks, Built: builtOnly(), HasCluster: func(string) (bool, string) { asked++; return true, "" }}
	for _, name := range []string{"app", "lab", "g"} {
		Choose(name, f)
	}
	f.OpenSandbox, f.Built = true, builtOnly(ECS)
	Choose("app", f)
	if asked != 0 {
		t.Errorf("HasCluster was asked %d times for choices it could not change", asked)
	}
}

// What cloud apply creates in a target: a cluster only when a rule needs
// one with none assumed.
func TestTargetNeed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stacks map[string]Stack
		facts  func(*Facts)
		need   bool
		says   string
	}{
		{"OpenSandbox", nil, func(f *Facts) { f.OpenSandbox = true }, true, "rule 2: the installation runs OpenSandbox"},
		{"the service is not built", map[string]Stack{"app": {Target: "prod", Cloud: "aws"}}, func(f *Facts) { f.Built = builtOnly() }, true,
			"Amazon ECS on AWS Fargate, AWS's container service, is not built yet, so its stacks run on the target's cluster, as before"},
		{"no stack yet, service not built", nil, func(f *Facts) { f.Built = builtOnly() }, true, "is not built yet"},
		{"no stack", nil, nil, false, "no stack names target prod, and nothing else needs a cluster there"},
		{"every stack on ECS", map[string]Stack{"a": {Target: "prod", Cloud: "aws"}, "b": {Target: "prod", Cloud: "aws", RunsOn: ECS}}, nil, false,
			"its stacks (a, b) run on Amazon ECS on AWS Fargate, and no rule needs a cluster"},
		{"runsOn: cluster", map[string]Stack{"a": {Target: "prod", Cloud: "aws"}, "b": {Target: "prod", Cloud: "aws", RunsOn: Cluster}}, nil, true,
			"stack a runs on the cluster (rule 3: stack b on target prod says runsOn: cluster)"},
		{"a chart only Kubernetes runs", map[string]Stack{"a": {Target: "prod", Cloud: "aws"}}, func(f *Facts) {
			f.ClusterOnly = func(string) string { return "StatefulSet db" }
		}, true, "stack a runs on the cluster (rule 3: this stack can only run on Kubernetes: StatefulSet db)"},
		{"a stack on a context elsewhere", map[string]Stack{"lab": {Target: "prod", Cloud: "aws", Context: "kind"}}, nil, false, "no stack names target prod"},
		{"another target's stack", map[string]Stack{"x": {Target: "other", Cloud: "aws", RunsOn: Cluster}}, nil, false, "no stack names target prod"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := Facts{Stacks: tc.stacks, Built: builtOnly(ECS)}
			f.HasCluster = func(string) (bool, string) {
				t.Error("TargetNeed asked whether a cluster is there")
				return true, ""
			}
			if tc.facts != nil {
				tc.facts(&f)
			}
			need, why := TargetNeed("prod", "aws", f)
			if need != tc.need || !strings.Contains(why, tc.says) {
				t.Errorf("TargetNeed = %v, %q; want %v saying %q", need, why, tc.need, tc.says)
			}
		})
	}
}

func copyWith(m map[string]Stack, k string, v Stack) map[string]Stack {
	out := map[string]Stack{}
	for name, s := range m {
		out[name] = s
	}
	out[k] = v
	return out
}

func TestProblemAndRefusal(t *testing.T) {
	for _, tc := range []struct {
		stack Stack
		says  string
	}{
		{Stack{Target: "prod", Cloud: "aws", RunsOn: ECS}, ""},
		{Stack{Target: "prod", Cloud: "aws", RunsOn: Cluster}, ""},
		{Stack{Target: "prod", Cloud: "aws", RunsOn: CloudRun}, "runsOn: cloud-run is Google Cloud's container service and target prod is on AWS: cluster or ecs"},
		{Stack{Context: "kind-lab", RunsOn: ContainerApps}, "the stack names no target, only the kubectl context kind-lab"},
		{Stack{Target: "prod", Cloud: "gcp", Context: "gke", RunsOn: CloudRun}, "runsOn: cloud-run runs no kubectl context"},
	} {
		if got := Problem(tc.stack); (tc.says == "") != (got == "") || !strings.Contains(got, tc.says) {
			t.Errorf("%+v: %q, want %q", tc.stack, got, tc.says)
		}
	}
	if got := Refusal(Choice{Platform: ECS}, builtOnly()); !strings.Contains(got, "runsOn: ecs, Amazon ECS on AWS Fargate, is not built yet") || !strings.Contains(got, Design) {
		t.Errorf("refusal = %q", got)
	}
	if got := Refusal(Choice{Platform: ECS}, builtOnly(ECS)); got != "" {
		t.Errorf("a built platform was refused: %q", got)
	}
}
