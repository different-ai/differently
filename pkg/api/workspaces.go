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

type WorkspaceCreateRequest struct {
	ProjectID                 string            `json:"projectId,omitempty"`
	Directory                 string            `json:"directory"`
	Template                  string            `json:"template"`
	Classification            string            `json:"classification,omitempty"`
	Seed                      *WorkspaceSeedRef `json:"seed,omitempty"`
	CheckpointIntervalSeconds int               `json:"checkpointIntervalSeconds,omitempty"`
}

type Workspace struct {
	ID                        string               `json:"id"`
	ProjectID                 string               `json:"projectId"`
	Directory                 string               `json:"directory"`
	Template                  string               `json:"template"`
	Classification            string               `json:"classification"`
	Seed                      *WorkspaceSeedRef    `json:"seed,omitempty"`
	CheckpointIntervalSeconds int                  `json:"checkpointIntervalSeconds,omitempty"`
	SandboxID                 string               `json:"sandboxId,omitempty"`
	Generation                int64                `json:"generation"`
	Status                    string               `json:"status"`
	OperationID               string               `json:"operationId,omitempty"`
	Checkpoint                *WorkspaceCheckpoint `json:"checkpoint,omitempty"`
}

type WorkspaceCheckpoint struct {
	ID          string    `json:"id"`
	Generation  int64     `json:"generation"`
	CommittedAt time.Time `json:"committedAt"`
	Uploaded    int       `json:"uploadedBlobs"`
	Reused      int       `json:"reusedBlobs"`
}

type WorkspaceOperationRequest struct {
	Pool      string     `json:"pool,omitempty"`
	Resources *Resources `json:"resources,omitempty"`
	Quiesced  bool       `json:"quiesced,omitempty"`
}

type WorkspaceOperation struct {
	ID          string     `json:"id"`
	WorkspaceID string     `json:"workspaceId"`
	Kind        string     `json:"kind"`
	Status      string     `json:"status"`
	Generation  int64      `json:"generation"`
	Source      string     `json:"sourceSandboxId,omitempty"`
	Destination string     `json:"destinationSandboxId,omitempty"`
	Pool        string     `json:"pool,omitempty"`
	Checkpoint  string     `json:"checkpointId,omitempty"`
	Error       string     `json:"error,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	FinishedAt  *time.Time `json:"finishedAt,omitempty"`
}
