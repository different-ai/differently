# Install from a browser: the bootstrap

| | |
|---|---|
| Status | Proposal, 2026-12-07. The first slice, Azure, is built; AWS and Google Cloud wait for the owner's answer |
| Scope | `differently cloud bootstrap`, the install wizard's approval step, and what runs in the cloud account |
| Related | [Keep the clusters in a file](../guides/infrastructure-file.md) · [Install wizard](../guides/install-wizard.md) · [Where a stack runs](../stacks/platforms.md) · [Vocabulary](../vocabulary.md) |

Today `differently cloud apply` needs a machine with the cloud CLI, OpenTofu
or Terraform, kubectl and Helm, signed in with rights to create a cluster.
People who sign in through a portal (IAM Identity Center, Google Workspace,
Entra ID) often have none of that on their laptop, and the person with the
rights is often someone else. This note proposes how a target in
`differently.yaml` gets its cluster with only a browser signed in to the
cloud.

## Recommendation

One approach on every cloud, written in each cloud's own deployment format.

1. The CLI writes the target's **bootstrap** and its **approval link**
   (`differently cloud bootstrap --target NAME`), and the install wizard
   shows the same link as a step: sign in to the named account, review,
   approve.
2. The bootstrap creates three things and nothing else: the target's state
   bucket, a **runner identity** limited to that target, and a runner that
   acts as it.
3. The runner downloads the Differently release named in the bootstrap,
   refuses it unless its SHA-256 matches, and runs
   `differently cloud apply --target NAME --yes` inside the account. The
   rendered Terraform, the guards and the state are those of `cloud apply`,
   because it is `cloud apply`.

Nothing is hosted by Differently. The template comes from the release, the
runner is the cloud's own job service, and the result stays in the account.

## Per cloud

| | AWS | Google Cloud | Azure |
|---|---|---|---|
| Format | CloudFormation stack | Cloud Shell command, then a Cloud Build build | ARM template (Deploy to Azure takes JSON, not Bicep) |
| Approval link | Quick-create link: `…/cloudformation/home#/stacks/quickcreate?templateURL=…&param_Setup=…`. AWS requires the template in an S3 bucket | "Open in Cloud Shell" at the release's tag with a tutorial; the person pastes one command the CLI gives | `https://portal.azure.com/#@TENANT/create/Microsoft.Template/uri/…` to the template at the release's tag on GitHub |
| Parameters | Prefilled by the link (`param_`) | In the pasted command | The portal prefills none: one `setup` value to paste |
| State bucket | S3, named as `cloud apply` names it, versioned, public access blocked, kept when the stack is deleted | Cloud Storage, same name and settings as `cloud apply` | Storage account `dfy…` in the target's resource group, versioning on, no shared keys, container `tfstate` |
| Runner | CodeBuild project, started by the stack | One Cloud Build build as the runner's service account, logs in Cloud Logging only | A deployment script (Azure CLI image) inside the deployment |
| Runner identity | IAM role only that project may take: the actions the rendered EKS configuration calls, on resources named after the cluster or tagged `differently-installation`; every role it creates must carry a permissions boundary the stack makes | Service account with a custom role of the permissions the rendered GKE configuration calls; it may grant only `roles/container.defaultNodeServiceAccount` (an IAM condition on `modifiedGrantsByRole`) | User-assigned identity: Contributor on the target's resource group; Role Based Access Control Administrator there, conditioned to assign only Network Contributor to service principals (what the AKS configuration gives its cluster identity); Storage Blob Data Contributor on the state account; a custom role on the subscription that only registers the resource providers the cluster needs |
| What the approver needs | Rights to create IAM roles (`CAPABILITY_NAMED_IAM`) | Rights to enable APIs, create a service account and a custom role, bind them, and start a build | Rights to assign roles and create a role definition on the subscription (Owner, or Contributor with User Access Administrator) |
| Sign-in portal | IAM Identity Center shortcut link: `https://PORTAL/#/console?account_id=…&role_name=…&destination=` the quick-create link | Google sign-in; `authuser` picks the target's `identity` when several accounts are signed in | Entra ID: `#@TENANT` opens the target's directory (`tenant` in the setup file) |

No runner identity holds Owner, AdministratorAccess, `roles/owner`,
`roles/editor` or User Access Administrator. The one role that can grant
roles (Azure's, Google's `setIamPolicy`) is conditioned to the single role
the rendered cluster grants, so the runner cannot widen its own rights.

**Google Cloud: Cloud Build, not Infrastructure Manager.** Infrastructure
Manager is Google's managed Terraform, but it keeps the state itself instead
of in the target's bucket, runs its own Terraform versions (check before
building whether any meets the 1.11.1 floor of the generated files) and
cannot run the Helm and kubectl steps that install OpenSandbox. A Cloud
Build build runs the same `cloud apply` as the other clouds.

## The release check

The setup a bootstrap carries names a release and the SHA-256 of its
`differently_VERSION_linux_amd64.tar.gz`, which the CLI reads from that
release's `checksums.txt` when it writes the link. The runner downloads the
archive, stops unless the digest matches, then downloads OpenTofu, kubectl
and Helm at versions written into the bootstrap and checks each against a
SHA-256 written beside it. Nothing is piped to a shell. The template itself
is the release's file at its tag, reviewed by the approver in the console.
Checking the checksums file's cosign signature in the CLI is a follow-up.

## How the CLI and local console learn the result

There is no hosted service to report to, and the console runs on loopback,
which the cloud cannot reach.

- **The approver watches the cloud's own page**: the stack's events and the
  build's log, the Cloud Build log, or the Azure deployment with its script's
  log. It ends with the bootstrap's outputs: the cluster and the command
  that connects kubectl.
- **The result is the state.** The runner writes the same state object
  `cloud apply` writes, in the same bucket. Any later sign-in that can read
  the target (`aws sso login`, `gcloud auth login`, `az login`: browser
  sign-ins, no keys, a read-only role is enough) sees the cluster as if the
  laptop had applied it: `differently cloud diff` reports it present, and
  the wizard's discovery lists it on its next refresh.
- **Without any sign-in** the console can only show the link and the cloud's
  page to follow. Deploying the Differently server onto the cluster from
  the laptop still needs a sign-in that reaches the cluster. The second
  phase moves that deployment into the same runner, after which the result
  is a public API address the CLI checks itself (`/v1/version` names the
  installation) and an operator key in the cloud's secret store.

## What stays the same as `cloud apply`

- **One cluster shape.** The setup is the target exactly as
  `differently.yaml` describes it, fields added later included (such as an
  existing network), read by the same loader. The release that runs is the
  release that wrote the link.
- **The wrong-account and wrong-subscription guards.** The rendered
  providers still name the account (`allowed_account_ids`, `project`,
  `subscription_id` and `tenant_id`). On Azure the bootstrap also deploys
  into the subscription the setup names, whatever subscription the portal
  form shows, and the runner checks where it is before it downloads
  anything.
- **State in the target's bucket**, same name and object
  (`cluster/cluster.tfstate`). The bootstrap creates the bucket with
  `cloud apply`'s settings, so `cloud apply` finds it and creates nothing.
  A laptop with rights can take over at any time, and the next approval
  continues the same state.

What differs: who holds the rights (the runner identity, not a person), where
the tools come from (pinned downloads), and on AWS one more input to the
rendered EKS configuration, the permissions boundary, which a laptop's
`cloud apply` leaves empty.

## A target without a cluster

[Where a stack runs](../stacks/platforms.md) lets a target have no cluster.
Its stacks run on ECS with Fargate, Cloud Run or Container Apps. On such a
target, `cloud apply` makes only two things:
- the state bucket;
- a network, unless the target names its own.

Each stack's platform resources come from a recipe that `differently apply`
plans and applies.

This does not change the recommendation. The bootstrap, the release check
and the state stay as they are. Three things differ.

- **The runner runs `differently apply` too.** On a target without a
  cluster, nothing a person can use exists until the stacks' recipes have
  run. So after `cloud apply`, the runner runs `differently apply` for that
  target's stacks, which the setup then carries as well. That is the second
  phase (decision 4): a target without a cluster cannot use a bootstrap
  until it is built.
- **The runner identity gets the platform's rights instead of the
  cluster's.** It is still limited to the installation: resources named
  after it or tagged `differently-installation`, and on Azure only in the
  target's resource group.

  | | Creates | May grant |
  |---|---|---|
  | AWS | ECS clusters, services and task definitions; a load balancer; ACM certificates; Secrets Manager secrets; EventBridge Scheduler schedules; EFS file systems | `iam:PassRole` only on the task roles it creates, each under the permissions boundary the bootstrap makes |
  | Google Cloud | Cloud Run services and jobs; Cloud Scheduler jobs; an external load balancer with a Google-managed certificate; Secret Manager secrets; an Artifact Registry remote repository | Only the roles the recipe gives a stack's service account (reading its own secrets and repository), named in the IAM condition |
  | Azure | A Container Apps environment, apps and jobs, and a Key Vault, in the target's resource group (Contributor there already covers them) | Key Vault Secrets User to the apps' identities, added to the assign-only condition. The runner itself gets Key Vault Secrets Officer in the resource group, because it writes each secret through the Azure CLI |

- **The template keeps its parameters.** The setup carries the target as
  `differently.yaml` describes it, with a cluster or without one. So the
  link and its one pasted value stay the same. The template picks the
  identity's rights from the setup: an ARM `condition` on Azure, a
  CloudFormation `Condition` on AWS, the Cloud Shell command's flags on
  Google Cloud. Today the Azure template names the runner identity and its
  outputs after the cluster; without a cluster, it would name them after
  the target.

The first slice is cluster-only. Every target in `differently.yaml` has a
cluster today, and the Azure template's runner identity holds only the
cluster's rights.

## First slice: Azure

Azure is first because it needs nothing new from the project: Deploy to
Azure reads a JSON template from the release's tag on GitHub, the portal
shows the role assignments before anything is created, and the runner is the
deployment itself. The coarse scope (one resource group) is the one most
likely to work the first time it runs live. Its cost is the pasted `setup`
value.

AWS gives the best link (every parameter prefilled, and the Identity Center
portal), but a quick-create link only reads a template from S3, so the
release would publish its template to a public bucket the project owns.
Without one, AWS falls back to a CloudShell command that creates a change
set the approver reviews and runs in the CloudFormation console.

Built in this slice: `differently cloud bootstrap` for Azure targets
([guide](../guides/infrastructure-file.md#install-a-target-from-a-browser)),
the template at `deploy/bootstrap/azure.json` (generated, checked by tests:
its parameter, the identity's scope, no Owner or administrator role), and the
wizard's **Create from the Azure portal** step. Nothing has been created in a
real Azure subscription.

## Decisions for the owner

1. This approach, and Azure as the first slice.
2. For AWS's quick-create link: a public S3 bucket the project owns, which
   each release uploads its template to (billable, small), or the
   CloudShell fallback only.
3. The order after Azure: AWS, then Google Cloud.
4. The second phase: the runner also runs `differently apply`. It deploys
   the Differently server, so the result is an API address and a key, and
   no CLI is needed at all. It also deploys the stacks of a
   [target without a cluster](#a-target-without-a-cluster), which needs
   this phase.
5. A live approval in a test subscription, which bills two AKS nodes while
   it runs.
