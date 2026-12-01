package api

import "time"

// WorkspaceManifest is a complete tree of regular files relative to a workspace root.
type WorkspaceManifest struct {
	Version int             `json:"version"`
	Files   []WorkspaceFile `json:"files"`
}

type WorkspaceFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Mode   uint32 `json:"mode"`
	SHA256 string `json:"sha256"`
}

type WorkspaceSeedRef struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type WorkspaceSeed struct {
	WorkspaceSeedRef
	Manifest    WorkspaceManifest `json:"manifest"`
	PublishedAt *time.Time        `json:"publishedAt,omitempty"`
}

type WorkspaceSeedRequest struct {
	WorkspaceSeedRef
	ProjectID string            `json:"projectId,omitempty"`
	Manifest  WorkspaceManifest `json:"manifest"`
}

// WorkspaceBlobURL is a short-lived grant for one object and HTTP verb.
type WorkspaceBlobURL struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

type WorkspaceSeedUpload struct {
	Seed    WorkspaceSeed               `json:"seed"`
	Uploads map[string]WorkspaceBlobURL `json:"uploads,omitempty"`
}

// WorkspaceRequirements apply to each sandbox opened for this workspace.
type WorkspaceRequirements struct {
	Capabilities          []string   `json:"capabilities,omitempty"`
	PreferredCapabilities []string   `json:"preferredCapabilities,omitempty"`
	Placement             *Placement `json:"placement,omitempty"`
}

type WorkspaceCreateRequest struct {
	StorageID                 string                 `json:"storageId,omitempty"`
	ProjectID                 string                 `json:"projectId,omitempty"`
	Directory                 string                 `json:"directory"`
	Template                  string                 `json:"template"`
	Classification            string                 `json:"classification,omitempty"`
	Seed                      *WorkspaceSeedRef      `json:"seed,omitempty"`
	Requirements              *WorkspaceRequirements `json:"requirements,omitempty"`
	Metadata                  Metadata               `json:"metadata,omitempty"`
	CheckpointIntervalSeconds int                    `json:"checkpointIntervalSeconds,omitempty"`
}

type Workspace struct {
	StorageID                 string                 `json:"storageId,omitempty"`
	ID                        string                 `json:"id"`
	ProjectID                 string                 `json:"projectId"`
	Directory                 string                 `json:"directory"`
	Template                  string                 `json:"template"`
	Classification            string                 `json:"classification"`
	Seed                      *WorkspaceSeedRef      `json:"seed,omitempty"`
	Requirements              *WorkspaceRequirements `json:"requirements,omitempty"`
	Metadata                  Metadata               `json:"metadata,omitempty"`
	CheckpointIntervalSeconds int                    `json:"checkpointIntervalSeconds,omitempty"`
	SandboxID                 string                 `json:"sandboxId,omitempty"`
	Generation                int64                  `json:"generation"`
	Status                    string                 `json:"status"`
	OperationID               string                 `json:"operationId,omitempty"`
	Checkpoint                *WorkspaceCheckpoint   `json:"checkpoint,omitempty"`
}

type WorkspaceCheckpoint struct {
	ID            string    `json:"id"`
	Generation    int64     `json:"generation"`
	CommittedAt   time.Time `json:"committedAt"`
	Uploaded      int       `json:"uploadedBlobs"`
	Reused        int       `json:"reusedBlobs"`
	UploadedBytes int64     `json:"uploadedBytes"`
	ReusedBytes   int64     `json:"reusedBytes"`
}

type WorkspaceOperationRequest struct {
	InitializeEmpty bool       `json:"initializeEmpty,omitempty"`
	ReadCopy        string     `json:"readCopy,omitempty"`
	Pool            string     `json:"pool,omitempty"`
	Resources       *Resources `json:"resources,omitempty"`
	Quiesced        bool       `json:"quiesced,omitempty"`
	SandboxMetadata Metadata   `json:"sandboxMetadata,omitempty"`
}

type WorkspaceOperation struct {
	ReadCopy      string               `json:"readCopy,omitempty"`
	ID            string               `json:"id"`
	WorkspaceID   string               `json:"workspaceId"`
	Kind          string               `json:"kind"`
	Status        string               `json:"status"`
	Generation    int64                `json:"generation"`
	Source        string               `json:"sourceSandboxId,omitempty"`
	Destination   string               `json:"destinationSandboxId,omitempty"`
	Pool          string               `json:"pool,omitempty"`
	Checkpoint    string               `json:"checkpointId,omitempty"`
	RestoredBytes int64                `json:"restoredBytes,omitempty"`
	Progress      string               `json:"progress,omitempty"`
	Result        *WorkspaceOpenResult `json:"result,omitempty"`
	Error         string               `json:"error,omitempty"`
	CreatedAt     time.Time            `json:"createdAt"`
	FinishedAt    *time.Time           `json:"finishedAt,omitempty"`
}

// WorkspaceOpenResult describes the state that survived an open operation.
type WorkspaceOpenResult struct {
	SandboxID          string            `json:"sandboxId"`
	Pool               string            `json:"pool"`
	Action             string            `json:"action"`         // initialized | reused | resumed | restarted | restored
	StatePreserved     string            `json:"statePreserved"` // none | live | memory | disk | files
	ProcessesPreserved bool              `json:"processesPreserved"`
	CheckpointAt       *time.Time        `json:"checkpointAt,omitempty"`
	Selection          *RuntimeSelection `json:"selection,omitempty"`
}

// WorkspaceUsage counts referenced bytes. Shared objects count once per workspace.
type WorkspaceUsage struct {
	StorageID        string        `json:"storageId,omitempty"`
	Storage          *StorageUsage `json:"storage,omitempty"`
	WorkspaceID      string        `json:"workspaceId"`
	ProjectID        string        `json:"projectId"`
	SandboxID        string        `json:"sandboxId,omitempty"`
	Metadata         Metadata      `json:"metadata,omitempty"`
	Files            int           `json:"files"`
	LogicalBytes     int64         `json:"logicalBytes"`
	RetainedBytes    int64         `json:"retainedBytes"`
	UploadedBytes    int64         `json:"uploadedBytes"`
	ReusedBytes      int64         `json:"reusedBytes"`
	RestoredBytes    int64         `json:"restoredBytes"`
	LastCheckpointAt *time.Time    `json:"lastCheckpointAt,omitempty"`
}
