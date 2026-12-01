# Reproduce the portable workspace pilot

The pilot uses the [Azure and GCP bring-up](../cross-cloud/README.md#bring-up) with one GCP Helm control plane, one private OpenSandbox Kubernetes pool in each cloud, and an S3-compatible MinIO server on the GCP worker. Obtain approval for both clouds and the trial window. Keep the storage endpoint private.

1. Build the workspace-enabled source revision and Helm package. Reuse the images, k3s pin and runtime charts in the cross-cloud runbook. The [verification record](VERIFICATION.md) gives the exact tested revision.
2. Start MinIO on the GCP node and create a bucket. Give the control-plane Service a private route to MinIO. [S3 Helm overlay](storage-values.yaml)
3. Put the JSON credential in a Secret in the control namespace and add its environment reference to the chart. Include it alongside any pool Secret references in `server.extraEnv`. Permit control-plane egress to MinIO and the Azure lifecycle bridge. Use private TLS in a shared environment.
4. Enable signed direct transfers only on pools that can reach the endpoint. The pilot selected an allowlist containing only the cluster-local MinIO hostname on GCP. Azure used deny-all egress and the `relayPools` backend file path. Do not expose MinIO to reuse a hosted execution pool. A hosted pool with backend exec, file operations and a compatible template can use the relay instead.
5. Apply the chart, use `differently summary` and create a project key with sandbox read, write and exec scopes. Run the [workspace client recipe](../../../docs/guides/workspaces.md#client-and-cli) in both directions. Stop the application writers before each deliberate move.
6. Confirm both runtime inventories and the S3 listing are empty before teardown. A lifecycle rule on `<prefix>/<installation>/staging/` covers incomplete transfers. Remove the pilot's records and objects only from the dedicated pilot bucket.
