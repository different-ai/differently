package storage

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/different-ai/differently/internal/id"
	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/api"
)

// Verify checks the runtime's capabilities inside a reserved probe namespace.
func (s *Service) Verify(ctx context.Context, name string) error {
	p, ok := s.pools[name]
	if !ok {
		return missing("storage pool not found")
	}
	key := "storage-probes/" + id.New("probe")
	first, next := []byte("probe-1"), []byte("probe-2")
	if err := p.Objects.Put(ctx, key, first, ""); err != nil {
		return unavailable("runtime identity could not create a probe")
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = p.Objects.Delete(cleanup, key)
	}()
	got, revision, err := p.Objects.Get(ctx, key, int64(len(first)))
	if err != nil || !bytes.Equal(got, first) || revision == "" {
		return unavailable("runtime identity could not read or verify the probe")
	}
	if err := p.Objects.Put(ctx, key, next, ""); !errors.Is(err, workspace.ErrChanged) {
		return unavailable("store did not enforce a create-only write")
	}
	if err := p.Objects.Put(ctx, key, next, revision); err != nil {
		return unavailable("runtime identity could not apply a conditional update")
	}
	got, _, err = p.Objects.Get(ctx, key, int64(len(next)))
	if err != nil || !bytes.Equal(got, next) {
		return unavailable("updated probe failed verification")
	}
	keys, err := p.Objects.List(ctx, key)
	if err != nil || !slices.Contains(keys, key) {
		return unavailable("runtime identity could not list its probe")
	}
	grant, err := p.Objects.Sign(ctx, http.MethodGet, key, api.WorkspaceFile{Size: int64(len(next)), SHA256: workspace.SHA(next)})
	if err != nil || grant.URL == "" {
		return unavailable("runtime identity could not sign an object transfer")
	}
	if err := p.Objects.Delete(ctx, key); err != nil {
		return unavailable("runtime identity could not remove its probe")
	}
	return nil
}
