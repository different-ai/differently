# What each command needs

Differently has no rights of its own on a cluster or a cloud. Every command
runs `kubectl`, `helm` and the cloud's CLI as you, with the kubectl context
and the sign-in you give it. This page lists what each command reads and
changes, the smallest built-in role that covers it, and what you are told
when a right is missing.

| | |
|---|---|
| Status | The Kubernetes part ran on a kind 1.37 cluster and on GKE on December 9, 2026 (Los Angeles). Each person was a kubectl context that impersonates a user bound to the built-in `edit`, `admin` or `view` role in one namespace ([the run](../stacks/verification.md#run-on-kind-updates-and-limited-access-december-9-2026)). What later pull requests changed is tested against a fake cluster only, and each place says so: the messages in [when the cluster refuses](#when-the-cluster-refuses) and `diff`'s check of objects outside the namespace ([#433](https://github.com/different-ai/differently/pull/433)), the trial address's read of the ingress Service ([#432](https://github.com/different-ai/differently/pull/432)), and how `apply` gives [the updater](#the-updater) its rights ([#439](https://github.com/different-ai/differently/pull/439), and the roleRef part of [#442](https://github.com/different-ai/differently/pull/442)). Of the cloud roles, only GKE's `roles/container.developer` has been run with a narrow account. Each cloud row says where it comes from. |

## On a Kubernetes cluster

A stack whose entry names a kubectl `context` runs there. `namespace`
defaults to the stack's name.

| Command | What it reads and changes | The smallest built-in role |
|---|---|---|
| `differently diff` | Reads the Helm release, which Helm keeps as Secrets in the namespace, the stack's Secrets, and the objects the release made. Reads the IngressClass the stack's Ingress names, if it may. | `edit` in the stack's namespace |
| `differently apply`, `differently update` | Everything `diff` reads. Writes the stack's Secrets and the release (every object the chart renders), and a container need's StatefulSet. Creates the namespace when it is missing. | `edit` in the stack's namespace, and a namespace that a cluster admin created |
| `inputs.address: trial` | `diff` and `apply` also read the ingress controller's Service, `traefik` in the namespace `differently-ingress`, for its address. | `get` on that one Service, below. Tested against a fake cluster only. |
| `differently status` | Reads the Helm release (Secrets) and the release's Deployments, StatefulSets and DaemonSets. | `edit`. The built-in `view` role excludes Secrets, so it cannot read a Helm release. |
| `differently update --check` | Reads the release and the update record, the ConfigMap `<stack>-updates`. | `edit` |
| `differently remove` | Deletes, in the stack's namespace, the updater's objects, the Helm release, the needs run as containers and the stack's Secrets ([remove a stack](../stacks/deploy.md#remove-a-stack)). | `edit` in the stack's namespace. Only someone who holds the updater's Role and ClusterRole may delete them, so a stack with `runner: cluster` is removed once by a cluster admin. Tested against a fake cluster only. |
| `updates.auto` with `runner: cluster` | `apply` also creates the updater: a ServiceAccount, a Role that grants everything in the namespace, a ClusterRole that reads that namespace, ingress classes and storage classes, both bindings, a ConfigMap, a Secret and a CronJob ([in the cluster](../stacks/updates.md#in-the-cluster)). | `cluster-admin`, once. See [the updater](#the-updater) below. |
| `differently cloud ingress --yes`, `runtime.ingress` | Installs Traefik and cert-manager, with their CRDs, an IngressClass and a ClusterIssuer, all of which belong to no namespace. | `cluster-admin` |
| `differently setup install`, `cloud apply` | Install OpenSandbox, with its CRDs. | `cluster-admin` |

Three things belong to no namespace, so a role bound in one namespace never
covers them:

- **The namespace itself.** `apply` leaves one that is there as it is. Have
  a cluster admin create it first.
- **The cluster's ingress classes and storage classes.** `apply` reads them
  to warn you before the application is unreachable or its disk waits for a
  class. When it may not read them, it goes on and says so: "Could not check
  that the cluster has IngressClass differently: kubectl context alice may
  not read ingress classes, which belong to no namespace". It also names
  the `kubectl get ingress` or `kubectl get pvc` that shows the result.
- **Objects a chart renders outside the namespace**, such as a ClusterRole,
  a CustomResourceDefinition or a webhook. `diff` renders the chart and
  asks the cluster (`kubectl auth can-i create`, and `patch` once it is
  installed) whether the context may make each one. When it may not, the
  stack is refused before `apply` writes anything. A cluster admin applies
  such a stack. This check is tested against a fake cluster only; in the
  run, Helm refused such a chart at install, after the stack's Secrets
  were written.

Give a person one namespace:

```bash
kubectl create namespace notes
```

```bash
kubectl -n notes create rolebinding alice-edit --clusterrole=edit --user=alice@example.com
```

For a stack whose address is `trial`, let them read the ingress
controller's Service and nothing else in its namespace:

```bash
kubectl -n differently-ingress create role read-ingress-address --verb=get --resource=services --resource-name=traefik
```

```bash
kubectl -n differently-ingress create rolebinding alice-read-ingress-address --role=read-ingress-address --user=alice@example.com
```

Check what they may do before they try:

```bash
kubectl auth can-i --list --namespace notes --as alice@example.com
```

### When the cluster refuses

`diff`, `apply`, `update` and `status` say which Kubernetes user may not do
what ("Kubernetes user X may not VERB RESOURCE in namespace N."), then "To
fix it, a cluster admin runs:" and the commands. These messages came after
the run, in #433, and are tested against a fake cluster with the refusals
the run captured; the run itself printed the cluster's own words, which
[the run](../stacks/verification.md#run-on-kind-updates-and-limited-access-december-9-2026)
quotes.

- For `diff`, `apply` and `update`, an `edit` binding in the namespace:

  ```bash
  kubectl create rolebinding differently-alice-edit --clusterrole=edit --user=alice@example.com --namespace=notes
  ```

- For `status`, a Role that may get and list Secrets there, and its
  binding. The message notes that this reads every Secret in the
  namespace.
- For a service account, the binding names it with
  `--serviceaccount=NAMESPACE:NAME` instead of `--user`.

The namespace is then read with the same kubectl context:

- When it is missing, the message adds "Namespace N does not exist, and
  making one is a cluster admin's step.", and the first command is
  `kubectl create namespace N`.
- A person whose role is in another namespace usually cannot read it, since
  the API server refuses `get namespace` whether it exists or not. The
  message then adds "Whether namespace N exists cannot be read from kubectl
  context C either.", and the first command is
  `kubectl get namespace N >/dev/null 2>&1 || kubectl create namespace N`.

A refusal of something that belongs to no namespace says no role in a
namespace allows it, so it is a cluster admin's step. `apply` prints the
cluster's own words when it installs the updater, even though that request
carries a Secret, because a refusal names the user, the verb and the object,
never an object's contents.

### The updater

Kubernetes lets someone grant only the rights they already hold. The
updater's Role grants everything in the namespace, and its ClusterRole and
ClusterRoleBinding belong to no namespace. So even `admin` in the namespace
cannot create them. `apply` says so: "The updater's ClusterRole and
ClusterRoleBinding belong to no namespace, and its Role grants everything
in notes, so only someone with those rights can create them: a cluster
admin applies this stack once, or set updates.runner: external and run
differently update --due on a schedule of yours".

After a cluster admin's first apply, a person with `edit` keeps running
`diff`, `apply` and `update`. `apply` then writes only the updater's
ServiceAccount, ConfigMap, Secret and CronJob, which `edit` covers, also
when its window, its image or its credentials change. Only when the rights
it is given change does it need the cluster admin again: a release that
gives the updater other rights, or someone who edited its Role, ClusterRole
or their bindings in the cluster. `diff` then asks the cluster with a
server-side dry run whether the context may give them, and a refusal stops
the stack before anything is deployed. A binding that was given another
role is deleted and made again, since Kubernetes changes no binding's role
in place. All of this paragraph is tested against a fake cluster only
([#439](https://github.com/different-ai/differently/pull/439),
[#442](https://github.com/different-ai/differently/pull/442)). Before them,
`apply` gave the rights again at every change to the updater, so a person
with `edit` was refused after Helm had already run.

What the updater's ServiceAccount needs, measured in the run:

| Its rights | What happened |
|---|---|
| As `apply` gives them | The CronJob started at the window's opening minute and updated the stack. |
| The built-in `admin` role in the namespace, with no ClusterRole | It updated the stack (1.1.0 to 1.2.0). Its container database was already running, so nothing read storage classes, and the chart had no Ingress. The Role that grants everything is more than an update of that chart needed. |
| Without Secrets | The run failed with `secrets is forbidden` in its Job's log, and the update record was not touched. Nothing else told you, so `differently diff` now names a missing or changed updater Role or binding, and `apply` puts it back ([#442](https://github.com/different-ai/differently/pull/442), tested against a fake cluster only). |

`runner: external` needs none of this in the cluster. Your own schedule
runs `differently update --due` with the same rights as `apply`.

## On a cloud

These come from each cloud's documentation and from the [Google
Cloud](../research/cloud-readiness-gcp.md#pre-flight-checklist-for-the-first-real-run),
[Azure](../research/cloud-readiness-azure.md#roles) and
[AWS](../research/cloud-readiness-aws.md#permissions) readiness pages. Apart
from the GKE role below, none has been run with a narrow account yet. For a person's first run, the
project's or account's owner role is the honest answer.

| Command | Google Cloud | Azure | AWS |
|---|---|---|---|
| `differently cloud diff`, `cloud render`, the managed needs in `diff` | `roles/viewer`, plus two roles on the state bucket, which `roles/viewer` does not cover: `roles/storage.objectUser`, which reads the state and writes its lock, and `roles/storage.legacyBucketReader`, whose `storage.buckets.get` Differently checks first | Reader on the resource group, plus Storage Blob Data Reader on the state account | `ReadOnlyAccess` |
| `differently cloud apply` | `roles/owner`, or the [narrower set](../research/cloud-readiness-gcp.md#pre-flight-checklist-for-the-first-real-run): service usage, container, network, Artifact Registry and IAM administration | Owner, or Contributor with User Access Administrator. Contributor alone fails at the first role assignment. | `AdministratorAccess`, or the [narrower actions](../research/cloud-readiness-aws.md#permissions) |
| `differently apply` with managed needs | `roles/editor` and `roles/resourcemanager.projectIamAdmin`: `apply` creates a service account for each stack and grants it roles | Contributor and Role Based Access Control Administrator on the resource group, plus Storage Blob Data Contributor on the state account | `AdministratorAccess`: `apply` creates an IAM role for each stack |
| `differently remove` with managed needs | As `apply` with managed needs: it destroys what that made, with the same state | As `apply` with managed needs | As `apply` with managed needs |
| `differently cloud destroy` | As `cloud apply`, and `cluster-admin` on each cluster to delete what the cluster made ([destroy a target](infrastructure-file.md#destroy-a-target)) | As `cloud apply`, and `cluster-admin` on each cluster | As `cloud apply`, and `cluster-admin` on each cluster |
| `differently cloud inventory`, the console's **Cloud resources** | `roles/browser` on each project, without which the account sees none, and `roles/cloudasset.viewer` there, with Cloud Asset Inventory turned on. Turning it on takes `roles/serviceusage.serviceUsageAdmin`. Until it is on, the scan reads GKE clusters, Cloud SQL instances and VPC networks directly, with the roles that read those, and marks the project's coverage partial. | Reader | `ec2:DescribeRegions` and `tag:GetResources` |
| The cluster's API, for everything [above](#on-a-kubernetes-cluster) | Kubernetes RBAC bound to the Google account, or a GKE IAM role. `roles/container.developer` covers a stack in any namespace, including creating the namespace, but not the updater's roles (run on GKE, see below). | Azure Kubernetes Service RBAC roles, or Kubernetes RBAC | An EKS access entry with a Kubernetes access policy |

A GitHub Actions workflow's identities are in [GitHub
Actions](../stacks/ci.md#the-rights).

On GKE, a Google account with only `roles/container.developer` may create
namespaces, Secrets, workloads and Ingresses in any namespace, and read
ingress and storage classes. So `diff`, `apply`, `update` and `status` of a
stack work. It may not create Roles, RoleBindings or ClusterRoles, so the
in-cluster updater needs `roles/container.admin` or Kubernetes RBAC. GKE's
refusal names the IAM permission, and Differently says so: "GKE also allows
it through Cloud IAM, with one of the permissions ["container.roles.create"]
on the project."

The same account cannot run `differently cloud diff`: it stops at the state
bucket, which `roles/container.developer` does not cover. The message names
the account and the permission it lacks, and the two `gcloud storage
buckets add-iam-policy-binding` commands a project owner runs to grant the
bucket roles in the table. The bucket stays: it holds the OpenTofu state
Differently keeps for the target. The two bucket roles come from Google's
role reference; no run has used them yet.

## What has not been checked

- A narrow Google Cloud, Azure or AWS account for any command above.
- GKE's IAM roles other than Kubernetes Engine Developer.
- The updater's cloud identity for a stack with managed needs, under a
  narrowed ServiceAccount.
