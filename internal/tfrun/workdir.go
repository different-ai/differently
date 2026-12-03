package tfrun

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/different-ai/differently/internal/store/lockfile"
)

// LockDir reserves generated inputs and Terraform's local backend metadata
// for one operation. Hold it from the first write through the last tool call.
func LockDir(ctx context.Context, dir string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	file, err := lockfile.AcquireDir(dir)
	if errors.Is(err, lockfile.ErrLocked) {
		return nil, fmt.Errorf("another operation is using the Terraform directory %s; retry when it finishes: %w", dir, err)
	}
	if err != nil {
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}
