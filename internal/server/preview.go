package server

import (
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"

	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/internal/policy"
	"github.com/different-ai/differently/internal/scheduler"
	"github.com/different-ai/differently/internal/storage"
	"github.com/different-ai/differently/internal/store"
	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/api"
)

// previewSandbox answers what POST /v1/sandboxes would do with the same body
// now, for count sandboxes like it. It runs the same validation, placement
// policy and admission quotas as create, and changes nothing: no record, no
// queue entry, no audit event and no scheduler wake.
//
// A request create would reject as malformed, or for a project the key cannot
// use, fails the same way here. A refusal by placement or by a quota is an
// answer, not an error: it comes back in the preview with the error create
// would return.
func (s *Server) previewSandbox(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	// Only a key that could create the sandbox may ask where it would go.
	if err := p.Require(auth.ScopeSandboxesWrite); err != nil {
		return err
	}
	var req api.PreviewSandboxRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	count := req.Count
	switch {
	case count == 0:
		count = 1
	case count < 0 || count > api.MaxPreviewCount:
		return api.Errorf(api.CodeInvalidRequest, "count must be between 1 and %d", api.MaxPreviewCount)
	}
	ctx := r.Context()
	var allocated api.StorageAllocation
	var storageTenant storage.Tenant
	if req.WorkspaceID != "" {
		if err := p.Require(auth.ScopeStorageRead); err != nil {
			return err
		}
		if s.Workspaces == nil || s.Storage == nil {
			return api.Errorf(api.CodeUnsupportedOperation, "workspace allocations are disabled")
		}
		org, project, err := s.resolveProject(ctx, p, req.ProjectID)
		if err != nil {
			return err
		}
		ws, err := s.Workspaces.Load(ctx, workspace.Tenant{Org: org.ID, Project: project.ID}, req.WorkspaceID)
		if err != nil {
			return workspaceStorageError(err)
		}
		if ws.StorageID == "" {
			return api.Errorf(api.CodeInvalidRequest, "workspace does not have a storage allocation")
		}
		if (req.Template != "" && req.Template != ws.Template) || (req.Classification != "" && req.Classification != ws.Classification) {
			return api.Errorf(api.CodeInvalidRequest, "workspace requires its configured template and classification")
		}
		req.ProjectID, req.Template, req.Classification = project.ID, ws.Template, ws.Classification
		storageTenant = storage.Tenant{Org: org.ID, Project: project.ID, Limit: project.Quota.MaxStorageBytes}
		allocated, err = s.Storage.Get(ctx, storageTenant, ws.StorageID)
		if err != nil {
			return err
		}
	}
	rec, err := s.buildSandbox(ctx, p, req.CreateSandboxRequest)
	if err != nil {
		return err
	}
	if allocated.ID != "" {
		rec.WorkspaceID, rec.WorkspaceStorage = req.WorkspaceID, true
	}
	org, err := s.Store.GetOrg(ctx, rec.OrgID)
	if err != nil {
		return err
	}
	proj, err := s.Store.GetProject(ctx, rec.ProjectID)
	if err != nil {
		return err
	}
	active, _ := s.Store.PoolActive(ctx)
	in, err := s.Scheduler.PlacementInput(ctx, rec, active)
	if err != nil {
		return s.placementUnavailable(err)
	}
	res := policy.Decide(in)
	if allocated.ID != "" && allocated.CoLocation != "" {
		if local, ok := workspaceLocalCompute(in, allocated); ok {
			if allocated.CoLocation == "require" {
				res = local
			} else if local.Decision.Outcome == "placed" {
				res.Decision.Pool, res.Decision.Selected = local.Decision.Pool, local.Decision.Selected
				res.Decision.Outcome = local.Decision.Outcome
				res.Decision.Reason = "preferred compute in the writable storage region"
			}
		}
	}
	out := api.SandboxPreview{
		Count:    count,
		Decision: res.Decision,
		Resolved: api.ResolvedSandbox{
			Template: rec.Template, Profile: rec.Profile, Resources: rec.Resources, Capabilities: rec.Capabilities,
			PreferredCapabilities: rec.PreferredCapabilities, Classification: rec.Classification, TTLSeconds: rec.TTLSeconds, ProjectID: rec.ProjectID,
		},
	}
	if allocated.ID != "" {
		computePool := res.Decision.Pool
		if computePool == "" {
			for _, candidate := range res.Decision.Candidates {
				if candidate.Eligible {
					computePool = candidate.Pool
					break
				}
			}
		}
		for _, candidate := range in.Pools {
			if candidate.Pool.Name != computePool {
				continue
			}
			locality, err := s.workspaceComputeLocality(ctx, storageTenant, allocated, candidate.Pool)
			if err != nil {
				return err
			}
			out.StorageLocality = &locality
			if allocated.CoLocation == "require" && !strings.EqualFold(locality.ComputeRegion, storage.StorageRegion(allocated.Home)) {
				out.Refusal = api.Errorf(api.CodeNoEligiblePool, "selected compute location requires moving the writable home before attach")
				writeJSON(w, http.StatusOK, out)
				return nil
			}
			if len(locality.Options) > 0 && !locality.Options[0].Eligible {
				out.Refusal = api.Errorf(api.CodeNoEligiblePool, "the writable storage home is no longer eligible; select an approved migration destination")
				writeJSON(w, http.StatusOK, out)
				return nil
			}
			break
		}
	}
	if res.Err != nil {
		out.Refusal = res.Err
		writeJSON(w, http.StatusOK, out)
		return nil
	}

	// Admission: the same checks AdmitSandbox makes, once per request, with
	// each accepted request joining the queue the next one is judged against.
	orgUse, err := s.Store.Usage(ctx, org.ID, "")
	if err != nil {
		return err
	}
	projUse, err := s.Store.Usage(ctx, org.ID, proj.ID)
	if err != nil {
		return err
	}
	for out.Accepted < count {
		err := store.CheckAdmission("organization", orgUse, org.Quota, rec.Resources, rec.TTLSeconds)
		if err == nil {
			err = store.CheckAdmission("project", projUse, proj.Quota, rec.Resources, rec.TTLSeconds)
		}
		if err != nil {
			out.Refusal = api.AsError(err)
			break
		}
		orgUse.Queued++
		projUse.Queued++
		out.Accepted++
	}

	// Starting: a sandbox leaves the queue when a pool that can take it has
	// room and the tenant's concurrency quotas allow one more.
	if res.Decision.Outcome != "placed" {
		if out.Accepted > 0 {
			out.Waits = scheduler.WaitReason(res.Decision)
		}
		writeJSON(w, http.StatusOK, out)
		return nil
	}
	room := poolRoom(in.Pools, res.Decision.Candidates, rec.Resources)
	for out.StartNow < min(out.Accepted, room) {
		err := store.CheckActivation("organization", orgUse, org.Quota, rec.Resources)
		if err == nil {
			err = store.CheckActivation("project", projUse, proj.Quota, rec.Resources)
		}
		if err != nil {
			out.Waits = api.AsError(err).Message + ": the rest queue until running sandboxes end"
			break
		}
		for _, u := range []*api.QuotaUsage{&orgUse, &projUse} {
			u.ActiveSandboxes++
			u.CPU += rec.Resources.CPU
			u.MemoryMiB += rec.Resources.MemoryMiB
			u.DiskGiB += rec.Resources.DiskGiB
		}
		out.StartNow++
	}
	if out.Waits == "" && out.StartNow < out.Accepted {
		out.Waits = fmt.Sprintf("the pools that can take this have room for %d more now: the rest queue until slots free up", room)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// poolRoom estimates how many sandboxes of r the pools that can take one now
// would take before they fill: free concurrency slots, and free CPU and
// memory on pools that report a bound. A pool with neither counts as
// unbounded. An external pool held for overflow counts too: it takes work
// once the private pools are full.
func poolRoom(views []policy.PoolView, cands []api.CandidateEvaluation, r api.Resources) int {
	ready := map[string]bool{}
	for _, c := range cands {
		ready[c.Pool] = c.Eligible && c.HasCapacity
	}
	total := 0
	for _, pv := range views {
		if !ready[pv.Pool.Name] {
			continue
		}
		n := math.MaxInt32
		if pv.Pool.MaxConcurrency > 0 {
			n = max(0, pv.Pool.MaxConcurrency-pv.Active)
		}
		if c := pv.Capacity; c.Bounded {
			if r.CPU > 0 {
				n = min(n, c.FreeCPU/r.CPU)
			}
			if r.MemoryMiB > 0 {
				n = min(n, c.FreeMemoryMiB/r.MemoryMiB)
			}
		}
		if n == math.MaxInt32 {
			return math.MaxInt32
		}
		total += n
	}
	return total
}

// Evaluate a locality-constrained choice through the ordinary sandbox policies.
func workspaceLocalCompute(in policy.Input, a api.StorageAllocation) (policy.Result, bool) {
	region := storage.StorageRegion(a.Home)
	if region == "" {
		return policy.Result{}, false
	}
	var placement api.Placement
	if in.Sandbox.Placement != nil {
		placement = *in.Sandbox.Placement
		if len(placement.Regions) > 0 && !slices.ContainsFunc(placement.Regions, func(r string) bool { return strings.EqualFold(r, region) }) {
			return policy.Result{}, false
		}
	}
	for _, pool := range in.Pools {
		if strings.EqualFold(pool.Pool.Region, region) {
			region = pool.Pool.Region
		}
	}
	placement.Regions = []string{region}
	in.Sandbox.Placement = &placement
	result := policy.Decide(in)
	return result, result.Err == nil
}
