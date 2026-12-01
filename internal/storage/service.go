// Package storage manages versioned, tenant-scoped object storage allocations.
package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/api"
)

const (
	DefaultBytes        = 64 << 20
	MaxLedgerBytes      = 4 << 20
	MaxAllocations      = 64
	MaxVersions         = 32
	MaxPendingVersions  = 4
	ReservationLifetime = 15 * time.Minute
	writeWindow         = 45 * time.Second
)

type Pool struct {
	api.StoragePool
	Fingerprint string
	Objects     workspace.Objects
}

type Service struct {
	CheckDestination destinationCheck
	catalog          workspace.Objects
	pools            map[string]Pool
	DefaultBytes     int64
	Now              func() time.Time
}

type destinationCheck func(context.Context, Tenant, api.StorageAllocation, api.StoragePool) error

type Tenant struct {
	Org, Project string
	Limit        int64
}

func (t Tenant) ledgerKey() string {
	return "storage-catalog/v1/" + workspace.SHA([]byte(t.Org+"\n"+t.Project))
}

type ledger struct {
	Closed      bool `json:"closed,omitempty"`
	Allocations map[string]*allocation
}

type allocation struct {
	OperationHistory    map[string]operationReceipt
	WorkspaceGeneration int
	WorkspaceRequest    string
	HomeEpoch           string
	Org                 string
	OperationState      *operationState
	CopyState           map[string]copyState
	api.StorageAllocation
	Fingerprint       string
	RequestHash       string
	Records           map[string]*version
	TargetFingerprint string
	MigrationKey      string
	WorkspaceClaim    string
}

type version struct {
	api.StorageVersion
	ManifestHash string
	Written      map[int]bool
	WriteUntil   time.Time
}

func New(catalog workspace.Objects, pools []Pool, defaultBytes int64) *Service {
	s := &Service{catalog: catalog, pools: make(map[string]Pool), DefaultBytes: defaultBytes,
		Now: func() time.Time { return time.Now().UTC() }}
	if s.DefaultBytes <= 0 {
		s.DefaultBytes = DefaultBytes
	}
	for _, pool := range pools {
		s.pools[pool.Name] = pool
	}
	return s
}

func (s *Service) Pools() []api.StoragePool {
	names := slices.Sorted(maps.Keys(s.pools))
	out := make([]api.StoragePool, 0, len(names))
	for _, name := range names {
		out = append(out, s.pools[name].StoragePool)
	}
	return out
}

func (s *Service) read(ctx context.Context, key string) (ledger, string, error) {
	data, rev, err := s.catalog.Get(ctx, key, MaxLedgerBytes)
	if errors.Is(err, workspace.ErrMissing) {
		return ledger{Allocations: make(map[string]*allocation)}, "", nil
	}
	if err != nil {
		return ledger{}, "", unavailable("storage catalog could not be read")
	}
	var out ledger
	if json.Unmarshal(data, &out) != nil || out.Allocations == nil || rev == "" {
		return ledger{}, "", unavailable("storage catalog returned invalid data")
	}
	return out, rev, nil
}

func (s *Service) change(ctx context.Context, key string, fn func(*ledger) error) error {
	for range 20 {
		state, rev, err := s.read(ctx, key)
		if err != nil {
			return err
		}
		before, err := json.Marshal(state)
		if err != nil {
			return unavailable("storage catalog returned invalid data")
		}
		if err := fn(&state); err != nil {
			return err
		}
		data, err := json.Marshal(state)
		if err != nil || len(data) > MaxLedgerBytes {
			return unavailable("storage catalog capacity exceeded")
		}
		if bytes.Equal(before, data) {
			return nil
		}
		err = s.catalog.Put(ctx, key, data, rev)
		if !errors.Is(err, workspace.ErrChanged) {
			if err != nil {
				return unavailable("storage catalog update could not be confirmed; repeat with the same request key")
			}
			return nil
		}
	}
	return conflict("storage catalog changed concurrently; retry")
}

func (s *Service) now() time.Time {
	return s.Now().UTC()
}

func missing(message string) error     { return api.Errorf(api.CodeNotFound, "%s", message) }
func unavailable(message string) error { return api.Errorf(api.CodeProviderUnavailable, "%s", message) }
func conflict(message string) error    { return api.Errorf(api.CodeConflict, "%s", message) }

func (l ledger) allocation(id string) (*allocation, error) {
	if rec := l.Allocations[id]; rec != nil {
		return rec, nil
	}
	return nil, missing("storage allocation not found")
}

func projectBytes(l *ledger) int64 {
	var bytes int64
	for _, a := range l.Allocations {
		bytes += a.used()
	}
	return bytes
}

func (a allocation) used() int64 {
	return a.Usage.RetainedBytes + a.Usage.ReservedBytes + a.Usage.ReplicaBytes + a.Usage.OldCopyBytes
}

func (a allocation) visible(now time.Time) api.StorageAllocation {
	out := a.StorageAllocation
	out.Copies = nil
	for _, id := range slices.Sorted(maps.Keys(a.CopyState)) {
		out.Copies = append(out.Copies, a.CopyState[id].StorageCopy)
	}
	if a.Status == "active" && a.ExpiresAt != nil && !now.Before(*a.ExpiresAt) {
		out.Status = "expired"
	}
	return out
}

func (a allocation) canWrite(now time.Time, workspaceID string) error {
	switch {
	case a.visible(now).Status != "active":
		return conflict("allocation is not active")
	case a.Operation != nil && a.Operation.Status == "cutover" && a.Operation.Kind == "migrate":
		return conflict("migration holds the allocation write lock")
	case a.WorkspaceID != workspaceID:
		return conflict("allocation is assigned to a workspace writer")
	}
	return nil
}

func allocationPrefix(projectKey, id string) string {
	return "storage-data/v1/" + strings.TrimPrefix(projectKey, "storage-catalog/v1/") + "/" + id + "/"
}

func homePrefix(projectKey, allocationID, epoch string) string {
	return allocationPrefix(projectKey, allocationID) + "homes/" + epoch + "/"
}

func versionPrefix(projectKey, allocationID, epoch, versionID string) string {
	return homePrefix(projectKey, allocationID, epoch) + versionID + "/"
}

func fileKey(prefix string, i int) string {
	return fmt.Sprintf("%sfiles/%03d", prefix, i)
}

func (s *Service) home(a *allocation) (Pool, error) {
	p, ok := s.pools[a.Home.Name]
	if !ok || p.Fingerprint != a.Fingerprint {
		return Pool{}, unavailable("the registered destination no longer matches this allocation's home")
	}
	return p, nil
}

func (s *Service) get(ctx context.Context, t Tenant, id string) (*allocation, error) {
	l, _, err := s.read(ctx, t.ledgerKey())
	if err != nil {
		return nil, err
	}
	return l.allocation(id)
}

func (s *Service) Get(ctx context.Context, t Tenant, id string) (api.StorageAllocation, error) {
	a, err := s.get(ctx, t, id)
	if err != nil {
		return api.StorageAllocation{}, err
	}
	return a.visible(s.now()), nil
}

func (s *Service) List(ctx context.Context, t Tenant, pool, status, cursor string, limit int) (api.List[api.StorageAllocation], error) {
	l, _, err := s.read(ctx, t.ledgerKey())
	if err != nil {
		return api.List[api.StorageAllocation]{}, err
	}
	out := api.List[api.StorageAllocation]{Items: []api.StorageAllocation{}}
	keys := slices.Sorted(maps.Keys(l.Allocations))
	for _, id := range keys {
		a := l.Allocations[id].visible(s.now())
		if id <= cursor || (pool != "" && a.Home.Name != pool) || (status != "" && a.Status != status) {
			continue
		}
		if len(out.Items) == limit {
			out.NextCursor = out.Items[len(out.Items)-1].ID
			break
		}
		out.Items = append(out.Items, a)
	}
	return out, nil
}

func checkTTL(seconds int64) error {
	if seconds < 0 || seconds > int64((365*24*time.Hour)/time.Second) {
		return api.Errorf(api.CodeInvalidRequest, "ttlSeconds must be zero (no expiration) or at most 365 days")
	}
	return nil
}

func expiry(now time.Time, ttl int64) *time.Time {
	if ttl == 0 {
		return nil
	}
	out := now.Add(time.Duration(ttl) * time.Second)
	return &out
}

func maxLimit(bytes int64) bool {
	return bytes > 0 && bytes <= 1<<50
}

func ValidateRequestKey(key string) error {
	if len(key) == 0 || len(key) > 128 || strings.ContainsAny(key, "\r\n\x00") {
		return api.Errorf(api.CodeInvalidRequest, "provide an Idempotency-Key from 1 to 128 bytes")
	}
	return nil
}

func (s *Service) Create(ctx context.Context, t Tenant, r api.StorageCreateRequest, place api.StoragePlacementResult, key string) (api.StorageAllocation, bool, error) {
	var out api.StorageAllocation
	if err := ValidateRequestKey(key); err != nil {
		return out, false, err
	}
	if err := r.Metadata.Validate(); err != nil {
		return out, false, err
	}
	if err := checkTTL(r.TTLSeconds); err != nil {
		return out, false, err
	}
	if r.Retention == "" {
		r.Retention = api.StorageRetain
	}
	if r.Retention != api.StorageRetain && r.Retention != api.StoragePurge {
		return out, false, api.Errorf(api.CodeInvalidRequest, "retention must be retain or purge")
	}
	if r.MaxBytes == 0 {
		r.MaxBytes = s.DefaultBytes
	}
	if !maxLimit(r.MaxBytes) {
		return out, false, api.Errorf(api.CodeInvalidRequest, "maxBytes is outside the supported range")
	}
	request, err := json.Marshal(r)
	if err != nil {
		return out, false, api.Errorf(api.CodeInvalidRequest, "invalid storage request")
	}
	hash := workspace.SHA(request)
	ledgerKey := t.ledgerKey()
	id := "sta_" + workspace.SHA([]byte(ledgerKey + "\n" + key))[:32]
	existed := false
	err = s.change(ctx, ledgerKey, func(l *ledger) error {
		now := s.now()
		existed = false
		if prior := l.Allocations[id]; prior != nil {
			if prior.RequestHash != hash {
				return conflict("idempotency key already has a different allocation request")
			}
			existed, out = true, prior.visible(now)
			return nil
		}
		if l.Closed {
			return conflict("project storage is closed for deletion")
		}
		if place.Selected == nil {
			return api.Errorf(api.CodeNoEligiblePool, "no eligible storage pool; run storage placement preview")
		}
		picked := *place.Selected
		if len(l.Allocations) >= MaxAllocations {
			return api.Errorf(api.CodeQuotaExceeded, "project allocation record limit reached")
		}
		out = api.StorageAllocation{
			ID: id, ProjectID: t.Project, Status: "active", Retention: r.Retention, Home: picked.Pool,
			Placement: r.StorageRequirements, CoLocation: r.CoLocation,
			ComputePool: picked.ComputePool, ComputeRegion: picked.ComputeRegion, CrossRegion: picked.CrossRegion,
			Metadata: r.Metadata, MaxBytes: r.MaxBytes, CreatedAt: now, ExpiresAt: expiry(now, r.TTLSeconds),
		}
		l.Allocations[id] = &allocation{StorageAllocation: out, RequestHash: hash, Org: t.Org, HomeEpoch: id,
			Fingerprint: s.pools[picked.Pool.Name].Fingerprint, Records: make(map[string]*version)}
		return nil
	})
	return out, existed, err
}

func (s *Service) Update(ctx context.Context, t Tenant, id string, r api.StorageUpdateRequest) (api.StorageAllocation, error) {
	var out api.StorageAllocation
	if r.Metadata != nil {
		if err := r.Metadata.Validate(); err != nil {
			return out, err
		}
	}
	if r.TTLSeconds != nil {
		if err := checkTTL(*r.TTLSeconds); err != nil {
			return out, err
		}
	}
	err := s.change(ctx, t.ledgerKey(), func(l *ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		now := s.now()
		if a.visible(now).Status != "active" {
			return conflict("only an active allocation can be updated")
		}
		if r.MaxBytes != nil {
			if !maxLimit(*r.MaxBytes) || *r.MaxBytes < a.used() {
				return api.Errorf(api.CodeInvalidRequest, "maxBytes must cover retained and in-flight bytes")
			}
			a.MaxBytes = *r.MaxBytes
		}
		if r.TTLSeconds != nil {
			a.ExpiresAt = expiry(now, *r.TTLSeconds)
		}
		if r.Metadata != nil {
			a.Metadata = *r.Metadata
		}
		out = a.visible(now)
		return nil
	})
	return out, err
}

func (s *Service) authorizedHome(ctx context.Context, t Tenant, a *allocation) (Pool, error) {
	p, err := s.home(a)
	if err != nil || s.CheckDestination == nil {
		return p, err
	}
	// Disabling admissions leaves the stable home available to authorized
	// existing allocations. Current residency and provider rules still apply.
	view := p.StoragePool
	view.Enabled = true
	return p, s.CheckDestination(ctx, t, a.visible(s.now()), view)
}

func (s *Service) Usage(ctx context.Context, t Tenant) (api.StorageProjectUsage, error) {
	l, _, err := s.read(ctx, t.ledgerKey())
	out := api.StorageProjectUsage{ProjectID: t.Project, MaxBytes: t.Limit}
	if err != nil {
		return out, err
	}
	for _, a := range l.Allocations {
		out.Usage.LogicalBytes += a.Usage.LogicalBytes
		out.Usage.RetainedBytes += a.Usage.RetainedBytes
		out.Usage.ReservedBytes += a.Usage.ReservedBytes
		out.Usage.ReplicaBytes += a.Usage.ReplicaBytes
		out.Usage.OldCopyBytes += a.Usage.OldCopyBytes
		out.Usage.UploadedBytes += a.Usage.UploadedBytes
		out.Usage.DownloadedBytes += a.Usage.DownloadedBytes
		out.Usage.MigratedBytes += a.Usage.MigratedBytes
	}
	return out, nil
}

// SealEmptyProject serializes project deletion with allocation admission.
func (s *Service) SealEmptyProject(ctx context.Context, t Tenant) error {
	return s.change(ctx, t.ledgerKey(), func(l *ledger) error {
		for _, a := range l.Allocations {
			if a.Status != "purged" {
				return conflict("release and purge project storage before deleting the project")
			}
		}
		l.Closed = true
		return nil
	})
}

func (s *Service) ReopenProject(ctx context.Context, t Tenant) error {
	return s.change(ctx, t.ledgerKey(), func(l *ledger) error {
		l.Closed = false
		return nil
	})
}
