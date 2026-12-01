//go:build !js

package workspace

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/sas"
	"github.com/different-ai/differently/pkg/api"
	iam "google.golang.org/api/iamcredentials/v1"
	"google.golang.org/api/option"
)

type testEntraToken struct{}

func (testEntraToken) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "test-identity", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func TestAzureWorkspaceSigningAndConditions(t *testing.T) {
	var keyRequests atomic.Int32
	keyBody := []byte("abcdefghijklmnopqrstuvwxyz012345")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-identity" {
			t.Error("Azure storage request lacks the Entra token")
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Query().Get("comp") == "userdelegationkey":
			keyRequests.Add(1)
			var info struct{ Start, Expiry string }
			if err := xml.NewDecoder(r.Body).Decode(&info); err != nil {
				t.Error(err)
			}
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprintf(w, "<UserDelegationKey><SignedOid>11111111-1111-1111-1111-111111111111</SignedOid><SignedTid>22222222-2222-2222-2222-222222222222</SignedTid><SignedStart>%s</SignedStart><SignedExpiry>%s</SignedExpiry><SignedService>b</SignedService><SignedVersion>2023-11-03</SignedVersion><Value>%s</Value></UserDelegationKey>",
				info.Start, info.Expiry, base64.StdEncoding.EncodeToString(keyBody))
		case r.Method == http.MethodGet && r.URL.Path == "/private/prefix/state/id":
			w.Header().Set("ETag", `"revision"`)
			io.WriteString(w, "metadata")
		case r.Method == http.MethodPut && r.URL.Path == "/private/prefix/state/id":
			switch {
			case r.Header.Get("If-Match") == `"revision"`:
				w.WriteHeader(http.StatusCreated)
			case r.Header.Get("If-None-Match") == "*":
				w.Header().Set("x-ms-error-code", "BlobAlreadyExists")
				w.WriteHeader(http.StatusConflict)
			default:
				t.Error("conditional Blob write did not send a precondition")
				w.WriteHeader(http.StatusBadRequest)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client, err := azblob.NewClient(srv.URL, testEntraToken{}, &azblob.ClientOptions{
		ClientOptions: azcore.ClientOptions{Transport: srv.Client()},
	})
	if err != nil {
		t.Fatal(err)
	}
	a := &Azure{client: client, container: "private", prefix: "prefix/"}
	now := time.Now()
	first, err := a.Sign(t.Context(), http.MethodPut, "staging/tenant/op/hash", api.WorkspaceFile{})
	if err != nil {
		t.Fatal(err)
	}
	if first.Headers["x-ms-blob-type"] != "BlockBlob" || first.Headers["If-None-Match"] != "*" {
		t.Fatalf("incomplete Azure upload headers: %v", first.Headers)
	}
	verify := func(grant api.WorkspaceBlobURL, wantPath, wantPermission string) string {
		t.Helper()
		objectURL, err := url.Parse(grant.URL)
		if err != nil {
			t.Fatal("invalid SAS URL")
		}
		q := objectURL.Query()
		exp, err := time.Parse(sas.TimeFormat, q.Get("se"))
		if err != nil || exp.Before(now.Add(transferLifetime-time.Second)) || exp.After(time.Now().Add(transferLifetime)) {
			t.Fatal("unexpected SAS expiration")
		}
		if objectURL.Path != wantPath || q.Get("sp") != wantPermission || q.Get("sr") != "b" ||
			q.Get("spr") != "https" || q.Get("skoid") == "" || q.Get("sig") == "" {
			t.Fatal("SAS is missing its delegated identity, object, protocol or permission scope")
		}
		return q.Get("sig")
	}
	putSignature := verify(first, "/private/prefix/staging/tenant/op/hash", "c")
	second, err := a.Sign(t.Context(), http.MethodPut, "staging/tenant/other/hash", api.WorkspaceFile{})
	if err != nil {
		t.Fatal(err)
	}
	if verify(second, "/private/prefix/staging/tenant/other/hash", "c") == putSignature {
		t.Fatal("Azure SAS was not bound to an individual blob path")
	}
	get, err := a.Sign(t.Context(), http.MethodGet, "blobs/tenant/hash", api.WorkspaceFile{})
	if err != nil {
		t.Fatal(err)
	}
	verify(get, "/private/prefix/blobs/tenant/hash", "r")
	if keyRequests.Load() != 1 {
		t.Fatalf("expected one delegation key request, got %d", keyRequests.Load())
	}
	if _, err := a.Sign(t.Context(), http.MethodDelete, "state/id", api.WorkspaceFile{}); err != errStorage {
		t.Fatal("unsupported transfer method was signed")
	}
	data, revision, err := a.Get(t.Context(), "state/id", 8)
	if err != nil || string(data) != "metadata" || revision != `"revision"` {
		t.Fatalf("unexpected Azure bounded read: %q, %q, %v", data, revision, err)
	}
	if _, _, err := a.Get(t.Context(), "state/id", 7); err != errStorage {
		t.Fatal("oversized Azure object was accepted")
	}
	if err := a.Put(t.Context(), "state/id", []byte("new"), ""); err != ErrChanged {
		t.Fatalf("Azure create-only conflict returned %v", err)
	}
	if err := a.Put(t.Context(), "state/id", []byte("new"), revision); err != nil {
		t.Fatal(err)
	}
}

func TestGCSWorkspaceSignedURLScope(t *testing.T) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const signer = "workspace@project-test.iam.gserviceaccount.com"
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/-/serviceAccounts/"+signer+":signBlob" {
			t.Error("signBlob was not called on the configured signing identity")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if calls.Load() == 4 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var request iam.SignBlobRequest
		if json.NewDecoder(r.Body).Decode(&request) != nil {
			t.Error("invalid IAM request")
		}
		data, err := base64.StdEncoding.DecodeString(request.Payload)
		if err != nil {
			t.Error(err)
		}
		digest := sha256.Sum256(data)
		sig, err := rsa.SignPKCS1v15(rand.Reader, privateKey, crypto.SHA256, digest[:])
		if err != nil {
			t.Error(err)
		}
		_ = json.NewEncoder(w).Encode(iam.SignBlobResponse{SignedBlob: base64.StdEncoding.EncodeToString(sig)})
	}))
	defer server.Close()
	identity, err := iam.NewService(t.Context(), option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	gcs := &GCS{name: "private-bucket", prefix: "prefix/", signer: signer, iam: identity}
	for _, tt := range []struct {
		method, key, signedHeaders, headers string
	}{
		{http.MethodPut, "staging/op/hash", "content-length;host;x-goog-if-generation-match", "content-length:12\nhost:storage.googleapis.com\nx-goog-if-generation-match:0\n"},
		{http.MethodPut, "staging/other/hash", "content-length;host;x-goog-if-generation-match", "content-length:12\nhost:storage.googleapis.com\nx-goog-if-generation-match:0\n"},
		{http.MethodGet, "blobs/hash", "host", "host:storage.googleapis.com\n"},
	} {
		grant, err := gcs.Sign(t.Context(), tt.method, tt.key, api.WorkspaceFile{Size: 12})
		if err != nil {
			t.Fatal(err)
		}
		objectURL, err := url.Parse(grant.URL)
		if err != nil {
			t.Fatal("invalid signed GCS URL")
		}
		q := objectURL.Query()
		exp, err := strconv.Atoi(q.Get("X-Goog-Expires"))
		if err != nil || exp < 295 || exp > 300 || objectURL.Scheme != "https" ||
			objectURL.Host != "storage.googleapis.com" || objectURL.Path != "/private-bucket/prefix/"+tt.key ||
			q.Get("X-Goog-SignedHeaders") != tt.signedHeaders || !strings.HasPrefix(q.Get("X-Goog-Credential"), signer+"/") {
			t.Fatal("GCS URL did not enforce the expected object, identity, headers and expiration")
		}
		if tt.method == http.MethodPut && (grant.Headers["x-goog-if-generation-match"] != "0" || grant.Headers["Content-Length"] != "12") {
			t.Fatal("GCS PUT is missing the signed create-only or size header")
		}
		signature, err := hex.DecodeString(q.Get("X-Goog-Signature"))
		if err != nil {
			t.Fatal("invalid GCS signature")
		}
		q.Del("X-Goog-Signature")
		canonical := strings.Join([]string{tt.method, objectURL.Path, strings.ReplaceAll(q.Encode(), "+", "%20"),
			tt.headers, tt.signedHeaders, "UNSIGNED-PAYLOAD"}, "\n")
		_, scope, _ := strings.Cut(q.Get("X-Goog-Credential"), "/")
		digest := sha256.Sum256([]byte(fmt.Sprintf("GOOG4-RSA-SHA256\n%s\n%s\n%x", q.Get("X-Goog-Date"), scope, sha256.Sum256([]byte(canonical)))))
		if err := rsa.VerifyPKCS1v15(&privateKey.PublicKey, crypto.SHA256, digest[:], signature); err != nil {
			t.Fatal("GCS signing did not bind the specified method, object and headers")
		}
	}
	if grant, err := gcs.Sign(t.Context(), http.MethodGet, "blobs/hash", api.WorkspaceFile{}); err != errStorage || grant.URL != "" {
		t.Fatal("GCS IAM failure did not fail closed")
	}
	if _, err := gcs.Sign(t.Context(), http.MethodDelete, "state/id", api.WorkspaceFile{}); err != errStorage || calls.Load() != 4 {
		t.Fatal("unsupported GCS transfer method reached IAM")
	}
}

func TestGCSWorkspaceConditionalWrites(t *testing.T) {
	var replacements atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost || !strings.Contains(r.URL.Path, "/private-bucket/o") {
			t.Errorf("unexpected GCS API request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Query().Get("ifGenerationMatch") {
		case "0":
			w.WriteHeader(http.StatusPreconditionFailed)
		case "99":
			if replacements.Add(1) == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				io.WriteString(w, `{"error":{"code":429,"message":"try again"}}`)
				return
			}
			var checksum [4]byte
			binary.BigEndian.PutUint32(checksum[:], crc32.Checksum([]byte("new"), crc32.MakeTable(crc32.Castagnoli)))
			fmt.Fprintf(w, `{"name":"prefix/state/id","generation":"100","crc32c":"%s"}`, base64.StdEncoding.EncodeToString(checksum[:]))
		default:
			t.Error("conditional GCS write did not send a generation")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	client, err := storage.NewClient(t.Context(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	gcs := &GCS{bucket: client.Bucket("private-bucket"), prefix: "prefix/"}
	if err := gcs.Put(t.Context(), "state/id", []byte("new"), ""); err != ErrChanged {
		t.Fatalf("GCS create-only conflict returned %v", err)
	}
	if err := gcs.Put(t.Context(), "state/id", []byte("new"), "99"); err != nil {
		t.Fatal(err)
	}
	if replacements.Load() != 2 {
		t.Fatal("expected one retry with the same generation")
	}
	if err := gcs.Put(t.Context(), "state/id", []byte("new"), "invalid"); err != errStorage {
		t.Fatal("invalid generation was accepted")
	}
}
