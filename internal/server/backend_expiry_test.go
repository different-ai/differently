package server

import (
	"context"
	"github.com/different-ai/differently/internal/pools"
	"github.com/different-ai/differently/internal/store"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
	"testing"
	"time"
)

type changingExpiry struct {
	adapter.ExecutionAdapter
	afterFirst func()
	deadlines  []time.Time
}

func (a *changingExpiry) SetExpiry(_ context.Context, _ string, at time.Time) error {
	a.deadlines = append(a.deadlines, at)
	if len(a.deadlines) == 1 {
		a.afterFirst()
	}
	return nil
}

func TestBackstopFollowsLatestCommittedDeadline(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	pm := pools.NewManager(pools.Deps{Store: st})
	s := Server{Store: st, Pools: pm}
	now := time.Now().UTC()
	later := now.Add(time.Hour)
	rec := store.SandboxRecord{Sandbox: api.Sandbox{ID: "s", Pool: "p", ExpiresAt: &now}, BackendRef: "ref"}
	if _, _, err := st.AdmitSandbox(ctx, rec, store.Admission{}); err != nil {
		t.Fatal(err)
	}
	rec, err := st.UpdateSandbox(ctx, "s", func(r *store.SandboxRecord) error { r.Status = api.StatusRunning; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := s.moveBackendExpiry(ctx, rec); !api.IsCode(err, api.CodeProviderUnavailable) {
		t.Errorf("missing pool: %v", err)
	}
	a := &changingExpiry{afterFirst: func() {
		_, err := st.UpdateSandbox(ctx, "s", func(r *store.SandboxRecord) error { r.ExpiresAt = &later; return nil })
		if err != nil {
			t.Fatal(err)
		}
	}}
	pm.Set(api.Pool{Name: "p"}, a)
	if err := s.moveBackendExpiry(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if len(a.deadlines) != 2 || !a.deadlines[1].Equal(later.Add(backendExpiryGrace)) {
		t.Errorf("backend deadlines: %v", a.deadlines)
	}
}
