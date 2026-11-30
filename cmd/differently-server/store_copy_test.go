package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/different-ai/differently/internal/store"
	"github.com/different-ai/differently/pkg/api"
)

func TestCopyLocalStores(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cfg := func(driver, name string) string {
		path := filepath.Join(root, name+".yaml")
		if err := os.WriteFile(path, []byte("dataDir: "+filepath.Join(root, name)+"\nstore:\n  driver: "+driver+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	from := cfg("file", "initial")
	to := cfg("sqlite", "second")
	last := cfg("file", "third")
	st, err := store.Open(ctx, "file", store.Options{DataDir: filepath.Join(root, "initial")})
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.Installation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateKey(ctx, store.KeyRecord{APIKey: api.APIKey{ID: "key"}, Hash: "test-hash"}); err != nil {
		t.Fatal(err)
	}
	ev, err := st.AppendAudit(ctx, api.AuditEvent{Action: "copy.test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{from, to}, {to, last}} {
		if _, err := copyConfiguredStores(ctx, pair[0], pair[1]); err != nil {
			t.Fatal(err)
		}
		if _, err := copyConfiguredStores(ctx, pair[0], pair[1]); err == nil {
			t.Fatal("reused occupied destination")
		}
	}
	dst, err := store.Open(ctx, "file", store.Options{DataDir: filepath.Join(root, "third")})
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	got, err := dst.Installation(ctx)
	if err != nil || got != id {
		t.Fatalf("installation %s %v", got, err)
	}
	key, err := dst.GetKey(ctx, "key")
	if err != nil || key.Hash != "test-hash" {
		t.Fatal("key changed")
	}
	events, err := dst.ListAudit(ctx, store.AuditFilter{})
	if err != nil || len(events) != 1 || events[0].Hash != ev.Hash {
		t.Fatal("audit changed")
	}
}
