package loadsim

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/different-ai/differently/pkg/api"
)

const (
	own   = "own-cluster"
	burst = "burst-provider"
	third = "third-provider"
)

// fast is a world whose users act in milliseconds, so a test sees many
// sessions in a second of real time.
func fast(cfg Config) Config {
	cfg.ThinkStep, cfg.Heartbeat, cfg.Retry = 5*time.Millisecond, 20*time.Millisecond, 5*time.Millisecond
	return cfg
}

// byPolicy is routing by placement policy over the default two pools, with slots
// on the private one.
func byPolicy(slots int, external string) Routing {
	return Routing{Mode: RoutePolicy, External: external, Providers: map[string]ProviderRouting{
		own: {Enabled: true, Slots: slots}, burst: {Enabled: true},
	}}
}

func start(t *testing.T, cfg Config, r Routing, load Load) *World {
	t.Helper()
	w, err := New(fast(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.SetRouting(r); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w.Start(ctx)
	w.SetLoad(load)
	w.Spike(1)
	return w
}

// patience is how long a test waits for the world to reach the state it
// checks. A run reaches it in well under a second on a laptop; the race
// detector on a busy two-core CI runner takes several times longer, so the
// tests wait on the state itself, never on a fixed stretch of wall-clock time.
const patience = 15 * time.Second

// until snapshots the world until ok holds or limit passes, keeping every
// event, and returns the last snapshot. The caller asserts on it as before:
// ok only says when to stop looking, so a world that never gets there fails
// with the caller's message.
func until(w *World, limit time.Duration, ok func(Snapshot) bool) Snapshot {
	deadline := time.Now().Add(limit)
	var snap Snapshot
	for {
		time.Sleep(50 * time.Millisecond)
		s := w.Snapshot()
		s.Events = append(snap.Events, s.Events...)
		snap = s
		if ok(snap) || !time.Now().Before(deadline) {
			return snap
		}
	}
}

// poolOf is pool without a test, for conditions: the zero view when absent.
func poolOf(s Snapshot, name string) PoolView {
	for _, p := range s.Pools {
		if p.Name == name {
			return p
		}
	}
	return PoolView{}
}

// waitedFor counts the creates no pool has taken that the scheduler has
// already looked at and left queued for want of a pool it may use. A test that
// says work did not go somewhere checks this first, so the scheduler has
// decided after the change it tests.
func waitedFor(s Snapshot) int {
	n := 0
	for _, b := range s.Boxes {
		if b.Status == "queued" && b.Want == "" && strings.HasPrefix(b.Reason, "waiting for capacity") {
			n++
		}
	}
	return n
}

func hasEvent(s Snapshot, action string) bool {
	for _, e := range s.Events {
		if e.Action == action {
			return true
		}
	}
	return false
}

func pool(t *testing.T, s Snapshot, name string) PoolView {
	t.Helper()
	for _, p := range s.Pools {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no pool %s in %+v", name, s.Pools)
	return PoolView{}
}

var everyone = Load{Users: 6, SessionsPerHour: 3600, SessionMinutes: 1, Keep: 1}

// Six users on two private slots: two computers land on the private pool and
// the rest overflow, through the real API and scheduler.
func TestOverflowsPastThePrivatePool(t *testing.T) {
	s := until(start(t, Config{}, byPolicy(2, api.ExternalOverflow), everyone), patience, func(s Snapshot) bool {
		return s.Stats.Sessions > 0 && poolOf(s, own).Held == 2 && poolOf(s, burst).Held == 4 &&
			poolOf(s, burst).Placed == 4 && len(s.Events) > 0
	})
	if s.Stats.Sessions == 0 {
		t.Fatalf("no session was served: %+v", s)
	}
	if got := pool(t, s, own); got.Held != 2 || got.Slots != 2 {
		t.Fatalf("the private pool should hold its 2 slots: %+v", got)
	}
	if got := pool(t, s, burst); got.Held != 4 || got.Placed != 4 {
		t.Fatalf("4 computers should overflow: %+v", got)
	}
	if len(s.Events) == 0 {
		t.Fatal("the audit log should have told the page what happened")
	}
}

// Without overflow the same users queue: nothing leaves the private pool.
func TestPrivateOnlyQueues(t *testing.T) {
	s := until(start(t, Config{}, byPolicy(2, api.ExternalNever), everyone), patience, func(s Snapshot) bool {
		return s.Waiting == 4 && s.Queued == 4 && waitedFor(s) == 4
	})
	if got := pool(t, s, burst); got.Held != 0 {
		t.Fatalf("policy external: never must keep everything private: %+v", got)
	}
	if s.Waiting != 4 || s.Queued != 4 || waitedFor(s) != 4 {
		t.Fatalf("4 users should be waiting for a slot, got %d waiting, %d queued (%d looked at)", s.Waiting, s.Queued, waitedFor(s))
	}
}

// An offline private backend sends new computers to the overflow pool, and
// the pool reports unhealthy.
func TestOutageOverflows(t *testing.T) {
	w, err := New(fast(Config{}))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.SetRouting(byPolicy(4, api.ExternalOverflow)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	w.SetOutage(own, true)
	w.SetLoad(Load{Users: 2, SessionsPerHour: 3600, SessionMinutes: 1, Keep: 1})
	w.Spike(1)
	s := until(w, patience, func(s Snapshot) bool {
		return poolOf(s, own).Offline && !poolOf(s, own).Healthy && poolOf(s, burst).Held == 2
	})
	if got := pool(t, s, own); !got.Offline || got.Healthy {
		t.Fatalf("the private pool should show as unhealthy: %+v", got)
	}
	if got := pool(t, s, burst); got.Held != 2 {
		t.Fatalf("both computers should run on the overflow pool: %+v", got)
	}
}

// In split mode every create is pinned by share: a pool with no share gets
// nothing, and the others take work in proportion.
func TestSplitFollowsShares(t *testing.T) {
	cfg := Config{Seed: 3, Providers: []Provider{
		{Name: own, Trust: api.TrustPrivate},
		{Name: burst, Trust: api.TrustExternal},
		{Name: third, Trust: api.TrustExternal},
	}}
	r := Routing{Mode: RouteSplit, External: api.ExternalAllowed, Providers: map[string]ProviderRouting{
		own: {Enabled: true, Share: 75}, burst: {Enabled: true, Share: 25}, third: {Enabled: true, Share: 0},
	}}
	w := start(t, cfg, r, Load{Users: 60, SessionsPerHour: 3600, SessionMinutes: 1, Keep: 1})
	s := until(w, 2*patience, func(s Snapshot) bool { return s.Stats.Placed >= 60 })
	a, b, c := pool(t, s, own), pool(t, s, burst), pool(t, s, third)
	if a.Placed+b.Placed != 60 || c.Placed != 0 {
		t.Fatalf("60 computers on the two pools with a share: %d, %d, %d", a.Placed, b.Placed, c.Placed)
	}
	if a.Placed < 36 || a.Placed > 54 {
		t.Fatalf("a 75%% share of 60 should be near 45, got %d", a.Placed)
	}
}

// A create pinned to an external pool is refused while policy keeps work
// private, and the page hears why.
func TestSplitObeysThePolicy(t *testing.T) {
	r := Routing{Mode: RouteSplit, External: api.ExternalNever, Providers: map[string]ProviderRouting{
		own: {Enabled: true, Share: 0}, burst: {Enabled: true, Share: 100},
	}}
	// Every user's first create is refused at once; wait for all six.
	s := until(start(t, Config{}, r, everyone), patience, func(s Snapshot) bool {
		return s.Stats.Refused >= 6 && hasEvent(s, "sandbox.rejected")
	})
	if s.Stats.Refused < 6 || s.Stats.Placed != 0 {
		t.Fatalf("pinned to an external pool under external: never: %d refused, %d placed", s.Stats.Refused, s.Stats.Placed)
	}
	if !hasEvent(s, "sandbox.rejected") {
		t.Fatalf("the audit log records each refusal: %+v", s.Events)
	}
}

// Disabling a pool while the world runs stops new work there and leaves what
// runs on it alone; its backend is still the one that holds those sandboxes.
func TestDisableAPoolLive(t *testing.T) {
	w := start(t, Config{}, byPolicy(2, api.ExternalOverflow), everyone)
	s := until(w, patience, func(s Snapshot) bool {
		return poolOf(s, own).Held == 2 && poolOf(s, burst).Held == 4 && s.Working == 6
	})
	if pool(t, s, own).Held != 2 || pool(t, s, burst).Held != 4 || s.Working != 6 {
		t.Fatalf("setup: %d working on %+v", s.Working, s.Pools)
	}
	r := byPolicy(2, api.ExternalOverflow)
	r.Providers[burst] = ProviderRouting{Enabled: false}
	if err := w.SetRouting(r); err != nil {
		t.Fatal(err)
	}
	w.SetLoad(Load{Users: 9, SessionsPerHour: 3600, SessionMinutes: 1, Keep: 1})
	w.Spike(1)
	// The scheduler has looked at the three new creates since the pool was
	// disabled, and the six sessions are still at work, the four on it too.
	s = until(w, patience, func(s Snapshot) bool {
		b := poolOf(s, burst)
		return !b.Enabled && s.Queued == 3 && waitedFor(s) == 3 && s.Working >= 6 && b.Busy == 4
	})
	if got := pool(t, s, burst); got.Enabled || got.Held != 4 || got.Placed != 4 {
		t.Fatalf("a disabled pool keeps its sandboxes and takes no more: %+v", got)
	}
	if s.Queued != 3 || waitedFor(s) != 3 {
		t.Fatalf("the three newcomers should queue, got %d (%d looked at)", s.Queued, waitedFor(s))
	}
	if s.Working < 6 || pool(t, s, burst).Busy != 4 {
		t.Fatalf("the sessions on the disabled pool go on: %d working, %d busy on it", s.Working, pool(t, s, burst).Busy)
	}
}

// Tasks delete their sandbox when the session ends, so sandboxes turn over.
func TestTasksAreDeleted(t *testing.T) {
	load := Load{Users: 4, SessionsPerHour: 3600 * 20, SessionMinutes: 0.0005}
	w, err := New(fast(Config{}))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.SetRouting(byPolicy(8, api.ExternalNever)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	w.SetLoad(load)
	most := 0
	s := until(w, patience, func(s Snapshot) bool {
		most = max(most, len(s.Boxes))
		return s.Stats.Placed > 4
	})
	if s.Stats.Placed <= 4 || most > 4 {
		t.Fatalf("4 users should have run more than 4 sandboxes, never more than 4 at once: %d placed, %d live at most", s.Stats.Placed, most)
	}
}

// The page's ranking is the policy's: private first, then the cheaper
// provider; while a private slot is free the providers are held for overflow,
// and a disabled pool is not a candidate.
func TestRankingIsThePolicys(t *testing.T) {
	cfg := Config{Providers: []Provider{
		{Name: own, Trust: api.TrustPrivate},
		{Name: burst, Trust: api.TrustExternal, CostPerHour: 0.08},
		{Name: third, Trust: api.TrustExternal, CostPerHour: 0.03},
	}}
	r := Routing{Mode: RoutePolicy, External: api.ExternalOverflow, Providers: map[string]ProviderRouting{
		own: {Enabled: true, Slots: 2}, burst: {Enabled: true}, third: {Enabled: true},
	}}
	w := start(t, cfg, r, Load{Users: 1, SessionsPerHour: 3600, SessionMinutes: 1, Keep: 1})
	order := func(s Snapshot) (ranked []string, held map[string]Rank) {
		held = map[string]Rank{}
		for _, k := range s.Ranking {
			if k.Rank > 0 {
				ranked = append(ranked, k.Pool)
			} else {
				held[k.Pool] = k
			}
		}
		return ranked, held
	}
	ranked, held := order(until(w, patience, func(s Snapshot) bool {
		ranked, held := order(s)
		return len(ranked) == 1 && ranked[0] == own && len(held[burst].Reasons) > 0 && held[burst].Eligible
	}))
	if len(ranked) != 1 || ranked[0] != own || len(held[burst].Reasons) == 0 || !held[burst].Eligible {
		t.Fatalf("with a private slot free only the private pool ranks, and the providers say why they wait: %v %+v", ranked, held)
	}
	w.SetLoad(everyone)
	w.Spike(1)
	ranked, _ = order(until(w, patience, func(s Snapshot) bool {
		ranked, _ := order(s)
		return len(ranked) == 2 && ranked[0] == third && ranked[1] == burst
	}))
	if len(ranked) != 2 || ranked[0] != third || ranked[1] != burst {
		t.Fatalf("with the private pool full, the cheaper provider ranks first: %v", ranked)
	}
	r.Providers[third] = ProviderRouting{Enabled: false}
	if err := w.SetRouting(r); err != nil {
		t.Fatal(err)
	}
	ranked, held = order(until(w, patience, func(s Snapshot) bool {
		ranked, held := order(s)
		return len(ranked) == 1 && ranked[0] == burst && !held[third].Eligible
	}))
	if len(ranked) != 1 || ranked[0] != burst || held[third].Eligible {
		t.Fatalf("a disabled pool is no candidate: %v %+v", ranked, held)
	}
}

// A provider added while the world runs takes work: here the overflow of a
// full private pool, which had been queueing with nowhere to go.
func TestAddAProviderLive(t *testing.T) {
	cfg := Config{Providers: []Provider{{Name: own, Trust: api.TrustPrivate}}}
	r := Routing{Mode: RoutePolicy, External: api.ExternalOverflow, Providers: map[string]ProviderRouting{own: {Enabled: true, Slots: 2}}}
	w := start(t, cfg, r, everyone)
	if s := until(w, patience, func(s Snapshot) bool { return s.Queued == 4 && waitedFor(s) == 4 }); s.Queued != 4 {
		t.Fatalf("setup: 4 should queue on a full private pool, got %d", s.Queued)
	}
	r.Providers[third] = ProviderRouting{Enabled: true, Slots: 8, Share: 1}
	if err := w.AddProvider(Provider{Name: third, Trust: api.TrustExternal, Slots: 8, CostPerHour: 0.05}, r); err != nil {
		t.Fatal(err)
	}
	// Queued creates are looked at again after a back-off of seconds.
	s := until(w, 2*patience, func(s Snapshot) bool { return poolOf(s, third).Held >= 4 })
	if got := pool(t, s, third); got.Held != 4 || got.Slots != 8 || got.Cost != 0.05 {
		t.Fatalf("the new provider should take the 4 that waited: %+v", got)
	}
	if err := w.AddProvider(Provider{Name: third}, r); err == nil {
		t.Fatal("a second provider of the same name must be refused")
	}
}

// Kept sandboxes hibernate when idle and are woken by their user's next
// session; one left hibernated past its limit is deleted and replaced.
func TestKeptSandboxesHibernateAndWake(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the control plane's one-minute idle timeout")
	}
	cfg := fast(Config{MaxPausedSeconds: 60})
	w, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	w.sched.Config.Scheduler.ReconcileIntervalSecs = 1
	if err := w.SetRouting(byPolicy(4, api.ExternalNever)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	// One short session, then nothing: the sandbox is kept and goes idle.
	w.SetLoad(Load{Users: 1, SessionsPerHour: 0, SessionMinutes: 0.0005, Keep: 1})
	w.Spike(1)
	s := until(w, 100*time.Second, func(s Snapshot) bool { return s.Stats.Hibernations > 0 })
	if s.Stats.Hibernations != 1 || pool(t, s, own).Checkpointed != 1 {
		t.Fatalf("an idle kept sandbox should hibernate and give its slot back: %+v %+v", s.Stats, s.Pools)
	}
	w.Spike(1)
	if s = until(w, patience, func(s Snapshot) bool { return s.Stats.Wakes > 0 }); s.Stats.Wakes != 1 || s.Stats.Placed != 1 {
		t.Fatalf("the next session wakes the same sandbox: %+v", s.Stats)
	}
}

// The tenant's quota is the control plane's: over maxActiveSandboxes a
// sandbox stays queued though pools have room, and over maxQueued a create is
// refused. The audit log's chain verifies.
func TestQuotaAndAudit(t *testing.T) {
	w, err := New(fast(Config{}))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.SetRouting(byPolicy(8, api.ExternalNever)); err != nil {
		t.Fatal(err)
	}
	if err := w.SetQuota(Quota{MaxActive: 2, MaxQueued: 1}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	w.SetLoad(everyone)
	w.Spike(1)
	// Two run, one queues and the other three are turned away at once.
	s := until(w, patience, func(s Snapshot) bool {
		return s.Active == 2 && poolOf(s, own).Held == 2 && s.Queued == 1 && s.Stats.OverQuota >= 3 && hasEvent(s, "sandbox.placed")
	})
	if s.Active != 2 || pool(t, s, own).Held != 2 {
		t.Fatalf("2 sandboxes at once, on a pool with 8 slots: %d active, %+v", s.Active, pool(t, s, own))
	}
	if s.Queued != 1 || s.Stats.OverQuota == 0 {
		t.Fatalf("one may queue and the rest are refused: %d queued, %+v", s.Queued, s.Stats)
	}
	if s.Quota != (Quota{MaxActive: 2, MaxQueued: 1}) {
		t.Fatalf("the snapshot reports the quota: %+v", s.Quota)
	}
	if check := w.VerifyAudit(); !check.OK || check.Events == 0 || check.HeadHash == "" {
		t.Fatalf("the audit chain should verify: %+v", check)
	}
	chained := false
	for _, e := range s.Events {
		chained = chained || (e.Action == "sandbox.placed" && e.Seq > 0 && e.Hash != "")
	}
	if !chained {
		t.Fatalf("a decision carries its place in the chain: %+v", s.Events)
	}
	// With every event shown, the creates and execs that are audited too appear.
	w.SetAuditAll(true)
	if err := w.SetQuota(Quota{}); err != nil {
		t.Fatal(err)
	}
	w.Spike(1)
	if !hasEvent(until(w, patience, func(s Snapshot) bool { return hasEvent(s, "sandbox.create") }), "sandbox.create") {
		t.Fatal("with every event shown, a create appears")
	}
}
