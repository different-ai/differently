package tfrun

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPrivatePlanFile(t *testing.T) {
	path, cleanup, err := TempPlanFile(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if _, err := ReadPlanFile(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing output: %v", err)
	}
	if _, err := ReadPlanFile(filepath.Dir(path)); err == nil {
		t.Fatal("directory accepted as a plan")
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPlanFile(path); err == nil {
		t.Fatal("empty output accepted as a plan")
	}
	second, cleanupSecond, err := TempPlanFile([]byte("reviewed"))
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupSecond()
	if filepath.Dir(path) == filepath.Dir(second) {
		t.Fatal("independent runs share a plan directory")
	}
	data, err := ReadPlanFile(second)
	if err != nil || string(data) != "reviewed" {
		t.Fatalf("saved plan %q: %v", data, err)
	}
	cleanupSecond()
	if _, err := os.Stat(filepath.Dir(second)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("private plan directory after cleanup: %v", err)
	}
}
