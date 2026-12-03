package main

import (
	"context"
	"strings"
	"testing"
)

// The Stacks page names the recipe the engine would use on each cloud, and
// its preview lists what that recipe creates.
func TestConsoleNamesTheRecipeOnEveryCloud(t *testing.T) {
	for cloud, want := range map[string]string{
		"aws":   "Amazon ElastiCache for Valkey",
		"gcp":   "Memorystore for Valkey",
		"azure": "Azure Managed Redis",
	} {
		f := &consoleStackFile{Installation: "acme", Targets: map[string]consoleStackTarget{
			"prod": {Name: "prod", Cloud: cloud, Account: "acme-1234", Location: "region-1"},
		}}
		e := consoleStackEntry{Name: "openwork", Version: "1.4.0", Target: "prod", Profile: "production"}
		d := recipeStackEngine{}.Describe(context.Background(), f, e)
		if len(d.Needs) != 2 {
			t.Fatalf("%s: needs %+v", cloud, d.Needs)
		}
		for _, n := range d.Needs {
			if n.Problem != "" || n.Reason == "" || len(n.Overrides) == 0 || len(n.Fixed) == 0 {
				t.Errorf("%s %s: %+v", cloud, n.Role, n)
			}
		}
		if cache := d.Needs[1]; cache.Role != "cache" || !strings.HasPrefix(cache.Summary, want) {
			t.Errorf("%s: the cache is %q, want %s", cloud, cache.Summary, want)
		}
		p, err := recipeStackEngine{}.Plan(context.Background(), f, e)
		if err != nil || len(p.New) == 0 || len(p.Refusals) != 1 {
			t.Errorf("%s: plan %+v, %v", cloud, p, err)
		}
	}
}
