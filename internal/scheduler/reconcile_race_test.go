package scheduler

import (
	"context"
	"errors"
	"github.com/different-ai/differently/internal/store"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
	"testing"
)

// Return the provisioning view a reconciler read just before a concurrent update.
type reconcileView struct {
	store.Store
	listed                 []store.SandboxRecord
	listErr, errorOnLookup error
}

func (v reconcileView) ListSandboxes(context.Context, store.SandboxFilter) ([]store.SandboxRecord, error) {
	return v.listed, v.listErr
}
func (v reconcileView) GetSandbox(ctx context.Context, id string) (store.SandboxRecord, error) {
	if v.errorOnLookup != nil {
		return store.SandboxRecord{}, v.errorOnLookup
	}
	return v.Store.GetSandbox(ctx, id)
}

func TestAdoptionPreservesConcurrentPlacement(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name                 string
		status               api.SandboxStatus
		pool, recorded, want string
	}{
		{"requeued", api.StatusQueued, "p", "", ""},
		{"already placed", api.StatusRunning, "p", "winner", "winner"},
		{"terminating", api.StatusTerminating, "p", "", "found"},
		{"termination with known ref", api.StatusTerminating, "p", "winner", "winner"},
		{"reassigned", api.StatusProvisioning, "other", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fixture(t)
			old := store.SandboxRecord{Sandbox: api.Sandbox{ID: "s", Pool: "p", Status: api.StatusProvisioning}}
			actual := old
			actual.Status, actual.Pool, actual.BackendRef = tc.status, tc.pool, tc.recorded
			f.set(actual)
			f.Store = reconcileView{Store: f.mem, listed: []store.SandboxRecord{old}}
			f.reconcilePool(ctx, "p", &deletionLog{}, []adapter.Instance{{SandboxID: "s", Ref: "found"}})
			got := f.get("s")
			if got.Status != tc.status || got.BackendRef != tc.want {
				t.Errorf("status %s, ref %q", got.Status, got.BackendRef)
			}
		})
	}
}

type refusedDelete struct {
	adapter.ExecutionAdapter
	attempts int
}

func (a *refusedDelete) Delete(context.Context, string) error {
	a.attempts++
	return errors.New("unavailable")
}
func TestReconcileReadAndDeleteFailures(t *testing.T) {
	ctx := context.Background()
	f := fixture(t)
	a := &refusedDelete{}
	instances := []adapter.Instance{{SandboxID: "s", Ref: "ref"}}
	f.Store = reconcileView{Store: f.mem, listErr: errors.New("list unavailable"), errorOnLookup: errors.New("lookup unavailable")}
	f.reconcilePool(ctx, "p", a, instances)
	if a.attempts != 0 {
		t.Fatal("deleted without a confirmed orphan")
	}
	f.Store = f.mem
	f.reconcilePool(ctx, "p", a, instances)
	events, err := f.Store.ListAudit(ctx, store.AuditFilter{Action: "reconcile.orphan_deleted"})
	if err != nil || a.attempts != 1 || len(events) != 0 {
		t.Fatalf("attempts %d, events %d, err %v", a.attempts, len(events), err)
	}
}
