package workspace

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/different-ai/differently/internal/id"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
)

//go:embed transfer.py
var helper []byte

type Worker struct {
	Adapter adapter.ExecutionAdapter
	Ref     string
	Relay   bool
}

type helperSession struct {
	Worker
	files adapter.FileSystem
	dir   string
}

func (w Worker) open(ctx context.Context) (helperSession, error) {
	files, ok := w.Adapter.(adapter.FileSystem)
	if !ok {
		return helperSession{}, api.Errorf(api.CodeUnsupportedOperation, "pool requires backend file operations and Python 3 for workspaces")
	}
	h := helperSession{Worker: w, files: files, dir: "/tmp/dly-workspace-" + id.New("job")}
	if _, err := h.run(ctx, []string{"mkdir", "-m", "700", h.dir}); err != nil {
		return h, err
	}
	if err := files.WriteFile(ctx, w.Ref, h.dir+"/transfer.py", helper); err != nil {
		h.close(ctx)
		return h, transferError()
	}
	return h, nil
}

func transferError() error {
	return api.Errorf(api.CodeProviderUnavailable, "workspace transfer failed; check Python, directory permissions and the configured storage route")
}

func (h helperSession) run(ctx context.Context, args []string) (api.ExecResult, error) {
	r, err := h.Adapter.Exec(ctx, h.Ref, api.ExecRequest{Args: args, TimeoutSeconds: 110})
	if err != nil || r.ExitCode != 0 {
		return r, transferError()
	}
	return r, nil
}

func (h helperSession) close(ctx context.Context) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
	defer cancel()
	_, _ = h.run(cleanup, []string{"rm", "-rf", "--", h.dir})
}

func (h helperSession) action(ctx context.Context, action string, plan any) (api.ExecResult, error) {
	data, err := json.Marshal(plan)
	if err != nil || h.files.WriteFile(ctx, h.Ref, h.dir+"/plan-"+action, data) != nil {
		return api.ExecResult{}, transferError()
	}
	return h.run(ctx, []string{"python3", h.dir + "/transfer.py", action})
}

func (r Repository) Capture(ctx context.Context, ws Record, operation string, w Worker) (api.WorkspaceManifest, error) {
	h, err := w.open(ctx)
	if err != nil {
		return api.WorkspaceManifest{}, err
	}
	defer h.close(ctx)
	manifest, err := h.manifest(ctx, ws.Directory)
	if err != nil {
		return manifest, err
	}
	grants, err := r.UploadPlan(ctx, ws.Tenant, operation, manifest, !w.Relay)
	if err != nil || len(grants) == 0 {
		return manifest, err
	}
	if !w.Relay {
		_, err := h.action(ctx, "upload", grants)
		return manifest, err
	}
	for digest := range grants {
		data, err := h.files.ReadFile(ctx, w.Ref, h.dir+"/"+digest)
		if err != nil || len(data) > MaxFileSize || SHA(data) != digest {
			return manifest, transferError()
		}
		if err := r.Objects.Put(ctx, stageKey(ws.Tenant, operation, digest), data, ""); err != nil && !errors.Is(err, ErrChanged) {
			return manifest, err
		}
	}
	return manifest, nil
}

func (r Repository) Restore(ctx context.Context, ws Record, w Worker) (int64, error) {
	manifest, err := r.Latest(ctx, ws)
	if err != nil {
		return 0, err
	}
	manifest, err = Normalize(manifest)
	if err != nil {
		return 0, err
	}
	h, err := w.open(ctx)
	if err != nil {
		return 0, err
	}
	defer h.close(ctx)
	grants := map[string]api.WorkspaceBlobURL{}
	var received int64
	for _, file := range manifest.Files {
		if _, ok := grants[file.SHA256]; ok {
			continue
		}
		object := blobKey(ws.Tenant, file.SHA256)
		var grant api.WorkspaceBlobURL
		if w.Relay {
			data, _, err := r.Objects.Get(ctx, object, MaxFileSize)
			if err != nil || verify(file, data) != nil || h.files.WriteFile(ctx, w.Ref, h.dir+"/"+file.SHA256, data) != nil {
				return 0, transferError()
			}
		} else {
			grant, err = r.Objects.Sign(ctx, http.MethodGet, object, file)
			if err != nil {
				return 0, err
			}
		}
		grants[file.SHA256] = grant
		received += file.Size
	}
	if !w.Relay && len(grants) > 0 {
		if _, err := h.action(ctx, "download", grants); err != nil {
			return 0, err
		}
	}
	_, err = h.action(ctx, "restore", map[string]any{"directory": ws.Directory, "manifest": manifest})
	return received, err
}

func (h helperSession) manifest(ctx context.Context, directory string) (api.WorkspaceManifest, error) {
	out, err := h.action(ctx, "capture", map[string]string{"directory": directory})
	if err != nil {
		return api.WorkspaceManifest{}, err
	}
	var manifest api.WorkspaceManifest
	if err := json.Unmarshal([]byte(out.Stdout), &manifest); err != nil {
		return manifest, transferError()
	}
	return Normalize(manifest)
}

// CaptureFiles shares the workspace manifest and transfer helper with a
// quota-bearing receiver. The receiver reserves the whole tree before upload.
func (w Worker) CaptureFiles(ctx context.Context, directory string, fn func(api.WorkspaceManifest, func(api.WorkspaceFile) ([]byte, error)) error) error {
	h, err := w.open(ctx)
	if err != nil {
		return err
	}
	defer h.close(ctx)
	m, err := h.manifest(ctx, directory)
	if err != nil {
		return err
	}
	return fn(m, func(file api.WorkspaceFile) ([]byte, error) {
		data, err := h.files.ReadFile(ctx, w.Ref, h.dir+"/"+file.SHA256)
		if err != nil || verify(file, data) != nil {
			return nil, transferError()
		}
		return data, nil
	})
}

func (w Worker) RestoreFiles(ctx context.Context, directory string, m api.WorkspaceManifest, read func(int) ([]byte, error)) (int64, error) {
	m, err := Normalize(m)
	if err != nil {
		return 0, err
	}
	h, err := w.open(ctx)
	if err != nil {
		return 0, err
	}
	defer h.close(ctx)
	seen := make(map[string]bool)
	var transferred int64
	for i, file := range m.Files {
		if seen[file.SHA256] {
			continue
		}
		data, err := read(i)
		if err != nil {
			return 0, err
		}
		if verify(file, data) != nil || h.files.WriteFile(ctx, w.Ref, h.dir+"/"+file.SHA256, data) != nil {
			return 0, transferError()
		}
		seen[file.SHA256] = true
		transferred += file.Size
	}
	_, err = h.action(ctx, "restore", map[string]any{"directory": directory, "manifest": m})
	return transferred, err
}
