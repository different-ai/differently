package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/api"
)

type operationState struct {
	CopyUntil       time.Time
	Key             string
	TargetHash      string
	TargetPool      api.StoragePool
	SourceRetention string
	FallbackHome    bool
	VersionID       string
	Copied          map[string]bool
	Reserved        int64
}

type operationReceipt struct {
	Operation api.StorageOperation
	Retention string
	Fallback  bool
}

type copyState struct {
	api.StorageCopy
	Fingerprint  string
	Prefix       string
	FallbackHome bool
}

func (s *Service) StartCopy(ctx context.Context, t Tenant, id, kind, pool, sourceRetention string, fallback bool, key string) (api.StorageOperation, error) {
	var out api.StorageOperation
	if err := ValidateRequestKey(key); err != nil {
		return out, err
	}
	if kind != "migrate" && kind != "replica" {
		return out, api.Errorf(api.CodeInvalidRequest, "unsupported storage operation")
	}
	if sourceRetention == "" {
		sourceRetention = api.StorageRetain
	}
	if sourceRetention != api.StoragePurge && sourceRetention != api.StorageRetain {
		return out, api.Errorf(api.CodeInvalidRequest, "sourceRetention must be retain or purge")
	}
	target, ok := s.pools[pool]
	if !ok || !target.Enabled {
		return out, missing("eligible destination storage pool not found")
	}
	opID := "sto_" + workspace.SHA([]byte(id + "\n" + key))[:32]
	err := s.change(ctx, t.ledgerKey(), func(l *ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		if previous, ok := a.OperationHistory[opID]; ok {
			if previous.Operation.Kind != kind || previous.Operation.Destination != pool || previous.Retention != sourceRetention || previous.Fallback != fallback {
				return conflict("idempotency key already has a different storage operation")
			}
			out = previous.Operation
			return nil
		}
		if a.Operation != nil && a.Operation.ID == opID {
			state := a.OperationState
			if state == nil || state.Key != key || a.Operation.Kind != kind || a.Operation.Destination != pool ||
				state.SourceRetention != sourceRetention || state.FallbackHome != fallback {
				return conflict("idempotency key already has a different storage operation")
			}
			out = *a.Operation
			return nil
		}
		if a.Operation != nil && a.Operation.Status != "succeeded" && a.Operation.Status != "cancelled" {
			return conflict("a storage copy is already in progress; retry or cancel it")
		}
		if a.visible(s.now()).Status != "active" {
			return conflict("allocation is not active")
		}
		source, err := s.home(a)
		if err != nil {
			return err
		}
		if source.Fingerprint == target.Fingerprint {
			return api.Errorf(api.CodeInvalidRequest, "destination must differ from the writable home")
		}
		if s.CheckDestination != nil {
			if err := s.CheckDestination(ctx, t, a.visible(s.now()), target.StoragePool); err != nil {
				return err
			}
		}
		total := a.Usage.RetainedBytes
		vid := a.CurrentVersion
		if kind == "replica" {
			if vid == "" {
				return conflict("a read-only copy requires a committed version")
			}
			total = a.Records[vid].Bytes
			for _, c := range a.CopyState {
				if c.Kind == "replica" && c.Pool.Name == pool && c.VersionID == vid && !c.Deleting {
					return conflict("this destination already has the current verified version")
				}
			}
		}
		if len(a.CopyState) >= 16 {
			return api.Errorf(api.CodeQuotaExceeded, "allocation copy record limit reached")
		}
		if total > a.MaxBytes-a.used() || (t.Limit > 0 && total > t.Limit-projectBytes(l)) {
			return api.Errorf(api.CodeQuotaExceeded, "byte limit would be exceeded by the temporary copy")
		}
		now := s.now()
		out = api.StorageOperation{ID: opID, Kind: kind, Status: "copying", Source: source.Name,
			Destination: target.Name, CreatedAt: now}
		if a.Operation != nil {
			if len(a.OperationHistory) >= 64 {
				return api.Errorf(api.CodeQuotaExceeded, "allocation operation record limit reached")
			}
			if a.OperationHistory == nil {
				a.OperationHistory = make(map[string]operationReceipt)
			}
			a.OperationHistory[a.Operation.ID] = operationReceipt{Operation: *a.Operation,
				Retention: a.OperationState.SourceRetention, Fallback: a.OperationState.FallbackHome}
		}
		a.Operation = &out
		a.OperationState = &operationState{Key: key, TargetHash: target.Fingerprint, TargetPool: target.StoragePool,
			SourceRetention: sourceRetention, FallbackHome: fallback, VersionID: vid, Copied: make(map[string]bool), Reserved: total}
		a.Usage.ReservedBytes += total
		return nil
	})
	return out, err
}

func (s *Service) Operation(ctx context.Context, t Tenant, id, operationID string) (api.StorageOperation, error) {
	a, err := s.get(ctx, t, id)
	if err != nil {
		return api.StorageOperation{}, err
	}
	if a.Operation != nil && a.Operation.ID == operationID {
		return *a.Operation, nil
	}
	if past, ok := a.OperationHistory[operationID]; ok {
		return past.Operation, nil
	}
	return api.StorageOperation{}, missing("storage operation not found")
}

// StepCopy copies one version at a time. An interrupted copy repeats the same
// create-only writes and verifies any bytes already present at the destination.
func (s *Service) StepCopy(ctx context.Context, t Tenant, id, opID string) error {
	a, err := s.get(ctx, t, id)
	if err != nil {
		return err
	}
	o, state := a.Operation, a.OperationState
	if o == nil || o.ID != opID || state == nil || o.Status == "succeeded" || o.Status == "cancelled" {
		return nil
	}
	if s.now().Before(state.CopyUntil) {
		return nil
	}
	if o.Status == "cancelling" {
		return s.finishCancel(ctx, t, id, opID)
	}
	src, err := s.home(a)
	if err != nil {
		return err
	}
	target, ok := s.pools[o.Destination]
	if !ok || target.Fingerprint != state.TargetHash || !target.Enabled {
		return unavailable("copy destination is unavailable or was reconfigured")
	}
	if s.CheckDestination != nil {
		if err := s.CheckDestination(ctx, t, a.visible(s.now()), target.StoragePool); err != nil {
			return err
		}
	}
	versions := []string{state.VersionID}
	if o.Kind == "migrate" {
		versions = slices.Sorted(maps.Keys(a.Records))
	}
	// Reserve any versions published after the initial copy started before
	// writing a single extra byte in the target.
	needed := a.Usage.RetainedBytes
	if o.Kind == "replica" {
		needed = a.Records[state.VersionID].Bytes
	}
	if needed > state.Reserved {
		if err := s.change(ctx, t.ledgerKey(), func(l *ledger) error {
			a, err := l.allocation(id)
			if err != nil {
				return err
			}
			if a.Operation.ID != opID || a.Operation.Status == "cancelling" {
				return conflict("storage operation changed")
			}
			delta := needed - a.OperationState.Reserved
			if delta <= 0 {
				return nil
			}
			if delta > a.MaxBytes-a.used() || (t.Limit > 0 && delta > t.Limit-projectBytes(l)) {
				return api.Errorf(api.CodeQuotaExceeded, "new home versions exceed the bytes available for migration")
			}
			a.OperationState.Reserved += delta
			a.Usage.ReservedBytes += delta
			return nil
		}); err != nil {
			return err
		}
	}
	for _, vid := range versions {
		v := a.Records[vid]
		if v == nil || v.Status != "committed" || state.Copied[vid] {
			continue
		}
		srcPrefix := versionPrefix(t.ledgerKey(), id, a.HomeEpoch, vid)
		dstPrefix := versionPrefix(t.ledgerKey(), id, opID, vid)
		if o.Kind == "replica" {
			dstPrefix = allocationPrefix(t.ledgerKey(), id) + "copies/" + opID + "/"
		}
		claimed := false
		lease := s.now().Add(2*time.Minute + 5*time.Second)
		if err := s.change(ctx, t.ledgerKey(), func(l *ledger) error {
			a, err := l.allocation(id)
			claimed = false
			if err != nil {
				return err
			}
			if a.Operation.ID == opID && a.Operation.Status == "copying" && !s.now().Before(a.OperationState.CopyUntil) && !a.OperationState.Copied[vid] {
				a.OperationState.CopyUntil = lease
				claimed = true
			}
			return nil
		}); err != nil || !claimed {
			return err
		}
		stepCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		copyErr := copyVersion(stepCtx, src, target, srcPrefix, dstPrefix, v)
		cancel()
		if copyErr != nil {
			// Keep the lease after an ambiguous or interrupted write. Cancellation
			// and competing workers wait out the bounded write window.
			return copyErr
		}
		return s.change(ctx, t.ledgerKey(), func(l *ledger) error {
			a, err := l.allocation(id)
			if err != nil {
				return err
			}
			if a.Operation.ID == opID && a.OperationState.CopyUntil.Equal(lease) {
				a.OperationState.CopyUntil = time.Time{}
				if a.Operation.Status != "cancelling" {
					a.OperationState.Copied[vid] = true
					a.Operation.Error = ""
				}
			}
			return nil
		})
	}
	return s.publishCopy(ctx, t, id, opID, src, target)
}

func copyVersion(ctx context.Context, src, dst Pool, from, to string, v *version) error {
	manifest, err := loadManifest(ctx, src, from, v)
	if err != nil {
		return err
	}
	for i, file := range manifest.Files {
		body, err := readFile(ctx, src, from, i, file)
		if err != nil {
			return err
		}
		if err := createObject(ctx, dst.Objects, fileKey(to, i), body, file.Size); err != nil {
			return err
		}
		if _, err := readFile(ctx, dst, to, i, file); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(manifest)
	if err != nil || workspace.SHA(raw) != v.ManifestHash {
		return unavailable("source manifest serialization changed")
	}
	return createObject(ctx, dst.Objects, to+"manifest", raw, maxManifestBytes)
}

func (s *Service) publishCopy(ctx context.Context, t Tenant, id, opID string, src, dst Pool) error {
	ledgerKey := t.ledgerKey()
	return s.change(ctx, ledgerKey, func(l *ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		o, state := a.Operation, a.OperationState
		if o == nil || o.ID != opID || o.Status == "succeeded" || o.Status == "cancelling" || o.Status == "cancelled" {
			return nil
		}
		if a.Fingerprint != src.Fingerprint || state.TargetHash != dst.Fingerprint {
			return conflict("storage route changed before copy publication")
		}
		now := s.now()
		if a.CopyState == nil {
			a.CopyState = make(map[string]copyState)
		}
		if o.Kind == "migrate" {
			// New uploads may run during copying. This compare-and-swap
			// closes the writer gate only after every committed version is
			// copied and no version can publish to the old home.
			for vid, v := range a.Records {
				if v.Status != "aborted" && (v.Status != "committed" || !state.Copied[vid]) {
					return nil
				}
			}
			if o.Status != "cutover" {
				o.Status, o.Error = "cutover", ""
				return nil
			}
			old := api.StorageCopy{ID: opID, Pool: src.StoragePool, Kind: "retired",
				Bytes: a.Usage.RetainedBytes, VerifiedAt: now, Deleting: state.SourceRetention == api.StoragePurge}
			a.CopyState[opID] = copyState{StorageCopy: old, Fingerprint: src.Fingerprint,
				Prefix: homePrefix(ledgerKey, id, a.HomeEpoch)}
			a.Usage.OldCopyBytes += old.Bytes
			a.Home, a.Fingerprint, a.HomeEpoch = dst.StoragePool, dst.Fingerprint, opID
			if a.ComputeRegion != "" {
				cross := StorageRegion(a.Home) != a.ComputeRegion
				a.CrossRegion = &cross
			}
		} else {
			if !state.Copied[state.VersionID] {
				return nil
			}
			cp := api.StorageCopy{ID: opID, Pool: dst.StoragePool, Kind: "replica", VersionID: state.VersionID,
				Bytes: a.Records[state.VersionID].Bytes, VerifiedAt: now}
			a.CopyState[opID] = copyState{StorageCopy: cp, Fingerprint: dst.Fingerprint,
				Prefix: allocationPrefix(ledgerKey, id) + "copies/" + opID + "/", FallbackHome: state.FallbackHome}
			a.Usage.ReplicaBytes += cp.Bytes
			// A refresh replaces the prior replica only after the new one
			// is verified. Its bytes remain charged until cleanup succeeds.
			for cid, prior := range a.CopyState {
				if cid != opID && prior.Kind == "replica" && prior.Fingerprint == dst.Fingerprint {
					prior.Deleting = true
					a.CopyState[cid] = prior
				}
			}
		}
		a.Usage.MigratedBytes += state.Reserved
		a.Usage.ReservedBytes -= state.Reserved
		state.Reserved = 0
		o.Status, o.FinishedAt, o.Error = "succeeded", &now, ""
		return nil
	})
}

func (s *Service) CancelCopy(ctx context.Context, t Tenant, id, opID string) error {
	return s.change(ctx, t.ledgerKey(), func(l *ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		if a.Operation == nil || a.Operation.ID != opID {
			return missing("storage operation not found")
		}
		if a.Operation.Status == "succeeded" {
			return conflict("a published storage operation cannot be cancelled")
		}
		if a.Operation.Status != "cancelled" {
			a.Operation.Status = "cancelling"
		}
		return nil
	})
}

func (s *Service) finishCancel(ctx context.Context, t Tenant, id, opID string) error {
	a, err := s.get(ctx, t, id)
	if err != nil {
		return err
	}
	state := a.OperationState
	pool, ok := s.pools[a.Operation.Destination]
	if !ok || pool.Fingerprint != state.TargetHash {
		return unavailable("cannot clean a destination that was removed or changed")
	}
	prefix := homePrefix(t.ledgerKey(), id, opID)
	if a.Operation.Kind == "replica" {
		prefix = allocationPrefix(t.ledgerKey(), id) + "copies/" + opID + "/"
	}
	if err := deletePrefix(ctx, pool.Objects, prefix); err != nil {
		return err
	}
	return s.change(ctx, t.ledgerKey(), func(l *ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		if a.Operation.ID == opID && a.Operation.Status == "cancelling" {
			a.Usage.ReservedBytes -= a.OperationState.Reserved
			a.OperationState.Reserved = 0
			now := s.now()
			a.Operation.Status, a.Operation.FinishedAt, a.Operation.Error = "cancelled", &now, ""
		}
		return nil
	})
}

func deletePrefix(ctx context.Context, obj workspace.Objects, prefix string) error {
	keys, err := obj.List(ctx, prefix)
	if err != nil {
		return unavailable("storage cleanup could not list objects")
	}
	for _, key := range keys {
		if err := obj.Delete(ctx, key); err != nil && !errors.Is(err, workspace.ErrMissing) {
			return unavailable("storage cleanup could not remove an object; retry")
		}
	}
	return nil
}

func (s *Service) DeleteCopy(ctx context.Context, t Tenant, id, cid string) error {
	return s.change(ctx, t.ledgerKey(), func(l *ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		c, ok := a.CopyState[cid]
		if ok {
			c.Deleting = true
			a.CopyState[cid] = c
		}
		return nil
	})
}

func (s *Service) Release(ctx context.Context, t Tenant, id string) (api.StorageAllocation, error) {
	return s.release(ctx, t, id, false)
}

func (s *Service) Purge(ctx context.Context, t Tenant, id string) (api.StorageAllocation, error) {
	return s.release(ctx, t, id, true)
}

func (s *Service) release(ctx context.Context, t Tenant, id string, purge bool) (api.StorageAllocation, error) {
	var out api.StorageAllocation
	err := s.change(ctx, t.ledgerKey(), func(l *ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		if a.WorkspaceID != "" || a.WorkspaceClaim != "" {
			return conflict("detach the workspace writer before releasing storage")
		}
		if a.Operation != nil && a.Operation.Status != "succeeded" && a.Operation.Status != "cancelled" {
			return conflict("finish or cancel the active copy before releasing storage")
		}
		now := s.now()
		if purge {
			a.Retention = api.StoragePurge
		}
		if a.Status == "active" {
			a.Status, a.ReleasedAt = "released", &now
		}
		out = a.visible(now)
		return nil
	})
	return out, err
}

func (s *Service) Run(ctx context.Context, quotas func(context.Context, string) (int64, error)) {
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()
	for {
		s.Sweep(ctx, quotas)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) Sweep(ctx context.Context, quotas func(context.Context, string) (int64, error)) {
	keys, err := s.catalog.List(ctx, "storage-catalog/v1/")
	if err != nil {
		return
	}
	for _, key := range keys {
		if ctx.Err() != nil {
			return
		}
		l, _, err := s.read(ctx, key)
		if err != nil {
			continue
		}
		for _, a := range l.Allocations {
			t := Tenant{Org: a.Org, Project: a.ProjectID}
			if t.ledgerKey() != key {
				continue
			}
			job, cancel := context.WithTimeout(ctx, 2*time.Minute)
			if a.Operation != nil && a.Operation.Status != "succeeded" && a.Operation.Status != "cancelled" {
				err = nil
				if quotas != nil {
					t.Limit, err = quotas(job, t.Project)
				}
				if err == nil {
					err = s.StepCopy(job, t, a.ID, a.Operation.ID)
				}
				if err != nil && job.Err() == nil {
					_ = s.recordOperationError(job, t, a.ID, a.Operation.ID, err)
				}
			}
			_ = s.cleanup(job, t, a.ID)
			cancel()
		}
	}
}

func (s *Service) recordOperationError(ctx context.Context, t Tenant, id, op string, cause error) error {
	return s.change(ctx, t.ledgerKey(), func(l *ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		if a.Operation != nil && a.Operation.ID == op && a.Operation.Status != "succeeded" {
			a.Operation.Error = cause.Error()
		}
		return nil
	})
}

func (s *Service) cleanup(ctx context.Context, t Tenant, id string) error {
	a, err := s.get(ctx, t, id)
	if err != nil {
		return err
	}
	now := s.now()
	for vid, v := range a.Records {
		if v.Status == "committed" || v.Status == "aborted" || now.Before(v.WriteUntil) ||
			(v.Status == "pending" && now.Before(v.ExpiresAt) && a.visible(now).Status == "active") {
			continue
		}
		home, err := s.home(a)
		if err != nil {
			return err
		}
		if err := deletePrefix(ctx, home.Objects, versionPrefix(t.ledgerKey(), id, a.HomeEpoch, vid)); err != nil {
			return err
		}
		if err := s.change(ctx, t.ledgerKey(), func(l *ledger) error {
			a, err := l.allocation(id)
			if err != nil {
				return err
			}
			if v := a.Records[vid]; v != nil && (v.Status == "pending" || v.Status == "abandoned") {
				a.Usage.ReservedBytes -= v.Bytes
				v.Status, v.Written = "aborted", nil
			}
			return nil
		}); err != nil {
			return err
		}
	}
	for cid, cp := range a.CopyState {
		if cp.Deleting {
			if err := s.removeCopy(ctx, t, id, cid, cp); err != nil {
				return err
			}
		}
	}
	status := a.visible(now).Status
	if a.Retention != api.StoragePurge || a.WorkspaceID != "" || a.WorkspaceClaim != "" ||
		(status != "released" && status != "expired" && status != "purging") {
		return nil
	}
	return s.purge(ctx, t, id)
}

func (s *Service) removeCopy(ctx context.Context, t Tenant, id, cid string, cp copyState) error {
	p, ok := s.pools[cp.Pool.Name]
	if !ok || p.Fingerprint != cp.Fingerprint {
		return unavailable("copy pool was removed or reconfigured")
	}
	if err := deletePrefix(ctx, p.Objects, cp.Prefix); err != nil {
		return err
	}
	return s.change(ctx, t.ledgerKey(), func(l *ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		if current, ok := a.CopyState[cid]; ok && current.Deleting {
			if current.Kind == "replica" {
				a.Usage.ReplicaBytes -= current.Bytes
			} else {
				a.Usage.OldCopyBytes -= current.Bytes
			}
			delete(a.CopyState, cid)
		}
		return nil
	})
}

func (s *Service) purge(ctx context.Context, t Tenant, id string) error {
	ready := false
	err := s.change(ctx, t.ledgerKey(), func(l *ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		ready = false
		status := a.visible(s.now()).Status
		if a.Retention != api.StoragePurge || (status != "released" && status != "expired" && status != "purging") ||
			a.WorkspaceID != "" || a.WorkspaceClaim != "" ||
			(a.Operation != nil && a.Operation.Status != "succeeded" && a.Operation.Status != "cancelled") {
			return nil
		}
		for _, v := range a.Records {
			if v.Status != "committed" && v.Status != "aborted" {
				return nil
			}
		}
		a.Status = "purging"
		for cid, copy := range a.CopyState {
			copy.Deleting = true
			a.CopyState[cid] = copy
		}
		ready = len(a.CopyState) == 0
		return nil
	})
	if err != nil || !ready {
		return err
	}
	a, err := s.get(ctx, t, id)
	if err != nil {
		return err
	}
	home, err := s.home(a)
	if err != nil {
		return err
	}
	if err := deletePrefix(ctx, home.Objects, allocationPrefix(t.ledgerKey(), id)); err != nil {
		return err
	}
	return s.change(ctx, t.ledgerKey(), func(l *ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		if a.Status != "purging" {
			return fmt.Errorf("allocation changed during purge")
		}
		a.Status, a.CurrentVersion = "purged", ""
		a.Usage.LogicalBytes, a.Usage.RetainedBytes = 0, 0
		a.Records = make(map[string]*version)
		return nil
	})
}
