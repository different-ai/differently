package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/different-ai/differently/internal/adapters/fake"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

type diskWorkspacePool struct {
	*fake.Adapter
	root         string
	broken       bool
	blockStorage bool
	unknown      atomic.Bool
	startTimeout atomic.Bool
}

func (d *diskWorkspacePool) Get(ctx context.Context, ref string) (adapter.Instance, error) {
	if d.unknown.Load() {
		return adapter.Instance{}, api.Errorf(api.CodeProviderUnavailable, "simulated ambiguous provider timeout")
	}
	return d.Adapter.Get(ctx, ref)
}

func (d *diskWorkspacePool) Start(ctx context.Context, ref string) error {
	if err := d.Adapter.Start(ctx, ref); err != nil {
		return err
	}
	if d.startTimeout.Swap(false) {
		return api.Errorf(api.CodeProviderUnavailable, "simulated lost response after starting")
	}
	return nil
}

func (d *diskWorkspacePool) path(ref, path string) string {
	return filepath.Join(d.root, ref, strings.TrimPrefix(path, "/"))
}

func (d *diskWorkspacePool) Exec(ctx context.Context, ref string, req api.ExecRequest) (api.ExecResult, error) {
	if len(req.Args) == 0 {
		return d.Adapter.Exec(ctx, ref, req)
	}
	if _, err := d.Get(ctx, ref); err != nil {
		return api.ExecResult{}, err
	}
	args := append([]string(nil), req.Args...)
	if d.broken && args[0] == "python3" && args[len(args)-1] == "restore" {
		return api.ExecResult{ExitCode: 1}, nil
	}
	if d.blockStorage && args[0] == "python3" && (args[len(args)-1] == "upload" || args[len(args)-1] == "download") {
		return api.ExecResult{ExitCode: 1}, nil
	}
	for i, arg := range args[1:] {
		if strings.HasPrefix(arg, "/tmp/dly-workspace-") {
			args[i+1] = d.path(ref, arg)
			if err := os.MkdirAll(filepath.Dir(args[i+1]), 0700); err != nil {
				return api.ExecResult{}, err
			}
		}
	}
	var stdout bytes.Buffer
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return api.ExecResult{ExitCode: 1}, nil
	}
	return api.ExecResult{Stdout: stdout.String()}, nil
}

func (d *diskWorkspacePool) WriteFile(_ context.Context, ref, p string, data []byte) error {
	if strings.HasSuffix(p, "/plan-capture") || strings.HasSuffix(p, "/plan-restore") {
		var plan map[string]any
		if err := json.Unmarshal(data, &plan); err != nil {
			return err
		}
		plan["directory"] = d.path(ref, plan["directory"].(string))
		data, _ = json.Marshal(plan)
	}
	return os.WriteFile(d.path(ref, p), data, 0600)
}

func (d *diskWorkspacePool) ReadFile(_ context.Context, ref, p string) ([]byte, error) {
	return os.ReadFile(d.path(ref, p))
}

// The storage API is exercised against real S3-compatible storage. The pools
// here run the exact Linux transfer helper against separately rooted files.
func TestWorkspaceWithS3(t *testing.T) {
	endpoint := os.Getenv("DIFFERENTLY_TEST_WORKSPACE_S3")
	if endpoint == "" {
		t.Skip("set DIFFERENTLY_TEST_WORKSPACE_S3 for the real S3 workspace test")
	}
	var keys struct{ AccessKey, SecretKey string }
	if raw, err := os.ReadFile(os.Getenv("DIFFERENTLY_TEST_WORKSPACE_CREDENTIAL_FILE")); err != nil || json.Unmarshal(raw, &keys) != nil {
		t.Fatal("set the workspace test credential file")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 130*time.Second)
	defer cancel()
	bucket := fmt.Sprintf("workspace-test-%d", time.Now().UnixNano())
	s3client := s3.New(s3.Options{BaseEndpoint: aws.String(endpoint), Region: "us-east-1", UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(keys.AccessKey, keys.SecretKey, "")})
	if _, err := s3client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &bucket}); err != nil {
		t.Fatal("create workspace integration bucket:", err)
	}
	objectStore := workspace.NewS3(endpoint, "us-east-1", bucket, "acceptance", keys.AccessKey, keys.SecretKey)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		keys, err := objectStore.List(cleanup, "")
		if err == nil {
			for _, key := range keys {
				_ = objectStore.Delete(cleanup, key)
			}
		}
		if _, err := s3client.DeleteBucket(cleanup, &s3.DeleteBucketInput{Bucket: &bucket}); err != nil {
			t.Error("workspace integration bucket cleanup failed")
		}
	})
	h := newHarness(t, api.PlacementPolicy{External: api.ExternalNever})
	h.api.Workspaces = &workspace.Repository{Objects: objectStore}
	h.api.Config.Workspaces = &config.WorkspaceConfig{RelayPools: []string{"azure", "broken", "external"}}
	h.sched.Config.Workspaces = h.api.Config.Workspaces
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pools := map[string]*diskWorkspacePool{}
	for _, name := range []string{"azure", "gcp", "broken", "external"} {
		trust := api.TrustPrivate
		if name == "external" {
			trust = api.TrustExternal
		}
		pool := api.Pool{Name: name, Adapter: "opensandbox", Trust: trust, Enabled: true, Config: map[string]string{"runtime": "kubernetes", "egress": "allowlist", "egressAllow": "localhost"}}
		if err := h.store.UpsertPool(ctx, pool); err != nil {
			t.Fatal(err)
		}
		p := &diskWorkspacePool{Adapter: fake.New(fake.Options{Trust: trust, Features: []string{adapter.FeatureExec, adapter.FeatureFiles, adapter.FeatureStopStart, adapter.FeaturePauseResume}}), root: filepath.Join(root, name), broken: name == "broken", blockStorage: name != "gcp"}
		h.pools.Set(pool, p)
		pools[name] = p
	}
	h.pools.Refresh(ctx)
	orgID, projectID, key := h.tenant("workspaces", api.Quota{})
	_, _, foreign := h.tenant("other", api.Quota{})
	h.must(201, "PUT", "/v1/admin/templates/portable", operatorToken, api.PutTemplateRequest{Images: map[string]string{
		"azure": "fake-azure", "gcp": "fake-gcp", "broken": "fake-broken", "external": "fake-external",
	}}, nil)
	cl := client.New(h.srv.URL, key)
	upload := func(version string, files map[string]string) {
		t.Helper()
		m := api.WorkspaceManifest{Version: 1}
		contents := map[string]string{}
		for path, data := range files {
			hash := workspace.SHA([]byte(data))
			m.Files = append(m.Files, api.WorkspaceFile{Path: path, Mode: 0644, Size: int64(len(data)), SHA256: hash})
			contents[hash] = data
		}
		var begin api.WorkspaceSeedUpload
		h.must(200, "POST", "/v1/workspace-seeds", key, api.WorkspaceSeedRequest{
			WorkspaceSeedRef: api.WorkspaceSeedRef{Name: "starter", Version: version}, Manifest: m,
		}, &begin)
		for hash, grant := range begin.Uploads {
			req, err := http.NewRequestWithContext(ctx, "PUT", grant.URL, strings.NewReader(contents[hash]))
			if err != nil {
				t.Fatal("bad signed grant")
			}
			for k, v := range grant.Headers {
				req.Header.Set(k, v)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal("signed PUT transport error")
			}
			res.Body.Close()
			if res.StatusCode != 200 {
				t.Fatalf("signed PUT returned %d", res.StatusCode)
			}
		}
		h.must(200, "POST", "/v1/workspace-seeds/starter/"+version+"/complete", key, nil, nil)
	}
	upload("v1", map[string]string{"README.md": "start", "delete.txt": "remove", "same.txt": "keep"})
	upload("v2", map[string]string{"README.md": "next", "version.txt": "2"})
	h.must(404, "GET", "/v1/workspace-seeds/starter/v1", foreign, nil, nil)
	meta := api.Metadata{"app": json.RawMessage(`{"request":"nested","items":[1,true,null]}`), "projectId": json.RawMessage(`"not-my-owner"`)}
	create := func(version string) api.Workspace {
		t.Helper()
		var ws api.Workspace
		var contextData api.Metadata
		if version == "v1" {
			contextData = meta
		}
		h.must(201, "POST", "/v1/workspaces", key, api.WorkspaceCreateRequest{
			Directory: "/app/data", Template: "portable", Classification: "private-only", Seed: &api.WorkspaceSeedRef{Name: "starter", Version: version},
			Metadata: contextData,
		}, &ws)
		return ws
	}
	w := create("v1")
	if two := create("v2"); two.Seed.Version != "v2" || two.ID == w.ID || len(two.Metadata) != 0 {
		t.Fatal("new workspace did not pin v2")
	}
	base := "/v1/workspaces/" + w.ID
	h.must(404, "GET", base, foreign, nil, nil)
	go h.api.RunWorkspaces(ctx)

	start := func(path, pool, requestKey string) (api.WorkspaceOperation, error) {
		var op api.WorkspaceOperation
		req := api.WorkspaceOperationRequest{Pool: pool, Quiesced: path == "move"}
		if path != "checkpoint" {
			name, _ := json.Marshal(requestKey)
			req.SandboxMetadata = api.Metadata{"launch": name}
		}
		err := cl.Do(ctx, "POST", base+"/"+path, req, &op, http.Header{"Idempotency-Key": {requestKey}})
		return op, err
	}
	wait := func(op api.WorkspaceOperation, want string) api.WorkspaceOperation {
		t.Helper()
		for ctx.Err() == nil {
			h.tick()
			h.must(200, "GET", base+"/operations/"+op.ID, key, nil, &op)
			if op.Status == "succeeded" || op.Status == "failed" {
				if op.Status != want {
					t.Fatalf("operation %s was %s, want %s: %s", op.Kind, op.Status, want, op.Error)
				}
				return op
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("operation %s timed out at %s", op.Kind, op.Status)
		return op
	}
	run := func(path, pool, key, want string) api.WorkspaceOperation {
		t.Helper()
		op, err := start(path, pool, key)
		if err != nil {
			t.Fatal(err)
		}
		return wait(op, want)
	}
	pathAt := func(id, name string) string {
		t.Helper()
		rec, err := h.store.GetSandbox(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return pools[rec.Pool].path(rec.BackendRef, "/app/data/"+name)
	}
	content := func(id, name, value string) {
		t.Helper()
		got, err := os.ReadFile(pathAt(id, name))
		if err != nil || string(got) != value {
			t.Fatalf("read %s: %q %v", name, got, err)
		}
	}
	put := func(id, name, value string, mode os.FileMode) {
		t.Helper()
		p := pathAt(id, name)
		if err := os.WriteFile(p, []byte(value), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}

	a := run("open", "", "first", "succeeded")
	if a.Result == nil || a.Result.Action != "initialized" || a.Result.StatePreserved != "files" || a.Result.Pool != "azure" {
		t.Fatalf("unexpected default seeded open: %+v", a.Result)
	}
	content(a.Destination, "README.md", "start")
	assertOriginal := func(op api.WorkspaceOperation, action, state string, processes bool) {
		t.Helper()
		if r := op.Result; r == nil || r.SandboxID != a.Destination || r.Pool != "azure" ||
			r.Action != action || r.StatePreserved != state || r.ProcessesPreserved != processes || r.Selection == nil {
			t.Fatalf("unexpected original open result: %+v", r)
		}
	}
	assertOriginal(run("open", "", "reuse", "succeeded"), "reused", "live", true)
	h.must(200, "POST", "/v1/sandboxes/"+a.Destination+"/pause", key, nil, nil)
	assertOriginal(run("open", "", "resume", "succeeded"), "resumed", "memory", true)
	h.must(200, "POST", "/v1/sandboxes/"+a.Destination+"/stop", key, nil, nil)
	pools["azure"].startTimeout.Store(true)
	waking, err := start("open", "", "wake")
	if err != nil {
		t.Fatal(err)
	}
	duplicateWake, err := start("open", "", "wake")
	if err != nil || duplicateWake.ID != waking.ID {
		t.Fatal("wake retry changed operation identity", err)
	}
	assertOriginal(wait(waking, "succeeded"), "restarted", "disk", false)
	if pools["azure"].startTimeout.Load() {
		t.Fatal("ambiguous wake response was not exercised")
	}
	h.must(200, "GET", base, key, nil, &w)
	if w.Generation != 1 || w.SandboxID != a.Destination {
		t.Fatalf("wake changed writer identity: %+v", w)
	}
	if _, err := start("move", "external", "deny"); !api.IsCode(err, api.CodeNoEligiblePool) {
		t.Fatalf("expected policy refusal, got %v", err)
	}
	put(a.Destination, "README.md", "edited", 0644)
	if err := os.Remove(pathAt(a.Destination, "delete.txt")); err != nil {
		t.Fatal(err)
	}
	put(a.Destination, "script", "new", 0755)
	first := run("move", "gcp", "there", "succeeded")
	dup, err := start("move", "gcp", "there")
	if err != nil || dup.ID != first.ID || dup.Destination != first.Destination {
		t.Fatal("move retry allocated another sandbox")
	}
	content(first.Destination, "README.md", "edited")
	content(first.Destination, "same.txt", "keep")
	content(first.Destination, "script", "new")
	if _, err := os.Stat(pathAt(first.Destination, "delete.txt")); !os.IsNotExist(err) {
		t.Fatal("deleted seed file reappeared")
	}
	if info, err := os.Stat(pathAt(first.Destination, "script")); err != nil || info.Mode().Perm() != 0755 {
		t.Fatal("executable bit lost")
	}
	h.must(200, "GET", base, key, nil, &w)
	if w.Checkpoint.Reused != 1 || w.Checkpoint.Uploaded != 2 || w.Seed.Version != "v1" {
		t.Fatalf("unexpected first checkpoint: %+v", w)
	}
	if string(w.Metadata["app"]) != string(meta["app"]) || w.ProjectID != projectID ||
		string(h.get(key, a.Destination).Metadata["launch"]) != `"first"` ||
		string(h.get(key, first.Destination).Metadata["launch"]) != `"there"` ||
		h.get(key, first.Destination).WorkspaceID != w.ID {
		t.Fatal("workspace metadata, project ownership or old launch context changed during the move")
	}
	var usage api.WorkspaceUsage
	h.must(200, "GET", base+"/usage", key, nil, &usage)
	if usage.ProjectID != projectID || usage.SandboxID != first.Destination || usage.WorkspaceID != w.ID ||
		usage.Files != 3 || usage.LogicalBytes != 13 || usage.RetainedBytes != 24 || usage.UploadedBytes != 9 ||
		usage.ReusedBytes != 4 || usage.RestoredBytes != 28 || usage.LastCheckpointAt == nil ||
		string(usage.Metadata["app"]) != string(meta["app"]) {
		t.Fatalf("unexpected retained-bytes or usage context: %+v", usage)
	}
	h.must(404, "GET", base+"/usage", foreign, nil, nil)
	h.must(403, "POST", "/v1/workspaces", key, api.WorkspaceCreateRequest{ProjectID: "other-project", Template: "portable", Directory: "/app/data", Metadata: meta}, nil)
	put(first.Destination, "README.md", "return", 0644)
	broken := run("move", "broken", "broken", "failed")
	if broken.Error == "" {
		t.Fatal("restore failure lacked status")
	}
	content(first.Destination, "README.md", "return")
	back := run("move", "azure", "back", "succeeded")
	content(back.Destination, "README.md", "return")
	if back.Destination == a.Destination || back.Destination == first.Destination || back.WorkspaceID != w.ID {
		t.Fatal("workspace or sandbox identity did not transition as expected")
	}

	if err := os.Symlink("/etc/hosts", pathAt(back.Destination, "link")); err != nil {
		t.Fatal(err)
	}
	run("checkpoint", "", "reject-link", "failed")
	h.must(200, "GET", base, key, nil, &w)
	if w.Checkpoint.ID != back.Checkpoint {
		t.Fatal("failed capture replaced a committed checkpoint")
	}
	// Freeze a transfer lease so the actual callback route can be exercised
	// before the helper starts, with a deterministic incomplete payload.
	opID := "wop_callback"
	token := strings.Repeat("a", 48)
	tenant := workspace.Tenant{Org: orgID, Project: projectID}
	_, err = h.api.Workspaces.Update(ctx, tenant, w.ID, func(ws *workspace.Record) error {
		ws.OperationID = opID
		ws.Operations[opID] = workspace.Operation{WorkspaceOperation: api.WorkspaceOperation{
			ID: opID, Kind: "checkpoint", Status: "capturing", WorkspaceID: w.ID,
			Generation: w.Generation, Source: back.Destination, CreatedAt: time.Now(),
		}, TokenHash: workspace.SHA([]byte(token)), LeaseUntil: time.Now().Add(time.Minute)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	callback := "/v1/workspace-transfers/" + projectID + "/" + w.ID + "/" + opID + "/complete"
	payload := []byte("committed by callback")
	sum := workspace.SHA(payload)
	body := map[string]any{"generation": w.Generation, "manifest": api.WorkspaceManifest{Version: 1, Files: []api.WorkspaceFile{
		{Path: "callback.txt", Mode: 0644, SHA256: sum, Size: int64(len(payload))},
	}}}
	h.must(401, "POST", callback, key, body, nil)
	h.must(409, "POST", callback, token, body, nil)
	h.must(200, "GET", base, key, nil, &w)
	if w.Checkpoint.ID != back.Checkpoint {
		t.Fatal("interrupted upload replaced the previous checkpoint")
	}
	object := "staging/" + workspace.SHA([]byte(orgID+"/"+projectID)) + "/" + opID + "/" + sum
	if err := objectStore.Put(ctx, object, payload, ""); err != nil {
		t.Fatal(err)
	}
	h.must(200, "POST", callback, token, body, nil)
	h.must(200, "POST", callback, token, body, nil)
	current, err := h.store.GetSandbox(ctx, back.Destination)
	if err != nil {
		t.Fatal(err)
	}
	put(back.Destination, "unsaved.txt", "live-only", 0644)
	if err := pools["azure"].Delete(ctx, current.BackendRef); err != nil {
		t.Fatal(err)
	}
	pools["azure"].unknown.Store(true)
	uncertain, err := start("open", "gcp", "uncertain")
	if err != nil {
		t.Fatal(err)
	}
	uncertainDeadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(uncertainDeadline) {
		h.must(200, "GET", base+"/operations/"+uncertain.ID, key, nil, &uncertain)
		if strings.Contains(uncertain.Progress, "uncertain") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	h.must(200, "GET", base, key, nil, &w)
	if uncertain.Status != "opening" || uncertain.Destination != "" || !strings.Contains(uncertain.Progress, "uncertain") || w.SandboxID != back.Destination {
		t.Fatalf("ambiguous backend lookup changed the writer: %+v workspace=%+v", uncertain, w)
	}
	gcpConfig, err := h.store.GetPool(ctx, "gcp")
	if err != nil {
		t.Fatal(err)
	}
	gcpConfig.Config["egress"] = "public"
	if err := h.store.UpsertPool(ctx, gcpConfig); err != nil {
		t.Fatal(err)
	}
	h.pools.Set(gcpConfig, pools["gcp"])
	h.pools.Refresh(ctx)
	pools["azure"].unknown.Store(false)
	blocked := wait(uncertain, "failed")
	if blocked.Destination != "" || !strings.Contains(blocked.Error, api.CodeNoEligiblePool) {
		t.Fatalf("egress-widening recovery was not refused: %+v", blocked)
	}
	gcpConfig.Config = maps.Clone(gcpConfig.Config)
	gcpConfig.Config["egress"] = "allowlist"
	if err := h.store.UpsertPool(ctx, gcpConfig); err != nil {
		t.Fatal(err)
	}
	h.pools.Set(gcpConfig, pools["gcp"])
	h.pools.Refresh(ctx)
	recovered := run("open", "gcp", "recover", "succeeded")
	if r := recovered.Result; r == nil || r.Action != "restored" || r.StatePreserved != "files" ||
		r.ProcessesPreserved || r.CheckpointAt == nil || r.Pool != "gcp" || r.SandboxID == back.Destination {
		t.Fatalf("unexpected recovery result: %+v", r)
	}
	h.must(200, "GET", base, key, nil, &w)
	if w.ID != recovered.WorkspaceID || w.SandboxID != recovered.Destination || w.Generation != recovered.Generation+1 {
		t.Fatalf("confirmed loss did not yield exactly one new writer: %+v", w)
	}
	var unexpected api.WorkspaceOperation
	err = cl.Do(ctx, "POST", base+"/open", api.WorkspaceOperationRequest{InitializeEmpty: true}, &unexpected, http.Header{"Idempotency-Key": {"reset-without-new-workspace"}})
	if !api.IsCode(err, api.CodeInvalidState) {
		t.Fatalf("expected explicit rejection of an empty reset, got %v", err)
	}
	content(recovered.Destination, "callback.txt", string(payload))
	if _, err := os.Stat(pathAt(recovered.Destination, "unsaved.txt")); !os.IsNotExist(err) {
		t.Fatal("unsaved file survived loss of the old runtime")
	}
	h.must(409, "POST", callback, token, body, nil)
	staging, err := objectStore.List(ctx, "staging/")
	if err != nil || len(staging) != 0 {
		t.Fatalf("staging cleanup: %v %v", staging, err)
	}
}
