// Package registrytest is a container registry in memory, served over
// HTTP on this machine, for tests: images and indexes by tag and digest,
// a token service that can ask for a sign-in, and a record of what was
// asked of it. It talks the part of the distribution API that
// internal/registry reads.
package registrytest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/different-ai/differently/internal/registry"
)

// Registry is one registry.
type Registry struct {
	srv *httptest.Server
	// User and Password, when set, are what the token service asks for;
	// without them it hands out anonymous tokens.
	User, Password string

	mu        sync.Mutex
	manifests map[string]stored // repository@digest
	tags      map[string]string // repository:tag → digest
	blobs     map[string][]byte // digest
	requests  []string
	n         int
}

type stored struct {
	body      []byte
	mediaType string
}

// New starts a registry for the test.
func New(t testing.TB) *Registry {
	t.Helper()
	r := &Registry{manifests: map[string]stored{}, tags: map[string]string{}, blobs: map[string][]byte{}}
	r.srv = httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(r.srv.Close)
	return r
}

// Host is the registry's host and port, as an image reference names it.
func (r *Registry) Host() string { return strings.TrimPrefix(r.srv.URL, "http://") }

// Client is the client to reach it with.
func (r *Registry) Client() *http.Client { return r.srv.Client() }

// Requests are the requests made, in order: "GET /v2/acme/web/manifests/1.0".
func (r *Registry) Requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.requests...)
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// manifest stores an image built for platform ("linux/amd64") and returns
// its digest. Each call makes different content.
func (r *Registry) manifest(repo, platform string) string {
	os, arch, _ := strings.Cut(platform, "/")
	arch, variant, _ := strings.Cut(arch, "/")
	r.n++
	config, _ := json.Marshal(map[string]any{"os": os, "architecture": arch, "variant": variant, "created": fmt.Sprint(r.n)})
	r.blobs[digestOf(config)] = config
	body, _ := json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": registry.OCIManifest,
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": digestOf(config), "size": len(config)},
		"layers": []any{},
	})
	d := digestOf(body)
	r.manifests[repo+"@"+d] = stored{body, registry.OCIManifest}
	return d
}

// Image stores a single-platform image under repo:tag, replacing what the
// tag pointed at, and returns its digest.
func (r *Registry) Image(repo, tag, platform string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	d := r.manifest(repo, platform)
	r.tags[repo+":"+tag] = d
	return d
}

// Index stores a multi-platform image under repo:tag, replacing what the
// tag pointed at. It returns the index's digest and each platform's.
func (r *Registry) Index(repo, tag string, platforms ...string) (string, map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	per := map[string]string{}
	var list []any
	for _, p := range platforms {
		d := r.manifest(repo, p)
		per[p] = d
		os, arch, _ := strings.Cut(p, "/")
		arch, variant, _ := strings.Cut(arch, "/")
		plat := map[string]any{"os": os, "architecture": arch}
		if variant != "" {
			plat["variant"] = variant
		}
		list = append(list, map[string]any{"mediaType": registry.OCIManifest, "digest": d, "size": 1, "platform": plat})
	}
	// An attestation, as buildx adds one: not an image.
	list = append(list, map[string]any{"mediaType": registry.OCIManifest, "digest": digestOf([]byte("attestation")), "size": 1,
		"platform": map[string]any{"os": "unknown", "architecture": "unknown"}})
	body, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": registry.OCIIndex, "manifests": list})
	d := digestOf(body)
	r.manifests[repo+"@"+d] = stored{body, registry.OCIIndex}
	r.tags[repo+":"+tag] = d
	return d, per
}

// Untag removes a tag; the manifests stay, by digest.
func (r *Registry) Untag(repo, tag string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.tags, repo+":"+tag)
}

// Corrupt makes the registry send content for repo:tag that does not hash
// to the digest it gives.
func (r *Registry) Corrupt(repo, tag string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d := r.tags[repo+":"+tag]
	s := r.manifests[repo+"@"+d]
	s.body = append(append([]byte(nil), s.body...), ' ')
	r.manifests[repo+"@"+d] = s
}

const goodToken, anonToken = "good-token", "anonymous-token"

func (r *Registry) serve(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.requests = append(r.requests, req.Method+" "+req.URL.Path)
	r.mu.Unlock()
	if req.URL.Path == "/token" {
		user, password, ok := req.BasicAuth()
		switch {
		case ok && r.User != "" && user == r.User && password == r.Password:
			json.NewEncoder(w).Encode(map[string]string{"token": goodToken})
		case ok:
			http.Error(w, "bad credentials", http.StatusUnauthorized)
		default:
			json.NewEncoder(w).Encode(map[string]string{"token": anonToken})
		}
		return
	}
	rest, ok := strings.CutPrefix(req.URL.Path, "/v2/")
	if !ok {
		http.NotFound(w, req)
		return
	}
	auth := req.Header.Get("Authorization")
	allowed := auth == "Bearer "+goodToken || (r.User == "" && auth == "Bearer "+anonToken)
	if !allowed {
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="registrytest"`, r.srv.URL))
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if i := strings.LastIndex(rest, "/manifests/"); i > 0 {
		repo, ref := rest[:i], rest[i+len("/manifests/"):]
		d := ref
		if !strings.HasPrefix(ref, "sha256:") {
			d = r.tags[repo+":"+ref]
		}
		s, ok := r.manifests[repo+"@"+d]
		if !ok {
			http.Error(w, `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", s.mediaType)
		w.Header().Set("Docker-Content-Digest", d)
		w.Write(s.body)
		return
	}
	if i := strings.LastIndex(rest, "/blobs/"); i > 0 {
		b, ok := r.blobs[rest[i+len("/blobs/"):]]
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Write(b)
		return
	}
	http.NotFound(w, req)
}
