# Integrate an application with the Differently sandbox API

An application needs a Differently base URL and a project-scoped key. The operator configures cloud identity, Kubernetes, pool endpoints, credentials, quotas, templates, and browser gateways on the installation. The same application can use a pool on Azure or GCP without changing its API calls.

## Version and compatibility

The original cross-cloud acceptance tested the **`/v1` contract at source commit `958cdbeac02439292da88dcaacb9d198e0a4acac`**, built for acceptance as `0.1.0-client.958cdbe`. Use the SDK from the corresponding source revision. The published `v0.1.0-rc.1` predates placement preview and the standalone gateway. Check unauthenticated `GET /version` for the running version, commit and installation ID before using these features. Requirements-based placement and workspace open below use the updated `/v1` contract from the source revision that ships this guide. [OpenAPI contract](../../api/openapi.yaml)

## Operator setup

1. Install the pinned runtime charts on the selected Kubernetes clusters. The cross-cloud example runs one Differently release with SQLite on an existing PVC and two OpenSandbox Kubernetes-container pools. Containers share the worker kernel. Confirm that the selected runtime supplies the isolation your applications require. [Helm and cloud setup](../../deploy/demo/cross-cloud/README.md)
2. Generate values with `differently setup helm-values pools.example.yaml > differently-values.yaml`. In the local console, open **Setup file → Generate Kubernetes Helm values** and select the same input. Both paths produce the same overlay. Edit the [example input](../../examples/project-client/pools.example.yaml) to use your PVC, service URLs, Secret names and keys, region labels, and OCI images. This generator targets private OpenSandbox Kubernetes containers. Signed URLs require the runtime gateway. `portOverTunnel` selects HTTP URLs for presenter-local forwarding. The default egress mode denies outbound traffic. An explicit `egressAllow` list enables only the named hosts.
3. Review `config.pools`, `config.templates` and `server.extraEnv` before applying the generated overlay. Helm replaces lists, so include all desired entries when combining overlays. Install the PVC and referenced Secrets separately. Keep the cluster-specific routing, NetworkPolicy, ingress, identity and image overrides with the release. Render with Helm before deploying. For remote lifecycle services, configure private connectivity and the required control-plane egress. Use HTTPS for lifecycle endpoints outside cluster service DNS.
4. Verify `differently summary -o json` and `differently doctor`, then create a sandbox on each target pool and exercise every capability your app requires. The local console exposes pool health, capabilities, and the launch preview. These are different checks. A healthy pool can still lack a feature. [Operator handoff](../../deploy/README.md)
5. Provision one project and issue a key limited to that project. The sample uses `sandboxes:read`, `sandboxes:write`, `sandboxes:exec`, and `usage:read` to query quotas. Put the issued key in the application's secret store. Pass it as `Authorization: Bearer …` to the Differently API over HTTPS, or use a loopback address reached through a private tunnel. `GET /v1/me` confirms the effective project and scopes. Use a separate operator credential for the local console and a dedicated gateway credential for the Worker. The gateway credential resolves routes through `/v1/gateway/resolve`. [Keys and providers](keys-and-providers.md) · [Gateway setup](../../deploy/gateway/README.md)

```bash
differently key create application --key-project PROJECT_ID --ttl-hours 24 \
  --scope sandboxes:read,sandboxes:write,sandboxes:exec,usage:read
```

## Public application contract

| What your application needs | Request and behavior |
| --- | --- |
| Identity and quotas | `GET /v1/me` returns the key's project and scopes. With `usage:read`, `GET /v1/quotas` reports organization totals and the key's own project totals. Admission enforces both sets of limits. Queue and resource limits can reject a create with `429`. A request can also be queued when all eligible capacity is busy. |
| Discover templates and presets | `GET /v1/templates` returns configured application-facing names, eligible pools and image mappings. `GET /v1/profiles` lists resource presets. `GET /v1/capabilities` reports capabilities, health, trust, region and draining state by pool. |
| Describe a workload | Pass `template`, `profile` or explicit `resources` (`cpu`, `memoryMiB`, `diskGiB`), hard `capabilities` and optional `preferredCapabilities`, `ttlSeconds`, and placement constraints. An empty create body uses the operator defaults. Use preview's `resolved` representation to see defaults and effective requested resources. Runtime sizing constraints may differ by adapter and prepared template. |
| Preview placement | Send the create body to `POST /v1/sandboxes/preview`. Read `accepted`, `startNow`, `decision.candidates[].reasons`, and `refusal`. HTTP 200 can describe a rejection. Require `isolation.microvm`, `isolation.container`, `network.egress-control`, or `ports.expose` where the workload needs them. Preview reserves no capacity. Egress destinations come from the operator's pool policy. |
| Create and reconcile | `POST /v1/sandboxes` returns 202 for a fresh admission. Keep a project-local `Idempotency-Key` and reuse it for the same logical request after an ambiguous failure. A replay returns the existing nonterminal sandbox with HTTP 200. Once it terminates or fails, the same key can create a new sandbox. Persist the returned sandbox ID before waiting. |
| Wait and learn the actual placement | Poll `GET /v1/sandboxes/{id}` or long-poll `GET /v1/sandboxes/{id}/wait?status=running&timeoutSeconds=30`. Read the returned status even on 200. `failed` and `terminated` are terminal. The sandbox record's `pool`, `region`, `adapter` and `trust` describe placement. Its `capabilities` field describes requested capabilities. Read `decision.selected` for the runtime class, effective egress, effective capabilities and unmet preferences recorded for this launch. `GET /v1/sandboxes/{id}/placement` also returns the decision. |
| Exec and files | `POST /v1/sandboxes/{id}/exec` accepts an argument vector or shell command. Check `exitCode` separately from HTTP status. Use SSE when `exec.stream` is supported. Use `GET` and `PUT /v1/sandboxes/{id}/files/content?path=...` for file bytes, and `GET /v1/sandboxes/{id}/files` to list paths. Access is project-scoped. |
| Expose and renew a browser URL | Start a listener inside the sandbox and call `POST /v1/sandboxes/{id}/ports` with the port and optional mode. Treat the URL as a credential and open it without forwarding your API key. For gateway mode, use `expiresAt` and request another grant after expiry while the sandbox is active. Before expiry the current grant can be reused. Use `DELETE /v1/sandboxes/{id}/ports/{port}` to revoke the grant before requesting a fresh one. The gateway defaults to 900 seconds and accepts `ttlSeconds` of 1–3600, bounded by the sandbox expiry. Native URL expiry and renewal are runtime-specific. Signed OpenSandbox native links use the configured pool lifetime and may omit an explicit expiry field. The demo uses 900 seconds. |
| Delete | `DELETE /v1/sandboxes/{id}` is idempotent. Wait for `terminated`. A sandbox in `terminating` still needs reconciler progress. Set a bounded TTL when creating sandboxes so an interrupted client has a cleanup backstop. |

### Request requirements and inspect the result

Send this body to preview or create. An operator must map the template to suitable artifacts and enable workspace storage and transfers for the eligible pools.

```json
{
  "template": "portable-web",
  "capabilities": ["ports.expose", "workspace.restore"],
  "preferredCapabilities": ["lifecycle.pause-resume"],
  "placement": {"allowedEgress": ["none", "allowlist"]}
}
```

An illustrative `decision` fragment from an eligible Kubernetes configuration without memory-preserving pause is:

```json
{
  "outcome": "placed",
  "pool": "gcp",
  "reason": "selected gcp by private-first strategy (0 of 1 preferences satisfied)",
  "selected": {
    "pool": "gcp",
    "adapter": "opensandbox",
    "runtimeClass": "kubernetes",
    "region": "us-central1",
    "egress": {"mode": "none"},
    "effectiveCapabilities": ["exec", "files", "isolation.container", "ports.expose", "workspace.restore"],
    "unmetPreferences": ["lifecycle.pause-resume"]
  }
}
```

`ports.expose` indicates support for a browser route. A running service, a port grant, and reachable gateway DNS or tunnel are still required. Read `lifecycle.stop-start` separately from `lifecycle.pause-resume` when state preservation matters. `workspace.restore` means the storage, named template and pool provide a configured transfer path. The deployment must install the helper prerequisites, and every actual restore is verified before readiness. Some hosted pools report egress as `unknown`; they fail any explicit `allowedEgress` filter. See how preferences, overflow, and tie-breaking interact. [Placement policy](../scheduling/placement-policy.md) · [Workspace open and recovery](workspaces.md#open-or-recover-a-workspace)

### Retry decisions

Use bounded backoff for reads and waits on connection failures and transient service errors. Honor `Retry-After` when present. For eligible operations the Python SDK retries connection errors, rate-limited 429 responses and 503 responses. Handle SDK `timeout` and `quota_exceeded` in the application. Keep a stable create key across retries and process restart. For `quota_exceeded` (429), inspect the quota and wait for capacity or change the request. Fix authorization for `unauthenticated` (401) or `permission_denied` (403). Change the requested capability, template or placement for a permanent `unsupported_capability` or `no_eligible_pool` (422). Stop on a terminal sandbox status. Keep the response request ID and log the error code for troubleshooting.

A timed-out exec can already have run. Reconcile through application-owned state before issuing another command. A file PUT can be retried with the same bytes if concurrent writers are excluded. For an ambiguous port response or lifecycle mutation, refresh the sandbox and consult the runtime before repeating it. Revoke and reissue a gateway grant only when a new browser credential is needed.

### Storage, detached execution and recovery

- **Filesystem and baseline.** Uploaded files live in the sandbox. A named template is a starting baseline. It can map to an OCI digest on Kubernetes, a prepared template ID on Fast Sandbox or a provider snapshot name. The operator validates equivalent contents for each mapping. Missing mappings narrow eligibility. Keep durable application data in application storage or request a documented snapshot or persistence capability.
- **Persistence.** Check `persistence.disk`, `lifecycle.stop-start`, and snapshot capabilities separately. The base demo uses Kubernetes containers without a snapshot registry. The file round trip proves access while running. The earlier SQLite restart rehearsal proves that control-plane records, placement and audit history survive replacement of the Differently pod. A PVC for SQLite does not preserve the sandbox filesystem when the runtime deletes it. [Runtime and storage behavior](opensandbox-pools.md)
- **Detached processes.** The sample starts a background HTTP process inside the sandbox and fetches its response after the initiating exec call returns. This is verified on the selected OpenSandbox container pools. Process survival across backend restart, stop/start or pause/resume depends on the runtime and the requested capabilities. Keep application work idempotent and checkpoint independently when recovery matters.
- **Client restart.** Persist the sandbox ID, project, installation and logical create key. Reconnect with the same project key, reread status and placement, and refresh browser links as needed. Draining a pool routes new work and leaves existing placements intact.

An operator can define the same template name with different per-pool artifacts in Helm or through the template API. The file-backed definition takes precedence. A template mapping only constrains the candidate pools. Placement must still admit the project, policy, required capabilities and available resources. [Portable templates](baselines.md)

```bash
differently admin template set app-runtime \
  --image kubernetes=registry.example.com/demo/web:1.0 \
  --image fast-sandbox=prepared-web-v1
```

## Run the sample client

From the source checkout, install the Python SDK into your environment with `python3 -m pip install ./sdk/python`, supply `DIFFERENTLY_URL` and `DIFFERENTLY_API_KEY`, then run:

```bash
python3 examples/project-client/run.py --template project-web --pool gcp --pool azure \
  --require isolation.container --require network.egress-control --mode native
```

Use `--open` while both presenter forwards are available, or `--chrome /path/to/chrome` for headless verification. Operators can use `--next-pool azure` to pause the sample, run `differently admin pool use azure` with the separate operator key, and then resume the sample. The script uses placement preview, replays each create key, makes a file round trip, launches the web process, opens its route and verifies termination. [Sample and fixture options](../../examples/project-client/README.md)

The earlier Azure and GCP run checked the two live runtime IDs, Chrome rendering, controlled HTTPS egress, project authorization, placement switching, and backend cleanup. Requirements-based launch and workspace open have their own verification record. [Requirements and recovery verification](../../deploy/demo/workspaces/REQUIREMENTS-VERIFICATION.md) [Live verification record](../../deploy/demo/cross-cloud/PROJECT-CLIENT-VERIFICATION.md)
