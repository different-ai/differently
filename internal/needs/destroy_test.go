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

// A snapshot outlives the database only where its cloud keeps it: RDS
// keeps one as it is, Cloud SQL once the instance is set to keep its
// backups, and Azure deletes a server's backups with the server.
func TestKeepSnapshot(t *testing.T) {
	e := &Engine{}
	keep, restore, err := e.KeepSnapshot(request(), "database")
	if err != nil || len(keep) != 0 || !strings.Contains(restore, "RDS keeps it after the database is deleted") || !strings.Contains(restore, "--region") {
		t.Errorf("RDS: %v %q, %v", keep, restore, err)
	}
	keep, restore, err = e.KeepSnapshot(gcpRequest(), "database")
	if err != nil || len(keep) != 1 || strings.Join(keep[0], " ") != "gcloud sql instances patch acme-gcp-prod-openwork-database --retain-backups-on-delete --project acme-prod-1234 --quiet" {
		t.Errorf("Cloud SQL: %v, %v", keep, err)
	}
	if !strings.Contains(restore, "gcloud sql backups list --project acme-prod-1234 --filter=instance:acme-gcp-prod-openwork-database") || strings.Contains(restore, "--backup-instance") {
		t.Errorf("the restore of a deleted Cloud SQL instance: %q", restore)
	}
	if _, _, err := e.KeepSnapshot(azureRequest(), "database"); err == nil || !strings.Contains(err.Error(), "deletes its backups with it") {
		t.Errorf("Azure keeps no snapshot past the server: %v", err)
	}
	req := request()
	req.Needs["database"] = Need{Type: "mysql", Existing: "env:DATABASE_URL"}
	if _, _, err := e.KeepSnapshot(req, "database"); err == nil {
		t.Error("an existing database was said to keep a snapshot")
	}
}

// A destroy plan names the final snapshot RDS keeps of a database, which
// is billed until someone deletes it.
func TestADestroyPlanNamesRDSsFinalSnapshot(t *testing.T) {
	raw := strings.Replace(planDestroy, `"deletion_protection": %s}`, `"deletion_protection": false, "skip_final_snapshot": false, "final_snapshot_identifier": "final-acme-prod-openwork-database-1a2b"}`, 1)
	res, err := (&Engine{}).Resolve(request())
	if err != nil {
		t.Fatal(err)
	}
	plan, err := parsePlan([]byte(raw), request(), res)
	if err != nil || plan.Changes[0].FinalSnapshot != "final-acme-prod-openwork-database-1a2b" || plan.Changes[1].FinalSnapshot != "" {
		t.Fatalf("%+v, %v", plan.Changes, err)
	}
	// The evaluation profile skips it.
	raw = strings.Replace(planDestroy, `"deletion_protection": %s}`, `"deletion_protection": false, "skip_final_snapshot": true, "final_snapshot_identifier": null}`, 1)
	if plan, err = parsePlan([]byte(raw), request(), res); err != nil || plan.Changes[0].FinalSnapshot != "" {
		t.Fatalf("%+v, %v", plan.Changes, err)
	}
}
