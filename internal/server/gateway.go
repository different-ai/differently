package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/internal/gateway"
	"github.com/different-ai/differently/internal/id"
	"github.com/different-ai/differently/internal/store"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
)

var routeLabel = regexp.MustCompile("^([0-9a-hjkmnp-tv-z]{26})-([1-9][0-9]{0,4})$")
var signedPortPath = regexp.MustCompile("^/[-a-zA-Z0-9_]+/[1-9][0-9]{0,4}/[a-z0-9]{1,13}/[0-9a-f]{8}[0-9a-z]/?$")

func (s *Server) gatewayEnabled() bool {
	return gateway.ValidDomain(s.gatewayDomain) && len(s.gatewayCredential) >= 32 &&
		!strings.HasPrefix(s.gatewayCredential, auth.TokenPrefix) && strings.TrimSpace(s.gatewayCredential) == s.gatewayCredential
}

func routeToken(label string, route store.PortRoute) string {
	mac := hmac.New(sha256.New, []byte(route.Secret))
	fmt.Fprint(mac, label)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func activePortSandbox(rec store.SandboxRecord, now time.Time) bool {
	return rec.Status == api.StatusRunning && rec.BackendRef != "" &&
		(rec.ExpiresAt == nil || now.Before(*rec.ExpiresAt))
}

func signedPortPool(pool api.Pool) bool {
	return pool.Adapter == "opensandbox" && pool.Config["ports"] == "signed"
}

// Only signed OpenSandbox ingress addresses have the path and access
// semantics supported by this gateway. Native exposure remains independent.
func (s *Server) signedPortEndpoint(ctx context.Context, rec store.SandboxRecord, pe adapter.PortExposer, port int) (string, error) {
	pool, err := s.Store.GetPool(ctx, rec.Pool)
	if err != nil {
		return "", err
	}
	if !signedPortPool(pool) {
		return "", api.Errorf(api.CodeUnsupportedOperation, "gateway mode requires a signed OpenSandbox ingress; use native mode for this pool")
	}
	raw, err := pe.ExposePort(ctx, rec.BackendRef, port)
	if err != nil {
		return "", api.Errorf(api.CodeProviderUnavailable, "could not obtain a signed ingress endpoint")
	}
	u, err := url.Parse(raw)
	prefix := "/" + rec.BackendRef + "/" + strconv.Itoa(port) + "/"
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawPath != "" ||
		(u.Scheme != "http" && u.Scheme != "https") || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery ||
		!signedPortPath.MatchString(u.Path) || !strings.HasPrefix(u.Path, prefix) {
		return "", api.Errorf(api.CodeProviderUnavailable, "provider returned an incompatible signed ingress endpoint")
	}
	return u.String(), nil
}

func (s *Server) grantPortRoute(ctx context.Context, rec store.SandboxRecord, pe adapter.PortExposer, req api.PortRequest) (api.PortURL, error) {
	if !s.gatewayEnabled() {
		return api.PortURL{}, api.Errorf(api.CodeUnsupportedOperation, "sandbox gateway configuration is incomplete")
	}
	label := strings.TrimPrefix(rec.ID, "sbx_") + "-" + strconv.Itoa(req.Port)
	if !routeLabel.MatchString(label) {
		return api.PortURL{}, api.Errorf(api.CodeInvalidState, "sandbox ID cannot be used in a gateway hostname")
	}
	if _, err := s.signedPortEndpoint(ctx, rec, pe, req.Port); err != nil {
		return api.PortURL{}, err
	}
	ttl := req.TTLSeconds
	if ttl == 0 {
		ttl = 900
	}
	updated, err := s.Store.UpdateSandbox(ctx, rec.ID, func(current *store.SandboxRecord) error {
		now := s.now()
		if !activePortSandbox(*current, now) || current.Pool != rec.Pool || current.BackendRef != rec.BackendRef {
			return api.Errorf(api.CodeInvalidState, "sandbox changed during port exposure")
		}
		if now.Before(current.PortRoutes[req.Port].ExpiresAt) {
			return nil
		}
		expiry := now.Add(time.Duration(ttl) * time.Second)
		if current.ExpiresAt != nil && current.ExpiresAt.Before(expiry) {
			expiry = *current.ExpiresAt
		}
		if current.PortRoutes == nil {
			current.PortRoutes = make(map[int]store.PortRoute)
		}
		current.PortRoutes[req.Port] = store.PortRoute{Secret: id.Secret(52), ExpiresAt: expiry}
		return nil
	})
	if err != nil {
		return api.PortURL{}, err
	}
	route := updated.PortRoutes[req.Port]
	return api.PortURL{
		Port: req.Port, Mode: "gateway", Pool: rec.Pool, ExpiresAt: &route.ExpiresAt,
		URL: "https://" + label + "." + s.gatewayDomain + "/?__dly_access=" + routeToken(label, route),
	}, nil
}

func (s *Server) revokePortRoute(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	if err := p.Require(auth.ScopeSandboxesWrite); err != nil {
		return err
	}
	rec, err := s.loadSandbox(r, p)
	if err != nil {
		return err
	}
	port, err := strconv.Atoi(r.PathValue("port"))
	if err != nil || port < 1 || port > 65535 {
		return api.Errorf(api.CodeInvalidRequest, "port must be 1-65535")
	}
	if _, err := s.Store.UpdateSandbox(r.Context(), rec.ID, func(current *store.SandboxRecord) error {
		delete(current.PortRoutes, port)
		return nil
	}); err != nil {
		return err
	}
	s.audit(r, p, "sandbox.port_revoke", rec.ID, rec.OrgID, rec.ProjectID, map[string]string{"port": strconv.Itoa(port)})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) resolvePortRoute(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.gatewayEnabled() || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.gatewayCredential)) != 1 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var req struct {
		Host  string `json:"host"`
		Token string `json:"token"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, r, err)
		return
	}
	label, found := strings.CutSuffix(req.Host, "."+s.gatewayDomain)
	match := routeLabel.FindStringSubmatch(label)
	if !found || match == nil || len(req.Token) != 43 {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	port, _ := strconv.Atoi(match[2])
	ctx := r.Context()
	rec, err := s.Store.GetSandbox(ctx, "sbx_"+match[1])
	route := rec.PortRoutes[port]
	now := s.now()
	if err != nil || !activePortSandbox(rec, now) || !now.Before(route.ExpiresAt) ||
		s.workspaceAccess(ctx, rec) != nil ||
		!hmac.Equal([]byte(req.Token), []byte(routeToken(label, route))) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	a, err := s.Pools.Adapter(rec.Pool)
	pe, ok := a.(adapter.PortExposer)
	if err != nil || !ok || !s.Pools.Supports(ctx, rec.Pool, adapter.FeaturePorts) {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	endpoint, err := s.signedPortEndpoint(ctx, rec, pe, port)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	s.touch(ctx, rec)
	expiry := route.ExpiresAt
	if rec.ExpiresAt != nil && rec.ExpiresAt.Before(expiry) {
		expiry = *rec.ExpiresAt
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"upstream": endpoint, "pool": rec.Pool, "expiresAt": expiry,
	})
}
