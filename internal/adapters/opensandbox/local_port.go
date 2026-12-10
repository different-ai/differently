package opensandbox

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/different-ai/differently/pkg/adapter"
)

// LocalPort keeps app traffic on the configured lifecycle API. The URL
// returned by endpoint discovery is never used as a proxy destination.
func (a *Adapter) LocalPort(ctx context.Context, ref string, port int) (http.Handler, error) {
	if !a.opts.UseServerProxy || a.opts.APIKey == "" {
		return nil, adapter.Unsupported(adapter.FeatureLocalPorts)
	}
	prefix := "/sandboxes/" + url.PathEscape(ref)
	path := fmt.Sprintf("%s/endpoints/%d?use_server_proxy=true", prefix, port)
	var response struct{ Headers map[string]string }
	if err := a.call(ctx, http.MethodGet, path, nil, &response); err != nil {
		return nil, err
	}
	target, err := url.Parse(a.c.BaseURL + fmt.Sprintf("%s/proxy/%d", prefix, port))
	if err != nil {
		return nil, err
	}
	headers := a.lifecycle()
	for _, header := range []string{"OPEN-SANDBOX-SECURE-ACCESS-TOKEN", "X-EXECD-ACCESS-TOKEN"} {
		for name, value := range response.Headers {
			if strings.EqualFold(name, header) {
				headers.Set(header, value)
			}
		}
	}
	return &httputil.ReverseProxy{
		Transport: a.c.HTTP.Transport,
		Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(target)
			for key := range req.Out.Header {
				lower := strings.ToLower(key)
				if lower == "authorization" || lower == "x-api-key" || lower == "cookie" ||
					strings.HasPrefix(lower, "open-sandbox-") || strings.HasPrefix(lower, "x-execd-") {
					req.Out.Header.Del(key)
				}
			}
			for key, values := range headers {
				req.Out.Header[key] = values
			}
		},
		ModifyResponse: func(res *http.Response) error {
			res.Header.Del("Set-Cookie")
			res.Header.Del(APIKeyHeader)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "Could not reach the sandbox port through OpenSandbox", http.StatusBadGateway)
		},
	}, nil
}

var _ adapter.LocalPortProxy = (*Adapter)(nil)
