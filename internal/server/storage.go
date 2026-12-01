package server

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/internal/policy"
	"github.com/different-ai/differently/internal/storage"
	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/api"
)

func (s *Server) storageRoutes(authed func(string, handlerFunc)) {
	authed("GET /v1/storage/pools", s.storagePools)
	authed("POST /v1/storage/pools/{pool}/verify", s.storageVerify)
	authed("POST /v1/storage/preview", s.storagePreview)
	authed("GET /v1/storage/usage", s.storageUsage)
	authed("POST /v1/storage/allocations", s.storageCreate)
	authed("GET /v1/storage/allocations", s.storageList)
	for path, action := range map[string]storageHandler{
		"GET /": s.storageGet, "PATCH /": s.storageUpdate, "DELETE /": s.storageRelease,
		"POST /versions": s.storageBegin, "GET /versions": s.storageVersions,
		"GET /versions/{version}": s.storageVersion, "DELETE /versions/{version}": s.storageAbort,
		"POST /versions/{version}/commit":       s.storageCommit,
		"PUT /versions/{version}/files/{index}": s.storageUpload,
		"GET /versions/{version}/files/{index}": s.storageDownload,
		"POST /migrations":                      s.storageMigrate, "POST /replicas": s.storageReplica,
		"GET /operations/{operation}": s.storageOperation, "DELETE /operations/{operation}": s.storageCancel,
		"DELETE /copies/{copy}": s.storageDeleteCopy,
	} {
		method, rest, _ := strings.Cut(path, " ")
		if rest == "/" {
			rest = ""
		}
		scope := auth.ScopeStorageWrite
		if method == http.MethodGet {
			scope = auth.ScopeStorageRead
		}
		authed(method+" /v1/storage/allocations/{allocation}"+rest, s.storageScoped(scope, action))
	}
}

type storageHandler func(http.ResponseWriter, *http.Request, storage.Tenant, string) error

func (s *Server) storageScoped(scope string, fn storageHandler) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
		t, err := s.storageTenant(r, p, scope, "")
		if err != nil {
			return err
		}
		w.Header().Set("Cache-Control", "no-store")
		return fn(w, r, t, r.PathValue("allocation"))
	}
}

func (s *Server) storageTenant(r *http.Request, p auth.Principal, scope, project string) (storage.Tenant, error) {
	if err := p.Require(scope); err != nil {
		return storage.Tenant{}, err
	}
	if s.Storage == nil {
		return storage.Tenant{}, api.Errorf(api.CodeUnsupportedOperation, "storage allocations are disabled")
	}
	if project == "" {
		project = r.URL.Query().Get("projectId")
	}
	org, proj, err := s.resolveProject(r.Context(), p, project)
	return storage.Tenant{Org: org.ID, Project: proj.ID, Limit: proj.Quota.MaxStorageBytes}, err
}

func (s *Server) storagePools(w http.ResponseWriter, _ *http.Request, p auth.Principal) error {
	if err := p.Require(auth.ScopeStorageRead); err != nil {
		return err
	}
	if s.Storage == nil {
		return api.Errorf(api.CodeUnsupportedOperation, "storage allocations are disabled")
	}
	writeJSON(w, 200, api.List[api.StoragePool]{Items: s.Storage.Pools()})
	return nil
}

func (s *Server) storageVerify(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	if err := p.Require(auth.ScopeAdmin); err != nil {
		return err
	}
	if s.Storage == nil {
		return api.Errorf(api.CodeUnsupportedOperation, "storage allocations are disabled")
	}
	if err := s.Storage.Verify(r.Context(), r.PathValue("pool")); err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"verifiedAt": s.now(), "pool": r.PathValue("pool")})
	return nil
}

func (s *Server) storagePolicies(ctx context.Context, t storage.Tenant) ([]api.PlacementPolicy, error) {
	rules, err := s.Scheduler.Policies(ctx, t.Org, t.Project)
	if err != nil {
		return nil, s.placementUnavailable(err)
	}
	return rules, nil
}

func (s *Server) storageDestinationAllowed(ctx context.Context, t storage.Tenant, a api.StorageAllocation, target api.StoragePool) error {
	rules, err := s.storagePolicies(ctx, t)
	if err != nil {
		return err
	}
	requirements := a.Placement
	requirements.Pool = ""
	result := storage.Place([]api.StoragePool{target}, api.StoragePlacement{StorageRequirements: requirements}, rules, nil)
	if result.Selected == nil {
		return api.Errorf(api.CodeNoEligiblePool, "destination refused by storage policy").With("reasons", strings.Join(result.Candidates[0].Reasons, "; "))
	}
	return nil
}

func (s *Server) storagePlacement(ctx context.Context, p auth.Principal, t storage.Tenant, req api.StoragePlacement) (api.StoragePlacementResult, error) {
	if err := storage.ValidatePlacement(req); err != nil {
		return api.StoragePlacementResult{}, err
	}
	rules, err := s.storagePolicies(ctx, t)
	if err != nil {
		return api.StoragePlacementResult{}, err
	}
	compute := []storage.ComputeCandidate{}
	if req.Compute != nil || req.ComputePool != "" {
		if err := p.Require(auth.ScopeSandboxesWrite); err != nil {
			return api.StoragePlacementResult{}, err
		}
	}
	switch {
	case req.Compute != nil:
		joint := *req.Compute
		if joint.ProjectID != "" && joint.ProjectID != t.Project {
			return api.StoragePlacementResult{}, api.Errorf(api.CodeInvalidRequest, "compute and storage must use the same project")
		}
		joint.ProjectID = t.Project
		rec, err := s.buildSandbox(ctx, p, joint)
		if err != nil {
			return api.StoragePlacementResult{}, err
		}
		active, err := s.Store.PoolActive(ctx)
		if err != nil {
			return api.StoragePlacementResult{}, err
		}
		in, err := s.Scheduler.PlacementInput(ctx, rec, active)
		if err != nil {
			return api.StoragePlacementResult{}, s.placementUnavailable(err)
		}
		result := policy.Decide(in)
		region := make(map[string]string)
		for _, v := range in.Pools {
			region[v.Pool.Name] = v.Pool.Region
		}
		candidates := slices.Clone(result.Decision.Candidates)
		slices.SortStableFunc(candidates, func(a, b api.CandidateEvaluation) int { return a.Rank - b.Rank })
		for _, c := range candidates {
			if c.Eligible {
				compute = append(compute, storage.ComputeCandidate{Pool: c.Pool, Region: region[c.Pool]})
			}
		}
	case req.ComputePool != "":
		cp, err := s.Store.GetPool(ctx, req.ComputePool)
		if err == nil && cp.Enabled {
			effective := policy.Merge(policy.Input{Policies: rules, Classification: api.Classification{External: api.ExternalAllowed}})
			if len(policy.PolicyReasons(effective, cp, s.now())) == 0 {
				compute = append(compute, storage.ComputeCandidate{Pool: cp.Name, Region: cp.Region})
			}
		} else if err != nil && !api.IsCode(err, api.CodeNotFound) {
			return api.StoragePlacementResult{}, err
		}
	}
	return storage.Place(s.Storage.Pools(), req, rules, compute), nil
}

func (s *Server) storagePreview(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req api.StoragePlacementRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	t, err := s.storageTenant(r, p, auth.ScopeStorageRead, req.ProjectID)
	if err != nil {
		return err
	}
	out, err := s.storagePlacement(r.Context(), p, t, req.StoragePlacement)
	return storageReply(w, 200, out, err)
}

func (s *Server) storageCreate(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req api.StorageCreateRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	t, err := s.storageTenant(r, p, auth.ScopeStorageWrite, req.ProjectID)
	if err != nil {
		return err
	}
	req.ProjectID = t.Project
	out, err := s.storagePlacement(r.Context(), p, t, req.StoragePlacement)
	if err != nil {
		return err
	}
	a, found, err := s.Storage.Create(r.Context(), t, req, out, r.Header.Get("Idempotency-Key"))
	if err != nil {
		return err
	}
	if found {
		return storageReply(w, 200, a, nil)
	}
	s.audit(r, p, "storage.allocate", a.ID, t.Org, t.Project, map[string]string{"pool": a.Home.Name})
	return storageReply(w, 201, a, nil)
}

func (s *Server) storageList(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	t, err := s.storageTenant(r, p, auth.ScopeStorageRead, "")
	if err != nil {
		return err
	}
	q := r.URL.Query()
	limit := 50
	if v := q.Get("limit"); v != "" {
		limit, err = strconv.Atoi(v)
		if err != nil || limit < 1 || limit > 100 {
			return api.Errorf(api.CodeInvalidRequest, "limit must be between 1 and 100")
		}
	}
	out, err := s.Storage.List(r.Context(), t, q.Get("pool"), q.Get("status"), q.Get("cursor"), limit)
	return storageReply(w, 200, out, err)
}

func storageReply(w http.ResponseWriter, status int, data any, err error) error {
	if err != nil {
		return err
	}
	writeJSON(w, status, data)
	return nil
}

func (s *Server) storageGet(w http.ResponseWriter, r *http.Request, t storage.Tenant, id string) error {
	a, err := s.Storage.Get(r.Context(), t, id)
	return storageReply(w, 200, a, err)
}

func (s *Server) storageUpdate(w http.ResponseWriter, r *http.Request, t storage.Tenant, id string) error {
	var req api.StorageUpdateRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	a, err := s.Storage.Update(r.Context(), t, id, req)
	return storageReply(w, 200, a, err)
}

func (s *Server) storageRelease(w http.ResponseWriter, r *http.Request, t storage.Tenant, id string) error {
	switch r.URL.Query().Get("purge") {
	case "true":
		a, err := s.Storage.Purge(r.Context(), t, id)
		return storageReply(w, 202, a, err)
	case "", "false":
		a, err := s.Storage.Release(r.Context(), t, id)
		return storageReply(w, 202, a, err)
	default:
		return api.Errorf(api.CodeInvalidRequest, "purge must be true or false")
	}
}

func (s *Server) storageBegin(w http.ResponseWriter, r *http.Request, t storage.Tenant, id string) error {
	var req api.StorageVersionRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	v, err := s.Storage.BeginVersion(r.Context(), t, id, req, r.Header.Get("Idempotency-Key"), "")
	return storageReply(w, 201, v, err)
}

func (s *Server) storageVersions(w http.ResponseWriter, r *http.Request, t storage.Tenant, id string) error {
	v, err := s.Storage.Versions(r.Context(), t, id)
	return storageReply(w, 200, api.List[api.StorageVersion]{Items: v}, err)
}

func (s *Server) storageVersion(w http.ResponseWriter, r *http.Request, t storage.Tenant, id string) error {
	v, err := s.Storage.VersionFrom(r.Context(), t, id, r.PathValue("version"), r.URL.Query().Get("copy"))
	return storageReply(w, 200, v, err)
}

func (s *Server) storageAbort(w http.ResponseWriter, r *http.Request, t storage.Tenant, id string) error {
	err := s.Storage.Abort(r.Context(), t, id, r.PathValue("version"))
	return storageReply(w, 202, map[string]string{"status": "aborting"}, err)
}

func (s *Server) storageCommit(w http.ResponseWriter, r *http.Request, t storage.Tenant, id string) error {
	v, err := s.Storage.Commit(r.Context(), t, id, r.PathValue("version"), "")
	return storageReply(w, 200, v, err)
}

func storageIndex(r *http.Request) (int, error) {
	n, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || n < 0 {
		return 0, api.Errorf(api.CodeInvalidRequest, "file index must be nonnegative")
	}
	return n, nil
}

func (s *Server) storageUpload(w http.ResponseWriter, r *http.Request, t storage.Tenant, id string) error {
	i, err := storageIndex(r)
	if err != nil {
		return err
	}
	if r.ContentLength > workspace.MaxFileSize {
		return api.Errorf(api.CodeInvalidRequest, "upload exceeds the maximum file size")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	controller := http.NewResponseController(w)
	if controller.SetReadDeadline(time.Now().Add(45*time.Second)) == nil {
		defer controller.SetReadDeadline(time.Time{})
	}
	body := http.MaxBytesReader(w, r.Body, workspace.MaxFileSize+1)
	defer body.Close()
	return storageReply(w, 200, map[string]bool{"verified": true}, s.Storage.Upload(ctx, t, id, r.PathValue("version"), i, body, ""))
}

func (s *Server) storageDownload(w http.ResponseWriter, r *http.Request, t storage.Tenant, id string) error {
	i, err := storageIndex(r)
	if err != nil {
		return err
	}
	data, f, pool, err := s.Storage.DownloadFrom(r.Context(), t, id, r.PathValue("version"), i, r.URL.Query().Get("copy"))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(f.Size, 10))
	w.Header().Set("X-Differently-SHA256", f.SHA256)
	w.Header().Set("X-Differently-Storage-Pool", pool)
	w.WriteHeader(200)
	_, _ = w.Write(data)
	return nil
}

func (s *Server) storageMigrate(w http.ResponseWriter, r *http.Request, t storage.Tenant, id string) error {
	var req api.StorageMigrationRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	op, err := s.Storage.StartCopy(r.Context(), t, id, "migrate", req.Pool, req.SourceRetention, false, r.Header.Get("Idempotency-Key"))
	return storageReply(w, 202, op, err)
}
func (s *Server) storageReplica(w http.ResponseWriter, r *http.Request, t storage.Tenant, id string) error {
	var req api.StorageReplicaRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	op, err := s.Storage.StartCopy(r.Context(), t, id, "replica", req.Pool, "", req.FallbackHome, r.Header.Get("Idempotency-Key"))
	return storageReply(w, 202, op, err)
}
func (s *Server) storageOperation(w http.ResponseWriter, r *http.Request, t storage.Tenant, id string) error {
	op, err := s.Storage.Operation(r.Context(), t, id, r.PathValue("operation"))
	return storageReply(w, 200, op, err)
}
func (s *Server) storageCancel(w http.ResponseWriter, r *http.Request, t storage.Tenant, id string) error {
	return storageReply(w, 202, map[string]string{"status": "cancelling"}, s.Storage.CancelCopy(r.Context(), t, id, r.PathValue("operation")))
}
func (s *Server) storageDeleteCopy(w http.ResponseWriter, r *http.Request, t storage.Tenant, id string) error {
	return storageReply(w, 202, map[string]string{"status": "deleting"}, s.Storage.DeleteCopy(r.Context(), t, id, r.PathValue("copy")))
}
func (s *Server) RunStorage(ctx context.Context) {
	if s.Storage != nil {
		s.Storage.Run(ctx, func(ctx context.Context, project string) (int64, error) {
			p, err := s.Store.GetProject(ctx, project)
			return p.Quota.MaxStorageBytes, err
		})
	}
}

func (s *Server) storageUsage(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	t, err := s.storageTenant(r, p, auth.ScopeStorageRead, "")
	if err != nil {
		return err
	}
	out, err := s.Storage.Usage(r.Context(), t)
	return storageReply(w, 200, out, err)
}
