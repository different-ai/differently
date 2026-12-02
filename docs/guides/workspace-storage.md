# Set up portable workspace storage

A Differently installation can store workspace seeds, files, checkpoints and
operation state in one private object store. Choose Azure Blob Storage, Amazon
S3, Google Cloud Storage or an existing S3-compatible bucket. The control plane
and execution pools can run on any of these clouds or elsewhere. [Portable workspace lifecycle](workspaces.md)

Run `differently setup workspace-storage azure`, `aws`, `gcs` or `s3` with the
destination flags. The default command is a preview. Azure, AWS and GCS use the
current cloud CLI session for discovery and setup. Use `--subscription`,
`--account` or `--project` to pin the destination in scripts. The preview shows the resolved
account or project, region, storage and prefix, identity requirements,
retention, and the cloud commands proposed. `--create` includes creation of
missing resources. Add `--apply` to print and apply the plan without a prompt.
Add `--helm-values` to emit a values file on stdout and the plan on stderr.
These commands use the operator's cloud identity. The server uses its own
runtime identity.

To give projects storage allocations with their own stable IDs, export a
registered pool with `--storage-pool NAME`. [Storage allocations](storage-allocations.md)

## Azure Blob Storage

Start with an existing resource group and a Microsoft Entra identity. Pass the
identity's object ID for role assignments. For workload identity also pass its
client ID. Preview the following command, then add `--apply --helm-values >
workspace-storage.yaml` when ready to create the destination and save the Helm
values.

```sh
differently setup workspace-storage azure \
  --subscription "$AZURE_SUBSCRIPTION_ID" --resource-group "$AZURE_RESOURCE_GROUP" \
  --storage-account "$AZURE_STORAGE_ACCOUNT" --container workspaces --region eastus \
  --principal-object-id "$AZURE_PRINCIPAL_ID" --client-id "$AZURE_CLIENT_ID" \
  --service-account differently-storage --namespace differently --create --grant-runtime-access
```

The new StorageV2 account uses Standard_LRS, HTTPS, minimum TLS 1.2, disabled
anonymous and shared-key access, and blob soft delete: a deleted or overwritten
blob stays recoverable for `--soft-delete-days` (default 7, the same as a new
GCS bucket; 1 to 365, or 0 to turn it off). Soft-deleted data is billed as
storage until it expires. An existing account must disable anonymous
blob access, and the chosen container must be private and writable. Omit
`--create` to require the existing account and container. A connect preview
shows soft-delete, versioning and lifecycle settings and preserves those settings;
`--soft-delete-days` applies only to an account setup creates.

The optional role changes grant **Storage Blob Data Contributor** on the
container and **Storage Blob Delegator** on the storage account. The operator
needs permission to write those role assignments. On AKS with workload identity
enabled, configure a federated identity credential for the cluster issuer
and subject `system:serviceaccount:<namespace>:differently-storage`. The Helm
values annotate the Kubernetes service account and label the server pod. Use
`--identity default` with a managed identity on a VM or a suitable environment
credential. A signed-in Azure CLI user can run a local development server with
`--identity default --principal-type user` and the same scoped roles.
[Azure workload identity](https://learn.microsoft.com/en-us/azure/aks/workload-identity-overview)
and [Blob delegation roles](https://learn.microsoft.com/en-us/rest/api/storageservices/get-user-delegation-key).

The server requests a user delegation key using Entra. Direct transfers use
five-minute HTTPS SAS for one blob. Upload grants can create only the staging
blob. Download grants read the requested content blob.

## Amazon S3

Start with an existing IAM role for the server. On EKS, the server gets that
role through EKS Pod Identity (`--identity pod-identity`, the default) or IAM
roles for service accounts (`--identity irsa`). On an EC2 instance, use the
instance role with `--identity default`. Preview the following command, then
add `--apply --helm-values > workspace-storage.yaml` when ready.

```sh
differently setup workspace-storage aws \
  --account "$AWS_ACCOUNT_ID" --bucket "$S3_WORKSPACE_BUCKET" --region us-east-2 \
  --role-arn "arn:aws:iam::$AWS_ACCOUNT_ID:role/differently-server" \
  --cluster "$EKS_CLUSTER" --service-account differently --namespace differently \
  --create --grant-runtime-access
```

A new bucket has ACLs disabled (Object Ownership is bucket owner enforced),
all four Block Public Access settings, S3's default encryption and a
`managed-by=differently` tag that `differently cloud inventory` finds.
Versioning is on, with a lifecycle rule that expires replaced and deleted
versions after seven days, the counterpart of GCS soft delete. An existing
bucket must block public access and disable ACLs, and must not use S3 Object
Lock, which would block workspace state updates. Omit `--create` to require
an existing bucket. The plan shows the bucket's versioning and lifecycle rules,
and a KMS key the role must also be allowed to use.

With `--grant-runtime-access`, setup puts an inline policy named
`differently-workspace-<bucket>` on the role: `s3:ListBucket` on the bucket and
`s3:GetObject`, `s3:PutObject` and `s3:DeleteObject` under the workspace
prefix. With `--identity pod-identity` and `--cluster`, it also associates the
role with the Kubernetes service account (`--cluster-region` when the cluster
is in another region). The role's trust policy is yours to set: Pod Identity
needs `pods.eks.amazonaws.com` allowed to call `sts:AssumeRole` and
`sts:TagSession`, and IRSA needs the cluster's OIDC provider and the service
account's subject. The Helm values annotate the service account for IRSA, and
allow egress to the EKS Pod Identity Agent or, for the instance role, to the
instance metadata service. An instance role is reachable from pods only when
the instance's metadata hop limit is 2 or more, which also lets every pod on
the node use it, so prefer Pod Identity or IRSA on shared nodes.
[EKS Pod Identity](https://docs.aws.amazon.com/eks/latest/userguide/pod-identities.html)
and [IRSA](https://docs.aws.amazon.com/eks/latest/userguide/iam-roles-for-service-accounts.html).

The configuration names no key: `awsIdentity: default` makes the server use the
AWS SDK's default credential chain. Temporary credentials are renewed well
before they expire. Direct transfers use five-minute presigned URLs for one
object; uploads bind the size, the SHA-256 checksum and a new staging object.

## Google Cloud Storage

Use a project with the Cloud Storage API and an existing signing service
account. The control plane authenticates with Application Default Credentials
(ADC) for that identity. For a control plane on GKE, use `--identity gke` and
set the Kubernetes service account explicitly.

```sh
differently setup workspace-storage gcs \
  --project "$GOOGLE_PROJECT_ID" --bucket "$GCS_WORKSPACE_BUCKET" --region us-central1 \
  --signing-service-account "$GCS_SIGNING_SERVICE_ACCOUNT" --identity gke \
  --service-account differently-storage --namespace differently --create --grant-runtime-access
```

A new bucket has uniform bucket-level access, enforced public access
prevention and soft delete for `--soft-delete-days` (default 7; 7 to 90, or 0
to turn it off). An existing bucket must have the
same access protections. A minimum retention policy or default object hold
can block workspace state updates, so setup requires a bucket without either.
Omit `--create` to require an existing bucket. The plan shows the bucket's
retention, lifecycle and versioning policy.

With `--grant-runtime-access`, setup can enable the IAM Service Account Credentials
API in the signing account's project and grant **Storage Object User** on the
bucket. It grants **Service Account Token Creator** on the signing service
account to itself. When managing roles separately, a role with
`iam.serviceAccounts.signBlob` scoped to the signer is sufficient for the
signing call. On GKE, link the namespace and Kubernetes service account to
the Google service account with **Workload Identity User**. The Helm values
annotate the service account and enable egress to the GKE metadata server.
Outside GKE, use `--identity adc` and provide ADC through the host identity or
a mounted external account configuration. [GKE identity setup](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/workload-identity)
and [GCS signature creation](https://docs.cloud.google.com/storage/docs/authentication/creating-signatures).

The server asks IAM to sign five-minute V4 URLs through the Google service
account. The URL binds the HTTP method and object key. Uploads bind the size
and require a new staging object.

## Existing S3-compatible storage

Use a private bucket and an HTTPS endpoint. For Amazon S3 itself, prefer the
`aws` command above, which needs no stored key. Create an installation credential
with list, read, write and delete access scoped to the workspace prefix. Store
the credential as JSON with `accessKey` and `secretKey` in a server-side
reference. This example expects a Kubernetes Secret named
`differently-workspace-s3` with that JSON stored at `credentials.json`.

```sh
differently setup workspace-storage s3 \
  --endpoint "$S3_ENDPOINT" --bucket "$S3_BUCKET" --region us-east-1 \
  --existing-secret differently-workspace-s3 --secret-key credentials.json \
  --helm-values > workspace-storage.yaml
```

S3 setup renders configuration for an existing destination. Review the
bucket's access and retention settings with its operator. Outside Kubernetes,
use the existing `env:`, `file:` or `secret:` reference support. An existing
workspace configuration without `driver` keeps using the S3 driver.

## Deploy and verify

Layer the generated values on your installation values. Keep that storage
values file with the release configuration for upgrades. If you already use
`server.extraEnv`, combine the arrays in your values so all entries are
preserved. The chart renders configuration and identity references and allows
server HTTPS egress to the configured `networkPolicy.server.egress.providerCIDRs`.
If you use an S3 endpoint on another port, add the relevant port and peer to
`networkPolicy.server.egress.extra`. For a private network, make sure the
server and direct-transfer clients can reach the object endpoint. A sandbox
pool that reaches the control plane through its backend connection can use
`--relay-pools POOL_A,POOL_B` to relay workspace bytes via the server. The
operator publishing a seed still needs access to the object endpoint.

Use `workspace seed` to publish a small starter directory. Create a workspace
with `--seed NAME@VERSION`, attach it to pool A, and use `workspace wait` for the
attach operation. Check the seed bytes, edit a file, stop its writers, and use
`workspace move WORKSPACE --pool POOL_B --quiesced`. Wait for it to succeed and
verify the bytes in pool B. Edit the file again, stop writers, and move back
to pool A. Check the returned bytes and use `workspace manifest WORKSPACE` to
check the last committed SHA-256. Record each operation ID, the pool names and
the file hash in acceptance evidence. Treat the transfer URLs as credentials.

For an opt-in check of the real object store with two isolated local execution
roots, use `go test -v ./internal/server -run TestWorkspaceManagedStore/azure`
with `DIFFERENTLY_TEST_WORKSPACE_AZURE_ENDPOINT` and
`DIFFERENTLY_TEST_WORKSPACE_AZURE_CONTAINER` set. For GCS use
`TestWorkspaceManagedStore/gcs` with `DIFFERENTLY_TEST_WORKSPACE_GCS_BUCKET` and
`DIFFERENTLY_TEST_WORKSPACE_GCS_SIGNER` set. For Amazon S3 use
`TestWorkspaceManagedStore/aws` with `DIFFERENTLY_TEST_WORKSPACE_AWS_BUCKET` and
`DIFFERENTLY_TEST_WORKSPACE_AWS_REGION` set and AWS credentials in the
environment; that check has not been run against a real bucket yet. Each run leaves its own
`workspace-acceptance-*` prefix for inspection.

The server checks the size and SHA-256 before it publishes a seed or checkpoint.
The restore helper verifies downloaded content before using it. Helm upgrades,
release removal and sandbox teardown leave storage in place. Apply a storage
lifecycle policy separately and preserve the state, seed, checkpoint and
content objects required for restore.
