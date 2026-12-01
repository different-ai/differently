from __future__ import annotations

from typing import Any, Literal, Optional

from ._http import HttpClient, path_segment
from .types import (
    Page, StorageAllocation, StorageCreateRequest, StorageOperation, StoragePlacementRequest,
    StoragePlacementResult, StoragePool, StorageProjectUsage, StorageUpdateRequest, StorageVersion,
    WorkspaceManifest,
)


class Storage:
    """Project-scoped storage allocations and verified file versions."""

    def __init__(self, http: HttpClient, project_id: Optional[str]) -> None:
        self._http = http
        self._project_id = project_id

    @staticmethod
    def _path(*parts: str) -> str:
        return "/".join(("/v1/storage/allocations", *(path_segment(p) for p in parts)))

    def _call(self, method: str, path: str, **kwargs: Any) -> Any:
        query = {"projectId": self._project_id, **kwargs.pop("query", {})}
        return self._http.json(method, path, query=query, **kwargs)

    def pools(self) -> Page[StoragePool]:
        return self._http.json("GET", "/v1/storage/pools")

    def verify(self, pool: str) -> dict:
        return self._http.json("POST", "/v1/storage/pools/" + path_segment(pool) + "/verify")

    def preview(self, request: StoragePlacementRequest) -> StoragePlacementResult:
        return self._call("POST", "/v1/storage/preview", json=self._project(request))

    def create(self, request: StorageCreateRequest, request_id: str) -> StorageAllocation:
        return self._call("POST", self._path(), json=self._project(request),
                          headers={"Idempotency-Key": request_id}, retry=True)

    def list(self, *, pool: Optional[str] = None, status: Optional[str] = None,
             cursor: Optional[str] = None) -> Page[StorageAllocation]:
        return self._call("GET", self._path(), query={"pool": pool, "status": status, "cursor": cursor})

    def usage(self) -> StorageProjectUsage:
        return self._call("GET", "/v1/storage/usage")

    def get(self, allocation: str) -> StorageAllocation:
        return self._call("GET", self._path(allocation))

    def update(self, allocation: str, request: StorageUpdateRequest) -> StorageAllocation:
        return self._call("PATCH", self._path(allocation), json=request)

    def release(self, allocation: str, *, purge: bool = False) -> StorageAllocation:
        return self._call("DELETE", self._path(allocation), query={"purge": "true" if purge else None})

    def versions(self, allocation: str) -> Page[StorageVersion]:
        return self._call("GET", self._path(allocation, "versions"))

    def version(self, allocation: str, version: str, *, copy: Optional[str] = None) -> StorageVersion:
        return self._call("GET", self._path(allocation, "versions", version), query={"copy": copy})

    def begin(self, allocation: str, manifest: WorkspaceManifest, request_id: str,
              *, base_version: str = "") -> StorageVersion:
        return self._call("POST", self._path(allocation, "versions"),
                          json={"manifest": manifest, "baseVersion": base_version},
                          headers={"Idempotency-Key": request_id}, retry=True)

    def upload(self, allocation: str, version: str, index: int, data: bytes) -> None:
        self._call("PUT", self._path(allocation, "versions", version, "files", str(index)), body=data)

    def download(self, allocation: str, version: str, index: int, *, copy: Optional[str] = None) -> bytes:
        return self._http.bytes("GET", self._path(allocation, "versions", version, "files", str(index)),
                                query={"projectId": self._project_id, "copy": copy})

    def commit(self, allocation: str, version: str) -> StorageVersion:
        return self._call("POST", self._path(allocation, "versions", version, "commit"), retry=True)

    def abort(self, allocation: str, version: str) -> None:
        self._call("DELETE", self._path(allocation, "versions", version))

    def migrate(self, allocation: str, pool: str, request_id: str, *,
                source_retention: Literal["retain", "purge"] = "retain") -> StorageOperation:
        return self._call("POST", self._path(allocation, "migrations"),
                          json={"pool": pool, "sourceRetention": source_retention},
                          headers={"Idempotency-Key": request_id}, retry=True)

    def replica(self, allocation: str, pool: str, request_id: str, *, fallback_home: bool = False) -> StorageOperation:
        return self._call("POST", self._path(allocation, "replicas"),
                          json={"pool": pool, "fallbackHome": fallback_home},
                          headers={"Idempotency-Key": request_id}, retry=True)

    def operation(self, allocation: str, operation: str) -> StorageOperation:
        return self._call("GET", self._path(allocation, "operations", operation))

    def cancel(self, allocation: str, operation: str) -> None:
        self._call("DELETE", self._path(allocation, "operations", operation))

    def delete_copy(self, allocation: str, copy: str) -> None:
        self._call("DELETE", self._path(allocation, "copies", copy))

    def _project(self, request: Any) -> dict:
        body = dict(request)
        if self._project_id:
            body.setdefault("projectId", self._project_id)
        return body
