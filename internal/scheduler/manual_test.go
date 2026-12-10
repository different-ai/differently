package scheduler

import (
	"context"
	"github.com/different-ai/differently/internal/store"
	"github.com/different-ai/differently/pkg/api"
	"sync/atomic"
	"testing"
)

type manualStore struct {
	*store.Memory
	leader  bool
	calls   atomic.Int32
	entered chan struct{}
	resume  chan struct{}
}

func (m *manualStore) TryLeader(context.Context) (bool, error) { return m.leader, nil }
func (m *manualStore) ListPools(ctx context.Context) ([]api.Pool, error) {
	m.calls.Add(1)
	close(m.entered)
	<-m.resume
	return m.Memory.ListPools(ctx)
}

func TestManualReconcileRunsOnceOnLeader(t *testing.T) {
	ctx := context.Background()
	m := &manualStore{Memory: store.NewMemory(), entered: make(chan struct{}), resume: make(chan struct{})}
	s := &Scheduler{Store: m}
	if err := s.ManualReconcile(ctx); !api.IsCode(err, api.CodeConflict) || m.calls.Load() != 0 {
		t.Fatalf("follower: %v", err)
	}
	m.leader = true
	done := make(chan error, 1)
	go func() { done <- s.ManualReconcile(ctx) }()
	<-m.entered
	err := s.ManualReconcile(ctx)
	close(m.resume)
	if !api.IsCode(err, api.CodeConflict) || <-done != nil || m.calls.Load() != 1 {
		t.Fatalf("overlap: %v, passes %d", err, m.calls.Load())
	}
}
