// Package storagetest provides an in-memory implementation of the object CAS contract for tests.
package storagetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/api"
)

type Objects struct {
	mu         sync.Mutex
	data       map[string][]byte
	revs       map[string]string
	rev        int
	FailWrites atomic.Bool
}

func NewObjects() *Objects {
	return &Objects{data: make(map[string][]byte), revs: make(map[string]string)}
}
func (o *Objects) Get(_ context.Context, key string, limit int64) ([]byte, string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	data, ok := o.data[key]
	if !ok {
		return nil, "", workspace.ErrMissing
	}
	if int64(len(data)) > limit {
		return nil, "", errors.New("read exceeds limit")
	}
	return bytes.Clone(data), o.revs[key], nil
}
func (o *Objects) Has(ctx context.Context, key string, size int64) (bool, error) {
	_, _, err := o.Get(ctx, key, size)
	if errors.Is(err, workspace.ErrMissing) {
		return false, nil
	}
	return err == nil, err
}
func (o *Objects) Put(ctx context.Context, key string, data []byte, match string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.FailWrites.Load() {
		return errors.New("simulated storage outage")
	}
	if o.revs[key] != match {
		return workspace.ErrChanged
	}
	o.rev++
	o.data[key], o.revs[key] = bytes.Clone(data), fmt.Sprint(o.rev)
	return nil
}
func (o *Objects) Delete(_ context.Context, key string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.data, key)
	delete(o.revs, key)
	return nil
}
func (o *Objects) List(_ context.Context, prefix string) ([]string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []string
	for key := range o.data {
		if strings.HasPrefix(key, prefix) {
			out = append(out, key)
		}
	}
	return out, nil
}
func (*Objects) Sign(context.Context, string, string, api.WorkspaceFile) (api.WorkspaceBlobURL, error) {
	return api.WorkspaceBlobURL{URL: "https://storage.test/scoped"}, nil
}
