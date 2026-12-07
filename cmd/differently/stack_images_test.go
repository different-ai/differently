package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/different-ai/differently/internal/registry"
)

// madeUpImages resolves every image to a digest made from its name and
// platform, asking no registry: what every test uses unless it points the
// resolver at a fake registry.
type madeUpImages struct{}

func (madeUpImages) Resolve(_ context.Context, image string, want *registry.Platform) (registry.Resolved, error) {
	ref, err := registry.Parse(image)
	if err != nil {
		return registry.Resolved{}, err
	}
	out := registry.Resolved{Image: image, Pinned: ref.Digest != ""}
	if want != nil {
		out.Platform = want.String()
	}
	if ref.Digest != "" {
		out.Digest = ref.Digest
		return out, nil
	}
	sum := sha256.Sum256([]byte(image + "\x00" + out.Platform))
	out.Digest = "sha256:" + hex.EncodeToString(sum[:])
	return out, nil
}
