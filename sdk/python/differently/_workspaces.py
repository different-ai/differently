from __future__ import annotations

from typing import Literal, Optional

from ._http import HttpClient, path_segment
from .types import (
    Workspace, WorkspaceCreateRequest, WorkspaceManifest, WorkspaceOperation,
    Page, WorkspaceOperationRequest, WorkspaceSeed, WorkspaceSeedRef, WorkspaceSeedUpload, WorkspaceUsage,
)


class Workspaces:
    """Project-scoped portable files and durable transfer operations."""

    def __init__(self, http: HttpClient, project_id: Optional[str]) -> None:
        self._http = http
        self._query = {"projectId": project_id}

    def create(self, request: WorkspaceCreateRequest) -> Workspace:
        body = dict(request)
        if self._query["projectId"]:
            body.setdefault("projectId", self._query["projectId"])
        return self._http.json("POST", "/v1/workspaces", json=body)

    def list(self, *, cursor: Optional[str] = None) -> Page[Workspace]:
        return self._http.json("GET", "/v1/workspaces", query={**self._query, "cursor": cursor})

    def usage(self, workspace_id: str) -> WorkspaceUsage:
        return self._http.json("GET", self._path(workspace_id) + "/usage", query=self._query)

    def get(self, workspace_id: str) -> Workspace:
        return self._http.json("GET", self._path(workspace_id), query=self._query)

    def manifest(self, workspace_id: str) -> WorkspaceManifest:
        return self._http.json("GET", self._path(workspace_id) + "/checkpoint", query=self._query)

    def operation(self, workspace_id: str, operation_id: str) -> WorkspaceOperation:
        path = self._path(workspace_id) + "/operations/" + path_segment(operation_id)
        return self._http.json("GET", path, query=self._query)

    def open(
        self, workspace_id: str, idempotency_key: str,
        request: Optional[WorkspaceOperationRequest] = None,
    ) -> WorkspaceOperation:
        return self.start(workspace_id, "open", idempotency_key, request)

    def start(
        self, workspace_id: str, kind: Literal["attach", "checkpoint", "move", "recover", "open"],
        idempotency_key: str, request: Optional[WorkspaceOperationRequest] = None,
    ) -> WorkspaceOperation:
        return self._http.json("POST", self._path(workspace_id) + "/" + kind, query=self._query,
                               json=request or {}, headers={"Idempotency-Key": idempotency_key}, retry=True)

    def begin_seed(self, seed: WorkspaceSeedRef, manifest: WorkspaceManifest) -> WorkspaceSeedUpload:
        body = {**seed, "manifest": manifest}
        if self._query["projectId"]:
            body["projectId"] = self._query["projectId"]
        return self._http.json("POST", "/v1/workspace-seeds", json=body, retry=True)

    def seed(self, seed: WorkspaceSeedRef) -> WorkspaceSeed:
        return self._http.json("GET", self._seed_path(seed), query=self._query)

    def publish_seed(self, seed: WorkspaceSeedRef) -> WorkspaceSeed:
        return self._http.json("POST", self._seed_path(seed) + "/complete", query=self._query, retry=True)

    def detach_storage(self, workspace_id: str) -> None:
        self._http.json("DELETE", self._path(workspace_id) + "/storage", query=self._query)

    @staticmethod
    def _path(workspace_id: str) -> str:
        return "/v1/workspaces/" + path_segment(workspace_id)

    @staticmethod
    def _seed_path(seed: WorkspaceSeedRef) -> str:
        return "/v1/workspace-seeds/" + path_segment(seed["name"]) + "/" + path_segment(seed["version"])
