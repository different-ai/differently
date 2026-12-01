package server

import (
	"context"
	"slices"
	"time"

	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/internal/id"
	"github.com/different-ai/differently/internal/policy"
	"github.com/different-ai/differently/internal/scheduler"
	"github.com/different-ai/differently/internal/store"
	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
)

func (s *Server) openWorkspaceStep(ctx context.Context, ws workspace.Record, op workspace.Operation) error {
	if op.Source == "" {
		if ws.Generation != 0 {
			return api.Errorf(api.CodeInvalidState, "workspace writer identity is missing; have an operator inspect it before recovery")
		}
		if ws.StorageID != "" {
			_, storage, err := s.boundWorkspaceHome(ctx, ws)
			if err != nil {
				return err
			}
			op.InitialFiles = storage.CurrentVersion != ""
		}
		if op.InitialFiles && op.InitializeEmpty {
			return api.Errorf(api.CodeInvalidState, "the storage allocation already contains a committed version; open without initializeEmpty")
		}
		if ws.Seed == nil && !op.InitialFiles && !op.InitializeEmpty {
			return api.Errorf(api.CodeInvalidState, "workspace has no seed or committed files; open with initializeEmpty=true to initialize it empty")
		}
		return s.openReplacement(ctx, ws, op, nil)
	}

	source, err := s.Store.GetSandbox(ctx, op.Source)
	if api.IsCode(err, api.CodeNotFound) || err == nil && (source.BackendRef == "" || source.WorkspaceID != ws.ID) {
		return api.Errorf(api.CodeInvalidState, "cannot confirm the original writer's backend identity; have an operator inspect it before recovery")
	}
	if err != nil {
		return s.openProgress(ctx, ws, op, "waiting to read the original sandbox record")
	}
	worker, err := s.workspaceWorker(source)
	if err != nil {
		return s.openProgress(ctx, ws, op, "cannot reach the original pool; waiting for a definitive backend response")
	}
	probe, cancel := context.WithTimeout(ctx, 12*time.Second)
	instance, err := worker.Adapter.Get(probe, worker.Ref)
	cancel()
	if api.IsCode(err, api.CodeNotFound) {
		if ws.Checkpoint == nil {
			return api.Errorf(api.CodeInvalidState, "original sandbox is gone and the workspace has no verified checkpoint; create a new workspace to start over")
		}
		return s.openReplacement(ctx, ws, op, &source)
	}
	if err != nil || (instance.Ref != "" && instance.Ref != source.BackendRef) ||
		(instance.SandboxID != "" && instance.SandboxID != source.ID) {
		return s.openProgress(ctx, ws, op, "original sandbox state is uncertain; checking the same backend before any recovery")
	}
	if source.Status.Terminal() || source.Status == api.StatusTerminating ||
		(source.ExpiresAt != nil && !s.now().Before(*source.ExpiresAt)) {
		return s.openProgress(ctx, ws, op, "waiting for the original sandbox to be confirmed gone")
	}
	if instance.State != adapter.StateRunning && instance.State != adapter.StatePaused && instance.State != adapter.StateStopped {
		return s.openProgress(ctx, ws, op, "waiting for the original sandbox to become ready or confirm it is gone")
	}
	if source.Status == api.StatusPausing {
		return s.openProgress(ctx, ws, op, "waiting for the original sandbox to complete its pause")
	}
	if op.ReadCopy != "" {
		return api.Errorf(api.CodeConflict, "a verified read copy can only be used to initialize or recover a workspace without an available writer")
	}
	selection, err := s.workspacePoolSelection(ctx, ws, op, source)
	if api.IsCode(err, api.CodeProviderUnavailable) {
		return s.openProgress(ctx, ws, op, "waiting to verify the original sandbox's placement policy")
	}
	if err != nil {
		return err
	}
	if instance.State == adapter.StateRunning {
		if err := s.confirmWorkspaceRunning(ctx, source); err != nil {
			return s.openProgress(ctx, ws, op, "the original is running; waiting to confirm its control-plane state and quota")
		}
		action, survived := "reused", "live"
		switch {
		case op.WakeAction == "resume" || (op.WakeAction == "" && source.Status == api.StatusPaused && slices.Contains(selection.EffectiveCapabilities, adapter.FeaturePauseResume)):
			action, survived = "resumed", "memory"
		case op.WakeAction == "start" || source.Status == api.StatusStopped || source.Status == api.StatusPaused:
			action, survived = "restarted", "disk"
		}
		return s.updateWorkspaceStep(ctx, ws, op, func(current *workspace.Record, item *workspace.Operation) {
			now := s.now()
			item.Status, item.FinishedAt, item.LeaseUntil, item.Progress = "succeeded", &now, time.Time{}, ""
			item.Result = openResult(*current, source, action, survived)
			item.Result.Selection = selection
			current.Status, current.OperationID = "ready", ""
		})
	}

	action, want, capability := "start", api.StatusStopped, adapter.FeatureStopStart
	if instance.State == adapter.StatePaused {
		action, want, capability = "resume", api.StatusPaused, adapter.FeaturePauseResume
	}
	if !slices.Contains(selection.EffectiveCapabilities, capability) {
		return api.Errorf(api.CodeUnsupportedOperation, "original sandbox is %s but its pool cannot %s it; inspect the original before attempting recovery", want, action)
	}
	if op.Status != "waking" || op.WakeAction != action {
		return s.updateWorkspaceStep(ctx, ws, op, func(_ *workspace.Record, item *workspace.Operation) {
			item.Status, item.WakeAction, item.LeaseUntil = "waking", action, time.Time{}
			item.Progress = "waking the original sandbox on " + source.Pool
		})
	}
	if !op.WakeAttemptAt.IsZero() && s.now().Sub(op.WakeAttemptAt) < 12*time.Second {
		return workspaceWait
	}
	if source.Status != want {
		source, err = s.recordWorkspaceSleep(ctx, source, want)
		if err != nil {
			return workspaceWait
		}
	}
	// Persist each attempt before calling the provider. A retry first reads the
	// same instance. Even if a provider finishes after its deadline the
	// workspace will not place a replacement on an ambiguous response.
	if err := s.updateWorkspaceStep(ctx, ws, op, func(_ *workspace.Record, item *workspace.Operation) {
		item.WakeAttemptAt = s.now()
	}); err != nil {
		return err
	}
	if _, err := s.transitionWithin(ctx, source, action, false); api.IsCode(err, api.CodeUnsupportedOperation) {
		return api.Errorf(api.CodeUnsupportedOperation, "original sandbox could not %s; the pool must provide a working native wake to reopen it", action)
	}
	return s.openProgress(ctx, ws, op, "waiting for the original sandbox to confirm it is running")
}

func (s *Server) openProgress(ctx context.Context, ws workspace.Record, op workspace.Operation, message string) error {
	return s.updateWorkspaceStep(ctx, ws, op, func(_ *workspace.Record, item *workspace.Operation) {
		item.Progress, item.LeaseUntil = message, time.Time{}
	})
}

func openResult(ws workspace.Record, rec store.SandboxRecord, action, preserved string) *api.WorkspaceOpenResult {
	out := &api.WorkspaceOpenResult{SandboxID: rec.ID, Pool: rec.Pool, Action: action, StatePreserved: preserved,
		ProcessesPreserved: preserved == "live" || preserved == "memory"}
	if action == "restored" && ws.Checkpoint != nil {
		out.CheckpointAt = &ws.Checkpoint.CommittedAt
	}
	if rec.Decision != nil {
		out.Selection = rec.Decision.Selected
	}
	return out
}

func (s *Server) openReplacement(ctx context.Context, ws workspace.Record, op workspace.Operation, source *store.SandboxRecord) error {
	if source != nil {
		preserveWorkspaceCeilings(&op, *source)
	}
	op.Destination = id.New("sbx")
	p := auth.Principal{OrgID: ws.Org, ProjectID: ws.Project}
	if _, _, err := s.workspaceDestination(ctx, p, ws, op); err != nil {
		return err
	}
	return s.updateWorkspaceStep(ctx, ws, op, func(_ *workspace.Record, item *workspace.Operation) {
		item.Status, item.Destination, item.LeaseUntil = "submitting", op.Destination, time.Time{}
		item.EgressCeiling, item.ExternalCeiling, item.InitialFiles = op.EgressCeiling, op.ExternalCeiling, op.InitialFiles
		item.Progress = "selecting a compatible sandbox for verified files"
	})
}

func preserveWorkspaceCeilings(op *workspace.Operation, source store.SandboxRecord) {
	ceiling := api.Egress{Mode: api.EgressUnknown}
	op.ExternalCeiling = api.ExternalNever
	if source.Decision != nil {
		if source.Decision.External != "" {
			op.ExternalCeiling = source.Decision.External
		}
		if source.Decision.Selected != nil {
			ceiling = source.Decision.Selected.Egress
		}
	}
	op.EgressCeiling = &ceiling
}

func (s *Server) workspacePoolSelection(ctx context.Context, ws workspace.Record, op workspace.Operation, source store.SandboxRecord) (*api.RuntimeSelection, error) {
	if _, _, err := s.resolveProject(ctx, auth.Principal{OrgID: ws.Org, ProjectID: ws.Project}, ws.Project); err != nil {
		return nil, err
	}
	if op.Pool != "" && op.Pool != source.Pool {
		return nil, api.Errorf(api.CodeConflict, "workspace already has an original sandbox on %s; use a managed move to change pools", source.Pool)
	}
	if requested := op.Resources; requested != nil &&
		(requested.CPU > 0 && requested.CPU != source.Resources.CPU ||
			requested.MemoryMiB > 0 && requested.MemoryMiB != source.Resources.MemoryMiB ||
			requested.DiskGiB > 0 && requested.DiskGiB != source.Resources.DiskGiB) {
		return nil, api.Errorf(api.CodeConflict, "original sandbox has a different size; use a managed move to change resources")
	}
	storageRegion, err := s.workspaceStorageRegion(ctx, ws)
	if err != nil {
		return nil, err
	}
	source.StorageHomeRegion, source.WorkspaceStorage = storageRegion, ws.StorageID != ""
	in, err := s.Scheduler.PlacementInput(ctx, source, nil)
	if err != nil {
		return nil, s.placementUnavailable(err)
	}
	for _, pool := range in.Pools {
		if pool.Pool.Name != source.Pool {
			continue
		}
		if source.Region != "" {
			pool.Pool.Region = source.Region
		}
		if source.Trust == api.TrustExternal {
			pool.Pool.Trust = api.TrustExternal
		}
		// Evaluate security constraints against the configuration that actually
		// booted. Capacity, health scores and overflow are for new placement.
		reported := policy.RuntimeFor(pool, nil)
		reported.Egress = api.Egress{Mode: api.EgressUnknown}
		if source.Decision != nil && source.Decision.Selected != nil {
			reported = *source.Decision.Selected
			pool.Capabilities.Features = slices.DeleteFunc(slices.Clone(pool.Capabilities.Features), func(f string) bool {
				return !slices.Contains(reported.EffectiveCapabilities, f)
			})
		}
		pool.Reported = &reported
		pool.Healthy, pool.Capacity, pool.Active = true, adapter.Capacity{}, 0
		pool.Pool.MaxConcurrency, pool.Pool.Budget, pool.SpendUnknown = 0, nil, false
		// A drain blocks new placements, while reopening the same instance
		// uses the slot/quota checks in the native lifecycle path.
		pool.Pool.Draining = false
		in.Pools = []policy.PoolView{pool}
		res := policy.Decide(in)
		if res.Err != nil {
			return nil, api.Errorf(api.CodeNoEligiblePool, "current policy or requirements prevent opening the selected sandbox; inspect its pool in placement preview")
		}
		return res.Decision.Selected, nil
	}
	return nil, api.Errorf(api.CodeProviderUnavailable, "original pool is not registered")
}

func (s *Server) recordWorkspaceSleep(ctx context.Context, source store.SandboxRecord, state api.SandboxStatus) (store.SandboxRecord, error) {
	released := state == api.StatusPaused && s.Scheduler.ReleasesSlot(ctx, source.Pool)
	return s.Store.UpdateSandbox(ctx, source.ID, func(rec *store.SandboxRecord) error {
		if rec.BackendRef != source.BackendRef || rec.Status != source.Status {
			return api.Errorf(api.CodeConflict, "original sandbox changed while reopening")
		}
		if rec.Status != api.StatusRunning && rec.Status != api.StatusStopped && rec.Status != api.StatusPaused {
			return api.Errorf(api.CodeInvalidState, "original sandbox is not recoverable yet")
		}
		now := s.now()
		rec.Status, rec.UpdatedAt = state, now
		scheduler.MarkPaused(rec, now, released)
		return nil
	})
}

func (s *Server) confirmWorkspaceRunning(ctx context.Context, source store.SandboxRecord) error {
	if source.Status == api.StatusStopped {
		org, err := s.Store.GetOrg(ctx, source.OrgID)
		if err != nil {
			return err
		}
		project, err := s.Store.GetProject(ctx, source.ProjectID)
		if err != nil {
			return err
		}
		_, err = s.Store.ReserveCompute(ctx, source.ID, api.StatusStopped, api.StatusRunning, org.Quota, project.Quota, s.now())
		if err != nil {
			return err
		}
		source.Status = api.StatusRunning
	} else if source.Status == api.StatusPaused && source.SlotReleased {
		if _, err := s.Scheduler.ReclaimSlot(ctx, source); err != nil {
			return err
		}
	}
	_, err := s.Store.UpdateSandbox(ctx, source.ID, func(rec *store.SandboxRecord) error {
		if (rec.Status != api.StatusRunning && rec.Status != api.StatusPaused) || rec.BackendRef != source.BackendRef {
			return api.Errorf(api.CodeConflict, "original sandbox changed while reopening")
		}
		if rec.Status == api.StatusPaused || rec.RunningSince == nil {
			scheduler.MarkRunning(rec, s.now())
		}
		rec.IdledAt, rec.StatusReason = nil, ""
		return nil
	})
	return err
}
