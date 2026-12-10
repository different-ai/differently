# Storage allocations

A storage allocation gives a project a stable ID, an isolated object namespace
and one writable home. Applications can publish, list and download versioned
files with all execution pools disabled. They can bind the same allocation to a
portable workspace when they need a sandbox. Storage allocation expiry, cloud
transfer credentials and sandbox lifetime are independent.

## Register and verify storage pools

Use the [storage onboarding flow](workspace-storage.md) to plan, create or
connect approved Azure Blob, Amazon S3, GCS and S3-compatible destinations. Add
`--helm-values --storage-pool NAME --residency us` to generate a storage pool
overlay with the provider's identity or Secret references. An overlay for one storage pool
sets `config.storage.catalog` to the named storage pool. To register more storage pools, combine
their entries under `config.storage.pools` and keep the original catalog name.
The Helm example includes all three drivers, with S3 both on Amazon S3 through the server's IAM role and on another S3-compatible service. Provide the real names, provider
identities and federation configuration for your installation.
[Helm example](../../examples/storage/helm-values.yaml)

The catalog holds allocation IDs, project accounting and routing state. Keep its
backing destination and prefix fixed. Data goes in an installation, project and
allocation namespace in each selected storage pool. Backing resources belong to their
registered owners. `ownership: imported` is the default. `ownership: managed`
records ownership when setup provisions the resource. Release, copy cleanup,
Helm upgrades and sandbox teardown operate on their own records or
namespaces. Backing bucket, storage account, and container deletion is a
separate operator action. A configured storage pool can be disabled for new
placement while serving existing homes.

After deploying the configuration, run `differently storage verify POOL` with
an operator key. It creates a temporary probe under the server's approved prefix,
checks read, list, conditional create and update, signs a scoped grant, and
deletes the probe. Check each storage pool from the running server before giving client
keys access. Allow the server to reach the backing endpoints and signing services.

## Preview and allocate

A project key needs `storage:read` to preview, inspect, list and download.
It needs `storage:write` to allocate, renew, upload, publish, migrate, replicate
and clean up. Organization and operator keys must name a project. Joint
compute preview also requires `sandboxes:write`. Workspace binding,
checkpointing and detaching require `storage:write` and `sandboxes:write`.
Workspace manifests for an allocation require both read scopes.

Use the active project or set `projectId` in the request. A request can name
one initial storage pool, approved providers or regions, and mandatory residency
labels. Global, organization and project `policy.storage` limits all apply.
The existing `allowedRegions` also limits storage placement. Each requested
residency label must be present on the operator's registration. The most
specific `storagePreferredRegion` sets the tenant preference. An explicit
`userRegion` gets higher preference among eligible candidates.

```json
{
  "providers": ["azure", "gcs"],
  "residency": ["us"],
  "userRegion": "eastus",
  "maxBytes": 268435456,
  "ttlSeconds": 86400,
  "retention": "retain",
  "metadata": {"case": "billing-export"}
}
```

Save the body as `allocation.json`, and save the placement fields alone as
`placement.json`. Use a stable request ID when retrying allocation creation.

```sh
differently storage preview placement.json
differently storage create allocation.json --request-id billing-export-day-1
differently storage list --pool azure-east --status active
differently storage get STORAGE_ID
differently storage usage
```

Preview can evaluate a named `computePool` or a sandbox create request in
`compute`, along with `coLocation: prefer` or `require`. The control plane
evaluates eligible compute and storage pairs before ranking. A storage
registration can declare `computeRegion` when the provider's region spelling
differs from the compute region. Use the returned execution pool for a later
workspace attachment. Joint preview and allocation do not start a sandbox.

## Publish and download without a sandbox

Use the same [workspace manifest](workspaces.md) as a seed or checkpoint.
A version represents the complete tree. Omit a deleted path in the next
version. Set `baseVersion` to the ID of the current version when replacing
the tree. The first version uses an empty base. Use the ordered manifest
returned by `begin` to send files by zero-based index.

```sh
differently storage version begin STORAGE_ID manifest.json --request-id save-1
differently storage version upload STORAGE_ID VERSION_ID 0 ./readme.txt
differently storage version commit STORAGE_ID VERSION_ID
differently storage files STORAGE_ID current
differently storage version download STORAGE_ID current 0 > readme.txt
```

Download responses include the verified SHA-256 and the storage pool that served the
file. The data API uses the existing project key and the control plane's
bounded upload route. The server reserves every declared file's bytes before
accepting data, reads at most its promised length plus one byte, and verifies
SHA-256 before object creation and again before publication. Resume a failed
upload using the same version and file index. A version that lost a concurrent
base-version update stays pending until it is aborted or expires. A reservation
expires after 15 minutes. Cleanup releases the reservation after the bounded
write window and confirmed object deletion.

Allocation and project limits charge logical bytes in all retained committed
versions, replica bytes, retained prior homes, and in-flight reservations. The
current tree's logical bytes are shown separately and counted once in history.
Copying and refreshing temporarily reserve both copies. A rejected reservation
returns `quota_exceeded` before accepting bytes. A project limit of zero is
unlimited. Reported uploaded and downloaded bytes count control-plane transfers
with verification. These counters exclude provider billing units, encryption
overhead, provider versioning and cloud soft-deleted objects.

Renew or change the limit using `storage update ID REQUEST.json`. A lower byte
limit must still cover the charged bytes. A TTL of zero means no expiry.
`storage release ID` applies the retention recorded on creation. With
`retain`, writes stop and committed history remains readable and charged.
With `purge`, cleanup removes data under the allocation and its registered
copies. It preserves the allocation record. Use `storage purge ID` to explicitly remove
a previously retained allocation. The control plane requires all allocations
in a project to be purged before that project is deleted. Detach a bound
workspace before release. An expired, attached allocation stops accepting checkpoints and
waits for detach before purge.

## Attach and choose locality

Create a workspace using `differently workspace create --storage STORAGE_ID
--directory /app/data --template portable-python`. Initial attach restores the
current allocation. An empty allocation can be initialized with a published
workspace seed by specifying `--seed NAME@VERSION`. A bound workspace has one
writer. Its checkpoints are storage versions, and moves preserve storage and
workspace IDs, project and caller metadata. Use the normal workspace checkpoint,
move and recovery commands. Terminate the sandbox and use
`workspace detach-storage WORKSPACE_ID` to return writes to storage-only clients.

Use `differently storage locality WORKSPACE_ID COMPUTE_POOL` or the Storage view
in the dashboard. The preview shows storage region, compute region and
cross-region access. Set the execution pool's `cloud` label to `azure` or `gcp`
to compare it with a managed storage provider. An S3-compatible endpoint's cloud
may be unknown.

- **Keep writable home** uses the existing authority. The device reaches it
  through the control plane.
- **Move writable home** copies all retained versions to a permitted destination.
  The source remains writable during the initial copy. The operation copies any
  newly published versions, closes the publication gate once pending versions
  settle, and moves the authoritative route in a catalog compare-and-swap.
  The same operation resumes after interruption. The default retains the old
  copy until explicit cleanup. Choose `--source-retention purge` to enqueue its
  deletion after cutover. An authorized operation can be cancelled before
  publication and its private staging namespace is cleaned.
- **Maintain read-only copy** copies one independently verified version. Run
  the replica command again with a new request ID to refresh to the current
  version. Older copies are cleaned after the refreshed copy publishes. Reads
  may select the verified copy with `--copy COPY_ID`. A replica never answers
  for a different version. Choose `--fallback-home` on replica creation to
  permit an independently verified read from the home when the copy cannot
  serve the requested version. Use `--read-copy COPY_ID` for workspace restore.

```sh
differently storage migrate STORAGE_ID gcs-east --source-retention retain --request-id move-east
differently storage operation STORAGE_ID OPERATION_ID
differently storage replica STORAGE_ID azure-east --request-id nearby
differently storage delete-copy STORAGE_ID COPY_ID
```

Replication is explicit and version-specific. Outage leaves a stable
authoritative route, and recovery waits for that route or a verified explicit
migration. No automatic writable failover is configured. A retained previous
home stays charged until cleanup finishes. Use idempotency keys on allocation,
version and copy requests and check their operation status before retrying.

## Acceptance

The bounded implementation supports up to 256 files, 4 MiB per file, and 64 MiB
per version. The catalog currently permits 64 allocation records per project,
32 version records and four pending versions per allocation, and up to
16 simultaneous copy records. Run a workload with enough byte headroom for
history and the temporary copy. Quota, operation progress, latest verified
timestamps and caller metadata are available in the dashboard and SDKs.

`TestStorageHTTPWithNoCompute` covers the storage-only API. Run
`TestStorageWorkspaceAcceptance` against local object fixtures by default.
To exercise a real S3-compatible store, set
`DIFFERENTLY_TEST_ALLOCATIONS_S3_ENDPOINT`,
`DIFFERENTLY_TEST_ALLOCATIONS_S3_BUCKET` and
`DIFFERENTLY_TEST_ALLOCATIONS_S3_CREDENTIAL` with the existing credentials JSON.
For Azure and GCS API acceptance, set
`DIFFERENTLY_TEST_ALLOCATIONS_AZURE_ENDPOINT`,
`DIFFERENTLY_TEST_ALLOCATIONS_AZURE_CONTAINER`,
`DIFFERENTLY_TEST_ALLOCATIONS_GCS_BUCKET` and
`DIFFERENTLY_TEST_ALLOCATIONS_GCS_SIGNER` and provide runtime ADC and an Azure
credential. The test uses isolated storage prefixes and two local execution
roots. Cloud-pool acceptance uses the same workspace commands against an
approved installation with an Azure and a GCP execution pool.

[Acceptance record](../../deploy/demo/storage-allocations/VERIFICATION.md)
