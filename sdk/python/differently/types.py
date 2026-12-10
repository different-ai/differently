"""Wire types for the Differently /v1 API.

Records are plain dicts keyed exactly as the server's JSON, typed with
TypedDict so editors can complete them. Timestamps are RFC 3339 strings.
"""

from __future__ import annotations

from dataclasses import dataclass, field
from typing import Any, Dict, Generic, List, Literal, Optional, TypedDict, TypeVar

T = TypeVar("T")


class DemoPort(TypedDict, total=False):
    number: int
    path: str


class DemoOutput(TypedDict, total=False):
    path: str
    mediaType: str


class DemoHandoff(TypedDict, total=False):
    url: str
    instructions: str
    sample: str
    required: List[str]


class DemoVerification(TypedDict, total=False):
    image: str
    requirements: List[str]
    evidence: str


class Demo(TypedDict, total=False):
    id: str
    title: str
    kind: Literal["sandbox", "integration"]
    description: str
    enabled: bool
    hidden: bool
    recommended: bool
    template: str
    profile: str
    resources: Resources
    capabilities: List[str]
    requirements: List[str]
    ttlSeconds: int
    command: List[str]
    actionLabel: str
    unavailableReason: str
    port: DemoPort
    output: DemoOutput
    handoff: DemoHandoff


class DemoCatalog(TypedDict, total=False):
    version: Literal[1]
    demos: List[Demo]
    browserGateway: bool
    verification: Dict[str, Dict[str, DemoVerification]]


SandboxStatus = Literal[
    "queued",
    "provisioning",
    "running",
    "stopped",
    "pausing",
    "paused",
    "terminating",
    "terminated",
    "failed",
]
ExternalMode = Literal["never", "overflow", "allowed"]
EgressMode = Literal["none", "allowlist", "public"]
PlacementStrategy = Literal["private-first", "cost", "spread"]
ExecEventType = Literal["stdout", "stderr", "exit", "error"]


class Resources(TypedDict, total=False):
    cpu: int
    memoryMiB: int
    diskGiB: int


class Placement(TypedDict, total=False):
    """A request-level placement preference. It can only narrow what policy allows."""

    strategy: PlacementStrategy
    allowedPools: List[str]
    regions: List[str]
    allowedEgress: List[EgressMode]
    external: ExternalMode
    requiredAttestations: List[str]
    """Attestations a pool must hold to take this sandbox, for example ``soc2-type2``."""


class RuntimeEgress(TypedDict, total=False):
    mode: Literal["none", "allowlist", "public", "unknown"]
    allow: List[str]


class RuntimeSelection(TypedDict, total=False):
    pool: str
    adapter: str
    runtimeClass: str
    region: str
    egress: RuntimeEgress
    effectiveCapabilities: List[str]
    unmetPreferences: List[str]


class _CandidateRequired(TypedDict):
    pool: str
    trust: str
    eligible: bool
    hasCapacity: bool
    estimatedCostPerHour: float


class CandidateEvaluation(_CandidateRequired, total=False):
    costCurrency: str
    rank: int
    unmetPreferences: List[str]
    reasons: List[str]


class _DecisionRequired(TypedDict):
    strategy: str
    external: str
    outcome: str
    reason: str
    policies: Optional[List[str]]
    candidates: Optional[List[CandidateEvaluation]]
    evaluatedAt: str


class PlacementDecision(_DecisionRequired, total=False):
    selected: RuntimeSelection
    pool: str
    requiredAttestations: List[str]


class _SandboxRequired(TypedDict):
    id: str
    orgId: str
    projectId: str
    status: SandboxStatus
    resources: Resources
    classification: str
    priority: int
    attempts: int
    createdBy: str
    createdAt: str
    updatedAt: str


class SandboxInfo(_SandboxRequired, total=False):
    statusReason: str
    template: str
    profile: str
    capabilities: List[str]
    preferredCapabilities: List[str]
    placement: Placement
    pool: str
    adapter: str
    trust: str
    region: str
    labels: Dict[str, str]
    metadata: Dict[str, Any]
    workspaceId: str
    envKeys: List[str]
    ttlSeconds: int
    expiresAt: str
    idleTimeoutSeconds: int
    lastActivityAt: str
    idledAt: str
    maxRunSeconds: int
    maxPausedSeconds: int
    preemptible: bool
    pausedAt: str
    slotReleased: bool
    resumeRequestedAt: str
    fromSnapshot: str
    startedAt: str
    endedAt: str
    decision: PlacementDecision


class _PlacementExplanationRequired(TypedDict):
    sandboxId: str
    status: SandboxStatus
    pool: str
    trust: str
    decision: Optional[PlacementDecision]


class PlacementExplanation(_PlacementExplanationRequired, total=False):
    current: PlacementDecision


class ResolvedSandbox(TypedDict, total=False):
    projectId: str
    template: str
    profile: str
    resources: Resources
    capabilities: List[str]
    preferredCapabilities: List[str]
    classification: str
    ttlSeconds: int


class PreviewRefusal(TypedDict, total=False):
    code: str
    message: str
    details: Dict[str, str]


class _SandboxPreviewRequired(TypedDict):
    count: int
    accepted: int
    startNow: int
    resolved: ResolvedSandbox
    decision: PlacementDecision


class SandboxPreview(_SandboxPreviewRequired, total=False):
    storageLocality: StorageLocality
    """What creating ``count`` sandboxes like this would do now; nothing is created."""

    refusal: PreviewRefusal
    waits: str

class FileInfo(TypedDict):
    path: str
    name: str
    size: int
    mode: str
    isDir: bool
    modTime: str


class _SnapshotRequired(TypedDict):
    id: str
    sandboxId: str
    orgId: str
    projectId: str
    pool: str
    kind: str
    status: str
    createdAt: str
    createdBy: str


class Snapshot(_SnapshotRequired, total=False):
    sizeBytes: int


class _PortUrlRequired(TypedDict):
    port: int
    url: str


class PortUrl(_PortUrlRequired, total=False):
    mode: Literal["native", "gateway"]
    pool: str
    expiresAt: str


class Quota(TypedDict, total=False):
    maxStorageBytes: int
    """Quota limits. Zero or absent means unlimited at that level."""

    maxActiveSandboxes: int
    maxQueued: int
    maxCPU: int
    maxMemoryMiB: int
    maxDiskGiB: int
    maxTTLSeconds: int
    maxSnapshots: int


class QuotaUsage(TypedDict):
    activeSandboxes: int
    queued: int
    cpu: int
    memoryMiB: int
    diskGiB: int
    snapshots: int


class _QuotaReportRequired(TypedDict):
    orgId: str
    orgQuota: Quota
    orgUsage: QuotaUsage


class QuotaReport(_QuotaReportRequired, total=False):
    projectId: str
    projectQuota: Quota
    projectUsage: QuotaUsage


class Organization(TypedDict):
    id: str
    name: str
    suspended: bool
    quota: Quota
    createdAt: str


class Project(TypedDict):
    id: str
    orgId: str
    name: str
    quota: Quota
    createdAt: str


class _ApiKeyRequired(TypedDict):
    id: str
    name: str
    scopes: List[str]
    createdBy: str
    createdAt: str
    revoked: bool


class ApiKey(_ApiKeyRequired, total=False):
    orgId: str
    projectId: str
    expiresAt: str
    lastUsedAt: str
    replacedBy: str  # the key a rotation issued in place of this one


class _CreatedApiKeyOptional(TypedDict, total=False):
    replaced: ApiKey  # on a rotation, the old key's new state


class CreatedApiKey(ApiKey, _CreatedApiKeyOptional):
    """A newly created key. ``token`` is shown only once."""

    token: str


class CostModel(TypedDict, total=False):
    currency: str
    cpuHour: float
    memoryGiBHour: float
    diskGiBHour: float
    sandboxHour: float


class CredentialRef(TypedDict, total=False):
    """Where a pool's credential lives: a server env var, a mounted file, or a credential
    stored in Differently with ``admin.secrets.put``. Never the value itself."""

    env: str
    file: str
    secret: str


class Secret(TypedDict):
    """A provider credential stored in Differently. Its value is never returned."""

    name: str
    fingerprint: str
    createdAt: str
    createdBy: str
    updatedAt: str
    updatedBy: str
    usedBy: List[str]


class ComponentHealth(TypedDict, total=False):
    """The last probe of a stack component by the replica that answered.

    ``degraded`` means the service is up but reports that it is not ready.
    """

    status: str
    message: str
    version: str
    latencyMs: int
    checkedAt: str
    since: str


class StackComponent(TypedDict, total=False):
    """One service of a watched stack. Only ``url`` is required when registering."""

    name: str
    role: str
    url: str
    healthPath: str
    readyPath: str
    credentialRef: str
    optional: bool
    health: ComponentHealth


class StackHealth(TypedDict, total=False):
    status: str
    message: str
    checkedAt: str


class Stack(TypedDict, total=False):
    """An application deployment Differently watches. It probes the components; it never changes them."""

    name: str
    kind: str
    components: List[StackComponent]
    createdAt: str
    createdBy: str
    updatedAt: str
    updatedBy: str
    health: StackHealth


class UsePoolResult(TypedDict, total=False):
    """What sending new sandboxes to a pool changed."""

    pool: "Pool"
    drained: List[str]
    policy: "PlacementPolicy"


class Attestation(TypedDict, total=False):
    """An operator's record that whoever runs a pool holds a certification or
    agreement. Differently filters placement on it and does not verify it."""

    evidence: str
    validUntil: str
    recordedBy: str
    recordedAt: str


class Budget(TypedDict, total=False):
    """A ceiling on a pool's estimated spend per calendar month."""

    monthly: float


class PoolSpend(TypedDict):
    """A pool's estimated spend this month, from its cost model, not an invoice."""

    month: str
    estimated: float
    budgetReached: bool


class _PoolRequired(TypedDict):
    name: str
    adapter: str
    trust: str
    enabled: bool
    draining: bool
    costModel: CostModel
    source: str
    active: int


class Pool(_PoolRequired, total=False):
    region: str
    labels: Dict[str, str]
    maxConcurrency: int
    config: Dict[str, str]
    credentialRef: str
    capabilities: List[str]
    attestations: Dict[str, Attestation]
    budget: Budget
    spend: PoolSpend
    health: Dict[str, str]
    capacity: Dict[str, object]
    preemption: Dict[str, object]
    released: int


class _PoolCapabilitiesRequired(TypedDict):
    pool: str
    adapter: str
    trust: str
    enabled: bool
    health: str
    capabilities: Optional[List[str]]


class PoolCapabilities(_PoolCapabilitiesRequired, total=False):
    """A pool as tenants see it: no config or credentials.

    ``enabled`` is whether placement may send new sandboxes there (enabled
    and not draining). ``draining`` is true when the pool is enabled but
    drained: it takes no new sandboxes and those running stay. It is false
    for a disabled pool, so both false means disabled.
    """

    region: str
    draining: bool
    attestations: List[str]


class PlacementPolicy(TypedDict, total=False):
    """Scope is "global", "org:<id>" or "project:<id>"."""

    allowedEgress: List[EgressMode]
    storage: StorageRequirements
    storagePreferredRegion: str

    scope: str
    allowedPools: List[str]
    deniedPools: List[str]
    allowedRegions: List[str]
    external: ExternalMode
    externalPools: List[str]
    strategy: PlacementStrategy
    maxCostPerHour: float
    maxQueueSeconds: int
    requiredAttestations: List[str]
    updatedAt: str
    updatedBy: str


class _ClassificationRequired(TypedDict):
    name: str
    external: ExternalMode


class Classification(_ClassificationRequired, total=False):
    description: str
    requiredAttestations: List[str]


class _ProfileRequired(TypedDict):
    name: str
    resources: Resources


class Profile(_ProfileRequired, total=False):
    template: str
    capabilities: List[str]


class _TemplateRequired(TypedDict):
    name: str


class Template(_TemplateRequired, total=False):
    description: str
    pools: List[str]
    images: Dict[str, str]  # each pool's own image, by pool name
    source: str  # "config" (the server's config file) or "api"; the config file wins a shared name
    updatedAt: str  # the last change made through the API
    updatedBy: str


class _AuditEventRequired(TypedDict):
    seq: int
    time: str
    actor: str
    action: str
    resource: str
    outcome: str
    prevHash: str
    hash: str


class AuditEvent(_AuditEventRequired, total=False):
    orgId: str
    projectId: str
    details: Dict[str, str]
    requestId: str


class _AuditVerifyRequired(TypedDict):
    ok: bool
    events: int


class AuditVerifyResult(_AuditVerifyRequired, total=False):
    brokenAt: int
    problem: str
    headHash: str


class _PoolUsageRequired(TypedDict):
    running: int
    resources: Resources
    hourlyEstimate: float


class PoolUsageDetails(_PoolUsageRequired, total=False):
    costModel: CostModel


class _UsageLineRequired(TypedDict):
    key: str
    sandboxes: int
    cpuSeconds: float
    memoryGiBSeconds: float
    runSeconds: float
    queueSeconds: float
    estimatedCost: float


class UsageLine(_UsageLineRequired, total=False):
    costCurrency: str
    poolDetails: PoolUsageDetails


# Functional form because "from" is a Python keyword.
UsageReport = TypedDict(
    "UsageReport",
    {"from": str, "to": str, "groupBy": str, "lines": Optional[List[UsageLine]], "total": UsageLine, "note": str},
)


class _OrgResultRequired(TypedDict):
    organization: Organization


class CreateOrganizationResult(_OrgResultRequired, total=False):
    project: Project


class SuspendOrganizationResult(TypedDict):
    organization: Organization
    terminated: int


class Principal(TypedDict):
    """Response of GET /v1/me."""

    keyId: str
    orgId: str
    projectId: str
    scopes: List[str]
    operator: bool


class VersionInfo(TypedDict):
    version: str
    commit: str
    apiVersion: str
    installation: str


TrustReport = Dict[str, object]
"""The operator trust report; see the server's TrustReport for its fields."""


@dataclass(frozen=True)
class ExecResult:
    """The outcome of a finished command. A non-zero exit code is not an error."""

    exit_code: int
    stdout: str
    stderr: str
    duration_ms: int
    truncated: bool = False


@dataclass(frozen=True)
class ExecEvent:
    """One event of a streamed command."""

    type: ExecEventType
    data: str = ""
    exit_code: Optional[int] = None
    error: Optional[str] = None


@dataclass
class Page(Generic[T]):
    """One page of a list. Pass ``next_cursor`` back to get the next page."""

    items: List[T] = field(default_factory=list)
    next_cursor: Optional[str] = None


class WorkspaceFile(TypedDict):
    path: str
    size: int
    mode: int
    sha256: str


class WorkspaceManifest(TypedDict):
    version: Literal[1]
    files: List[WorkspaceFile]


class WorkspaceSeedRef(TypedDict):
    name: str
    version: str


class WorkspaceSeed(WorkspaceSeedRef, total=False):
    manifest: WorkspaceManifest
    publishedAt: str


class WorkspaceBlobURL(TypedDict, total=False):
    url: str
    headers: Dict[str, str]


class WorkspaceSeedUpload(TypedDict, total=False):
    seed: WorkspaceSeed
    uploads: Dict[str, WorkspaceBlobURL]


class WorkspaceRequirements(TypedDict, total=False):
    capabilities: List[str]
    preferredCapabilities: List[str]
    placement: Placement


class WorkspaceCreateRequest(TypedDict, total=False):
    storageId: str
    directory: str
    template: str
    projectId: str
    classification: str
    metadata: Dict[str, Any]
    seed: WorkspaceSeedRef
    checkpointIntervalSeconds: int
    requirements: WorkspaceRequirements


class WorkspaceCheckpoint(TypedDict):
    id: str
    generation: int
    committedAt: str
    uploadedBlobs: int
    reusedBlobs: int
    uploadedBytes: int
    reusedBytes: int


class Workspace(WorkspaceCreateRequest, total=False):
    id: str
    generation: int
    status: str
    sandboxId: str
    operationId: str
    checkpoint: WorkspaceCheckpoint


class WorkspaceOperationRequest(TypedDict, total=False):
    initializeEmpty: bool
    readCopy: str
    pool: str
    resources: Resources
    quiesced: bool
    sandboxMetadata: Dict[str, Any]


class WorkspaceOpenResult(TypedDict, total=False):
    sandboxId: str
    pool: str
    action: Literal["initialized", "reused", "resumed", "restarted", "restored"]
    statePreserved: Literal["none", "live", "memory", "disk", "files"]
    processesPreserved: bool
    checkpointAt: str
    selection: RuntimeSelection


class WorkspaceOperation(TypedDict, total=False):
    readCopy: str
    progress: str
    result: WorkspaceOpenResult
    id: str
    workspaceId: str
    kind: str
    status: str
    generation: int
    pool: str
    sourceSandboxId: str
    destinationSandboxId: str
    checkpointId: str
    error: str
    createdAt: str
    finishedAt: str
    restoredBytes: int


class WorkspaceUsage(TypedDict, total=False):
    storageId: str
    storage: StorageUsage
    workspaceId: str
    projectId: str
    sandboxId: str
    metadata: Dict[str, Any]
    files: int
    logicalBytes: int
    retainedBytes: int
    uploadedBytes: int
    reusedBytes: int
    restoredBytes: int
    lastCheckpointAt: str


class StoragePool(TypedDict, total=False):
    name: str
    provider: Literal["azure", "gcs", "s3"]
    region: str
    residency: List[str]
    computeRegion: str
    ownership: Literal["imported", "managed"]
    enabled: bool


class StorageRequirements(TypedDict, total=False):
    pool: str
    providers: List[str]
    regions: List[str]
    residency: List[str]


class StoragePlacementRequest(StorageRequirements, total=False):
    projectId: str
    userRegion: str
    computePool: str
    compute: Dict[str, Any]
    coLocation: Literal["prefer", "require"]


class StoragePlacementCandidate(TypedDict, total=False):
    pool: StoragePool
    eligible: bool
    reasons: List[str]
    computePool: str
    computeRegion: str
    crossRegion: bool


class StoragePlacementResult(TypedDict, total=False):
    selected: StoragePlacementCandidate
    candidates: List[StoragePlacementCandidate]


class StorageCreateRequest(StoragePlacementRequest, total=False):
    maxBytes: int
    ttlSeconds: int
    retention: Literal["retain", "purge"]
    metadata: Dict[str, Any]


class StorageUpdateRequest(TypedDict, total=False):
    maxBytes: int
    ttlSeconds: int
    metadata: Dict[str, Any]


class StorageUsage(TypedDict):
    logicalBytes: int
    retainedBytes: int
    reservedBytes: int
    replicaBytes: int
    oldCopyBytes: int
    uploadedBytes: int
    downloadedBytes: int
    migratedBytes: int


class StorageProjectUsage(TypedDict):
    projectId: str
    maxBytes: int
    usage: StorageUsage


class StorageOperation(TypedDict, total=False):
    id: str
    kind: Literal["migrate", "replica"]
    status: str
    source: str
    destination: str
    error: str
    createdAt: str
    finishedAt: str


class StorageCopy(TypedDict, total=False):
    id: str
    pool: StoragePool
    kind: Literal["replica", "retired"]
    versionId: str
    bytes: int
    verifiedAt: str
    deleting: bool


class StorageAllocation(TypedDict, total=False):
    id: str
    projectId: str
    home: StoragePool
    requirements: StorageRequirements
    status: str
    retention: Literal["retain", "purge"]
    metadata: Dict[str, Any]
    createdAt: str
    expiresAt: str
    releasedAt: str
    currentVersion: str
    lastVerifiedAt: str
    workspaceId: str
    computePool: str
    computeRegion: str
    coLocation: Literal["prefer", "require"]
    crossRegion: bool
    usage: StorageUsage
    maxBytes: int
    operation: StorageOperation
    copies: List[StorageCopy]


class StorageVersion(TypedDict, total=False):
    id: str
    status: str
    baseVersion: str
    manifest: WorkspaceManifest
    bytes: int
    expiresAt: str
    committedAt: str


class StorageLocalityOption(TypedDict, total=False):
    mode: Literal["keep", "move", "read-only-copy"]
    pool: StoragePool
    eligible: bool
    reasons: List[str]


class StorageLocality(TypedDict, total=False):
    computePool: str
    computeRegion: str
    storageRegion: str
    crossRegion: bool
    crossCloud: bool
    options: List[StorageLocalityOption]
