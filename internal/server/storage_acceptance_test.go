//go:build !js

package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/adapters/fake"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/storage"
	"github.com/different-ai/differently/internal/storage/storagetest"
	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

func testAllocationPools() []storage.Pool {
	return []storage.Pool{
		{StoragePool: api.StoragePool{Name: "us-azure", Provider: "azure", Region: "eastus", Residency: []string{"us"}, Enabled: true},
			Fingerprint: "azure", Objects: storagetest.NewObjects()},
		{StoragePool: api.StoragePool{Name: "us-gcs", Provider: "gcs", Region: "us-east1", Residency: []string{"us"}, Enabled: true},
			Fingerprint: "gcs", Objects: storagetest.NewObjects()},
	}
}

func storageProjectKey(t *testing.T, h *harness, org, project string, compute bool) string {
	t.Helper()
	var key api.CreateAPIKeyResponse
	scopes := []string{"storage:read", "storage:write"}
	if compute {
		scopes = append(scopes, "sandboxes:read", "sandboxes:write", "sandboxes:exec", "usage:read")
	}
	h.must(201, "POST", "/v1/api-keys", operatorToken, api.CreateAPIKeyRequest{
		Name: "storage", OrgID: org, ProjectID: project, Scopes: scopes,
	}, &key)
	return key.Token
}

func saveStorageFile(t *testing.T, c *client.Client, id, key, base, content string) api.StorageVersion {
	t.Helper()
	m := api.WorkspaceManifest{Version: 1, Files: []api.WorkspaceFile{{Path: "readme.txt", Size: int64(len(content)), Mode: 0644, SHA256: workspace.SHA([]byte(content))}}}
	v, err := c.BeginStorageVersion(t.Context(), "", id, key, api.StorageVersionRequest{Manifest: m, BaseVersion: base})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.UploadStorageFile(t.Context(), "", id, v.ID, 0, []byte(content)); err != nil {
		t.Fatal(err)
	}
	v, err = c.CommitStorageVersion(t.Context(), "", id, v.ID, "commit-"+key)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestStorageHTTPWithNoCompute(t *testing.T) {
	h := newHarness(t, api.PlacementPolicy{External: api.ExternalNever})
	h.api.Storage = storage.New(storagetest.NewObjects(), testAllocationPools(), 1024)
	for _, name := range []string{"fc", "burst"} {
		p, err := h.store.GetPool(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		p.Enabled = false
		if err = h.store.UpsertPool(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	org, project, computeKey := h.tenant("storage-only", api.Quota{})
	h.must(200, "PATCH", "/v1/admin/projects/"+project, operatorToken, map[string]any{"quota": map[string]int64{"maxStorageBytes": 128}}, nil)
	key := storageProjectKey(t, h, org, project, false)
	org2, project2, _ := h.tenant("storage-other", api.Quota{})
	other := storageProjectKey(t, h, org2, project2, false)
	c := client.New(h.srv.URL, key)
	req := api.StorageCreateRequest{StoragePlacementRequest: api.StoragePlacementRequest{StoragePlacement: api.StoragePlacement{
		StorageRequirements: api.StorageRequirements{Residency: []string{"us"}}, UserRegion: "us-east1",
	}}, MaxBytes: 1024, Retention: api.StoragePurge}
	preview, err := c.PreviewStorage(t.Context(), req.StoragePlacementRequest)
	if err != nil || preview.Selected == nil || preview.Selected.Pool.Name != "us-gcs" {
		t.Fatalf("wrong storage preview %+v: %v", preview, err)
	}
	denied := req.StoragePlacementRequest
	denied.Residency = []string{"eu"}
	if out, err := c.PreviewStorage(t.Context(), denied); err != nil || out.Selected != nil || len(out.Candidates) != 2 {
		t.Fatalf("residency explanation %+v: %v", out, err)
	}
	a, err := c.AllocateStorage(t.Context(), req, "setup")
	if err != nil {
		t.Fatal(err)
	}
	if duplicate, err := c.AllocateStorage(t.Context(), req, "setup"); err != nil || duplicate.ID != a.ID {
		t.Fatalf("allocation retry returned %+v: %v", duplicate, err)
	}
	base := "/v1/storage/allocations/" + a.ID
	h.must(409, "DELETE", "/v1/projects/"+project, operatorToken, nil, nil)
	h.must(404, "GET", base, other, nil, nil)
	h.must(403, "GET", base, computeKey, nil, nil)
	h.must(403, "POST", "/v1/sandboxes/preview", key, nil, nil)
	v := saveStorageFile(t, c, a.ID, "write", "", "without compute")
	h.must(200, "GET", base+"/versions", key, nil, nil)
	var manifest api.StorageVersion
	h.must(200, "GET", base+"/versions/current", key, nil, &manifest)
	if manifest.ID != v.ID || manifest.Manifest.Files[0].SHA256 != workspace.SHA([]byte("without compute")) {
		t.Fatal("committed manifest differs")
	}
	if got, err := c.DownloadStorageFile(t.Context(), "", a.ID, v.ID, 0, ""); err != nil || string(got) != "without compute" {
		t.Fatalf("download failed: %q %v", got, err)
	}
	var usage api.StorageProjectUsage
	h.must(200, "GET", "/v1/storage/usage", key, nil, &usage)
	if usage.MaxBytes != 128 || usage.Usage.RetainedBytes != 15 || usage.Usage.DownloadedBytes != 15 {
		t.Fatalf("wrong project accounting: %+v", usage)
	}
	h.must(202, "DELETE", base, key, nil, nil)
	h.api.Storage.Sweep(t.Context(), nil)
	var released api.StorageAllocation
	h.must(200, "GET", base, key, nil, &released)
	if released.Status != "purged" || released.Usage.RetainedBytes != 0 {
		t.Fatalf("cleanup did not finish: %+v", released)
	}
	h.must(204, "DELETE", "/v1/projects/"+project, operatorToken, nil, nil)
}

func TestStorageWorkspaceAcceptance(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	var h *harness
	configured := false
	if endpoint := os.Getenv("DIFFERENTLY_TEST_ALLOCATIONS_S3_ENDPOINT"); endpoint != "" {
		configured = true
		bucket := os.Getenv("DIFFERENTLY_TEST_ALLOCATIONS_S3_BUCKET")
		prefix := time.Now().UTC().Format("dly-alloc-20060102-150405.000000000")
		t.Log("S3 acceptance prefix", prefix)
		h = newHarnessWith(t, api.PlacementPolicy{External: api.ExternalNever}, func(c *config.Config) {
			c.Storage = &config.StorageConfig{Catalog: "us-azure", DefaultBytes: 1024, Pools: []config.StoragePoolConfig{
				{Name: "us-azure", Residency: []string{"us"}, ComputeRegion: "eastus", Store: config.WorkspaceConfig{Driver: "s3", Endpoint: endpoint,
					Bucket: bucket, Prefix: prefix + "-azure", Region: "us-east-1", CredentialRef: "env:DIFFERENTLY_TEST_ALLOCATIONS_S3_CREDENTIAL"}},
				{Name: "us-gcs", Residency: []string{"us"}, ComputeRegion: "us-east1", Store: config.WorkspaceConfig{Driver: "s3", Endpoint: endpoint,
					Bucket: bucket, Prefix: prefix + "-gcs", Region: "us-east-1", CredentialRef: "env:DIFFERENTLY_TEST_ALLOCATIONS_S3_CREDENTIAL"}},
			}}
		}, nil)
	} else if az, gcs := os.Getenv("DIFFERENTLY_TEST_ALLOCATIONS_AZURE_ENDPOINT"), os.Getenv("DIFFERENTLY_TEST_ALLOCATIONS_GCS_BUCKET"); az != "" && gcs != "" {
		configured = true
		prefix := time.Now().UTC().Format("dly-alloc-20060102-150405.000000000")
		t.Log("managed acceptance prefix", prefix)
		h = newHarnessWith(t, api.PlacementPolicy{External: api.ExternalNever}, func(c *config.Config) {
			c.Storage = &config.StorageConfig{Catalog: "us-azure", DefaultBytes: 1024, Pools: []config.StoragePoolConfig{
				{Name: "us-azure", Residency: []string{"us"}, Store: config.WorkspaceConfig{Driver: "azure", Endpoint: az, Region: "eastus",
					Bucket: os.Getenv("DIFFERENTLY_TEST_ALLOCATIONS_AZURE_CONTAINER"), Prefix: prefix}},
				{Name: "us-gcs", Residency: []string{"us"}, Store: config.WorkspaceConfig{Driver: "gcs", Bucket: gcs, Region: "us-east1",
					Signer: os.Getenv("DIFFERENTLY_TEST_ALLOCATIONS_GCS_SIGNER"), Prefix: prefix}},
			}}
		}, nil)
	} else {
		h = newHarness(t, api.PlacementPolicy{External: api.ExternalNever})
		catalog := storagetest.NewObjects()
		h.api.Storage = storage.New(catalog, testAllocationPools(), 1024)
		h.api.Workspaces = &workspace.Repository{Objects: catalog}
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pools := map[string]*diskWorkspacePool{}
	for _, p := range []struct{ name, region, cloud string }{{"azure-exec", "eastus", "azure"}, {"gcp-exec", "us-east1", "gcp"}} {
		pool := api.Pool{Name: p.name, Region: p.region, Labels: map[string]string{"cloud": p.cloud}, Adapter: "opensandbox", Config: map[string]string{"runtime": "kubernetes", "egress": "none"}, Trust: api.TrustPrivate, Enabled: true}
		if err := h.store.UpsertPool(ctx, pool); err != nil {
			t.Fatal(err)
		}
		d := &diskWorkspacePool{Adapter: fake.New(fake.Options{Trust: pool.Trust, Features: []string{adapter.FeatureExec, adapter.FeatureFiles}}), root: filepath.Join(root, p.name)}
		h.pools.Set(pool, d)
		pools[p.name] = d
	}
	h.pools.Refresh(ctx)
	org, project, _ := h.tenant("storage-workspaces", api.Quota{})
	key := storageProjectKey(t, h, org, project, true)
	c := client.New(h.srv.URL, key)
	h.must(201, "PUT", "/v1/admin/templates/allocated", operatorToken, api.PutTemplateRequest{
		Images: map[string]string{"azure-exec": "allocated", "gcp-exec": "allocated"},
	}, nil)
	a, err := c.AllocateStorage(ctx, api.StorageCreateRequest{StoragePlacementRequest: api.StoragePlacementRequest{
		StoragePlacement: api.StoragePlacement{StorageRequirements: api.StorageRequirements{Pool: "us-azure", Residency: []string{"us"}}},
	}, MaxBytes: 1024, Retention: api.StoragePurge, Metadata: api.Metadata{"caller": json.RawMessage(`"example"`)}}, "allocation")
	if err != nil {
		t.Fatal(err)
	}
	initial := saveStorageFile(t, c, a.ID, "without-compute", "", "before attach")
	var ws api.Workspace
	h.must(201, "POST", "/v1/workspaces", key, api.WorkspaceCreateRequest{
		StorageID: a.ID, Directory: "/app/data", Template: "allocated", Classification: "private-only",
	}, &ws)
	var preview api.SandboxPreview
	h.must(200, "POST", "/v1/sandboxes/preview", key, api.PreviewSandboxRequest{
		WorkspaceID: ws.ID, CreateSandboxRequest: api.CreateSandboxRequest{Placement: &api.Placement{AllowedPools: []string{"gcp-exec"}}},
	}, &preview)
	if l := preview.StorageLocality; l == nil || l.CrossRegion == nil || !*l.CrossRegion || len(l.Options) != 3 {
		t.Fatalf("incorrect workspace locality: %+v", preview.StorageLocality)
	}
	scope := "project:" + project
	if err := h.store.PutPolicy(ctx, api.PlacementPolicy{Scope: scope, Storage: &api.StorageRequirements{Pool: "us-gcs"}}); err != nil {
		t.Fatal(err)
	}
	preview = api.SandboxPreview{}
	h.must(200, "POST", "/v1/sandboxes/preview", key, api.PreviewSandboxRequest{
		WorkspaceID: ws.ID, CreateSandboxRequest: api.CreateSandboxRequest{Placement: &api.Placement{AllowedPools: []string{"gcp-exec"}}},
	}, &preview)
	if preview.Refusal == nil || preview.StorageLocality.Options[0].Eligible || !preview.StorageLocality.Options[1].Eligible {
		t.Fatalf("preview must refuse keeping a disallowed home while offering migration: %+v", preview)
	}
	if err = h.store.DeletePolicy(ctx, scope); err != nil {
		t.Fatal(err)
	}
	go h.api.RunWorkspaces(ctx)
	work := func(kind, pool, copy string) api.WorkspaceOperation {
		t.Helper()
		var op api.WorkspaceOperation
		base := "/v1/workspaces/" + ws.ID
		keyHeader := http.Header{"Idempotency-Key": {kind + "-" + pool + "-" + copy}}
		req := api.WorkspaceOperationRequest{Pool: pool, Quiesced: kind == "move", ReadCopy: copy}
		if err := c.Do(ctx, "POST", base+"/"+kind, req, &op, keyHeader); err != nil {
			t.Fatal(err)
		}
		for ctx.Err() == nil {
			h.tick()
			h.must(200, "GET", base+"/operations/"+op.ID, key, nil, &op)
			if op.Status == "succeeded" {
				return op
			}
			if op.Status == "failed" {
				t.Fatalf("%s failed: %s", kind, op.Error)
			}
			time.Sleep(120 * time.Millisecond)
		}
		t.Fatalf("timed out %s (%s)", kind, op.Status)
		return op
	}
	file := func(sandbox, want string) string {
		t.Helper()
		rec, err := h.store.GetSandbox(ctx, sandbox)
		if err != nil {
			t.Fatal(err)
		}
		p := pools[rec.Pool].path(rec.BackendRef, "/app/data/readme.txt")
		raw, err := os.ReadFile(p)
		if err != nil || string(raw) != want {
			t.Fatalf("restore: %q %v", raw, err)
		}
		return p
	}
	attached := work("open", "", "")
	if r := attached.Result; r == nil || r.Action != "initialized" || r.Pool != "azure-exec" || r.StatePreserved != "files" {
		t.Fatalf("open did not verify the previously committed allocation: %+v", attached)
	}
	reuse := work("open", "azure-exec", "")
	if r := reuse.Result; r == nil || r.Action != "reused" || r.SandboxID != attached.Destination {
		t.Fatalf("open did not reuse the existing allocated writer: %+v", reuse)
	}
	if err := os.WriteFile(file(attached.Destination, "before attach"), []byte("after edit"), 0600); err != nil {
		t.Fatal(err)
	}
	moved := work("move", "gcp-exec", "")
	file(moved.Destination, "after edit")
	tid := storage.Tenant{Org: org, Project: project}
	op := func(target, kind, key string) api.StorageOperation {
		t.Helper()
		out, err := h.api.Storage.StartCopy(ctx, tid, a.ID, kind, target, api.StoragePurge, false, key)
		if err != nil {
			t.Fatal(err)
		}
		for range 12 {
			h.api.Storage.Sweep(ctx, nil)
			got, err := h.api.Storage.Operation(ctx, tid, a.ID, out.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status == "succeeded" {
				return got
			}
			if got.Error != "" {
				t.Fatal(got.Error)
			}
		}
		t.Fatal("storage operation did not finish")
		return out
	}
	if configured {
		scope := "project:" + project
		if err := h.store.PutPolicy(ctx, api.PlacementPolicy{Scope: scope, Storage: &api.StorageRequirements{Residency: []string{"eu"}}}); err != nil {
			t.Fatal(err)
		}
		_, err := c.ReplicateStorage(ctx, "", a.ID, "forbidden", api.StorageReplicaRequest{Pool: "us-gcs"})
		if !api.IsCode(err, api.CodeNoEligiblePool) {
			t.Fatalf("residency denial did not stop copy: %v", err)
		}
		if err = h.store.DeletePolicy(ctx, scope); err != nil {
			t.Fatal(err)
		}
	}
	op("us-gcs", "migrate", "storage-east")
	if err := os.WriteFile(file(moved.Destination, "after edit"), []byte("from gcp"), 0600); err != nil {
		t.Fatal(err)
	}
	work("checkpoint", "", "")
	copy := op("us-azure", "replica", "nearby")
	var current api.StorageAllocation
	h.must(200, "GET", "/v1/storage/allocations/"+a.ID, key, nil, &current)
	if current.WorkspaceID != ws.ID || current.Home.Name != "us-gcs" || current.ProjectID != project || current.Usage.ReplicaBytes != 8 || string(current.Metadata["caller"]) != `"example"` {
		t.Fatalf("workspace identity or usage did not carry: %+v", current)
	}
	if raw, err := c.DownloadStorageFile(ctx, "", a.ID, initial.ID, 0, ""); err != nil || string(raw) != "before attach" {
		t.Fatalf("migration lost retained previous version: %v", err)
	}
	if raw, err := c.DownloadStorageFile(ctx, "", a.ID, "current", 0, copy.ID); err != nil || string(raw) != "from gcp" {
		t.Fatalf("replica download failed: %v", err)
	}
	h.must(202, "DELETE", "/v1/sandboxes/"+moved.Destination, key, nil, nil)
	for ctx.Err() == nil {
		h.tick()
		if h.get(key, moved.Destination).Status.Terminal() {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	recovered := work("open", "azure-exec", copy.ID)
	if r := recovered.Result; r == nil || r.Action != "restored" || r.CheckpointAt == nil || r.SandboxID == moved.Destination {
		t.Fatalf("open did not recover the checkpoint from the verified copy: %+v", recovered)
	}
	file(recovered.Destination, "from gcp")
	op("us-azure", "migrate", "storage-west")
	if raw, err := c.DownloadStorageFile(ctx, "", a.ID, "current", 0, ""); err != nil || string(raw) != "from gcp" {
		t.Fatalf("reverse migration lost current data: %v", err)
	}
	h.must(202, "DELETE", "/v1/sandboxes/"+recovered.Destination, key, nil, nil)
	for ctx.Err() == nil {
		h.tick()
		if h.get(key, recovered.Destination).Status.Terminal() {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	h.must(200, "DELETE", "/v1/workspaces/"+ws.ID+"/storage", key, nil, nil)
	h.must(202, "DELETE", "/v1/storage/allocations/"+a.ID, key, nil, nil)
	for range 3 {
		h.api.Storage.Sweep(ctx, nil)
	}
	current = api.StorageAllocation{}
	h.must(200, "GET", "/v1/storage/allocations/"+a.ID, key, nil, &current)
	if current.Status != "purged" || current.Usage.RetainedBytes != 0 || len(current.Copies) != 0 {
		t.Fatalf("allocation cleanup incomplete: %+v", current)
	}
}
