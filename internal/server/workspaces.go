package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/id"
	"github.com/different-ai/differently/internal/policy"
	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/api"
)

func (s *Server) workspaceRoutes(authed func(string, handlerFunc), public func(string, http.HandlerFunc)) {
	authed("POST /v1/workspace-seeds", s.workspaceBeginSeed)
	authed("GET /v1/workspace-seeds/{name}/{version}", s.workspaceSeed)
	authed("POST /v1/workspace-seeds/{name}/{version}/complete", s.workspacePublishSeed)
	authed("POST /v1/workspaces", s.workspaceCreate)
	authed("GET /v1/workspaces", s.workspaceList)
	authed("GET /v1/workspaces/{workspace}", s.workspaceGet)
	authed("GET /v1/workspaces/{workspace}/operations/{operation}", s.workspaceGetOperation)
	authed("GET /v1/workspaces/{workspace}/checkpoint", s.workspaceGetManifest)
	authed("GET /v1/workspaces/{workspace}/usage", s.workspaceGetUsage)
	authed("DELETE /v1/workspaces/{workspace}/storage", s.workspaceDetachStorage)
	for _, kind := range []string{"attach", "checkpoint", "move", "recover", "open"} {
		authed("POST /v1/workspaces/{workspace}/"+kind, s.workspaceStart(kind))
	}
	public("POST /v1/workspace-transfers/{project}/{workspace}/{operation}/complete", s.workspaceCallback)
}

func workspaceStorageError(err error) error {
	switch {
	case errors.Is(err, workspace.ErrMissing):
		return api.Errorf(api.CodeNotFound, "workspace resource not found")
	case errors.Is(err, workspace.ErrChanged):
		return api.Errorf(api.CodeConflict, "workspace changed concurrently; retry")
	default:
		return err
	}
}

func (s *Server) workspaceTenant(r *http.Request, p auth.Principal, scope, project string) (workspace.Tenant, error) {
	if err := p.Require(scope); err != nil {
		return workspace.Tenant{}, err
	}
	if s.Workspaces == nil {
		return workspace.Tenant{}, api.Errorf(api.CodeUnsupportedOperation, "workspace storage is disabled")
	}
	if project == "" {
		project = r.URL.Query().Get("projectId")
	}
	org, prj, err := s.resolveProject(r.Context(), p, project)
	return workspace.Tenant{Org: org.ID, Project: prj.ID}, err
}

func (s *Server) workspaceBeginSeed(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req api.WorkspaceSeedRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	t, err := s.workspaceTenant(r, p, auth.ScopeSandboxesWrite, req.ProjectID)
	if err != nil {
		return err
	}
	if !workspace.SafeLabel(req.Name) || !workspace.SafeLabel(req.Version) {
		return api.Errorf(api.CodeInvalidRequest, "seed name and version must be lowercase labels")
	}
	manifest, err := workspace.Normalize(req.Manifest)
	if err != nil {
		return err
	}
	rec, err := s.Workspaces.BeginSeed(r.Context(), t, req.WorkspaceSeedRef, manifest)
	if err != nil {
		return workspaceStorageError(err)
	}
	out := api.WorkspaceSeedUpload{Seed: rec.WorkspaceSeed}
	if rec.PublishedAt == nil {
		out.Uploads, err = s.Workspaces.UploadPlan(r.Context(), t, rec.OperationID, rec.Manifest, true)
		if err != nil {
			return workspaceStorageError(err)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
	return nil
}

func seedRef(r *http.Request) (api.WorkspaceSeedRef, error) {
	ref := api.WorkspaceSeedRef{Name: r.PathValue("name"), Version: r.PathValue("version")}
	if !workspace.SafeLabel(ref.Name) || !workspace.SafeLabel(ref.Version) {
		return ref, api.Errorf(api.CodeNotFound, "workspace seed not found")
	}
	return ref, nil
}

func (s *Server) workspaceSeed(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	t, err := s.workspaceTenant(r, p, auth.ScopeSandboxesRead, "")
	if err != nil {
		return err
	}
	ref, err := seedRef(r)
	if err != nil {
		return err
	}
	rec, err := s.Workspaces.Seed(r.Context(), t, ref)
	if err != nil {
		return workspaceStorageError(err)
	}
	if rec.PublishedAt == nil {
		return api.Errorf(api.CodeNotFound, "workspace seed is not published")
	}
	writeJSON(w, http.StatusOK, rec.WorkspaceSeed)
	return nil
}

func (s *Server) workspacePublishSeed(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	t, err := s.workspaceTenant(r, p, auth.ScopeSandboxesWrite, "")
	if err != nil {
		return err
	}
	ref, err := seedRef(r)
	if err != nil {
		return err
	}
	rec, err := s.Workspaces.PublishSeed(r.Context(), t, ref, s.now())
	if err != nil {
		return workspaceStorageError(err)
	}
	writeJSON(w, http.StatusOK, rec.WorkspaceSeed)
	return nil
}

func (s *Server) workspaceCreate(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req api.WorkspaceCreateRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	t, err := s.workspaceTenant(r, p, auth.ScopeSandboxesWrite, req.ProjectID)
	if err != nil {
		return err
	}
	if !workspace.ValidDirectory(req.Directory) || req.Template == "" || hasControl(req.Template) {
		return api.Errorf(api.CodeInvalidRequest, "provide a clean absolute workspace directory and a sandbox template")
	}
	if err := req.Metadata.Validate(); err != nil {
		return err
	}
	if req.CheckpointIntervalSeconds != 0 && (req.CheckpointIntervalSeconds < 60 || req.CheckpointIntervalSeconds > 86400) {
		return api.Errorf(api.CodeInvalidRequest, "checkpoint interval must be zero or between 60 and 86400 seconds")
	}
	if q := req.Requirements; q != nil {
		if err := validateCapabilities(q.Capabilities); err != nil {
			return err
		}
		if err := validateCapabilities(q.PreferredCapabilities); err != nil {
			return err
		}
		if pl := q.Placement; pl != nil {
			if (pl.Strategy != "" && !policy.ValidStrategy(pl.Strategy)) || (pl.External != "" && !policy.ValidExternal(pl.External)) ||
				config.ValidateAttestationNames(pl.RequiredAttestations...) != nil || config.ValidateEgressModes(pl.AllowedEgress) != nil {
				return api.Errorf(api.CodeInvalidRequest, "invalid workspace requirements.placement")
			}
		}
	}
	class := req.Classification
	if class == "" {
		class = s.Config.Defaults.Classification
	}
	if _, ok := s.Config.Classification(class); !ok {
		return api.Errorf(api.CodeInvalidRequest, "unknown workspace classification")
	}
	if req.Seed != nil {
		if !workspace.SafeLabel(req.Seed.Name) || !workspace.SafeLabel(req.Seed.Version) {
			return api.Errorf(api.CodeInvalidRequest, "invalid seed reference")
		}
		rec, err := s.Workspaces.Seed(r.Context(), t, *req.Seed)
		if err != nil {
			return workspaceStorageError(err)
		}
		if rec.PublishedAt == nil {
			return api.Errorf(api.CodeInvalidState, "workspace seed is not published")
		}
	}
	if _, defined, err := s.Scheduler.Template(r.Context(), req.Template); err != nil {
		return s.placementUnavailable(err)
	} else if !defined {
		return api.Errorf(api.CodeInvalidRequest, "workspace requires a configured portable template")
	}
	out := workspace.Record{Tenant: t, Workspace: api.Workspace{
		ID: id.New("wsp"), ProjectID: t.Project, Template: req.Template, Directory: req.Directory, StorageID: req.StorageID,
		Classification: class, Seed: req.Seed, Requirements: req.Requirements, Metadata: req.Metadata, CheckpointIntervalSeconds: req.CheckpointIntervalSeconds, Status: "detached",
	}}
	if out.StorageID != "" {
		out, err = s.createBoundWorkspace(r, p, out)
	} else {
		err = workspaceStorageError(s.Workspaces.Create(r.Context(), out))
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, out.Workspace)
	return nil
}

func (s *Server) workspaceList(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	t, err := s.workspaceTenant(r, p, auth.ScopeSandboxesRead, "")
	if err != nil {
		return err
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 100 {
			return api.Errorf(api.CodeInvalidRequest, "limit must be between 1 and 100")
		}
	}
	cursor := r.URL.Query().Get("cursor")
	if cursor != "" && !workspace.SafeLabel(cursor) {
		return api.Errorf(api.CodeInvalidRequest, "invalid workspace cursor")
	}
	items, next, err := s.Workspaces.List(r.Context(), t, limit, cursor)
	if err != nil {
		return workspaceStorageError(err)
	}
	writeJSON(w, http.StatusOK, api.List[api.Workspace]{Items: items, NextCursor: next})
	return nil
}

func (s *Server) workspaceRecord(r *http.Request, p auth.Principal, scope string) (workspace.Record, error) {
	t, err := s.workspaceTenant(r, p, scope, "")
	if err != nil {
		return workspace.Record{}, err
	}
	wid := r.PathValue("workspace")
	if !workspace.SafeLabel(wid) {
		return workspace.Record{}, api.Errorf(api.CodeNotFound, "workspace not found")
	}
	rec, err := s.Workspaces.Load(r.Context(), t, wid)
	return rec, workspaceStorageError(err)
}

func (s *Server) workspaceGet(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	ws, err := s.workspaceRecord(r, p, auth.ScopeSandboxesRead)
	if err != nil {
		return err
	}
	if ws.OperationID == "" && ws.SandboxID != "" {
		rec, err := s.Store.GetSandbox(r.Context(), ws.SandboxID)
		if api.IsCode(err, api.CodeNotFound) || err == nil && rec.Status.Terminal() {
			ws.Status = "detached"
		}
	}
	writeJSON(w, http.StatusOK, ws.Workspace)
	return nil
}

func (s *Server) workspaceGetOperation(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	ws, err := s.workspaceRecord(r, p, auth.ScopeSandboxesRead)
	if err != nil {
		return err
	}
	op, ok := ws.Operations[r.PathValue("operation")]
	if !ok {
		return api.Errorf(api.CodeNotFound, "workspace operation not found")
	}
	writeJSON(w, http.StatusOK, op.WorkspaceOperation)
	return nil
}

func (s *Server) workspaceGetManifest(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	ws, err := s.workspaceRecord(r, p, auth.ScopeSandboxesRead)
	if err != nil {
		return err
	}
	if ws.StorageID != "" && s.Storage != nil {
		if err := p.Require(auth.ScopeStorageRead); err != nil {
			return err
		}
		t, err := s.workspaceStorageTenant(r.Context(), ws.Tenant)
		if err != nil {
			return err
		}
		a, err := s.Storage.Get(r.Context(), t, ws.StorageID)
		if err != nil {
			return err
		}
		if a.CurrentVersion != "" {
			v, err := s.Storage.Version(r.Context(), t, ws.StorageID, a.CurrentVersion)
			return storageReply(w, 200, v.Manifest, err)
		}
	}
	manifest, err := s.Workspaces.Latest(r.Context(), ws)
	if err != nil {
		return workspaceStorageError(err)
	}
	writeJSON(w, http.StatusOK, manifest)
	return nil
}

func (s *Server) workspaceGetUsage(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	if err := p.Require(auth.ScopeUsageRead); err != nil {
		return err
	}
	ws, err := s.workspaceRecord(r, p, auth.ScopeSandboxesRead)
	if err != nil {
		return err
	}
	if ws.StorageID != "" && s.Storage != nil {
		if err := p.Require(auth.ScopeStorageRead); err != nil {
			return err
		}
		t, err := s.workspaceStorageTenant(r.Context(), ws.Tenant)
		if err != nil {
			return err
		}
		a, err := s.Storage.Get(r.Context(), t, ws.StorageID)
		if err != nil {
			return err
		}
		usage := api.WorkspaceUsage{WorkspaceID: ws.ID, ProjectID: ws.Project, SandboxID: ws.SandboxID, Metadata: ws.Metadata,
			StorageID: a.ID, Storage: &a.Usage, LogicalBytes: a.Usage.LogicalBytes, RetainedBytes: a.Usage.RetainedBytes,
			UploadedBytes: a.Usage.UploadedBytes, LastCheckpointAt: a.LastVerifiedAt}
		if a.CurrentVersion != "" {
			v, err := s.Storage.Version(r.Context(), t, ws.StorageID, a.CurrentVersion)
			if err != nil {
				return err
			}
			usage.Files = len(v.Manifest.Files)
		}
		for _, op := range ws.Operations {
			usage.RestoredBytes += op.RestoredBytes
		}
		return storageReply(w, 200, usage, nil)
	}
	usage, err := s.Workspaces.Usage(r.Context(), ws)
	if err != nil {
		return workspaceStorageError(err)
	}
	writeJSON(w, http.StatusOK, usage)
	return nil
}

type workspaceCompletion struct {
	Generation int64                 `json:"generation"`
	Manifest   api.WorkspaceManifest `json:"manifest"`
}

func (s *Server) workspaceCallback(w http.ResponseWriter, r *http.Request) {
	deny := api.Errorf(api.CodeUnauthenticated, "invalid workspace transfer credential")
	token, granted := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if s.Workspaces == nil || !granted || len(token) != 48 ||
		!workspace.SafeLabel(r.PathValue("workspace")) || !workspace.SafeLabel(r.PathValue("operation")) {
		writeErr(w, r, deny)
		return
	}
	project, err := s.Store.GetProject(r.Context(), r.PathValue("project"))
	if err != nil {
		writeErr(w, r, deny)
		return
	}
	t := workspace.Tenant{Org: project.OrgID, Project: project.ID}
	rec, err := s.Workspaces.Load(r.Context(), t, r.PathValue("workspace"))
	if err != nil || rec.StorageID != "" || !workspace.CheckToken(rec.Operations[r.PathValue("operation")].TokenHash, token) {
		writeErr(w, r, deny)
		return
	}
	var req workspaceCompletion
	if err = decode(r, &req); err != nil {
		writeErr(w, r, err)
		return
	}
	op, err := s.completeWorkspace(r.Context(), rec, r.PathValue("operation"), token, req)
	if err != nil {
		writeErr(w, r, workspaceStorageError(err))
		return
	}
	writeJSON(w, http.StatusOK, op.WorkspaceOperation)
}

const workspaceLease = 3 * time.Minute
