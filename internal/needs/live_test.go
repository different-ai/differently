package needs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLive runs the engine against a real cloud account with the installed
// tools. It is skipped unless DIFFERENTLY_NEEDS_LIVE=1.
//
// By default it only previews: it reads the account, creates nothing and
// costs nothing. With DIFFERENTLY_NEEDS_LIVE_APPLY=1 it creates the state
// bucket and the database, which is billed until it is destroyed; the test
// prints the command that destroys it.
//
//	DIFFERENTLY_NEEDS_LIVE=1 \
//	DIFFERENTLY_NEEDS_LIVE_ACCOUNT=123456789012 \
//	DIFFERENTLY_NEEDS_LIVE_REGION=eu-west-1 \
//	DIFFERENTLY_NEEDS_LIVE_VPC=vpc-… \
//	DIFFERENTLY_NEEDS_LIVE_SUBNETS=subnet-…,subnet-… \
//	DIFFERENTLY_NEEDS_LIVE_SECURITY_GROUPS=sg-…,sg-… \
//	go test ./internal/needs -run TestLive -v -count=1 -timeout 60m
//
// Another need or cloud: DIFFERENTLY_NEEDS_LIVE_NEED (mysql, postgres or
// redis; default mysql) and DIFFERENTLY_NEEDS_LIVE_CLOUD (aws, gcp or azure;
// default aws). ACCOUNT is then the Google Cloud project or the Azure
// subscription, VPC the network's name or the virtual network's ID, and
// SUBNETS the subnet the private endpoints go in. Azure also takes
// DIFFERENTLY_NEEDS_LIVE_RESOURCE_GROUP and, optionally, _TENANT.
//
// Optional: DIFFERENTLY_NEEDS_LIVE_PROFILE (an AWS CLI profile),
// DIFFERENTLY_NEEDS_LIVE_SIZE (evaluation, small or production; default
// evaluation, which has no deletion protection and no final snapshot),
// DIFFERENTLY_TERRAFORM (tofu or terraform), DIFFERENTLY_NEEDS_LIVE_DIR.
func TestLive(t *testing.T) {
	if os.Getenv("DIFFERENTLY_NEEDS_LIVE") == "" {
		t.Skip("set DIFFERENTLY_NEEDS_LIVE=1 and the account's values to run against a cloud account")
	}
	env := func(name string) string { return os.Getenv("DIFFERENTLY_NEEDS_LIVE_" + name) }
	profile := env("SIZE")
	if profile == "" {
		profile = ProfileEvaluation
	}
	dir := env("DIR")
	if dir == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			t.Fatal(err)
		}
		dir = filepath.Join(cache, "differently-needs-live")
	}
	cloud, need := env("CLOUD"), env("NEED")
	if cloud == "" {
		cloud = "aws"
	}
	if need == "" {
		need = "mysql"
	}
	list := func(name string) []string {
		if env(name) == "" {
			return nil
		}
		return strings.Split(env(name), ",")
	}
	req := Request{
		Installation: "live",
		Stack:        "needs-test",
		StackVersion: "0.0.1",
		Profile:      profile,
		Target:       Target{Name: "live", Cloud: cloud, Account: env("ACCOUNT"), Location: env("REGION"), Tenant: env("TENANT"), ResourceGroup: env("RESOURCE_GROUP"), CLIProfile: env("PROFILE")},
		Network:      Network{ID: env("VPC"), PrivateSubnets: list("SUBNETS"), ClientSecurityGroups: list("SECURITY_GROUPS")},
		// Managed even in evaluation, which would otherwise use the chart's own.
		Needs: map[string]Need{"database": {Type: need, Provider: ProviderManaged}},
	}
	e := &Engine{CacheDir: dir, Tool: os.Getenv("DIFFERENTLY_TERRAFORM"), Progress: os.Stderr}
	ctx := context.Background()
	apply := env("APPLY") != ""

	res, err := e.Resolve(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %s", need, res.Needs[0].Summary)

	plan, err := e.Plan(ctx, req, PlanOptions{CreateState: apply})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s, files in %s", plan.Tool, plan.Dir)
	if plan.NewStateBucket != "" {
		t.Logf("preview only: the state bucket %s does not exist and was not created", plan.NewStateBucket)
	}
	for _, c := range plan.Changes {
		t.Logf("  %s", c.Text())
	}
	for _, line := range plan.Irreversible {
		t.Logf("  cannot be undone: %s", line)
	}
	if !apply {
		return
	}
	t.Logf("to remove it all afterwards: %s -chdir=%s destroy -var differently_tool=%s", plan.Tool.Name, plan.Dir, plan.Tool.Name)
	if err := e.Apply(ctx, req, plan); err != nil {
		t.Fatal(err)
	}
	out, err := e.Outputs(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("connection: %+v", out["database"])
	again, err := e.Plan(ctx, req, PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !again.Empty() {
		t.Errorf("a second plan is not empty: %+v", again.Changes)
	}
}
