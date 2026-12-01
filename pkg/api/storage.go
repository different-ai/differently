package api

import "time"

const (
	StorageRetain = "retain"
	StoragePurge  = "purge"
)

type StoragePool struct {
	Name          string   `json:"name"`
	Provider      string   `json:"provider"`
	Region        string   `json:"region"`
	Residency     []string `json:"residency,omitempty"`
	ComputeRegion string   `json:"computeRegion,omitempty"`
	Ownership     string   `json:"ownership"`
	Enabled       bool     `json:"enabled"`
}

type StorageRequirements struct {
	Pool      string   `json:"pool,omitempty"`
	Providers []string `json:"providers,omitempty"`
	Regions   []string `json:"regions,omitempty"`
	Residency []string `json:"residency,omitempty"`
}

type StoragePlacement struct {
	StorageRequirements
	UserRegion  string                `json:"userRegion,omitempty"`
	ComputePool string                `json:"computePool,omitempty"`
	Compute     *CreateSandboxRequest `json:"compute,omitempty"`
	CoLocation  string                `json:"coLocation,omitempty"`
}

type StoragePlacementRequest struct {
	ProjectID string `json:"projectId,omitempty"`
	StoragePlacement
}

type StoragePlacementCandidate struct {
	Pool          StoragePool `json:"pool"`
	Eligible      bool        `json:"eligible"`
	Reasons       []string    `json:"reasons,omitempty"`
	ComputePool   string      `json:"computePool,omitempty"`
	ComputeRegion string      `json:"computeRegion,omitempty"`
	CrossRegion   *bool       `json:"crossRegion,omitempty"`
}

type StoragePlacementResult struct {
	Selected   *StoragePlacementCandidate  `json:"selected,omitempty"`
	Candidates []StoragePlacementCandidate `json:"candidates"`
}

type StorageCreateRequest struct {
	StoragePlacementRequest
	MaxBytes   int64    `json:"maxBytes"`
	TTLSeconds int64    `json:"ttlSeconds,omitempty"`
	Retention  string   `json:"retention,omitempty"`
	Metadata   Metadata `json:"metadata,omitempty"`
}

type StorageUpdateRequest struct {
	MaxBytes   *int64    `json:"maxBytes,omitempty"`
	TTLSeconds *int64    `json:"ttlSeconds,omitempty"`
	Metadata   *Metadata `json:"metadata,omitempty"`
}

type StorageAllocation struct {
	ID             string              `json:"id"`
	ProjectID      string              `json:"projectId"`
	Home           StoragePool         `json:"home"`
	Placement      StorageRequirements `json:"requirements"`
	ComputePool    string              `json:"computePool,omitempty"`
	ComputeRegion  string              `json:"computeRegion,omitempty"`
	CoLocation     string              `json:"coLocation,omitempty"`
	CrossRegion    *bool               `json:"crossRegion,omitempty"`
	Status         string              `json:"status"`
	Retention      string              `json:"retention"`
	Metadata       Metadata            `json:"metadata,omitempty"`
	CreatedAt      time.Time           `json:"createdAt"`
	ExpiresAt      *time.Time          `json:"expiresAt,omitempty"`
	ReleasedAt     *time.Time          `json:"releasedAt,omitempty"`
	CurrentVersion string              `json:"currentVersion,omitempty"`
	LastVerifiedAt *time.Time          `json:"lastVerifiedAt,omitempty"`
	WorkspaceID    string              `json:"workspaceId,omitempty"`
	Usage          StorageUsage        `json:"usage"`
	MaxBytes       int64               `json:"maxBytes"`
	Operation      *StorageOperation   `json:"operation,omitempty"`
	Copies         []StorageCopy       `json:"copies,omitempty"`
}

type StorageCopy struct {
	ID         string      `json:"id"`
	Pool       StoragePool `json:"pool"`
	Kind       string      `json:"kind"`
	VersionID  string      `json:"versionId,omitempty"`
	Bytes      int64       `json:"bytes"`
	VerifiedAt time.Time   `json:"verifiedAt"`
	Deleting   bool        `json:"deleting,omitempty"`
}

type StorageUsage struct {
	ReplicaBytes    int64 `json:"replicaBytes"`
	OldCopyBytes    int64 `json:"oldCopyBytes"`
	LogicalBytes    int64 `json:"logicalBytes"`
	RetainedBytes   int64 `json:"retainedBytes"`
	ReservedBytes   int64 `json:"reservedBytes"`
	UploadedBytes   int64 `json:"uploadedBytes"`
	DownloadedBytes int64 `json:"downloadedBytes"`
	MigratedBytes   int64 `json:"migratedBytes"`
}

type StorageVersionRequest struct {
	Manifest    WorkspaceManifest `json:"manifest"`
	BaseVersion string            `json:"baseVersion,omitempty"`
}

type StorageVersion struct {
	ID          string             `json:"id"`
	Status      string             `json:"status"`
	BaseVersion string             `json:"baseVersion,omitempty"`
	Manifest    *WorkspaceManifest `json:"manifest,omitempty"`
	Bytes       int64              `json:"bytes"`
	ExpiresAt   time.Time          `json:"expiresAt"`
	CommittedAt *time.Time         `json:"committedAt,omitempty"`
}

type StorageMigrationRequest struct {
	Pool            string `json:"pool"`
	SourceRetention string `json:"sourceRetention,omitempty"`
}

type StorageReplicaRequest struct {
	Pool         string `json:"pool"`
	FallbackHome bool   `json:"fallbackHome,omitempty"`
}

type StorageLocalityOption struct {
	Mode     string      `json:"mode"`
	Pool     StoragePool `json:"pool"`
	Eligible bool        `json:"eligible"`
	Reasons  []string    `json:"reasons,omitempty"`
}

type StorageLocality struct {
	ComputePool   string                  `json:"computePool"`
	ComputeRegion string                  `json:"computeRegion"`
	StorageRegion string                  `json:"storageRegion"`
	CrossRegion   *bool                   `json:"crossRegion,omitempty"`
	CrossCloud    *bool                   `json:"crossCloud,omitempty"`
	Options       []StorageLocalityOption `json:"options"`
}

type StorageOperation struct {
	ID          string     `json:"id"`
	Kind        string     `json:"kind"`
	Status      string     `json:"status"`
	Source      string     `json:"source,omitempty"`
	Destination string     `json:"destination,omitempty"`
	Error       string     `json:"error,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	FinishedAt  *time.Time `json:"finishedAt,omitempty"`
}

type StorageProjectUsage struct {
	ProjectID string       `json:"projectId"`
	MaxBytes  int64        `json:"maxBytes"`
	Usage     StorageUsage `json:"usage"`
}
