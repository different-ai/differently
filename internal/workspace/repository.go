package workspace

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/different-ai/differently/internal/id"
	"github.com/different-ai/differently/pkg/api"
)

const metadataLimit = 4 << 20

type Repository struct{ Objects Objects }

type Tenant struct{ Org, Project string }

type Record struct {
	api.Workspace
	Tenant
	Operations  map[string]Operation
	LastAttempt time.Time
}

type Operation struct {
	api.WorkspaceOperation
	SandboxMetadata api.Metadata
	InitialFiles    bool
	InitializeEmpty bool
	WakeAction      string
	WakeAttemptAt   time.Time
	EgressCeiling   *api.Egress
	ExternalCeiling string
	UploadedBytes   int64
	ReusedBytes     int64
	Resources       *api.Resources
	TokenHash       string
	ManifestHash    string
	LeaseUntil      time.Time
}

type SeedRecord struct {
	api.WorkspaceSeed
	OperationID string
}

func (t Tenant) key() string { return SHA([]byte(t.Org + "/" + t.Project)) }

func stateKey(t Tenant, id string) string { return "state/" + t.key() + "/" + id }
func seedKey(t Tenant, ref api.WorkspaceSeedRef) string {
	return "seeds/" + t.key() + "/" + ref.Name + "/" + ref.Version
}
func checkpointKey(t Tenant, wid, op string) string {
	return "checkpoints/" + t.key() + "/" + wid + "/" + op
}
func blobKey(t Tenant, sha string) string      { return "blobs/" + t.key() + "/" + sha }
func stageKey(t Tenant, op, sha string) string { return "staging/" + t.key() + "/" + op + "/" + sha }

func read[T any](ctx context.Context, obj Objects, key string) (T, string, error) {
	var out T
	data, etag, err := obj.Get(ctx, key, metadataLimit)
	if err != nil {
		return out, "", err
	}
	if json.Unmarshal(data, &out) != nil {
		return out, "", errStorage
	}
	return out, etag, nil
}

func write(ctx context.Context, obj Objects, key string, value any, match string) error {
	data, err := json.Marshal(value)
	if err != nil || len(data) > metadataLimit {
		return errStorage
	}
	return obj.Put(ctx, key, data, match)
}

func (r Repository) Load(ctx context.Context, t Tenant, wid string) (Record, error) {
	ws, _, err := read[Record](ctx, r.Objects, stateKey(t, wid))
	return ws, err
}

func (r Repository) Create(ctx context.Context, ws Record) error {
	return write(ctx, r.Objects, stateKey(ws.Tenant, ws.ID), ws, "")
}

func (r Repository) Update(ctx context.Context, t Tenant, wid string, fn func(*Record) error) (Record, error) {
	key := stateKey(t, wid)
	for range 6 {
		ws, etag, err := read[Record](ctx, r.Objects, key)
		if err != nil {
			return ws, err
		}
		if err := fn(&ws); err != nil {
			return ws, err
		}
		err = write(ctx, r.Objects, key, ws, etag)
		if !errors.Is(err, ErrChanged) {
			return ws, err
		}
	}
	return Record{}, ErrChanged
}

func (r Repository) Active(ctx context.Context) ([]Record, error) {
	keys, err := r.Objects.List(ctx, "state/")
	if err != nil {
		return nil, err
	}
	var out []Record
	for _, key := range keys {
		ws, _, err := read[Record](ctx, r.Objects, key)
		if err == nil && (ws.OperationID != "" || ws.CheckpointIntervalSeconds > 0 && ws.SandboxID != "") {
			out = append(out, ws)
		}
	}
	return out, nil
}

func (r Repository) List(ctx context.Context, t Tenant, limit int, cursor string) ([]api.Workspace, string, error) {
	prefix := "state/" + t.key() + "/"
	keys, err := r.Objects.List(ctx, prefix)
	if err != nil {
		return nil, "", err
	}
	slices.Sort(keys)
	slices.Reverse(keys)
	items := []api.Workspace{}
	for _, key := range keys {
		if cursor != "" && key >= prefix+cursor {
			continue
		}
		if len(items) == limit {
			return items, items[len(items)-1].ID, nil
		}
		record, _, err := read[Record](ctx, r.Objects, key)
		if err != nil {
			return nil, "", err
		}
		items = append(items, record.Workspace)
	}
	return items, "", nil
}

func (r Repository) Seed(ctx context.Context, t Tenant, ref api.WorkspaceSeedRef) (SeedRecord, error) {
	out, _, err := read[SeedRecord](ctx, r.Objects, seedKey(t, ref))
	return out, err
}

func (r Repository) BeginSeed(ctx context.Context, t Tenant, ref api.WorkspaceSeedRef, manifest api.WorkspaceManifest) (SeedRecord, error) {
	want := SeedRecord{WorkspaceSeed: api.WorkspaceSeed{WorkspaceSeedRef: ref, Manifest: manifest}, OperationID: id.New("sdu")}
	err := write(ctx, r.Objects, seedKey(t, ref), want, "")
	if errors.Is(err, ErrChanged) {
		got, err := r.Seed(ctx, t, ref)
		if err == nil && !reflect.DeepEqual(got.Manifest, manifest) {
			return got, api.Errorf(api.CodeConflict, "seed version already has a different manifest")
		}
		return got, err
	}
	return want, err
}

func (r Repository) PublishSeed(ctx context.Context, t Tenant, ref api.WorkspaceSeedRef, now time.Time) (SeedRecord, error) {
	key := seedKey(t, ref)
	record, etag, err := read[SeedRecord](ctx, r.Objects, key)
	if err != nil || record.PublishedAt != nil {
		return record, err
	}
	if _, err := r.VerifyUploads(ctx, t, record.OperationID, record.Manifest); err != nil {
		return record, err
	}
	record.PublishedAt = &now
	if err := write(ctx, r.Objects, key, record, etag); errors.Is(err, ErrChanged) {
		return r.Seed(ctx, t, ref)
	} else if err != nil {
		return record, err
	}
	r.CleanUploads(ctx, t, record.OperationID, record.Manifest)
	return record, nil
}

func (r Repository) SaveManifest(ctx context.Context, t Tenant, wid, op string, manifest api.WorkspaceManifest) error {
	key := checkpointKey(t, wid, op)
	if err := write(ctx, r.Objects, key, manifest, ""); !errors.Is(err, ErrChanged) {
		return err
	}
	past, _, err := read[api.WorkspaceManifest](ctx, r.Objects, key)
	if err == nil && !reflect.DeepEqual(past, manifest) {
		return api.Errorf(api.CodeConflict, "checkpoint already has a different manifest")
	}
	return err
}

func (r Repository) Latest(ctx context.Context, ws Record) (api.WorkspaceManifest, error) {
	if ws.Checkpoint != nil {
		m, _, err := read[api.WorkspaceManifest](ctx, r.Objects, checkpointKey(ws.Tenant, ws.ID, ws.Checkpoint.ID))
		return m, err
	}
	if ws.Seed != nil {
		seed, err := r.Seed(ctx, ws.Tenant, *ws.Seed)
		return seed.Manifest, err
	}
	return api.WorkspaceManifest{Version: 1, Files: []api.WorkspaceFile{}}, nil
}

func (r Repository) UploadPlan(ctx context.Context, t Tenant, op string, m api.WorkspaceManifest, sign bool) (map[string]api.WorkspaceBlobURL, error) {
	out := make(map[string]api.WorkspaceBlobURL)
	for _, f := range m.Files {
		if _, ok := out[f.SHA256]; ok {
			continue
		}
		have, err := r.Objects.Has(ctx, blobKey(t, f.SHA256), f.Size)
		if err != nil {
			return nil, err
		}
		if !have {
			var grant api.WorkspaceBlobURL
			if sign {
				grant, err = r.Objects.Sign(ctx, http.MethodPut, stageKey(t, op, f.SHA256), f)
				if err != nil {
					return nil, err
				}
			}
			out[f.SHA256] = grant
		}
	}
	return out, nil
}

type UploadTotals struct {
	Uploaded, Reused           int
	UploadedBytes, ReusedBytes int64
}

func (r Repository) VerifyUploads(ctx context.Context, t Tenant, op string, m api.WorkspaceManifest) (UploadTotals, error) {
	var counts UploadTotals
	seen := map[string]bool{}
	for _, f := range m.Files {
		if seen[f.SHA256] {
			continue
		}
		seen[f.SHA256] = true
		final := blobKey(t, f.SHA256)
		have, err := r.Objects.Has(ctx, final, f.Size)
		if err != nil {
			return counts, err
		}
		if have {
			counts.Reused++
			counts.ReusedBytes += f.Size
			continue
		}
		data, _, err := r.Objects.Get(ctx, stageKey(t, op, f.SHA256), MaxFileSize)
		if err != nil || verify(f, data) != nil {
			return counts, api.Errorf(api.CodeConflict, "workspace upload is incomplete or failed SHA-256 verification")
		}
		if err := r.Objects.Put(ctx, final, data, ""); err != nil && !errors.Is(err, ErrChanged) {
			return counts, err
		}
		counts.Uploaded++
		counts.UploadedBytes += f.Size
	}
	return counts, nil
}

func (r Repository) Usage(ctx context.Context, ws Record) (api.WorkspaceUsage, error) {
	usage := api.WorkspaceUsage{WorkspaceID: ws.ID, ProjectID: ws.Project, SandboxID: ws.SandboxID, Metadata: ws.Metadata}
	current, err := r.Latest(ctx, ws)
	if err != nil {
		return usage, err
	}
	usage.Files = len(current.Files)
	for _, file := range current.Files {
		usage.LogicalBytes += file.Size
	}
	seen := map[string]bool{}
	retain := func(manifest api.WorkspaceManifest) {
		for _, file := range manifest.Files {
			if !seen[file.SHA256] {
				usage.RetainedBytes += file.Size
				seen[file.SHA256] = true
			}
		}
	}
	retain(current)
	if ws.Checkpoint != nil {
		usage.LastCheckpointAt = &ws.Checkpoint.CommittedAt
	}
	if ws.Seed != nil {
		seed, err := r.Seed(ctx, ws.Tenant, *ws.Seed)
		if err != nil {
			return usage, err
		}
		retain(seed.Manifest)
	}
	for _, op := range ws.Operations {
		usage.UploadedBytes += op.UploadedBytes
		usage.ReusedBytes += op.ReusedBytes
		usage.RestoredBytes += op.RestoredBytes
		if op.Checkpoint == "" || ws.Checkpoint != nil && ws.Checkpoint.ID == op.Checkpoint {
			continue
		}
		manifest, _, err := read[api.WorkspaceManifest](ctx, r.Objects, checkpointKey(ws.Tenant, ws.ID, op.Checkpoint))
		if err != nil {
			return usage, err
		}
		retain(manifest)
	}
	return usage, nil
}

func (r Repository) CleanUploads(ctx context.Context, t Tenant, op string, m api.WorkspaceManifest) {
	seen := map[string]bool{}
	for _, f := range m.Files {
		if !seen[f.SHA256] {
			seen[f.SHA256] = true
			_ = r.Objects.Delete(ctx, stageKey(t, op, f.SHA256))
		}
	}
}

func (r Repository) DeleteStaging(ctx context.Context, t Tenant, op string) error {
	keys, err := r.Objects.List(ctx, "staging/"+t.key()+"/"+op+"/")
	if err != nil {
		return err
	}
	for _, key := range keys {
		if err := r.Objects.Delete(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

func CheckToken(want, supplied string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(want), []byte(SHA([]byte(supplied)))) == 1
}

func (r Repository) ReadCommittedBlob(ctx context.Context, t Tenant, f api.WorkspaceFile) ([]byte, error) {
	data, _, err := r.Objects.Get(ctx, blobKey(t, f.SHA256), f.Size)
	if err != nil || verify(f, data) != nil {
		return nil, errStorage
	}
	return data, nil
}
