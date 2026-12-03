// Package edge deploys single-module HTTP dependencies using the providers'
// deployment APIs. Only the resulting endpoint is given to an application.
package edge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/different-ai/differently/internal/chart"
)

const maxSource = 4 << 20

type Scope struct {
	Installation, Context, Namespace, Stack, Need string
}

type Resource struct {
	http     *http.Client
	settings chart.StackNeed
	scope    Scope
	token    string
	source   []byte
}

type Status struct {
	Target string
	Change string // empty once ready
	URL    string // the endpoint a ready deployment serves
}

func New(transport http.RoundTripper, scope Scope, root string, n chart.NeedUse, read func(string) (string, error)) (*Resource, error) {
	var path, ref string
	switch {
	case n.Settings.Cloudflare != nil:
		path, ref = n.Settings.Cloudflare.Source, n.Settings.Cloudflare.Token
	case n.Settings.Vercel != nil:
		path, ref = n.Settings.Vercel.Source, n.Settings.Vercel.Token
	default:
		return nil, errors.New("missing provider settings")
	}
	source, err := readModule(root, path)
	if err != nil {
		return nil, err
	}
	token, err := read(ref)
	if err != nil {
		return nil, fmt.Errorf("token: %w", err)
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, errors.New("token: the credential reference is empty")
	}
	client := &http.Client{Transport: transport, Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Resource{http: client, scope: scope, settings: n.Settings, token: token, source: source}, nil
}

func readModule(dir, name string) ([]byte, error) {
	if !filepath.IsLocal(name) {
		return nil, errors.New("source: give a relative path inside the setup folder")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Stat(name)
	if err != nil {
		return nil, fmt.Errorf("source: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxSource {
		return nil, errors.New("source: expected a regular JavaScript file of at most 4 MiB")
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("source: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSource+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxSource || len(bytes.TrimSpace(b)) == 0 || !utf8.Valid(b) {
		return nil, errors.New("source: expected nonempty UTF-8 JavaScript of at most 4 MiB")
	}
	return b, nil
}

func digest(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

var nonLabel = regexp.MustCompile(`[^a-z0-9-]+`)

func (r *Resource) resourceName(providerScope string) string {
	s := r.scope
	key := strings.Join([]string{providerScope, s.Installation, s.Context, s.Namespace, s.Stack, s.Need}, "\x00")
	label := nonLabel.ReplaceAllString(strings.ToLower(s.Stack+"-"+s.Need), "-")
	return "dly-" + strings.Trim(label[:min(len(label), 36)], "-") + "-" + digest([]byte(key))[:16]
}

// Reconcile reads current provider state each time, including immediately
// before an apply. A retry reuses any work the provider already accepted.
func (r *Resource) Reconcile(ctx context.Context, apply bool) (Status, error) {
	if r.settings.Cloudflare != nil {
		return r.worker(ctx, apply)
	}
	return r.function(ctx, apply)
}

func (r *Resource) request(ctx context.Context, method, url, contentType string, body io.Reader, headers http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, values := range headers {
		req.Header[k] = values
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, req.URL.Host, err)
	}
	return resp, nil
}

func jsonBody(value any) io.Reader {
	// Used only with JSON wire structs, strings, booleans, and slices.
	b, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return bytes.NewReader(b)
}
