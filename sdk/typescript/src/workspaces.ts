import { HttpClient } from "./http.js";
import type {
  Workspace, WorkspaceCreateRequest, WorkspaceManifest, WorkspaceOperation,
  WorkspaceOperationRequest, WorkspaceUsage, WorkspaceSeed, WorkspaceSeedRef, WorkspaceSeedUpload,
} from "./types.js";

export class Workspaces {
  constructor(private readonly http: HttpClient, private readonly projectId?: string) {}

  create(input: WorkspaceCreateRequest): Promise<Workspace> {
    return this.http.json({ method: "POST", path: "/v1/workspaces",
      json: { ...input, projectId: input.projectId ?? this.projectId } });
  }

  usage(id: string): Promise<WorkspaceUsage> {
    return this.read(this.path(id) + "/usage");
  }

  list(cursor?: string): Promise<{items: Workspace[]; nextCursor?: string}> {
    return this.http.json({ method: "GET", path: "/v1/workspaces", query: { projectId: this.projectId, cursor } });
  }

  get(id: string): Promise<Workspace> {
    return this.read(this.path(id));
  }

  manifest(id: string): Promise<WorkspaceManifest> {
    return this.read(this.path(id) + "/checkpoint");
  }

  operation(id: string, operation: string): Promise<WorkspaceOperation> {
    return this.read(this.path(id) + "/operations/" + encodeURIComponent(operation));
  }

  open(id: string, idempotencyKey: string, input: WorkspaceOperationRequest = {}): Promise<WorkspaceOperation> {
    return this.start(id, "open", idempotencyKey, input);
  }

  start(id: string, kind: "attach" | "checkpoint" | "move" | "recover" | "open",
    idempotencyKey: string, input: WorkspaceOperationRequest = {}): Promise<WorkspaceOperation> {
    return this.http.json({ method: "POST", path: this.path(id) + "/" + kind,
      query: { projectId: this.projectId }, headers: { "Idempotency-Key": idempotencyKey },
      retry: true, json: input });
  }

  beginSeed(ref: WorkspaceSeedRef, manifest: WorkspaceManifest): Promise<WorkspaceSeedUpload> {
    return this.http.json({ method: "POST", path: "/v1/workspace-seeds",
      json: { ...ref, manifest, projectId: this.projectId }, retry: true });
  }

  seed(ref: WorkspaceSeedRef): Promise<WorkspaceSeed> {
    return this.read(this.seedPath(ref));
  }

  publishSeed(ref: WorkspaceSeedRef): Promise<WorkspaceSeed> {
    return this.http.json({ method: "POST", path: this.seedPath(ref) + "/complete",
      query: { projectId: this.projectId }, retry: true });
  }

  async detachStorage(id: string): Promise<void> {
    await this.http.json({ method: "DELETE", path: this.path(id) + "/storage", query: { projectId: this.projectId } });
  }

  private read<T>(path: string): Promise<T> {
    return this.http.json({ method: "GET", path, query: { projectId: this.projectId } });
  }

  private path(id: string): string {
    return "/v1/workspaces/" + encodeURIComponent(id);
  }

  private seedPath(ref: WorkspaceSeedRef): string {
    return "/v1/workspace-seeds/" + encodeURIComponent(ref.name) + "/" + encodeURIComponent(ref.version);
  }
}
