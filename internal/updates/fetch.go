package updates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// MaxFeed is the largest feed read.
const MaxFeed = 1 << 20

// FetchTimeout bounds one fetch of a feed or a tag list.
const FetchTimeout = 30 * time.Second

// loopback says whether a host is this machine, where plain HTTP is
// allowed for a local registry or a test.
func loopback(host string) bool {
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

// Fetch reads a signed feed from an https:// address, or from file:/path
// for a mirror on disk. Plain http:// is refused except on this machine.
// What is read is not trusted until Verify has checked it.
func Fetch(ctx context.Context, client *http.Client, address string) ([]byte, error) {
	if path, ok := strings.CutPrefix(address, "file:"); ok {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("the feed %s: %w", address, err)
		}
		defer f.Close()
		return readAtMost(f, address)
	}
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("the feed address %q is not a URL", address)
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback(u.Host)) {
		return nil, fmt.Errorf("the feed %s is not served over https", address)
	}
	if client == nil {
		client = http.DefaultClient
	}
	// A redirect may not leave https: the feed is read where it was said
	// to be served.
	c := *client
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" && !(req.URL.Scheme == "http" && loopback(req.URL.Host)) {
			return fmt.Errorf("the feed %s redirects to %s, which is not https", address, req.URL.Redacted())
		}
		if len(via) >= 5 {
			return fmt.Errorf("the feed %s redirects more than 5 times", address)
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not read the feed %s: %w", address, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the feed %s answered %s", address, resp.Status)
	}
	return readAtMost(resp.Body, address)
}

func readAtMost(r io.Reader, address string) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxFeed+1))
	if err != nil {
		return nil, fmt.Errorf("could not read the feed %s: %w", address, err)
	}
	if len(b) > MaxFeed {
		return nil, fmt.Errorf("the feed %s is larger than %d bytes", address, MaxFeed)
	}
	return b, nil
}

// ListTags lists the tags of an oci:// chart from its registry, with the
// distribution API. It signs in with user and password when they are
// given, and asks for an anonymous token otherwise, as public registries
// such as ghcr.io require.
func ListTags(ctx context.Context, client *http.Client, ref, user, password string) ([]string, error) {
	rest, ok := strings.CutPrefix(ref, "oci://")
	if !ok {
		return nil, fmt.Errorf("%s is not an oci:// chart", ref)
	}
	host, repo, ok := strings.Cut(strings.TrimRight(rest, "/"), "/")
	if !ok || repo == "" {
		return nil, fmt.Errorf("%s names no repository", ref)
	}
	if client == nil {
		client = http.DefaultClient
	}
	ctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()
	scheme := "https"
	if loopback(host) {
		scheme = "http"
	}
	next := fmt.Sprintf("%s://%s/v2/%s/tags/list?n=1000", scheme, host, repo)
	auth := ""
	var tags []string
	for page := 0; next != "" && page < 50; page++ {
		resp, err := get(ctx, client, next, auth)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusUnauthorized && auth == "" {
			challenge := resp.Header.Get("WWW-Authenticate")
			resp.Body.Close()
			if auth, err = signIn(ctx, client, challenge, user, password); err != nil {
				return nil, fmt.Errorf("%s: %w", host, err)
			}
			page--
			continue
		}
		var body struct {
			Tags []string `json:"tags"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&body)
		link := resp.Header.Get("Link")
		status := resp.Status
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("the registry %s answered %s for the tags of %s", host, status, repo)
		}
		if err != nil {
			return nil, fmt.Errorf("the registry %s sent a tag list that is not JSON: %w", host, err)
		}
		tags = append(tags, body.Tags...)
		next = nextPage(link, scheme+"://"+host)
	}
	return tags, nil
}

// manifestTypes are the image manifests and indexes a registry may answer
// with, as the distribution API asks clients to list them.
var manifestTypes = []string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}

var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ImageDigest is the digest a registry gives an image's tag now, such as
// sha256:… for ghcr.io/different-ai/differently-updater:0.1.0. It asks for
// an anonymous token as ListTags does, and refuses an answer that is not a
// sha256 digest.
func ImageDigest(ctx context.Context, client *http.Client, image string) (string, error) {
	if strings.Contains(image, "@") {
		return "", fmt.Errorf("%s is already fixed by digest", image)
	}
	name, tag := image, "latest"
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		name, tag = image[:i], image[i+1:]
	}
	host, repo, ok := strings.Cut(name, "/")
	if !ok || !strings.ContainsAny(host, ".:") && host != "localhost" {
		return "", fmt.Errorf("%s does not name its registry, such as ghcr.io/owner/image:tag", image)
	}
	if client == nil {
		client = http.DefaultClient
	}
	ctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()
	scheme := "https"
	if loopback(host) {
		scheme = "http"
	}
	address := fmt.Sprintf("%s://%s/v2/%s/manifests/%s", scheme, host, repo, tag)
	auth := ""
	for try := 0; try < 2; try++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, address, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("Accept", strings.Join(manifestTypes, ", "))
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := client.Do(req)
		if err != nil {
			return "", fmt.Errorf("could not reach the registry %s: %w", host, err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && auth == "" {
			if auth, err = signIn(ctx, client, resp.Header.Get("WWW-Authenticate"), "", ""); err != nil {
				return "", fmt.Errorf("%s: %w", host, err)
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("the registry %s answered %s for %s", host, resp.Status, image)
		}
		d := resp.Header.Get("Docker-Content-Digest")
		if !digestPattern.MatchString(d) {
			return "", fmt.Errorf("the registry %s gave no sha256 digest for %s", host, image)
		}
		return d, nil
	}
	return "", fmt.Errorf("the registry %s refused its own token for %s", host, image)
}

func get(ctx context.Context, client *http.Client, address, auth string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach the registry: %w", err)
	}
	return resp, nil
}

var challengeParam = regexp.MustCompile(`(\w+)="([^"]*)"`)

// signIn answers a registry's WWW-Authenticate challenge with the
// Authorization header to send.
func signIn(ctx context.Context, client *http.Client, challenge, user, password string) (string, error) {
	scheme, params, _ := strings.Cut(challenge, " ")
	switch strings.ToLower(scheme) {
	case "basic":
		if user == "" {
			return "", errors.New("the registry asks for a sign-in: give the stack's registry.username and registry.password")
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
	if err != nil || realm.Host == "" || (realm.Scheme != "https" && !loopback(realm.Host)) {
		return "", fmt.Errorf("the registry's token service %q is not an https address", p["realm"])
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
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("could not reach the registry's token service: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if user != "" {
			return "", fmt.Errorf("the registry refused registry.username and registry.password (%s)", resp.Status)
		}
		return "", fmt.Errorf("the registry gives no anonymous access (%s): give the stack's registry sign-in", resp.Status)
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

// nextPage reads a Link header's rel="next" address.
func nextPage(link, base string) string {
	for _, part := range strings.Split(link, ",") {
		if !strings.Contains(part, `rel="next"`) {
			continue
		}
		start, end := strings.Index(part, "<"), strings.Index(part, ">")
		if start < 0 || end <= start {
			return ""
		}
		u := part[start+1 : end]
		if strings.HasPrefix(u, "/") {
			return base + u
		}
		if b, err := url.Parse(base); err == nil {
			if n, err := url.Parse(u); err == nil && n.Host == b.Host {
				return u
			}
		}
		return ""
	}
	return ""
}
