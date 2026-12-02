//go:build !js

package workspace

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/different-ai/differently/pkg/api"
)

func TestAmazonS3UsesTheCredentialChainAndVirtualHosts(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDCHAIN")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture-secret")
	t.Setenv("AWS_SESSION_TOKEN", "fixture-session")
	t.Setenv("AWS_CONFIG_FILE", t.TempDir()+"/none")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", t.TempDir()+"/none")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	s, err := NewAWSS3(t.Context(), "", "eu-west-1", "team-workspaces", "portable/inst")
	if err != nil {
		t.Fatal(err)
	}
	sum := strings.Repeat("ab", 32)
	signed, err := s.Sign(t.Context(), http.MethodPut, "blobs/x", api.WorkspaceFile{Size: 3, SHA256: sum})
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(signed.URL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Host != "team-workspaces.s3.eu-west-1.amazonaws.com" || u.Path != "/portable/inst/blobs/x" {
		t.Fatalf("URL %s", u)
	}
	if !strings.HasPrefix(q.Get("X-Amz-Credential"), "AKIDCHAIN/") || q.Get("X-Amz-Security-Token") != "fixture-session" || q.Get("X-Amz-Expires") != "300" {
		t.Fatalf("query %v", q)
	}
	if signed.Headers["If-None-Match"] != "*" {
		t.Fatalf("headers %v", signed.Headers)
	}

	compatible := NewS3("https://minio.internal:9000", "us-east-1", "ws", "p", "key", "secret")
	signed, err = compatible.Sign(t.Context(), http.MethodGet, "state/x", api.WorkspaceFile{})
	if err != nil || !strings.HasPrefix(signed.URL, "https://minio.internal:9000/ws/p/state/x?") {
		t.Fatal(signed.URL, err)
	}
}
