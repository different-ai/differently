package main

import (
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/platform"
)

// sandboxesWork is a stack with a sandboxes need, as readSandboxes reads it
// for a platform.
func sandboxesWork(on stackPlatform, url string) *stackWork {
	return &stackWork{name: "notes", platform: on, dep: &chart.Deployment{Secret: "notes",
		Needs: []chart.NeedUse{{Name: "sandboxes", How: chart.Provided, Settings: chart.StackNeed{URL: url}}}}}
}

// A stack on a container service has no cluster beside it for OpenSandbox:
// diff says which of the installation's pools its sandboxes are placed in,
// and with none the refusal names what serves a stack there. The address
// the application reaches the installation at is checked for where it runs.
func TestASandboxesNeedOffAClusterSaysWhichPoolsServeIt(t *testing.T) {
	ecs := newFakePlatform(platform.ECS)
	c := realServer(t)
	srv := &stackServer{c: c, pools: map[string]string{"daytona": "daytona"}}
	sb, err := readSandboxes(t.Context(), srv, sandboxesWork(ecs, "https://differently.acme.com"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if words := sb.words("sandboxes"); !strings.Contains(words, "placed by the installation's policy in one of its pools: daytona (daytona, registered by this apply), local (devhost)") {
		t.Errorf("words: %s", words)
	}

	_, err = readSandboxes(t.Context(), srv, sandboxesWork(ecs, c.BaseURL), nil, nil)
	if err == nil || !strings.Contains(err.Error(), "which the application on Amazon ECS on AWS Fargate cannot open") {
		t.Errorf("a loopback address on ECS: %v", err)
	}

	c = realServerWith(t, func(cfg *config.Config) { cfg.Pools = nil })
	_, err = readSandboxes(t.Context(), &stackServer{c: c}, sandboxesWork(ecs, "https://differently.acme.com"), nil, nil)
	for _, want := range []string{"this installation has no pool", "runs on Amazon ECS on AWS Fargate, with no cluster beside it for OpenSandbox", "Daytona or Freestyle", "devhost", "remote", "runtime.openSandbox"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("no pool on ECS lacks %q: %v", want, err)
		}
	}
	// On a cluster the refusal still points at OpenSandbox on it.
	_, err = readSandboxes(t.Context(), &stackServer{c: c}, sandboxesWork(clusterPlatform{}, "https://differently.acme.com"), nil, nil)
	if err == nil || !strings.Contains(err.Error(), "installs OpenSandbox on a target's cluster") {
		t.Errorf("no pool on a cluster: %v", err)
	}
}
