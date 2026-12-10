# Requirements-based launch and workspace open verification

## Azure and GCP pilot

December 1, 2026. The live Helm release ran Differently `0.1.0-requirements.8cebcdf`, source `8cebcdf8524ecfa9f34b0923084ef998497d7259`, public API `v1`. One project `prj_01m8sy2pszb93gk9tg1aqkr3q3` used one control plane on GCP `us-central1-a` with SQLite and MinIO `RELEASE.2025-09-07T16-13-09Z` (`07c3a429bfed`). Azure East US and GCP both ran k3s `v1.36.5+k3s1` and OpenSandbox 1.2.0 Kubernetes containers from `62a64f0b48cdd6b410f36e53c74dc7559c87719a`. Both sandboxes used deny-all egress and backend file relay. The pilot used a private, ephemeral OCI registry on Azure to verify native disk wake.

Helm archive `differently-0.1.0-requirements.8cebcdf.tgz` SHA-256 `ce099bb50037428be0c64d55b3c519c7166945f9b86643a40722cc4a277bb830`. Pilot values SHA-256 `d8ad4a7c187d559dade916efc6c7c9b983bd8ca6daad0c74997dd3f128bcd59f`. The application used a project-scoped key. Operator credentials were used independently for provider loss injection, pool draining, policy changes and cleanup. [Pilot runbook](README.md#requirements-and-automatic-recovery-follow-up)

| Scenario | Live result |
| --- | --- |
| Defaults-only launch | An empty project client request created `sbx_01m8sy2qvrawp9xxgp172eq7wy` in Azure. The OpenSandbox backend was `caf8300f-b86f-4a9d-bd8b-b22f093716d2`. The recorded selection reported Kubernetes container isolation and deny-all egress. |
| Hard capabilities and preferences | A launch requiring ports and workspace restore chose Azure and met `lifecycle.stop-start`. Preview and launch both reported `lifecycle.pause-resume` as unmet. A request requiring microVM isolation on GCP returned `unsupported_capability` with zero accepted. |
| Initialize and reuse | Seed files were readable on the first ready sandbox. Opening workspace `wsp_01m8sy3wcrwhfjk86ym1051t9b` again returned `reused/live`. Its original running HTTP process kept the same PID and served the project marker through a signed browser route. |
| Ambiguous Azure lookup | Interrupting the private lifecycle bridge left operation `wop_55b9536c1e43232ff4e587bb4e85fbbcd0f3cf47` in `opening` with no destination. Retrying the same request returned the same operation. A competing request was refused, workspace generation remained 1 and the GCP runtime inventory stayed empty. Restoring the bridge let the same operation reuse the original Azure sandbox. |
| Native Azure disk wake | The runtime stopped by committing its root filesystem to the private OCI registry. Open returned `restarted/disk` with sandbox `sbx_01m8sy3xt8h580j5yxa9zcn3d7` and backend `6e935058-a12a-411c-9d2e-5e712a25e08a` unchanged. The workspace file and an out-of-directory disk marker survived. The old web process was gone and the workspace generation stayed at 1. |
| Prevent wider recovery | After an authenticated Azure runtime deletion and a confirming 404, a GCP alias configured for public egress was refused. A project policy restricted to East US also refused a request for the deny-all GCP pool. Each operation returned `no_eligible_pool` with no destination and left the GCP backend count at zero. |
| Verified file recovery to GCP | With Azure drained for new work and the temporary region restriction removed, open selected GCP automatically. It returned `restored/files` using checkpoint `wop_9f37437e471ed7270fc5eae55fca47f396cb9517`, committed at `2026-12-01T23:13:17.847513609Z`. The same workspace advanced to generation 2 with sandbox `sbx_01m8sy689y710p3bj5dyeybt5s` and backend `372187d2-9afa-4016-ae36-ad06f2701aa6`. The committed file SHA-256 was `bbe9c13ed87d70d1b3712caef99792f7ac14cabfeb2d43de1730c3b8d40a6a48`. An unsaved file and the disk marker outside the configured directory were absent. A fresh process served the web app, and Chrome rendered its marker. |
| GCP guest egress | The sandbox pod's egress sidecar had a default deny rule with an empty allowlist. A TCP connection from the guest to the private MinIO listener was blocked. The control plane reached MinIO, and the adapter relay restored and verified the files. |
| Sandbox and storage cleanup | OpenSandbox listed zero remaining sandboxes in each cloud after four distinct launches. The dedicated MinIO bucket had five objects before the scoped purge and zero afterward. The project key returned HTTP 401 after revocation. The audit chain verified 47 events. |

**Cloud teardown verified December 1 at 3:20 PM PST.** Azure reported the trial resource group absent. GCP reported no matching VM, disk, address, firewall rule, subnet or network.

## Local and CI verification

The project Python sample also completed defaults-only launch, unmet preference and hard microVM refusal against an ephemeral devhost build `0.1.0-requirements.test` at `93a7ecff79a2c4493617f1f407d25231bd52a796` using API `v1`. Both launched sandboxes were deleted. Local policy tests cover an allowlist subset, private overflow and actual selection on scheduler fallback.

The MinIO-backed acceptance covers signed transfers, file relay, idempotency and single-generation recovery using adapter fixtures. It passed using the PostgreSQL-backed sandbox registry. The fixtures exercise `resumed/memory` and a provider response lost after successful native wake. Memory-preserving resume was not part of the live Kubernetes container configuration. Go default and experimental suites, 46 TypeScript SDK tests, 47 Python SDK tests, Helm lint, Compose static validation and the documentation build passed. [CI on the tested live source revision](https://github.com/different-ai/differently/actions/runs/46766719861)

## Hosted configurations

After the Azure and GCP milestone, the same `0.1.0-requirements.8cebcdf` source ran a separate local control plane with SQLite and the same MinIO release. A single project `prj_01m8syn4pn7krmn55ymmfx4w3f` opened one seeded workspace per hosted pool. It used backend file relay for both pools. Each workspace held its first writer generation through reuse, checkpoint and native wake. The test checked the original process in the guest after wake.

| Provider and runtime | Workspace and original sandbox | Live result |
| --- | --- | --- |
| Daytona `daytona-small`, containers, US, API `v0.238.0` | `wsp_01m8synktb0qymqctqsfkvp8xc` / `sbx_01m8synmp991h0v2g0e96rrcsy` | Preview reported unknown egress and refused an explicit deny-all requirement. Native stop and open returned `restarted/disk`. The edited file survived and the old process was gone. |
| Freestyle stock Linux microVM, API v5, deny-all guest egress | `wsp_01m8synktb0qymqctqsfkvp8xb` / `sbx_01m8synmp27bwyptc62g6hrgrz` | Preview accepted a deny-all requirement and reported the memory-resume preference as met. Native pause and open returned `resumed/memory`. The edited file and the same process survived. |

The same edited file had SHA-256 `90710bcbf608933972bc56fe1877f5533295f8105d22f273881f326e3e4d4fcf` on both workloads. Both provider inventories returned zero trial sandboxes. The temporary Freestyle key was revoked and removed from the team token list. The Differently project credential was revoked and both sealed provider references were removed. The dedicated bucket returned zero objects after purging nine trial objects. The audit chain verified 45 events.

Automatic replacement after confirmed loss was exercised live from Azure to GCP. The hosted tests used one sandbox per provider and exercised same-sandbox open and checkpoint. The earlier live pilot verified managed moves to Daytona and Freestyle and back, with edits, deletions and modes intact. [Earlier live verification](VERIFICATION.md)
