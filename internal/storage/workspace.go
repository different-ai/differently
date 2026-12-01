package storage

import (
	"context"
	"fmt"

	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/api"
)

// BindWorkspace reserves the single workspace writer before its orchestration
// record is created. Repeating the same request recovers an interrupted bind.
func (s *Service) BindWorkspace(ctx context.Context, t Tenant, id, request string, requiresEmpty bool) (string, error) {
	var wid string
	err := s.change(ctx, t.ledgerKey(), func(l *ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		if a.WorkspaceID != "" {
			if a.WorkspaceRequest != request {
				return conflict("allocation already belongs to a different workspace")
			}
			wid = a.WorkspaceID
			return nil
		}
		if err := a.canWrite(s.now(), ""); err != nil {
			return err
		}
		for _, v := range a.Records {
			if v.Status == "pending" || v.Status == "abandoned" {
				return conflict("finish or abort storage-only uploads before attaching a workspace")
			}
		}
		if requiresEmpty && a.CurrentVersion != "" {
			return conflict("a seed can only initialize an empty allocation")
		}
		wid = "wsp_" + workspace.SHA([]byte(fmt.Sprintf("%s/%d", id, a.WorkspaceGeneration)))[:32]
		a.WorkspaceID, a.WorkspaceRequest, a.WorkspaceClaim = wid, request, request
		return nil
	})
	return wid, err
}

func (s *Service) FinishBind(ctx context.Context, t Tenant, id, wid string) error {
	return s.change(ctx, t.ledgerKey(), func(l *ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		if a.WorkspaceID != wid {
			return conflict("storage writer changed during workspace creation")
		}
		a.WorkspaceClaim = ""
		return nil
	})
}

func (s *Service) DetachWorkspace(ctx context.Context, t Tenant, id, wid string) error {
	return s.change(ctx, t.ledgerKey(), func(l *ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		if a.WorkspaceID != wid {
			return nil // the old workspace has already detached
		}
		for _, v := range a.Records {
			if v.Status == "pending" {
				v.Status = "abandoned"
			}
		}
		a.WorkspaceID, a.WorkspaceRequest, a.WorkspaceClaim = "", "", ""
		a.WorkspaceGeneration++
		return nil
	})
}

func (s *Service) VersionByKey(ctx context.Context, t Tenant, id, key string) (api.StorageVersion, error) {
	a, err := s.get(ctx, t, id)
	if err != nil {
		return api.StorageVersion{}, err
	}
	vid := storageVersionID(id, key)
	if v := a.Records[vid]; v != nil && v.Status == "committed" {
		return s.Version(ctx, t, id, vid)
	}
	return api.StorageVersion{}, missing("committed version not found")
}
