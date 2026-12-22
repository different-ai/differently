// Wire types for the Differently /v1 API. They mirror pkg/api in the server.
// Timestamps are RFC 3339 strings exactly as the server sends them.

/** Lifecycle state of a sandbox. `terminated` and `failed` are terminal. */
export type SandboxStatus =
  | "queued"
  | "provisioning"
  | "running"
  | "stopped"
  | "pausing"
  | "paused"
  | "terminating"
  | "terminated"
  | "failed";

/** How far a sandbox may be placed outside private pools, most restrictive first. */
export type ExternalMode = "never" | "overflow" | "allowed";

export type PlacementStrategy = "private-first" | "cost" | "spread";

/** Feature names a sandbox can require. Unknown names are rejected by the server. */
export type SandboxCapability =
  | "exec"
  | "exec.stream"
  | "files"
  | "lifecycle.stop-start"
  | "lifecycle.pause-resume"
  | "snapshots.disk"
  | "snapshots.memory"
  | "fork"
  | "persistence.disk"
  | "ports.expose"
  | "ports.local"
  | "ssh"
  | "pty"
  | "lifecycle.pause-checkpoint"
  | "workspace.restore"
  | "network.egress-control"
  | "gpu"
  | "arch.amd64"
  | "arch.arm64"
  | "isolation.microvm"
  | "isolation.container"
  | "isolation.gvisor"
  | (string & {});

/** Operator-configured installation demo gallery. */
export interface DemoCatalog {
  version: 1;
  browserGateway: boolean;
  verification?: Record<string, Record<string, { image: string; requirements: string[]; evidence?: string }>>;
  demos: {
    id: string;
    title: string;
    kind: "sandbox" | "integration";
    description?: string;
    enabled?: boolean;
    hidden?: boolean;
    recommended?: boolean;
    template?: string;
    profile?: string;
    resources?: Resources;
    capabilities?: string[];
    requirements?: string[];
    ttlSeconds?: number;
    command?: string[];
    actionLabel?: string;
    unavailableReason?: string;
    port?: { number: number; path?: string };
    output?: { path: string; mediaType?: string };
    handoff?: { url?: string; instructions?: string; sample?: string; required?: string[] };
  }[];
}

export interface Resources {
  cpu: number;
  memoryMiB: number;
  diskGiB: number;
}

/** A request-level placement preference. It can only narrow what policy allows. */
export interface Placement {
  strategy?: PlacementStrategy;
  allowedPools?: string[];
  regions?: string[];
  /** Lowers the effective external mode (for example to "never"); it never raises it. */
  external?: ExternalMode;
  /**
   * Attestations a pool must hold to take this sandbox, for example `soc2-type2`.
   * They add to what policies and the classification already require.
   */
  requiredAttestations?: string[];
  allowedEgress?: EgressMode[];
}

export type EgressMode = "none" | "allowlist" | "public";

export interface RuntimeSelection {
  pool: string;
  adapter: string;
  runtimeClass: string;
  region?: string;
  egress: { mode: EgressMode | "unknown"; allow?: string[] };
  effectiveCapabilities: SandboxCapability[];
  unmetPreferences: SandboxCapability[];
}

export interface CreateSandboxParams {
  /**
   * Organization and operator keys must name a project, here or as the
   * client's default (`projectId` option or DIFFERENTLY_PROJECT).
   */
  projectId?: string;
  template?: string;
  profile?: string;
  resources?: Partial<Resources>;
  capabilities?: SandboxCapability[];
  preferredCapabilities?: SandboxCapability[];
  classification?: string;
  placement?: Placement;
  ttlSeconds?: number;
  env?: Record<string, string>;
  labels?: Record<string, string>;
  priority?: number;
  fromSnapshot?: string;
  /** Stop or pause after this many seconds unused (at least 60); the next call wakes it. -1 turns it off. */
  idleTimeoutSeconds?: number;
  /** Pause (or stop) after running this long without a break, busy or not (at least 60). 0 uses the operator default, -1 turns it off. */
  maxRunSeconds?: number;
  /** Delete after staying paused or stopped this long (at least 60). 0 uses the operator default, -1 turns it off. */
  maxPausedSeconds?: number;
  /** false keeps the scheduler from pausing this sandbox to make room on a full pool. Default true. */
  preemptible?: boolean;
  metadata?: Record<string, unknown>;
}

/** Body of POST /v1/sandboxes/preview: a create request, asked about `count` times. */
export interface PreviewSandboxParams extends CreateSandboxParams {
  workspaceId?: string;
  /** How many identical sandboxes to ask about, 1 to 1000. Default 1. */
  count?: number;
}

/**
 * What creating `count` sandboxes like this would do now. Nothing is created,
 * and the answer can change before the sandboxes are created.
 */
export interface SandboxPreview {
  storageLocality?: StorageLocality;
  count: number;
  /** How many requests create would accept: 0 on a refusal, fewer than `count` when a queue limit is reached. */
  accepted: number;
  /** Estimate of how many accepted sandboxes could start at once. The rest wait in the queue. */
  startNow: number;
  /** The error create would return for the first request past `accepted`. */
  refusal?: { code: string; message: string; details?: Record<string, string> };
  /** Why accepted sandboxes beyond `startNow` would wait. */
  waits?: string;
  /** The request after operator defaults and the profile apply. */
  resolved: {
    projectId: string;
    template?: string;
    profile?: string;
    resources: Resources;
    capabilities?: string[];
    preferredCapabilities?: SandboxCapability[];
    classification: string;
    ttlSeconds: number;
  };
  /** The placement decision for one sandbox of this request. */
  decision: PlacementDecision;
}

export interface UpdateSandboxParams {
  /** Labels to merge in. An empty string value removes that label. */
  labels?: Record<string, string>;
  ttlSeconds?: number;
  /** At least 60, or -1 to turn idle auto-stop off. */
  idleTimeoutSeconds?: number;
  maxRunSeconds?: number;
  maxPausedSeconds?: number;
  preemptible?: boolean;
}

export interface ListSandboxesParams {
  projectId?: string;
  /** Operator keys only. */
  orgId?: string;
  status?: SandboxStatus | SandboxStatus[];
  /** Every label must match. */
  labels?: Record<string, string>;
  pool?: string;
  /** Page size, 1-500 (server default 50). */
  limit?: number;
  cursor?: string;
}

export interface SandboxInfo {
  id: string;
  orgId: string;
  projectId: string;
  status: SandboxStatus;
  statusReason?: string;
  template?: string;
  profile?: string;
  resources: Resources;
  capabilities?: string[];
  preferredCapabilities?: SandboxCapability[];
  classification: string;
  placement?: Placement;
  pool?: string;
  adapter?: string;
  trust?: string;
  region?: string;
  labels?: Record<string, string>;
  envKeys?: string[];
  priority: number;
  ttlSeconds?: number;
  expiresAt?: string;
  idleTimeoutSeconds?: number;
  lastActivityAt?: string;
  /** Set while stopped or paused for being idle; the next exec, file, port or keepalive call wakes it. */
  idledAt?: string;
  /** The lifecycle limits in force (absent: off). */
  maxRunSeconds?: number;
  maxPausedSeconds?: number;
  /** Whether the scheduler may pause this sandbox to make room on a full pool. */
  preemptible?: boolean;
  /** When the sandbox last paused or stopped. */
  pausedAt?: string;
  /** True while a paused sandbox holds no pool slot: its pool checkpoints on pause. */
  slotReleased?: boolean;
  /** Set while a resume waits for a free slot. */
  resumeRequestedAt?: string;
  fromSnapshot?: string;
  attempts: number;
  createdBy: string;
  createdAt: string;
  updatedAt: string;
  startedAt?: string;
  endedAt?: string;
  decision?: PlacementDecision;
  metadata?: Record<string, unknown>;
  workspaceId?: string;
}

export interface PlacementDecision {
  selected?: RuntimeSelection;
  pool?: string;
  strategy: string;
  external: string;
  outcome: "placed" | "waiting" | "rejected" | (string & {});
  reason: string;
  policies: string[] | null;
  candidates: CandidateEvaluation[] | null;
  evaluatedAt: string;
  /** What the policies, the classification and the request together required of a pool. */
  requiredAttestations?: string[];
}

export interface CandidateEvaluation {
  pool: string;
  trust: string;
  eligible: boolean;
  unmetPreferences?: SandboxCapability[];
  hasCapacity: boolean;
  estimatedCostPerHour: number;
  costCurrency?: string;
  rank?: number;
  reasons?: string[];
}

/** Response of GET /v1/sandboxes/{id}/placement. */
export interface PlacementExplanation {
  sandboxId: string;
  status: SandboxStatus;
  pool: string;
  trust: string;
  /** The decision recorded when the sandbox was placed, if any. */
  decision: PlacementDecision | null;
  /** For queued sandboxes, what placement would decide right now. */
  current?: PlacementDecision;
}

export interface ExecOptions {
  env?: Record<string, string>;
  cwd?: string;
  stdin?: string;
  timeoutSeconds?: number;
  signal?: AbortSignal;
}

export interface ExecResult {
  exitCode: number;
  stdout: string;
  stderr: string;
  durationMs: number;
  truncated?: boolean;
}

/** One event of a streamed command. */
export type ExecEvent =
  | { type: "stdout" | "stderr"; data: string }
  | { type: "exit"; exitCode: number }
  | { type: "error"; error: string };

export interface FileInfo {
  path: string;
  name: string;
  size: number;
  mode: string;
  isDir: boolean;
  modTime: string;
}

export interface Snapshot {
  id: string;
  sandboxId: string;
  orgId: string;
  projectId: string;
  pool: string;
  kind: "disk" | "memory" | (string & {});
  status: string;
  sizeBytes?: number;
  createdAt: string;
  createdBy: string;
}

export interface PortOptions {
  mode?: "native" | "gateway";
  ttlSeconds?: number;
}

export interface PortUrl {
  port: number;
  url: string;
  mode?: "native" | "gateway";
  pool?: string;
  expiresAt?: string;
}

/** Quota limits. Zero or absent means unlimited at that level. */
export interface Quota {
  maxStorageBytes?: number;
  maxActiveSandboxes?: number;
  maxQueued?: number;
  maxCPU?: number;
  maxMemoryMiB?: number;
  maxDiskGiB?: number;
  maxTTLSeconds?: number;
  maxSnapshots?: number;
}

export interface QuotaUsage {
  activeSandboxes: number;
  queued: number;
  cpu: number;
  memoryMiB: number;
  diskGiB: number;
  snapshots: number;
}

export interface QuotaReport {
  orgId: string;
  projectId?: string;
  orgQuota: Quota;
  orgUsage: QuotaUsage;
  projectQuota?: Quota;
  projectUsage?: QuotaUsage;
}

export interface Organization {
  id: string;
  name: string;
  suspended: boolean;
  quota: Quota;
  createdAt: string;
}

export interface Project {
  id: string;
  orgId: string;
  name: string;
  quota: Quota;
  createdAt: string;
}

export interface CreateProjectParams {
  name: string;
  /** Operator keys only. */
  orgId?: string;
  /** Requires org:admin or an operator key. */
  quota?: Quota;
}

export type ApiKeyScope =
  | "admin"
  | "org:admin"
  | "sandboxes:read"
  | "sandboxes:write"
  | "sandboxes:exec"
  | "projects:write"
  | "keys:write"
  | "usage:read"
  | "audit:read"
  | "policies:write"
  | (string & {});

export interface ApiKey {
  id: string;
  name: string;
  orgId?: string;
  projectId?: string;
  scopes: ApiKeyScope[];
  createdBy: string;
  createdAt: string;
  expiresAt?: string;
  lastUsedAt?: string;
  revoked: boolean;
  /** The key a rotation issued in place of this one. */
  replacedBy?: string;
}

/** A newly created key. `token` is shown only once. */
export interface CreatedApiKey extends ApiKey {
  token: string;
  /** On a rotation, the old key's new state. */
  replaced?: ApiKey;
}

export interface CreateApiKeyParams {
  name: string;
  scopes: ApiKeyScope[];
  orgId?: string;
  projectId?: string;
  ttlHours?: number;
}

export interface CostModel {
  currency?: string;
  cpuHour?: number;
  memoryGiBHour?: number;
  diskGiBHour?: number;
  sandboxHour?: number;
}

export interface PoolHealth {
  status: "healthy" | "degraded" | "unavailable" | "unknown" | (string & {});
  message?: string;
  checkedAt: string;
}

export interface PoolCapacity {
  bounded: boolean;
  totalCPU?: number;
  freeCPU?: number;
  totalMemoryMiB?: number;
  freeMemoryMiB?: number;
  nodes?: number;
}

export interface Pool {
  name: string;
  adapter: string;
  trust: string;
  region?: string;
  labels?: Record<string, string>;
  enabled: boolean;
  draining: boolean;
  maxConcurrency?: number;
  costModel: CostModel;
  config?: Record<string, string>;
  credentialRef?: string;
  source: "config" | "api" | (string & {});
  capabilities?: string[];
  /** What the operator recorded about whoever runs this pool, by attestation name. */
  attestations?: Record<string, Attestation>;
  /** Caps the pool's estimated spend per calendar month. */
  budget?: Budget;
  /** This month's estimated spend, reported for pools with a budget. */
  spend?: PoolSpend;
  health?: PoolHealth;
  capacity?: PoolCapacity;
  /** Lets the scheduler pause running sandboxes to make room for waiting work. Absent or `off`: never. */
  preemption?: Preemption;
  active: number;
  /** Paused sandboxes on the pool that hold no slot. */
  released?: number;
}

/** A ceiling on a pool's estimated spend. */
export interface Budget {
  /**
   * Per calendar month (UTC), in the cost model's currency. Once the estimate reaches
   * it the pool takes no new sandboxes; those already there keep running.
   */
  monthly?: number;
}

/** A pool's estimated spend this month, from its cost model and run times, not an invoice. */
export interface PoolSpend {
  /** For example `2026-11`. */
  month: string;
  estimated: number;
  budgetReached: boolean;
}

/**
 * An operator's record that whoever runs a pool holds a certification or agreement
 * (a SOC 2 Type II report, a signed BAA). Differently filters placement on it and
 * does not verify it.
 */
export interface Attestation {
  /** Where the proof is: a trust-center URL, a report or contract reference. */
  evidence?: string;
  /** When it stops counting (RFC 3339). Absent: it does not expire. */
  validUntil?: string;
  recordedBy?: string;
  recordedAt?: string;
}

export interface Preemption {
  /** `idle`: sandboxes unused for `idleSeconds`; `lru`: the least recently used running sandbox. */
  mode: "off" | "idle" | "lru" | (string & {});
  minRunSeconds?: number;
  idleSeconds?: number;
}

/** Body of POST /v1/admin/pools. Credentials are references, never values. */
export interface CreatePoolParams {
  name: string;
  adapter: string;
  trust?: "private" | "external" | (string & {});
  region?: string;
  labels?: Record<string, string>;
  enabled?: boolean;
  maxConcurrency?: number;
  costModel?: CostModel;
  config?: Record<string, string>;
  /** Attestations the pool holds, by name; `recordedBy` and `recordedAt` are set by the server. */
  attestations?: Record<string, Pick<Attestation, "evidence" | "validUntil">>;
  /** A monthly budget; it needs a `costModel`, which the spend estimate is computed from. */
  budget?: Budget;
  /**
   * Where the credential lives: a server environment variable, a mounted file, or a
   * credential stored in Differently with `admin.secrets.put` (`secret`).
   */
  credentials?: { env?: string; file?: string; secret?: string };
}

export interface UpdatePoolParams {
  enabled?: boolean;
  maxConcurrency?: number;
  costModel?: CostModel;
  region?: string;
  /** API-registered pools only: `env:NAME`, `file:/path` or `secret:name`. */
  credentialRef?: string;
  /** Replaces the pool's preemption policy; `{ mode: "off" }` turns it off. */
  preemption?: Preemption;
  /**
   * API-registered pools only. Replaces the whole set the pool holds, so send the ones
   * to keep as well; `{}` clears it. `recordedBy` and `recordedAt` are set by the server.
   */
  attestations?: Record<string, Pick<Attestation, "evidence" | "validUntil">>;
  /**
   * API-registered pools only. `{ monthly: 0 }` removes the budget. A budget needs a
   * cost model, which the spend estimate is computed from.
   */
  budget?: Budget;
}

/** A provider credential stored in Differently. Its value is never returned. */
export interface Secret {
  name: string;
  fingerprint: string;
  createdAt: string;
  createdBy: string;
  updatedAt: string;
  updatedBy: string;
  /** Pools whose credential is this secret. */
  usedBy: string[];
}

export type HealthStatus = "healthy" | "degraded" | "unavailable" | "unknown" | (string & {});

/** The last probe of a stack component by the replica that answered. */
export interface ComponentHealth {
  /** `degraded` means the service is up but reports that it is not ready. */
  status: HealthStatus;
  message?: string;
  /** The version or build the health route reported. */
  version?: string;
  latencyMs: number;
  checkedAt: string;
  /** When this replica first saw the current status. */
  since: string;
}

/** One service of a watched stack. */
export interface StackComponent {
  name: string;
  /** In an `openwork` stack: den-api, den-web, gateway, den-gateway, workbot or headless-runner. */
  role?: string;
  /** The service's base URL as the Differently server reaches it. */
  url: string;
  healthPath?: string;
  readyPath?: string;
  /** A bearer token sent with the probes: `env:NAME`, `file:/path` or `secret:name`. */
  credentialRef?: string;
  /** Keeps this component's failures out of the stack's health. */
  optional?: boolean;
  health?: ComponentHealth;
}

/** A component to watch. `name` defaults to `role`; the paths default by role in an `openwork` stack. */
export type StackComponentParams = Omit<StackComponent, "name" | "health"> & { name?: string };

/** An application deployment Differently watches. It probes the components; it never changes them. */
export interface Stack {
  name: string;
  kind: "openwork" | "custom" | (string & {});
  components: StackComponent[];
  createdAt: string;
  createdBy: string;
  updatedAt: string;
  updatedBy: string;
  /** The worst state among the components that are not optional. */
  health?: { status: HealthStatus; message?: string; checkedAt: string };
}

export interface PutStackParams {
  kind?: "openwork" | "custom";
  components: StackComponentParams[];
}

/** The result of sending new sandboxes to a pool. */
export interface UsePoolResult {
  pool: Pool;
  /** Pools drained by the switch; their running sandboxes stay. */
  drained: string[];
  /** The global policy, when the switch approved an external pool. */
  policy?: PlacementPolicy;
}

/** A pool as tenants see it: no config or credentials. */
export interface PoolCapabilities {
  pool: string;
  adapter: string;
  trust: string;
  region?: string;
  /** Whether placement may send new sandboxes here: enabled and not draining. */
  enabled: boolean;
  /**
   * The pool is enabled but drained: it takes no new sandboxes and those
   * running stay. False for a disabled pool, so `enabled` and `draining` both
   * false means disabled. Older servers leave it out.
   */
  draining?: boolean;
  health: string;
  capabilities: string[] | null;
  /** Names of the attestations the pool currently holds. */
  attestations?: string[];
}

/** Scope is "global", "org:<id>" or "project:<id>". */
export interface PlacementPolicy {
  allowedEgress?: EgressMode[];
  storage?: StorageRequirements;
  storagePreferredRegion?: string;
  scope: string;
  allowedPools?: string[];
  deniedPools?: string[];
  allowedRegions?: string[];
  external?: ExternalMode;
  externalPools?: string[];
  strategy?: PlacementStrategy;
  maxCostPerHour?: number;
  maxQueueSeconds?: number;
  /** Attestations a pool must hold. Every scope adds to the list; none can remove one. */
  requiredAttestations?: string[];
  updatedAt: string;
  updatedBy?: string;
}

export type PlacementPolicyParams = Omit<PlacementPolicy, "scope" | "updatedAt" | "updatedBy">;

export interface Classification {
  name: string;
  description?: string;
  /** The most permissive external mode this class allows. */
  external: ExternalMode;
  /** Attestations a pool must hold to take data of this class. */
  requiredAttestations?: string[];
}

export interface Profile {
  name: string;
  resources: Resources;
  template?: string;
  capabilities?: string[];
}

export interface Template {
  name: string;
  description?: string;
  pools?: string[];
  /** Each pool's own image for this template, by pool name. */
  images?: Record<string, string>;
  /** Where it is defined: the server's config file, or the admin API. The config file wins a shared name. */
  source?: "config" | "api";
  /** The last change made through the API. */
  updatedAt?: string;
  updatedBy?: string;
}

/** What `admin.templates.set` changes. A field left out is left as it was. */
export interface SetTemplateParams {
  description?: string;
  /** Replaces the pools the template is restricted to; `[]` removes the restriction. */
  pools?: string[];
  /** Pool name to the image or snapshot its backend boots. Added to, or replacing, what is stored. */
  images?: Record<string, string>;
}

export interface AuditEvent {
  seq: number;
  time: string;
  actor: string;
  orgId?: string;
  projectId?: string;
  action: string;
  resource: string;
  outcome: string;
  details?: Record<string, string>;
  requestId?: string;
  prevHash: string;
  hash: string;
}

export interface ListAuditEventsParams {
  resource?: string;
  action?: string;
  /** Return events with a sequence number greater than this. */
  afterSeq?: number;
  /** Return events with a sequence number lower than this. */
  beforeSeq?: number;
  /**
   * "desc" returns the newest events first; the page's nextCursor is then the
   * beforeSeq of the next, older page. Default "asc".
   */
  order?: "asc" | "desc";
  /** Page size, 1-1000 (server default 100). */
  limit?: number;
  /** Operator keys only. */
  orgId?: string;
}

export interface AuditVerifyResult {
  ok: boolean;
  events: number;
  brokenAt?: number;
  problem?: string;
  headHash?: string;
}

export interface PoolUsageDetails {
  running: number;
  /** Requested resources of currently running sandboxes in this usage row. */
  resources: Resources;
  hourlyEstimate: number;
  costModel?: CostModel;
}

export interface UsageLine {
  key: string;
  sandboxes: number;
  cpuSeconds: number;
  memoryGiBSeconds: number;
  runSeconds: number;
  queueSeconds: number;
  estimatedCost: number;
  /** Set when all records have configured rates in one currency. */
  costCurrency?: string;
  poolDetails?: PoolUsageDetails;
}

export interface UsageReport {
  from: string;
  to: string;
  groupBy: string;
  lines: UsageLine[] | null;
  total: UsageLine;
  note: string;
}

export interface UsageParams {
  from?: Date | string;
  to?: Date | string;
  groupBy?: "pool" | "project" | "org" | "trust";
  /** Operator keys only. */
  orgId?: string;
}

export interface TrustPool {
  name: string;
  adapter: string;
  trust: string;
  enabled: boolean;
  draining: boolean;
  region?: string;
  /** The backend runtime's isolation as its adapter reports it. */
  isolation?: string;
  endpoint?: string;
  credentialRef?: string;
  approvedForExternalPlacement: boolean;
  health: string;
}

export interface TrustPlacement {
  sandboxId: string;
  orgId: string;
  pool: string;
  classification: string;
  createdBy: string;
  placedAt: string;
  reason: string;
}

export interface TrustReport {
  generatedAt: string;
  installation: string;
  version: string;
  telemetry: string;
  controlPlane: Record<string, string>;
  pools: TrustPool[] | null;
  globalPolicy: PlacementPolicy;
  scopedPolicies: PlacementPolicy[] | null;
  classifications: Classification[] | null;
  placementsByPool: UsageLine[] | null;
  recentExternalPlacements: TrustPlacement[] | null;
  recentAdminActions: AuditEvent[] | null;
  auditChain: AuditVerifyResult;
  limitations: string[];
}

export interface CreateOrganizationParams {
  name: string;
  quota?: Quota;
  /** Also create a project with this name. */
  defaultProject?: string;
}

export interface CreateOrganizationResult {
  organization: Organization;
  project?: Project;
}

export interface UpdateOrganizationParams {
  name?: string;
  quota?: Quota;
}

export interface SuspendOrganizationParams {
  /** Also terminate the organization's live sandboxes. */
  terminate?: boolean;
  reason?: string;
}

export interface SuspendOrganizationResult {
  organization: Organization;
  terminated: number;
}

/** Response of GET /v1/me. */
export interface Principal {
  keyId: string;
  orgId: string;
  projectId: string;
  scopes: ApiKeyScope[];
  operator: boolean;
}

export interface VersionInfo {
  version: string;
  commit: string;
  apiVersion: string;
  installation: string;
}

/** One page of a paginated list. Pass `nextCursor` back to get the next page. */
export interface Page<T> {
  items: T[];
  nextCursor?: string;
}

export interface WorkspaceManifest {
  version: 1;
  files: { path: string; size: number; mode: number; sha256: string }[];
}

export interface WorkspaceSeedRef { name: string; version: string }
export interface WorkspaceSeed extends WorkspaceSeedRef { manifest: WorkspaceManifest; publishedAt?: string }
export interface WorkspaceSeedUpload {
  seed: WorkspaceSeed;
  uploads?: Record<string, { url: string; headers?: Record<string, string> }>;
}

export interface WorkspaceRequirements {
  capabilities?: SandboxCapability[];
  preferredCapabilities?: SandboxCapability[];
  placement?: Placement;
}

export interface WorkspaceCreateRequest {
  requirements?: WorkspaceRequirements;
  storageId?: string;
  projectId?: string;
  directory: string;
  template: string;
  classification?: string;
  seed?: WorkspaceSeedRef;
  checkpointIntervalSeconds?: number;
  metadata?: Record<string, unknown>;
}

export interface Workspace extends WorkspaceCreateRequest {
  id: string;
  projectId: string;
  generation: number;
  status: "detached" | "ready" | "restoring" | "storage-detached";
  sandboxId?: string;
  operationId?: string;
  checkpoint?: { id: string; generation: number; committedAt: string; uploadedBlobs: number; reusedBlobs: number; uploadedBytes: number; reusedBytes: number };
}

export interface WorkspaceOperationRequest {
  initializeEmpty?: boolean;
  readCopy?: string;
  pool?: string;
  resources?: Partial<Resources>;
  quiesced?: boolean;
  sandboxMetadata?: Record<string, unknown>;
}

export interface WorkspaceOperation {
  readCopy?: string;
  id: string;
  workspaceId: string;
  kind: "attach" | "checkpoint" | "move" | "recover" | "open";
  status: "opening" | "waking" | "capturing" | "submitting" | "restoring" | "fencing" | "activating" | "discarding" | "succeeded" | "failed";
  generation: number;
  sourceSandboxId?: string;
  destinationSandboxId?: string;
  pool?: string;
  checkpointId?: string;
  error?: string;
  createdAt: string;
  finishedAt?: string;
  restoredBytes?: number;
  progress?: string;
  result?: WorkspaceOpenResult;
}

export interface WorkspaceOpenResult {
  sandboxId: string;
  pool: string;
  action: "initialized" | "reused" | "resumed" | "restarted" | "restored";
  statePreserved: "none" | "live" | "memory" | "disk" | "files";
  processesPreserved: boolean;
  checkpointAt?: string;
  selection?: RuntimeSelection;
}

export interface WorkspaceUsage {
  storageId?: string;
  storage?: StorageUsage;
  workspaceId: string;
  projectId: string;
  sandboxId?: string;
  metadata?: Record<string, unknown>;
  files: number;
  logicalBytes: number;
  retainedBytes: number;
  uploadedBytes: number;
  reusedBytes: number;
  restoredBytes: number;
  lastCheckpointAt?: string;
}

export interface StoragePool {
  name: string;
  provider: "azure" | "gcs" | "s3";
  region: string;
  residency?: string[];
  computeRegion?: string;
  ownership: "imported" | "managed";
  enabled: boolean;
}

export interface StorageRequirements {
  pool?: string;
  providers?: string[];
  regions?: string[];
  residency?: string[];
}

export interface StoragePlacementRequest extends StorageRequirements {
  projectId?: string;
  userRegion?: string;
  computePool?: string;
  compute?: CreateSandboxParams;
  coLocation?: "prefer" | "require";
}

export interface StoragePlacementCandidate {
  pool: StoragePool;
  eligible: boolean;
  reasons?: string[];
  computePool?: string;
  computeRegion?: string;
  crossRegion?: boolean;
}

export interface StoragePlacementResult {
  selected?: StoragePlacementCandidate;
  candidates: StoragePlacementCandidate[];
}

export interface StorageLocality {
  computePool: string;
  computeRegion: string;
  storageRegion: string;
  crossRegion?: boolean;
  crossCloud?: boolean;
  options: { mode: "keep" | "move" | "read-only-copy"; pool: StoragePool; eligible: boolean; reasons?: string[] }[];
}

export interface StorageCreateRequest extends StoragePlacementRequest {
  maxBytes?: number;
  ttlSeconds?: number;
  retention?: "retain" | "purge";
  metadata?: Record<string, unknown>;
}

export interface StorageUpdateRequest {
  maxBytes?: number;
  ttlSeconds?: number;
  metadata?: Record<string, unknown>;
}

export interface StorageUsage {
  logicalBytes: number;
  retainedBytes: number;
  reservedBytes: number;
  replicaBytes: number;
  oldCopyBytes: number;
  uploadedBytes: number;
  downloadedBytes: number;
  migratedBytes: number;
}

export interface StorageProjectUsage {
  projectId: string;
  maxBytes: number;
  usage: StorageUsage;
}

export interface StorageCopy {
  id: string;
  pool: StoragePool;
  kind: "replica" | "retired";
  versionId?: string;
  bytes: number;
  verifiedAt: string;
  deleting?: boolean;
}

export interface StorageAllocation {
  id: string;
  projectId: string;
  home: StoragePool;
  requirements: StorageRequirements;
  status: string;
  retention: "retain" | "purge";
  metadata?: Record<string, unknown>;
  createdAt: string;
  expiresAt?: string;
  releasedAt?: string;
  currentVersion?: string;
  lastVerifiedAt?: string;
  workspaceId?: string;
  computePool?: string;
  computeRegion?: string;
  coLocation?: "prefer" | "require";
  crossRegion?: boolean;
  usage: StorageUsage;
  maxBytes: number;
  operation?: StorageOperation;
  copies?: StorageCopy[];
}

export interface StorageVersionRequest {
  manifest: WorkspaceManifest;
  baseVersion?: string;
}

export interface StorageVersion {
  id: string;
  status: string;
  baseVersion?: string;
  manifest?: WorkspaceManifest;
  bytes: number;
  expiresAt: string;
  committedAt?: string;
}

export interface StorageOperation {
  id: string;
  kind: "migrate" | "replica";
  status: string;
  source?: string;
  destination?: string;
  error?: string;
  createdAt: string;
  finishedAt?: string;
}
