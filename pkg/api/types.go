// Package api defines the public, vendor-neutral Differently API resources.
//
// These types are the wire contract for /v1. They deliberately contain no
// Kubernetes, runtime or provider-specific fields: backends are reached
// through pools and capabilities, never named in application code.
package api

import (
	"slices"
	"time"
)

// SandboxStatus is the lifecycle state of a sandbox.
type SandboxStatus string

const (
	StatusQueued       SandboxStatus = "queued"
	StatusProvisioning SandboxStatus = "provisioning"
	StatusRunning      SandboxStatus = "running"
	StatusStopped      SandboxStatus = "stopped"
	StatusPausing      SandboxStatus = "pausing"
	StatusPaused       SandboxStatus = "paused"
	StatusTerminating  SandboxStatus = "terminating"
	StatusTerminated   SandboxStatus = "terminated"
	StatusFailed       SandboxStatus = "failed"
)

// Terminal reports whether no further transitions are possible.
func (s SandboxStatus) Terminal() bool {
	return s == StatusTerminated || s == StatusFailed
}

// ReservesCompute reports whether the sandbox counts against CPU and memory
// quota. Paused microVMs keep their memory resident, so they still reserve.
func (s SandboxStatus) ReservesCompute() bool {
	switch s {
	case StatusQueued, StatusProvisioning, StatusRunning, StatusPausing, StatusPaused, StatusTerminating:
		return true
	}
	return false
}

// Workload trust boundaries for pools.
const (
	TrustPrivate  = "private"  // infrastructure the operator controls
	TrustExternal = "external" // a third-party provider runs the workload
)

// External placement modes, from most to least restrictive.
const (
	ExternalNever    = "never"    // never place outside private pools
	ExternalOverflow = "overflow" // only when no private pool has capacity
	ExternalAllowed  = "allowed"  // external pools rank alongside private ones
)

// Placement strategies.
const (
	StrategyPrivateFirst = "private-first"
	StrategyCost         = "cost"
	StrategySpread       = "spread"
)

// Resources is the compute envelope of a sandbox.
type Resources struct {
	CPU       int `json:"cpu"`
	MemoryMiB int `json:"memoryMiB"`
	DiskGiB   int `json:"diskGiB"`
}

// Placement is a request-level placement preference. A request can only
// narrow what operator, organization and project policies allow.
type Placement struct {
	Strategy      string   `json:"strategy,omitempty"`
	AllowedPools  []string `json:"allowedPools,omitempty"`
	Regions       []string `json:"regions,omitempty"`
	AllowedEgress []string `json:"allowedEgress,omitempty"`
	// External can lower the effective external mode (e.g. "never"), never raise it.
	External string `json:"external,omitempty"`
	// RequiredAttestations names attestations a pool must hold to take this
	// sandbox (for example "soc2-type2"). They add to what the policies and
	// the classification already require; a request cannot remove any.
	RequiredAttestations []string `json:"requiredAttestations,omitempty"`
}

// CreateSandboxRequest is the body of POST /v1/sandboxes.
type CreateSandboxRequest struct {
	ProjectID             string            `json:"projectId,omitempty"`
	Template              string            `json:"template,omitempty"`
	Profile               string            `json:"profile,omitempty"`
	Resources             *Resources        `json:"resources,omitempty"`
	Capabilities          []string          `json:"capabilities,omitempty"`
	PreferredCapabilities []string          `json:"preferredCapabilities,omitempty"`
	Classification        string            `json:"classification,omitempty"`
	Placement             *Placement        `json:"placement,omitempty"`
	TTLSeconds            int               `json:"ttlSeconds,omitempty"`
	Env                   map[string]string `json:"env,omitempty"`
	Labels                map[string]string `json:"labels,omitempty"`
	Metadata              Metadata          `json:"metadata,omitempty"`
	Priority              int               `json:"priority,omitempty"`
	FromSnapshot          string            `json:"fromSnapshot,omitempty"`
	// IdleTimeoutSeconds stops (or pauses) the sandbox after this long with
	// no exec, file, port or keepalive call; the next such call wakes it.
	// 0 uses the operator default; -1 turns it off.
	IdleTimeoutSeconds int `json:"idleTimeoutSeconds,omitempty"`
	// MaxRunSeconds pauses (or stops) the sandbox after it has run this long
	// without a break, busy or not, so long-running sandboxes give their slot
	// back. 0 uses the operator default; -1 turns it off.
	MaxRunSeconds int `json:"maxRunSeconds,omitempty"`
	// MaxPausedSeconds deletes the sandbox after it has stayed paused or
	// stopped this long. 0 uses the operator default; -1 turns it off.
	MaxPausedSeconds int `json:"maxPausedSeconds,omitempty"`
	// Preemptible false keeps the scheduler from pausing this sandbox to make
	// room for other work on a full pool. Default true.
	Preemptible *bool `json:"preemptible,omitempty"`
}

// PreviewSandboxRequest is the body of POST /v1/sandboxes/preview: a create
// request, and how many sandboxes like it to ask about.
type PreviewSandboxRequest struct {
	CreateSandboxRequest
	WorkspaceID string `json:"workspaceId,omitempty"`
	// Count is how many identical sandboxes to ask about, 1 to
	// MaxPreviewCount. 0 means 1.
	Count int `json:"count,omitempty"`
}

// MaxPreviewCount is the largest count a preview answers for.
const MaxPreviewCount = 1000

// SandboxPreview is what POST /v1/sandboxes would do now with the same body,
// sent Count times. Nothing is created, queued, reserved or audited, and the
// answer can change by the time the sandboxes are created.
type SandboxPreview struct {
	StorageLocality *StorageLocality `json:"storageLocality,omitempty"`
	Count           int              `json:"count"`
	// Accepted is how many of the Count requests would be accepted: 0 when
	// placement or a per-request quota refuses them, fewer than Count when a
	// queue limit is reached part way.
	Accepted int `json:"accepted"`
	// StartNow estimates how many accepted sandboxes could start at once:
	// it counts the tenant's concurrency quotas and the free slots and
	// capacity of every pool that could take one now, an external pool held
	// for overflow included, but not other tenants' queued work. The rest
	// wait in the queue.
	StartNow int `json:"startNow"`
	// Refusal is the error POST /v1/sandboxes would return for the first
	// request past Accepted.
	Refusal *Error `json:"refusal,omitempty"`
	// Waits says why accepted sandboxes beyond StartNow would wait.
	Waits string `json:"waits,omitempty"`
	// Resolved is the request after operator defaults and the profile apply.
	Resolved ResolvedSandbox `json:"resolved"`
	// Decision is the placement decision for one sandbox of this request.
	Decision *PlacementDecision `json:"decision"`
}

// ResolvedSandbox is what a create request asks for once defaults apply.
type ResolvedSandbox struct {
	Template              string    `json:"template,omitempty"`
	Profile               string    `json:"profile,omitempty"`
	Resources             Resources `json:"resources"`
	Capabilities          []string  `json:"capabilities,omitempty"`
	PreferredCapabilities []string  `json:"preferredCapabilities,omitempty"`
	Classification        string    `json:"classification"`
	TTLSeconds            int       `json:"ttlSeconds"`
	ProjectID             string    `json:"projectId"`
}

// UpdateSandboxRequest is the body of PATCH /v1/sandboxes/{id}.
type UpdateSandboxRequest struct {
	Labels             map[string]string `json:"labels,omitempty"`
	TTLSeconds         *int              `json:"ttlSeconds,omitempty"`
	IdleTimeoutSeconds *int              `json:"idleTimeoutSeconds,omitempty"`
	MaxRunSeconds      *int              `json:"maxRunSeconds,omitempty"`
	MaxPausedSeconds   *int              `json:"maxPausedSeconds,omitempty"`
	Preemptible        *bool             `json:"preemptible,omitempty"`
}

// Sandbox is an isolated compute environment.
type Sandbox struct {
	ID                    string            `json:"id"`
	OrgID                 string            `json:"orgId"`
	ProjectID             string            `json:"projectId"`
	Status                SandboxStatus     `json:"status"`
	StatusReason          string            `json:"statusReason,omitempty"`
	Template              string            `json:"template,omitempty"`
	Profile               string            `json:"profile,omitempty"`
	Resources             Resources         `json:"resources"`
	Capabilities          []string          `json:"capabilities,omitempty"`
	PreferredCapabilities []string          `json:"preferredCapabilities,omitempty"`
	Classification        string            `json:"classification"`
	Placement             *Placement        `json:"placement,omitempty"`
	Pool                  string            `json:"pool,omitempty"`
	Adapter               string            `json:"adapter,omitempty"`
	Trust                 string            `json:"trust,omitempty"`
	Region                string            `json:"region,omitempty"`
	Labels                map[string]string `json:"labels,omitempty"`
	Metadata              Metadata          `json:"metadata,omitempty"`
	WorkspaceID           string            `json:"workspaceId,omitempty"`
	EnvKeys               []string          `json:"envKeys,omitempty"`
	Priority              int               `json:"priority"`
	TTLSeconds            int               `json:"ttlSeconds,omitempty"`
	ExpiresAt             *time.Time        `json:"expiresAt,omitempty"`
	// IdleTimeoutSeconds is the idle auto-stop threshold (0: off).
	IdleTimeoutSeconds int `json:"idleTimeoutSeconds,omitempty"`
	// LastActivityAt is the last exec, file, port or keepalive call.
	LastActivityAt *time.Time `json:"lastActivityAt,omitempty"`
	// IdledAt is set while the sandbox is stopped or paused for being idle;
	// the next exec, file, port or keepalive call wakes it.
	IdledAt *time.Time `json:"idledAt,omitempty"`
	// MaxRunSeconds and MaxPausedSeconds are the lifecycle limits in force
	// (0: off); see CreateSandboxRequest.
	MaxRunSeconds    int `json:"maxRunSeconds,omitempty"`
	MaxPausedSeconds int `json:"maxPausedSeconds,omitempty"`
	// Preemptible reports whether the scheduler may pause this sandbox to make
	// room on a full pool (pools with a preemption policy only).
	Preemptible bool `json:"preemptible"`
	// PausedAt is when the sandbox last paused or stopped.
	PausedAt *time.Time `json:"pausedAt,omitempty"`
	// SlotReleased is true while a paused sandbox holds no pool slot: its pool
	// checkpoints on pause (lifecycle.pause-checkpoint).
	SlotReleased bool `json:"slotReleased,omitempty"`
	// ResumeRequestedAt is set while a resume waits for a free slot.
	ResumeRequestedAt *time.Time         `json:"resumeRequestedAt,omitempty"`
	FromSnapshot      string             `json:"fromSnapshot,omitempty"`
	Attempts          int                `json:"attempts"`
	CreatedBy         string             `json:"createdBy"`
	CreatedAt         time.Time          `json:"createdAt"`
	UpdatedAt         time.Time          `json:"updatedAt"`
	StartedAt         *time.Time         `json:"startedAt,omitempty"`
	EndedAt           *time.Time         `json:"endedAt,omitempty"`
	Decision          *PlacementDecision `json:"decision,omitempty"`
}

// PlacementDecision explains where a sandbox was placed and why.
type PlacementDecision struct {
	Pool        string                `json:"pool,omitempty"`
	Strategy    string                `json:"strategy"`
	External    string                `json:"external"`
	Outcome     string                `json:"outcome"` // placed | waiting | rejected
	Reason      string                `json:"reason"`
	Policies    []string              `json:"policies"`
	Candidates  []CandidateEvaluation `json:"candidates"`
	Selected    *RuntimeSelection     `json:"selected,omitempty"`
	EvaluatedAt time.Time             `json:"evaluatedAt"`
	// RequiredAttestations is what the policies, the classification and the
	// request together required of a pool.
	RequiredAttestations []string `json:"requiredAttestations,omitempty"`
}

// CandidateEvaluation is the verdict for one pool during placement.
type CandidateEvaluation struct {
	Pool             string   `json:"pool"`
	Trust            string   `json:"trust"`
	Eligible         bool     `json:"eligible"`
	HasCapacity      bool     `json:"hasCapacity"`
	EstimatedCost    float64  `json:"estimatedCostPerHour"`
	CostCurrency     string   `json:"costCurrency,omitempty"`
	Rank             int      `json:"rank,omitempty"`
	UnmetPreferences []string `json:"unmetPreferences,omitempty"`
	Reasons          []string `json:"reasons,omitempty"`
}

// ExecRequest runs a command in a sandbox. Command is run by /bin/sh -c;
// Args, when set, is executed directly without a shell.
type ExecRequest struct {
	Command        string            `json:"command,omitempty"`
	Args           []string          `json:"args,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	Cwd            string            `json:"cwd,omitempty"`
	Stdin          string            `json:"stdin,omitempty"`
	TimeoutSeconds int               `json:"timeoutSeconds,omitempty"`
}

// ExecResult is the outcome of a completed command.
type ExecResult struct {
	ExitCode   int    `json:"exitCode"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	DurationMs int64  `json:"durationMs"`
	Truncated  bool   `json:"truncated,omitempty"`
}

// ExecEvent is one server-sent event of a streamed command.
type ExecEvent struct {
	Stream   string `json:"stream,omitempty"` // stdout | stderr
	Data     string `json:"data,omitempty"`
	ExitCode *int   `json:"exitCode,omitempty"`
	Error    string `json:"error,omitempty"`
}

// FileInfo describes a file inside a sandbox.
type FileInfo struct {
	Path    string    `json:"path"`
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	Mode    string    `json:"mode"`
	IsDir   bool      `json:"isDir"`
	ModTime time.Time `json:"modTime"`
}

// Snapshot captures sandbox state for restore or fork.
type Snapshot struct {
	ID        string    `json:"id"`
	SandboxID string    `json:"sandboxId"`
	OrgID     string    `json:"orgId"`
	ProjectID string    `json:"projectId"`
	Pool      string    `json:"pool"`
	Kind      string    `json:"kind"` // disk | memory
	Status    string    `json:"status"`
	SizeBytes int64     `json:"sizeBytes,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	CreatedBy string    `json:"createdBy"`
}

// CreateSnapshotRequest is the body of POST /v1/sandboxes/{id}/snapshots.
type CreateSnapshotRequest struct {
	Kind string `json:"kind,omitempty"` // disk (default) | memory
}

// PortRequest selects a sandbox service port and access mode.
type PortRequest struct {
	Port       int    `json:"port"`
	Mode       string `json:"mode,omitempty"`
	TTLSeconds int    `json:"ttlSeconds,omitempty"`
}

// PortURL is a reachable address for a sandbox service port.
type PortURL struct {
	Port      int        `json:"port"`
	URL       string     `json:"url"`
	Mode      string     `json:"mode,omitempty"`
	Pool      string     `json:"pool,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

// Quota limits. Zero means unlimited at that level.
type Quota struct {
	MaxActiveSandboxes int   `json:"maxActiveSandboxes,omitempty"`
	MaxQueued          int   `json:"maxQueued,omitempty"`
	MaxCPU             int   `json:"maxCPU,omitempty"`
	MaxMemoryMiB       int   `json:"maxMemoryMiB,omitempty"`
	MaxDiskGiB         int   `json:"maxDiskGiB,omitempty"`
	MaxTTLSeconds      int   `json:"maxTTLSeconds,omitempty"`
	MaxSnapshots       int   `json:"maxSnapshots,omitempty"`
	MaxStorageBytes    int64 `json:"maxStorageBytes,omitempty"`
}

// QuotaUsage is the current consumption counted against a quota.
type QuotaUsage struct {
	ActiveSandboxes int `json:"activeSandboxes"`
	Queued          int `json:"queued"`
	CPU             int `json:"cpu"`
	MemoryMiB       int `json:"memoryMiB"`
	DiskGiB         int `json:"diskGiB"`
	Snapshots       int `json:"snapshots"`
}

// QuotaReport pairs limits with usage for an organization and project.
type QuotaReport struct {
	OrgID        string      `json:"orgId"`
	ProjectID    string      `json:"projectId,omitempty"`
	OrgQuota     Quota       `json:"orgQuota"`
	OrgUsage     QuotaUsage  `json:"orgUsage"`
	ProjectQuota *Quota      `json:"projectQuota,omitempty"`
	ProjectUsage *QuotaUsage `json:"projectUsage,omitempty"`
}

// Organization is a tenant.
type Organization struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Suspended bool      `json:"suspended"`
	Quota     Quota     `json:"quota"`
	CreatedAt time.Time `json:"createdAt"`
}

// Project groups sandboxes and keys within an organization.
type Project struct {
	ID        string    `json:"id"`
	OrgID     string    `json:"orgId"`
	Name      string    `json:"name"`
	Quota     Quota     `json:"quota"`
	CreatedAt time.Time `json:"createdAt"`
}

// APIKey is a scoped credential. The secret is returned only once on creation.
type APIKey struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	OrgID      string     `json:"orgId,omitempty"`
	ProjectID  string     `json:"projectId,omitempty"`
	Scopes     []string   `json:"scopes"`
	CreatedBy  string     `json:"createdBy"`
	CreatedAt  time.Time  `json:"createdAt"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	Revoked    bool       `json:"revoked"`
	// ReplacedBy names the key a rotation issued in place of this one.
	ReplacedBy string `json:"replacedBy,omitempty"`
}

// CreateAPIKeyRequest is the body of POST /v1/api-keys.
type CreateAPIKeyRequest struct {
	Name      string   `json:"name"`
	OrgID     string   `json:"orgId,omitempty"`
	ProjectID string   `json:"projectId,omitempty"`
	Scopes    []string `json:"scopes"`
	TTLHours  int      `json:"ttlHours,omitempty"`
}

// CreateAPIKeyResponse includes the one-time token.
type CreateAPIKeyResponse struct {
	APIKey
	Token string `json:"token"`
	// Replaced is the rotated key's new state, on a rotation.
	Replaced *APIKey `json:"replaced,omitempty"`
}

// UsePoolRequest makes a pool the one new sandboxes go to.
type UsePoolRequest struct {
	// ApproveExternal adds an external pool to the global policy's approved
	// pools (raising its external mode to overflow if it was never).
	ApproveExternal bool `json:"approveExternal,omitempty"`
}

// UsePoolResponse reports what a switch changed.
type UsePoolResponse struct {
	Pool    Pool             `json:"pool"`
	Drained []string         `json:"drained"`
	Policy  *PlacementPolicy `json:"policy,omitempty"` // the global policy, when the switch approved the pool
}

// RotateAPIKeyRequest replaces a key. GraceSeconds keeps the old key valid
// that long (at most a week) so callers can switch without downtime; zero
// revokes it at once.
type RotateAPIKeyRequest struct {
	GraceSeconds int `json:"graceSeconds,omitempty"`
}

// CostModel prices pool consumption for estimates and chargeback.
type CostModel struct {
	Currency      string  `json:"currency,omitempty"`
	CPUHour       float64 `json:"cpuHour,omitempty"`
	MemoryGiBHour float64 `json:"memoryGiBHour,omitempty"`
	DiskGiBHour   float64 `json:"diskGiBHour,omitempty"`
	SandboxHour   float64 `json:"sandboxHour,omitempty"`
}

// HasRates reports whether the model has a positive configured rate.
func (c CostModel) HasRates() bool {
	return c.CPUHour > 0 || c.MemoryGiBHour > 0 || c.DiskGiBHour > 0 || c.SandboxHour > 0
}

// PricedCurrency identifies comparable estimates. A currency without any rates
// cannot distinguish an unpriced pool from a free one.
func (c CostModel) PricedCurrency() string {
	if c.HasRates() {
		return c.Currency
	}
	return ""
}

// HourlyCost estimates the hourly price of a resource envelope.
func (c CostModel) HourlyCost(r Resources) float64 {
	return c.SandboxHour + float64(r.CPU)*c.CPUHour +
		float64(r.MemoryMiB)/1024*c.MemoryGiBHour + float64(r.DiskGiB)*c.DiskGiBHour
}

// Pool is a registered execution backend instance.
type Pool struct {
	Name           string            `json:"name"`
	Adapter        string            `json:"adapter"`
	Trust          string            `json:"trust"`
	Region         string            `json:"region,omitempty"`
	Labels         map[string]string `json:"labels,omitempty"`
	Enabled        bool              `json:"enabled"`
	Draining       bool              `json:"draining"`
	MaxConcurrency int               `json:"maxConcurrency,omitempty"`
	CostModel      CostModel         `json:"costModel"`
	Config         map[string]string `json:"config,omitempty"`
	CredentialRef  string            `json:"credentialRef,omitempty"`
	Source         string            `json:"source"` // config | api
	Capabilities   []string          `json:"capabilities,omitempty"`
	// Attestations are what the operator has recorded about whoever runs
	// this pool: a SOC 2 Type II report, a signed BAA and so on, by name.
	// Placement keeps work that requires one off pools that lack it.
	Attestations map[string]Attestation `json:"attestations,omitempty"`
	// Budget caps the pool's estimated spend. Nil means no budget.
	Budget *Budget `json:"budget,omitempty"`
	// Spend is the estimated spend this month, reported for pools with a
	// budget.
	Spend *PoolSpend `json:"spend,omitempty"`
	// Preemption lets the scheduler pause running sandboxes to make room for
	// waiting work on this pool. Nil or mode "off" never preempts.
	Preemption *Preemption   `json:"preemption,omitempty"`
	Health     *PoolHealth   `json:"health,omitempty"`
	Capacity   *PoolCapacity `json:"capacity,omitempty"`
	Active     int           `json:"active"`
	// Released counts paused sandboxes on the pool that hold no slot.
	Released int `json:"released,omitempty"`
}

// Preemption modes.
const (
	PreemptOff  = "off"
	PreemptIdle = "idle" // only sandboxes with no activity for IdleSeconds (recommended)
	PreemptLRU  = "lru"  // the least recently used running sandbox, busy or not
)

// Preemption is a pool's policy for making room when work waits for a slot.
// Only pools that checkpoint on pause (lifecycle.pause-checkpoint) preempt:
// elsewhere a pause would not free the slot. The victim is paused, keeping
// its memory, and resumes in the queue like any other paused sandbox.
type Preemption struct {
	Mode string `json:"mode"`
	// MinRunSeconds protects a sandbox that started or resumed recently from
	// mode lru, so busy sandboxes do not trade the slot back and forth.
	// Default 600.
	MinRunSeconds int `json:"minRunSeconds,omitempty"`
	// IdleSeconds is how long without activity makes a sandbox a candidate in
	// mode idle. Default 60.
	IdleSeconds int `json:"idleSeconds,omitempty"`
}

// Budget caps what a pool may be estimated to cost.
type Budget struct {
	// Monthly is the ceiling on the pool's estimated spend in a calendar
	// month (UTC), in the cost model's currency. Once the estimate reaches it
	// the pool takes no new sandboxes until the month ends or the budget is
	// raised; sandboxes already there keep running. Zero means no budget.
	Monthly float64 `json:"monthly,omitempty"`
}

// PoolSpend is a pool's estimated spend so far in the current calendar month.
// It comes from the pool's cost model and run times, not a provider invoice.
type PoolSpend struct {
	Month     string  `json:"month"` // for example "2026-11", UTC
	Estimated float64 `json:"estimated"`
	// BudgetReached reports that the pool takes no new sandboxes this month.
	BudgetReached bool `json:"budgetReached"`
}

// BudgetReached reports whether spent has used up the pool's monthly budget.
func (p Pool) BudgetReached(spent float64) bool {
	return p.Budget != nil && p.Budget.Monthly > 0 && spent >= p.Budget.Monthly
}

// PoolHealth is the last observed health of a pool.
type PoolHealth struct {
	Status    string    `json:"status"` // healthy | degraded | unavailable | unknown
	Message   string    `json:"message,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
}

// PoolCapacity is the last observed free capacity of a pool.
type PoolCapacity struct {
	Bounded        bool `json:"bounded"`
	TotalCPU       int  `json:"totalCPU,omitempty"`
	FreeCPU        int  `json:"freeCPU,omitempty"`
	TotalMemoryMiB int  `json:"totalMemoryMiB,omitempty"`
	FreeMemoryMiB  int  `json:"freeMemoryMiB,omitempty"`
	Nodes          int  `json:"nodes,omitempty"`
}

// PlacementPolicy constrains where sandboxes in a scope may run.
// Scope is "global", "org:<id>" or "project:<id>". More specific scopes can
// only narrow security constraints; strategy prefers the most specific value.
type PlacementPolicy struct {
	Storage                *StorageRequirements `json:"storage,omitempty"`
	StoragePreferredRegion string               `json:"storagePreferredRegion,omitempty"`
	Scope                  string               `json:"scope"`
	AllowedPools           []string             `json:"allowedPools,omitempty"`
	DeniedPools            []string             `json:"deniedPools,omitempty"`
	AllowedEgress          []string             `json:"allowedEgress,omitempty"`
	AllowedRegions         []string             `json:"allowedRegions,omitempty"`
	External               string               `json:"external,omitempty"`
	ExternalPools          []string             `json:"externalPools,omitempty"`
	Strategy               string               `json:"strategy,omitempty"`
	MaxCostPerHour         float64              `json:"maxCostPerHour,omitempty"`
	MaxQueueSeconds        int                  `json:"maxQueueSeconds,omitempty"`
	// RequiredAttestations names attestations a pool must hold. Every scope
	// adds to the list; none can remove what a wider scope requires.
	RequiredAttestations []string  `json:"requiredAttestations,omitempty"`
	UpdatedAt            time.Time `json:"updatedAt"`
	UpdatedBy            string    `json:"updatedBy,omitempty"`
}

// Classification is an operator-defined data sensitivity level.
type Classification struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// External is the most permissive external mode this class allows.
	External string `json:"external"`
	// RequiredAttestations names attestations a pool must hold to take data
	// of this class, for example "soc2-type2" and "hipaa-baa".
	RequiredAttestations []string `json:"requiredAttestations,omitempty"`
}

// Attestation is the operator's record that whoever runs a pool holds a
// certification or agreement. Differently stores it and filters placement on
// it; it does not verify the claim.
type Attestation struct {
	// Evidence says where the proof is: a trust-center URL, a report or
	// contract reference.
	Evidence string `json:"evidence,omitempty"`
	// ValidUntil is when the attestation stops counting, for example the end
	// of an audit report's bridge period. Unset never expires.
	ValidUntil *time.Time `json:"validUntil,omitempty"`
	// RecordedBy and RecordedAt say who declared it through the API and when.
	RecordedBy string     `json:"recordedBy,omitempty"`
	RecordedAt *time.Time `json:"recordedAt,omitempty"`
}

// ValidAttestationName reports whether s can name an attestation: 1 to 63
// lowercase letters, digits, '.', '_' or '-', starting with a letter or digit.
// Names are the operator's own; "soc2-type2", "iso27001", "hipaa-baa" and
// "gdpr-dpa" are the conventional ones.
func ValidAttestationName(s string) bool {
	if s == "" || len(s) > 63 {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case i > 0 && (r == '.' || r == '_' || r == '-'):
		default:
			return false
		}
	}
	return true
}

// MissingAttestations returns the required attestations the pool does not
// hold at now, in the order given. An expired one is reported with the day it
// expired, so a placement explanation says why it no longer counts.
func (p Pool) MissingAttestations(required []string, now time.Time) []string {
	var out []string
	for _, name := range required {
		a, ok := p.Attestations[name]
		switch {
		case !ok:
			out = append(out, name)
		case a.ValidUntil != nil && !now.Before(*a.ValidUntil):
			out = append(out, name+" (expired "+a.ValidUntil.UTC().Format(time.DateOnly)+")")
		}
	}
	return out
}

// Profile is a named resource preset.
type Profile struct {
	Name         string    `json:"name"`
	Resources    Resources `json:"resources"`
	Template     string    `json:"template,omitempty"`
	Capabilities []string  `json:"capabilities,omitempty"`
}

// Template is a bootable image known to one or more pools.
type Template struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Pools restricts the template to these pools; empty means any pool.
	Pools []string `json:"pools,omitempty"`
	// Images maps a pool name to that backend's own image (an OpenSandbox
	// image or template, a Daytona or Freestyle snapshot), so one template
	// name can be placed on any pool listed here. When set, only those pools
	// can run the template.
	Images map[string]string `json:"images,omitempty"`
	// Source says where the template is defined: "config" for the server's
	// configuration file, "api" for one set through the admin API. The config
	// file wins when both define a name, and the API does not change a
	// template the config file declares.
	Source string `json:"source,omitempty"`
	// UpdatedAt and UpdatedBy record the last change made through the API.
	UpdatedAt *time.Time `json:"updatedAt,omitempty"`
	UpdatedBy string     `json:"updatedBy,omitempty"`
}

// Where a template is defined.
const (
	TemplateSourceConfig = "config"
	TemplateSourceAPI    = "api"
)

// PutTemplateRequest sets a template through the admin API. It merges into
// the stored template: every image named here is added or replaced and the
// others stay, so a call can add one provider without restating the rest. A
// field left out is left as it was. Removing an image or the template is a
// separate, explicit call.
type PutTemplateRequest struct {
	Description *string `json:"description,omitempty"`
	// Pools replaces the list of pools the template is restricted to; an
	// empty list removes the restriction.
	Pools *[]string `json:"pools,omitempty"`
	// Images maps a pool name to the image or snapshot its backend boots.
	Images map[string]string `json:"images,omitempty"`
}

// Offers reports whether pool can run the template, with the reason if not.
func (t Template) Offers(pool string) (bool, string) {
	if len(t.Pools) > 0 && !slices.Contains(t.Pools, pool) {
		return false, "template " + t.Name + " is not offered on this pool"
	}
	if len(t.Images) > 0 && t.Images[pool] == "" {
		return false, "template " + t.Name + " has no image for this pool"
	}
	return true, ""
}

// ImageFor returns what the backend of pool should boot for this template:
// the pool's own image when one is mapped, otherwise the template name.
func (t Template) ImageFor(pool string) string {
	if img := t.Images[pool]; img != "" {
		return img
	}
	return t.Name
}

// Secret is a provider credential stored in Differently. Its value is
// write-only: the API returns only a fingerprint and which pools use it.
type Secret struct {
	Name        string    `json:"name"`
	Fingerprint string    `json:"fingerprint"`
	CreatedAt   time.Time `json:"createdAt"`
	CreatedBy   string    `json:"createdBy"`
	UpdatedAt   time.Time `json:"updatedAt"`
	UpdatedBy   string    `json:"updatedBy"`
	UsedBy      []string  `json:"usedBy"`
}

// PutSecretRequest stores or replaces a secret's value.
type PutSecretRequest struct {
	Value string `json:"value"`
}

// Health statuses of a stack and its components.
const (
	HealthHealthy     = "healthy"
	HealthDegraded    = "degraded" // answers, but reports that it is not ready
	HealthUnavailable = "unavailable"
	HealthUnknown     = "unknown" // not probed yet
)

// Stack kinds.
const (
	StackOpenWork = "openwork" // components named after OpenWork's services get its health routes
	StackCustom   = "custom"
)

// Stack is an application deployment that Differently watches: the services
// that make it up and where each one answers for its health. Differently
// probes them; it does not deploy or change them.
type Stack struct {
	Name       string           `json:"name"`
	Kind       string           `json:"kind"`
	Components []StackComponent `json:"components"`
	CreatedAt  time.Time        `json:"createdAt"`
	CreatedBy  string           `json:"createdBy"`
	UpdatedAt  time.Time        `json:"updatedAt"`
	UpdatedBy  string           `json:"updatedBy"`
	// Health is the worst state among the components that are not optional.
	Health *StackHealth `json:"health,omitempty"`
}

// StackComponent is one service of a stack.
type StackComponent struct {
	Name string `json:"name"`
	// Role says which service this is. In an openwork stack the roles
	// den-api, den-web, gateway, den-gateway, workbot and headless-runner
	// fill in HealthPath and ReadyPath when they are empty.
	Role string `json:"role,omitempty"`
	// URL is the service's base URL as this server reaches it.
	URL string `json:"url"`
	// HealthPath answers 2xx while the service is up. Default /health.
	HealthPath string `json:"healthPath,omitempty"`
	// ReadyPath answers 2xx while the service can take work. Empty skips it.
	ReadyPath string `json:"readyPath,omitempty"`
	// CredentialRef is a bearer token sent with the probes, as env:NAME,
	// file:/path or secret:name. Most health routes need none.
	CredentialRef string `json:"credentialRef,omitempty"`
	// Optional keeps this component's failures out of the stack's health.
	Optional bool             `json:"optional,omitempty"`
	Health   *ComponentHealth `json:"health,omitempty"`
}

// ComponentHealth is the last probe of a component by the replica that
// answered the request.
type ComponentHealth struct {
	Status  string `json:"status"` // healthy | degraded | unavailable | unknown
	Message string `json:"message,omitempty"`
	// Version is what the health route reported as its version or build.
	Version   string    `json:"version,omitempty"`
	LatencyMs int64     `json:"latencyMs"`
	CheckedAt time.Time `json:"checkedAt"`
	// Since is when this replica first saw the current status.
	Since time.Time `json:"since"`
}

// StackHealth is a stack's overall state.
type StackHealth struct {
	Status    string    `json:"status"`
	Message   string    `json:"message,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
}

// PutStackRequest registers or replaces a stack.
type PutStackRequest struct {
	Kind       string           `json:"kind,omitempty"`
	Components []StackComponent `json:"components"`
}

// AuditEvent is one entry of the tamper-evident audit chain.
type AuditEvent struct {
	Seq       int64             `json:"seq"`
	Time      time.Time         `json:"time"`
	Actor     string            `json:"actor"`
	OrgID     string            `json:"orgId,omitempty"`
	ProjectID string            `json:"projectId,omitempty"`
	Action    string            `json:"action"`
	Resource  string            `json:"resource"`
	Outcome   string            `json:"outcome"`
	Details   map[string]string `json:"details,omitempty"`
	RequestID string            `json:"requestId,omitempty"`
	PrevHash  string            `json:"prevHash"`
	Hash      string            `json:"hash"`
}

// PoolUsageDetails describes currently running sandboxes among the records
// selected for a pool usage row. Resources are requested sizes, not telemetry.
type PoolUsageDetails struct {
	Running        int        `json:"running"`
	Resources      Resources  `json:"resources"`
	HourlyEstimate float64    `json:"hourlyEstimate"`
	CostModel      *CostModel `json:"costModel,omitempty"`
}

// UsageLine is one aggregated usage row.
type UsageLine struct {
	Key              string  `json:"key"`
	Sandboxes        int     `json:"sandboxes"`
	CPUSeconds       float64 `json:"cpuSeconds"`
	MemoryGiBSeconds float64 `json:"memoryGiBSeconds"`
	RunSeconds       float64 `json:"runSeconds"`
	QueueSeconds     float64 `json:"queueSeconds"`
	EstimatedCost    float64 `json:"estimatedCost"`
	// CostCurrency is set only if all included records have priced models in one currency.
	CostCurrency string            `json:"costCurrency,omitempty"`
	PoolDetails  *PoolUsageDetails `json:"poolDetails,omitempty"`
}

// UsageReport aggregates usage over a time window.
type UsageReport struct {
	From    time.Time   `json:"from"`
	To      time.Time   `json:"to"`
	GroupBy string      `json:"groupBy"`
	Lines   []UsageLine `json:"lines"`
	Total   UsageLine   `json:"total"`
	Note    string      `json:"note"`
}

// List is a paginated collection.
type List[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"nextCursor,omitempty"`
}

// VersionInfo is returned by GET /version.
type VersionInfo struct {
	Version      string `json:"version"`
	Commit       string `json:"commit"`
	APIVersion   string `json:"apiVersion"`
	Installation string `json:"installation"`
}
