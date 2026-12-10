package registry_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/registry"
	"github.com/different-ai/differently/internal/registry/registrytest"
)

var (
	amd64 = &registry.Platform{OS: "linux", Architecture: "amd64"}
	arm64 = &registry.Platform{OS: "linux", Architecture: "arm64"}
)

func TestParseReadsReferencesAsDockerDoes(t *testing.T) {
	for _, c := range []struct {
		image, domain, repo, tag, digest, name string
	}{
		{"nginx", "docker.io", "library/nginx", "latest", "", "nginx"},
		{"nginx:1.27", "docker.io", "library/nginx", "1.27", "", "nginx"},
		{"bitnami/redis:7", "docker.io", "bitnami/redis", "7", "", "bitnami/redis"},
		{"docker.io/nginx:1", "docker.io", "library/nginx", "1", "", "docker.io/nginx"},
		{"ghcr.io/acme/web:1.4.2", "ghcr.io", "acme/web", "1.4.2", "", "ghcr.io/acme/web"},
		{"localhost:5000/web", "localhost:5000", "web", "latest", "", "localhost:5000/web"},
		{"ghcr.io/acme/web:1@sha256:" + strings.Repeat("a", 64), "ghcr.io", "acme/web", "1", "sha256:" + strings.Repeat("a", 64), "ghcr.io/acme/web"},
	} {
		r, err := registry.Parse(c.image)
		if err != nil {
			t.Fatalf("%s: %v", c.image, err)
		}
		if r.Domain != c.domain || r.Repository != c.repo || r.Tag != c.tag || r.Digest != c.digest || r.Name != c.name {
			t.Errorf("%s read as %+v", c.image, r)
		}
	}
	for _, bad := range []string{"", "web@sha256:abc", "web:", "Web:1", " web"} {
		if _, err := registry.Parse(bad); err == nil {
			t.Errorf("%q should not read as an image", bad)
		}
	}
	if !registry.SameRegistry("index.docker.io", "docker.io") || registry.SameRegistry("ghcr.io", "docker.io") {
		t.Error("SameRegistry")
	}
}

func TestATagResolvesToItsDigest(t *testing.T) {
	reg := registrytest.New(t)
	d := reg.Image("acme/web", "1.0", "linux/amd64")
	r := &registry.Resolver{Client: reg.Client()}
	got, err := r.Resolve(context.Background(), reg.Host()+"/acme/web:1.0", amd64)
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != d || got.Pinned || got.Platform != "linux/amd64" {
		t.Errorf("resolved as %+v, want %s", got, d)
	}
	// A cluster asks for no platform: what the tag points at, read with a
	// HEAD, which Docker Hub does not count as a pull.
	before := len(reg.Requests())
	got, err = r.Resolve(context.Background(), reg.Host()+"/acme/web:1.0", nil)
	if err != nil || got.Digest != d {
		t.Errorf("without a platform: %+v %v", got, err)
	}
	for _, req := range reg.Requests()[before:] {
		if !strings.HasPrefix(req, "HEAD ") {
			t.Errorf("without a platform the registry was sent %s", req)
		}
	}
	// The wrong platform fails, naming the image and what it is built for.
	_, err = r.Resolve(context.Background(), reg.Host()+"/acme/web:1.0", arm64)
	if err == nil || !strings.Contains(err.Error(), "/acme/web:1.0 has no linux/arm64 image: it is built for linux/amd64 only") {
		t.Errorf("an amd64 image asked for arm64: %v", err)
	}
}

func TestAnIndexResolvesToThePlatformsManifest(t *testing.T) {
	reg := registrytest.New(t)
	index, per := reg.Index("acme/web", "2.0", "linux/amd64", "linux/arm64/v8")
	r := &registry.Resolver{Client: reg.Client()}
	image := reg.Host() + "/acme/web:2.0"
	for _, c := range []struct {
		want *registry.Platform
		is   string
	}{{amd64, per["linux/amd64"]}, {arm64, per["linux/arm64/v8"]}, {nil, index}} {
		got, err := r.Resolve(context.Background(), image, c.want)
		if err != nil {
			t.Fatal(err)
		}
		if got.Digest != c.is {
			t.Errorf("%v: %s, want %s", c.want, got.Digest, c.is)
		}
	}

	// An index without the platform fails, naming the image and the
	// platforms it has (the attestation is not one).
	reg.Index("acme/api", "1.0", "linux/arm64")
	_, err := r.Resolve(context.Background(), reg.Host()+"/acme/api:1.0", amd64)
	if err == nil || !strings.Contains(err.Error(), "/acme/api:1.0 has no linux/amd64 image: it is built for linux/arm64") || strings.Contains(err.Error(), "unknown") {
		t.Errorf("an index without amd64: %v", err)
	}
}

func TestAMissingImageFailsNamingIt(t *testing.T) {
	reg := registrytest.New(t)
	r := &registry.Resolver{Client: reg.Client()}
	image := reg.Host() + "/acme/web:9.9"
	_, err := r.Resolve(context.Background(), image, amd64)
	if err == nil || !strings.Contains(err.Error(), image+" is not in its registry") || !strings.Contains(err.Error(), "tag 9.9") {
		t.Errorf("a missing tag: %v", err)
	}
	// An unreachable registry names the image too.
	_, err = r.Resolve(context.Background(), "127.0.0.1:1/acme/web:1.0", amd64)
	if err == nil || !strings.Contains(err.Error(), "127.0.0.1:1/acme/web:1.0: could not reach the registry 127.0.0.1:1") {
		t.Errorf("an unreachable registry: %v", err)
	}
}

func TestASignInIsSentOnlyToItsRegistryAndNeverShown(t *testing.T) {
	reg := registrytest.New(t)
	reg.User, reg.Password = "robot", "s3cret-password"
	d := reg.Image("acme/private", "1.0", "linux/amd64")
	image := reg.Host() + "/acme/private:1.0"

	// No sign-in: the registry gives no anonymous access.
	r := &registry.Resolver{Client: reg.Client()}
	_, err := r.Resolve(context.Background(), image, amd64)
	var refused *registry.Refused
	if err == nil || !strings.Contains(err.Error(), "gives no anonymous access to acme/private") || !errors.As(err, &refused) || refused.SignedIn || refused.Status != 401 {
		t.Errorf("without a sign-in: %v", err)
	}

	// The wrong password is refused, and never repeated.
	var asked []string
	creds := func(password string) registry.Credentials {
		return func(domain string) (string, string, error) {
			asked = append(asked, domain)
			if domain != reg.Host() {
				return "", "", nil
			}
			return "robot", password, nil
		}
	}
	r = &registry.Resolver{Client: reg.Client(), Credentials: creds("wrong-password")}
	_, err = r.Resolve(context.Background(), image, amd64)
	if err == nil || !strings.Contains(err.Error(), "refused registry.username and registry.password") || strings.Contains(err.Error(), "wrong-password") || !errors.As(err, &refused) || !refused.SignedIn {
		t.Errorf("a refused sign-in: %v", err)
	}

	r = &registry.Resolver{Client: reg.Client(), Credentials: creds("s3cret-password")}
	got, err := r.Resolve(context.Background(), image, amd64)
	if err != nil || got.Digest != d {
		t.Fatalf("with the sign-in: %+v %v", got, err)
	}
	for _, domain := range asked {
		if domain != reg.Host() {
			t.Errorf("credentials were asked for %s", domain)
		}
	}
}

func TestAPinnedDigestIsCheckedNotResolvedAgain(t *testing.T) {
	reg := registrytest.New(t)
	d := reg.Image("acme/web", "1.0", "linux/amd64")
	r := &registry.Resolver{Client: reg.Client()}
	// The tag moves after the chart pinned the first digest.
	moved := reg.Image("acme/web", "1.0", "linux/amd64")
	got, err := r.Resolve(context.Background(), reg.Host()+"/acme/web:1.0@"+d, amd64)
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != d || !got.Pinned || got.Digest == moved {
		t.Errorf("a pinned image resolved to %+v, want %s", got, d)
	}
	for _, p := range reg.Requests() {
		if strings.HasSuffix(p, "/manifests/1.0") {
			t.Errorf("the tag of a pinned image was read: %s", p)
		}
	}
	// A pinned index keeps its own digest, once it is known to hold the
	// platform.
	index, _ := reg.Index("acme/api", "1.0", "linux/amd64", "linux/arm64")
	got, err = r.Resolve(context.Background(), reg.Host()+"/acme/api@"+index, arm64)
	if err != nil || got.Digest != index {
		t.Errorf("a pinned index: %+v %v", got, err)
	}

	// A digest the registry does not have fails.
	missing := "sha256:" + strings.Repeat("0", 64)
	_, err = r.Resolve(context.Background(), reg.Host()+"/acme/web@"+missing, amd64)
	if err == nil || !strings.Contains(err.Error(), "is not in its registry") || !strings.Contains(err.Error(), "digest "+missing) {
		t.Errorf("a missing pinned digest: %v", err)
	}
}

func TestContentThatDoesNotMatchItsDigestIsRefused(t *testing.T) {
	reg := registrytest.New(t)
	reg.Image("acme/web", "1.0", "linux/amd64")
	reg.Corrupt("acme/web", "1.0")
	r := &registry.Resolver{Client: reg.Client()}
	_, err := r.Resolve(context.Background(), reg.Host()+"/acme/web:1.0", amd64)
	if err == nil || !strings.Contains(err.Error(), "says the manifest is") {
		t.Errorf("a manifest that does not hash to its digest: %v", err)
	}
}
