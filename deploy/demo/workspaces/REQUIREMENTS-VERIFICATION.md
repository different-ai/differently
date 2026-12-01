# Requirements-based launch and workspace open verification

The tested contract is the source revision shipped with this record. Record the exact commit and API version from `GET /version` when repeating on a live deployment. The earlier cross-cloud and external workspace pilot tested the preceding seed, checkpoint and managed-move API. [Earlier live verification](VERIFICATION.md)

| Scenario | Evidence |
| --- | --- |
| Minimal project client create, preference satisfied or unmet, and hard capability refusal | The generic Python sample completed three scenarios against an ephemeral devhost server built as `0.1.0-requirements.test` from `93a7ecff79a2c4493617f1f407d25231bd52a796` using API `v1`. Two sandboxes launched and were deleted. The preview refused the hard microVM requirement. Tests with simulated adapters also cover a satisfied preference, known egress, and concurrent fallback to another pool. |
| Private overflow and hard egress constraints | Policy tests verify that an eligible private pool retains its overflow priority, a preference cannot relax a hard requirement, and recovery cannot expand a named allowlist. |
| Open a seeded workspace and reuse the running writer | Local MinIO `RELEASE.2025-09-07T16-13-09Z` with simulated adapters and the real transfer helper. The same sandbox and generation were returned on reuse. |
| Same-sandbox memory resume and disk restart | The simulated backend exercised both lifecycle contracts. Results reported `resumed/memory` and `restarted/disk` respectively. The test injected a lost response after the adapter successfully restarted the original sandbox. The retry returned the same durable operation and no new writer. |
| Ambiguous lookup and confirmed source loss | An injected provider unavailable response kept the operation in `opening` without allocating a destination. After confirmed loss, replacement to broader egress was refused. A compatible second pool recovered the verified checkpoint. The workspace and checkpoint stayed stable, the sandbox ID changed, and the writer generation advanced once. The committed file survived and the unsaved file was absent. |
| Azure and GCP running the new contract | Pending approval of the dedicated live pilot and direct verification of the native lifecycle and recovery with real runtime identities. |
| Daytona and Freestyle running the new contract | Pending after the Azure/GCP milestone. Prior verification covered explicit relay moves and returns. The test above covers the same adapter interface, with no new hosted provider calls. |

The real storage test exercises signed transfers and adapter file relay against MinIO. The injected modes and native process behavior in the adapter fixtures do not establish enforcement or process preservation for real cloud pools. Follow the [pilot runbook](README.md#requirements-and-automatic-recovery-follow-up) to verify those independently.
