# Storage allocation acceptance

## December 1, 2026

| Environment | Result | Scope |
| --- | --- | --- |
| Memory object contract and project-scoped HTTP | Passed | Allocation with both compute pools disabled, upload, commit, list, verified download, quota reporting, scope and tenant denial, and purge. |
| Conditional object test and simulated interruption | Passed | Eight parallel reservations competed for eight bytes across two allocations. One succeeded and seven were rejected. Tests covered tampered uploads, expiry, delayed cleanup, source changes during the initial copy, destination failure, a restored cutover fence, retained history, deletion of a path, reverse migration, replica refresh and stale-read refusal. |
| S3-compatible SeaweedFS 4.56 | Passed | Two isolated prefixes in one local bucket and two isolated local execution roots. Verified storage-only seed bytes, a workspace move, both directions of storage migration, checkpoint, replica read, workspace recovery, metadata, usage, detach and purge. The disposable object-store process and both execution roots were stopped and removed. |
| Live GCS, Standard in `us-east1` | Passed using the operator's short-lived CLI token | The private approved bucket had uniform bucket-level access, enforced public-access prevention, and seven days of soft delete. The first run exposed a catalog update failure. A focused regression reproduced HTTP 429 and verified a retry with the same generation. The rerun verified storage-only upload, commit, read-only replica routing, migration between two namespaces, release and purge. The test confirmed both isolated prefixes were empty in the active object listing after cleanup. The bucket and dedicated identity remain for follow-up. |
| Live GCS deployment identity and signed URLs | Pending IAM | The dedicated service account received bucket-scoped Storage Object User. The operator lacks `iam.serviceAccounts.setIamPolicy` on the signing service account. A scoped signing and impersonation grant or deployed federation is still needed. |
| Live Azure Blob, Standard_LRS in `eastus` | Management-plane verified | The approved private container uses HTTPS with anonymous and shared-key access disabled. Azure denied runtime blob access and role assignment writes. Grant Storage Blob Delegator on the account and Storage Blob Data Contributor on the container. |
| Azure-to-GCP and back with actual cloud execution pools | Pending | The local two-root scenario and live GCS object operations establish different parts of the flow. The managed cross-cloud run requires both runtime grants and an approved pair of execution pools. |

The local checks included Go race tests, PostgreSQL conformance and server acceptance, Helm lint and rendering, the Go/TypeScript/Python SDK checks, and the docs site build. The Storage dashboard uses the same project and placement endpoints as the CLI. Its displayed usage counts verified payload and catalog reservations, independent of cloud soft-delete billing.

See the [storage allocation guide](../../../docs/guides/storage-allocations.md) for commands, credentials and provider setup.
