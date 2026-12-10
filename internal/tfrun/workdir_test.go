package tfrun

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"

	"github.com/different-ai/differently/internal/store/lockfile"
)

func TestWorkDirLock(t *testing.T) {
	const childDir = "DIFFERENTLY_TEST_LOCKED_TERRAFORM_DIR"
	if dir := os.Getenv(childDir); dir != "" {
		if _, err := LockDir(t.Context(), dir); !errors.Is(err, lockfile.ErrLocked) {
			t.Fatalf("other process should hold the directory: %v", err)
		}
		return
	}
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := LockDir(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled operation: %v", err)
	}
	unlock, err := LockDir(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWorkDirLock$")
	cmd.Env = append(os.Environ(), childDir+"="+dir)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("competing process: %v\n%s", err, output)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the lock added files to %s: %v, %v", dir, entries, err)
	}
}
