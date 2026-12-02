# Keep the clusters in a file

`infrastructure.yaml` describes the Kubernetes clusters an installation runs
on. The cluster, its nodes and its sandbox runtime are written once. Each
target then says which cloud account and location receives that shape. Only
the targets mention a cloud, so moving to another cloud, or adding one, is
a new target, not a new file.

```bash
differently cloud diff                # what the file lists and the clouds lack
differently cloud apply               # print the steps
differently cloud apply --yes         # run them
```

Both commands use the `gcloud`, `az` and `aws` sign-ins on your machine. For
Google Cloud and Azure they build the same commands as the
[install wizard](install-wizard.md)'s **Create a Kubernetes cluster** and
**Install OpenSandbox** steps. Creating an EKS cluster also needs
[`eksctl`](https://eksctl.io), which makes the VPC, IAM roles and node group
an EKS cluster needs. No Differently server is needed. Applying the same file again changes
nothing, so the file can live in your repository next to
[`differently.yaml`](setup-file.md) and the Helm values.

`differently cloud diff` and `apply` are not in a release yet; they need a
CLI built from `pre-release`. Check with `differently cloud diff --help`.

## The file

```yaml
version: 1
# Labels every resource apply creates: managed-by=differently and
# differently-installation=sandbox-eu. `differently cloud inventory` finds
# them by these labels.
installation: sandbox-eu

# The same shape on every target.
cluster:
  name: differently        # default: differently
  nodes:
    size: standard         # small, standard or large; default: standard
    count: 2               # default: 2

runtime:
  opensandbox: true        # install the private sandbox runtime

targets:
  - name: gcp
    cloud: gcp
    account: my-project            # Google Cloud project ID
    location: us-central1-a        # a zone, or a region for a regional cluster
    # identity: me@example.com     # gcloud account; default: the active one
  - name: azure
    cloud: azure
    account: 00000000-0000-0000-0000-000000000000   # subscription ID
    location: eastus
    resourceGroup: differently     # default: the cluster name
    # machineType: Standard_D4as_v5  # replaces the size class on this target
  - name: aws
    cloud: aws
    account: "123456789012"        # AWS account ID, quoted
    location: us-east-1            # a region
    # profile: prod                # aws CLI profile; default: the CLI's own choice
```

A copy to start from is in
[examples/infrastructure](../../examples/infrastructure/infrastructure.yaml).

Size classes map to each cloud's machine type:

| Size | Google Cloud | Azure | AWS |
| --- | --- | --- | --- |
| `small` | `e2-standard-2` | `Standard_D2s_v5` | `m6i.large` |
| `standard` | `e2-standard-4` | `Standard_D4s_v5` | `m6i.xlarge` |
| `large` | `e2-standard-8` | `Standard_D8s_v5` | `m6i.2xlarge` |

`machineType` on a target replaces the class there, for example when a size
is out of quota in a region. Unknown fields are errors. Every value that
reaches a command line is checked against a fixed pattern, and none may begin
with `-`. Two targets may not name the same cluster, and `profile` belongs
only on AWS targets.

What each cloud gets:

| | Google Cloud | Azure | AWS |
| --- | --- | --- | --- |
| Cluster | GKE Standard, regular release channel, Dataplane V2 (NetworkPolicy), Workload Identity | AKS, Azure CNI overlay with Cilium (NetworkPolicy), no SSH key | EKS through `eksctl create cluster -f -`: a managed node group named `differently`, an IAM OIDC provider (for IRSA), the VPC CNI add-on with network policy on |
| Before creating | Turns on the Kubernetes Engine API | Registers `Microsoft.ContainerService`; creates the resource group only if it does not exist | Checks that `aws sts get-caller-identity` reports the target's account |
| Ownership | GKE resource labels | Tags on the cluster, and on the resource group when apply creates it | Tags on the cluster and the node group |
| kubectl context | `gke_PROJECT_LOCATION_NAME` | `CLUSTER-TARGET`, for example `differently-azure` | `CLUSTER-TARGET`, for example `differently-aws` |
| Node count | per zone: a regional cluster has `count` nodes in each of its zones | total | total (minimum, desired and maximum) |

Apply prints the ClusterConfig eksctl reads under its command, so the plan
you review is what eksctl gets. eksctl creates a new VPC for the cluster;
using an existing VPC is not supported yet.

## What diff reads and apply does

For each target, diff describes the cluster with `gcloud container clusters
describe`, `az aks show` or `aws eks describe-cluster` (and its node groups)
and reports one of three states:

- **missing:** apply creates the cluster with the file's shape and labels,
  connects kubectl to it and, with `runtime.opensandbox`, installs
  OpenSandbox. A turned-off Kubernetes Engine API or an unregistered AKS
  provider counts as missing, because the create sequence turns them on
  first.
- **present:** apply adds any ownership labels the cluster lacks (merging,
  never replacing its other labels or tags), connects kubectl when there is
  no context pointing at the cluster's endpoint, and installs OpenSandbox
  when its server is not there. A label the cluster already has with another
  value, such as `managed-by=terraform`, is reported and kept. A cluster
  labelled for another `differently-installation` is left alone entirely:
  diff reports it and apply does nothing there.
- **unknown:** the cloud did not answer in a way diff can act on: an
  expired sign-in, missing permission, billing that is off, an `aws` CLI
  signed in to another account than the target's, or a cluster still
  provisioning or in an error state. Diff says which, and apply does
  nothing for that target.

**Apply never resizes, replaces or deletes anything.** When a present cluster's
location, machine type or node count differs from the file, diff lists the
difference with `~` and apply leaves the cluster as it is. Change the cluster
with the cloud's own tools, or change the file to match. An existing Azure
resource group may be shared, so apply uses it as it is and never rewrites its
tags.

Apply runs the targets in order. When a step fails, the rest of that target
stops and the other targets still run. Apply then reads the clouds again and
prints what is still listed. Run it again to finish: every step can be
repeated. Use `--target NAME` to diff or apply one target, and `-o json` for
the plan as JSON.

Creating a cluster is billed by the cloud until you delete it, and takes
5–15 minutes. `apply` without `--yes` only prints the steps.

## Where it fits

| File | Owns | Commands |
| --- | --- | --- |
| `infrastructure.yaml` | Clusters, nodes, the OpenSandbox runtime, ownership labels | `differently cloud diff` and `apply` |
| Helm values and overrides | The control plane on a cluster, the `opensandbox` and `providers.*` pools | `helm upgrade --install`, the [GitHub Actions kit](../../deploy/github-actions/README.md), or the [install wizard](install-wizard.md)'s export |
| [`differently.yaml`](setup-file.md) | Other pools, the global policy, templates, organizations, projects, quotas | `differently diff` and `apply` |

[Which file owns what](setup-file.md#which-file-owns-what) has the details,
including the global policy, which a stored one takes over from Helm.

`differently cloud inventory --export` writes what exists, found by the same
labels, and `--compare` reports drift against a saved copy.

## What it does not cover yet

- On-premises and VM layouts such as [Azure VMs](../deploy/azure-vms.md),
  [Google Cloud VMs](../deploy/gcp-vms.md) and [AWS EC2](../deploy/aws-vms.md).
- An existing VPC, private endpoints or Fargate for EKS.
- KVM node pools for Fast Sandbox microVMs.
- Managed databases, registries and secret stores. The default control plane
  uses SQLite on a persistent volume and needs none of them.
- Deleting what it created. Delete the cluster with the cloud's tools; for a
  dedicated Azure resource group, delete the group.

## Verification

| Check | Result |
| --- | --- |
| Plans and idempotence | Tests against a stateful fake of `gcloud`, `az`, `kubectl` and `helm`: two missing clusters planned and created with the same shape and labels, then a second diff empty and a second apply running nothing. |
| Existing clusters | Tests: a regional GKE cluster matched per-zone counts; a cluster labelled for another installation was left alone and a conflicting `managed-by` label kept; an AKS cluster with another size and count reported as drift, labels merged, kubectl connected and OpenSandbox installed, and no resize, scale, group create or delete command ran. |
| Unreadable targets | Tests: a permission error reported with nothing applied; an unregistered AKS subscription planned with the registration first. |
| EKS | Tests against a fake of `aws` and `eksctl`: a missing cluster planned with the ClusterConfig shown for review, created from exactly that ClusterConfig, then a second diff empty; a missing tag added with `aws eks tag-resource` and other tags kept; an `aws` CLI signed in to another account, and a missing `eksctl`, reported with nothing applied; three targets got three kubectl contexts. Neither `aws` nor `eksctl` was installed here, so the command lines were checked against their documentation, not run. |
| Real clouds, read only | On 2026-12-02 `differently cloud diff` read a real Azure subscription and reported a missing cluster with its create sequence, and reported an expired Google Cloud sign-in in the wizard's words. |
| Real clouds, apply | Not run on any cloud: it creates billable clusters. The commands are the install wizard's, whose create step has also not yet run against a real cloud ([verification](install-wizard.md#verification)). |
