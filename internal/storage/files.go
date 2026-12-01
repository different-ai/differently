package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/api"
)

const maxManifestBytes = 4 << 20

func loadManifest(ctx context.Context, p Pool, prefix string, v *version) (api.WorkspaceManifest, error) {
	raw, _, err := p.Objects.Get(ctx, prefix+"manifest", maxManifestBytes)
	if err != nil || workspace.SHA(raw) != v.ManifestHash {
		return api.WorkspaceManifest{}, unavailable("version manifest is unavailable or failed integrity verification")
	}
	var m api.WorkspaceManifest
	if json.Unmarshal(raw, &m) != nil {
		return m, unavailable("invalid stored version manifest")
	}
	return m, nil
}

func createObject(ctx context.Context, obj workspace.Objects, key string, raw []byte, max int64) error {
	err := obj.Put(ctx, key, raw, "")
	if errors.Is(err, workspace.ErrChanged) {
		got, _, readErr := obj.Get(ctx, key, max)
		if readErr == nil && bytes.Equal(got, raw) {
			return nil
		}
		return conflict("existing storage object has different contents")
	}
	if err != nil {
		return unavailable("storage write could not be confirmed; retry the same request")
	}
	return nil
}

func (s *Service) BeginVersion(ctx context.Context, t Tenant, id string, r api.StorageVersionRequest, key, writer string) (api.StorageVersion, error) {
	var out api.StorageVersion
	if err := ValidateRequestKey(key); err != nil {
		return out, err
	}
	manifest, err := workspace.Normalize(r.Manifest)
	if err != nil {
		return out, err
	}
	raw, err := json.Marshal(manifest)
	if err != nil || len(raw) > maxManifestBytes {
		return out, api.Errorf(api.CodeInvalidRequest, "version manifest is too large")
	}
	hash := workspace.SHA(raw)
	var total int64
	for _, f := range manifest.Files {
		total += f.Size
	}
	versionID := "stv_" + workspace.SHA([]byte(id + "\n" + key))[:32]
	ledgerKey := t.ledgerKey()
	var home Pool
	var epoch string
	err = s.change(ctx, ledgerKey, func(l ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		now := s.now()
		if a.WorkspaceID != writer {
			return conflict("allocation is assigned to another writer")
		}
		if v := a.Records[versionID]; v != nil {
			if v.ManifestHash != hash || v.BaseVersion != r.BaseVersion {
				return conflict("idempotency key already has a different version request")
			}
			out = v.StorageVersion
			if v.Status != "pending" {
				return nil
			}
		}
		if err := a.canWrite(now, writer); err != nil {
			return err
		}
		home, err = s.authorizedHome(ctx, t, a)
		epoch = a.HomeEpoch
		if err != nil {
			return err
		}
		if existing := a.Records[versionID]; existing != nil {
			if !now.Before(existing.ExpiresAt) {
				return conflict("upload reservation has expired")
			}
			existing.WriteUntil = now.Add(writeWindow)
			return nil
		}
		if r.BaseVersion != a.CurrentVersion {
			return conflict("baseVersion differs from the current version")
		}
		if len(a.Records) >= MaxVersions {
			return api.Errorf(api.CodeQuotaExceeded, "allocation version record limit reached")
		}
		pending := 0
		for _, v := range a.Records {
			if v.Status == "pending" || v.Status == "abandoned" {
				pending++
			}
		}
		if pending >= MaxPendingVersions {
			return api.Errorf(api.CodeQuotaExceeded, "allocation has too many unfinished versions")
		}
		if total > a.MaxBytes-a.used() {
			return api.Errorf(api.CodeQuotaExceeded, "allocation byte limit would be exceeded")
		}
		if t.Limit > 0 && total > t.Limit-projectBytes(l) {
			return api.Errorf(api.CodeQuotaExceeded, "project storage byte limit would be exceeded")
		}
		out = api.StorageVersion{ID: versionID, Bytes: total, BaseVersion: a.CurrentVersion, Status: "pending",
			ExpiresAt: now.Add(ReservationLifetime)}
		a.Records[versionID] = &version{StorageVersion: out, ManifestHash: hash, Written: make(map[int]bool),
			WriteUntil: now.Add(writeWindow)}
		a.Usage.ReservedBytes += total
		return nil
	})
	if err != nil {
		return api.StorageVersion{}, err
	}
	if out.Status == "pending" {
		putCtx, cancel := context.WithTimeout(ctx, writeWindow-5*time.Second)
		defer cancel()
		if err := createObject(putCtx, home.Objects, versionPrefix(ledgerKey, id, epoch, versionID)+"manifest", raw, maxManifestBytes); err != nil {
			return api.StorageVersion{}, err
		}
	}
	out.Manifest = &manifest
	return out, nil
}

func canUpload(a *allocation, v *version, now time.Time, writer string) error {
	if err := a.canWrite(now, writer); err != nil {
		return err
	}
	if v == nil || v.Status != "pending" || !now.Before(v.ExpiresAt) {
		return conflict("upload reservation is no longer active")
	}
	return nil
}

func (s *Service) Upload(ctx context.Context, t Tenant, id, vid string, index int, body io.Reader, writer string) error {
	a, err := s.get(ctx, t, id)
	if err != nil {
		return err
	}
	if err := canUpload(a, a.Records[vid], s.now(), writer); err != nil {
		return err
	}
	home, err := s.authorizedHome(ctx, t, a)
	if err != nil {
		return err
	}
	ledgerKey := t.ledgerKey()
	prefix := versionPrefix(ledgerKey, id, a.HomeEpoch, vid)
	m, err := loadManifest(ctx, home, prefix, a.Records[vid])
	if err != nil {
		return err
	}
	if index < 0 || index >= len(m.Files) {
		return missing("file index not present in version")
	}
	file := m.Files[index]
	raw, err := io.ReadAll(io.LimitReader(body, file.Size+1))
	if err != nil || int64(len(raw)) != file.Size || workspace.SHA(raw) != file.SHA256 {
		return api.Errorf(api.CodeInvalidRequest, "upload size or SHA-256 differs from the manifest")
	}
	alreadyWritten := false
	if err := s.change(ctx, ledgerKey, func(l ledger) error {
		current, err := l.allocation(id)
		if err != nil {
			return err
		}
		now := s.now()
		v := current.Records[vid]
		if err := canUpload(current, v, now, writer); err != nil {
			return err
		}
		if current.Fingerprint != home.Fingerprint {
			return conflict("storage home changed during transfer; retry")
		}
		alreadyWritten = v.Written[index]
		v.WriteUntil = now.Add(writeWindow)
		return nil
	}); err != nil || alreadyWritten {
		return err
	}
	storeCtx, cancel := context.WithTimeout(ctx, writeWindow-5*time.Second)
	defer cancel()
	if err := createObject(storeCtx, home.Objects, fileKey(prefix, index), raw, file.Size); err != nil {
		return err
	}
	return s.change(ctx, ledgerKey, func(l ledger) error {
		current, err := l.allocation(id)
		if err != nil {
			return err
		}
		v := current.Records[vid]
		if err := canUpload(current, v, s.now(), writer); err != nil {
			return err
		}
		if v.Written == nil {
			v.Written = make(map[int]bool)
		}
		if !v.Written[index] {
			v.Written[index] = true
			current.Usage.UploadedBytes += file.Size
		}
		return nil
	})
}

func readFile(ctx context.Context, pool Pool, prefix string, index int, f api.WorkspaceFile) ([]byte, error) {
	body, _, err := pool.Objects.Get(ctx, fileKey(prefix, index), f.Size)
	if err != nil || int64(len(body)) != f.Size || workspace.SHA(body) != f.SHA256 {
		return nil, unavailable("storage file is unavailable or failed SHA-256 verification")
	}
	return body, nil
}

func (s *Service) Commit(ctx context.Context, t Tenant, id, vid, writer string) (api.StorageVersion, error) {
	a, err := s.get(ctx, t, id)
	if err != nil {
		return api.StorageVersion{}, err
	}
	v := a.Records[vid]
	if v == nil {
		return api.StorageVersion{}, missing("version not found")
	}
	if a.WorkspaceID != writer {
		return api.StorageVersion{}, conflict("allocation is assigned to another writer")
	}
	if v.Status == "committed" {
		return s.Version(ctx, t, id, vid)
	}
	if err := canUpload(a, v, s.now(), writer); err != nil {
		return api.StorageVersion{}, err
	}
	home, err := s.authorizedHome(ctx, t, a)
	if err != nil {
		return api.StorageVersion{}, err
	}
	ledgerKey := t.ledgerKey()
	prefix := versionPrefix(ledgerKey, id, a.HomeEpoch, vid)
	manifest, err := loadManifest(ctx, home, prefix, v)
	if err != nil {
		return api.StorageVersion{}, err
	}
	if len(v.Written) != len(manifest.Files) {
		return api.StorageVersion{}, conflict("upload is incomplete")
	}
	for i, f := range manifest.Files {
		if _, err := readFile(ctx, home, prefix, i, f); err != nil {
			return api.StorageVersion{}, err
		}
	}
	var out api.StorageVersion
	err = s.change(ctx, ledgerKey, func(l ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		v := a.Records[vid]
		if v != nil && v.Status == "committed" && a.WorkspaceID == writer {
			out = v.StorageVersion
			return nil
		}
		now := s.now()
		if err := canUpload(a, v, now, writer); err != nil {
			return err
		}
		if v.BaseVersion != a.CurrentVersion || a.Fingerprint != home.Fingerprint {
			return conflict("version base or storage home changed; begin from the current version")
		}
		v.Status, v.CommittedAt = "committed", &now
		v.Written = nil
		a.CurrentVersion, a.LastVerifiedAt = vid, &now
		a.Usage.ReservedBytes -= v.Bytes
		a.Usage.RetainedBytes += v.Bytes
		a.Usage.LogicalBytes = v.Bytes
		out = v.StorageVersion
		return nil
	})
	if err == nil {
		out.Manifest = &manifest
	}
	return out, err
}

func (s *Service) Versions(ctx context.Context, t Tenant, id string) ([]api.StorageVersion, error) {
	a, err := s.get(ctx, t, id)
	if err != nil {
		return nil, err
	}
	out := []api.StorageVersion{}
	for _, v := range a.Records {
		out = append(out, v.StorageVersion)
	}
	slices.SortFunc(out, func(a, b api.StorageVersion) int {
		if a.CommittedAt != nil && b.CommittedAt != nil {
			return b.CommittedAt.Compare(*a.CommittedAt)
		}
		if a.CommittedAt == nil && b.CommittedAt != nil {
			return 1
		}
		if a.CommittedAt != nil {
			return -1
		}
		return a.ExpiresAt.Compare(b.ExpiresAt)
	})
	return out, nil
}

func (s *Service) Version(ctx context.Context, t Tenant, id, vid string) (api.StorageVersion, error) {
	a, err := s.get(ctx, t, id)
	if err != nil {
		return api.StorageVersion{}, err
	}
	if vid == "current" {
		vid = a.CurrentVersion
	}
	v := a.Records[vid]
	if v == nil || v.Status != "committed" || a.Status == "purged" || a.Status == "purging" || (a.Retention == api.StoragePurge && a.visible(s.now()).Status == "expired") {
		return api.StorageVersion{}, missing("committed version not found")
	}
	home, err := s.authorizedHome(ctx, t, a)
	if err != nil {
		return api.StorageVersion{}, err
	}
	m, err := loadManifest(ctx, home, versionPrefix(t.ledgerKey(), id, a.HomeEpoch, vid), v)
	out := v.StorageVersion
	out.Manifest = &m
	return out, err
}

func (s *Service) DownloadFrom(ctx context.Context, t Tenant, id, vid string, index int, copyID string) ([]byte, api.WorkspaceFile, string, error) {
	var file api.WorkspaceFile
	a, err := s.get(ctx, t, id)
	if err != nil {
		return nil, file, "", err
	}
	if vid == "current" {
		vid = a.CurrentVersion
	}
	v := a.Records[vid]
	if v == nil || v.Status != "committed" || a.Status == "purged" || a.Status == "purging" || (a.Retention == api.StoragePurge && a.visible(s.now()).Status == "expired") {
		return nil, file, "", missing("committed version not found")
	}
	ledgerKey := t.ledgerKey()
	var pool Pool
	var payload []byte
	var prefix string
	fallback := false
	if copyID != "" {
		copy, ok := a.CopyState[copyID]
		if !ok || copy.Kind != "replica" || copy.Deleting {
			return nil, file, "", missing("read-only storage copy not found")
		}
		var configured bool
		pool, configured = s.pools[copy.Pool.Name]
		fallback = copy.FallbackHome
		switch {
		case copy.VersionID != vid:
			err = conflict("read-only copy has not verified the requested version")
		case !configured || pool.Fingerprint != copy.Fingerprint:
			err = unavailable("replica destination was removed or changed")
		case s.CheckDestination != nil:
			err = s.CheckDestination(ctx, t, a.visible(s.now()), pool.StoragePool)
		}
		if err == nil {
			prefix = copy.Prefix
			payload, file, err = versionFile(ctx, pool, prefix, v, index)
		}
		if err != nil && !fallback {
			return nil, file, "", err
		}
	}
	if prefix == "" || (err != nil && fallback) {
		pool, err = s.authorizedHome(ctx, t, a)
		if err != nil {
			return nil, file, "", err
		}
		payload, file, err = versionFile(ctx, pool, versionPrefix(ledgerKey, id, a.HomeEpoch, vid), v, index)
		if err != nil {
			return nil, file, "", err
		}
	}
	err = s.change(ctx, ledgerKey, func(l ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		if a.Status == "purging" || a.Status == "purged" {
			return missing("allocation has been purged")
		}
		a.Usage.DownloadedBytes += file.Size
		return nil
	})
	return payload, file, pool.Name, err
}

func versionFile(ctx context.Context, pool Pool, prefix string, v *version, index int) ([]byte, api.WorkspaceFile, error) {
	m, err := loadManifest(ctx, pool, prefix, v)
	if err != nil {
		return nil, api.WorkspaceFile{}, err
	}
	if index < 0 || index >= len(m.Files) {
		return nil, api.WorkspaceFile{}, missing("file index not present in version")
	}
	file := m.Files[index]
	payload, err := readFile(ctx, pool, prefix, index, file)
	return payload, file, err
}

func (s *Service) Abort(ctx context.Context, t Tenant, id, vid string) error {
	return s.change(ctx, t.ledgerKey(), func(l ledger) error {
		a, err := l.allocation(id)
		if err != nil {
			return err
		}
		if a.WorkspaceID != "" {
			return conflict("allocation is assigned to a workspace writer")
		}
		v := a.Records[vid]
		if v == nil {
			return nil
		}
		if v.Status == "aborted" {
			return nil
		}
		if v.Status == "committed" {
			return conflict("a committed version cannot be aborted")
		}
		v.Status = "abandoned"
		return nil
	})
}

func storageVersionID(id, key string) string {
	return "stv_" + workspace.SHA([]byte(id + "\n" + key))[:32]
}
