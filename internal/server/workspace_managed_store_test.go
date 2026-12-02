package server_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/adapters/fake"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

// Run against a dedicated container or bucket. This leaves the test workspace
// under its own prefix for inspection.
func TestWorkspaceManagedStore(t *testing.T) {
	for _, cfg := range []config.WorkspaceConfig{
		{Driver: "azure", Endpoint: os.Getenv("DIFFERENTLY_TEST_WORKSPACE_AZURE_ENDPOINT"),
			Bucket: os.Getenv("DIFFERENTLY_TEST_WORKSPACE_AZURE_CONTAINER"), AzureIdentity: os.Getenv("DIFFERENTLY_TEST_WORKSPACE_AZURE_IDENTITY")},
		{Driver: "gcs", Bucket: os.Getenv("DIFFERENTLY_TEST_WORKSPACE_GCS_BUCKET"), Signer: os.Getenv("DIFFERENTLY_TEST_WORKSPACE_GCS_SIGNER")},
		{Driver: "s3", Bucket: os.Getenv("DIFFERENTLY_TEST_WORKSPACE_AWS_BUCKET"), Region: os.Getenv("DIFFERENTLY_TEST_WORKSPACE_AWS_REGION"), AWSIdentity: "default"},
	} {
		name := cfg.Driver
		if cfg.AWSIdentity != "" {
			name = "aws"
		}
		t.Run(name, func(t *testing.T) {
			if cfg.Bucket == "" {
				t.Skip("set the managed workspace destination environment variables to run this check")
			}
			cfg.Prefix = fmt.Sprintf("workspace-acceptance-%d", time.Now().UnixNano())
			if err := cfg.Validate(); err != nil {
				t.Fatal(err)
			}
			t.Log("storage prefix", cfg.Prefix)
			checkManagedWorkspace(t, cfg)
		})
	}
}

func checkManagedWorkspace(t *testing.T, cfg config.WorkspaceConfig) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	h := newHarnessWith(t, api.PlacementPolicy{External: api.ExternalNever}, func(c *config.Config) {
		c.Workspaces = &cfg
	}, nil)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pools := make(map[string]*diskWorkspacePool)
	for _, name := range []string{"azure-local", "gcp-local"} {
		pool := api.Pool{Name: name, Adapter: "fake", Trust: api.TrustPrivate, Enabled: true}
		if err := h.store.UpsertPool(ctx, pool); err != nil {
			t.Fatal(err)
		}
		p := &diskWorkspacePool{
			Adapter: fake.New(fake.Options{Trust: pool.Trust, Features: []string{adapter.FeatureExec, adapter.FeatureFiles}}),
			root:    filepath.Join(root, name),
		}
		h.pools.Set(pool, p)
		pools[name] = p
	}
	h.pools.Refresh(ctx)
	_, _, key := h.tenant("managed-workspace", api.Quota{})
	h.must(201, "PUT", "/v1/admin/templates/managed-portable", operatorToken, api.PutTemplateRequest{
		Images: map[string]string{"azure-local": "test-azure", "gcp-local": "test-gcp"},
	}, nil)
	cl := client.New(h.srv.URL, key)

	const seedContent = "seed content"
	sum := workspace.SHA([]byte(seedContent))
	m := api.WorkspaceManifest{Version: 1, Files: []api.WorkspaceFile{
		{Path: "readme.txt", Mode: 0644, Size: int64(len(seedContent)), SHA256: sum},
	}}
	begin := func(version string) api.WorkspaceBlobURL {
		t.Helper()
		var reply api.WorkspaceSeedUpload
		h.must(200, "POST", "/v1/workspace-seeds", key, api.WorkspaceSeedRequest{
			WorkspaceSeedRef: api.WorkspaceSeedRef{Name: "starter", Version: version}, Manifest: m,
		}, &reply)
		if grant, ok := reply.Uploads[sum]; ok {
			return grant
		}
		t.Fatal("seed staging grant missing")
		return api.WorkspaceBlobURL{}
	}
	httpClient := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	transfer := func(method, address, data string, headers map[string]string) int {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, address, strings.NewReader(data))
		if err != nil {
			t.Fatal("invalid transfer grant")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatal("managed transfer failed at HTTP transport")
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return resp.StatusCode
	}
	bad := begin("bad")
	if status := transfer(http.MethodPut, bad.URL, "bad  content", bad.Headers); status/100 != 2 {
		t.Fatalf("signed staging of a same-size payload returned %d", status)
	}
	h.must(http.StatusConflict, "POST", "/v1/workspace-seeds/starter/bad/complete", key, nil, nil)

	grant := begin("v1")
	u, err := url.Parse(grant.URL)
	if err != nil {
		t.Fatal("invalid signed storage URL")
	}
	changed := *u
	changed.Path += "-different"
	if status := transfer(http.MethodPut, changed.String(), seedContent, grant.Headers); status/100 == 2 {
		t.Fatal("signed grant could write a different object")
	}
	if status := transfer(http.MethodPut, grant.URL, seedContent, grant.Headers); status/100 != 2 {
		t.Fatalf("signed PUT returned %d", status)
	}
	if status := transfer(http.MethodGet, grant.URL, "", nil); status/100 == 2 {
		t.Fatal("PUT grant could read a staged object")
	}
	u.RawQuery = ""
	if status := transfer(http.MethodGet, u.String(), "", nil); status/100 == 2 {
		t.Fatal("anonymous read succeeded")
	}
	if status := transfer(http.MethodPut, grant.URL, "bad  content", grant.Headers); status/100 == 2 {
		t.Fatal("a repeated signed PUT could replace staged bytes")
	}
	h.must(200, "POST", "/v1/workspace-seeds/starter/v1/complete", key, nil, nil)
	var medium api.Workspace
	h.must(201, "POST", "/v1/workspaces", key, api.WorkspaceCreateRequest{
		Directory: "/app/data", Template: "managed-portable", Classification: "private-only",
		Seed: &api.WorkspaceSeedRef{Name: "starter", Version: "v1"},
	}, &medium)
	go h.api.RunWorkspaces(ctx)
	operate := func(kind, pool, idem string) api.WorkspaceOperation {
		t.Helper()
		var op api.WorkspaceOperation
		base := "/v1/workspaces/" + medium.ID
		err := cl.Do(ctx, http.MethodPost, base+"/"+kind, api.WorkspaceOperationRequest{
			Pool: pool, Quiesced: true,
		}, &op, http.Header{"Idempotency-Key": {idem}})
		if err != nil {
			t.Fatal(err)
		}
		for ctx.Err() == nil {
			h.tick()
			h.must(200, "GET", base+"/operations/"+op.ID, key, nil, &op)
			switch op.Status {
			case "succeeded":
				return op
			case "failed":
				t.Fatalf("%s failed: %s", kind, op.Error)
			}
			select {
			case <-ctx.Done():
			case <-time.After(150 * time.Millisecond):
			}
		}
		t.Fatalf("%s timed out at %s", kind, op.Status)
		return op
	}
	read := func(sandbox, location, want string) string {
		t.Helper()
		record, err := h.store.GetSandbox(ctx, sandbox)
		if err != nil || record.Pool != location {
			t.Fatalf("sandbox did not reach %s: %v", location, err)
		}
		p := pools[location].path(record.BackendRef, "/app/data/readme.txt")
		payload, err := os.ReadFile(p)
		if err != nil || string(payload) != want {
			t.Fatalf("restored bytes in %s differ from the checkpoint: %v", location, err)
		}
		return p
	}
	a := operate("attach", "azure-local", "attach")
	aPath := read(a.Destination, "azure-local", seedContent)
	if err := os.WriteFile(aPath, []byte("first edit"), 0600); err != nil {
		t.Fatal(err)
	}
	b := operate("move", "gcp-local", "there")
	bPath := read(b.Destination, "gcp-local", "first edit")
	if err := os.WriteFile(bPath, []byte("second edit"), 0600); err != nil {
		t.Fatal(err)
	}
	c := operate("move", "azure-local", "back")
	read(c.Destination, "azure-local", "second edit")
	var manifest api.WorkspaceManifest
	h.must(200, "GET", "/v1/workspaces/"+medium.ID+"/checkpoint", key, nil, &manifest)
	if len(manifest.Files) != 1 || manifest.Files[0].SHA256 != workspace.SHA([]byte("second edit")) {
		t.Fatal("committed checkpoint did not contain the final edit's SHA-256")
	}
}
