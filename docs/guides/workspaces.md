# Portable workspaces

A template picks the machine and its runtime. A workspace pins starter files to a stable workspace ID and makes later versions of one directory portable. Open it to start or reconnect to a sandbox, edit the directory, then checkpoint it or move it to another pool. A move keeps the workspace ID and changes the sandbox ID. Memory, live processes, browser sessions and files outside the configured directory follow the sandbox runtime's lifecycle.

## Configure the installation

Enable the workspace store through `config.workspaces`. Set an existing S3-compatible endpoint, bucket, prefix, region and credential reference. Use HTTPS for shared or production installations. Keep the credential in a Kubernetes Secret or Differently's secret store. The JSON payload of the reference has `accessKey` and `secretKey` fields. The control plane uses the secret to sign object transfers and verify bytes. Sandboxes and project credentials never receive the storage secret. [S3-compatible Helm overlay](../../deploy/demo/workspaces/storage-values.yaml)

Use a store that supports conditional object writes and opaque version tags, bounded reads, HEAD, LIST, DELETE, and presigned PUT and GET. S3 writers use `If-None-Match` for immutable objects and `If-Match` for workspace state transitions. A signed PUT is limited to a single object, uses the returned headers, and expires after five minutes. A helper that can reach the store uses signed URLs. Add the pool name to `relayPools` to route bytes through the adapter's file API instead. Both paths verify the SHA-256 before publishing a checkpoint or installing a restored tree. [S3 conditional requests](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-requests.html)

Configure a portable sandbox template for each eligible pool. Each image or runtime artifact needs Linux with Python 3.9+, backend exec and file operations, and permission to create the workspace and its parent. Leave the destination directory absent or empty on a fresh boot. The scheduler applies normal sandbox quotas, template restrictions and placement policy. A `private-only` workspace can attach or recover only on private pools.

## Client and CLI

Use an API URL and project-scoped credentials. Reads require `sandboxes:read`. Seed publication, creation and workspace operations require `sandboxes:write`. Work in the attached sandbox uses the normal sandbox scopes including `sandboxes:exec`. An operator or organization key must name a project. The Go CLI and Python and TypeScript SDKs expose the same project boundaries.

```bash
differently workspace seed starter v1 ./starter
differently workspace create --directory /tmp/workspace --template portable-python \
  --seed starter@v1 --classification private-only --checkpoint-interval 60
differently workspace open WORKSPACE_ID --request-id first-open
differently workspace wait WORKSPACE_ID OPERATION_ID
```

Use the sandbox ID in the successful open result as the writer. Add or change files inside the configured directory, and use the normal sandbox file and exec commands.

```bash
differently workspace checkpoint WORKSPACE_ID --request-id save-1
differently workspace manifest WORKSPACE_ID
# Stop every process or external session that can write to the workspace first.
differently workspace move WORKSPACE_ID --pool gcp --quiesced --request-id move-to-gcp
differently workspace wait WORKSPACE_ID OPERATION_ID
differently workspace get WORKSPACE_ID
```

Publish a new seed as `starter@v2` for subsequent workspaces. An existing workspace pins its original version. The initial attach uses that version. Movements and recovery use the latest committed complete directory, preserving both edits and deletions. If a destination fails before source retirement, resume work in the surviving source after the move reports failure. If the source has ended, recover into a fresh sandbox with the last committed version.

```bash
differently workspace open WORKSPACE_ID --request-id recover-1
differently workspace wait WORKSPACE_ID OPERATION_ID
```

| HTTP endpoint | Behavior |
| --- | --- |
| `POST /v1/workspace-seeds` | Name a seed, version and manifest. Upload each missing digest to its returned URL with its returned headers. Keep URLs out of logs. |
| `POST /v1/workspace-seeds/{name}/{version}/complete` | Verify the objects and publish the seed. Repeating it returns the existing result. |
| `POST /v1/workspaces` | Create a detached workspace and pin an optional seed version. |
| `POST /v1/workspaces/{id}/{open,attach,checkpoint,move,recover}` | Start an asynchronous operation, using the same `Idempotency-Key` on retry. Persist the returned operation ID. |
| `GET /v1/workspaces/{id}/operations/{operation}` | Follow the durable operation until `succeeded` or `failed`. Open includes `result.sandboxId` and the state that survived. Attach, move and recover return the destination sandbox ID. |
| `GET /v1/workspaces/{id}` and `GET .../{id}/checkpoint` | Read the writer, generation, last successful timestamp and complete committed manifest. Before the first checkpoint the manifest is the pinned seed. |
| `GET /v1/workspaces` and `GET .../{id}/usage` | List project workspaces. With sandbox read and usage scopes, read verified storage and transfer usage for a workspace. |

[OpenAPI contract](../../api/openapi.yaml)

## Open or recover a workspace

Send `POST /v1/workspaces/{id}/open` with `{}` and a stable `Idempotency-Key`. Persist the operation ID, then poll the operation resource. Repeating the same key with the same request returns that operation, including its terminal result. Reuse the key after an ambiguous response. Use a fresh key when you want a new attempt after a terminal failure. A competing operation can return `409`. Poll the current operation before trying again. Workspace operations also work from the SDKs as `client.workspaces.open(id, key)`.

At creation, store optional `requirements` on the workspace with `capabilities`, `preferredCapabilities` and `placement`. They follow the workspace across opens. The template must offer a workspace transfer path for each eligible pool. The CLI exposes `--capability`, `--prefer`, `--allow-egress` and `--allow-pool` on workspace creation. An optional `pool` or `resources` on an open request constrains initialization or replacement. If the original is recoverable but differs, use a managed move.

| Result action | State preserved | Sandbox ID |
| --- | --- | --- |
| `initialized` | Pinned seed files, or an empty directory when the client passes `initializeEmpty: true` for a new workspace without a seed | New |
| `reused` | Running process and application state stays live | Same |
| `resumed` | Memory-preserving native pause and resume keep open apps and processes | Same |
| `restarted` | The runtime's disk persists through native stop and start. Applications and processes start fresh. | Same |
| `restored` | Verified files from the configured directory at `checkpointAt`. Applications and processes start fresh. | New |

Browser route validity follows the sandbox and its grants. For a replacement, rediscover ports and acquire new URLs. For same-sandbox opens, check any existing grant's expiry before reuse.

The open worker consults the original provider. Timeouts, an unreachable pool, and uncertain state keep the operation in `opening` or `waking` with `progress`; they cannot select a replacement. The operation can fail after ten minutes when it still cannot confirm state. A provider-confirmed absence permits checkpoint recovery. The worker applies current placement policy and stable workspace requirements and keeps the old writer's external and effective egress ceilings. An allowlist can stay identical or shrink. If the old egress is unknown, recovery requires a destination that denies outbound traffic. Use `open` again after correcting policy or availability. An existing workspace without a verified checkpoint fails after provider-confirmed loss. Create a new workspace if starting over is intended.

An illustrative completed recovery response is:

```json
{
  "id": "wop_example",
  "workspaceId": "wsp_example",
  "kind": "open",
  "status": "succeeded",
  "generation": 1,
  "createdAt": "2026-12-01T18:02:00Z",
  "sourceSandboxId": "sbx_azure",
  "destinationSandboxId": "sbx_gcp",
  "result": {
    "sandboxId": "sbx_gcp",
    "pool": "gcp",
    "action": "restored",
    "statePreserved": "files",
    "processesPreserved": false,
    "checkpointAt": "2026-12-01T18:00:00Z"
  }
}
```

Here `generation` is the operation's source generation. Read the workspace to confirm the new writer generation. Attach and explicit recover remain available when an operator or application needs to name a destination. Explicit recover also requires proof that the old writer is gone.

## Caller metadata and usage

Add a `metadata` object when creating a workspace or standalone sandbox. For a new sandbox created by open, attach, move or recover, use `sandboxMetadata` in that operation. Both accept arbitrary nested JSON up to 16 KiB and 12 levels. Use `--metadata FILE` on workspace or sandbox creation and `--sandbox-metadata FILE` on workspace launch operations. Omit these fields when you need only the existing contract. Flat string labels still serve filtering.

Workspace metadata stays on the stable workspace record. Each launch retains its own metadata, including after a move. The sandbox's workspace ID and project ID come from Differently. Caller metadata is display and correlation context. Avoid putting credentials into metadata because authorized dashboard readers can expand it.

Open **Workspaces** in the local dashboard to browse a project's records, expand metadata and inspect usage. The usage view shows logical file bytes at the last verified version, distinct bytes referenced by the retained seed and checkpoint history, verified upload and reuse activity, successful restore bytes, and the last verified save. Shared blobs can count toward multiple workspaces' retained totals. Transfer totals describe committed logical activity and exclude retries, incomplete traffic and provider invoices. In **Sandboxes**, the individual launch record shows its metadata alongside vCPU hours when the key has usage permission.

## Checkpoint and recovery behavior

- The manifest captures regular-file paths, sizes, SHA-256 and modes `0600`, `0644`, `0700` and `0755`. The pilot format supports up to 256 files, 4 MiB per file and 64 MiB total. Empty directories, ownership and other metadata are outside this format. Capture refuses symlinks, hard links, devices, FIFOs, sockets and unsupported modes. It scans again before using captured bytes and rejects observed changes. Restore verifies content in a staging directory and installs the complete tree.
- Periodic saves can run every 60 to 86400 seconds. The last successful checkpoint remains available after failed or incomplete uploads. Work after that checkpoint can be lost if the sandbox disappears. Use an explicit checkpoint before shutdown when the runtime and workload still permit it. Recovery needs no shutdown callback.
- During a move, stop the application's writers before confirming `quiesced`. The control plane fences new Differently file and exec calls to the source. It cannot pause arbitrary existing processes or terminate an in-flight native browser or externally connected session on confirmation. It retires the old sandbox only after verifying the destination data, then publishes the new writer generation.
- Immutable blobs are reused within a project. Each restore checks the file hashes, including reused blobs. Completion verifies the manifest and the staged objects before advancing the durable checkpoint pointer. The worker credential is tied to one operation and generation. Duplicate confirmations are idempotent and prior generations cannot become current.
- Give the S3 `staging/` prefix an expiry rule. Completed operations remove their temporary uploads, and the rule covers uploads abandoned without completion. Keep durable blobs, seeds, state and checkpoint manifests outside that rule. Sandbox teardown does not remove workspace storage.
- Workspace state and operation history share a 4 MiB object in the current implementation. A workspace with a high checkpoint rate eventually needs history management before it reaches that limit.

[Cross-cloud pilot instructions](../../deploy/demo/workspaces/README.md)
