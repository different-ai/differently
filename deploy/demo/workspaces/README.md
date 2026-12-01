# Reproduce the portable workspace pilot

The pilot uses the [Azure and GCP bring-up](../cross-cloud/README.md#bring-up) with one GCP Helm control plane, one private OpenSandbox Kubernetes pool in each cloud, and an S3-compatible MinIO server on the GCP worker. Obtain approval for both clouds and the trial window. Keep the storage endpoint private.

1. Build the workspace-enabled source revision and Helm package. Reuse the images, k3s pin and runtime charts in the cross-cloud runbook. The [verification record](VERIFICATION.md) gives the exact tested revision.
2. Start MinIO on the GCP node and create a bucket. A ClusterIP Service and EndpointSlice on the control-plane cluster can route to the GCP node's private MinIO listener. The demo used HTTP only on this private path with `allowInsecureHTTP: true`. The seed publisher must reach the signed endpoint and preserve its hostname, including through a private tunnel. [S3 Helm overlay](storage-values.yaml)
3. Put the JSON credential in a Secret in the control namespace and add its environment reference to the chart. Include it alongside any pool Secret references in `server.extraEnv`. Permit control-plane egress to MinIO and the Azure lifecycle bridge. Use private TLS in a shared environment.
4. Enable signed direct transfers only on pools that can reach the endpoint. The pilot selected an allowlist containing only the cluster-local MinIO hostname on GCP. Azure used deny-all egress and the `relayPools` backend file path. Do not expose MinIO to reuse a hosted execution pool. A hosted pool with backend exec, file operations and a compatible template can use the relay instead.
5. Apply the chart, use `differently summary` and create a project key with sandbox read, write and exec scopes. Run the [workspace client recipe](../../../docs/guides/workspaces.md#client-and-cli) in both directions. Stop the application writers before each deliberate move.
6. Confirm both runtime inventories and the S3 listing are empty before teardown. A lifecycle rule on `<prefix>/<installation>/staging/` covers incomplete transfers. Remove the pilot's records and objects only from the dedicated pilot bucket.

For an authorized hosted-provider trial, register the existing provider credential as a Differently Secret and permit the control plane to reach that provider over HTTPS. Use `relayPools` for the hosted pool to keep the MinIO endpoint private. Map a portable template to an existing eligible Daytona snapshot or to `freestyle:default` for the stock Freestyle Linux image. Use a workspace classification and a placement policy that explicitly permit the hosted pool. A private-only move should return `no_eligible_pool` before it starts a transfer.

The focused S3 integration creates and removes its own bucket. Give it a disposable MinIO installation and a private file containing its JSON credential.

```bash
DIFFERENTLY_TEST_WORKSPACE_S3=http://127.0.0.1:19000 \
DIFFERENTLY_TEST_WORKSPACE_CREDENTIAL_FILE=/path/to/credential.json \
  go test ./internal/server -run '^TestWorkspaceWithS3$' -count=1 -v
```

## Requirements and automatic recovery follow-up

Use `examples/project-client/requirements.py` with the same project credential and a freshly seeded workspace. Verify a defaults-only launch, the preference result, hard capability refusal, and reuse of an existing writer. On a runtime with a working native sleep configuration, pause or stop the original sandbox and open again. Check a process or open app across memory resume. Check a file on disk and a fresh process after disk-only restart.

Use a verified checkpoint and two pools with compatible egress. A replacement pool can keep or tighten the source allowlist. When using deny-all on both, configure both pools in `relayPools`. To prove recovery, discard the original in its runtime, keep that runtime API reachable to confirm absence, and drain or remove eligibility from that pool for newly placed work. Reopen with a new request ID. Check the new sandbox and original workspace IDs, checkpoint time, file hash and loss of live process state. Use a different request ID for every new intentional open.

[Sample client commands](../../../examples/project-client/README.md#requirements-and-workspace-open) · [Verification record for this follow-up](REQUIREMENTS-VERIFICATION.md)

For the Azure disk wake used in this verification, install a private OCI registry on the Azure worker, accessible to its OpenSandbox controller and containerd. The trial used Distribution 2.8.3, pulled as `docker.io/library/registry@sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373`. Its NodePort was reachable through the node's private address. The Azure security group exposed only operator SSH. Configure the private registry as a mirror in the worker's k3s `registries.yaml`, then set this OpenSandbox controller overlay before advertising disk wake on the Differently pool.

```yaml
controller:
  snapshot:
    registry: PRIVATE_NODE_IP:30500/differently/snapshots
    registryInsecure: true
    imageCommitterImage: docker.io/opensandbox/image-committer:release-1.2.0
    containerdSocketPath: /run/k3s/containerd/containerd.sock
```

The trial used HTTP on that private path. Use your authenticated TLS registry for a shared deployment. Advertise `lifecycle.stop-start` and `persistence.disk` on the pool after testing this path. Kubernetes container wake uses a filesystem image. For a memory-preserving preference, use a pool that actually supplies `lifecycle.pause-resume`.
