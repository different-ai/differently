package needs

import (
	"context"
	"strings"
	"testing"
)

const planDestroy = `{"resource_changes": [
 {"address": "module.database.module.db_instance.aws_db_instance.this[0]", "mode": "managed", "type": "aws_db_instance", "name": "this",
  "change": {"actions": ["delete"], "before": {"identifier": "acme-prod-openwork-database", "deletion_protection": %s}, "after": null}},
 {"address": "aws_security_group.database", "mode": "managed", "type": "aws_security_group", "name": "database",
  "change": {"actions": ["delete"], "before": {"name": "acme-prod-openwork-database"}, "after": null}}
]}`

// A plan that destroys deletes everything in the state, never creates the
// state bucket, and says what the cloud would refuse to delete as the
// state holds it, whatever the setup file says now.
func TestADestroyPlanReadsProtectionFromTheState(t *testing.T) {
	dir := fake(t, "tofu", "aws")
	e := &Engine{CacheDir: t.TempDir()}
	ctx := context.Background()
	req := request()

	// No bucket: nothing was applied, so there is nothing to destroy and
	// nothing is created.
	plan, err := e.Plan(ctx, req, PlanOptions{Destroy: true})
	if err != nil || !plan.Empty() {
		t.Fatalf("plan without a bucket: %+v, %v", plan, err)
	}
	if log := calls(t, dir); strings.Contains(log, "create-bucket") || strings.Contains(log, "tofu plan") {
		t.Fatalf("a destroy plan with no bucket ran:\n%s", log)
	}
	if _, err := e.Plan(ctx, req, PlanOptions{Destroy: true, CreateState: true}); err == nil {
		t.Fatal("a destroy plan was let create the state bucket")
	}

	put(t, dir, "bucket", "")
	put(t, dir, "plan.json", strings.Replace(planDestroy, "%s", "true", 1))
	plan, err = e.Plan(ctx, req, PlanOptions{Destroy: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(calls(t, dir), " -destroy") {
		t.Errorf("the plan was not asked to destroy:\n%s", calls(t, dir))
	}
	if len(plan.Changes) != 2 || plan.Changes[0].Action != ActionDestroy || !plan.Changes[0].Primary || plan.Changes[0].Role != "database" {
		t.Fatalf("changes %+v", plan.Changes)
	}
	if len(plan.Protected) != 1 || plan.Protected[0] != "needs.database (aws_db_instance acme-prod-openwork-database): deletion protection is on" {
		t.Errorf("protected %q", plan.Protected)
	}
	if strings.Join(plan.Irreversible, " ") != "The database of stack openwork would be deleted." {
		t.Errorf("irreversible %q", plan.Irreversible)
	}

	// Protection off in the state: nothing refuses.
	put(t, dir, "plan.json", strings.Replace(planDestroy, "%s", "false", 1))
	if plan, err = e.Plan(ctx, req, PlanOptions{Destroy: true}); err != nil || len(plan.Protected) != 0 {
		t.Fatalf("protected %q, %v", plan.Protected, err)
	}
}

func TestProtectedBy(t *testing.T) {
	for _, c := range []struct {
		resource string
		before   map[string]any
		want     string
	}{
		{"google_sql_database_instance", map[string]any{"deletion_protection": false, "deletion_protection_enabled": true}, "deletion protection is on in the cloud's own API"},
		{"google_redis_instance", map[string]any{"deletion_protection_enabled": false}, ""},
		{"google_storage_bucket", map[string]any{"force_destroy": false}, "deletion protection is on: the bucket keeps its objects, so the cloud refuses to delete it while it holds any"},
		{"aws_s3_bucket", map[string]any{"force_destroy": true}, ""},
		{"azurerm_management_lock", map[string]any{"lock_level": "CanNotDelete"}, "deletion protection is on: a CanNotDelete lock"},
		{"aws_security_group", map[string]any{"name": "x"}, ""},
	} {
		if got := protectedBy(c.resource, c.before); got != c.want {
			t.Errorf("%s %v: %q, want %q", c.resource, c.before, got, c.want)
		}
	}
}

func TestCanSnapshot(t *testing.T) {
	e := &Engine{}
	if err := e.CanSnapshot(request(), "database"); err != nil {
		t.Errorf("a managed MySQL on AWS: %v", err)
	}
	req := request()
	req.Needs["cache"] = Need{Type: "redis", Version: "7"}
	if err := e.CanSnapshot(req, "cache"); err == nil {
		t.Error("a cache was said to have a snapshot")
	}
	req.Needs["database"] = Need{Type: "mysql", Existing: "env:DATABASE_URL"}
	if err := e.CanSnapshot(req, "database"); err == nil {
		t.Error("an existing database was said to have a snapshot")
	}
}
