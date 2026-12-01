import { HttpClient, type ApiRequest } from "./http.js";
import type {
  StorageAllocation, StorageCreateRequest, StorageOperation, StoragePlacementRequest, StoragePlacementResult,
  StoragePool, StorageProjectUsage, StorageUpdateRequest, StorageVersion, StorageVersionRequest,
} from "./types.js";

type Page<T> = { items: T[]; nextCursor?: string };

export class Storage {
  constructor(private readonly http: HttpClient, private readonly projectId?: string) {}

  pools(): Promise<Page<StoragePool>> {
    return this.http.json({ method: "GET", path: "/v1/storage/pools" });
  }

  verify(pool: string): Promise<{ pool: string; verifiedAt: string }> {
    return this.http.json({ method: "POST", path: "/v1/storage/pools/" + encodeURIComponent(pool) + "/verify" });
  }

  preview(input: StoragePlacementRequest): Promise<StoragePlacementResult> {
    return this.http.json({ method: "POST", path: "/v1/storage/preview",
      json: { ...input, projectId: input.projectId ?? this.projectId } });
  }

  create(input: StorageCreateRequest, key: string): Promise<StorageAllocation> {
    return this.request({ method: "POST", path: this.path(), headers: { "Idempotency-Key": key }, retry: true,
      json: { ...input, projectId: input.projectId ?? this.projectId } });
  }

  list(filter: { pool?: string; status?: string; cursor?: string; limit?: number } = {}): Promise<Page<StorageAllocation>> {
    return this.request({ method: "GET", path: this.path(), query: filter });
  }

  usage(): Promise<StorageProjectUsage> {
    return this.request({ method: "GET", path: "/v1/storage/usage" });
  }

  get(id: string): Promise<StorageAllocation> {
    return this.request({ method: "GET", path: this.path(id) });
  }

  update(id: string, input: StorageUpdateRequest): Promise<StorageAllocation> {
    return this.request({ method: "PATCH", path: this.path(id), json: input });
  }

  release(id: string, options: { purge?: boolean } = {}): Promise<StorageAllocation> {
    return this.request({ method: "DELETE", path: this.path(id), query: options });
  }

  versions(id: string): Promise<Page<StorageVersion>> {
    return this.request({ method: "GET", path: this.path(id, "versions") });
  }

  version(id: string, version: string, copy?: string): Promise<StorageVersion> {
    return this.request({ method: "GET", path: this.path(id, "versions", version), query: { copy } });
  }

  begin(id: string, input: StorageVersionRequest, key: string): Promise<StorageVersion> {
    return this.request({ method: "POST", path: this.path(id, "versions"), json: input,
      headers: { "Idempotency-Key": key }, retry: true });
  }

  async upload(id: string, version: string, index: number, bytes: Uint8Array): Promise<void> {
    await this.request<{ verified: boolean }>({ method: "PUT", path: this.path(id, "versions", version, "files", String(index)),
      body: bytes });
  }

  download(id: string, version: string, index: number, copy?: string): Promise<Uint8Array> {
    return this.http.bytes({ method: "GET", path: this.path(id, "versions", version, "files", String(index)),
      query: { projectId: this.projectId, copy } });
  }

  commit(id: string, version: string): Promise<StorageVersion> {
    return this.request({ method: "POST", path: this.path(id, "versions", version, "commit"), retry: true });
  }

  async abort(id: string, version: string): Promise<void> {
    await this.request({ method: "DELETE", path: this.path(id, "versions", version) });
  }

  migrate(id: string, input: { pool: string; sourceRetention?: "retain" | "purge" }, key: string): Promise<StorageOperation> {
    return this.request({ method: "POST", path: this.path(id, "migrations"), json: input,
      headers: { "Idempotency-Key": key }, retry: true });
  }

  replica(id: string, input: { pool: string; fallbackHome?: boolean }, key: string): Promise<StorageOperation> {
    return this.request({ method: "POST", path: this.path(id, "replicas"), json: input,
      headers: { "Idempotency-Key": key }, retry: true });
  }

  operation(id: string, operation: string): Promise<StorageOperation> {
    return this.request({ method: "GET", path: this.path(id, "operations", operation) });
  }

  async cancel(id: string, operation: string): Promise<void> {
    await this.request({ method: "DELETE", path: this.path(id, "operations", operation) });
  }

  async deleteCopy(id: string, copy: string): Promise<void> {
    await this.request({ method: "DELETE", path: this.path(id, "copies", copy) });
  }

  private path(...segments: string[]): string {
    return ["/v1/storage/allocations", ...segments.map(encodeURIComponent)].join("/");
  }

  private request<T>(input: ApiRequest): Promise<T> {
    return this.http.json({ ...input, query: { projectId: this.projectId, ...input.query } });
  }
}
