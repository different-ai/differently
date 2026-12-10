package scheduler

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/adapters/fake"
	"github.com/different-ai/differently/internal/auditlog"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/policy"
	"github.com/different-ai/differently/internal/pools"
	"github.com/different-ai/differently/internal/store"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
)

type lifecycle struct {
	*Scheduler
	mem *store.Memory
	now time.Time
	t   *testing.T
}

func fixture(t *testing.T) lifecycle {
	st := store.NewMemory()
	log := slog.Default()
	pm := pools.NewManager(pools.Deps{Store: st, Logger: log})
	cfg := config.DevDefault(t.TempDir())
	cfg.Scheduler.MaxAttempts = 10
	s := New(st, pm, cfg, "inst", &auditlog.Recorder{Store: st, Log: log}, log)
	now := time.Date(2025, 4, 5, 10, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	return lifecycle{s, st, now, t}
}
func (f lifecycle) set(r store.SandboxRecord) {
	f.t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.mem.Apply([]store.Change{{Table: store.TableSandbox, ID: r.ID, Value: b}}); err != nil {
		f.t.Fatal(err)
	}
}
func (f lifecycle) get(id string) store.SandboxRecord {
	f.t.Helper()
	r, err := f.Store.GetSandbox(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

func TestActivationHonorsPoolStateChangedOnAnotherReplica(t *testing.T) {
	for _, change := range []string{"drain", "disable"} {
		t.Run(change, func(t *testing.T) {
			f := fixture(t)
			ctx := context.Background()
			org := api.Organization{ID: "org"}
			project := api.Project{ID: "project", OrgID: org.ID}
			if err := f.Store.CreateOrg(ctx, org); err != nil {
				t.Fatal(err)
			}
			if err := f.Store.CreateProject(ctx, project); err != nil {
				t.Fatal(err)
			}
			pool := api.Pool{Name: "old", Enabled: true, Trust: api.TrustPrivate}
			f.Pools.Set(pool, fake.New(fake.Options{}))
			// A different replica has acknowledged the operator's change.
			pool.Enabled = change != "disable"
			pool.Draining = change == "drain"
			if err := f.Store.UpsertPool(ctx, pool); err != nil {
				t.Fatal(err)
			}
			rec := store.SandboxRecord{Sandbox: api.Sandbox{ID: "new", Status: api.StatusQueued, OrgID: org.ID, ProjectID: project.ID, CreatedAt: f.now}}
			f.set(rec)
			ranked := policy.Result{Ranked: []string{pool.Name}, Decision: &api.PlacementDecision{Pool: pool.Name}}
			f.activate(ctx, rec, ranked, org, project, map[string]int{}, false)
			if got := f.get(rec.ID); got.Status != api.StatusQueued || got.Pool != "" {
				t.Fatalf("activated on %s pool: status %s, pool %q", change, got.Status, got.Pool)
			}
		})
	}
}

func TestDispatchExpiresTenantQuotaWait(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	org := api.Organization{ID: "o", Quota: api.Quota{MaxActiveSandboxes: 1}}
	if err := f.Store.CreateOrg(ctx, org); err != nil {
		t.Fatal(err)
	}
	if err := f.Store.CreateProject(ctx, api.Project{ID: "p", OrgID: "o"}); err != nil {
		t.Fatal(err)
	}
	f.Config.Policy.MaxQueueSeconds = 30
	p := api.Pool{Name: "private", Trust: api.TrustPrivate, Adapter: "fake", Enabled: true}
	if err := f.Store.UpsertPool(ctx, p); err != nil {
		t.Fatal(err)
	}
	f.Pools.Set(p, fake.New(fake.Options{}))
	f.Pools.Refresh(ctx)
	r := store.SandboxRecord{Sandbox: api.Sandbox{ID: "live", Status: api.StatusRunning, OrgID: "o", ProjectID: "p", Pool: p.Name}}
	f.set(r)
	r.ID, r.Pool, r.Status, r.CreatedAt = "queued", "", api.StatusQueued, f.now.Add(-time.Minute)
	f.set(r)
	f.dispatch(ctx)
	got := f.get("queued")
	if got.Status != api.StatusFailed || !strings.Contains(got.StatusReason, "tenant quota") {
		t.Fatalf("status %s reason %q", got.Status, got.StatusReason)
	}
}
func TestRetryTimingAndNudge(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	for _, tc := range []struct {
		id        string
		attempts  int
		cause     error
		delay     time.Duration
		remaining int
	}{
		{"retry", 2, api.Errorf(adapter.CodeSandboxFailed, "startup"), 4 * RetryDelay, 2},
		{"capped", 7, api.Errorf(adapter.CodeSandboxFailed, "startup"), 32 * RetryDelay, 7},
		{"capacity", 1, api.Errorf(adapter.CodeInsufficientCapacity, "busy"), RetryDelay, 0},
	} {
		r := store.SandboxRecord{Sandbox: api.Sandbox{ID: tc.id, Pool: "private", Status: api.StatusProvisioning, Attempts: tc.attempts}}
		f.set(r)
		f.retry(ctx, r, tc.cause)
		got := f.get(tc.id)
		if got.Status != api.StatusQueued || got.Attempts != tc.remaining || !got.NextAttemptAt.Equal(f.now.Add(tc.delay)) || slices.Contains(got.ExcludedPools, "private") != (tc.remaining > 0) {
			t.Fatalf("%s: %+v", tc.id, got)
		}
	}
	f.nudge(ctx)
	if !f.get("capacity").NextAttemptAt.Equal(f.now) || !f.get("retry").NextAttemptAt.Equal(f.now.Add(4*RetryDelay)) {
		t.Fatal("nudge ignored retry class")
	}
}
func TestExpireAtDeadline(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	for _, status := range []api.SandboxStatus{api.StatusRunning, api.StatusStopped, api.StatusPaused, api.StatusQueued} {
		r := store.SandboxRecord{Sandbox: api.Sandbox{ID: string(status), Status: status, ExpiresAt: &f.now}}
		f.set(r)
	}
	future := f.now.Add(time.Nanosecond)
	f.set(store.SandboxRecord{Sandbox: api.Sandbox{ID: "future", Status: api.StatusRunning, ExpiresAt: &future}})
	f.expire(ctx)
	f.expire(ctx)
	for _, id := range []string{"running", "paused", "stopped"} {
		if f.get(id).Status != api.StatusTerminating {
			t.Fatalf("%s did not expire", id)
		}
	}
	events, err := f.Store.ListAudit(ctx, store.AuditFilter{Action: "sandbox.expired"})
	if err != nil || len(events) != 3 || f.get("future").Status != api.StatusRunning || f.get("queued").Status != api.StatusQueued {
		t.Fatal("incorrect expiry transitions or audit count", len(events), err)
	}
}

type deletionLog struct {
	adapter.ExecutionAdapter
	deleted []string
}

func (d *deletionLog) Delete(_ context.Context, ref string) error {
	d.deleted = append(d.deleted, ref)
	return nil
}

func TestReconcilePoolLifecycle(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	a := &deletionLog{}
	var instances []adapter.Instance
	for _, tc := range []struct {
		id         string
		status     api.SandboxStatus
		ref, state string
	}{
		{"gone", api.StatusRunning, "lost", ""}, {"empty", api.StatusRunning, "", ""},
		{"terminal", api.StatusTerminated, "dead", adapter.StateRunning},
		{"adopt", api.StatusProvisioning, "created", adapter.StateRunning},
		{"interrupted", api.StatusProvisioning, "", ""}, {"inflight", api.StatusProvisioning, "", ""},
		{"fresh", api.StatusProvisioning, "", ""}, {"grace", api.StatusRunning, "recent", ""},
		{"stopped", api.StatusRunning, "stopped-ref", adapter.StateStopped},
		{"shared", api.StatusRunning, "shared-ref", adapter.StateRunning},
	} {
		r := store.SandboxRecord{Sandbox: api.Sandbox{ID: tc.id, Pool: "pool", Status: tc.status, TTLSeconds: 60}, BackendRef: tc.ref}
		switch tc.id {
		case "shared":
			r.Pool = "other"
		case "grace":
			r.UpdatedAt = f.now
		case "adopt":
			r.BackendRef = ""
		case "fresh":
			r.ProvisionStartedAt = &f.now
		case "inflight":
			f.claim(r.ID)
		}
		f.set(r)
		if tc.state != "" {
			instances = append(instances, adapter.Instance{SandboxID: tc.id, Ref: tc.ref, State: tc.state})
		}
	}
	instances = append(instances, adapter.Instance{SandboxID: "unknown", Ref: "orphan"}, adapter.Instance{Ref: "unowned"})
	f.reconcilePool(ctx, "pool", a, instances)
	slices.Sort(a.deleted)
	if !slices.Equal(a.deleted, []string{"dead", "orphan"}) {
		t.Fatal("deleted", a.deleted)
	}
	for id, want := range map[string]api.SandboxStatus{"gone": api.StatusFailed, "adopt": api.StatusRunning, "empty": api.StatusRunning, "interrupted": api.StatusQueued, "inflight": api.StatusProvisioning, "fresh": api.StatusProvisioning, "grace": api.StatusRunning, "stopped": api.StatusStopped, "shared": api.StatusRunning} {
		if got := f.get(id).Status; got != want {
			t.Errorf("%s: got %s want %s", id, got, want)
		}
	}
	adopted := f.get("adopt")
	if adopted.BackendRef != "created" || adopted.ExpiresAt == nil || !adopted.ExpiresAt.Equal(f.now.Add(time.Minute)) {
		t.Fatalf("adopted %+v", adopted)
	}
}

func TestActivationRecordsFallbackConfiguration(t *testing.T) {
	f := fixture(t)
	ctx := t.Context()
	org := api.Organization{ID: "org"}
	project := api.Project{ID: "project", OrgID: org.ID}
	if err := f.Store.CreateOrg(ctx, org); err != nil {
		t.Fatal(err)
	}
	if err := f.Store.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	first := api.Pool{Name: "azure", Adapter: "opensandbox", Enabled: true, Trust: api.TrustPrivate,
		Config: map[string]string{"runtime": "fastsandbox", "egress": "public"}}
	second := api.Pool{Name: "gcp", Adapter: "opensandbox", Enabled: true, Trust: api.TrustPrivate,
		Config: map[string]string{"runtime": "kubernetes", "egress": "none"}}
	rec := store.SandboxRecord{Sandbox: api.Sandbox{ID: "new", Status: api.StatusQueued, OrgID: org.ID, ProjectID: project.ID,
		PreferredCapabilities: []string{adapter.FeaturePauseResume}, CreatedAt: f.now}}
	f.set(rec)
	ranked := policy.Decide(policy.Input{Sandbox: rec.Sandbox, Pools: []policy.PoolView{
		{Pool: first, Healthy: true, Capabilities: adapter.Capabilities{Features: []string{adapter.FeaturePauseResume}}},
		{Pool: second, Healthy: true},
	}})
	if ranked.Decision.Selected.Pool != "azure" {
		t.Fatal("expected azure to rank first")
	}
	first.Draining = true
	for _, pool := range []api.Pool{first, second} {
		if err := f.Store.UpsertPool(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	f.activate(ctx, rec, ranked, org, project, map[string]int{}, false)
	got := f.get(rec.ID)
	if sel := got.Decision.Selected; got.Pool != "gcp" || sel == nil || sel.Pool != got.Pool ||
		sel.RuntimeClass != "kubernetes" || sel.Egress.Mode != "none" || !slices.Equal(sel.UnmetPreferences, rec.PreferredCapabilities) {
		t.Fatalf("fallback reported the earlier pool's configuration: %+v", got.Decision)
	}
}

type refusedEgress struct{ deletionLog }

func (*refusedEgress) VerifyEgress(context.Context, string) error {
	return api.Errorf(api.CodeInvalidRequest, "runtime has DNS-only egress")
}
func TestCrashRecoveryCannotAdoptUnverifiedEgress(t *testing.T) {
	f := fixture(t)
	f.set(store.SandboxRecord{Sandbox: api.Sandbox{ID: "recover", Pool: "p", Status: api.StatusProvisioning}})
	a := &refusedEgress{}
	instances := []adapter.Instance{{SandboxID: "recover", Ref: "ref", State: adapter.StateRunning}}
	f.reconcilePool(t.Context(), "p", a, instances)
	if sb := f.get("recover"); sb.Status != api.StatusFailed || !strings.Contains(sb.StatusReason, "DNS-only") {
		t.Fatalf("adoption: %+v", sb)
	}
	f.reconcilePool(t.Context(), "p", a, instances)
	if len(a.deleted) != 1 || a.deleted[0] != "ref" {
		t.Fatalf("orphan cleanup: %v", a.deleted)
	}
}
