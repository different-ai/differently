// Package registry reads container images from their registry with the
// distribution API (the OCI Distribution Specification), using only the
// standard library: what an image's tag points at now, and whether an image
// fixed by digest is there and built for the platform that will run it.
//
// A sign-in is given by the caller for one registry and is sent to that
// registry and the token service it names, never to another. No sign-in,
// token or password is put in an error.
package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Timeout bounds one image's reads.
const Timeout = 30 * time.Second

// MaxManifest is the largest manifest or image configuration read. The
// specification asks registries to accept manifests of at least 4 MiB.
const MaxManifest = 4 << 20

// Media types of what a registry answers for an image.
const (
	OCIIndex     = "application/vnd.oci.image.index.v1+json"
	OCIManifest  = "application/vnd.oci.image.manifest.v1+json"
	DockerList   = "application/vnd.docker.distribution.manifest.list.v2+json"
	DockerSchema = "application/vnd.docker.distribution.manifest.v2+json"
)

// ManifestTypes are the manifests and indexes a client accepts, as the
// distribution API asks clients to list them.
var ManifestTypes = []string{OCIIndex, OCIManifest, DockerList, DockerSchema}

var digestForm = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ValidDigest says whether d is a sha256 digest written sha256:HEX.
func ValidDigest(d string) bool { return digestForm.MatchString(d) }

// Loopback says whether a host is this machine, where plain HTTP is allowed
// for a local registry or a test.
func Loopback(host string) bool {
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	h = strings.Trim(h, "[]")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// Ref is an image reference, read the way Docker reads one.
type Ref struct {
	// Image is the reference as it was written.
	Image string
	// Name is the reference without its tag and digest, as written:
	// "nginx", "ghcr.io/acme/web".
	Name string
	// Domain is the registry: "docker.io" when the name gives none.
	Domain string
	// Repository is the repository in the registry: "library/nginx".
	Repository string
	Tag        string
	Digest     string
}

// Parse reads an image reference: [domain/]path[:tag][@sha256:digest].
// A reference with neither tag nor digest means the tag latest.
func Parse(image string) (Ref, error) {
	r := Ref{Image: image}
	rest := strings.TrimSpace(image)
	if rest == "" || rest != image || strings.ContainsAny(rest, " \t\n") {
		return Ref{}, fmt.Errorf("%q is not an image reference", image)
	}
	if name, digest, ok := strings.Cut(rest, "@"); ok {
		if !ValidDigest(digest) {
			return Ref{}, fmt.Errorf("%s: the digest is not sha256:HEX", image)
		}
		rest, r.Digest = name, digest
	}
	if i := strings.LastIndex(rest, ":"); i > strings.LastIndex(rest, "/") {
		rest, r.Tag = rest[:i], rest[i+1:]
		if r.Tag == "" {
			return Ref{}, fmt.Errorf("%s: the tag is empty", image)
		}
	}
	if r.Tag == "" && r.Digest == "" {
		r.Tag = "latest"
	}
	r.Name = rest
	first, path, ok := strings.Cut(rest, "/")
	if ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		r.Domain, r.Repository = first, path
	} else {
		r.Domain, r.Repository = "docker.io", rest
	}
	switch r.Domain {
	case "index.docker.io", "registry-1.docker.io":
		r.Domain = "docker.io"
	}
	if r.Domain == "docker.io" && !strings.Contains(r.Repository, "/") {
		r.Repository = "library/" + r.Repository
	}
	if r.Repository == "" || strings.HasPrefix(r.Repository, "/") || strings.HasSuffix(r.Repository, "/") || r.Repository != strings.ToLower(r.Repository) {
		return Ref{}, fmt.Errorf("%s: the repository name is not valid", image)
	}
	return r, nil
}

// SameRegistry says whether two registry names are one registry, Docker
// Hub's several names included.
func SameRegistry(a, b string) bool {
	norm := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		switch s {
		case "index.docker.io", "registry-1.docker.io", "docker.io":
			return "docker.io"
		}
		return s
	}
	return norm(a) == norm(b)
}

// endpoint is the address the registry's API answers at.
func (r Ref) endpoint() string {
	host := r.Domain
	if host == "docker.io" {
		host = "registry-1.docker.io"
	}
	scheme := "https"
	if Loopback(host) {
		scheme = "http"
	}
	return scheme + "://" + host
}

// Pinned is the reference fixed by digest: the name as written, then
// @sha256:…, with no tag.
func (r Ref) Pinned(digest string) string { return r.Name + "@" + digest }

// Platform is an operating system and CPU architecture: linux/amd64.
type Platform struct {
	OS, Architecture, Variant string
}

func (p Platform) String() string {
	s := p.OS + "/" + p.Architecture
	if p.Variant != "" {
		s += "/" + p.Variant
	}
	return s
}

// matches says whether an image built for have runs where p is asked. An
// arm64 image's variant is v8 or left out; any other asked variant must be
// the same.
func (p Platform) matches(have Platform) bool {
	if have.OS != p.OS || have.Architecture != p.Architecture {
		return false
	}
	if p.Variant == "" || p.Variant == have.Variant {
		return true
	}
	return p.Architecture == "arm64" && have.Variant == "" && p.Variant == "v8"
}

// Credentials gives the sign-in for a registry: empty when the caller has
// none for it.
type Credentials func(domain string) (user, password string, err error)

// Resolver reads images from their registries.
type Resolver struct {
	// Client makes the requests; nil is http.DefaultClient.
	Client *http.Client
	// Credentials gives each registry's sign-in; nil gives none.
	Credentials Credentials

	mu     sync.Mutex
	tokens map[string]token // by domain and repository
}

// token is the Authorization header a registry took for one repository.
type token struct {
	auth string
	// anonymous says no sign-in was given for it.
	anonymous bool
}

// Refused is a registry's 401 or 403: it would not let the sign-in it was
// sent, or no sign-in, read a repository. A caller says from it which
// sign-in to give; it holds no credential.
type Refused struct {
	// Status is 401 (the sign-in, or its absence, was not accepted) or 403
	// (the registry knows who asks, and that one may not read it).
	Status int
	// SignedIn says a username and password were sent.
	SignedIn bool
	Message  string
}

func (e *Refused) Error() string { return e.Message }

// refused is a Refused for an answer, nil for any other status.
func refused(status int, signedIn bool, format string, args ...any) error {
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		return nil
	}
	return &Refused{Status: status, SignedIn: signedIn, Message: fmt.Sprintf(format, args...)}
}

// Resolved is one image as its registry has it now.
type Resolved struct {
	// Image is the reference as it was written.
	Image string `json:"image"`
	// Digest is what to deploy: the image's own digest when it was fixed by
	// one; else, for a tag, the manifest for the platform asked for, or
	// what the tag points at when no platform was asked for.
	Digest string `json:"digest"`
	// Platform is the platform the digest was checked for, "" when none was
	// asked for.
	Platform string `json:"platform,omitempty"`
	// Pinned says the reference was already fixed by digest.
	Pinned bool `json:"pinned,omitempty"`
}

// Resolve reads one image. want is the platform that will run it, nil
// when any will do (a cluster, whose nodes each pull their own).
//
// A tag is resolved to what it points at now: for an index (a
// multi-platform image), to the manifest built for want. An image already
// fixed by digest is checked, never resolved again: the registry must have
// that digest, with content that hashes to it, built for want.
func (r *Resolver) Resolve(ctx context.Context, image string, want *Platform) (Resolved, error) {
	ref, err := Parse(image)
	if err != nil {
		return Resolved{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	out := Resolved{Image: image, Pinned: ref.Digest != ""}
	if want != nil {
		out.Platform = want.String()
	}
	reference := ref.Tag
	if ref.Digest != "" {
		reference = ref.Digest
	}
	if want == nil {
		// Only the digest is wanted: a HEAD gives it, and registries such
		// as Docker Hub do not count a HEAD as a pull.
		d, err := r.head(ctx, ref, reference)
		if err != nil {
			return Resolved{}, err
		}
		if d != "" {
			if ref.Digest != "" && d != ref.Digest {
				return Resolved{}, fmt.Errorf("%s: the registry %s says the digest %s is %s", image, ref.Domain, ref.Digest, d)
			}
			out.Digest = d
			return out, nil
		}
	}
	m, err := r.manifest(ctx, ref, reference, ref.Digest)
	if err != nil {
		return Resolved{}, err
	}
	out.Digest = m.digest
	if ref.Digest != "" {
		out.Digest = ref.Digest
	}
	if want == nil {
		return out, nil
	}
	switch {
	case m.index():
		var have []string
		for _, d := range m.Manifests {
			p := Platform{OS: d.Platform.OS, Architecture: d.Platform.Architecture, Variant: d.Platform.Variant}
			if d.Platform.OS == "" || d.Platform.Architecture == "unknown" {
				// An attestation, not an image.
				continue
			}
			if want.matches(p) {
				if !ValidDigest(d.Digest) {
					return Resolved{}, fmt.Errorf("%s: the registry %s lists the %s image with a digest that is not sha256", image, ref.Domain, want)
				}
				// The image for this platform must be there too.
				if _, err := r.manifest(ctx, ref, d.Digest, d.Digest); err != nil {
					return Resolved{}, err
				}
				if ref.Digest == "" {
					out.Digest = d.Digest
				}
				return out, nil
			}
			have = append(have, p.String())
		}
		slices.Sort(have)
		have = slices.Compact(have)
		if len(have) == 0 {
			return Resolved{}, fmt.Errorf("%s has no %s image: its index lists no platform", image, want)
		}
		return Resolved{}, fmt.Errorf("%s has no %s image: it is built for %s", image, want, strings.Join(have, ", "))
	default:
		p, err := r.platformOf(ctx, ref, m)
		if err != nil {
			return Resolved{}, err
		}
		if !want.matches(p) {
			return Resolved{}, fmt.Errorf("%s has no %s image: it is built for %s only", image, want, p)
		}
		return out, nil
	}
}

// manifest is what a registry answered for one manifest or index.
type manifest struct {
	digest    string
	mediaType string
	// An index's manifests.
	Manifests []struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
		Platform  struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
			Variant      string `json:"variant"`
		} `json:"platform"`
	} `json:"manifests"`
	// A manifest's configuration.
	Config struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
	} `json:"config"`
	MediaType string `json:"mediaType"`
}

func (m *manifest) index() bool {
	return m.mediaType == OCIIndex || m.mediaType == DockerList || (m.mediaType == "" && len(m.Manifests) > 0)
}

// head asks for a manifest's digest without its content. It returns ""
// when the registry gives no digest in its answer, and a GET must be made.
func (r *Resolver) head(ctx context.Context, ref Ref, reference string) (string, error) {
	address := fmt.Sprintf("%s/v2/%s/manifests/%s", ref.endpoint(), ref.Repository, reference)
	resp, err := r.send(ctx, http.MethodHead, ref, address, strings.Join(ManifestTypes, ", "))
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	if err := manifestStatus(ref, reference, resp, r.signedIn(ref)); err != nil {
		return "", err
	}
	d := resp.Header.Get("Docker-Content-Digest")
	if d != "" && !ValidDigest(d) {
		return "", fmt.Errorf("%s: the registry %s gave a digest that is not sha256:HEX", ref.Image, ref.Domain)
	}
	return d, nil
}

// manifestStatus is the error for an answer to a manifest request that is
// not 200 OK.
func manifestStatus(ref Ref, reference string, resp *http.Response, signedIn bool) error {
	what := "tag " + reference
	if ValidDigest(reference) {
		what = "digest " + reference
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		return fmt.Errorf("%s is not in its registry: %s has no %s in %s", ref.Image, ref.Domain, what, ref.Repository)
	case http.StatusUnauthorized, http.StatusForbidden:
		return refused(resp.StatusCode, signedIn, "%s: the registry %s answered %s for the %s", ref.Image, ref.Domain, resp.Status, what)
	default:
		return fmt.Errorf("%s: the registry %s answered %s for the %s", ref.Image, ref.Domain, resp.Status, what)
	}
}

// manifest reads one manifest or index by tag or digest. A digest the
// registry gives must be the sha256 of what it sent, and match want when
// one was asked for.
func (r *Resolver) manifest(ctx context.Context, ref Ref, reference, want string) (*manifest, error) {
	address := fmt.Sprintf("%s/v2/%s/manifests/%s", ref.endpoint(), ref.Repository, reference)
	resp, err := r.get(ctx, ref, address, strings.Join(ManifestTypes, ", "))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := manifestStatus(ref, reference, resp, r.signedIn(ref)); err != nil {
		return nil, err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxManifest+1))
	if err != nil {
		return nil, fmt.Errorf("%s: could not read the manifest from %s: %w", ref.Image, ref.Domain, err)
	}
	if len(body) > MaxManifest {
		return nil, fmt.Errorf("%s: the manifest %s sent is larger than %d bytes", ref.Image, ref.Domain, MaxManifest)
	}
	sum := sha256.Sum256(body)
	got := "sha256:" + hex.EncodeToString(sum[:])
	if header := resp.Header.Get("Docker-Content-Digest"); header != "" && header != got {
		return nil, fmt.Errorf("%s: the registry %s says the manifest is %s and what it sent is %s", ref.Image, ref.Domain, header, got)
	}
	if want != "" && got != want {
		return nil, fmt.Errorf("%s: the registry %s sent a manifest that is %s, not the %s asked for", ref.Image, ref.Domain, got, want)
	}
	var m manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("%s: the registry %s sent a manifest that is not JSON", ref.Image, ref.Domain)
	}
	m.digest = got
	m.mediaType = m.MediaType
	if m.mediaType == "" {
		m.mediaType, _, _ = strings.Cut(resp.Header.Get("Content-Type"), ";")
		m.mediaType = strings.TrimSpace(m.mediaType)
	}
	return &m, nil
}

// platformOf reads the platform a single image is built for from its
// configuration.
func (r *Resolver) platformOf(ctx context.Context, ref Ref, m *manifest) (Platform, error) {
	if !ValidDigest(m.Config.Digest) {
		return Platform{}, fmt.Errorf("%s: its manifest names no configuration, so the platform it is built for is not known", ref.Image)
	}
	address := fmt.Sprintf("%s/v2/%s/blobs/%s", ref.endpoint(), ref.Repository, m.Config.Digest)
	resp, err := r.get(ctx, ref, address, "")
	if err != nil {
		return Platform{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Platform{}, fmt.Errorf("%s: the registry %s answered %s for the image's configuration", ref.Image, ref.Domain, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxManifest+1))
	if err != nil || len(body) > MaxManifest {
		return Platform{}, fmt.Errorf("%s: could not read the image's configuration from %s", ref.Image, ref.Domain)
	}
	sum := sha256.Sum256(body)
	if got := "sha256:" + hex.EncodeToString(sum[:]); got != m.Config.Digest {
		return Platform{}, fmt.Errorf("%s: the registry %s sent a configuration that is %s, not %s", ref.Image, ref.Domain, got, m.Config.Digest)
	}
	var c struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
		Variant      string `json:"variant"`
	}
	if err := json.Unmarshal(body, &c); err != nil || c.OS == "" || c.Architecture == "" {
		return Platform{}, fmt.Errorf("%s: its configuration does not say which platform it is built for", ref.Image)
	}
	return Platform{OS: c.OS, Architecture: c.Architecture, Variant: c.Variant}, nil
}

// signedIn says the token for ref's repository came from a sign-in.
func (r *Resolver) signedIn(ref Ref) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	tok := r.tokens[ref.Domain+"/"+ref.Repository]
	return tok.auth != "" && !tok.anonymous
}

// get sends a GET, signing in once when the registry asks.
func (r *Resolver) get(ctx context.Context, ref Ref, address, accept string) (*http.Response, error) {
	return r.send(ctx, http.MethodGet, ref, address, accept)
}

// send sends a request, signing in once when the registry asks.
func (r *Resolver) send(ctx context.Context, method string, ref Ref, address, accept string) (*http.Response, error) {
	client := r.Client
	if client == nil {
		client = http.DefaultClient
	}
	// A redirect (a blob served from storage) may not leave https.
	c := *client
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" && !(req.URL.Scheme == "http" && Loopback(req.URL.Host)) {
			return fmt.Errorf("the registry %s redirects to an address that is not https", ref.Domain)
		}
		if len(via) >= 5 {
			return fmt.Errorf("the registry %s redirects more than 5 times", ref.Domain)
		}
		return nil
	}
	key := ref.Domain + "/" + ref.Repository
	for try := 0; try < 2; try++ {
		req, err := http.NewRequestWithContext(ctx, method, address, nil)
		if err != nil {
			return nil, err
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		r.mu.Lock()
		tok := r.tokens[key]
		r.mu.Unlock()
		if tok.auth != "" {
			req.Header.Set("Authorization", tok.auth)
		}
		resp, err := c.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%s: could not reach the registry %s: %s", ref.Image, ref.Domain, brief(err))
		}
		if resp.StatusCode != http.StatusUnauthorized {
			return resp, nil
		}
		challenge := resp.Header.Get("WWW-Authenticate")
		resp.Body.Close()
		switch {
		case tok.anonymous:
			return nil, refused(http.StatusUnauthorized, false, "%s: the registry %s gives no anonymous access to %s: give the stack's registry sign-in for %s", ref.Image, ref.Domain, ref.Repository, ref.Domain)
		case tok.auth != "":
			return nil, refused(http.StatusUnauthorized, true, "%s: the registry %s refused the sign-in it was given (registry.username and registry.password)", ref.Image, ref.Domain)
		}
		user, password := "", ""
		if r.Credentials != nil {
			if user, password, err = r.Credentials(ref.Domain); err != nil {
				return nil, fmt.Errorf("%s: %w", ref.Image, err)
			}
		}
		auth, err := SignIn(ctx, &c, challenge, "repository:"+ref.Repository+":pull", user, password)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", ref.Image, ref.Domain, err)
		}
		r.mu.Lock()
		if r.tokens == nil {
			r.tokens = map[string]token{}
		}
		r.tokens[key] = token{auth: auth, anonymous: user == ""}
		r.mu.Unlock()
	}
	return nil, fmt.Errorf("%s: the registry %s refused its own token", ref.Image, ref.Domain)
}

// brief is an error without the address it was sent to, which is known
// from the context.
func brief(err error) string {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err.Error()
	}
	return err.Error()
}

var challengeParam = regexp.MustCompile(`(\w+)="([^"]*)"`)

// SignIn answers a registry's WWW-Authenticate challenge with the
// Authorization header to send. scope is asked for when the challenge
// names none. user and password are sent only to the registry (Basic) or
// the token service it names (Bearer), which must be https.
func SignIn(ctx context.Context, client *http.Client, challenge, scope, user, password string) (string, error) {
	scheme, params, _ := strings.Cut(challenge, " ")
	switch strings.ToLower(scheme) {
	case "basic":
		if user == "" {
			return "", refused(http.StatusUnauthorized, false, "the registry asks for a sign-in: give the stack's registry.username and registry.password")
		}
		req, _ := http.NewRequest(http.MethodGet, "http://unused", nil)
		req.SetBasicAuth(user, password)
		return req.Header.Get("Authorization"), nil
	case "bearer":
	default:
		return "", fmt.Errorf("the registry asks for a sign-in Differently does not know (%q)", scheme)
	}
	p := map[string]string{}
	for _, m := range challengeParam.FindAllStringSubmatch(params, -1) {
		p[m[1]] = m[2]
	}
	realm, err := url.Parse(p["realm"])
	if err != nil || realm.Host == "" || (realm.Scheme != "https" && !Loopback(realm.Host)) {
		return "", fmt.Errorf("the registry's token service %q is not an https address", p["realm"])
	}
	if p["scope"] == "" {
		p["scope"] = scope
	}
	q := realm.Query()
	for _, k := range []string{"service", "scope"} {
		if p[k] != "" {
			q.Set(k, p[k])
		}
	}
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}
	if user != "" {
		req.SetBasicAuth(user, password)
	}
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("could not reach the registry's token service: %s", brief(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg := fmt.Sprintf("the registry gives no anonymous access (%s): give the stack's registry sign-in", resp.Status)
		if user != "" {
			msg = fmt.Sprintf("the registry refused registry.username and registry.password (%s)", resp.Status)
		}
		if err := refused(resp.StatusCode, user != "", "%s", msg); err != nil {
			return "", err
		}
		return "", errors.New(msg)
	}
	var tok struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tok); err != nil {
		return "", errors.New("the registry's token service sent no token")
	}
	t := tok.Token
	if t == "" {
		t = tok.AccessToken
	}
	if t == "" {
		return "", errors.New("the registry's token service sent no token")
	}
	return "Bearer " + t, nil
}
