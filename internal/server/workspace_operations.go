package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"

	"time"

	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/internal/id"
	"github.com/different-ai/differently/internal/policy"
	"github.com/different-ai/differently/internal/store"
	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
)

func (s *Server) workspaceAccess(ctx context.Context, rec store.SandboxRecord) error {
	if rec.WorkspaceID == "" {
		return nil
	}
	if s.Workspaces == nil {
		return api.Errorf(api.CodeProviderUnavailable, "workspace storage is disabled")
	}
	ws, err := s.Workspaces.Load(ctx, workspace.Tenant{Org: rec.OrgID, Project: rec.ProjectID}, rec.WorkspaceID)
	if err != nil {
		return api.Errorf(api.CodeProviderUnavailable, "workspace writer state is unavailable")
	}
	if ws.SandboxID != rec.ID || ws.Status != "ready" {
		return api.Errorf(api.CodeConflict, "workspace writer is quiesced or fenced")
	}
	return nil
}

func (s *Server) workspaceStart(kind string) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
		ws, err := s.workspaceRecord(r, p, auth.ScopeSandboxesWrite)
		if err != nil {
			return err
		}
		if ws.StorageID != "" {
			if err := p.Require(auth.ScopeStorageWrite); err != nil {
				return err
			}
		}
		var req api.WorkspaceOperationRequest
		if err := decode(r, &req); err != nil {
			return err
		}
		key := r.Header.Get("Idempotency-Key")
		if key == "" || len(key) > 128 || hasControl(key) {
			return api.Errorf(api.CodeInvalidRequest, "provide an Idempotency-Key up to 128 bytes")
		}
		opID := "wop_" + workspace.SHA([]byte(ws.ID + "\n" + key))[:40]
		if past, found := ws.Operations[opID]; found {
			if past.Kind != kind || past.Pool != req.Pool || past.ReadCopy != req.ReadCopy || !reflect.DeepEqual(past.Resources, req.Resources) ||
				!reflect.DeepEqual(past.SandboxMetadata, req.SandboxMetadata) || past.InitializeEmpty != req.InitializeEmpty {
				return api.Errorf(api.CodeConflict, "idempotency key already has a different workspace request")
			}
			writeJSON(w, http.StatusAccepted, past.WorkspaceOperation)
			return nil
		}
		if ws.Status == "storage-detached" {
			return api.Errorf(api.CodeInvalidState, "workspace storage was detached")
		}
		if ws.OperationID != "" {
			return api.Errorf(api.CodeConflict, "a workspace operation is already running")
		}
		op, err := s.prepareWorkspaceOperation(r.Context(), p, ws, opID, kind, req)
		if err != nil {
			return err
		}
		if err := s.reserveWorkspaceOperation(r.Context(), ws, op); err != nil {
			if errors.Is(err, workspace.ErrChanged) {
				current, loadErr := s.Workspaces.Load(r.Context(), ws.Tenant, ws.ID)
				if past, ok := current.Operations[opID]; loadErr == nil && ok && past.Kind == kind && past.Pool == req.Pool &&
					reflect.DeepEqual(past.Resources, req.Resources) && reflect.DeepEqual(past.SandboxMetadata, req.SandboxMetadata) &&
					past.InitializeEmpty == req.InitializeEmpty && past.ReadCopy == req.ReadCopy {
					writeJSON(w, http.StatusAccepted, past.WorkspaceOperation)
					return nil
				}
			}
			return workspaceStorageError(err)
		}
		s.audit(r, p, "workspace."+kind, ws.ID, ws.Org, ws.Project, map[string]string{"operation": op.ID})
		writeJSON(w, http.StatusAccepted, op.WorkspaceOperation)
		return nil
	}
}

func (s *Server) prepareWorkspaceOperation(ctx context.Context, p auth.Principal, ws workspace.Record, opID, kind string, req api.WorkspaceOperationRequest) (workspace.Operation, error) {
	if err := req.SandboxMetadata.Validate(); err != nil {
		return workspace.Operation{}, err
	}
	var source store.SandboxRecord
	if ws.SandboxID != "" {
		var err error
		source, err = s.Store.GetSandbox(ctx, ws.SandboxID)
		if err != nil && !api.IsCode(err, api.CodeNotFound) {
			return workspace.Operation{}, err
		}
	}
	active := source.ID != "" && !source.Status.Terminal()
	op := workspace.Operation{WorkspaceOperation: api.WorkspaceOperation{
		ID: opID, WorkspaceID: ws.ID, Kind: kind, Generation: ws.Generation, Source: source.ID,
		CreatedAt: s.now(), Pool: req.Pool, Status: "submitting", ReadCopy: req.ReadCopy,
	}, Resources: req.Resources, SandboxMetadata: req.SandboxMetadata, InitializeEmpty: req.InitializeEmpty}

	if kind != "open" && req.InitializeEmpty {
		return op, api.Errorf(api.CodeInvalidRequest, "initializeEmpty applies only to open")
	}
	if req.ReadCopy != "" && (ws.StorageID == "" || kind == "checkpoint") {
		return op, api.Errorf(api.CodeInvalidRequest, "readCopy requires a restore of an allocated workspace")
	}
	switch kind {
	case "open":
		if req.Quiesced {
			return op, api.Errorf(api.CodeInvalidRequest, "quiesced applies to a managed move")
		}
		if req.InitializeEmpty && (ws.Generation > 0 || ws.Seed != nil) {
			return op, api.Errorf(api.CodeInvalidState, "initializeEmpty requires a new workspace without a seed")
		}
		op.Source = ws.SandboxID
		op.Status, op.Progress = "opening", "checking the workspace writer"
		return op, nil
	case "checkpoint":
		if req.Pool != "" || req.Resources != nil || len(req.SandboxMetadata) != 0 {
			return op, api.Errorf(api.CodeInvalidRequest, "checkpoint uses the currently attached sandbox")
		}
		if source.Status != api.StatusRunning {
			return op, api.Errorf(api.CodeInvalidState, "there is no running workspace writer")
		}
		op.Status = "capturing"
		return op, nil
	case "move":
		if source.Status != api.StatusRunning || !req.Quiesced {
			return op, api.Errorf(api.CodeInvalidState, "a move requires a running source and quiesced=true after stopping directory writers")
		}
		if req.Pool == source.Pool {
			return op, api.Errorf(api.CodeInvalidRequest, "move requires a different pool")
		}
		op.Status = "capturing"
	case "attach":
		if active {
			return op, api.Errorf(api.CodeConflict, "workspace already has a sandbox; use move")
		}
		if ws.Generation > 0 && ws.Checkpoint == nil {
			return op, api.Errorf(api.CodeInvalidState, "workspace has no committed checkpoint; create a new workspace to initialize from a seed")
		}
	case "recover":
		if active {
			return op, api.Errorf(api.CodeConflict, "wait for the previous sandbox to end before recovering")
		}
		if ws.Checkpoint == nil {
			return op, api.Errorf(api.CodeInvalidState, "workspace has no committed checkpoint")
		}
	}
	if (kind == "recover" || kind == "attach") && ws.Generation > 0 {
		if source.BackendRef == "" || source.WorkspaceID != ws.ID {
			return op, api.Errorf(api.CodeInvalidState, "cannot confirm the previous writer's backend identity; have an operator inspect it before recovery")
		}
		worker, err := s.workspaceWorker(source)
		if err != nil {
			return op, api.Errorf(api.CodeProviderUnavailable, "cannot reach the original pool; retry after confirming the previous writer is gone")
		}
		probe, cancel := context.WithTimeout(ctx, 12*time.Second)
		_, err = worker.Adapter.Get(probe, worker.Ref)
		cancel()
		if err == nil {
			return op, api.Errorf(api.CodeConflict, "the previous writer still exists; use open or wait for termination")
		}
		if !api.IsCode(err, api.CodeNotFound) {
			return op, api.Errorf(api.CodeProviderUnavailable, "previous writer state is uncertain; retry after confirming it is gone")
		}
		preserveWorkspaceCeilings(&op, source)
	}
	if req.Pool == "" {
		return op, api.Errorf(api.CodeInvalidRequest, "name the destination pool")
	}
	if ws.Classification == "private-only" {
		pool, err := s.Store.GetPool(ctx, req.Pool)
		if err != nil {
			return op, err
		}
		if pool.Trust != api.TrustPrivate {
			return op, api.Errorf(api.CodeNoEligiblePool, "private-only workspace cannot move to an external pool")
		}
	}
	op.Destination = id.New("sbx")
	_, _, err := s.workspaceDestination(ctx, p, ws, op)
	return op, err
}

func (s *Server) workspaceDestination(ctx context.Context, p auth.Principal, ws workspace.Record, op workspace.Operation) (store.SandboxRecord, store.Admission, error) {
	no := false
	place := api.Placement{}
	caps := []string{adapter.FeatureExec, adapter.FeatureFiles, adapter.FeatureWorkspaceRestore}
	var preferred []string
	if q := ws.Requirements; q != nil {
		caps = append(caps, q.Capabilities...)
		preferred = q.PreferredCapabilities
		if q.Placement != nil {
			place = *q.Placement
		}
	}
	slices.Sort(caps)
	caps = slices.Compact(caps)
	if op.Pool != "" {
		if len(place.AllowedPools) != 0 && !slices.Contains(place.AllowedPools, op.Pool) {
			return store.SandboxRecord{}, store.Admission{}, api.Errorf(api.CodeNoEligiblePool, "pool is outside the workspace's allowed pools")
		}
		place.AllowedPools = []string{op.Pool}
	}
	place.External = policy.NarrowerExternal(place.External, op.ExternalCeiling)
	if ws.Classification == "private-only" {
		place.External = api.ExternalNever
	}
	req := api.CreateSandboxRequest{ProjectID: ws.Project, Template: ws.Template, Classification: ws.Classification,
		Resources: op.Resources, Capabilities: caps, PreferredCapabilities: preferred, Placement: &place,
		IdleTimeoutSeconds: -1, MaxRunSeconds: -1, Preemptible: &no, Metadata: op.SandboxMetadata,
	}
	storageRegion, err := s.workspaceStorageRegion(ctx, ws)
	if err != nil {
		return store.SandboxRecord{}, store.Admission{}, err
	}
	rec, err := s.buildSandbox(ctx, p, req)
	if err != nil {
		return rec, store.Admission{}, err
	}
	rec.ID, rec.WorkspaceID, rec.IdempotencyKey = op.Destination, ws.ID, "workspace:"+op.ID
	rec.EgressCeiling, rec.StorageHomeRegion, rec.WorkspaceStorage = op.EgressCeiling, storageRegion, ws.StorageID != ""
	active, _ := s.Store.PoolActive(ctx)
	in, err := s.Scheduler.PlacementInput(ctx, rec, active)
	if err != nil {
		return rec, store.Admission{}, s.placementUnavailable(err)
	}
	if in.Template == nil {
		return rec, store.Admission{}, api.Errorf(api.CodeInvalidState, "workspace template is no longer configured")
	}
	rec.TemplateDefined = true
	if result := policy.Decide(in); result.Err != nil {
		return rec, store.Admission{}, result.Err
	}
	org, project, err := s.resolveProject(ctx, p, ws.Project)
	return rec, store.Admission{OrgQuota: org.Quota, ProjectQuota: project.Quota}, err
}

func (s *Server) reserveWorkspaceOperation(ctx context.Context, expected workspace.Record, op workspace.Operation) error {
	_, err := s.Workspaces.Update(ctx, expected.Tenant, expected.ID, func(ws *workspace.Record) error {
		if ws.Status == "storage-detached" || ws.OperationID != "" || ws.Generation != expected.Generation || ws.SandboxID != expected.SandboxID {
			return workspace.ErrChanged
		}
		if ws.Operations == nil {
			ws.Operations = make(map[string]workspace.Operation)
		}
		ws.Operations[op.ID], ws.OperationID, ws.LastAttempt = op, op.ID, op.CreatedAt
		if op.Kind != "checkpoint" {
			ws.Status = "restoring"
		}
		return nil
	})
	return err
}

func (s *Server) RunWorkspaces(ctx context.Context) {
	if s.Workspaces == nil {
		return
	}
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.workspaceTick(ctx)
		}
	}
}

func (s *Server) workspaceTick(ctx context.Context) {
	listCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	active, err := s.Workspaces.Active(listCtx)
	cancel()
	if err != nil {
		return
	}
	for _, ws := range active {
		if ctx.Err() != nil {
			return
		}
		if ws.OperationID == "" {
			s.workspacePeriodic(ctx, ws)
			continue
		}
		s.workspaceStep(ctx, ws)
	}
}

func (s *Server) workspacePeriodic(ctx context.Context, ws workspace.Record) {
	rec, err := s.Store.GetSandbox(ctx, ws.SandboxID)
	if err != nil || rec.Status != api.StatusRunning || rec.StartedAt == nil {
		return
	}
	last := *rec.StartedAt
	if ws.LastAttempt.After(last) {
		last = ws.LastAttempt
	}
	if s.now().Sub(last) < time.Duration(ws.CheckpointIntervalSeconds)*time.Second {
		return
	}
	op, err := s.prepareWorkspaceOperation(ctx, auth.Principal{}, ws, id.New("wop"), "checkpoint", api.WorkspaceOperationRequest{})
	if err == nil {
		_ = s.reserveWorkspaceOperation(ctx, ws, op)
	}
}

func (s *Server) workspaceWorker(rec store.SandboxRecord) (workspace.Worker, error) {
	a, err := s.Pools.Adapter(rec.Pool)
	if err != nil {
		return workspace.Worker{}, err
	}
	relay := s.Config.Workspaces != nil && slices.Contains(s.Config.Workspaces.RelayPools, rec.Pool)
	return workspace.Worker{Adapter: a, Ref: rec.BackendRef, Relay: relay}, nil
}

var workspaceWait = errors.New("waiting for workspace state")

func (s *Server) workspaceStep(ctx context.Context, ws workspace.Record) {
	op := ws.Operations[ws.OperationID]
	now := s.now()
	if op.ID == "" || now.Before(op.LeaseUntil) {
		return
	}
	if op.Status == "restoring" || op.Status == "fencing" {
		waitID := op.Destination
		if op.Status == "fencing" {
			waitID = op.Source
		}
		rec, err := s.Store.GetSandbox(ctx, waitID)
		if err == nil && !rec.Status.Terminal() && now.Sub(op.CreatedAt) < 10*time.Minute &&
			(op.Status == "restoring" && rec.BackendRef == "" || op.Status == "fencing" && rec.Status == api.StatusTerminating) {
			return
		}
	}
	token := id.Secret(48)
	claimed, err := s.Workspaces.Update(ctx, ws.Tenant, ws.ID, func(current *workspace.Record) error {
		item := current.Operations[current.OperationID]
		if item.ID != op.ID || item.Status != op.Status || s.now().Before(item.LeaseUntil) {
			return workspaceWait
		}
		item.LeaseUntil = now.Add(workspaceLease)
		if item.Status == "capturing" {
			item.TokenHash = workspace.SHA([]byte(token))
		}
		current.Operations[item.ID] = item
		return nil
	})
	if err != nil {
		return
	}

	claim := claimed.Operations[claimed.OperationID]
	stepCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	err = s.performWorkspaceStep(stepCtx, claimed, claim, token)
	cancel()
	if errors.Is(err, workspaceWait) {
		_ = s.updateWorkspaceStep(ctx, claimed, claim, func(_ *workspace.Record, op *workspace.Operation) { op.LeaseUntil = time.Time{} })
	} else if err != nil && ctx.Err() == nil {
		s.failWorkspace(ctx, claimed, claim, err)
	}
}

func (s *Server) updateWorkspaceStep(ctx context.Context, ws workspace.Record, claim workspace.Operation, fn func(*workspace.Record, *workspace.Operation)) error {
	_, err := s.Workspaces.Update(ctx, ws.Tenant, ws.ID, func(current *workspace.Record) error {
		item := current.Operations[current.OperationID]
		if item.ID != claim.ID || item.Status != claim.Status || !item.LeaseUntil.Equal(claim.LeaseUntil) {
			return workspaceWait
		}
		fn(current, &item)
		current.Operations[item.ID] = item
		return nil
	})
	return err
}

func (s *Server) performWorkspaceStep(ctx context.Context, ws workspace.Record, op workspace.Operation, token string) error {
	if s.now().Sub(op.CreatedAt) > 10*time.Minute && op.Status != "discarding" {
		if op.Status == "opening" || op.Status == "waking" {
			return api.Errorf(api.CodeInvalidState, "could not confirm the original sandbox state; retry open or have an operator inspect the original sandbox")
		}
		return api.Errorf(api.CodeInvalidState, "workspace operation exceeded its deadline")
	}
	next := ""
	var restored int64
	var completed store.SandboxRecord
	switch op.Status {
	case "opening", "waking":
		return s.openWorkspaceStep(ctx, ws, op)
	case "capturing":
		rec, err := s.Store.GetSandbox(ctx, op.Source)
		if err != nil || rec.Status != api.StatusRunning {
			return api.Errorf(api.CodeInvalidState, "workspace source is unavailable; recover the last committed checkpoint")
		}
		worker, err := s.workspaceWorker(rec)
		if err != nil {
			return err
		}
		var m api.WorkspaceManifest
		if ws.StorageID != "" {
			if s.Storage == nil {
				return api.Errorf(api.CodeProviderUnavailable, "workspace allocation is unavailable")
			}
			m, err = s.captureAllocated(ctx, ws, op, worker)
		} else {
			m, err = s.Workspaces.Capture(ctx, ws, op.ID, worker)
		}
		if err != nil {
			return err
		}
		_, err = s.completeWorkspace(ctx, ws, op.ID, token, workspaceCompletion{Generation: op.Generation, Manifest: m})
		return err
	case "submitting":
		if _, err := s.Store.GetSandbox(ctx, op.Destination); api.IsCode(err, api.CodeNotFound) {
			p := auth.Principal{OrgID: ws.Org, ProjectID: ws.Project}
			rec, admission, err := s.workspaceDestination(ctx, p, ws, op)
			if err != nil {
				return err
			}
			if _, _, err := s.Store.AdmitSandbox(ctx, rec, admission); err != nil {
				return err
			}
			s.Scheduler.Wake()
		} else if err != nil {
			return err
		}
		next = "restoring"
	case "restoring":
		rec, err := s.Store.GetSandbox(ctx, op.Destination)
		if err != nil || rec.Status.Terminal() || rec.Status == api.StatusTerminating {
			return api.Errorf(api.CodeInvalidState, "destination sandbox failed before restore")
		}
		if rec.BackendRef == "" || rec.Status != api.StatusProvisioning || (op.Pool != "" && rec.Pool != op.Pool) {
			return workspaceWait
		}
		if op.Kind == "open" {
			if _, err := s.workspacePoolSelection(ctx, ws, op, rec); err != nil {
				if api.IsCode(err, api.CodeProviderUnavailable) {
					return workspaceWait
				}
				return err
			}
		}
		worker, err := s.workspaceWorker(rec)
		if err != nil {
			return err
		}
		instance, err := worker.Adapter.Get(ctx, worker.Ref)
		if err != nil {
			return api.Errorf(api.CodeProviderUnavailable, "destination runtime is unavailable")
		}
		if instance.State == adapter.StatePending {
			return workspaceWait
		}
		if instance.State != adapter.StateRunning {
			return api.Errorf(api.CodeInvalidState, "destination runtime never became ready")
		}
		if ws.StorageID != "" {
			if s.Storage == nil {
				return api.Errorf(api.CodeProviderUnavailable, "workspace allocation is unavailable")
			}
			restored, err = s.restoreAllocated(ctx, ws, op, worker)
		} else {
			restored, err = s.Workspaces.Restore(ctx, ws, worker)
		}
		if err != nil {
			return err
		}
		next = "fencing"
	case "fencing":
		if op.Source != "" {
			rec, err := s.Store.GetSandbox(ctx, op.Source)
			if err != nil && !api.IsCode(err, api.CodeNotFound) {
				return err
			}
			if err == nil && !rec.Status.Terminal() {
				if _, err := s.markTerminating(ctx, op.Source, "workspace handoff "+op.ID); err != nil {
					return err
				}
				return workspaceWait
			}
			// A terminal record can still leave orphan cleanup in progress. The
			// adapter's delete contract is idempotent, including when already gone.
			if rec.BackendRef != "" && rec.Status != api.StatusTerminated {
				a, err := s.Pools.Adapter(rec.Pool)
				if err != nil {
					return err
				}
				if err := a.Delete(ctx, rec.BackendRef); err != nil {
					return err
				}
			}
		}
		next = "activating"
	case "activating":
		var err error
		completed, err = s.Scheduler.WorkspaceReady(ctx, op.Destination, ws.ID)
		if err != nil {
			return err
		}
		next = "succeeded"
	case "discarding":
		return s.discardWorkspace(ctx, ws, op)
	default:
		return api.Errorf(api.CodeInvalidState, "unknown workspace operation state")
	}
	return s.updateWorkspaceStep(ctx, ws, op, func(current *workspace.Record, item *workspace.Operation) {
		item.Status, item.LeaseUntil, item.Progress = next, time.Time{}, ""
		if next == "fencing" {
			item.RestoredBytes = restored
		}
		if next == "activating" {
			current.SandboxID, current.Generation = item.Destination, item.Generation+1
		}
		if next == "succeeded" {
			now := s.now()
			item.FinishedAt = &now
			if item.Kind == "open" {
				action, preserved := "initialized", "none"
				if item.Source != "" {
					action, preserved = "restored", "files"
				} else if current.Seed != nil || item.InitialFiles {
					preserved = "files"
				}
				item.Result = openResult(*current, completed, action, preserved)
			}
			current.Status, current.OperationID = "ready", ""
		}
	})
}

func (s *Server) failWorkspace(ctx context.Context, ws workspace.Record, op workspace.Operation, cause error) {
	message := "workspace operation failed; retry or recover the last committed version"
	var detail *api.Error
	if errors.As(cause, &detail) {
		message = detail.Code + ": " + detail.Message
	}
	// Only expose errors produced by the workspace service or sandbox policy;
	// provider transport errors can contain credential-bearing endpoints.
	if op.Status == "fencing" {
		message = "source retirement could not be confirmed; recover after it is terminated"
	}
	if op.Status == "discarding" {
		_ = s.updateWorkspaceStep(ctx, ws, op, func(_ *workspace.Record, item *workspace.Operation) { item.LeaseUntil = time.Time{} })
		return
	}
	_ = s.updateWorkspaceStep(ctx, ws, op, func(_ *workspace.Record, item *workspace.Operation) {
		item.Status, item.Error, item.LeaseUntil, item.Progress = "discarding", message, time.Time{}, ""
	})
}

func (s *Server) discardWorkspace(ctx context.Context, ws workspace.Record, op workspace.Operation) error {
	if op.Destination != "" {
		_, err := s.markTerminating(ctx, op.Destination, "workspace operation failed")
		if err != nil && !api.IsCode(err, api.CodeNotFound) {
			return err
		}
	}
	status := "detached"
	sid := op.Source
	if source, err := s.Store.GetSandbox(ctx, sid); err == nil && (source.Status == api.StatusRunning || source.Status == api.StatusStopped || source.Status == api.StatusPaused) {
		status = "ready"
	}
	err := s.updateWorkspaceStep(ctx, ws, op, func(current *workspace.Record, item *workspace.Operation) {
		now := s.now()
		item.Status, item.FinishedAt = "failed", &now
		item.LeaseUntil = time.Time{}
		current.Status, current.OperationID, current.SandboxID = status, "", sid
	})
	if err == nil {
		_ = s.Workspaces.DeleteStaging(ctx, ws.Tenant, op.ID)
	}
	return err
}

func (s *Server) completeWorkspace(ctx context.Context, previous workspace.Record, opID, token string, req workspaceCompletion) (workspace.Operation, error) {
	current, err := s.Workspaces.Load(ctx, previous.Tenant, previous.ID)
	if err != nil {
		return workspace.Operation{}, err
	}
	op := current.Operations[opID]
	if !workspace.CheckToken(op.TokenHash, token) {
		return op, api.Errorf(api.CodeUnauthenticated, "invalid workspace transfer credential")
	}
	if current.Generation != req.Generation || op.Generation != req.Generation || current.SandboxID != op.Source {
		return op, api.Errorf(api.CodeConflict, "workspace writer generation is stale")
	}
	manifest, err := workspace.Normalize(req.Manifest)
	if err != nil {
		return op, err
	}
	canonical, err := json.Marshal(manifest)
	if err != nil {
		return op, err
	}
	hash := workspace.SHA(canonical)
	if op.Checkpoint == op.ID {
		if op.ManifestHash != hash {
			return op, api.Errorf(api.CodeConflict, "checkpoint callback has a different manifest")
		}
		return op, nil
	}
	if current.OperationID != opID || op.Status != "capturing" || !s.now().Before(op.LeaseUntil) {
		return op, api.Errorf(api.CodeConflict, "workspace transfer no longer accepts callbacks")
	}
	var uploaded, reused int
	var uploadedBytes, reusedBytes int64
	if current.StorageID != "" {
		if s.Storage == nil {
			return op, api.Errorf(api.CodeProviderUnavailable, "workspace allocation is unavailable")
		}
		t, err := s.workspaceStorageTenant(ctx, current.Tenant)
		if err != nil {
			return op, err
		}
		v, err := s.Storage.VersionByKey(ctx, t, current.StorageID, opID)
		if err != nil {
			return op, err
		}
		if !reflect.DeepEqual(manifest, *v.Manifest) {
			return op, api.Errorf(api.CodeConflict, "verified storage version differs from workspace manifest")
		}
		uploaded, uploadedBytes = len(manifest.Files), v.Bytes
	} else {
		counts, err := s.Workspaces.VerifyUploads(ctx, current.Tenant, opID, manifest)
		if err != nil {
			return op, err
		}
		uploaded, reused, uploadedBytes, reusedBytes = counts.Uploaded, counts.Reused, counts.UploadedBytes, counts.ReusedBytes
		if err := s.Workspaces.SaveManifest(ctx, current.Tenant, current.ID, opID, manifest); err != nil {
			return op, err
		}
	}

	err = s.updateWorkspaceStep(ctx, current, op, func(ws *workspace.Record, item *workspace.Operation) {
		now := s.now()
		ws.Checkpoint = &api.WorkspaceCheckpoint{
			ID: opID, Generation: op.Generation, CommittedAt: now, Uploaded: uploaded, Reused: reused,
			UploadedBytes: uploadedBytes, ReusedBytes: reusedBytes,
		}
		item.UploadedBytes, item.ReusedBytes = uploadedBytes, reusedBytes
		item.Checkpoint, item.LeaseUntil = opID, time.Time{}
		item.ManifestHash = hash
		if item.Kind == "checkpoint" {
			item.Status, item.FinishedAt = "succeeded", &now
			ws.OperationID = ""
		} else {
			item.Status = "submitting"
		}
		op = *item
	})
	if err == nil && current.StorageID == "" {
		s.Workspaces.CleanUploads(ctx, current.Tenant, opID, manifest)
	} else if errors.Is(err, workspaceWait) || errors.Is(err, workspace.ErrChanged) {
		latest, loadErr := s.Workspaces.Load(ctx, current.Tenant, current.ID)
		if loadErr == nil && latest.Generation == req.Generation {
			finished := latest.Operations[opID]
			if finished.Checkpoint == opID && finished.ManifestHash == hash && workspace.CheckToken(finished.TokenHash, token) {
				return finished, nil
			}
		}
		return op, api.Errorf(api.CodeConflict, "workspace writer generation changed during verification")
	}
	return op, err
}
