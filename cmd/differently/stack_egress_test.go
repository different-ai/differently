package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
)

func TestStackEgressThroughDiffAndApply(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	var live map[string]any
	var writes []string
	read, exec := toolRun, runInstallCommand
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		if name == "kubectl" && slices.Contains(args, "networkpolicy") {
			if live == nil {
				return "", nil
			}
			b, err := json.Marshal(live)
			return string(b), err
		}
		return read(ctx, name, args...)
	}
	runInstallCommand = func(ctx context.Context, input []byte, name string, args ...string) ([]byte, error) {
		if name == "kubectl" && (slices.Contains(args, "create") || slices.Contains(args, "replace")) {
			var obj map[string]any
			if err := json.Unmarshal(input, &obj); err != nil {
				return nil, err
			}
			if obj["kind"] == "NetworkPolicy" {
				meta := obj["metadata"].(map[string]any)
				if live != nil && meta["resourceVersion"] != live["metadata"].(map[string]any)["resourceVersion"] {
					return nil, errors.New("resource version conflict")
				}
				meta["resourceVersion"] = fmt.Sprint(len(writes) + 1)
				live = obj
				writes = append(writes, strings.Join(args, " "))
				return nil, nil
			}
		}
		return exec(ctx, input, name, args...)
	}
	chartDir := notesChart(t)
	cfg := func(policy string) string { return setup(t, stackFile(chartDir, evaluation+policy)) }
	egress := "    egress:\n      scope: namespace\n      allow:\n        - {cidr: 192.0.2.4/32, port: 443}\n        - {namespace: kube-system, podLabels: {k8s-app: kube-dns}, port: 53, protocol: UDP}\n"
	file := cfg(egress)
	if got := mustCLI(t, "diff", "-f", file); !strings.Contains(got, "192.0.2.4/32") || len(writes) != 0 {
		t.Fatalf("diff: %s, writes %v", got, writes)
	}
	mustCLI(t, "apply", "-f", file)
	if live == nil || len(writes) != 1 || !strings.Contains(writes[0], "create") {
		t.Fatalf("policy not created: %v", writes)
	}
	before := f.upgrades
	mustCLI(t, "apply", "-f", file)
	if len(writes) != 1 || f.upgrades != before {
		t.Fatal("unchanged policy or chart was reapplied")
	}
	deny := cfg("    egress: {scope: namespace, allow: []}\n")
	mustCLI(t, "apply", "-f", deny)
	if len(writes) != 2 || !strings.Contains(writes[1], "replace") || live["spec"].(map[string]any)["egress"] != nil || f.upgrades != before {
		t.Fatal("policy-only change did not deny outbound traffic independently")
	}
	mustCLI(t, "apply", "-f", cfg(""))
	if len(writes) != 2 {
		t.Fatal("omitting the policy changed it")
	}
	live["metadata"].(map[string]any)["labels"] = map[string]any{}
	got, _, err := runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(got, "owned") || len(writes) != 2 {
		t.Fatalf("foreign policy touched: %s %v", got, err)
	}
}

func TestStackEgressRejectsAmbiguousRules(t *testing.T) {
	tests := []chart.StackEgress{
		{},
		{Scope: "pods"},
		{Scope: "namespace", PodLabels: map[string]string{"role": "api"}},
		{Scope: "namespace", Allow: []chart.EgressDestination{{CIDR: "0.0.0.1/0", Port: 443}}},
		{Scope: "namespace", Allow: []chart.EgressDestination{{CIDR: "192.0.2.0/24", Namespace: "apps", Port: 443}}},
		{Scope: "namespace", Allow: []chart.EgressDestination{{Namespace: "*", Port: 443}}},
		{Scope: "namespace", Allow: []chart.EgressDestination{{Namespace: "apps", Protocol: "HTTP", Port: 443}}},
		{Scope: "namespace", Allow: []chart.EgressDestination{{Namespace: "apps", Port: 65536}}},
	}
	for _, e := range tests {
		if _, _, err := egressSpec(&e); err == nil {
			t.Errorf("accepted invalid egress %+v", e)
		}
	}
}
