package tfrun

import (
	"fmt"
	"os"
	"path/filepath"
)

// TempPlanFile returns a private path for a single Terraform operation. A
// nil plan leaves the path available for the tool's -out argument. For
// apply, pass the saved bytes from the plan that was reviewed. The caller
// must run cleanup after the tool has finished.
func TempPlanFile(plan []byte) (string, func(), error) {
	dir, err := os.MkdirTemp("", "differently-plan-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	path := filepath.Join(dir, "reviewed.tfplan")
	if plan != nil {
		if err := os.WriteFile(path, plan, 0o600); err != nil {
			cleanup()
			return "", nil, err
		}
	}
	return path, cleanup, nil
}

// ReadPlanFile captures the exact output the tool produced. A missing or empty
// output cannot be used as a saved plan.
func ReadPlanFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading saved Terraform plan: %w", err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("the Terraform tool wrote an empty saved plan")
	}
	return data, nil
}
