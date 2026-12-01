//go:build !js

package storage

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/api"
	"golang.org/x/oauth2"
	"google.golang.org/api/option"
)

type gcsCLIToken struct {
	ctx    context.Context
	signer string
}

func (s gcsCLIToken) Token() (*oauth2.Token, error) {
	ctx, cancel := context.WithTimeout(s.ctx, 25*time.Second)
	defer cancel()
	args := []string{"--quiet", "auth", "print-access-token"}
	if s.signer != "" {
		args = append(args, "--impersonate-service-account="+s.signer)
	}
	out, err := exec.CommandContext(ctx, "gcloud", args...).Output()
	if err != nil {
		return nil, fmt.Errorf("gcloud could not produce a short-lived acceptance token: %w", err)
	}
	token := strings.TrimSpace(string(out))
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return nil, fmt.Errorf("gcloud returned an invalid access token")
	}
	return &oauth2.Token{AccessToken: token, TokenType: "Bearer", Expiry: time.Now().Add(20 * time.Minute)}, nil
}

func TestStorageLiveGCS(t *testing.T) {
	bucket, signer := os.Getenv("DIFFERENTLY_TEST_ALLOCATIONS_GCS_BUCKET"), os.Getenv("DIFFERENTLY_TEST_ALLOCATIONS_GCS_SIGNER")
	if bucket == "" || signer == "" {
		t.Skip("set an approved GCS bucket and signer")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	prefix := fmt.Sprintf("allocation-acceptance-%d", time.Now().UnixNano())
	t.Log("test prefixes", prefix+"/home", prefix+"/nearby")
	var credentials []option.ClientOption
	operator := os.Getenv("DIFFERENTLY_TEST_ALLOCATIONS_GCS_CLI_USER") == "1"
	if operator {
		t.Log("using the operator identity for GCS object operations; deployed identity and signed transfers will be skipped")
		credentials = append(credentials, option.WithTokenSource(oauth2.ReuseTokenSource(nil, gcsCLIToken{ctx: ctx})))
	} else if os.Getenv("DIFFERENTLY_TEST_ALLOCATIONS_GCS_CLI_IMPERSONATE") == "1" {
		credentials = append(credentials, option.WithTokenSource(oauth2.ReuseTokenSource(nil, gcsCLIToken{ctx: ctx, signer: signer})))
	}
	home, err := workspace.NewGCS(ctx, bucket, prefix+"/home", signer, credentials...)
	if err != nil {
		t.Fatal(err)
	}
	near, err := workspace.NewGCS(ctx, bucket, prefix+"/nearby", signer, credentials...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		clean, close := context.WithTimeout(context.Background(), 30*time.Second)
		defer close()
		for _, p := range []*workspace.GCS{near, home} {
			if err := deletePrefix(clean, p, ""); err != nil {
				t.Error("acceptance prefix cleanup failed", err)
				continue
			}
			keys, err := p.List(clean, "")
			if err != nil || len(keys) != 0 {
				t.Errorf("acceptance prefix still has %d active objects (%v)", len(keys), err)
			}
		}
	})
	pools := []Pool{
		{StoragePool: api.StoragePool{Name: "a", Provider: "gcs", Region: "us-east1", Enabled: true}, Fingerprint: "home", Objects: home},
		{StoragePool: api.StoragePool{Name: "b", Provider: "gcs", Region: "us-east1", Enabled: true}, Fingerprint: "nearby", Objects: near},
	}
	svc := New(home, pools, 1024)
	data := "managed GCS data"
	if !operator {
		if err := svc.Verify(ctx, "a"); err != nil {
			t.Fatal(err)
		}
		meta := api.WorkspaceFile{Size: int64(len(data)), SHA256: workspace.SHA([]byte(data))}
		grant, err := home.Sign(ctx, http.MethodPut, "direct/stage", meta)
		if err != nil {
			t.Fatal(err)
		}
		httpClient := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		request := func(method, address, body string, headers map[string]string) (int, string) {
			t.Helper()
			req, err := http.NewRequestWithContext(ctx, method, address, strings.NewReader(body))
			if err != nil {
				t.Fatal("invalid signed request")
			}
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			reply, err := httpClient.Do(req)
			if err != nil {
				t.Fatal("signed transfer did not reach the endpoint")
			}
			defer reply.Body.Close()
			got, _ := io.ReadAll(io.LimitReader(reply.Body, 4096))
			return reply.StatusCode, string(got)
		}
		changed, err := url.Parse(grant.URL)
		if err != nil {
			t.Fatal("invalid signed PUT URL")
		}
		changed.Path += "-elsewhere"
		if status, _ := request(http.MethodPut, changed.String(), data, grant.Headers); status/100 == 2 {
			t.Fatal("signed URL could write another object")
		}
		if status, _ := request(http.MethodPut, grant.URL, data, grant.Headers); status/100 != 2 {
			t.Fatalf("signed PUT returned %d", status)
		}
		if status, _ := request(http.MethodPut, grant.URL, data, grant.Headers); status != http.StatusPreconditionFailed {
			t.Fatalf("replayed PUT returned %d", status)
		}
		get, err := home.Sign(ctx, http.MethodGet, "direct/stage", meta)
		if err != nil {
			t.Fatal(err)
		}
		if status, got := request(http.MethodGet, get.URL, "", get.Headers); status != 200 || got != data {
			t.Fatalf("signed GET returned %d or bad bytes", status)
		}
		if err := home.Delete(ctx, "direct/stage"); err != nil {
			t.Fatal(err)
		}

	}
	tenant := Tenant{Org: "acceptance", Project: "gcs", Limit: 1024}
	req := api.StorageCreateRequest{Retention: api.StoragePurge, MaxBytes: 1024}
	req.Pool = "a"
	plan := Place(svc.Pools(), req.StoragePlacement, nil, nil)
	record, _, err := svc.Create(ctx, tenant, req, plan, "new")
	if err != nil {
		t.Fatal(err)
	}
	v := writeVersion(t, svc, tenant, record.ID, "v1", "", "first.txt", data)
	copy, err := svc.StartCopy(ctx, tenant, record.ID, "replica", "b", "", false, "replica")
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		svc.Sweep(ctx, nil)
	}
	got, _, origin, err := svc.DownloadFrom(ctx, tenant, record.ID, v.ID, 0, copy.ID)
	if err != nil || string(got) != data || origin != "b" {
		t.Fatalf("verified replica read from %s: %v", origin, err)
	}
	move, err := svc.StartCopy(ctx, tenant, record.ID, "migrate", "b", api.StoragePurge, false, "move")
	if err != nil {
		t.Fatal(err)
	}
	for range 6 {
		svc.Sweep(ctx, nil)
	}
	op, err := svc.Operation(ctx, tenant, record.ID, move.ID)
	if err != nil || op.Status != "succeeded" {
		t.Fatalf("operation %+v: %v", op, err)
	}
	got, _, origin, err = svc.DownloadFrom(ctx, tenant, record.ID, "current", 0, "")
	if err != nil || string(got) != data || origin != "b" {
		t.Fatalf("authoritative read from %s: %v", origin, err)
	}
	if _, err = svc.Release(ctx, tenant, record.ID); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		svc.Sweep(ctx, nil)
	}
	record, err = svc.Get(ctx, tenant, record.ID)
	if err != nil || record.Status != "purged" || record.Usage.RetainedBytes != 0 || len(record.Copies) != 0 {
		t.Fatalf("release or copy cleanup did not finish: %+v %v", record, err)
	}
}
