package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/edge"
)

// Tests replace only HTTP transport; serialization, credentials, status,
// retries and the stack deployment path all run as they do in the CLI.
var edgeTransport http.RoundTripper

type stackEdge struct {
	resource *edge.Resource // nil for an operator-supplied endpoint
	status   edge.Status
}

func (w *stackWork) readEdges(ctx context.Context, installation, root string) ([]string, error) {
	var lines []string
	for _, n := range w.dep.Needs {
		if !chart.IsEdgeNeed(n.Type) || n.How == chart.Unused {
			continue
		}
		var e stackEdge
		if n.How == chart.Existing {
			c, err := existingConnection(n)
			if err != nil {
				return nil, err
			}
			e.status.URL = c.URL
		} else {
			scope := edge.Scope{Installation: installation, Context: w.kube, Namespace: w.dep.Namespace, Stack: w.name, Need: n.Name}
			r, err := edge.New(edgeTransport, scope, root, n, readCredential)
			if err != nil {
				return nil, fmt.Errorf("needs.%s: %w", n.Name, err)
			}
			e.resource = r
			if e.status, err = r.Reconcile(ctx, false); err != nil {
				return nil, fmt.Errorf("needs.%s: %w", n.Name, err)
			}
			if e.status.Change != "" {
				lines = append(lines, fmt.Sprintf("needs.%s: %s: %s", n.Name, e.status.Target, e.status.Change))
			}
		}
		if w.edges == nil {
			w.edges = map[string]stackEdge{}
		}
		w.edges[n.Name] = e
	}
	return lines, nil
}

func (w *stackWork) applyEdge(ctx context.Context, n chart.NeedUse, say func(string, ...any)) (chart.Connection, error) {
	e := w.edges[n.Name]
	say("Checking needs.%s: %s", n.Name, e.status.Target)
	st, err := e.resource.Reconcile(ctx, true)
	if err != nil {
		return chart.Connection{}, fmt.Errorf("needs.%s: %s: %w", n.Name, e.status.Target, err)
	}
	say("needs.%s ready at %s", n.Name, st.URL)
	return chart.Connection{URL: st.URL}, nil
}

func edgeEndpoint(raw string) (chart.Connection, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return chart.Connection{}, fmt.Errorf("expected an HTTP endpoint without credentials, query or fragment")
	}
	return chart.Connection{URL: u.String()}, nil
}
