package server

import (
	"net/http"
	"strconv"

	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
)

func (s *Server) localPort(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	port, err := strconv.Atoi(r.PathValue("port"))
	if err != nil || port < 1 || port > 65535 {
		return api.Errorf(api.CodeInvalidRequest, "port must be 1-65535")
	}
	rec, backend, err := s.running(r, p, auth.ScopeSandboxesExec)
	if err != nil {
		return err
	}
	forward, ok := backend.(adapter.LocalPortProxy)
	if !ok || !s.Pools.Supports(r.Context(), rec.Pool, adapter.FeatureLocalPorts) {
		return api.Errorf(api.CodeUnsupportedOperation, "pool %s does not support local port forwarding", rec.Pool)
	}
	proxy, err := forward.LocalPort(r.Context(), rec.BackendRef, port)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.PathValue("rest") == "" && r.URL.Path[len(r.URL.Path)-1] != '/' {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	r.URL.Path, r.URL.RawPath = "/"+r.PathValue("rest"), ""
	proxy.ServeHTTP(w, r)
	return nil
}
