package edge

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResourceIsScopedToApplicationAndProvider(t *testing.T) {
	scope := Scope{Installation: "a", Context: "lab", Namespace: "demo", Stack: "notes", Need: "counter"}
	a := Resource{scope: scope}
	want := a.resourceName("account-a")
	for _, change := range []func(*Scope){
		func(s *Scope) { s.Installation = "b" }, func(s *Scope) { s.Context = "b" }, func(s *Scope) { s.Namespace = "b" },
		func(s *Scope) { s.Stack = "b" }, func(s *Scope) { s.Need = "b" },
	} {
		b := a
		change(&b.scope)
		if b.resourceName("account-a") == want {
			t.Fatal("shared identity between scopes")
		}
	}
	if a.resourceName("account-b") == want {
		t.Fatal("shared identity between providers")
	}
}

func TestModuleStaysInsideSetupFolder(t *testing.T) {
	root := t.TempDir()
	private := filepath.Join(t.TempDir(), "private.js")
	if err := os.WriteFile(private, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(private, filepath.Join(root, "link.js")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{private, "../private.js", "link.js"} {
		if _, err := readModule(root, p); err == nil {
			t.Errorf("read module outside project: %s", p)
		}
	}
}
