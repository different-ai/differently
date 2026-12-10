from __future__ import annotations

from typing import Any, List, Mapping, Optional, Sequence

from ._http import HttpClient, path_segment
from ._sandbox import compact
from .types import (
    Attestation,
    AuditVerifyResult,
    Budget,
    CostModel,
    CreateOrganizationResult,
    CredentialRef,
    DemoCatalog,
    Organization,
    Pool,
    Project,
    Quota,
    Secret,
    Stack,
    StackComponent,
    UsePoolResult,
    SandboxInfo,
    SuspendOrganizationResult,
    Template,
    TrustReport,
)


class AdminOrganizations:
    def __init__(self, http: HttpClient) -> None:
        self._http = http

    def list(self) -> List[Organization]:
        return self._http.json("GET", "/v1/admin/organizations").get("items") or []

    def create(
        self, name: str, *, quota: Optional[Quota] = None, default_project: Optional[str] = None
    ) -> CreateOrganizationResult:
        """Creates an organization, plus a project named ``default_project`` if given."""
        body = compact(name=name, quota=quota, defaultProject=default_project)
        return self._http.json("POST", "/v1/admin/organizations", json=body)

    def get(self, org_id: str) -> Organization:
        return self._http.json("GET", f"/v1/admin/organizations/{path_segment(org_id)}")

    def update(self, org_id: str, *, name: Optional[str] = None, quota: Optional[Quota] = None) -> Organization:
        body = compact(name=name, quota=quota)
        return self._http.json("PATCH", f"/v1/admin/organizations/{path_segment(org_id)}", json=body)

    def suspend(
        self, org_id: str, *, terminate: bool = False, reason: Optional[str] = None
    ) -> SuspendOrganizationResult:
        """Blocks new work for the organization; ``terminate=True`` also ends its sandboxes."""
        body = compact(terminate=terminate or None, reason=reason)
        return self._http.json("POST", f"/v1/admin/organizations/{path_segment(org_id)}/suspend", json=body)

    def resume(self, org_id: str, *, reason: Optional[str] = None) -> SuspendOrganizationResult:
        body = compact(reason=reason)
        return self._http.json("POST", f"/v1/admin/organizations/{path_segment(org_id)}/resume", json=body)


class AdminProjects:
    def __init__(self, http: HttpClient) -> None:
        self._http = http

    def set_quota(self, project_id: str, quota: Quota) -> Project:
        """Replaces a project's quota."""
        return self._http.json("PATCH", f"/v1/admin/projects/{path_segment(project_id)}", json={"quota": quota})


class AdminPools:
    def __init__(self, http: HttpClient) -> None:
        self._http = http

    def list(self) -> List[Pool]:
        return self._http.json("GET", "/v1/admin/pools").get("items") or []

    def get(self, name: str) -> Pool:
        return self._http.json("GET", f"/v1/admin/pools/{path_segment(name)}")

    def create(
        self,
        name: str,
        adapter: str,
        *,
        trust: Optional[str] = None,
        region: Optional[str] = None,
        labels: Optional[Mapping[str, str]] = None,
        enabled: Optional[bool] = None,
        max_concurrency: Optional[int] = None,
        cost_model: Optional[CostModel] = None,
        config: Optional[Mapping[str, str]] = None,
        credentials: Optional[CredentialRef] = None,
        attestations: Optional[Mapping[str, Attestation]] = None,
        budget: Optional[Budget] = None,
    ) -> Pool:
        """Registers a pool at runtime. ``credentials`` names a server env var, file or stored ``secret``, never a value.

        ``attestations`` are what you record about whoever runs the pool, by name
        (``soc2-type2``, ``hipaa-baa``); Differently filters placement on them and
        does not verify them. ``budget`` (``{"monthly": 250}``) needs a ``cost_model``.
        """
        body = compact(
            name=name,
            adapter=adapter,
            trust=trust,
            region=region,
            labels=dict(labels) if labels is not None else None,
            enabled=enabled,
            maxConcurrency=max_concurrency,
            costModel=cost_model,
            config=dict(config) if config is not None else None,
            credentials=credentials,
            attestations=dict(attestations) if attestations is not None else None,
            budget=budget,
        )
        return self._http.json("POST", "/v1/admin/pools", json=body)

    def update(
        self,
        name: str,
        *,
        enabled: Optional[bool] = None,
        max_concurrency: Optional[int] = None,
        cost_model: Optional[CostModel] = None,
        region: Optional[str] = None,
        credential_ref: Optional[str] = None,
        preemption: Optional[Mapping[str, Any]] = None,
        attestations: Optional[Mapping[str, Attestation]] = None,
        budget: Optional[Budget] = None,
    ) -> Pool:
        """``credential_ref`` (API-registered pools only) is ``env:NAME``, ``file:/path`` or ``secret:name``.

        ``attestations`` and ``budget`` are for API-registered pools too.
        ``attestations`` replaces the whole set the pool holds, so send the ones to
        keep as well (``{}`` clears it). ``budget={"monthly": 0}`` removes the
        budget; a budget needs a cost model. ``preemption={"mode": "off"}`` turns
        preemption off.
        """
        body = compact(
            enabled=enabled,
            maxConcurrency=max_concurrency,
            costModel=cost_model,
            region=region,
            credentialRef=credential_ref,
            preemption=dict(preemption) if preemption is not None else None,
            attestations=dict(attestations) if attestations is not None else None,
            budget=budget,
        )
        return self._http.json("PATCH", f"/v1/admin/pools/{path_segment(name)}", json=body)

    def drain(self, name: str) -> Pool:
        """Stops new placements on the pool; running sandboxes continue."""
        return self._http.json("POST", f"/v1/admin/pools/{path_segment(name)}/drain")

    def undrain(self, name: str) -> Pool:
        return self._http.json("POST", f"/v1/admin/pools/{path_segment(name)}/undrain")

    def use(self, name: str, *, approve_external: bool = False) -> UsePoolResult:
        """Sends new sandboxes to this pool and drains every other one; running sandboxes stay.
        An external pool must be approved by the global policy, or approved here."""
        return self._http.json("POST", f"/v1/admin/pools/{path_segment(name)}/use", json=compact(approveExternal=approve_external or None))

    def delete(self, name: str) -> None:
        """Removes an API-registered pool. Pools from the config file cannot be deleted here."""
        self._http.json("DELETE", f"/v1/admin/pools/{path_segment(name)}")


class AdminSecrets:
    """Provider credentials stored in Differently, sealed with the server's secrets key."""

    def __init__(self, http: HttpClient) -> None:
        self._http = http

    def list(self) -> List[Secret]:
        return self._http.json("GET", "/v1/admin/secrets").get("items") or []

    def create(self, name: str, value: str) -> Secret:
        """Stores a provider credential only if the name is unused."""
        return self._http.json("POST", f"/v1/admin/secrets/{path_segment(name)}", json={"value": value})

    def put(self, name: str, value: str) -> Secret:
        """Stores or replaces a value. Pools using it switch to the new value without a restart."""
        return self._http.json("PUT", f"/v1/admin/secrets/{path_segment(name)}", json={"value": value})

    def delete(self, name: str) -> None:
        """Fails while a pool uses the secret."""
        self._http.json("DELETE", f"/v1/admin/secrets/{path_segment(name)}")


class AdminStacks:
    """Application stacks this installation watches: their services and each one's health."""

    def __init__(self, http: HttpClient) -> None:
        self._http = http

    def list(self) -> List[Stack]:
        return self._http.json("GET", "/v1/admin/stacks").get("items") or []

    def get(self, name: str) -> Stack:
        return self._http.json("GET", f"/v1/admin/stacks/{path_segment(name)}")

    def put(self, name: str, components: Sequence[StackComponent], *, kind: Optional[str] = None) -> Stack:
        """Registers or replaces a stack. With ``kind="openwork"`` a component's ``role`` fills in its health routes.

        The result carries a first probe of every component.
        """
        body = compact(kind=kind, components=[dict(c) for c in components])
        return self._http.json("PUT", f"/v1/admin/stacks/{path_segment(name)}", json=body)

    def check(self, name: str) -> Stack:
        """Probes the stack now instead of waiting for the next round."""
        return self._http.json("POST", f"/v1/admin/stacks/{path_segment(name)}/check")

    def delete(self, name: str) -> None:
        """Stops watching the stack. Its services are not touched."""
        self._http.json("DELETE", f"/v1/admin/stacks/{path_segment(name)}")


class AdminTemplates:
    """Templates set on a running server: one name for each pool's own image or snapshot.

    ``client.templates.list()`` lists them, with the config file's. A template the
    config file declares is changed there; these calls refuse it.
    """

    def __init__(self, http: HttpClient) -> None:
        self._http = http

    def set(
        self,
        name: str,
        *,
        images: Optional[Mapping[str, str]] = None,
        description: Optional[str] = None,
        pools: Optional[Sequence[str]] = None,
    ) -> Template:
        """Sets what the named pools boot for a template, creating it if needed.

        It merges: pools not named in ``images`` keep theirs, and an argument left
        out leaves that field as it was. ``pools`` replaces the list of pools the
        template is restricted to (``[]`` removes the restriction). Applies from
        the next placement, with no restart.
        """
        body = compact(
            description=description,
            pools=list(pools) if pools is not None else None,
            images=dict(images) if images is not None else None,
        )
        return self._http.json("PUT", f"/v1/admin/templates/{path_segment(name)}", json=body)

    def remove_image(self, name: str, pool: str) -> Template:
        """Stops offering the template on one pool.

        A template's last image cannot be removed; delete the template.
        """
        return self._http.json("DELETE", f"/v1/admin/templates/{path_segment(name)}/images/{path_segment(pool)}")

    def delete(self, name: str) -> None:
        """Removes the template. A request that names it afterwards has the name passed to the backend as given."""
        self._http.json("DELETE", f"/v1/admin/templates/{path_segment(name)}")


class Admin:
    """Operator-only endpoints. Every call needs a key with the ``admin`` scope."""

    def __init__(self, http: HttpClient) -> None:
        self._http = http
        self.organizations = AdminOrganizations(http)
        self.projects = AdminProjects(http)
        self.pools = AdminPools(http)
        self.secrets = AdminSecrets(http)
        self.stacks = AdminStacks(http)
        self.templates = AdminTemplates(http)

    def trust_report(self) -> TrustReport:
        """Where workloads can go, where they went, and what Differently cannot prove."""
        return self._http.json("GET", "/v1/admin/trust-report")

    def demo_catalog(self) -> DemoCatalog:
        """Returns configured launcher entries and protected gateway status."""
        return self._http.json("GET", "/v1/admin/demos")

    def verify_audit(self) -> AuditVerifyResult:
        """Verifies the hash chain of the whole audit log."""
        return self._http.json("GET", "/v1/admin/audit/verify")

    def terminate_sandbox(self, sandbox_id: str, *, reason: Optional[str] = None, skip_backend: Optional[bool] = None) -> SandboxInfo:
        """Terminates any tenant's sandbox."""
        body: Any = compact(reason=reason, skipBackend=skip_backend)
        return self._http.json("POST", f"/v1/admin/sandboxes/{path_segment(sandbox_id)}/terminate", json=body)

    def reconcile(self) -> None:
        """Runs one scheduler reconcile pass now."""
        self._http.json("POST", "/v1/admin/reconcile")
