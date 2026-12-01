package workspace

import (
	"testing"

	"github.com/different-ai/differently/pkg/api"
)

func TestWorkspaceManifestRejectsUnsafeTrees(t *testing.T) {
	file := func(name string) api.WorkspaceFile {
		return api.WorkspaceFile{Path: name, Size: 1, Mode: 0644, SHA256: SHA([]byte("a"))}
	}
	for _, paths := range [][]string{{"/absolute"}, {".."}, {"file/../escape"}, {"foo\\bar"}, {"a", "a"}, {"a", "a/b"}, {"./same"}} {
		var entries []api.WorkspaceFile
		for _, path := range paths {
			entries = append(entries, file(path))
		}
		if _, err := Normalize(api.WorkspaceManifest{Version: 1, Files: entries}); err == nil {
			t.Errorf("accepted %q", paths)
		}
	}
	exec := file("bin/run")
	exec.Mode = 0755
	got, err := Normalize(api.WorkspaceManifest{Version: 1, Files: []api.WorkspaceFile{exec, file("README")}})
	if err != nil || len(got.Files) != 2 || got.Files[0].Path != "README" || got.Files[1].Mode != 0755 {
		t.Fatalf("bad normalized manifest %+v: %v", got, err)
	}
	exec.Mode = 04755
	if _, err := Normalize(api.WorkspaceManifest{Version: 1, Files: []api.WorkspaceFile{exec}}); err == nil {
		t.Fatal("accepted setuid mode")
	}
}
