from __future__ import annotations

import os
from typing import Mapping, Optional

from ._admin import Admin
from ._devserver import DEV_PROJECT_ID, is_loopback_url, read_dev_token
from ._errors import DifferentlyError
from ._http import HttpClient
from ._resources import ApiKeys, AuditEvents, Listing, Policies, Projects, Quotas, Snapshots, Usage
from ._sandbox import Sandboxes
from ._workspaces import Workspaces
from ._storage import Storage
from .types import Classification, PoolCapabilities, Principal, Profile, Template, VersionInfo

DEFAULT_BASE_URL = "http://localhost:8080"


class Differently:
    """Client for the Differently /v1 API.

    ``api_key`` defaults to ``DIFFERENTLY_API_KEY`` and ``base_url`` to
    ``DIFFERENTLY_URL``, then http://localhost:8080. With no key, and only
    when the URL is this machine, the client uses the token a local
    ``differently-server --dev`` wrote to ~/.differently/dev/token.

    ``project_id`` is the project ``sandboxes.create`` uses when the call
    names none. It defaults to ``DIFFERENTLY_PROJECT``, then to ``prj_default``
    when the dev server's token is used.

    ``timeout`` is the socket timeout in seconds; long polls and streams size
    their own. Idempotent requests are retried up to ``max_retries`` times on
    429 (rate limited), 503 and connection errors.
    """

    def __init__(
        self,
        api_key: Optional[str] = None,
        *,
        base_url: Optional[str] = None,
        project_id: Optional[str] = None,
        timeout: float = 120.0,
        max_retries: int = 3,
        headers: Optional[Mapping[str, str]] = None,
    ) -> None:
        base_url = base_url or os.environ.get("DIFFERENTLY_URL") or DEFAULT_BASE_URL
        api_key = api_key or os.environ.get("DIFFERENTLY_API_KEY")
        project_id = project_id or os.environ.get("DIFFERENTLY_PROJECT") or None
        # A local dev server writes an operator token; use it for this machine only.
        if not api_key and is_loopback_url(base_url):
            api_key = read_dev_token()
            if api_key and not project_id:
                project_id = DEV_PROJECT_ID
        if not api_key:
            raise DifferentlyError(
                "unauthenticated",
                'missing API key: pass api_key or set DIFFERENTLY_API_KEY (a local "differently-server --dev" needs neither)',
            )
        self._http = HttpClient(
            api_key=api_key,
            base_url=base_url,
            timeout=timeout,
            max_retries=max_retries,
            headers=headers or {},
        )
        self.base_url = self._http.base_url
        self._project_id = project_id
        self.sandboxes = Sandboxes(self._http, project_id)
        self.snapshots = Snapshots(self._http)
        self.workspaces = Workspaces(self._http, project_id)
        self.storage = Storage(self._http, project_id)
        self.projects = Projects(self._http)
        self.api_keys = ApiKeys(self._http)
        self.quotas = Quotas(self._http)
        self.usage = Usage(self._http)
        self.audit_events = AuditEvents(self._http)
        self.policies = Policies(self._http)
        #: Pools as tenants see them: trust, region, health and supported features.
        self.capabilities: Listing[PoolCapabilities] = Listing(self._http, "/v1/capabilities")
        self.profiles: Listing[Profile] = Listing(self._http, "/v1/profiles")
        self.templates: Listing[Template] = Listing(self._http, "/v1/templates")
        self.classifications: Listing[Classification] = Listing(self._http, "/v1/classifications")
        #: Operator-only endpoints.
        self.admin = Admin(self._http)

    def __repr__(self) -> str:
        return f"Differently(base_url={self.base_url!r})"

    @property
    def project_id(self) -> Optional[str]:
        """The project ``sandboxes.create`` uses when the call names none, if one is configured."""
        return self._project_id

    def me(self) -> Principal:
        """Describes the calling key: organization, project, scopes and operator status."""
        return self._http.json("GET", "/v1/me")

    def version(self) -> VersionInfo:
        """Server version and installation ID."""
        return self._http.json("GET", "/version")
