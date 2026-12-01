package workspace

import (
	"os/exec"
	"testing"
)

func TestTransferRejectsTreeChangesAndUnsupportedFiles(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("sandbox transfer uses Python 3")
	}
	const script = `
import importlib.util
import json
import os
from pathlib import Path
import sys
import tempfile

spec = importlib.util.spec_from_file_location("worker", "transfer.py")
worker = importlib.util.module_from_spec(spec)
spec.loader.exec_module(worker)
with tempfile.TemporaryDirectory() as root:
    root = Path(root).resolve()
    workspace, stage = root / "input", root / "stage"
    workspace.mkdir()
    stage.mkdir()
    worker.STAGE = stage
    plan = stage / "plan-capture"
    plan.write_text(json.dumps({"directory": str(workspace)}))
    file = workspace / "file"
    file.write_text("before")
    file.chmod(0o644)
    capture = worker.capture

    def changed(fd, keep=False):
        manifest = capture(fd, keep)
        if keep:
            file.write_text("after")
        return manifest

    sys.argv = ["transfer.py", "capture"]
    worker.capture = changed
    try:
        worker.main()
        raise SystemExit("modified file was accepted")
    except ValueError as error:
        assert "tree changed" in str(error)

    worker.capture = capture
    for create in (lambda p: os.symlink(file, p), os.mkfifo, lambda p: os.link(file, p)):
        invalid = workspace / "invalid"
        create(invalid)
        try:
            worker.main()
            raise SystemExit("unsupported file was accepted")
        except ValueError as error:
            assert "unsupported file type" in str(error)
        finally:
            invalid.unlink()
`
	cmd := exec.CommandContext(t.Context(), python, "-B", "-c", script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("workspace helper: %v\n%s", err, output)
	}
}
