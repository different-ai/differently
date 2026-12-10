// Package scheduler moves sandboxes through their lifecycle.
//
// One leader runs the loops (the postgres store elects it with an advisory
// lock); API replicas only write intent to the store. Each tick:
//
//  1. dispatch: queued sandboxes, in fair order, are placed by the policy
//     engine and atomically activated on a pool (re-checking tenant quota and
//     pool concurrency);
//  2. provision: activated sandboxes are created through their pool adapter,
//     using the sandbox ID as idempotency key so retries never double-create;
//  3. terminate: sandboxes marked terminating are deleted on the backend;
//  4. expire: sandboxes past their TTL are marked terminating.
//
// The reconciler separately compares each pool's instances with the store,
// deleting orphans, failing sandboxes whose instance vanished, and recovering
// provisioning that was interrupted by a crash.
package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/different-ai/differently/internal/auditlog"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/metrics"
	"github.com/different-ai/differently/internal/policy"
	"github.com/different-ai/differently/internal/pools"
	"github.com/different-ai/differently/internal/store"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
)

// RetryDelay is the wait before a sandbox is reconsidered for placement.
const RetryDelay = 2 * time.Second

// Scheduler runs dispatch, provisioning, termination and reconciliation.
type Scheduler struct {
	sweeping    atomic.Bool // an idle sweep is running
	refreshing  atomic.Bool // a pool probe pass is running
	reconciling atomic.Bool // a reconcile pass is running

	Store        store.Store
	Pools        *pools.Manager
	Config       config.Config
	Installation string
	Audit        *auditlog.Recorder
	Log          *slog.Logger
	Now          func() time.Time
	// ReconcileGrace is how long the reconciler leaves a sandbox alone after
	// it changed, so it never races a lifecycle operation.
	ReconcileGrace time.Duration
	// RefreshInterval is how often pools are probed; zero means 5 seconds.
	RefreshInterval time.Duration
	// SpendInterval is how long an estimate of the pools' spend this month is
	// reused before it is computed again; zero means 30 seconds.
	SpendInterval time.Duration

	spendMu sync.Mutex
	spend   map[string]float64
	spendAt time.Time

	wake chan struct{}
	mu   sync.Mutex
	// preempting counts victims still pausing, per pool.
	preempting map[string]int
	inflight   map[string]bool
	wg         sync.WaitGroup
}

// New returns a scheduler.
func New(st store.Store, pm *pools.Manager, cfg config.Config, installation string, rec *auditlog.Recorder, log *slog.Logger) *Scheduler {
	return &Scheduler{
		Store: st, Pools: pm, Config: cfg, Installation: installation, Audit: rec, Log: log,
		Now: func() time.Time { return time.Now().UTC() }, ReconcileGrace: 30 * time.Second,
		wake: make(chan struct{}, 1), inflight: map[string]bool{}, preempting: map[string]int{},
	}
}

// Wake asks the loop to run a tick soon.
func (s *Scheduler) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run loops until ctx ends.
//
// Only dispatch runs on the loop itself. Pool probes and the reconciler call
// backends, and one that does not answer holds its caller until a timeout (5 s
// per probe, 30 s per list), so they run beside the loop: an unreachable pool
// must not slow placement on the others.
func (s *Scheduler) Run(ctx context.Context) {
	every := s.RefreshInterval
	if every <= 0 {
		every = 5 * time.Second
	}
	tick := time.NewTicker(time.Duration(s.Config.Scheduler.IntervalMs) * time.Millisecond)
	refresh := time.NewTicker(every)
	reconcile := time.NewTicker(time.Duration(s.Config.Scheduler.ReconcileIntervalSecs) * time.Second)
	defer tick.Stop()
	defer refresh.Stop()
	defer reconcile.Stop()
	s.Pools.Refresh(ctx) // the first tick needs a view of every pool
	for {
		select {
		case <-ctx.Done():
			s.wg.Wait()
			return
		case <-refresh.C:
			if s.refreshing.CompareAndSwap(false, true) {
				go func() {
					defer s.refreshing.Store(false)
					s.Pools.Refresh(ctx)
				}()
			}
			continue
		case <-reconcile.C:
			if s.leader(ctx) && s.reconciling.CompareAndSwap(false, true) {
				go func() {
					s.Reconcile(ctx)
					s.reconciling.Store(false)
					// Stops can take seconds each, so the sweep does not hold
					// up the next reconcile pass either.
					if s.sweeping.CompareAndSwap(false, true) {
						defer s.sweeping.Store(false)
						s.SweepIdle(ctx)
						s.EnforceLifecycle(ctx)
					}
				}()
			}
			continue
		case <-tick.C:
		case <-s.wake:
		}
		if s.leader(ctx) {
			s.Tick(ctx)
		}
	}
}

func (s *Scheduler) leader(ctx context.Context) bool {
	ok, err := s.Store.TryLeader(ctx)
	if err != nil {
		s.Log.Warn("leader check failed", "err", err)
	}
	return ok
}

// Tick runs one dispatch/provision/terminate/expire pass.
func (s *Scheduler) Tick(ctx context.Context) {
	s.dispatch(ctx)
	s.startProvisioning(ctx)
	demand := s.resumeQueued(ctx)
	if demand == nil {
		demand = map[string]int{}
	}
	s.createDemand(ctx, demand)
	s.makeRoom(ctx, demand)
	s.terminate(ctx)
	s.expire(ctx)
	s.observeSlots(ctx)
}

// Drain waits for in-flight provisioning and termination.
func (s *Scheduler) Drain() { s.wg.Wait() }

// Policies returns the placement policies that apply to a tenant: global,
// then the organization's and the project's when they exist. A policy that
// cannot be read is an error, never an absent policy: placing with a scope
// left out could run work where that scope forbids it.
func (s *Scheduler) Policies(ctx context.Context, orgID, projectID string) ([]api.PlacementPolicy, error) {
	global := s.Config.Policy
	if p, ok, err := s.Store.GetPolicy(ctx, "global"); err != nil {
		return nil, fmt.Errorf("read placement policy global: %w", err)
	} else if ok {
		global = p
	}
	out := []api.PlacementPolicy{global}
	for _, scope := range []string{"org:" + orgID, "project:" + projectID} {
		p, ok, err := s.Store.GetPolicy(ctx, scope)
		if err != nil {
			return nil, fmt.Errorf("read placement policy %s: %w", scope, err)
		}
		if ok {
			out = append(out, p)
		}
	}
	return out, nil
}

// PlacementInput assembles the policy input for a sandbox. It fails rather
// than decide on a partial read of the policies, of the snapshot that pins
// the sandbox to a pool, or of the template that says which pools have an
// image for it.
func (s *Scheduler) PlacementInput(ctx context.Context, rec store.SandboxRecord, active map[string]int) (policy.Input, error) {
	policies, err := s.Policies(ctx, rec.OrgID, rec.ProjectID)
	if err != nil {
		return policy.Input{}, err
	}
	class, _ := s.Config.Classification(rec.Classification)
	in := policy.Input{
		Sandbox: rec.Sandbox, Policies: policies, Classification: class,
		Pools: s.Pools.Views(active), ExcludedPools: rec.ExcludedPools, Now: s.Now(), EgressCeiling: rec.EgressCeiling, StorageHomeRegion: rec.StorageHomeRegion,
	}
	s.applySpend(ctx, in.Pools)
	if rec.FromSnapshot != "" {
		snap, err := s.Store.GetSnapshot(ctx, rec.FromSnapshot)
		switch {
		case err == nil:
			in.PinnedPool = snap.Pool
		case !api.IsCode(err, api.CodeNotFound):
			return policy.Input{}, fmt.Errorf("read snapshot %s: %w", rec.FromSnapshot, err)
		}
	}
	t, ok, err := s.Template(ctx, rec.Template)
	if err != nil {
		return policy.Input{}, err
	}
	if ok {
		in.Template = &t
		for i := range in.Pools {
			p := &in.Pools[i]
			workspaceEnabled := s.Config.Workspaces != nil || s.Config.Storage != nil || rec.WorkspaceStorage
			relay := rec.WorkspaceStorage || s.Config.Storage != nil && rec.WorkspaceID == ""
			if s.Config.Workspaces != nil {
				relay = relay || slices.Contains(s.Config.Workspaces.RelayPools, p.Pool.Name)
			}
			if !workspaceEnabled || (!relay && policy.RuntimeFor(*p, nil).Egress.Mode == api.EgressNone) {
				continue
			}
			if allowed, _ := t.Offers(p.Pool.Name); allowed && p.Pool.Config["workspaceRestore"] != "false" &&
				p.Capabilities.Has(adapter.FeatureExec) && p.Capabilities.Has(adapter.FeatureFiles) &&
				!p.Capabilities.Has(adapter.FeatureWorkspaceRestore) {
				p.Capabilities.Features = append(slices.Clone(p.Capabilities.Features), adapter.FeatureWorkspaceRestore)
			}
		}
	}
	// A sandbox admitted or placed under a template does not fall back to
	// the plain name when the template is removed.
	in.TemplateRemoved = !ok && rec.TemplateDefined
	return in, nil
}

// applySpend fills in this month's estimated spend for pools with a budget.
// If it cannot be read, those pools are marked so placement holds them: a
// budget must never be passed because the numbers were unavailable.
func (s *Scheduler) applySpend(ctx context.Context, views []policy.PoolView) {
	budgeted := false
	for _, v := range views {
		budgeted = budgeted || (v.Pool.Budget != nil && v.Pool.Budget.Monthly > 0)
	}
	if !budgeted {
		return // no budgets: skip reading every sandbox record
	}
	spend, err := s.MonthSpend(ctx)
	if err != nil {
		s.Log.Warn("pool spend unavailable; budgeted pools take no new work", "err", err)
	}
	for i := range views {
		if b := views[i].Pool.Budget; b == nil || b.Monthly <= 0 {
			continue
		}
		if err != nil {
			views[i].SpendUnknown = true
			continue
		}
		views[i].Spent = spend[views[i].Pool.Name]
	}
}

// MonthSpend estimates what each pool has cost so far this calendar month
// (see store.MonthSpend). It reads every sandbox record, so the result is
// reused for SpendInterval.
func (s *Scheduler) MonthSpend(ctx context.Context) (map[string]float64, error) {
	ttl := s.SpendInterval
	if ttl == 0 {
		ttl = 30 * time.Second
	}
	now := s.Now()
	s.spendMu.Lock()
	defer s.spendMu.Unlock()
	// A new month starts from zero at once, whatever the cache holds.
	if s.spend != nil && now.Sub(s.spendAt) < ttl && !s.spendAt.Before(store.MonthStart(now)) {
		return s.spend, nil
	}
	recs, err := s.Store.ListSandboxes(ctx, store.SandboxFilter{})
	if err != nil {
		return nil, err
	}
	costs := map[string]api.CostModel{}
	for _, v := range s.Pools.Views(nil) {
		costs[v.Pool.Name] = v.Pool.CostModel
	}
	s.spend, s.spendAt = store.MonthSpend(recs, costs, now), now
	return s.spend, nil
}

func (s *Scheduler) dispatch(ctx context.Context) {
	now := s.Now()
	cands, err := s.Store.QueuedCandidates(ctx, now, 100)
	if err != nil || len(cands) == 0 {
		return
	}
	active, err := s.Store.PoolActive(ctx)
	if err != nil {
		return
	}
	orgs := map[string]api.Organization{}
	for _, rec := range cands {
		org, ok := orgs[rec.OrgID]
		if !ok {
			if org, err = s.Store.GetOrg(ctx, rec.OrgID); err != nil {
				continue
			}
			orgs[rec.OrgID] = org
		}
		if org.Suspended {
			s.wait(ctx, rec.ID, "organization suspended", nil)
			continue
		}
		project, err := s.Store.GetProject(ctx, rec.ProjectID)
		if err != nil {
			continue
		}
		in, err := s.PlacementInput(ctx, rec, active)
		if err != nil {
			// Fail closed: leave it queued until the policies and the
			// template can be read.
			s.Log.Warn("placement input unavailable; sandbox stays queued", "sandbox", rec.ID, "err", err)
			s.wait(ctx, rec.ID, "waiting: placement policy or template could not be read", nil)
			continue
		}
		if in.Template != nil && !rec.TemplateDefined {
			// Remember that a template governs this placement before acting
			// on it, so removing the template later cannot turn the sandbox
			// into one that boots the plain name.
			if _, err := s.Store.UpdateSandbox(ctx, rec.ID, func(r *store.SandboxRecord) error { r.TemplateDefined = true; return nil }); err != nil {
				s.Log.Warn("could not record the sandbox's template; it stays queued", "sandbox", rec.ID, "err", err)
				continue
			}
		}
		res := policy.Decide(in)
		if (res.Err != nil || len(res.Ranked) == 0) && len(in.ExcludedPools) > 0 {
			// Every other pool is out: retry the pools that failed before.
			in.ExcludedPools = nil
			res = policy.Decide(in)
		}
		if res.Err != nil {
			metrics.Placements.WithLabelValues("rejected", "").Inc()
			s.fail(ctx, rec.ID, res.Err.Message, res.Decision)
			continue
		}
		if len(res.Ranked) == 0 {
			if policy.QueueExpired(in) {
				s.fail(ctx, rec.ID, "queue timeout: no eligible pool had capacity in time", res.Decision)
				continue
			}
			metrics.Placements.WithLabelValues("waiting", "").Inc()
			s.wait(ctx, rec.ID, WaitReason(res.Decision), res.Decision)
			continue
		}
		s.activate(ctx, rec, res, org, project, active, policy.QueueExpired(in))
	}
}

func (s *Scheduler) activate(ctx context.Context, rec store.SandboxRecord, res policy.Result, org api.Organization, project api.Project, active map[string]int, queueExpired bool) {
	for _, name := range res.Ranked {
		// Ranking uses local health and capacity. Another replica may have
		// acknowledged a drain or disable since this pool view was refreshed.
		pool, err := s.Store.GetPool(ctx, name)
		if err != nil || pool.Draining || !pool.Enabled {
			continue
		}
		dec := *res.Decision
		dec.Pool, dec.Outcome = name, "placed"
		if selected, ok := res.Selections[name]; ok {
			dec.Selected = &selected
		}
		if name != res.Decision.Pool {
			dec.Reason = res.Decision.Pool + " became unavailable before activation; selected next eligible pool " + name
		}
		out, err := s.Store.ActivateSandbox(ctx, rec.ID, store.Activation{
			Pool: name, Adapter: pool.Adapter, Trust: pool.Trust, Region: pool.Region, MaxConcurrency: pool.MaxConcurrency,
			OrgQuota: org.Quota, ProjectQuota: project.Quota, Decision: &dec, Now: s.Now(),
		})
		switch {
		case err == nil:
			active[name]++
			metrics.Placements.WithLabelValues("placed", name).Inc()
			metrics.QueueSeconds.Observe(s.Now().Sub(rec.CreatedAt).Seconds())
			s.Audit.Record(ctx, api.AuditEvent{
				Actor: "scheduler", OrgID: out.OrgID, ProjectID: out.ProjectID, Action: "sandbox.placed", Resource: out.ID,
				Details: map[string]string{"pool": name, "trust": pool.Trust, "strategy": dec.Strategy, "external": dec.External, "reason": dec.Reason},
			})
			return
		case api.IsCode(err, api.CodeQuotaExceeded):
			if queueExpired {
				s.fail(ctx, rec.ID, "queue timeout: tenant quota remained exhausted", res.Decision)
				return
			}
			s.wait(ctx, rec.ID, "waiting for tenant quota: "+err.Error(), res.Decision)
			return
		case api.IsCode(err, adapter.CodeInsufficientCapacity):
			continue
		default:
			s.Log.Warn("activation failed", "sandbox", rec.ID, "pool", name, "err", err)
			return
		}
	}
	if queueExpired {
		s.fail(ctx, rec.ID, "queue timeout: ranked pools remained unavailable", res.Decision)
		return
	}
	s.wait(ctx, rec.ID, "waiting for capacity: ranked pools are no longer available", res.Decision)
}

// WaitReason is the status reason of a sandbox that waits under decision d:
// each eligible pool and why it cannot take the sandbox now.
func WaitReason(d *api.PlacementDecision) string {
	return "waiting for capacity: " + summarize(d)
}

func summarize(d *api.PlacementDecision) string {
	var parts []string
	for _, c := range d.Candidates {
		if c.Eligible && len(c.Reasons) > 0 {
			parts = append(parts, c.Pool+" ("+strings.Join(c.Reasons, "; ")+")")
		}
	}
	return strings.Join(parts, ", ")
}

func (s *Scheduler) wait(ctx context.Context, sid, reason string, dec *api.PlacementDecision) {
	_, _ = s.Store.UpdateSandbox(ctx, sid, func(r *store.SandboxRecord) error {
		if r.Status != api.StatusQueued {
			return nil
		}
		r.StatusReason = reason
		if dec != nil {
			r.Decision = dec
		}
		r.NextAttemptAt = s.Now().Add(RetryDelay)
		return nil
	})
}

func (s *Scheduler) fail(ctx context.Context, sid, reason string, dec *api.PlacementDecision) {
	// The caller decided on a record it read earlier. A sandbox that ended or
	// was deleted since keeps that outcome: the terminator still has to remove
	// its backend instance, and "failed" would hide the delete.
	failed := false
	rec, err := s.Store.UpdateSandbox(ctx, sid, func(r *store.SandboxRecord) error {
		if failed = !r.Status.Terminal() && r.Status != api.StatusTerminating; !failed {
			return nil
		}
		now := s.Now()
		stopClock(r, now)
		r.Status, r.StatusReason, r.EndedAt, r.UpdatedAt = api.StatusFailed, reason, &now, now
		if dec != nil {
			r.Decision = dec
		}
		return nil
	})
	if err == nil && failed {
		metrics.Transitions.WithLabelValues(string(api.StatusFailed), rec.Pool).Inc()
		s.Audit.Record(ctx, api.AuditEvent{Actor: "scheduler", OrgID: rec.OrgID, ProjectID: rec.ProjectID, Action: "sandbox.failed", Resource: sid, Outcome: "failure", Details: map[string]string{"reason": reason}})
	}
}

func (s *Scheduler) claim(sid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight[sid] {
		return false
	}
	s.inflight[sid] = true
	return true
}

func (s *Scheduler) release(sid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.inflight, sid)
}

func (s *Scheduler) startProvisioning(ctx context.Context) {
	recs, err := s.Store.ListSandboxes(ctx, store.SandboxFilter{Statuses: []api.SandboxStatus{api.StatusProvisioning}})
	if err != nil {
		return
	}
	for _, rec := range recs {
		if rec.WorkspaceID != "" && rec.BackendRef != "" {
			continue // the workspace worker owns the remaining readiness checks
		}
		if !s.claim(rec.ID) {
			continue
		}
		s.wg.Add(1)
		go func(rec store.SandboxRecord) {
			defer s.wg.Done()
			defer s.release(rec.ID)
			s.provision(context.WithoutCancel(ctx), rec)
		}(rec)
	}
}

func (s *Scheduler) provision(ctx context.Context, rec store.SandboxRecord) {
	a, view, err := s.Pools.AdapterView(rec.Pool)
	if err != nil {
		s.retry(ctx, rec, err)
		return
	}
	if rec.Decision != nil && rec.Decision.Selected != nil {
		selected := rec.Decision.Selected
		actual := policy.RuntimeFor(view, nil)
		selectedFeatures := slices.DeleteFunc(slices.Clone(selected.EffectiveCapabilities), func(f string) bool {
			return f == adapter.FeatureWorkspaceRestore // derived from storage and the template
		})
		if view.Pool.Trust != rec.Trust || actual.Region != selected.Region || actual.Adapter != selected.Adapter ||
			actual.RuntimeClass != selected.RuntimeClass || actual.Egress.Mode != selected.Egress.Mode ||
			!slices.Equal(actual.Egress.Allow, selected.Egress.Allow) || !slices.Equal(actual.EffectiveCapabilities, selectedFeatures) ||
			(view.Pool.Config["workspaceRestore"] == "false" && slices.Contains(selected.EffectiveCapabilities, adapter.FeatureWorkspaceRestore)) {
			s.placeAgain(ctx, rec, "pool runtime configuration changed before provisioning")
			return
		}
	}
	// The template is read again here: it may have changed since placement.
	// Unreadable, the sandbox waits for the next tick rather than boot the
	// name as given; removed, or no longer offered on this pool, it is placed
	// again.
	image := rec.Template
	t, known, err := s.Template(ctx, rec.Template)
	if err != nil {
		s.Log.Warn("template unavailable; provisioning waits", "sandbox", rec.ID, "pool", rec.Pool, "err", err)
		return
	}
	switch {
	case known:
		if ok, why := t.Offers(rec.Pool); !ok {
			s.placeAgain(ctx, rec, why)
			return
		}
		image = t.ImageFor(rec.Pool)
	case rec.TemplateDefined:
		// Placed under a template that has since been removed: placement
		// decides again, and refuses it rather than boot the plain name.
		s.placeAgain(ctx, rec, "template "+rec.Template+" was removed after this sandbox was placed")
		return
	}
	// The timeout bounds the backend call only: recording its outcome, a
	// retry included, must not run on a context that has already expired.
	createCtx, cancel := context.WithTimeout(ctx, time.Duration(s.Config.Scheduler.ProvisionTimeoutSeconds)*time.Second)
	defer cancel()
	labels := map[string]string{adapter.LabelOrg: rec.OrgID, adapter.LabelProject: rec.ProjectID}
	for k, v := range rec.Labels {
		labels[k] = v
	}
	start := s.Now()
	inst, err := a.Create(createCtx, adapter.CreateRequest{
		ID: rec.ID, Installation: s.Installation, Template: image, Resources: rec.Resources,
		Env: rec.Env, Labels: labels, TTLSeconds: rec.TTLSeconds, FromSnapshot: rec.SnapshotBackendRef,
		IdleTimeoutSeconds: rec.IdleTimeoutSeconds,
	})
	if err == nil {
		err = adapter.VerifyEgress(createCtx, a, inst.Ref)
	}
	if err != nil {
		s.retry(ctx, rec, err)
		return
	}
	metrics.ProvisionSeconds.WithLabelValues(rec.Pool).Observe(s.Now().Sub(start).Seconds())
	out, err := s.Store.UpdateSandbox(ctx, rec.ID, func(r *store.SandboxRecord) error {
		now := s.Now()
		r.BackendRef = inst.Ref
		if inst.Region != "" {
			r.Region = inst.Region
			if r.Decision != nil && r.Decision.Selected != nil {
				r.Decision.Selected.Region = inst.Region
			}
		}
		if r.Status != api.StatusProvisioning {
			return nil // deleted while provisioning: the terminator now has the ref
		}
		if r.WorkspaceID != "" {
			return nil // the workspace worker verifies the directory before publishing readiness
		}
		r.Status, r.StatusReason, r.UpdatedAt = api.StatusRunning, "", now
		if r.StartedAt == nil {
			r.StartedAt = &now
		}
		r.RunningSince = &now
		if r.TTLSeconds > 0 {
			exp := now.Add(time.Duration(r.TTLSeconds) * time.Second)
			r.ExpiresAt = &exp
		}
		return nil
	})
	if err == nil && out.Status == api.StatusRunning {
		metrics.Transitions.WithLabelValues(string(api.StatusRunning), rec.Pool).Inc()
		s.Audit.Record(ctx, api.AuditEvent{Actor: "scheduler", OrgID: out.OrgID, ProjectID: out.ProjectID, Action: "sandbox.running", Resource: out.ID, Details: map[string]string{"pool": out.Pool, "backendRef": inst.Ref}})
	}
}

// WorkspaceReady releases a restored workspace sandbox to the normal API.
func (s *Scheduler) WorkspaceReady(ctx context.Context, sandboxID, workspaceID string) (store.SandboxRecord, error) {
	return s.Store.UpdateSandbox(ctx, sandboxID, func(r *store.SandboxRecord) error {
		if r.WorkspaceID != workspaceID {
			return api.Errorf(api.CodeConflict, "sandbox belongs to another workspace")
		}
		if r.Status == api.StatusRunning {
			return nil
		}
		if r.Status != api.StatusProvisioning || r.BackendRef == "" {
			return api.Errorf(api.CodeInvalidState, "restored sandbox is no longer provisioning")
		}
		now := s.Now()
		r.Status, r.StatusReason, r.UpdatedAt = api.StatusRunning, "", now
		r.StartedAt, r.RunningSince = &now, &now
		if r.TTLSeconds > 0 {
			exp := now.Add(time.Duration(r.TTLSeconds) * time.Second)
			r.ExpiresAt = &exp
		}
		return nil
	})
}

// retry requeues after a provisioning failure or fails the sandbox once
// attempts are exhausted. Transient capacity errors and failures of this one
// sandbox do not count against pool health.
func (s *Scheduler) retry(ctx context.Context, rec store.SandboxRecord, cause error) {
	capacity := api.IsCode(cause, adapter.CodeInsufficientCapacity)
	if api.IsCode(cause, api.CodeInvalidRequest) {
		// The backend rejected the request itself; retrying cannot help and
		// the pool is not unhealthy.
		s.fail(ctx, rec.ID, "backend rejected the sandbox: "+cause.Error(), nil)
		return
	}
	if !capacity && !api.IsCode(cause, adapter.CodeSandboxFailed) {
		s.Pools.MarkUnhealthy(rec.Pool, cause)
		s.Log.Warn("provisioning failed", "sandbox", rec.ID, "pool", rec.Pool, "attempt", rec.Attempts, "err", cause)
	}
	if !capacity && rec.Attempts >= s.Config.Scheduler.MaxAttempts {
		s.fail(ctx, rec.ID, "provisioning failed after "+itoa(rec.Attempts)+" attempts: "+cause.Error(), nil)
		return
	}
	_, _ = s.Store.UpdateSandbox(ctx, rec.ID, func(r *store.SandboxRecord) error {
		if r.Status != api.StatusProvisioning {
			return nil
		}
		now := s.Now()
		if !capacity && !slices.Contains(r.ExcludedPools, r.Pool) {
			r.ExcludedPools = append(r.ExcludedPools, r.Pool)
		}
		r.Status, r.Pool, r.Adapter, r.Trust, r.Region = api.StatusQueued, "", "", "", ""
		r.StatusReason = "retrying after provisioning error: " + cause.Error()
		backoff := RetryDelay * time.Duration(1<<min(r.Attempts, 5))
		if capacity {
			backoff = RetryDelay
			if r.Attempts > 0 {
				r.Attempts-- // capacity misses are not failed attempts
			}
		}
		r.NextAttemptAt, r.UpdatedAt = now.Add(backoff), now
		return nil
	})
	s.Audit.Record(ctx, api.AuditEvent{Actor: "scheduler", OrgID: rec.OrgID, ProjectID: rec.ProjectID, Action: "sandbox.provision_retry", Resource: rec.ID, Outcome: "failure", Details: map[string]string{"pool": rec.Pool, "error": cause.Error()}})
}

func (s *Scheduler) terminate(ctx context.Context) {
	recs, err := s.Store.ListSandboxes(ctx, store.SandboxFilter{Statuses: []api.SandboxStatus{api.StatusTerminating}})
	if err != nil {
		return
	}
	for _, rec := range recs {
		if !s.claim(rec.ID) {
			continue // provisioning still running: it will record the ref first
		}
		s.wg.Add(1)
		go func(rec store.SandboxRecord) {
			defer s.wg.Done()
			defer s.release(rec.ID)
			s.destroy(context.WithoutCancel(ctx), rec)
		}(rec)
	}
}

func (s *Scheduler) destroy(ctx context.Context, rec store.SandboxRecord) {
	if rec.BackendRef != "" {
		a, err := s.Pools.Adapter(rec.Pool)
		if err == nil {
			dctx, cancel := context.WithTimeout(ctx, 60*time.Second)
			err = a.Delete(dctx, rec.BackendRef)
			cancel()
		}
		if err != nil {
			s.Log.Warn("terminate failed; will retry", "sandbox", rec.ID, "pool", rec.Pool, "err", err)
			return
		}
	}
	completed := false
	out, err := s.Store.UpdateSandbox(ctx, rec.ID, func(r *store.SandboxRecord) error {
		if r.Status != api.StatusTerminating {
			return nil
		}
		completed = true
		now := s.Now()
		stopClock(r, now)
		r.Status, r.EndedAt, r.UpdatedAt = api.StatusTerminated, &now, now
		return nil
	})
	if err == nil && completed {
		s.nudge(ctx)
		metrics.Transitions.WithLabelValues(string(api.StatusTerminated), out.Pool).Inc()
		s.Audit.Record(ctx, api.AuditEvent{Actor: "scheduler", OrgID: out.OrgID, ProjectID: out.ProjectID, Action: "sandbox.terminated", Resource: out.ID, Details: map[string]string{"pool": out.Pool, "reason": out.StatusReason}})
	}
}

func (s *Scheduler) expire(ctx context.Context) {
	now := s.Now()
	recs, err := s.Store.ListSandboxes(ctx, store.SandboxFilter{Statuses: []api.SandboxStatus{api.StatusRunning, api.StatusPaused, api.StatusStopped}})
	if err != nil {
		return
	}
	for _, rec := range recs {
		if rec.ExpiresAt == nil || rec.ExpiresAt.After(now) {
			continue
		}
		// Check again under the row lock: the TTL may have been extended, or
		// the sandbox deleted or failed, since the list was read.
		expired := false
		_, err := s.Store.UpdateSandbox(ctx, rec.ID, func(r *store.SandboxRecord) error {
			live := r.Status == api.StatusRunning || r.Status == api.StatusPaused || r.Status == api.StatusStopped
			if expired = live && r.ExpiresAt != nil && !r.ExpiresAt.After(now); !expired {
				return nil
			}
			r.Status, r.StatusReason, r.UpdatedAt = api.StatusTerminating, "ttl expired", now
			return nil
		})
		if err != nil || !expired {
			continue
		}
		s.Audit.Record(ctx, api.AuditEvent{Actor: "scheduler", OrgID: rec.OrgID, ProjectID: rec.ProjectID, Action: "sandbox.expired", Resource: rec.ID})
	}
}

// SweepIdle stops or pauses running sandboxes with an idle timeout that have
// had no exec, file, port or keepalive call for that long, and marks them
// idled so the next such call wakes them. Pools that keep memory pause
// (cheaper to wake); others stop with the disk kept. Pools that can do
// neither are left alone, and so are pools whose backend idles natively
// (adapter.NativeIdler): the reconciler follows those pauses instead.
func (s *Scheduler) SweepIdle(ctx context.Context) {
	now := s.Now()
	recs, err := s.Store.ListSandboxes(ctx, store.SandboxFilter{Statuses: []api.SandboxStatus{api.StatusRunning}})
	if err != nil {
		return
	}
	for _, rec := range recs {
		if rec.IdleTimeoutSeconds <= 0 || rec.BackendRef == "" || s.recentlyChanged(rec) {
			continue
		}
		last := rec.UpdatedAt
		if rec.LastActivityAt != nil && rec.LastActivityAt.After(last) {
			last = *rec.LastActivityAt
		}
		if now.Sub(last) < time.Duration(rec.IdleTimeoutSeconds)*time.Second || s.idlesNatively(rec.Pool) || !s.claim(rec.ID) {
			continue
		}
		s.idle(ctx, rec)
		s.release(rec.ID)
	}
}

func (s *Scheduler) idlesNatively(pool string) bool {
	a, err := s.Pools.Adapter(pool)
	if err != nil {
		return false
	}
	n, ok := a.(adapter.NativeIdler)
	return ok && n.IdlesNatively()
}

func (s *Scheduler) idle(ctx context.Context, rec store.SandboxRecord) {
	a, err := s.Pools.Adapter(rec.Pool)
	if err != nil {
		return
	}
	to, from, action := api.StatusPaused, api.StatusPausing, "pause"
	reason := func() string {
		return fmt.Sprintf("%s after %d s idle; the next exec, file, port or keepalive call wakes it", action, rec.IdleTimeoutSeconds)
	}
	switch pz, pausable := a.(adapter.Pauser); {
	case pausable && s.Pools.Supports(ctx, rec.Pool, adapter.FeaturePauseResume):
		err = s.Pause(ctx, pz, rec, func(r *store.SandboxRecord) {
			now := s.Now()
			r.IdledAt, r.StatusReason = &now, reason()
		})
	case s.Pools.Supports(ctx, rec.Pool, adapter.FeatureStopStart):
		l, ok := a.(adapter.Lifecycle)
		if !ok {
			return
		}
		to, from, action = api.StatusStopped, api.StatusRunning, "stop"
		err = l.Stop(ctx, rec.BackendRef)
	default:
		return
	}
	if err != nil {
		s.Log.Warn("idle "+action+" failed", "sandbox", rec.ID, "pool", rec.Pool, "err", err)
		return
	}
	now := s.Now()
	releases := s.ReleasesSlot(ctx, rec.Pool)
	out, err := s.Store.UpdateSandbox(ctx, rec.ID, func(r *store.SandboxRecord) error {
		if r.Status != from {
			return api.Errorf(api.CodeConflict, "sandbox changed to %s during the idle %s", r.Status, action)
		}
		r.Status, r.UpdatedAt, r.IdledAt = to, now, &now
		MarkPaused(r, now, releases)
		r.StatusReason = reason()
		return nil
	})
	if err != nil {
		return
	}
	metrics.Reconciled.WithLabelValues("idle_"+action, rec.Pool).Inc()
	if out.SlotReleased {
		s.SlotFreed(ctx)
	}
	s.Audit.Record(ctx, api.AuditEvent{Actor: "scheduler", OrgID: out.OrgID, ProjectID: out.ProjectID, Action: "sandbox.idled", Resource: out.ID, Details: map[string]string{"pool": out.Pool, "action": action}})
}

// nudge makes waiting sandboxes eligible for the next tick after quota or
// capacity was released, instead of waiting out their retry delay.
func (s *Scheduler) nudge(ctx context.Context) {
	now := s.Now()
	waiting, err := s.Store.ListSandboxes(ctx, store.SandboxFilter{Statuses: []api.SandboxStatus{api.StatusQueued}, Limit: 200})
	if err != nil {
		return
	}
	for _, rec := range waiting {
		if rec.NextAttemptAt.After(now) && rec.Attempts == 0 {
			_, _ = s.Store.UpdateSandbox(ctx, rec.ID, func(r *store.SandboxRecord) error {
				if r.Status == api.StatusQueued {
					r.NextAttemptAt = now
				}
				return nil
			})
		}
	}
	s.Wake()
}

// ManualReconcile uses the same leadership and in-process guard as the timer.
func (s *Scheduler) ManualReconcile(ctx context.Context) error {
	leader, err := s.Store.TryLeader(ctx)
	if err != nil {
		return err
	}
	if !leader {
		return api.Errorf(api.CodeConflict, "retry on the scheduler leader")
	}
	if !s.reconciling.CompareAndSwap(false, true) {
		return api.Errorf(api.CodeConflict, "a reconciliation is already running")
	}
	defer s.reconciling.Store(false)
	s.Reconcile(ctx)
	return nil
}

// Reconcile corrects drift between the store and every healthy pool.
func (s *Scheduler) Reconcile(ctx context.Context) {
	poolsList, err := s.Store.ListPools(ctx)
	if err != nil {
		return
	}
	for _, p := range poolsList {
		a, err := s.Pools.Adapter(p.Name)
		if err != nil {
			continue
		}
		lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		instances, err := a.List(lctx, s.Installation)
		cancel()
		if err != nil {
			// Never act on a partial view: a failed list is not "no instances".
			s.Log.Warn("reconcile list failed", "pool", p.Name, "err", err)
			continue
		}
		s.reconcilePool(ctx, p.Name, a, instances)
	}
}

func (s *Scheduler) reconcilePool(ctx context.Context, pool string, a adapter.ExecutionAdapter, instances []adapter.Instance) {
	byRef := map[string]adapter.Instance{}
	bySandbox := map[string]adapter.Instance{}
	// Only instances that carry a sandbox ID are Differently's to manage. One
	// without it was not created here (or the backend ignored the ownership
	// filter and returned its whole account): it is never adopted or deleted.
	owned := make([]adapter.Instance, 0, len(instances))
	for _, in := range instances {
		byRef[in.Ref] = in
		if in.SandboxID == "" {
			continue
		}
		bySandbox[in.SandboxID] = in
		owned = append(owned, in)
	}
	if n := len(instances) - len(owned); n > 0 {
		metrics.Reconciled.WithLabelValues("unowned_skipped", pool).Add(float64(n))
		s.Log.Warn("reconcile left alone backend instances that carry no sandbox ID", "pool", pool, "count", n)
	}
	// Orphans: backend instances whose sandbox is gone, terminal or elsewhere.
	// "Elsewhere" means placed on another pool with a different instance: two
	// pools can front the same backend (one OpenSandbox server registered
	// twice), so each sees the other's live instances and must leave them be.
	for _, in := range owned {
		rec, err := s.Store.GetSandbox(ctx, in.SandboxID)
		// Once a placement has a recorded reference, delete other references
		// for the same sandbox even when the pool name matches.
		placed := rec.Status != api.StatusQueued && rec.Status != api.StatusProvisioning
		stale := placed && in.Ref != rec.BackendRef && (rec.BackendRef != "" || rec.Pool != pool)
		orphan := api.IsCode(err, api.CodeNotFound) || (err == nil && (rec.Status.Terminal() || stale))
		if !orphan {
			continue
		}
		if err := a.Delete(ctx, in.Ref); err != nil {
			s.Log.Warn("orphan delete failed", "pool", pool, "ref", in.Ref, "err", err)
			continue
		}
		metrics.Reconciled.WithLabelValues("orphan_deleted", pool).Inc()
		s.Audit.Record(ctx, api.AuditEvent{Actor: "reconciler", OrgID: rec.OrgID, ProjectID: rec.ProjectID, Action: "reconcile.orphan_deleted", Resource: in.SandboxID, Details: map[string]string{"pool": pool, "ref": in.Ref}})
	}
	recs, err := s.Store.ListSandboxes(ctx, store.SandboxFilter{Pool: pool, Statuses: []api.SandboxStatus{api.StatusProvisioning, api.StatusRunning, api.StatusPausing, api.StatusPaused, api.StatusStopped}})
	if err != nil {
		return
	}
	now := s.Now()
	timeout := time.Duration(s.Config.Scheduler.ProvisionTimeoutSeconds) * time.Second
	for _, rec := range recs {
		switch rec.Status {
		case api.StatusProvisioning:
			if !s.claim(rec.ID) {
				continue // provisioning is in flight in this process
			}
			stale := rec.ProvisionStartedAt == nil || now.Sub(*rec.ProvisionStartedAt) > timeout
			if in, ok := bySandbox[rec.ID]; ok && stale {
				// Created before a crash: adopt it, unless it was deleted
				// since the list was read (the terminator then needs the ref).
				if verifyErr := adapter.VerifyEgress(ctx, a, in.Ref); verifyErr != nil {
					s.retry(ctx, rec, verifyErr)
					s.release(rec.ID)
					continue
				}
				adopted := false
				_, err := s.Store.UpdateSandbox(ctx, rec.ID, func(r *store.SandboxRecord) error {
					if r.Pool != pool || (r.BackendRef != "" && r.BackendRef != in.Ref) {
						return nil
					}
					if r.Status == api.StatusTerminating {
						// A deletion racing provisioning still needs the backend reference.
						r.BackendRef = in.Ref
						return nil
					}
					if r.Status != api.StatusProvisioning {
						return nil
					}
					adopted = true
					r.BackendRef = in.Ref
					if r.WorkspaceID != "" {
						return nil // the workspace worker still has to verify the directory
					}
					r.Status, r.RunningSince, r.UpdatedAt = api.StatusRunning, &now, now
					if r.StartedAt == nil {
						r.StartedAt = &now
					}
					if r.TTLSeconds > 0 && r.ExpiresAt == nil {
						exp := now.Add(time.Duration(r.TTLSeconds) * time.Second)
						r.ExpiresAt = &exp
					}
					return nil
				})
				if err == nil && adopted {
					metrics.Reconciled.WithLabelValues("adopted", pool).Inc()
				}
			} else if stale {
				s.release(rec.ID)
				s.retry(ctx, rec, adapter.Unavailable(errString("provisioning interrupted")))
				continue
			}
			s.release(rec.ID)
		default:
			if rec.BackendRef == "" || s.recentlyChanged(rec) {
				continue
			}
			if in, ok := byRef[rec.BackendRef]; ok {
				s.reconcileState(ctx, pool, rec, in)
				continue
			}
			s.fail(ctx, rec.ID, "backend instance disappeared", nil)
			metrics.Reconciled.WithLabelValues("lost", pool).Inc()
		}
	}
}

// reconcileState follows a backend instance that changed state behind the
// control plane's back, for example sandboxes that stopped when their
// runtime restarted. A stopped instance makes the sandbox stopped (so it can
// be started again from its disk); an instance in error fails it. On pools
// that idle natively, a backend pause of a sandbox with an idle timeout marks
// it idled (so the next call wakes it), and a backend wake of an idled
// sandbox (traffic through the backend's gateway) marks it running again.
func (s *Scheduler) reconcileState(ctx context.Context, pool string, rec store.SandboxRecord, in adapter.Instance) {
	if s.isInflight(rec.ID) || s.recentlyChanged(rec) {
		return
	}
	if rec.Status == api.StatusPausing {
		s.reconcilePausing(ctx, pool, rec, in)
		return
	}
	if rec.Status != api.StatusRunning && rec.Status != api.StatusPaused {
		return
	}
	switch in.State {
	case adapter.StateStopped:
		out, err := s.Store.UpdateSandbox(ctx, rec.ID, func(r *store.SandboxRecord) error {
			if r.Status != api.StatusRunning && r.Status != api.StatusPaused {
				return nil
			}
			now := s.Now()
			stopClock(r, now)
			r.Status, r.StatusReason, r.UpdatedAt = api.StatusStopped, "backend instance stopped unexpectedly; start it to boot from its disk", now
			return nil
		})
		if err == nil && out.Status == api.StatusStopped {
			metrics.Reconciled.WithLabelValues("stopped", pool).Inc()
			s.Audit.Record(ctx, api.AuditEvent{Actor: "reconciler", OrgID: rec.OrgID, ProjectID: rec.ProjectID, Action: "reconcile.instance_stopped", Resource: rec.ID, Details: map[string]string{"pool": pool, "ref": in.Ref}})
		}
	case adapter.StatePaused:
		if rec.Status != api.StatusRunning || rec.IdleTimeoutSeconds <= 0 || !s.idlesNatively(pool) {
			return
		}
		releases := s.ReleasesSlot(ctx, pool)
		out, err := s.Store.UpdateSandbox(ctx, rec.ID, func(r *store.SandboxRecord) error {
			if r.Status != api.StatusRunning {
				return nil
			}
			now := s.Now()
			r.Status, r.UpdatedAt, r.IdledAt = api.StatusPaused, now, &now
			MarkPaused(r, now, releases)
			r.StatusReason = fmt.Sprintf("paused by the backend after %d s idle; the next exec, file, port or keepalive call wakes it", rec.IdleTimeoutSeconds)
			return nil
		})
		if err == nil && out.Status == api.StatusPaused {
			metrics.Reconciled.WithLabelValues("idle_pause", pool).Inc()
			if out.SlotReleased {
				s.SlotFreed(ctx)
			}
			s.Audit.Record(ctx, api.AuditEvent{Actor: "reconciler", OrgID: rec.OrgID, ProjectID: rec.ProjectID, Action: "sandbox.idled", Resource: rec.ID, Details: map[string]string{"pool": pool, "action": "pause", "by": "backend"}})
		}
	case adapter.StateRunning:
		if rec.Status != api.StatusPaused || rec.IdledAt == nil || !s.idlesNatively(pool) {
			return
		}
		out, err := s.Store.UpdateSandbox(ctx, rec.ID, func(r *store.SandboxRecord) error {
			if r.Status != api.StatusPaused || r.IdledAt == nil {
				return nil
			}
			// A wake through the backend's own gateway takes a slot back
			// without asking; a full pool shows it as overcommitted until
			// preemption or a pause frees one.
			MarkRunning(r, s.Now())
			r.StatusReason = ""
			return nil
		})
		if err == nil && out.Status == api.StatusRunning {
			metrics.Reconciled.WithLabelValues("woke", pool).Inc()
			s.Audit.Record(ctx, api.AuditEvent{Actor: "reconciler", OrgID: rec.OrgID, ProjectID: rec.ProjectID, Action: "sandbox.woke", Resource: rec.ID, Details: map[string]string{"pool": pool, "by": "backend"}})
		}
	case adapter.StateError:
		s.fail(ctx, rec.ID, "backend instance failed: "+in.Message, nil)
		metrics.Reconciled.WithLabelValues("failed", pool).Inc()
	}
}

// reconcilePausing settles a pause whose waiter is gone: the replica that
// asked for it stopped while the backend went on. A backend that finished
// makes the sandbox paused. One still running is left until no waiter can be
// left, since a retried pause reads as running between its attempts.
func (s *Scheduler) reconcilePausing(ctx context.Context, pool string, rec store.SandboxRecord, in adapter.Instance) {
	switch {
	case in.State == adapter.StatePaused:
		releases := s.ReleasesSlot(ctx, pool)
		out, err := s.Store.UpdateSandbox(ctx, rec.ID, func(r *store.SandboxRecord) error {
			if r.Status != api.StatusPausing {
				return nil
			}
			now := s.Now()
			r.Status, r.UpdatedAt = api.StatusPaused, now
			MarkPaused(r, now, releases)
			return nil
		})
		if err == nil && out.Status == api.StatusPaused {
			metrics.Reconciled.WithLabelValues("pause_finished", pool).Inc()
			if out.SlotReleased {
				s.SlotFreed(ctx)
			}
		}
	case in.State == adapter.StateRunning && s.Now().Sub(rec.UpdatedAt) > LifecycleTimeout:
		s.abortPause(ctx, rec.ID)
		metrics.Reconciled.WithLabelValues("pause_abandoned", pool).Inc()
	}
}

// recentlyChanged reports whether a lifecycle operation (stop, start, pause,
// resume) may still be in progress on another replica. The reconciler leaves
// such sandboxes alone instead of racing the operation.
func (s *Scheduler) recentlyChanged(rec store.SandboxRecord) bool {
	return s.Now().Sub(rec.UpdatedAt) < s.ReconcileGrace
}

func (s *Scheduler) isInflight(sid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inflight[sid]
}

// stopClock folds the current running interval into RunSeconds.
func stopClock(r *store.SandboxRecord, now time.Time) {
	if r.RunningSince != nil {
		r.RunSeconds += now.Sub(*r.RunningSince).Seconds()
		r.RunningSince = nil
	}
}

// StopClock is exported for lifecycle handlers.
func StopClock(r *store.SandboxRecord, now time.Time) { stopClock(r, now) }

type errString string

func (e errString) Error() string { return string(e) }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
