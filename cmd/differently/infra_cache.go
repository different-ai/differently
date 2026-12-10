package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"

	"github.com/different-ai/differently/internal/manifest"
)

// infraLegacyFile is the standalone file the cloud commands read before
// differently.yaml version 2 held the clusters.
const infraLegacyFile = "infrastructure.yaml"

// infraDefaultSource is the file the cloud commands read when -f is not
// given: differently.yaml when it is version 2, else an infrastructure.yaml
// left from before, else differently.yaml (whose absence is then the error).
func infraDefaultSource() string {
	switch {
	case fileExists(defaultApplyFile) && manifest.IsManifest(defaultApplyFile):
		return defaultApplyFile
	case fileExists(infraLegacyFile):
		return infraLegacyFile
	}
	return defaultApplyFile
}

// loadInfra reads the clusters from path: a version 2 differently.yaml (a
// file or a setup folder) through internal/manifest, or an older
// infrastructure.yaml, with a note on warn. It also returns the name render
// writes into each file's header: differently.yaml for version 2, whichever
// layout it is in, so splitting or joining the file never changes rendered
// bytes.
func loadInfra(path string, warn io.Writer) (infraFile, string, error) {
	if manifest.IsManifest(path) {
		m, err := manifest.Load(path)
		if err != nil {
			return infraFile{}, "", err
		}
		f, err := infraFromManifest(m)
		// The rules say which targets need a cluster; they read the stacks
		// and, when a container service is built, their charts.
		f.clusterNeed = func(ctx context.Context, t infraTarget) (bool, string) {
			return targetClusterNeed(ctx, m, path, t)
		}
		f.offCluster = func(ctx context.Context, t infraTarget) string {
			return targetOffCluster(ctx, m, path, t)
		}
		f.serviceParts = func(ctx context.Context, t infraTarget) ([]estimatePart, []string) {
			return targetServiceParts(ctx, m, path, t)
		}
		return f, manifest.FileName, err
	}
	if filepath.Base(manifest.RootFile(path)) == manifest.FileName {
		return infraFile{}, "", fmt.Errorf("%s is not version %d, so it holds no clusters; differently config migrate writes it, with infrastructure.yaml folded in", path, manifest.Version)
	}
	f, err := readInfraFile(path)
	if err == nil {
		fmt.Fprintf(warn, "note: %s is the older infrastructure file; differently config migrate writes it into %s version %d (installation, cluster, runtime and targets at the top level).\n", path, manifest.FileName, manifest.Version)
	}
	return f, path, err
}

// infraRenderDir is where differently cloud render writes when no other
// folder is named: the setup folder's cache (manifest.CacheDir, keyed by the
// setup folder's path, so two checkouts never share one), then rendered/,
// one folder per target. Nothing there is a source of truth: deleting it
// loses nothing render cannot write again.
func infraRenderDir(source string) (string, error) {
	dir, err := manifest.CacheDir(source)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "rendered"), nil
}
