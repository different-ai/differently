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
   refuses it unless its SHA-256 matches, checks that the approval gave it
   every right that release [declares](#when-a-release-needs-more-rights),
   and runs `differently cloud apply --target NAME --yes` inside the
   account. The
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
the rendered cluster grants, and on Azure to principals other than the
runner itself, so the runner cannot widen its own rights. What each
release's runner may do is [declared as data](#when-a-release-needs-more-rights),
and a later release that needs more asks a person again.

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

## When a release needs more rights

The runner runs the release the setup names, and a later setup, or a later
release of the same setup's template, may need rights the first approval did
not give: a resource provider a new recipe uses, one more role it gives a
cluster's identity. The runner never gives them to itself. It stops before
it changes anything and hands a person a new approval.

- **Declared.** Each release declares what its runner needs, per cloud and
  kind of target, as data versioned with the code:
  [`deploy/bootstrap/rights.json`](../../deploy/bootstrap/rights.json). The
  template a person approves is generated from the same declaration, and a
  test fails when they differ, so a release that widens the runner's rights
  shows it in that file's diff. Each grant is a scope (the resource group,
  the state account, the subscription), a role or a list of actions, and the
  roles the runner may give others.
- **Recorded where the approval left it.** On Azure the template records the
  rights it granted as the outputs of its nested deployment
  `differently-<target>-state` in the target's resource group. Nothing but
  an approval writes that record.
- **Checked before anything changes.** The deployment script runs the
  release's `differently cloud bootstrap run`, which reads the record,
  compares it with what the release declares (internal/rights: a grant is
  covered only by an approved grant at the same scope, with the same role
  and condition, whose actions and assignable roles include it), and stops
  when anything is missing. No record, a record for another holder or cloud,
  and a record that cannot be read exactly all approve nothing.
- **A new approval link.** The refusal names the missing rights and gives
  the approval link of the release's own template with the same setup, in
  the deployment's log and error. The approver reviews the new role
  assignments in the portal and creates the deployment again, which grants
  them and runs the runner again. Rights the record holds that the release
  no longer uses are printed as notes. A new approval records the narrower
  set and narrows the custom role, but Azure deploys templates
  incrementally, so it never deletes a role assignment the release dropped:
  a person removes that in Access control (IAM). The runner never does.

The same check stops [an updater](../stacks/updates.md#when-the-updater-needs-more-rights)
whose release needs more than the person's apply gave its identity.

| | AWS (designed) | Google Cloud (designed) | Azure (built) |
|---|---|---|---|
| The record | The bootstrap stack's `Rights` output, read with `aws cloudformation describe-stacks` | `bootstrap/rights.json` in the state bucket, written by the Cloud Shell command as the person who runs it | The outputs of the deployment `differently-<target>-state` |
| The new approval | An update of the bootstrap stack to the release's template with `CAPABILITY_NAMED_IAM`: a change set the approver reviews and executes in the CloudFormation console (from the quick-create bucket, or a CloudShell command if [decision 2](#decisions-for-the-owner) goes that way) | The release's Cloud Shell link and the one command, run again: it updates the custom role and the conditioned bindings, then writes the record | Deploy to Azure with the release's template and the same setup |
| What the approver sees | The change set's IAM changes | The command's flags, and the role diff it prints before it binds | The role assignments and their conditions on the review page |

AWS and Google Cloud wait on the owner's decisions below; their forms slot
into the same check (`approvalForm` in `cmd/differently/bootstrap_rights.go`)
without changing the declared data or the comparison.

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
Its stacks run on ECS on Fargate, Cloud Run or Container Apps. On such a
target, `cloud apply` makes only two things:
- the state bucket;
- a network, unless the target names its own.

Each stack's platform resources come from a recipe that `differently apply`
plans and applies.

This does not change the recommendation. The bootstrap, the release check
and the state stay as they are. Three things differ. Azure's is built
(below); AWS and Google Cloud are designed.

- **The runner runs `differently apply` too.** On a target without a
  cluster, nothing a person can use exists until the stacks' recipes have
  run. So after `cloud apply`, the runner runs `differently apply` for that
  target's stacks, which the setup carries as well. A setup carries a
  stack only when everything it needs is in its entry: a chart at an
  `oci://` address with a version, exact or a range, needs that
  Differently creates, and no files, secrets, registry credentials or
  egress rules, which the runner in the cloud could not read or keep, and
  no updater in a cluster (`updates.auto` with the default runner), which a
  target without a cluster has no place for. `differently cloud bootstrap`
  refuses any other stack before it writes a link.
- **The runner is a separate identity with the platform's rights.** It is
  still limited to the installation, and on Azure to the target's resource
  group. It is a deploy-time identity, apart from the identity each stack
  runs as.

  | | Creates | May grant |
  |---|---|---|
  | AWS (designed) | ECS clusters, services and task definitions; a load balancer; ACM certificates; Secrets Manager secrets; EventBridge Scheduler schedules; EFS file systems | `iam:PassRole` only on the task roles it creates, each under the permissions boundary the bootstrap makes |
  | Google Cloud (designed) | Cloud Run services and jobs; Cloud Scheduler jobs; an external load balancer with a Google-managed certificate; Secret Manager secrets; an Artifact Registry remote repository | Only the roles the recipe gives a stack's service account (reading its own secrets and repository), named in the IAM condition |
  | Azure (built) | Whatever the resource providers of Container Apps, Log Analytics and every Azure recipe hold (`Microsoft.App/*`, `Microsoft.KeyVault/*`, `Microsoft.DBforMySQL/*` and the rest), the environment's diagnostic setting, a stack's file share and its backups (it may change any storage account in the group, the state account included, and read its keys, but never delete one, as the cluster's runner, with Contributor, may), user-assigned identities without federated credentials, in the target's resource group, through a custom role; the CanNotDelete lock a protected need's recipe adds (it may read and write locks, never delete one); Key Vault Secrets Officer there, to write the passwords the recipes generate | Only Key Vault Secrets User, on the vaults in the target's group (or the group itself), to service principals other than itself: Role Based Access Control Administrator conditioned to that role and that principal type. The recipe assigns it to each stack's identity on its own vault |

  The Azure set is derived from the recipes' own lists of resource
  providers, so a release whose recipe uses a new provider declares more
  and asks for a [new approval](#when-a-release-needs-more-rights). The
  database recipes, which give whoever applies Key Vault Secrets Officer on
  their vault, give the runner none: it holds the role by its approval. A
  stack that needs a role given to its own identity on Container Apps (Key
  Vault Secrets User, say) is a grant with `assigns` added to the
  declaration, which the template conditions as it does the cluster's
  Network Contributor, never to the runner itself.
- **Each kind has its own template.** The setup carries the target's kind,
  `cluster` or `container-apps`, decided by `differently cloud bootstrap`
  from `differently.yaml`. A target without a cluster has its own link
  (`deploy/bootstrap/azure-container-apps.json`), its own runner identity
  `differently-<target>-runner` and its own record
  (`differently-<target>-apps-state`), so a target that changes kind is
  approved again, and the identity that holds the cluster's assign-only
  role never runs a target that should not have it. The design first had
  one template choosing the rights with an ARM `condition`; that would
  leave the old kind's rights on the one identity.

On Azure the runner is a Container Apps job beside a Log Analytics
workspace that keeps its log. The template's deployment script checks the
approval as on a cluster, then starts the job and waits for it; the job
checks the approval again, runs `cloud apply` for the target's network and
state, then `differently apply` for the stacks. The job's environment can
later run the same release on a schedule, which is where updates of stacks
without a cluster belong (not built).

`differently cloud bootstrap` decides as `cloud apply` does: a target gets
the cluster's link when [a rule](../stacks/platforms.md) gives it a cluster
or it has one already (or the cloud cannot say), and the Container Apps
link otherwise, when its stacks run on
[Container Apps](../stacks/platforms.md#settled-by-container-apps). Its limits: the
runner may attach any user-assigned identity in the resource group to what
it deploys, so an identity with more rights does not belong in a target's
resource group; it reaches the target's network only in the target's own
resource group, so `differently cloud bootstrap` refuses a target whose
`network` names another one, with the two rights joining it needs there
(`virtualNetworks/join/action`, and `subnets/join/action` on the endpoint
subnet), for a person to deploy it with the CLI instead; and its right to write locks, which the recipes use only for
their own CanNotDelete locks, would also let a compromised runner turn a
person's ReadOnly lock in the resource group into CanNotDelete. It can
never delete a lock, so a protected database or cache stays protected
from it. Its `storageAccounts/write` and `listKeys` in the group, which a
stack's file share needs, also reach the state account: it may change its
settings, such as its network rules or turning shared keys back on, and
read its keys, a credential that outlives the job and the approval, though
never delete it. The cluster's runner, with Contributor, may do that and
delete it too; keeping the state out of the runner's reach would take an
account in a group of its own. The condition on its one assigning role
limits the role and the principal type, not the scope or the principal:
it may give Key Vault Secrets User on any vault in the group, or on the
group, to any service principal in the tenant but itself, so another
principal could read every secret in the group's vaults, which as Key
Vault Secrets Officer it can already do itself.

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
the template at `deploy/bootstrap/azure.json` (generated from the declared
rights, checked by tests: its parameter, the identity's scope, no Owner or
administrator role, nothing the runner may give itself), the
[re-approval](#when-a-release-needs-more-rights) when a release needs more,
the wizard's **Create from the Azure portal** step, and the
[Container Apps runner](#a-target-without-a-cluster) of a target without a
cluster, with its template at `deploy/bootstrap/azure-container-apps.json`
(an identity that may assign only Key Vault Secrets User, in the group, the job, the deployment script that
starts it, all checked by tests against fakes). Nothing has been created in
a real Azure subscription, and no ARM validator ran on either template. What only a live approval can prove:
that Azure accepts the `PrincipalId ... GuidNotEquals` clause in the
assign-only condition (consistent with Microsoft's documented condition
format, though no documented example uses it), and that deploying a newer
template updates the condition of an existing role assignment in place.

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
   this phase: that part is built for Azure, against fakes; the server is
   not.
5. A live approval in a test subscription, which bills two AKS nodes while
   it runs.
