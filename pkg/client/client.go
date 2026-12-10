// Package client is the Go SDK for the Differently API.
//
//	c := client.New("https://differently.example.com", os.Getenv("DIFFERENTLY_API_KEY"))
//	sb, err := c.CreateSandbox(ctx, api.CreateSandboxRequest{Profile: "small"}, true)
//	res, err := c.Exec(ctx, sb.ID, api.ExecRequest{Command: "node --version"})
//	err = c.DeleteSandbox(ctx, sb.ID)
//
// The client never names a backend: placement is decided by the server's
// policies unless the request narrows it.
package client

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/different-ai/differently/pkg/api"
)

// Client calls one Differently installation.
type Client struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
	// Retries is how many times idempotent requests are retried on 429/503.
	Retries int
}

// New returns a client.
func New(baseURL, apiKey string) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), APIKey: apiKey, HTTP: &http.Client{Timeout: 10 * time.Minute}, Retries: 3}
}

// Do sends a JSON request. in may be nil, []byte (sent raw) or any JSON value.
func (c *Client) Do(ctx context.Context, method, path string, in, out any, header ...http.Header) error {
	resp, err := c.send(ctx, method, path, in, header...)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if b, ok := out.(*[]byte); ok {
		*b, err = io.ReadAll(resp.Body)
		return err
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *Client) send(ctx context.Context, method, path string, in any, header ...http.Header) (*http.Response, error) {
	return c.sendVia(c.HTTP, ctx, method, path, in, header...)
}

// streaming returns the HTTP client for a response that is read for as long
// as a command runs: the same transport and settings without the overall
// timeout, which would cut the stream however alive it is. The caller's
// context bounds it instead.
func (c *Client) streaming() *http.Client {
	h := *c.HTTP
	h.Timeout = 0
	return &h
}

func (c *Client) sendVia(hc *http.Client, ctx context.Context, method, path string, in any, header ...http.Header) (*http.Response, error) {
	var body []byte
	ct := ""
	switch v := in.(type) {
	case nil:
	case []byte:
		body, ct = v, "application/octet-stream"
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		body, ct = b, "application/json"
	}
	retryable := method == http.MethodGet || method == http.MethodDelete || method == http.MethodPut
	for _, h := range header {
		retryable = retryable || h.Get("Idempotency-Key") != ""
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
		req.Header.Set("User-Agent", "differently-go")
		for _, h := range header {
			for k, vs := range h {
				for _, v := range vs {
					req.Header.Add(k, v)
				}
			}
		}
		resp, err := hc.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 300 {
			return resp, nil
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if retryable && attempt < c.Retries && (resp.StatusCode == 429 || resp.StatusCode == 503) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(200<<attempt) * time.Millisecond):
			}
			continue
		}
		var env api.ErrorEnvelope
		if json.Unmarshal(raw, &env) == nil && env.Error != nil {
			return nil, env.Error
		}
		return nil, &api.Error{Code: api.CodeInternal, Message: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))}
	}
}

func newIdempotencyKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// CreateSandbox requests a sandbox; with wait it blocks until it is running
// (or failed). Each call carries a fresh idempotency key so retries are safe.
func (c *Client) CreateSandbox(ctx context.Context, req api.CreateSandboxRequest, wait bool) (api.Sandbox, error) {
	var sb api.Sandbox
	if err := c.Do(ctx, http.MethodPost, "/v1/sandboxes", req, &sb, http.Header{"Idempotency-Key": {newIdempotencyKey()}}); err != nil {
		return sb, err
	}
	if !wait {
		return sb, nil
	}
	return c.WaitSandbox(ctx, sb.ID, api.StatusRunning, 5*time.Minute)
}

// WaitSandbox long-polls until status is reached, the sandbox ends or timeout.
func (c *Client) WaitSandbox(ctx context.Context, id string, status api.SandboxStatus, timeout time.Duration) (api.Sandbox, error) {
	deadline := time.Now().Add(timeout)
	for {
		var sb api.Sandbox
		left := int(time.Until(deadline).Seconds())
		q := fmt.Sprintf("/v1/sandboxes/%s/wait?status=%s&timeoutSeconds=%d", url.PathEscape(id), status, min(max(left, 1), 60))
		if err := c.Do(ctx, http.MethodGet, q, nil, &sb); err != nil {
			return sb, err
		}
		switch {
		case sb.Status == status:
			return sb, nil
		case sb.Status.Terminal():
			return sb, api.Errorf(api.CodeInvalidState, "sandbox %s is %s: %s", id, sb.Status, sb.StatusReason)
		case time.Now().After(deadline):
			return sb, api.Errorf(api.CodeInvalidState, "timed out waiting for %s; sandbox is %s: %s", status, sb.Status, sb.StatusReason)
		}
	}
}

// GetSandbox fetches a sandbox.
func (c *Client) GetSandbox(ctx context.Context, id string) (api.Sandbox, error) {
	var sb api.Sandbox
	return sb, c.Do(ctx, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(id), nil, &sb)
}

// ListSandboxes lists one page; pass the returned cursor for the next.
func (c *Client) ListSandboxes(ctx context.Context, query url.Values) (api.List[api.Sandbox], error) {
	var out api.List[api.Sandbox]
	return out, c.Do(ctx, http.MethodGet, "/v1/sandboxes?"+query.Encode(), nil, &out)
}

// DeleteSandbox requests termination.
func (c *Client) DeleteSandbox(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodDelete, "/v1/sandboxes/"+url.PathEscape(id), nil, nil)
}

// Exec runs a command and waits for it.
func (c *Client) Exec(ctx context.Context, id string, req api.ExecRequest) (api.ExecResult, error) {
	var out api.ExecResult
	return out, c.Do(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(id)+"/exec", req, &out)
}

// ExecStream runs a command and calls fn for each output event. It returns
// the exit code.
func (c *Client) ExecStream(ctx context.Context, id string, req api.ExecRequest, fn func(api.ExecEvent)) (int, error) {
	resp, err := c.sendVia(c.streaming(), ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(id)+"/exec?stream=1", req)
	if err != nil {
		return -1, err
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	event := ""
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			var ev api.ExecEvent
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
				return -1, err
			}
			switch event {
			case "exit":
				return *ev.ExitCode, nil
			case "error":
				return -1, api.Errorf(api.CodeProviderUnavailable, "%s", ev.Error)
			default:
				fn(ev)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return -1, err
	}
	return -1, fmt.Errorf("stream ended without an exit event")
}

// ReadFile downloads a file from a sandbox.
func (c *Client) ReadFile(ctx context.Context, id, path string) ([]byte, error) {
	var out []byte
	return out, c.Do(ctx, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(id)+"/files/content?path="+url.QueryEscape(path), nil, &out)
}

// WriteFile uploads a file into a sandbox.
func (c *Client) WriteFile(ctx context.Context, id, path string, data []byte) error {
	return c.Do(ctx, http.MethodPut, "/v1/sandboxes/"+url.PathEscape(id)+"/files/content?path="+url.QueryEscape(path), data, nil)
}

// ListFiles lists a directory in a sandbox.
func (c *Client) ListFiles(ctx context.Context, id, path string) ([]api.FileInfo, error) {
	var out api.List[api.FileInfo]
	return out.Items, c.Do(ctx, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(id)+"/files?path="+url.QueryEscape(path), nil, &out)
}

// Action runs stop, start, pause, resume or keepalive.
func (c *Client) Action(ctx context.Context, id, action string) (api.Sandbox, error) {
	var sb api.Sandbox
	return sb, c.Do(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(id)+"/"+action, nil, &sb)
}

// Snapshot captures a sandbox (kind disk or memory).
func (c *Client) Snapshot(ctx context.Context, id, kind string) (api.Snapshot, error) {
	var out api.Snapshot
	return out, c.Do(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(id)+"/snapshots", api.CreateSnapshotRequest{Kind: kind}, &out)
}

// Fork snapshots a sandbox and starts a copy.
func (c *Client) Fork(ctx context.Context, id string) (api.Sandbox, error) {
	var sb api.Sandbox
	return sb, c.Do(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(id)+"/fork", nil, &sb)
}

// CheckLocalPort checks private forwarding without creating or returning a browser URL.
func (c *Client) CheckLocalPort(ctx context.Context, id string, port int) error {
	return c.Do(ctx, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(id)+"/local-port/"+strconv.Itoa(port), nil, nil)
}

// ExposePort returns a URL for a sandbox port where the backend supports it.
func (c *Client) ExposePort(ctx context.Context, id string, port int) (api.PortURL, error) {
	return c.ExposePortWithOptions(ctx, id, api.PortRequest{Port: port})
}

func (c *Client) ExposePortWithOptions(ctx context.Context, id string, req api.PortRequest) (api.PortURL, error) {
	var out api.PortURL
	return out, c.Do(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(id)+"/ports", req, &out)
}

func (c *Client) RevokePort(ctx context.Context, id string, port int) error {
	return c.Do(ctx, http.MethodDelete, "/v1/sandboxes/"+url.PathEscape(id)+"/ports/"+strconv.Itoa(port), nil, nil)
}

// Placement explains where a sandbox runs and why.
func (c *Client) Placement(ctx context.Context, id string) (map[string]any, error) {
	var out map[string]any
	return out, c.Do(ctx, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(id)+"/placement", nil, &out)
}

// CreateAPIKey mints a key; the token is only returned here.
func (c *Client) CreateAPIKey(ctx context.Context, req api.CreateAPIKeyRequest) (api.CreateAPIKeyResponse, error) {
	var out api.CreateAPIKeyResponse
	return out, c.Do(ctx, http.MethodPost, "/v1/api-keys", req, &out)
}

// ListAPIKeys lists the keys this key may manage.
func (c *Client) ListAPIKeys(ctx context.Context) ([]api.APIKey, error) {
	var out api.List[api.APIKey]
	return out.Items, c.Do(ctx, http.MethodGet, "/v1/api-keys", nil, &out)
}

// RotateAPIKey replaces a key and returns the new token once. The old key
// stays valid for grace (zero revokes it at once).
func (c *Client) RotateAPIKey(ctx context.Context, id string, grace time.Duration) (api.CreateAPIKeyResponse, error) {
	var out api.CreateAPIKeyResponse
	return out, c.Do(ctx, http.MethodPost, "/v1/api-keys/"+url.PathEscape(id)+"/rotate", api.RotateAPIKeyRequest{GraceSeconds: int(grace / time.Second)}, &out)
}

// CreateSecret stores a provider credential only if the name is unused (operator keys).
func (c *Client) CreateSecret(ctx context.Context, name, value string) (api.Secret, error) {
	var out api.Secret
	return out, c.Do(ctx, http.MethodPost, "/v1/admin/secrets/"+url.PathEscape(name), api.PutSecretRequest{Value: value}, &out)
}

// PutSecret stores or replaces a provider credential (operator keys).
func (c *Client) PutSecret(ctx context.Context, name, value string) (api.Secret, error) {
	var out api.Secret
	return out, c.Do(ctx, http.MethodPut, "/v1/admin/secrets/"+url.PathEscape(name), api.PutSecretRequest{Value: value}, &out)
}

// ListSecrets lists stored provider credentials, without their values.
func (c *Client) ListSecrets(ctx context.Context) ([]api.Secret, error) {
	var out api.List[api.Secret]
	return out.Items, c.Do(ctx, http.MethodGet, "/v1/admin/secrets", nil, &out)
}

// ListTemplates lists every template: the config file's and those set
// through the API.
func (c *Client) ListTemplates(ctx context.Context) ([]api.Template, error) {
	var out api.List[api.Template]
	return out.Items, c.Do(ctx, http.MethodGet, "/v1/templates", nil, &out)
}

// SetTemplate gives a template name an image on each pool named in req
// (operator keys). It merges: images already set for other pools stay.
func (c *Client) SetTemplate(ctx context.Context, name string, req api.PutTemplateRequest) (api.Template, error) {
	var out api.Template
	return out, c.Do(ctx, http.MethodPut, "/v1/admin/templates/"+url.PathEscape(name), req, &out)
}

// RemoveTemplateImage stops offering a template on one pool. The server
// refuses to remove a template's last image; delete the template instead.
func (c *Client) RemoveTemplateImage(ctx context.Context, name, pool string) (api.Template, error) {
	var out api.Template
	return out, c.Do(ctx, http.MethodDelete, "/v1/admin/templates/"+url.PathEscape(name)+"/images/"+url.PathEscape(pool), nil, &out)
}

// DeleteTemplate removes a template set through the API. A request that
// names it afterwards has the name passed to the backend as given.
func (c *Client) DeleteTemplate(ctx context.Context, name string) error {
	return c.Do(ctx, http.MethodDelete, "/v1/admin/templates/"+url.PathEscape(name), nil, nil)
}

// UsePool sends new sandboxes to a pool, draining the others.
func (c *Client) UsePool(ctx context.Context, name string, approveExternal bool) (api.UsePoolResponse, error) {
	var out api.UsePoolResponse
	return out, c.Do(ctx, http.MethodPost, "/v1/admin/pools/"+url.PathEscape(name)+"/use", api.UsePoolRequest{ApproveExternal: approveExternal}, &out)
}
