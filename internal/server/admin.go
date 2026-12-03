package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/audit"
	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/id"
	"github.com/different-ai/differently/internal/scheduler"
	"github.com/different-ai/differently/internal/store"
	"github.com/different-ai/differently/internal/version"
	"github.com/different-ai/differently/pkg/api"
)

func (s *Server) adminRoutes(authed func(string, handlerFunc)) {
	admin := func(pattern string, h handlerFunc) {
		authed(pattern, func(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
			if !p.Operator() {
				return api.Errorf(api.CodePermissionDenied, "operator (admin) key required")
			}
			return h(w, r, p)
		})
	}
	admin("GET /v1/admin/organizations", s.listOrgs)
	admin("POST /v1/admin/organizations", s.createOrg)
	admin("GET /v1/admin/organizations/{id}", s.getOrg)
	admin("PATCH /v1/admin/organizations/{id}", s.updateOrg)
	admin("POST /v1/admin/organizations/{id}/suspend", s.suspendOrg(true))
	admin("POST /v1/admin/organizations/{id}/resume", s.suspendOrg(false))
	admin("PATCH /v1/admin/projects/{id}", s.updateProjectQuota)
	admin("GET /v1/admin/pools", s.listPools)
	admin("GET /v1/admin/demos", func(w http.ResponseWriter, _ *http.Request, _ auth.Principal) error {
		catalog := api.DemoCatalog{DemoConfig: api.DemoConfig{Version: 1, Demos: []api.Demo{}}, BrowserGateway: s.gatewayEnabled()}
		if s.Config.DemoGallery != nil {
			catalog.DemoConfig = *s.Config.DemoGallery
		}
		if catalog.Demos == nil {
			catalog.Demos = []api.Demo{}
		}
		writeJSON(w, http.StatusOK, catalog)
		return nil
	})
	admin("POST /v1/admin/pools", s.createPool)
	admin("GET /v1/admin/pools/{name}", s.getPool)
	admin("PATCH /v1/admin/pools/{name}", s.updatePool)
	admin("DELETE /v1/admin/pools/{name}", s.deletePool)
	admin("POST /v1/admin/pools/{name}/drain", s.drainPool(true))
	admin("POST /v1/admin/pools/{name}/undrain", s.drainPool(false))
	admin("POST /v1/admin/pools/{name}/use", s.usePool)
	admin("POST /v1/admin/sandboxes/{id}/terminate", s.forceTerminate)
	admin("GET /v1/admin/trust-report", s.trustReport)
	admin("GET /v1/admin/audit/verify", s.verifyAudit)
	s.registerSecrets(admin)
	s.registerStacks(admin)
	s.registerTemplates(admin)
	admin("POST /v1/admin/reconcile", func(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
		if err := s.Scheduler.ManualReconcile(r.Context()); err != nil {
			return err
		}
		s.audit(r, p, "admin.reconcile", "installation", "", "", nil)
		writeJSON(w, 200, map[string]bool{"ok": true})
		return nil
	})
}

func (s *Server) listOrgs(w http.ResponseWriter, r *http.Request, _ auth.Principal) error {
	list, err := s.Store.ListOrgs(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.List[api.Organization]{Items: append([]api.Organization{}, list...)})
	return nil
}

func (s *Server) createOrg(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req struct {
		Name           string     `json:"name"`
		Quota          *api.Quota `json:"quota,omitempty"`
		DefaultProject string     `json:"defaultProject,omitempty"`
	}
	if err := decode(r, &req); err != nil {
		return err
	}
	if strings.TrimSpace(req.Name) == "" {
		return api.Errorf(api.CodeInvalidRequest, "name is required")
	}
	org := api.Organization{ID: id.New("org"), Name: req.Name, Quota: s.Config.Defaults.OrgQuota, CreatedAt: s.now()}
	if req.Quota != nil {
		org.Quota = *req.Quota
	}
	if org.Quota.MaxStorageBytes != 0 {
		return api.Errorf(api.CodeInvalidRequest, "set maxStorageBytes on the project")
	}
	if err := s.Store.CreateOrg(r.Context(), org); err != nil {
		return err
	}
	s.audit(r, p, "org.create", org.ID, org.ID, "", map[string]string{"name": org.Name})
	resp := map[string]any{"organization": org}
	if req.DefaultProject != "" {
		proj := api.Project{ID: id.New("prj"), OrgID: org.ID, Name: req.DefaultProject, Quota: s.Config.Defaults.ProjectQuota, CreatedAt: s.now()}
		if err := s.Store.CreateProject(r.Context(), proj); err != nil {
			return err
		}
		s.audit(r, p, "project.create", proj.ID, org.ID, proj.ID, map[string]string{"name": proj.Name})
		resp["project"] = proj
	}
	writeJSON(w, http.StatusCreated, resp)
	return nil
}

func (s *Server) getOrg(w http.ResponseWriter, r *http.Request, _ auth.Principal) error {
	org, err := s.Store.GetOrg(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, org)
	return nil
}

func (s *Server) updateOrg(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req struct {
		Name  string     `json:"name,omitempty"`
		Quota *api.Quota `json:"quota,omitempty"`
	}
	if err := decode(r, &req); err != nil {
		return err
	}
	if req.Quota != nil && req.Quota.MaxStorageBytes != 0 {
		return api.Errorf(api.CodeInvalidRequest, "set maxStorageBytes on the project")
	}
	org, err := s.Store.UpdateOrg(r.Context(), r.PathValue("id"), func(o *api.Organization) error {
		if req.Name != "" {
			o.Name = req.Name
		}
		if req.Quota != nil {
			o.Quota = *req.Quota
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.audit(r, p, "org.update", org.ID, org.ID, "", nil)
	writeJSON(w, 200, org)
	return nil
}

// suspendOrg blocks new work for a tenant. With terminate=true in the body,
// its running sandboxes are terminated too.
func (s *Server) suspendOrg(suspend bool) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
		var req struct {
			Terminate bool   `json:"terminate,omitempty"`
			Reason    string `json:"reason,omitempty"`
		}
		if err := decode(r, &req); err != nil {
			return err
		}
		org, err := s.Store.UpdateOrg(r.Context(), r.PathValue("id"), func(o *api.Organization) error { o.Suspended = suspend; return nil })
		if err != nil {
			return err
		}
		terminated := 0
		if suspend && req.Terminate {
			recs, _ := s.Store.ListSandboxes(r.Context(), store.SandboxFilter{OrgID: org.ID})
			for _, rec := range recs {
				if !rec.Status.Terminal() {
					if _, err := s.markTerminating(r.Context(), rec.ID, "organization suspended: "+req.Reason); err == nil {
						terminated++
					}
				}
			}
		}
		action := "org.resume"
		if suspend {
			action = "org.suspend"
		}
		s.audit(r, p, action, org.ID, org.ID, "", map[string]string{"reason": req.Reason, "terminated": itoa64(int64(terminated))})
		writeJSON(w, 200, map[string]any{"organization": org, "terminated": terminated})
		return nil
	}
}

func (s *Server) updateProjectQuota(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req struct {
		Quota api.Quota `json:"quota"`
	}
	if err := decode(r, &req); err != nil {
		return err
	}
	if req.Quota.MaxStorageBytes < 0 {
		return api.Errorf(api.CodeInvalidRequest, "project maxStorageBytes must be nonnegative")
	}
	proj, err := s.Store.UpdateProject(r.Context(), r.PathValue("id"), func(pr *api.Project) error { pr.Quota = req.Quota; return nil })
	if err != nil {
		return err
	}
	s.audit(r, p, "project.quota_update", proj.ID, proj.OrgID, proj.ID, nil)
	writeJSON(w, 200, proj)
	return nil
}

func (s *Server) decoratedPools(r *http.Request) ([]api.Pool, error) {
	list, err := s.Store.ListPools(r.Context())
	if err != nil {
		return nil, err
	}
	active, err := s.Store.PoolActive(r.Context())
	if err != nil {
		return nil, err
	}
	for i := range list {
		s.Pools.Decorate(&list[i], active[list[i].Name])
		s.decorateSpend(r, &list[i])
	}
	return list, nil
}

// decorateSpend reports this month's estimated spend on a pool with a budget.
func (s *Server) decorateSpend(r *http.Request, p *api.Pool) {
	if p.Budget == nil || p.Budget.Monthly <= 0 {
		return
	}
	spend, err := s.Scheduler.MonthSpend(r.Context())
	if err != nil {
		return // placement holds the pool; the report just has no figure
	}
	p.Spend = &api.PoolSpend{Month: s.now().UTC().Format("2006-01"), Estimated: spend[p.Name], BudgetReached: p.BudgetReached(spend[p.Name])}
}

func (s *Server) listPools(w http.ResponseWriter, r *http.Request, _ auth.Principal) error {
	list, err := s.decoratedPools(r)
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.List[api.Pool]{Items: append([]api.Pool{}, list...)})
	return nil
}

func (s *Server) getPool(w http.ResponseWriter, r *http.Request, _ auth.Principal) error {
	pool, err := s.Store.GetPool(r.Context(), r.PathValue("name"))
	if err != nil {
		return err
	}
	active, _ := s.Store.PoolActive(r.Context())
	s.Pools.Decorate(&pool, active[pool.Name])
	s.decorateSpend(r, &pool)
	writeJSON(w, 200, pool)
	return nil
}

// createPool registers a pool at runtime. Credentials are references to
// environment variables or mounted files on the server, never values, so
// secrets stay in the operator's secret store and out of the database.
func (s *Server) createPool(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var pc config.PoolConfig
	if err := decode(r, &pc); err != nil {
		return err
	}
	if _, err := s.Store.GetPool(r.Context(), pc.Name); err == nil {
		return api.Errorf(api.CodeConflict, "pool %s exists", pc.Name)
	}
	cfg := s.Config
	cfg.Pools = []config.PoolConfig{pc}
	cfg.Policy.ExternalPools = nil
	parsed, err := validatePool(cfg)
	if err != nil {
		return err
	}
	pool := parsed.ToPool()
	pool.Source = "api"
	pool.Attestations = recordAttestations(pool.Attestations, nil, p.Actor(), s.now())
	if err := s.checkPoolCredential(r.Context(), pool.CredentialRef); err != nil {
		return err
	}
	if err := s.Store.UpsertPool(r.Context(), pool); err != nil {
		return err
	}
	if err := s.SyncPools(r.Context()); err != nil {
		return err
	}
	details := map[string]string{"adapter": pool.Adapter, "trust": pool.Trust, "credentialRef": pool.CredentialRef}
	if len(pool.Attestations) > 0 {
		details["attestations"] = attestationNames(pool.Attestations)
	}
	s.audit(r, p, "pool.create", pool.Name, "", "", details)
	writeJSON(w, http.StatusCreated, pool)
	return nil
}

// recordAttestations stamps who declared each attestation and when. An entry
// whose evidence and expiry match the stored one keeps its original record,
// so re-sending the same set does not rewrite its history.
func recordAttestations(next, old map[string]api.Attestation, actor string, now time.Time) map[string]api.Attestation {
	if len(next) == 0 {
		return nil
	}
	out := make(map[string]api.Attestation, len(next))
	for name, a := range next {
		prev, had := old[name]
		same := had && prev.Evidence == a.Evidence &&
			((prev.ValidUntil == nil && a.ValidUntil == nil) || (prev.ValidUntil != nil && a.ValidUntil != nil && prev.ValidUntil.Equal(*a.ValidUntil)))
		if same {
			out[name] = prev
			continue
		}
		at := now
		a.RecordedBy, a.RecordedAt = actor, &at
		out[name] = a
	}
	return out
}

// attestationNames lists attestation names for an audit event.
func attestationNames(m map[string]api.Attestation) string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	slices.Sort(names)
	return strings.Join(names, ",")
}

func validatePool(cfg config.Config) (config.PoolConfig, error) {
	b, _ := jsonMarshal(cfg)
	parsed, err := config.Parse(b)
	if err != nil {
		return config.PoolConfig{}, api.Errorf(api.CodeInvalidRequest, "%v", err)
	}
	return parsed.Pools[0], nil
}

func (s *Server) updatePool(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req struct {
		Enabled        *bool          `json:"enabled,omitempty"`
		MaxConcurrency *int           `json:"maxConcurrency,omitempty"`
		CostModel      *api.CostModel `json:"costModel,omitempty"`
		Region         *string        `json:"region,omitempty"`
		// Preemption replaces the pool's preemption policy ({"mode":"off"}
		// turns it off).
		Preemption *api.Preemption `json:"preemption,omitempty"`
		// CredentialRef moves an API-registered pool to another credential,
		// for example from env:NAME to a stored secret:name.
		CredentialRef *string `json:"credentialRef,omitempty"`
		// Attestations replaces the whole set the pool holds ({} clears it).
		Attestations *map[string]api.Attestation `json:"attestations,omitempty"`
		// Budget sets the pool's monthly budget ({"monthly": 0} removes it).
		Budget *api.Budget `json:"budget,omitempty"`
	}
	if err := decode(r, &req); err != nil {
		return err
	}
	pool, err := s.Store.GetPool(r.Context(), r.PathValue("name"))
	if err != nil {
		return err
	}
	if req.CredentialRef != nil {
		ref := *req.CredentialRef
		switch {
		case pool.Source == "config":
			return api.Errorf(api.CodeConflict, "pool %s is declared in the config file; change its credentials there", pool.Name)
		case config.ParseCredentialRef(ref).String() != ref:
			return api.Errorf(api.CodeInvalidRequest, "credentialRef must be env:NAME, file:/path or secret:name")
		}
		if err := s.checkPoolCredential(r.Context(), ref); err != nil {
			return err
		}
		pool.CredentialRef = ref
	}
	if req.Enabled != nil {
		pool.Enabled = *req.Enabled
	}
	if req.MaxConcurrency != nil {
		pool.MaxConcurrency = *req.MaxConcurrency
	}
	if req.CostModel != nil {
		pool.CostModel = *req.CostModel
	}
	if req.Region != nil {
		pool.Region = *req.Region
	}
	if req.Preemption != nil {
		if err := config.ValidatePreemption(req.Preemption); err != nil {
			return api.Errorf(api.CodeInvalidRequest, "%v", err)
		}
		pool.Preemption = req.Preemption
	}
	if req.Attestations != nil {
		// A config-declared pool is rewritten from the file at every start,
		// so a change made here would silently disappear.
		if pool.Source == "config" {
			return api.Errorf(api.CodeConflict, "pool %s is declared in the config file; change its attestations there", pool.Name)
		}
		if err := config.ValidateAttestations(*req.Attestations); err != nil {
			return api.Errorf(api.CodeInvalidRequest, "%v", err)
		}
		pool.Attestations = recordAttestations(*req.Attestations, pool.Attestations, p.Actor(), s.now())
	}
	if req.Budget != nil {
		if pool.Source == "config" {
			return api.Errorf(api.CodeConflict, "pool %s is declared in the config file; change its budget there", pool.Name)
		}
		pool.Budget = req.Budget
		if pool.Budget.Monthly == 0 {
			pool.Budget = nil
		}
	}
	// Checked after every change: dropping the prices under a budget would
	// leave a budget that can never be reached.
	if err := config.ValidateBudget(pool.Budget, pool.CostModel); err != nil {
		return api.Errorf(api.CodeInvalidRequest, "%v", err)
	}
	if err := s.Store.UpsertPool(r.Context(), pool); err != nil {
		return err
	}
	_ = s.SyncPools(r.Context())
	var details map[string]string
	if req.CredentialRef != nil {
		details = map[string]string{"credentialRef": pool.CredentialRef}
	}
	if req.Attestations != nil {
		if details == nil {
			details = map[string]string{}
		}
		details["attestations"] = attestationNames(pool.Attestations)
	}
	if req.Budget != nil {
		if details == nil {
			details = map[string]string{}
		}
		details["budgetMonthly"] = "none"
		if pool.Budget != nil {
			details["budgetMonthly"] = strconv.FormatFloat(pool.Budget.Monthly, 'f', -1, 64)
		}
	}
	s.audit(r, p, "pool.update", pool.Name, "", "", details)
	writeJSON(w, 200, pool)
	return nil
}

func (s *Server) deletePool(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	name := r.PathValue("name")
	if slices.ContainsFunc(s.Config.Pools, func(pc config.PoolConfig) bool { return pc.Name == name }) {
		return api.Errorf(api.CodeConflict, "pool %s is declared in the config file; remove it there", name)
	}
	// Templates set through the API name pools. One that can run only here
	// keeps the pool: without the pool it would run nowhere, and without its
	// entry it would run everywhere.
	exists, err := s.poolNames(r.Context())
	if err != nil {
		return err
	}
	bound, named, err := s.templatesBoundTo(r.Context(), name, exists)
	if err != nil {
		return err
	}
	if exists[name] && len(bound) > 0 {
		return api.Errorf(api.CodeConflict, "pool %s is the only pool that can run template %s; remove the template (DELETE /v1/admin/templates/{name}) or give it an image on another pool first", name, strings.Join(bound, ", ")).With("templates", strings.Join(bound, ","))
	}
	if err := s.Store.DeletePool(r.Context(), name); err != nil {
		return err
	}
	_ = s.SyncPools(r.Context())
	s.forgetPool(r, p, name, named)
	s.audit(r, p, "pool.delete", name, "", "", nil)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// drainPool stops new placements on a pool; running sandboxes continue.
func (s *Server) drainPool(drain bool) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
		pool, err := s.Store.GetPool(r.Context(), r.PathValue("name"))
		if err != nil {
			return err
		}
		pool.Draining = drain
		if err := s.Store.UpsertPool(r.Context(), pool); err != nil {
			return err
		}
		_ = s.SyncPools(r.Context())
		action := "pool.undrain"
		if drain {
			action = "pool.drain"
		}
		s.audit(r, p, action, pool.Name, "", "", nil)
		writeJSON(w, 200, pool)
		return nil
	}
}

// usePool switches where new sandboxes go: it undrains the pool and drains
// every other one. Running sandboxes stay where they are. An external pool
// must already be approved by the global policy, or be approved here
// explicitly; private-only work still never leaves private pools.
func (s *Server) usePool(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req api.UsePoolRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	ctx := r.Context()
	target, err := s.Store.GetPool(ctx, r.PathValue("name"))
	if err != nil {
		return err
	}
	if !target.Enabled {
		return api.Errorf(api.CodeInvalidState, "pool %s is disabled; enable it first", target.Name)
	}
	out := api.UsePoolResponse{Drained: []string{}}
	if target.Trust != api.TrustPrivate {
		global := s.Config.Policy
		if stored, ok, err := s.Store.GetPolicy(ctx, "global"); err != nil {
			return err
		} else if ok {
			global = stored
		}
		approved := global.External != api.ExternalNever && global.External != "" && slices.Contains(global.ExternalPools, target.Name)
		switch {
		case !approved && !req.ApproveExternal:
			return api.Errorf(api.CodeInvalidState, "pool %s is external and the global policy does not approve it; pass approveExternal to approve it", target.Name).With("pool", target.Name)
		case !approved:
			if global.External == api.ExternalNever || global.External == "" {
				global.External = api.ExternalOverflow
			}
			if !slices.Contains(global.ExternalPools, target.Name) {
				global.ExternalPools = append(global.ExternalPools, target.Name)
			}
			global.Scope, global.UpdatedAt, global.UpdatedBy = "global", s.now(), p.Actor()
			if err := s.Store.PutPolicy(ctx, global); err != nil {
				return err
			}
			s.audit(r, p, "policy.update", "global", "", "", map[string]string{"approvedExternalPool": target.Name})
			out.Policy = &global
		}
	}
	pools, err := s.Store.ListPools(ctx)
	if err != nil {
		return err
	}
	for _, pool := range pools {
		want := pool.Name != target.Name
		if pool.Draining == want || (want && !pool.Enabled) {
			continue
		}
		pool.Draining = want
		if err := s.Store.UpsertPool(ctx, pool); err != nil {
			return err
		}
		if want {
			out.Drained = append(out.Drained, pool.Name)
		} else {
			target = pool
		}
	}
	_ = s.SyncPools(ctx)
	s.audit(r, p, "pool.use", target.Name, "", "", map[string]string{"drained": strings.Join(out.Drained, ",")})
	out.Pool = target
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) forceTerminate(w http.ResponseWriter, r *http.Request, p auth.Principal) error {
	var req struct {
		Reason      string `json:"reason"`
		SkipBackend bool   `json:"skipBackend,omitempty"`
	}
	if err := decode(r, &req); err != nil {
		return err
	}
	rec, err := s.Store.GetSandbox(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if req.SkipBackend {
		return s.completeTermination(w, r, p, rec, strings.TrimSpace(req.Reason))
	}
	out, err := s.markTerminating(r.Context(), rec.ID, "terminated by operator: "+req.Reason)
	if err != nil {
		return err
	}
	s.audit(r, p, "admin.sandbox_terminate", rec.ID, rec.OrgID, rec.ProjectID, map[string]string{"reason": req.Reason})
	writeJSON(w, http.StatusAccepted, out.Sandbox)
	return nil
}

// completeTermination records the operator's decision before releasing quota.
// A backend that later returns is still subject to normal orphan reconciliation.
func (s *Server) completeTermination(w http.ResponseWriter, r *http.Request, p auth.Principal, rec store.SandboxRecord, reason string) error {
	if reason == "" {
		return api.Errorf(api.CodeInvalidRequest, "skipBackend requires a reason")
	}
	if rec.Status == api.StatusTerminated {
		writeJSON(w, http.StatusOK, rec.Sandbox)
		return nil
	}
	if rec.Status != api.StatusTerminating {
		return api.Errorf(api.CodeInvalidState, "sandbox must already be terminating")
	}
	ctx := r.Context()
	ev := api.AuditEvent{Actor: p.Actor(), Action: "admin.sandbox_abandon", OrgID: rec.OrgID, ProjectID: rec.ProjectID, Resource: rec.ID, RequestID: requestID(r), Details: map[string]string{"reason": reason, "pool": rec.Pool, "ref": rec.BackendRef}}
	if err := s.Audit.Require(ctx, ev); err != nil {
		return api.Errorf(api.CodeProviderUnavailable, "could not record the operator termination decision")
	}
	out, err := s.Store.UpdateSandbox(ctx, rec.ID, func(x *store.SandboxRecord) error {
		if x.Status == api.StatusTerminated {
			return nil
		}
		if x.Status != api.StatusTerminating || x.BackendRef != rec.BackendRef || x.Pool != rec.Pool {
			return api.Errorf(api.CodeConflict, "sandbox changed during termination")
		}
		now := s.now()
		scheduler.StopClock(x, now)
		x.Status, x.EndedAt, x.UpdatedAt = api.StatusTerminated, &now, now
		x.StatusReason = "operator completed termination without backend confirmation: " + reason
		return nil
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out.Sandbox)
	return nil
}

func (s *Server) verifyAudit(w http.ResponseWriter, r *http.Request, _ auth.Principal) error {
	events, err := s.Store.ListAudit(r.Context(), store.AuditFilter{})
	if err != nil {
		return err
	}
	writeJSON(w, 200, audit.Verify(events))
	return nil
}

// TrustReport is what an operator inspects to see where workloads can go,
// where they went and what Differently cannot prove.
type TrustReport struct {
	GeneratedAt     time.Time             `json:"generatedAt"`
	Installation    string                `json:"installation"`
	Version         string                `json:"version"`
	Telemetry       string                `json:"telemetry"`
	ControlPlane    map[string]string     `json:"controlPlane"`
	Pools           []TrustPool           `json:"pools"`
	GlobalPolicy    api.PlacementPolicy   `json:"globalPolicy"`
	ScopedPolicies  []api.PlacementPolicy `json:"scopedPolicies"`
	Classifications []api.Classification  `json:"classifications"`
	Placements      []api.UsageLine       `json:"placementsByPool"`
	ExternalRecent  []TrustPlacement      `json:"recentExternalPlacements"`
	AdminActions    []api.AuditEvent      `json:"recentAdminActions"`
	AuditChain      audit.VerifyResult    `json:"auditChain"`
	Limitations     []string              `json:"limitations"`
}

// TrustPool summarizes a pool's trust boundary.
type TrustPool struct {
	Name             string `json:"name"`
	Adapter          string `json:"adapter"`
	Trust            string `json:"trust"`
	Enabled          bool   `json:"enabled"`
	Draining         bool   `json:"draining"`
	Region           string `json:"region,omitempty"`
	Isolation        string `json:"isolation,omitempty"`
	Endpoint         string `json:"endpoint,omitempty"`
	CredentialRef    string `json:"credentialRef,omitempty"`
	ApprovedExternal bool   `json:"approvedForExternalPlacement"`
	Health           string `json:"health"`
	// Attestations are what the operator recorded for this pool, with the
	// evidence reference and expiry. They are declarations, not checks.
	Attestations map[string]api.Attestation `json:"attestations,omitempty"`
}

// TrustPlacement is one sandbox placed outside private pools.
type TrustPlacement struct {
	SandboxID      string    `json:"sandboxId"`
	OrgID          string    `json:"orgId"`
	Pool           string    `json:"pool"`
	Classification string    `json:"classification"`
	CreatedBy      string    `json:"createdBy"`
	PlacedAt       time.Time `json:"placedAt"`
	Reason         string    `json:"reason"`
}

// limitations are the residual risks Differently does not control, adjusted
// for how this installation is configured.
// shadowedPolicy says when a stored global policy hides a different one in
// the config file: the config file's is read only while none is stored, so
// a change to it (Helm's config.policy) would otherwise do nothing silently.
func shadowedPolicy(configured, stored api.PlacementPolicy) string {
	configured.Scope, configured.UpdatedAt, configured.UpdatedBy = "", time.Time{}, ""
	stored.Scope, stored.UpdatedAt, stored.UpdatedBy = "", time.Time{}, ""
	for _, p := range []*api.PlacementPolicy{&configured, &stored} {
		if p.Strategy == "" {
			p.Strategy = api.StrategyPrivateFirst
		}
		if p.External == "" {
			p.External = api.ExternalNever
		}
	}
	a, errA := json.Marshal(configured)
	b, errB := json.Marshal(stored)
	if errA != nil || errB != nil || bytes.Equal(a, b) {
		return ""
	}
	return "The global placement policy stored through the API (differently apply or the policy commands) is in force; the server's config file sets a different one (policy, or config.policy in the Helm values), which is not read while a stored one exists. Keep the policy in one place: change the stored one, or delete it (DELETE /v1/policies/global) to go back to the config file's."
}

func limitations(cfg config.Config) []string {
	out := []string{
		"Differently does not isolate sandboxes itself: isolation and network egress come from each pool's backend runtime (for example OpenSandbox's Docker, Kubernetes or Fast Sandbox runtime). Each pool's declared isolation is listed in this report and should be checked against the runtime you actually deployed.",
		"Whoever operates a backend (an OpenSandbox server and its hosts, a cloud provider, an external provider) can read the workloads it runs, including code, data and environment variables.",
		"Actions taken directly on a backend (its own API or console, kubectl, SSH to hosts) bypass Differently and are not in its audit log.",
		"The audit chain is tamper-evident, not tamper-proof: anyone with database write access can rewrite it. Export events (audit.file) to write-once storage to anchor it.",
		"Backend credentials (for example an OpenSandbox or Daytona API key) are held by the control plane as environment variables, mounted files, or values stored in its database sealed with its secrets key; anyone who can read its environment, or its database together with that key, can use them.",
		"Sandbox environment variables are stored unencrypted in the control-plane database; protect it with storage encryption and access controls.",
		"Exec commands are audited by program name unless audit.recordCommands is enabled; command arguments and outputs are not retained.",
		"Usage costs are estimates from configured cost models, not reconciled provider invoices.",
		"Pool attestations (for example soc2-type2 or hipaa-baa) are declarations an operator recorded, with an evidence reference and an optional expiry. Differently filters placement on them but does not verify a provider's certification, and an attestation says nothing about where a provider keeps backups, logs or telemetry.",
	}
	if !cfg.Audit.FailClosed {
		out = append(out, "Audit logging is fail-open: if an audit append fails the action still proceeds and the failure is only logged and counted (set audit.failClosed to refuse changes instead).")
	}
	if cfg.Metrics.Listen == "" {
		out = append(out, "/metrics is served without authentication on the API listener; set metrics.listen to move it to a separate port.")
	}
	return out
}

func (s *Server) trustReport(w http.ResponseWriter, r *http.Request, _ auth.Principal) error {
	ctx := r.Context()
	rep := TrustReport{
		GeneratedAt: s.now(), Installation: s.Installation, Version: version.Version,
		Telemetry:       "none: Differently has no telemetry or phone-home code paths",
		ControlPlane:    map[string]string{"store": s.Config.Store.Driver, "publicURL": s.Config.PublicURL, "auditMirror": s.Config.Audit.File, "dev": itoa64(map[bool]int64{true: 1}[s.Config.Dev])},
		Classifications: s.Config.Classifications, Limitations: limitations(s.Config),
	}
	rep.GlobalPolicy = s.Config.Policy
	policies, _ := s.Store.ListPolicies(ctx)
	for _, pol := range policies {
		if pol.Scope == "global" {
			rep.GlobalPolicy = pol
			if note := shadowedPolicy(s.Config.Policy, pol); note != "" {
				rep.Limitations = append(rep.Limitations, note)
			}
		} else {
			rep.ScopedPolicies = append(rep.ScopedPolicies, pol)
		}
	}
	pools, err := s.decoratedPools(r)
	if err != nil {
		return err
	}
	endpoints := s.Pools.Endpoints()
	for _, pl := range pools {
		isolation := ""
		if a, err := s.Pools.Adapter(pl.Name); err == nil {
			isolation = a.Info().Isolation
		}
		rep.Pools = append(rep.Pools, TrustPool{
			Isolation: isolation,
			Name:      pl.Name, Adapter: pl.Adapter, Trust: pl.Trust, Enabled: pl.Enabled, Draining: pl.Draining, Region: pl.Region,
			Endpoint: endpoints[pl.Name], CredentialRef: pl.CredentialRef, Health: pl.Health.Status,
			Attestations:     pl.Attestations,
			ApprovedExternal: pl.Trust == api.TrustExternal && rep.GlobalPolicy.External != api.ExternalNever && slices.Contains(rep.GlobalPolicy.ExternalPools, pl.Name),
		})
	}
	recs, _ := s.Store.ListSandboxes(ctx, store.SandboxFilter{})
	byPool := map[string]*api.UsageLine{}
	for _, rec := range recs {
		if rec.Pool == "" {
			continue
		}
		l, ok := byPool[rec.Pool]
		if !ok {
			l = &api.UsageLine{Key: rec.Pool}
			byPool[rec.Pool] = l
		}
		l.Sandboxes++
		l.RunSeconds += rec.RunSeconds
		if rec.Trust == api.TrustExternal && len(rep.ExternalRecent) < 50 {
			placed := rec.CreatedAt
			reason := ""
			if rec.Decision != nil {
				placed, reason = rec.Decision.EvaluatedAt, rec.Decision.Reason
			}
			rep.ExternalRecent = append(rep.ExternalRecent, TrustPlacement{SandboxID: rec.ID, OrgID: rec.OrgID, Pool: rec.Pool, Classification: rec.Classification, CreatedBy: rec.CreatedBy, PlacedAt: placed, Reason: reason})
		}
	}
	for _, l := range byPool {
		rep.Placements = append(rep.Placements, *l)
	}
	slices.SortFunc(rep.Placements, func(a, b api.UsageLine) int { return strings.Compare(a.Key, b.Key) })
	events, _ := s.Store.ListAudit(ctx, store.AuditFilter{})
	rep.AuditChain = audit.Verify(events)
	for i := len(events) - 1; i >= 0 && len(rep.AdminActions) < 50; i-- {
		ev := events[i]
		if strings.HasPrefix(ev.Action, "admin.") || strings.HasPrefix(ev.Action, "pool.") || strings.HasPrefix(ev.Action, "policy.") ||
			strings.HasPrefix(ev.Action, "org.") || strings.HasPrefix(ev.Action, "secret.") || strings.HasPrefix(ev.Action, "template.") || ev.Action == "key.create" || ev.Action == "key.revoke" || ev.Action == "key.rotate" {
			rep.AdminActions = append(rep.AdminActions, ev)
		}
	}
	writeJSON(w, 200, rep)
	return nil
}
