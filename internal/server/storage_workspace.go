package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/internal/storage"
	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/api"
)

func (s *Server) workspaceStorageTenant(ctx context.Context, t workspace.Tenant) (storage.Tenant, error) {
	p, err := s.Store.GetProject(ctx, t.Project)
	out := storage.Tenant{Org: t.Org, Project: t.Project, Limit: p.Quota.MaxStorageBytes}
	if err != nil {
		return out, err
	}
	if p.OrgID != t.Org {
		return out, api.Errorf(api.CodeNotFound, "storage project not found")
	}
	return out, nil
}

func (s *Server) createBoundWorkspace(r *http.Request, p auth.Principal, ws workspace.Record) (workspace.Record, error) {
	if err := p.Require(auth.ScopeStorageWrite); err != nil {
		return ws, err
	}
	if s.Storage == nil {
		return ws, api.Errorf(api.CodeUnsupportedOperation, "storage allocations are disabled")
	}
	t, err := s.workspaceStorageTenant(r.Context(), ws.Tenant)
	if err != nil {
		return ws, err
	}
	want := ws.Workspace
	want.ID = ""
	raw, err := json.Marshal(want)
	if err != nil {
		return ws, err
	}
	ws.ID, err = s.Storage.BindWorkspace(r.Context(), t, ws.StorageID, workspace.SHA(raw), ws.Seed != nil)
	if err != nil {
		return ws, err
	}
	if err = s.Workspaces.Create(r.Context(), ws); errors.Is(err, workspace.ErrChanged) {
		ws, err = s.Workspaces.Load(r.Context(), ws.Tenant, ws.ID)
	}
	if err != nil {
		return ws, workspaceStorageError(err)
	}
	return ws, s.Storage.FinishBind(r.Context(), t, ws.StorageID, ws.ID)
}

func (s *Server) workspaceDetachStorage(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	if err := p.Require(auth.ScopeStorageWrite); err != nil {
		return err
	}
	ws, err := s.workspaceRecord(r, p, auth.ScopeSandboxesWrite)
	if err != nil {
		return err
	}
	if s.Storage == nil || ws.StorageID == "" {
		return api.Errorf(api.CodeInvalidState, "workspace has no allocated storage")
	}
	t, err := s.workspaceStorageTenant(r.Context(), ws.Tenant)
	if err != nil {
		return err
	}
	_, err = s.Workspaces.Update(r.Context(), ws.Tenant, ws.ID, func(current *workspace.Record) error {
		if current.Status == "storage-detached" {
			return nil
		}
		if current.OperationID != "" {
			return api.Errorf(api.CodeConflict, "workspace operation is still active")
		}
		if current.SandboxID != "" {
			rec, err := s.Store.GetSandbox(r.Context(), current.SandboxID)
			if err != nil && !api.IsCode(err, api.CodeNotFound) {
				return err
			}
			if err == nil && !rec.Status.Terminal() {
				return api.Errorf(api.CodeConflict, "terminate the workspace sandbox before detaching storage")
			}
		}
		current.Status = "storage-detached"
		return nil
	})
	if err != nil {
		return workspaceStorageError(err)
	}
	if err = s.Storage.DetachWorkspace(r.Context(), t, ws.StorageID, ws.ID); err != nil {
		return err
	}
	return storageReply(w, 200, map[string]string{"status": "storage-detached", "storageId": ws.StorageID}, nil)
}

func (s *Server) boundWorkspaceHome(ctx context.Context, ws workspace.Record) (storage.Tenant, api.StorageAllocation, error) {
	if s.Storage == nil {
		return storage.Tenant{}, api.StorageAllocation{}, api.Errorf(api.CodeProviderUnavailable, "workspace allocation is unavailable")
	}
	t, err := s.workspaceStorageTenant(ctx, ws.Tenant)
	if err != nil {
		return t, api.StorageAllocation{}, err
	}
	a, err := s.Storage.Get(ctx, t, ws.StorageID)
	if err == nil && (a.Status != "active" || a.WorkspaceID != ws.ID) {
		err = api.Errorf(api.CodeConflict, "storage allocation is not active for this workspace")
	}
	return t, a, err
}

func (s *Server) workspaceStorageRegion(ctx context.Context, ws workspace.Record) (string, error) {
	if ws.StorageID == "" {
		return "", nil
	}
	t, a, err := s.boundWorkspaceHome(ctx, ws)
	if err != nil {
		return "", err
	}
	home := a.Home
	home.Enabled = true
	if err := s.storageDestinationAllowed(ctx, t, a, home); err != nil {
		return "", err
	}
	if a.CoLocation == "require" {
		region := storage.StorageRegion(a.Home)
		if region == "" {
			return "", api.Errorf(api.CodeNoEligiblePool, "compute requires a known region for the writable storage home")
		}
		return region, nil
	}
	return "", nil
}

func (s *Server) writeWorkspaceVersion(ctx context.Context, t storage.Tenant, ws workspace.Record, key string, m api.WorkspaceManifest, read func(api.WorkspaceFile) ([]byte, error)) (api.StorageVersion, error) {
	a, err := s.Storage.Get(ctx, t, ws.StorageID)
	if err != nil {
		return api.StorageVersion{}, err
	}
	v, err := s.Storage.BeginVersion(ctx, t, ws.StorageID, api.StorageVersionRequest{BaseVersion: a.CurrentVersion, Manifest: m}, key, ws.ID)
	if err != nil {
		return v, err
	}
	if v.Status == "committed" {
		return v, nil
	}
	for i, f := range v.Manifest.Files {
		data, err := read(f)
		if err != nil {
			return v, err
		}
		if err = s.Storage.Upload(ctx, t, ws.StorageID, v.ID, i, bytes.NewReader(data), ws.ID); err != nil {
			return v, err
		}
	}
	return s.Storage.Commit(ctx, t, ws.StorageID, v.ID, ws.ID)
}

func (s *Server) captureAllocated(ctx context.Context, ws workspace.Record, op workspace.Operation, worker workspace.Worker) (api.WorkspaceManifest, error) {
	t, err := s.workspaceStorageTenant(ctx, ws.Tenant)
	if err != nil {
		return api.WorkspaceManifest{}, err
	}
	if existing, err := s.Storage.VersionByKey(ctx, t, ws.StorageID, op.ID); err == nil {
		return *existing.Manifest, nil
	} else if !api.IsCode(err, api.CodeNotFound) {
		return api.WorkspaceManifest{}, err
	}
	var out api.WorkspaceManifest
	err = worker.CaptureFiles(ctx, ws.Directory, func(m api.WorkspaceManifest, read func(api.WorkspaceFile) ([]byte, error)) error {
		current, err := s.Workspaces.Load(ctx, ws.Tenant, ws.ID)
		if err != nil {
			return err
		}
		if current.Generation != op.Generation || current.OperationID != op.ID || !s.now().Before(op.LeaseUntil) {
			return api.Errorf(api.CodeConflict, "workspace writer generation changed before capture")
		}
		v, err := s.writeWorkspaceVersion(ctx, t, ws, op.ID, m, read)
		if err == nil {
			out = *v.Manifest
		}
		return err
	})
	return out, err
}

func (s *Server) restoreAllocated(ctx context.Context, ws workspace.Record, op workspace.Operation, worker workspace.Worker) (int64, error) {
	t, a, err := s.boundWorkspaceHome(ctx, ws)
	if err != nil {
		return 0, err
	}
	var v api.StorageVersion
	versionID := a.CurrentVersion
	if ws.Checkpoint != nil {
		v, err = s.Storage.VersionByKey(ctx, t, ws.StorageID, ws.Checkpoint.ID)
		if err != nil {
			return 0, err
		}
		versionID = v.ID
	}
	if versionID != "" {
		v, err = s.Storage.VersionFrom(ctx, t, ws.StorageID, versionID, op.ReadCopy)
	} else {
		v, err = s.latestAllocatedVersion(ctx, t, ws, a)
	}
	if err != nil {
		return 0, err
	}
	if v.ID == "" {
		if op.ReadCopy != "" {
			return 0, api.Errorf(api.CodeConflict, "an empty allocation has no verified read copy")
		}
		return worker.RestoreFiles(ctx, ws.Directory, *v.Manifest, nil)
	}
	return worker.RestoreFiles(ctx, ws.Directory, *v.Manifest, func(index int) ([]byte, error) {
		data, _, _, err := s.Storage.DownloadFrom(ctx, t, ws.StorageID, v.ID, index, op.ReadCopy)
		return data, err
	})
}

func (s *Server) latestAllocatedVersion(ctx context.Context, t storage.Tenant, ws workspace.Record, a api.StorageAllocation) (api.StorageVersion, error) {
	if a.CurrentVersion != "" {
		return s.Storage.Version(ctx, t, ws.StorageID, a.CurrentVersion)
	}
	if ws.Seed == nil {
		m := api.WorkspaceManifest{Version: 1, Files: []api.WorkspaceFile{}}
		return api.StorageVersion{Manifest: &m}, nil
	}
	seed, err := s.Workspaces.Seed(ctx, ws.Tenant, *ws.Seed)
	if err != nil {
		return api.StorageVersion{}, err
	}
	if seed.PublishedAt == nil {
		return api.StorageVersion{}, api.Errorf(api.CodeConflict, "workspace seed is not published")
	}
	return s.writeWorkspaceVersion(ctx, t, ws, "seed-"+ws.ID, seed.Manifest, func(f api.WorkspaceFile) ([]byte, error) {
		return s.Workspaces.ReadCommittedBlob(ctx, ws.Tenant, f)
	})
}

func (s *Server) workspaceComputeLocality(ctx context.Context, t storage.Tenant, a api.StorageAllocation, target api.Pool) (api.StorageLocality, error) {
	out := api.StorageLocality{ComputePool: target.Name, ComputeRegion: target.Region, StorageRegion: a.Home.Region, Options: []api.StorageLocalityOption{}}
	if target.Region != "" {
		cross := !strings.EqualFold(target.Region, storage.StorageRegion(a.Home))
		out.CrossRegion = &cross
	}
	if cloud := target.Labels["cloud"]; cloud != "" && (a.Home.Provider == "gcs" || a.Home.Provider == "azure") {
		home := a.Home.Provider
		if home == "gcs" {
			home = "gcp"
		}
		cross := !strings.EqualFold(cloud, home)
		out.CrossCloud = &cross
	}
	keep := api.StorageLocalityOption{Mode: "keep", Pool: a.Home, Eligible: true}
	home := a.Home
	home.Enabled = true
	if err := s.storageDestinationAllowed(ctx, t, a, home); err != nil {
		if !api.IsCode(err, api.CodeNoEligiblePool) {
			return out, err
		}
		keep.Eligible = false
		keep.Reasons = append(keep.Reasons, api.AsError(err).Details["reasons"])
	}
	if a.CoLocation == "require" && (out.CrossRegion == nil || *out.CrossRegion) {
		keep.Eligible = false
		keep.Reasons = append(keep.Reasons, "compute co-location is required")
	}
	out.Options = append(out.Options, keep)
	for _, p := range s.Storage.Pools() {
		if p.Name == a.Home.Name || target.Region == "" || !strings.EqualFold(target.Region, storage.StorageRegion(p)) {
			continue
		}
		option := api.StorageLocalityOption{Pool: p, Eligible: true}
		if err := s.storageDestinationAllowed(ctx, t, a, p); err != nil {
			if !api.IsCode(err, api.CodeNoEligiblePool) {
				return out, err
			}
			option.Eligible = false
			option.Reasons = []string{api.AsError(err).Details["reasons"]}
		}
		option.Mode = "move"
		out.Options = append(out.Options, option)
		option.Mode = "read-only-copy"
		if a.CoLocation == "require" {
			option.Eligible = false
			option.Reasons = append(option.Reasons, "co-location requires the writable home")
		}
		if a.CurrentVersion == "" {
			option.Eligible = false
			option.Reasons = append(option.Reasons, "no committed version to replicate")
		}
		out.Options = append(out.Options, option)
	}
	return out, nil
}
