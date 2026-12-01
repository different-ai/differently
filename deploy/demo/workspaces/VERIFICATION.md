# Portable workspace verification

December 1, 2026. The Azure and GCP pilot ran Differently source `017216b413c3c84dba4699a6db3cf4eb3c6c32ad` as `0.1.0-workspace.017216b`. One GCP Helm release backed its sandbox records with SQLite and its workspace records with MinIO, built from the MinIO September 7, 2025 release commit `07c3a429bfed`. Both workers ran k3s `v1.36.5+k3s1` with OpenSandbox Kubernetes containers at revision `62a64f0b48cdd6b410f36e53c74dc7559c87719a`. The GCP sandbox sidecar allowed only the private storage hostname. Azure sandbox egress was denied and workspace transfers used backend file operations.

| Event | Workspace `wsp_01m8svn2c5yrd567008526h6vr` |
| --- | --- |
| First attach, Azure | `sbx_01m8svn2sn8sq57zq2w3y85qfe` restored seed v1 before readiness. A second workspace attached to GCP with seed v2. The original retained v1. |
| Move to GCP | `sbx_01m8svprte1m2adbd86y2xr5p3` restored the edit, preserved the deletion and executable mode 0755, uploaded two new blobs and reused one. |
| Failed restore | A healthy destination on GCP that booted an image without Python failed the restore. The source sandbox remained active and its edited file was readable. |
| Move back to Azure | `sbx_01m8svqmg6bsh4kd59x9p47kkv` restored the GCP edit with SHA-256 `a56935f6770929c599033f037ddc3e4c92fba5b3e22e5a25b513033d488265f4`. The deleted seed file stayed absent. |
| Recovery | The periodic checkpoint committed at 14:32:36 PST. An authenticated runtime deletion removed the source without a shutdown callback. Recovery into `sbx_01m8svt95j6v89fdp4esb45whh` restored the periodic file and excluded a later unsaved file. |

Real MinIO rejected a wrong checksum and an overwrite of a staged blob. An interrupted seed could not be published and left the previous workspace checkpoint current. The local real-MinIO integration exercised the checkpoint callback route with a partial upload, duplicate completion and rejection after writer generation changed. Cross-project reads of the workspace, its seed, operations and manifest returned 404.

## Daytona, Freestyle and metadata

The hosted-provider runs used source `bda4cf92106992f0f7bbaea4c717b2b1aee553c4` as `0.1.0-workspace.bda4cf9`, on the same control plane and private MinIO storage. The first Daytona attempt found the scheduler calling create again while the workspace worker held a provisioning sandbox. The updated build waits for restore once it has the backend reference, and the Daytona adapter adopts an existing sandbox only when both ownership labels match. The first attempt's leftover sandbox was deleted and verified absent before the rerun.

| Round trip | Workspace | Hosted sandbox | Returned to GCP |
| --- | --- | --- | --- |
| GCP → Daytona `daytona-small` → GCP | `wsp_01m8sw8n47wbv5g15j6g9hng7p` | `sbx_01m8sw91qhb8zy3c38ddp9kn99` | `sbx_01m8sw9e59y5zrqx9jamdzswpn` |
| GCP → stock Freestyle Linux → GCP | `wsp_01m8swae08cy9btjsrd2867gt9` | `sbx_01m8swar1sntzk2j309t0zyxfg` | `sbx_01m8swb6kj0qb7enhqnhm6rjw6` |

Both hosted round trips preserved the edits in both directions, the deletion and mode 0755. The hosted workers used backend file operations with the storage service kept private. Freestyle's outbound TCP probe failed as expected with deny-all egress. Independent attempts to move a private-only workspace to either hosted pool returned `no_eligible_pool`. Direct signed transfers were exercised on GCP.

Both hosted trials verified nested workspace metadata, stable workspace and authoritative project IDs, new sandbox IDs, and separate launch metadata for each sandbox. The Daytona workspace reported 37 logical bytes, 86 retained bytes, 49 uploaded bytes, 8 reused bytes and 94 restored bytes across verified operations. Local Chrome expanded the metadata beside the verified save and workspace usage, showed the distinct old and new sandbox metadata beside vCPU hours, and rendered markup as literal text. The focused tests additionally checked metadata omission, unchanged label filtering, bounds, project isolation and attribution.

## Cleanup and artifacts

The Azure and GCP OpenSandbox inventories reached zero test workloads. Daytona and Freestyle listed no trial sandboxes. Temporary Differently project credentials and the temporary Freestyle API key were revoked. MinIO's one-day rule covered the installation's staging prefix. The bucket listing found one abandoned staging object from the interrupted seed. The scoped purge removed that object and the other 49 trial objects, and a fresh bucket listing returned zero objects.

**Cloud teardown verified December 1 at 2:46 PM PST.** Azure reported no trial resource group. GCP reported no matching VM, disk, address, firewall rule, subnet or network. Local `make verify`, the site build, focused safety tests, and PostgreSQL 18.6 conformance and acceptance with the real MinIO test passed.

| Live chart archive | SHA-256 |
| --- | --- |
| `differently-0.1.0-workspace.017216b.tgz` | `d3c64ea2904d470ae9699e2625e9c4b3ea101e274f61962cf4567f63c6693f24` |
| `differently-0.1.0-workspace.bda4cf9.tgz` | `1c28148178c209c5f890c714e95a0c89f7d882ac643dcce3eae4eef4993fc006` |

## Shared storage boundary

The workspace lifecycle owns the project records, manifests, promotion of verified blobs, writer generation, operation state and workspace usage. The `workspace.Objects` interface covers bounded reads with opaque revision tags, size checks, create-only and conditional writes, deletion, listing and scoped signing. The storage-onboarding work plugs in at that boundary and owns the Azure Blob, GCS and S3 drivers plus provider identity configuration. The MinIO pilot has its own temporary infrastructure approval.
