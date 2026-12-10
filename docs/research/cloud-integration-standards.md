# Cloud integrations against the standards (2026-12-02)

Question: where does Differently's work with Google Cloud, Azure and AWS
follow a standard people already know, and where does it use something of its
own that a standard already covers? The rule this is checked against is in
[AGENTS.md](../../AGENTS.md): prefer a cloud's own API, CLI, identity and
deployment format to one of ours, and a format people already write to a new
one.

This is a review. It changes no integration code. It read the code at
`origin/pre-release` (`c3e9295`) and checked each claim about a provider
against that provider's documentation on 2026-12-02
([sources](#sources)). Nothing was run against a real cloud.

Legend: **Standard** = the cloud's or the ecosystem's own way. **Own** =
something Differently made. **Checked** = the provider page was read for this
review; a claim without it is in [what was not examined](#what-was-not-examined).

## Summary

Most of the integration is standard already, and the standard parts are the
ones that touch a cloud directly:

- Clusters are deployed by each cloud's deployment service, in its format,
  with its preview: Infrastructure Manager, ARM and CloudFormation.
- The CLI signs in to nothing itself. It uses the `gcloud`, `az` and `aws`
  sessions on the machine.
- The server reaches object storage through each cloud's SDK and default
  credential chain, with workload identity on all three clouds and no stored
  key.
- The chart follows Helm's conventions (`existingSecret`, service account
  annotations, extra volumes).

The inventions are in the layer above, where Differently describes a thing a
second time or carries a format of its own:

- **The same cluster is described twice** on Google Cloud and Azure (create
  commands and a rendered file), and twice on AWS (a CloudFormation template
  and a Terraform module that differ).
- **Cloud resources are created by two mechanisms**: rendered deployment
  files for clusters, and a separate plan-and-apply of CLI commands for
  storage and its identity.
- **Small formats of our own** stand where a known one exists: a Terraform
  writer, a JSON credential for S3-compatible storage, a JSON inventory
  definition, hand-written clients for the three secret stores.
- **The cloud secret stores and the server do not meet** except through a
  path documented for Azure only.

Later the same day a direction was chosen: Terraform for the cloud resources
an application needs. [Section 3](#3-terraform-for-the-cloud-resources-an-application-needs)
checks its assumptions and recommends moving the clusters to it too. That
was approved, and it changes the ranked list in section 2.

## 1. Integration points by cloud

### Clusters: `differently cloud diff`, `apply` and `render`

| Integration point | Google Cloud | Azure | AWS | Files |
|---|---|---|---|---|
| Deployment format and service | **Standard.** A Terraform module applied by Infrastructure Manager, which keeps the state. Deployment Manager's support ended on 1 April 2026 and Google points to Infrastructure Manager (checked). | **Standard.** An ARM template at subscription scope, applied with `az deployment sub create`. Microsoft suggests Bicep for writing templates; ARM JSON is what Bicep produces, so it suits a generated file (checked). | **Standard.** A CloudFormation template applied with `aws cloudformation deploy`. | `cmd/differently/infra_render.go:84`, `:701`; `cmd/differently/infra_aws.go:194` |
| What is in the file | Standard resources (`google_container_cluster`, `google_container_node_pool`), **written by our own HCL writer**. | Standard resource (`Microsoft.ContainerService/managedClusters`) in a nested deployment, built as a Go map. | **Own:** 24 resources listed by hand, including a whole VPC (subnets, routes, NAT gateway), two IAM roles, the OIDC provider and two add-ons. AWS publishes a CloudFormation template for exactly this VPC, and `deploy/terraform/aws` already builds the same cluster from the `terraform-aws-modules` VPC and EKS modules (checked: the AWS template exists). | `cmd/differently/infra_render.go:160`, `:240`, `:344`, `:429`; `cmd/differently/infra_aws.go:79`; `deploy/terraform/aws/main.tf:99`, `:118` |
| Preview before a deploy | **Standard.** An Infrastructure Manager preview, exported and summarised. | **Standard.** `az deployment sub what-if`. | **Standard.** A change set, which AWS documents as the way to preview a stack change (checked). | `cmd/differently/infra_render.go:881`; `cmd/differently/infra_aws.go:261` |
| Removing what apply created | **Standard.** Delete the Infrastructure Manager deployment. | **Gap.** ARM's incremental mode never deletes (checked), so the guide says to delete the resource group by hand. A deployment stack takes the same ARM JSON and owns removal (checked). | **Standard.** Delete the stack. | `docs/guides/infrastructure-file.md` ("Removing it") |
| Creating without a file: the install wizard and `--add-only` | **Standard commands, own duplicate.** `gcloud container clusters create` with the flags that match the rendered module. | **Standard commands, own duplicate.** `az aks create` with the flags that match the template. | **None.** `--add-only` cannot create an EKS cluster, and the wizard offers Azure and Google Cloud only. | `cmd/differently/install_cluster.go:147`, `:212`; `cmd/differently/infra.go:316` |
| Drift | **Own, beside the standard.** Diff compares three fields it reads with `describe` (location, machine type, node count), then apply also shows the cloud's preview. | Same. | Same, plus stack status checks. | `cmd/differently/infra.go:606`; `cmd/differently/infra_aws.go:235` |
| Ownership labels | **Own keys, justified.** `managed-by=differently` and `differently-installation=NAME` as GKE resource labels. Kubernetes's `app.kubernetes.io/managed-by` cannot be used: a Google Cloud label key takes only lowercase letters, digits, underscores and dashes (checked). | Same keys as tags. | Same keys as tags on the stack and its resources. | `cmd/differently/infra.go:251`; `internal/cloudadmin/inventory.go:16` |
| kubectl context | **Standard.** `gke_PROJECT_LOCATION_NAME`, what `get-credentials` writes. | **Standard.** The cluster name, what `az aks get-credentials` writes. | **Own.** `CLUSTER-TARGET`, set with `--alias`. Without it the context is the cluster's ARN (checked), which is what `differently discover` looks for. | `cmd/differently/infra.go:225`, `:420`; `cmd/differently/discover.go:411` |
| Node size | **Own, justified.** `small`, `standard`, `large` map to a machine type per cloud; `machineType` on a target replaces the class. No standard names a size across clouds. | Same. | Same. | `cmd/differently/infra.go:73` |
| Terraform for teams that run it | **Standard.** The same module. | **Standard.** An `azurerm` module. | **Gap.** No module is rendered, though `deploy/terraform/aws` exists. | `cmd/differently/infra_render.go:104`; `deploy/terraform/aws` |

### The cloud CLIs: sign-in, discovery, inventory

| Integration point | Google Cloud | Azure | AWS | Files |
|---|---|---|---|---|
| Sign-in | **Standard.** The active `gcloud` account, or `identity` on a target. | **Standard.** The `az` session and its subscriptions. | **Standard.** The `aws` credentials or a named `profile`, checked with `sts get-caller-identity` against the target's account. | `cmd/differently/install_wizard.go:121`; `cmd/differently/infra.go:430` |
| Finding clusters | **Standard.** `gcloud container clusters list`. | **Standard.** `az aks list`. | **Standard.** `aws eks list-clusters`. | `cmd/differently/discover.go:178`, `:336`, `:364` |
| Inventory of what Differently created | **Standard.** Cloud Asset Inventory (`gcloud asset search-all-resources`), searched by label (checked). | **Standard API, one call per subscription.** The ARM resource list through `az rest`, plus `az group list`. Azure Resource Graph (`az graph query`) answers the same question across subscriptions in one query (checked). | **Standard.** The Resource Groups Tagging API, per region, because `GetResources` is scoped to the region called (checked). | `internal/cloudadmin/inventory_google.go:64`, `internal/cloudadmin/inventory.go:191`; `internal/cloudadmin/inventory_aws.go:43` |
| Inventory export and compare | **Own.** `cloud inventory --export` writes a version 1 JSON "definition" and `--compare` reports drift against it. It overlaps the setup file and each cloud's own record of a deployment. | Same. | Same. | `internal/cloudadmin/definition.go:10`; `cmd/differently/cloud.go:29` |
| Ownership by name | **Own.** A resource with no label counts as found when its name starts `differently-`, `dly-` or `dly:`, and an older `dly-installation` label is still read. | Same. | Same. | `internal/cloudadmin/inventory.go:50`, `:59` |
| Explaining a CLI failure | **Own, justified.** The wizard reads the CLI's error text for a disabled API, an expired sign-in or a missing permission, and offers the fix. The CLIs give no steadier signal for these. | Same. | Same. | `cmd/differently/install_cluster.go:68`; `cmd/differently/infra.go:446` |

### Secrets and credentials

| Integration point | Google Cloud | Azure | AWS | Files |
|---|---|---|---|---|
| `cloud secrets publish` | **Standard API, own client.** A token from `gcloud auth print-access-token`, then hand-written calls to the Secret Manager REST API. | **Standard API, own client.** A token from `az account get-access-token`, then a hand-written call to the Key Vault REST API. | **Standard API, own client.** Credentials from `aws configure export-credentials`, then a hand-built JSON 1.1 request signed with SigV4. The AWS SDK is already a dependency, and its default chain reads the same CLI profiles. | `internal/cloudadmin/secrets.go:115`, `:132`, `:172`; `internal/cloudadmin/secrets_aws.go:40`, `:77` |
| How the server reads a cloud secret | **Not documented.** GKE has a Secret Manager add-on built on the Secrets Store CSI Driver (checked). | **Standard, documented.** The Key Vault provider for the Secrets Store CSI Driver, an AKS add-on, mounted with the chart's `extraVolumes` and read as `file:` (checked). | **Not documented.** The AWS provider for the same driver (ASCP) works with EKS Pod Identity (checked). | `docs/deploy/azure.md` ("Provider credentials with Azure Key Vault"); `docs/deploy/aws.md`; `docs/deploy/gcp.md` |
| Credential references | **Standard shape.** `env:NAME` and `file:/path` are the same idea and spelling as the OpenTelemetry Collector's `env` and `file` providers (checked). | Same. | Same. | `docs/guides/keys-and-providers.md` |
| Stored secrets (`secret:NAME`) | **Own, justified.** AES-256-GCM under one key held in an environment variable or a file. It exists so a provider key can be added through the API on an installation with no cloud secret store. The key cannot be rotated yet. Kubernetes's own answer to the same problem is envelope encryption under a key in an external KMS (KMS v2, checked). | Same. | Same. | `internal/secrets/secrets.go:1` |
| Credential for S3-compatible storage | n/a | n/a | **Own.** JSON with `accessKey` and `secretKey`. Every S3 tool reads `aws_access_key_id` and `aws_secret_access_key` from the shared credentials file, or `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` (checked). | `internal/server/workspace_storage.go:57`; `cmd/differently/setup_workspaces.go:106` |

### Identity for workspace and storage-pool storage

| Integration point | Google Cloud | Azure | AWS | Files |
|---|---|---|---|---|
| Server client and credentials | **Standard.** The Cloud Storage client with Application Default Credentials. | **Standard.** `azblob` with `WorkloadIdentityCredential` or `DefaultAzureCredential`. | **Standard.** The S3 client with the SDK's default chain: Pod Identity, IRSA or the instance role. | `internal/workspace/gcs.go:32`; `internal/workspace/azure.go:33`; `internal/workspace/s3.go:38` |
| Short-lived transfer links | **Standard.** V4 signed URLs, signed with IAM `signBlob` on a service account, which Google documents for this (checked). | **Standard.** A user delegation SAS from an Entra identity. | **Standard.** Presigned URLs. | `internal/workspace/gcs.go:162`; `internal/workspace/azure.go:133`; `internal/workspace/s3.go:137` |
| Workload identity setup | **Standard, the older form.** The Kubernetes service account is linked to a Google service account with `iam.gke.io/gcp-service-account` and `roles/iam.workloadIdentityUser`. Google's stated best practice is to grant the Kubernetes service account's own principal identifier, and to keep linking for APIs that need it (checked). | **Standard.** `azure.workload.identity/client-id` and `tenant-id` on the service account, `azure.workload.identity/use` on the pod (checked). | **Standard.** EKS Pod Identity by default, which AWS recommends, with IRSA as an option (checked). The rendered cluster also creates an OIDC provider, which only IRSA needs. | `internal/cloudadmin/workspace_gcs.go:94`; `internal/cloudadmin/workspace_azure.go:154`; `internal/cloudadmin/workspace_aws.go:214`, `:257`; `cmd/differently/infra_aws.go:122` |
| Naming the identity in the setup file | **Own.** `signer`, and ADC is implied. | **Own.** `azureIdentity: workload` or `default`. | **Own.** `awsIdentity: default`. Three fields say one thing: use the identity the workload already has. | `internal/config/workspaces.go:12` |
| Creating the bucket and its grants | **Standard commands, own engine.** `setup workspace-storage` plans a list of `gcloud` commands and runs them, apart from the rendered file that holds the cluster. | Same, with `az`. | Same, with `aws`. | `internal/cloudadmin/workspace_storage.go:105`; `internal/cloudadmin/workspace_gcs.go`, `workspace_azure.go`, `workspace_aws.go` |

### The chart, releases and the deploy guides

| Integration point | Google Cloud | Azure | AWS | Files |
|---|---|---|---|---|
| Chart conventions | **Standard.** Chart API v2 with a values schema, `existingSecret` and `existingSecretKey`, `serviceAccount.annotations`, `extraEnv`, `extraVolumes`, cert-manager annotations, a ServiceMonitor. | Same. | Same. | `deploy/helm/differently/values.yaml`; `deploy/helm/differently/templates/serviceaccount.yaml` |
| Where the chart comes from | **Own.** A `.tgz` attached to the GitHub release and embedded in the CLI. The images go to `ghcr.io`, and the OpenWork chart the wizard installs already comes from `oci://ghcr.io/…`. Helm's documentation recommends OCI registries for charts (checked). | Same. | Same. | `.github/workflows/release.yml:72`; `deploy/helm/chart.go`; `cmd/differently/install_openwork.go:21` |
| Exposing the API | **Older standard.** An `Ingress` only. The Ingress API is frozen, Kubernetes recommends Gateway, and ingress-nginx stopped being maintained in March 2026 (checked). | Same. | Same; the guide uses the AWS Load Balancer Controller's Ingress annotations. | `deploy/helm/differently/templates/ingress.yaml`; `docs/deploy/aws.md` |
| Egress for workload identity | **Own values, justified.** `networkPolicy.server.egress.gkeWorkloadIdentity` opens the metadata server address. | n/a | **Own values, justified.** `eksPodIdentity` and `awsInstanceMetadata` open the agent's and the metadata service's addresses. | `deploy/helm/differently/templates/networkpolicy.yaml:104` |
| OpenSandbox charts | **Own copy, justified.** Vendored and embedded because OpenSandbox publishes no chart repository. | Same. | Same. | `deploy/opensandbox/README.md` |
| Deploying from CI | **Standard.** `google-github-actions/auth` with GitHub's OIDC token. | **Standard.** `azure/login` with the same. | **Gap.** The kit has no AWS path. | `deploy/github-actions/differently.yml:95`, `:113` |

## 2. Recommended changes, ranked

Ranked by how much invention each removes for its cost. None is done here.

### 1. Describe each cluster once: the wizard and `--add-only` deploy the rendered file

- **Standard:** each cloud's deployment service, which `cloud apply` already
  uses.
- **Today:** `clusterCreateCommands` holds a second description of the GKE
  and AKS cluster as CLI flags. Tests keep it equal to the rendered file.
  AWS has no such path, so the wizard cannot create an EKS cluster at all.
- **Change:** the wizard's **Create a Kubernetes cluster** step and a missing
  cluster under `--add-only` render the target and deploy it, with the same
  preview. `--add-only` keeps its meaning for a cluster that exists: add
  labels, connect kubectl, install OpenSandbox, change nothing else.
- **Files:** `cmd/differently/install_cluster.go` (`clusterCreateCommands`,
  `installCreateFix`, `resolveInstallFix`), `cmd/differently/infra.go`
  (`planInfraTarget`), `cmd/differently/console_install.go`, the wizard's
  pages, `docs/guides/install-wizard.md`, `docs/guides/infrastructure-file.md`.
- **Stays ours:** the install wizard, its list of fixes, the shape in the
  setup file.
- **Size:** medium. It also gives the wizard AWS.

### 2. Build the AWS cluster from published parts, and keep one AWS description

- **Standard:** AWS's own CloudFormation template for an EKS VPC with public
  and private subnets, and the `terraform-aws-modules` VPC and EKS modules
  that `deploy/terraform/aws` already uses.
- **Today:** `renderCFN` lists the network, roles, cluster, add-ons and node
  group by hand, and `deploy/terraform/aws` describes a different cluster
  (a KVM node group, other metadata hop limits). Neither has been deployed.
- **Change:** render the Terraform module for an AWS target from
  `deploy/terraform/aws`, which fills the missing `--format terraform` case,
  and make the CloudFormation template a thin one over AWS's VPC template as
  a nested stack. Decide which of the two is the default by running both
  once. Drop the OIDC provider if Pod Identity stays the only default.
- **Files:** `cmd/differently/infra_aws.go`, `cmd/differently/infra_render.go`
  (`renderInfra`), `deploy/terraform/aws`, `docs/deploy/aws.md`,
  `docs/guides/infrastructure-file.md`.
- **Stays ours:** the target's fields and the ownership tags.
- **Size:** medium. The GKE and AKS files are three resources each and gain
  little from a module; leave them.

### 3. Put storage and its identity in the same deployment file as the cluster

- **Standard:** the same three deployment services. The resources exist in
  each format: `AWS::S3::Bucket`, `AWS::IAM::Role` and
  `AWS::EKS::PodIdentityAssociation`; a storage account, a container, role
  assignments and a federated identity credential in ARM; a bucket and IAM
  members in the Google provider.
- **Today:** `internal/cloudadmin/workspace_*.go` is a second plan-and-apply
  engine of about 870 lines that reads the cloud with CLI commands, lists
  the commands to run and runs them. It has no preview from the cloud and no
  record of what it created beyond tags.
- **Change:** a storage pool whose `ownership` is `managed` is rendered into
  its target's file and deployed, previewed and removed with it.
  `setup workspace-storage` keeps the part no deployment file can do: check
  an existing bucket (an `imported` storage pool) and print the Helm values.
- **Files:** `internal/cloudadmin/workspace_storage.go`, `workspace_aws.go`,
  `workspace_azure.go`, `workspace_gcs.go`, `cmd/differently/setup_workspaces.go`,
  `cmd/differently/infra_render.go`, `cmd/differently/infra_aws.go`,
  `docs/guides/workspace-storage.md`, `docs/guides/storage-allocations.md`.
- **Stays ours:** storage pools, allocations and the checks on an imported
  bucket's settings.
- **Size:** large. It is the biggest single piece of own machinery here.

### 4. Reach each cloud's secret store the same standard way on all three clouds

- **Standard:** the Secrets Store CSI Driver with each cloud's provider: the
  AKS add-on `azure-keyvault-secrets-provider`, GKE's Secret Manager add-on,
  and ASCP on EKS with Pod Identity. Mounted files are read as `file:`
  references and picked up without a restart.
- **Today:** `cloud secrets publish` writes to all three stores, but only the
  Azure guide says how the server reads one back. On Google Cloud and AWS a
  published secret has no documented way to the server.
- **Change:** write the same section for GKE and EKS, turn the add-on on in
  the rendered cluster, and have `cloud secrets publish` print the `file:`
  reference and the `SecretProviderClass` for what it wrote.
- **Files:** `docs/deploy/gcp.md`, `docs/deploy/aws.md`,
  `cmd/differently/infra_render.go`, `cmd/differently/infra_aws.go`,
  `cmd/differently/cloud.go`. The chart needs nothing: `server.extraVolumes`
  is there.
- **Stays ours:** `secret:` stored secrets, for installations with no cloud
  secret store, and the three reference forms.
- **Size:** small for the guides, medium with the add-ons. Syncing a mounted
  secret into a Kubernetes Secret is still an alpha feature of the driver
  (checked), so prefer `file:` to the synced Secret.

### 5. Deploy Azure targets as deployment stacks

- **Standard:** `az stack sub create`, generally available, which takes the
  same ARM JSON and records what it manages. `--action-on-unmanage` says
  whether resources that leave the template are deleted or detached.
- **Today:** apply cannot remove anything on Azure, and it decides whether a
  resource group is ours by reading its tags (`infraGroupBelongsElsewhere`).
- **Change:** deploy with `az stack sub create`, keep
  `az deployment sub what-if` as the preview, and let the stack answer
  "is this ours" and "remove it".
- **Files:** `cmd/differently/infra_render.go` (`infraNativeAction`,
  `infraGroupBelongsElsewhere`, `infraApplyCommand`),
  `docs/guides/infrastructure-file.md`.
- **Stays ours:** the tags, which inventory still reads.
- **Size:** small. Whether a stack has a what-if of its own was not found on
  the pages read; `az stack sub validate` is listed.

### 6. Render Terraform as JSON and delete the HCL writer

- **Standard:** Terraform's JSON configuration syntax (`main.tf.json`), which
  HashiCorp describes as meant for generated configuration.
- **Today:** `hclWriter` reimplements `tofu fmt` alignment so the output is
  byte-stable, and a marker comment says the file is generated.
- **Change:** build the module as a Go map and marshal it, as the ARM and
  CloudFormation renderers already do. Sorted keys give the same
  determinism. A `"//"` key carries the generated-by note.
- **Files:** `cmd/differently/infra_render.go` (`hclWriter`, `renderGKE`,
  `renderAKS`, `infraGenerated`), `examples/infrastructure/infra*`,
  `make infra-validate`.
- **Stays ours:** nothing in this layer.
- **Size:** small to medium. Run one Infrastructure Manager preview first:
  its documentation does not say whether it accepts `.tf.json`.

### 7. Take S3-compatible credentials in AWS's own format

- **Standard:** the shared credentials file (`aws_access_key_id`,
  `aws_secret_access_key`) and the matching environment variables, which
  MinIO, R2 and every S3 client document.
- **Today:** `credentialRef` must point at JSON with `accessKey` and
  `secretKey`, a format no other tool writes.
- **Change:** a `file:` reference names a shared credentials file; an `env:`
  or `secret:` reference holds the same two lines. Remove the JSON form.
- **Files:** `internal/server/workspace_storage.go`, `internal/config/workspaces.go`,
  `cmd/differently/setup_workspaces.go`, `docs/guides/workspace-storage.md`,
  the storage test's `DIFFERENTLY_TEST_ALLOCATIONS_S3_CREDENTIAL`.
- **Stays ours:** the reference itself.
- **Size:** small.

### 8. Use the clouds' clients where we wrote our own

- **Standard:** the AWS SDK's Secrets Manager client with its default
  credential chain, Azure's `azsecrets` with `AzureCLICredential`, the Google
  API client for Secret Manager; and Azure Resource Graph for inventory.
- **Today:** `cloud secrets publish` borrows a token from each CLI and speaks
  three REST dialects by hand, one of them a signed AWS JSON 1.1 request.
  Azure inventory pages through one subscription at a time.
- **Change:** call the SDK clients. On Google Cloud keep the token from
  `gcloud auth print-access-token`, because Application Default Credentials
  do not read a `gcloud auth login` session (checked). Query Azure with
  `az graph query`.
- **Files:** `internal/cloudadmin/secrets.go`, `secrets_aws.go`,
  `internal/cloudadmin/inventory.go` (`azureResources`), `go.mod`.
- **Stays ours:** validating every destination before any write, and the
  receipts that never carry a provider's response body.
- **Size:** medium. It adds two SDK modules, which the "prefer the standard
  library" rule weighs against; the hand-written AWS call is the one worth
  replacing even if the others stay.

### 9. Use each tool's default names

- **Standard:** the ARN context `aws eks update-kubeconfig` writes; the GKE
  principal identifier for a Kubernetes service account; one word for
  "the identity this workload already has".
- **Today:** AWS targets get an alias context while GKE and AKS keep their
  defaults; GKE storage setup links a Google service account by annotation;
  the setup file has `azureIdentity`, `awsIdentity` and `signer`; inventory
  still reads `dly-installation` and guesses ownership from names.
- **Change:** drop `--alias`; grant the bucket and signing roles to the
  principal identifier and keep the Google service account only as the
  signer; replace the two identity fields with one `identity: workload` or
  `default`; remove the `dly-installation` and name-match fallbacks.
- **Files:** `cmd/differently/infra.go` (`infraContext`),
  `internal/cloudadmin/workspace_gcs.go`, `internal/config/workspaces.go`,
  `internal/cloudadmin/inventory.go` (`named`, `ownership`), the storage
  guides.
- **Stays ours:** the `signer` field, which signed URLs need.
- **Size:** small each. The GKE change needs one run to confirm `signBlob`
  accepts a federated principal.

### 10. Publish the chart to an OCI registry, and offer a Gateway route

- **Standard:** `helm push` to `oci://ghcr.io/different-ai/charts`, beside
  the images; a Gateway API `HTTPRoute` as an alternative to `Ingress`.
- **Today:** the chart is a release attachment and a copy inside the CLI,
  and the chart can expose the API through `Ingress` only.
- **Change:** push the packaged chart in the release workflow and use the
  `oci://` address in the guides; keep the embedded copy for the wizard and
  for air-gapped installs. Add `gateway.enabled` with an `HTTPRoute`.
- **Files:** `.github/workflows/release.yml`, the deploy guides,
  `deploy/helm/differently/templates/` (a new `httproute.yaml`),
  `values.yaml`, `values.schema.json`.
- **Stays ours:** nothing in this layer.
- **Size:** small each.

### Found and left as it is

These are Differently's own and should stay.

- **The cluster shape in the setup file.** One shape with a target per cloud
  is the product. Cluster API offers declarative clusters across clouds but
  is a set of controllers, which does not fit an installation that starts
  with no cluster.
- **Size classes and ownership label keys**, for the reasons in the table.
- **Stored secrets** and the three credential references.
- **The vendored OpenSandbox charts**, until OpenSandbox publishes them.
- **The own drift check in `cloud diff`.** It answers "is the cluster there
  and whose is it" without a deploy permission. Once
  [change 1](#1-describe-each-cluster-once-the-wizard-and---add-only-deploy-the-rendered-file)
  lands, the cloud's preview can be the only source for "what would change".
- **The inventory definition** (`--export`, `--compare`) is own and overlaps
  the setup file. It is small; remove it when the setup file can list what
  an installation owns, rather than as a change of its own.

## 3. Terraform for the cloud resources an application needs

The design built on this section is
[need recipes and self-serve defaults](need-recipes.md): the recipe per need
and cloud, the profiles, and what a person may adjust.

Added on 2026-12-02, after a direction was chosen: Differently deploys an
application as a Helm chart and creates the databases and caches it needs
with Terraform on AWS, Google Cloud and Azure. The generated files work
with Terraform and OpenTofu. The tool is a required install: Differently
runs whichever of `tofu` or `terraform` is on the machine, and fetches or
bundles neither ([decided](#decided-run-the-installed-tool-redistribute-neither)
the same day). `differently apply` writes secrets as plain Kubernetes
Secrets, and the External Secrets Operator is an option. This section checks
the assumptions behind that against current documentation, then answers
whether the clusters should move too. Nothing here was run.

### OpenTofu and Terraform today

| Question | Finding | Checked |
|---|---|---|
| OpenTofu's licence | MPL-2.0. | The repository. |
| Who governs it | It was given to the Linux Foundation; a steering committee decides large changes. It joined the CNCF at Sandbox level on 23 April 2025. | OpenTofu's FAQ, CNCF's project page. |
| Current releases | OpenTofu 1.13.11 (30 November 2026). Terraform 1.17.3 (2 December 2026). | Both release pages. |
| Terraform's licence | Business Source License 1.1 for version 1.6.0 and later; the licensor is IBM. Production use is allowed unless Terraform is offered to others, hosted or embedded, to compete with the paid versions. Embedded means including Terraform's source or executable code. Internal use does not count as competing. Each release becomes MPL 2.0 four years after it is published. | The LICENSE file. HashiCorp's licence FAQ loaded without its answers. |
| The cloud providers' plugins | OpenTofu says it works with the current Terraform providers, and its own registry carries `hashicorp/aws`, `hashicorp/google` and `hashicorp/azurerm`. | OpenTofu's FAQ and registry repository. The versions it serves were not read. |
| The same files in both tools | Both accept `.tf.json`. OpenTofu also reads `.tofu.json`, which wins over a `.tf.json` of the same name. `tofu show -json` gives a plan with `resource_changes`, the shape `infraPlanSummary` already reads. | OpenTofu's syntax and JSON output pages. |
| Terraform AWS modules | `terraform-aws-rds` needs Terraform 1.11.1 or later, `terraform-aws-eks` 1.5.7 or later. Their READMEs mention OpenTofu only in a note on a known limit. No statement of support. | Both READMEs. |
| Cloud Foundation Toolkit | `terraform-google-sql-db` is for Terraform 1.3 or later and tested on 1.6 or later. It does not mention OpenTofu. | Its README. |
| Azure Verified Modules | Microsoft's statement (October 2024, updated March 2026) is that it has no capacity to prioritise OpenTofu support. Module authors are asked not to use features only OpenTofu has. The specification asks Terraform modules to use the AzAPI provider, but the MySQL Flexible Server module also requires `azurerm` 4.55 or later and below 5.0, while the provider is at 5.15. | The AVM discussion and specification, the module's README, the provider's releases. |

What follows from it:

- **The licence allows what was decided** ([below](#decided-run-the-installed-tool-redistribute-neither)).
  Generating files, and running a `terraform` the user installed, includes
  none of Terraform's code, so it is outside what the licence calls
  embedded. Shipping or downloading the `terraform` binary inside
  Differently would include it. The restriction also applies only to an
  offering that competes with the paid versions, and Differently is an
  open-source product that does not. OpenTofu's licence has no such
  condition. This is a reading of the licence text, not legal advice.
- **No module publisher tests on OpenTofu.** "Works with either" is true of
  the language, and nobody upstream promises it for a given module release.
  Differently has to hold that promise itself: pin each module version and
  run `validate` on both tools in CI. `make infra-validate` already runs
  OpenTofu 1.13.11 (`.github/workflows/ci.yml:219`); it has no Terraform run.
- **Module floors differ by cloud.** A recipe built on `terraform-aws-rds`
  cannot run on Terraform older than 1.11.1. That matters on Google Cloud
  only if Infrastructure Manager runs it (below).
- **One provider version per configuration.** The Azure cluster module
  Differently renders asks for `azurerm ~> 5.0`
  (`cmd/differently/infra_render.go:60`), and the AVM MySQL module asks for a
  version below 5.0. The two cannot be in one configuration. Either the
  cluster and the database are separate configurations with separate state,
  or the cluster stays on `azurerm` 4 until the module moves.

### Decided: run the installed tool, redistribute neither

Decided by the owner on 2026-12-02, with the licence findings above as the
reasoning:

- **Generate for both.** The files are `.tf.json` that Terraform and OpenTofu
  both read.
- **Run the installed one.** `tofu` or `terraform` is a required install, as
  `gcloud`, `az`, `aws`, `helm` and `kubectl` already are. Differently runs
  whichever is on the machine.
- **Redistribute neither.** Differently does not bundle, download or install
  either tool.

What the decision still needs, from what this section found:

- **A rule for a machine that has both.** This review suggests `tofu` first,
  because only it can encrypt state, with a setting to choose the other.
- **One tool per installation.** OpenTofu says it reads state written by
  Terraform up to 1.5.x. A laptop with `tofu` and a CI job with `terraform`
  would then share one state file across tools that no longer promise to
  read each other's. Record which tool wrote a target's state and refuse the
  other.
- **A version floor of 1.11.1 for either tool.** Write-only passwords need
  1.11, AWS's recommended S3 lock needs Terraform 1.11, and `terraform-aws-rds`
  needs 1.11.1.
- **A check with a fix.** A missing or old tool is a precondition, reported
  with the install command, the way a missing `helm` is today.

### State

Terraform and OpenTofu record what they created in a state file. It needs a
home that is private, versioned and locked, and it must exist before the
first apply.

| | Google Cloud | Azure | AWS |
|---|---|---|---|
| Standard home | A Cloud Storage bucket (the `gcs` backend). | A blob container (the `azurerm` backend). | An S3 bucket (the `s3` backend). |
| Locking | Built into the backend; nothing else to create. | Built in: Azure locks the blob before a write. | `use_lockfile = true`, a lock object in the same bucket. AWS's own guidance recommends it and says it needs Terraform 1.11 or later; OpenTofu has had it since 1.10. Terraform has deprecated the DynamoDB lock table; OpenTofu has not. |
| Recovery and privacy | Turn on object versioning. | Encrypted at rest; restrict the account with a firewall or private endpoint. | Turn on versioning, SSE-KMS and a policy that refuses plain HTTP. |
| Sign-in to the backend | Application Default Credentials. | Entra ID (`use_azuread_auth`), with `use_cli`, `use_oidc` or `use_msi`, in preference to an access key. | Not read for this review. |

**What Infrastructure Manager handles on Google Cloud.** It runs Terraform in
Cloud Build as a service account you name. It keeps the state for each
deployment and revision, with a copy in a bucket of the project
(`gs://PROJECT_NUMBER-LOCATION-blueprint-config`). A deployment can be locked,
and the state exported or imported (`gcloud infra-manager deployments lock`,
`export-statefile`, `import-statefile`). So it needs no state bucket, no
local tool and no local Google credentials beyond `gcloud`. Its limits: it
runs Terraform only, never OpenTofu, and the versions are 1.2.3, 1.3.10,
1.4.7 and 1.5.7 in the free tier (1.5.7 is the default) and 1.16.5 in a paid
one.

What follows from it:

- **A state bucket per target is a new first step**, and it is the main thing
  the native formats did without: CloudFormation, ARM and Infrastructure
  Manager each keep the record themselves. The bucket cannot be created by
  the configuration whose state it holds. The CLI code that creates a
  private, versioned bucket on each cloud already exists
  (`internal/cloudadmin/workspace_*.go`); this is the job it should keep if
  [change 3](#3-put-storage-and-its-identity-in-the-same-deployment-file-as-the-cluster)
  moves the rest into deployment files.
- **State holds what the provider returns, passwords included**, with two
  ways out. The cloud can keep the password itself, as RDS's managed master
  password does (checked for the recipes design, not here); Cloud SQL has no
  such thing. Or the resource takes a write-only password that is never
  stored: `password_wo` on `google_sql_user`, `root_password_wo` on
  `google_sql_database_instance`, `administrator_password_wo` on
  `azurerm_mysql_flexible_server`, `passwords_wo` on `aws_elasticache_user`.
  Write-only arguments need Terraform 1.11 or OpenTofu 1.11, so they do not
  run on Infrastructure Manager's default 1.5.7. The recipes design
  (PR 247) found these; this review then read the same pages.
  OpenTofu can encrypt state and plan files itself (since 1.7) with a key in
  AWS KMS, Cloud KMS or Azure Key Vault. It is there only when the installed
  tool is OpenTofu.

### Access

| | Google Cloud | Azure | AWS |
|---|---|---|---|
| On a workstation | Application Default Credentials, made with `gcloud auth application-default login`. **This is a separate sign-in:** `gcloud` itself does not use these credentials, so a machine where `differently cloud apply` works today is not signed in for the provider. | The `az login` session; `az` must be on the path. `subscription_id` has been required in the provider block since version 4.0. | The same order as the AWS CLI: environment variables, the shared credentials and config files, then container and instance credentials. `profile` and `AWS_PROFILE` select a profile. |
| In GitHub Actions | `google-github-actions/auth` (v3) with a workload identity provider writes a credentials file and sets `GOOGLE_APPLICATION_CREDENTIALS`. | `use_oidc` in the provider with a federated credential on an app registration. `azure/login` (v3) signs `az` in the same way. | `aws-actions/configure-aws-credentials` (v6) exchanges GitHub's token for a role's short-lived credentials. |
| Needed in the job | `id-token: write` | `id-token: write` | `id-token: write` |

What follows from it:

- **Google Cloud needs a check the other two do not.** Before a plan,
  Differently should test for Application Default Credentials and, when they
  are missing, offer `gcloud auth application-default login` as a fix, the
  way the install wizard offers its other fixes. The provider also takes a
  token from `gcloud auth print-access-token` (`GOOGLE_OAUTH_ACCESS_TOKEN`),
  but that token expires and cannot be renewed, so it is a poor fit for a
  database that takes many minutes to create.
- **The GitHub Actions kit is close.** It already signs in to Azure and
  Google Cloud with GitHub's token (`deploy/github-actions/differently.yml:95`,
  `:113`). It uses `azure/login@v2`, one major version behind; it has no AWS
  step; and it needs `opentofu/setup-opentofu` (v2), which CI already uses.

### External Secrets Operator

| Question | Finding |
|---|---|
| Release | 2.15.0 on 10 November 2026. The five latest releases are 7 to 18 days apart. |
| Support | Only the current minor version is supported. |
| Standing | CNCF Sandbox since 26 July 2022. |
| Maintenance | In July 2025 the maintainers stopped releases for lack of people (issue 5084). The issue is closed: new maintainers joined and releases resumed. |
| Providers | AWS Secrets Manager, Google Secret Manager and Azure Key Vault are marked stable. |
| Install | The Helm repository `https://charts.external-secrets.io`; the chart installs the CRDs. |

Workload identity for each cloud, in a `SecretStore`:

| Google Cloud | Azure | AWS |
|---|---|---|
| `auth.workloadIdentity` with `clusterProjectID`, `clusterLocation`, `clusterName` and `serviceAccountRef`. Both the direct principal binding and the annotation link are documented. | `authType: WorkloadIdentity`, `vaultUrl` and `serviceAccountRef`, with `azure.workload.identity/client-id` and `tenant-id` on the service account. | EKS Pod Identity with no `auth` section, or IRSA through `auth.jwt.serviceAccountRef` on a service account that carries the role. The two cannot be combined. |

What follows from it:

- **Opt-in is the right default.** It is a cluster-wide operator with CRDs
  that supports one minor version at a time, so an installation that turns
  it on takes on its upgrades. A plain Kubernetes Secret has no such cost
  and is what a chart's `existingSecret` reads.
- **What the default gives up.** With a plain Secret the value passes through
  the machine that runs `differently apply`. With the operator it goes from
  the cloud's secret store to the cluster and never leaves the cloud.
- **It does not replace [change 4](#4-reach-each-clouds-secret-store-the-same-standard-way-on-all-three-clouds).**
  The Secrets Store CSI Driver mounts files, which suits Differently's own
  `file:` references. The operator makes Kubernetes Secrets, which suits an
  application's chart. Both use the same workload identity.

### Should the clusters move to Terraform too?

**Yes, after the application resources, one cloud at a time, and then delete
the native renderers.** Keeping both is the costly choice.

The owner approved this on 2026-12-02, to ship with the application
resources as one release. The order below is then the order to build in,
and its last step still holds: delete a native renderer only after one real
apply on that cloud.

What running two approaches costs:

| | Clusters in native formats, application resources in Terraform | Everything in Terraform |
|---|---|---|
| Formats Differently writes | Four: CloudFormation, ARM, Terraform for Google Cloud, Terraform for the resources. | One. |
| Previews it reads | Four: a change set, what-if, an Infrastructure Manager export, a plan. | One: the plan's JSON. |
| Record of what exists | A stack on AWS, a deployment history on Azure that removes nothing, a deployment on Google Cloud, plus state. | State. |
| Joining a database to its cluster's network | Glue per cloud: read the stack's or the deployment's outputs and pass them in. | A reference between two modules. |
| Sign-ins on Google Cloud | Two: `gcloud` for the cluster, Application Default Credentials for the resources. | One. |
| Removal | Delete a stack, delete a resource group by hand, delete a deployment, and `destroy`. | `destroy`. |
| Published modules | Only for the resources. The AWS cluster stays 24 hand-written resources. | `terraform-aws-modules/eks`, which `deploy/terraform/aws` already uses, and the Google and Azure equivalents. |

What moving costs:

- **A tool and a state bucket for clusters too.** Today `cloud apply` needs
  only the cloud CLIs, and the guide says so. Once application resources use
  Terraform, both are already required for anyone who deploys an application.
  The tool is now a required install by decision.
- **Providers are downloaded at `init`.** An air-gapped installation needs a
  mirror.
- **The CloudFormation and ARM renderers and the three previews are
  deleted**, most of the 1,300 lines in `cmd/differently/infra_aws.go` and
  `cmd/differently/infra_render.go`. The loss is small: the CloudFormation template and the Infrastructure Manager
  module have never been deployed, and the ARM template has only been
  previewed.

The order:

1. Build the Terraform path for application resources, with its parts made
   to be shared: `.tf.json` output
   ([change 6](#6-render-terraform-as-json-and-delete-the-hcl-writer)), the
   state bucket, the access checks, the plan reader.
2. Move AWS clusters first. The gain is largest there, and a database must
   sit in the cluster's VPC.
3. Move Azure, which has no record and no removal today.
4. On Google Cloud the files are already Terraform. Only the runner changes:
   the installed tool with a Cloud Storage backend. Infrastructure Manager stays
   reachable through `cloud render` for teams that want Google to run it,
   within its Terraform 1.5.7.
5. Delete a native renderer only after one real apply on that cloud.

How this changes the ranked list above: changes 2 and 3 become part of the
move, change 5 (deployment stacks) is dropped, change 6 comes first, and
changes 1, 4 and 7 to 10 stand as written.

## What was not examined

- **No real cloud.** No command ran against Google Cloud, Azure or AWS, and
  nothing was deployed. The findings come from reading code and
  documentation.
- **Pages that did not load.** Infrastructure Manager's page on Terraform
  versions returned 404, so the guide's "default 1.5.7" and whether
  `.tf.json` or registry modules are accepted stay unconfirmed. The
  Terraform Registry page for `terraform-google-modules/kubernetes-engine`
  returned no content.
- **Claims left on general knowledge.** That eksctl creates a VPC and uses
  CloudFormation by default; who maintains `terraform-aws-modules`; whether
  deployment stacks have a what-if; that Cluster API needs a management
  cluster. The pages read did not say.
- **The database.** The deploy guides put a password URL in a Kubernetes
  Secret. Each cloud's identity-based database sign-in (RDS IAM, Cloud SQL
  IAM, Entra for PostgreSQL) and the store drivers were not read.
- **The VM layouts** (`aws-vms.md`, `azure-vms.md`, `gcp-vms.md`), the single
  VM, bare metal, air-gapped and Docker host guides.
- **Experimental adapters that are cloud products** (`agentcore`,
  `azuresandboxes`, `azuresessions`, `gcpsandboxes`) and how they sign in.
- **The browser gateway's Cloudflare Worker**, the wizard's OpenWork step and
  the GitHub Actions kit beyond its sign-in actions.
- **The local console's cloud pages** and the dashboard: only the commands
  behind them were read.
- **`internal/storage` beyond clients and identity**: placement, copies,
  verification and the transfer helper.
- **Image signing and provenance**, beyond where the chart is published.
- **Section 3, not confirmed.** HashiCorp's licence FAQ loaded without its
  answers, so the licence reading rests on the LICENSE text alone. Not read:
  which provider versions OpenTofu's registry serves; whether OpenTofu 1.13
  accepts every module that asks for Terraform 1.11 or later; whether the
  AWS provider reads `aws sso login` sessions; what Infrastructure
  Manager's paid tier costs. No `tofu` or `terraform` command was run.
- **Tests.** None were run; this page changes no code.

## Sources

Provider and project pages read on 2026-12-02:

- Google Cloud: [Infrastructure Manager overview](https://docs.cloud.google.com/infrastructure-manager/docs/overview),
  [Deployment Manager deprecations](https://docs.cloud.google.com/deployment-manager/docs/deprecations),
  [Workload Identity Federation for GKE](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/workload-identity),
  [Secret Manager add-on for GKE](https://docs.cloud.google.com/secret-manager/docs/secret-manager-managed-csi-component),
  [signing URLs](https://docs.cloud.google.com/storage/docs/access-control/signing-urls-manually),
  [searching resources](https://docs.cloud.google.com/asset-inventory/docs/search-resources),
  [Application Default Credentials](https://docs.cloud.google.com/docs/authentication/application-default-credentials),
  [labels](https://docs.cloud.google.com/resource-manager/docs/labels-overview).
- Azure: [ARM templates overview](https://learn.microsoft.com/en-us/azure/azure-resource-manager/templates/overview),
  [installing Bicep](https://learn.microsoft.com/en-us/azure/azure-resource-manager/bicep/install),
  [deployment modes](https://learn.microsoft.com/en-us/azure/azure-resource-manager/templates/deployment-modes),
  [deployment stacks](https://learn.microsoft.com/en-us/azure/azure-resource-manager/bicep/deployment-stacks),
  [`az stack sub`](https://learn.microsoft.com/en-us/cli/azure/stack/sub),
  [Azure Verified Modules](https://azure.github.io/Azure-Verified-Modules/),
  [workload identity on AKS](https://learn.microsoft.com/en-us/azure/aks/workload-identity-overview),
  [Resource Graph](https://learn.microsoft.com/en-us/azure/governance/resource-graph/overview),
  [Key Vault provider for the Secrets Store CSI Driver](https://learn.microsoft.com/en-us/azure/aks/csi-secrets-store-driver).
- AWS: [creating an EKS cluster](https://docs.aws.amazon.com/eks/latest/userguide/create-cluster.html),
  [creating a VPC for EKS](https://docs.aws.amazon.com/eks/latest/userguide/creating-a-vpc.html),
  [EKS Auto Mode](https://docs.aws.amazon.com/eks/latest/userguide/automode.html),
  [granting IAM access to workloads](https://docs.aws.amazon.com/eks/latest/userguide/service-accounts.html),
  [ASCP with Pod Identity](https://docs.aws.amazon.com/secretsmanager/latest/userguide/ascp-pod-identity-integration.html),
  [change sets](https://docs.aws.amazon.com/AWSCloudFormation/latest/UserGuide/using-cfn-updating-stacks-changesets.html),
  [static credentials](https://docs.aws.amazon.com/sdkref/latest/guide/feature-static-credentials.html),
  [`update-kubeconfig`](https://docs.aws.amazon.com/cli/latest/reference/eks/update-kubeconfig.html),
  [`GetResources`](https://docs.aws.amazon.com/resourcegroupstagging/latest/APIReference/API_GetResources.html).
- Section 3, OpenTofu and Terraform: [OpenTofu repository](https://github.com/opentofu/opentofu),
  [FAQ](https://opentofu.org/faq/), [CNCF project page](https://www.cncf.io/projects/opentofu/),
  [releases](https://github.com/opentofu/opentofu/releases/latest),
  [registry providers](https://github.com/opentofu/registry/tree/main/providers/h/hashicorp),
  [JSON syntax](https://opentofu.org/docs/language/syntax/json/),
  [JSON output](https://opentofu.org/docs/internals/json-format/),
  [state encryption](https://opentofu.org/docs/language/state/encryption/),
  [1.7](https://opentofu.org/blog/opentofu-1-7-0/) and [1.10](https://opentofu.org/blog/opentofu-1-10-0/) announcements;
  [Terraform LICENSE](https://github.com/hashicorp/terraform/blob/main/LICENSE),
  [Terraform releases](https://github.com/hashicorp/terraform/releases/latest);
  [terraform-aws-rds](https://github.com/terraform-aws-modules/terraform-aws-rds),
  [terraform-aws-eks](https://github.com/terraform-aws-modules/terraform-aws-eks),
  [terraform-google-sql-db](https://github.com/terraform-google-modules/terraform-google-sql-db),
  [AVM and OpenTofu](https://github.com/Azure/Azure-Verified-Modules/discussions/1512),
  [AVM Terraform specification](https://azure.github.io/Azure-Verified-Modules/specs/tf/),
  [AVM MySQL Flexible Server module](https://github.com/Azure/terraform-azurerm-avm-res-dbformysql-flexibleserver),
  [azurerm releases](https://github.com/hashicorp/terraform-provider-azurerm/releases/latest);
  write-only arguments in the provider documentation for
  [`google_sql_user`](https://github.com/hashicorp/terraform-provider-google/blob/main/website/docs/r/sql_user.html.markdown),
  [`google_sql_database_instance`](https://github.com/hashicorp/terraform-provider-google/blob/main/website/docs/r/sql_database_instance.html.markdown),
  [`azurerm_mysql_flexible_server`](https://github.com/hashicorp/terraform-provider-azurerm/blob/main/website/docs/r/mysql_flexible_server.html.markdown)
  and [`aws_elasticache_user`](https://github.com/hashicorp/terraform-provider-aws/blob/main/website/docs/r/elasticache_user.html.markdown),
  and in [OpenTofu 1.11](https://opentofu.org/blog/opentofu-1-11-0/).
- Section 3, state: [S3 backend](https://developer.hashicorp.com/terraform/language/backend/s3),
  [OpenTofu's S3 backend](https://opentofu.org/docs/language/settings/backends/s3/),
  [GCS backend](https://developer.hashicorp.com/terraform/language/backend/gcs),
  [azurerm backend](https://developer.hashicorp.com/terraform/language/backend/azurerm),
  [AWS guidance on backends](https://docs.aws.amazon.com/prescriptive-guidance/latest/terraform-aws-provider-best-practices/backend.html),
  [state in Azure Storage](https://learn.microsoft.com/en-us/azure/developer/terraform/store-state-in-azure-storage),
  Infrastructure Manager's [Terraform versions](https://docs.cloud.google.com/infrastructure-manager/docs/infra-manager-terraform.md.txt),
  [deployments and revisions](https://docs.cloud.google.com/infrastructure-manager/docs/deployments-revisions.md.txt)
  and [state file](https://docs.cloud.google.com/infrastructure-manager/docs/state-file.md.txt).
- Section 3, access: the [AWS](https://github.com/hashicorp/terraform-provider-aws/blob/main/website/docs/index.html.markdown),
  [Google](https://github.com/hashicorp/terraform-provider-google/blob/main/website/docs/guides/provider_reference.html.markdown)
  and Azure ([CLI](https://github.com/hashicorp/terraform-provider-azurerm/blob/main/website/docs/guides/azure_cli.html.markdown),
  [OIDC](https://github.com/hashicorp/terraform-provider-azurerm/blob/main/website/docs/guides/service_principal_oidc.html.markdown))
  provider guides; [local Application Default Credentials](https://docs.cloud.google.com/docs/authentication/provide-credentials-adc);
  [configure-aws-credentials](https://github.com/aws-actions/configure-aws-credentials),
  [google-github-actions/auth](https://github.com/google-github-actions/auth),
  [azure/login](https://github.com/Azure/login),
  [setup-opentofu](https://github.com/opentofu/setup-opentofu),
  [GitHub's OpenID Connect](https://docs.github.com/en/actions/concepts/security/openid-connect).
- Section 3, External Secrets Operator: [releases](https://github.com/external-secrets/external-secrets/releases),
  [stability and support](https://external-secrets.io/latest/introduction/stability-support/),
  [issue 5084](https://github.com/external-secrets/external-secrets/issues/5084),
  [CNCF project page](https://www.cncf.io/projects/external-secrets/),
  [getting started](https://external-secrets.io/latest/introduction/getting-started/),
  [AWS access](https://external-secrets.io/latest/provider/aws-access/),
  [Google Secret Manager](https://external-secrets.io/latest/provider/google-secrets-manager/),
  [Azure Key Vault](https://external-secrets.io/latest/provider/azure-key-vault/).
- Across clouds: [Terraform JSON syntax](https://developer.hashicorp.com/terraform/language/syntax/json),
  [OpenTelemetry Collector configuration](https://opentelemetry.io/docs/collector/configuration/),
  [Helm registries](https://helm.sh/docs/topics/registries/),
  [Kubernetes Ingress](https://kubernetes.io/docs/concepts/services-networking/ingress/),
  [ingress-nginx retirement](https://kubernetes.io/blog/2025/11/11/ingress-nginx-retirement/),
  [recommended labels](https://kubernetes.io/docs/concepts/overview/working-with-objects/common-labels/),
  [Secrets Store CSI Driver](https://secrets-store-csi-driver.sigs.k8s.io/),
  [External Secrets Operator](https://external-secrets.io/latest/),
  [KMS provider](https://kubernetes.io/docs/tasks/administer-cluster/kms-provider/),
  [Cluster API](https://cluster-api.sigs.k8s.io/).
