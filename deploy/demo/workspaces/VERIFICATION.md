# Portable workspace verification

December 1, 2026. The Azure and GCP pilot ran Differently source `017216b413c3c84dba4699a6db3cf4eb3c6c32ad` as `0.1.0-workspace.017216b`. One GCP Helm release backed its sandbox records with SQLite and its workspace records with MinIO, built from the MinIO September 7, 2025 release commit `07c3a429bfed`. Both workers ran k3s `v1.36.5+k3s1` with OpenSandbox Kubernetes containers at revision `62a64f0b48cdd6b410f36e53c74dc7559c87719a`. The GCP sandbox sidecar allowed only the private storage hostname. Azure sandbox egress was denied and workspace transfers used backend file operations.

| Event | Workspace `wsp_01m8svn2c5yrd567008526h6vr` |
| --- | --- |
| First attach, Azure | `sbx_01m8svn2sn8sq57zq2w3y85qfe` restored seed v1 before readiness. A second workspace attached to GCP with seed v2. The original retained v1. |
| Move to GCP | `sbx_01m8svprte1m2adbd86y2xr5p3` restored the edit, preserved the deletion and executable mode 0755, uploaded two new blobs and reused one. |
| Failed restore | A healthy destination on GCP that booted an image without Python failed the restore. The source sandbox remained active and its edited file was readable. |
| Move back to Azure | `sbx_01m8svqmg6bsh4kd59x9p47kkv` restored the GCP edit with SHA-256 `a56935f6770929c599033f037ddc3e4c92fba5b3e22e5a25b513033d488265f4`. The deleted seed file stayed absent. |
| Recovery | The periodic checkpoint committed at 14:32:36 PST. An authenticated runtime deletion removed the source without a shutdown callback. Recovery into `sbx_01m8svt95j6v89fdp4esb45whh` restored the periodic file and excluded a later unsaved file. |

Real MinIO rejected a wrong checksum and an overwrite of a staged blob. An interrupted seed could not be published and left the previous workspace checkpoint current. The local real-MinIO integration exercised the checkpoint callback route with a partial upload, duplicate completion and rejection after writer generation changed. Cross-project reads of the workspace, its seed, operations and manifest returned 404. The completed staging cleanup and cloud resource receipts are recorded after the hosted-provider trials.

## Shared storage boundary

The workspace lifecycle owns the project records, manifests, promotion of verified blobs, writer generation, operation state and workspace usage. The `workspace.Objects` interface covers bounded reads with opaque revision tags, size checks, create-only and conditional writes, deletion, listing and scoped signing. The storage-onboarding work plugs in at that boundary and owns the Azure Blob, GCS and S3 drivers plus provider identity configuration. The MinIO pilot has its own temporary infrastructure approval.
