package chart

import (
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/platform"
)

func TestEdgeNeedsPlan(t *testing.T) {
	d, err := Parse([]byte(`release: visitor
secret:
  value: existingSecret
  keys:
    COUNTER: {need: counter, field: url}
needs:
  counter: {type: cloudflareWorker}
  greeting: {type: vercelFunction}
values:
  greeting.url: {need: greeting, field: url}
update: {from: ">=1.0.0"}
`))
	if err != nil {
		t.Fatal(err)
	}
	if problems := d.Validate("1.0.0"); len(problems) > 0 {
		t.Fatal(problems)
	}
	var stack Stack
	err = yaml.UnmarshalStrict([]byte(`release: ./visitor
context: lab
needs:
  counter:
    cloudflare:
      accountId: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
      token: env:CLOUDFLARE_API_TOKEN
      source: ./counter.mjs
      compatibilityDate: "2025-04-01"
      durableObject: {binding: COUNTERS, className: Counter}
  greeting:
    vercel: {teamId: team_example, projectId: prj_example, source: ./greeting.js, token: env:VERCEL_TOKEN}
`), &stack)
	if err != nil {
		t.Fatal(err)
	}
	p := d.Plan("visitor", stack, platform.Cluster)
	if len(p.Problems) > 0 || len(p.Needs) != 2 || p.Needs[0].How != "cloudflare" || p.Needs[1].How != "vercel" {
		t.Fatalf("plan: %+v", p)
	}
	n := stack.Needs["counter"]
	n.Cloudflare.Token = "private-value"
	problems := strings.Join(d.Plan("visitor", stack, platform.Cluster).Problems, "\n")
	if !strings.Contains(problems, "token") || strings.Contains(problems, "private-value") {
		t.Fatalf("unsafe token validation: %s", problems)
	}
}

func TestEdgeProviderTokensAreReferencesBeforeConfigCanPrintThem(t *testing.T) {
	for _, provider := range []string{"cloudflare", "vercel"} {
		var n StackNeed
		err := yaml.UnmarshalStrict([]byte(provider+": {token: private-test-value}"), &n)
		if err == nil || !strings.Contains(err.Error(), provider+".token") || strings.Contains(err.Error(), "private-test-value") {
			t.Fatalf("%s token validation: %v", provider, err)
		}
	}
}
