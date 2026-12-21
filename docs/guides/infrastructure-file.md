# Keep the clusters in a file

[`differently.yaml`](../architecture/configuration.md), the installation's one
version-controlled file, describes the Kubernetes clusters an installation
runs on, at its top level beside the pools, templates and the rest. The
cluster, its nodes and its sandbox runtime are written once. Each target
then says which cloud account and location receives that shape. Only the
targets mention a cloud, so moving to another cloud, or adding one, is a new
target, not a new file.

```bash
differently cloud diff         # what apply would do
differently cloud apply        # print the steps
differently cloud apply --yes  # run them
```

Apply renders each target as a generated Terraform configuration and plans
and applies it with the OpenTofu or Terraform you have installed
([below](#deploy-with-opentofu-or-terraform)). Before any deploy it shows
what would change, and it deploys only with `--yes`. Then it connects
kubectl to each cluster and, with `runtime.opensandbox`, installs
OpenSandbox. You edit and commit only
`differently.yaml`; the rendered files are generated into a cache. You need
`tofu` or `terraform` 1.11.1 or later on your machine; Differently runs
whichever is installed and ships neither. When neither is there, diff and
apply show the official install command and offer to run it
([tools beside the CLI](../deploy/prerequisites.md#tools-beside-the-cli)).

Diff lists the same steps apply would take (with `--add-only`, the create
commands), and changes nothing in the clouds. It writes the generated files
into the cache and shows the tool's plan in plain words.
Both commands use the `gcloud`,
`az` and `aws` sign-ins on your machine, the same
ones the [install wizard](install-wizard.md) uses. No Differently server is
needed. Applying the same file again changes nothing, so it can run on
every merge.

**From the runtime to a first sandbox.** `runtime.opensandbox` gives the
cluster the sandbox runtime; sandboxes also need Differently's server on
the cluster, with the runtime as its pool. `cloud apply` does not install
the server. On Google Cloud and Azure the
[install wizard](install-wizard.md) does. On any cluster, AWS included:

```bash
differently cloud opensandbox --context CONTEXT --key-namespace differently --yes
helm install dly deploy/helm/differently -n differently \
  --set opensandbox.existingSecret=opensandbox-api-key --set opensandbox.lineEndings=kept
```

The first command finds the runtime `cloud apply` installed (or installs
it on a cluster Differently did not create) and copies its API key, without
printing it, to a Secret in the namespace the chart is installed in. Then
[log in, create an organization and run a sandbox](../deploy/kubernetes.md#6-log-in-and-create-an-organization).
This path runs on kind in CI, ran on GKE on 2026-12-10
([the run](../../test/opensandbox/README.md#the-same-path-on-gke-december-10-2026)),
and has not run on EKS or AKS.

`--add-only` creates what is missing with the cloud CLIs directly instead,
the same commands as the wizard's **Create a Kubernetes cluster** and
**Install OpenSandbox** steps, and never changes what exists
([below](#create-directly-with---add-only)).

`differently cloud diff`, `apply` and `render` need v0.1.0-rc.4 or later.
Check with `differently cloud render --help`.

## The file

```yaml
# differently.yaml
version: 2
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
  ingress: {}              # the same ingress and certificates on every cluster

targets:                   # keyed by name
  gcp:
    cloud: gcp
    account: my-project            # Google Cloud project ID
    location: us-central1-a        # a zone, or a region for a regional cluster
    # identity: me@example.com     # gcloud account; default: the active one
  azure:
    cloud: azure
    account: 00000000-0000-0000-0000-000000000000   # subscription ID
    location: eastus
    resourceGroup: differently     # default: the cluster name
    # machineType: Standard_D4as_v5  # replaces the size class on this target
    # tenant: 00000000-0000-0000-0000-000000000000  # Entra tenant ID; default: the sign-in's
  aws:
    cloud: aws
    account: "000000000000"        # 12-digit account ID, quoted
    location: us-east-1            # a region
    # profile: sandbox-admin       # aws CLI profile; default: the active credentials
    # network: {...}               # an existing VPC instead of a new one (below)

# pools, policy, templates, organizations: the rest of the file
```

A copy to start from is in
[examples/infrastructure](../../examples/infrastructure/differently.yaml).
In the folder layout, each target is its own `targets/<name>.yaml`; both
layouts render the same files. The cloud commands read `./differently.yaml`,
or the file or setup folder named with `-f`.

**An older `infrastructure.yaml`** (the same fields with `version: 1` and
`targets` as a list) still works: the commands read it when `differently.yaml`
is not version 2, and say so. `differently config migrate` folds it into
`differently.yaml`.

Size classes map to each cloud's machine type:

| Size | Google Cloud | Azure | AWS |
| --- | --- | --- | --- |
| `small` | `e2-standard-2` | `Standard_D2s_v5` | `m6i.large` |
| `standard` | `e2-standard-4` | `Standard_D4s_v5` | `m6i.xlarge` |
| `large` | `e2-standard-8` | `Standard_D8s_v5` | `m6i.2xlarge` |

`machineType` on a target replaces the class there, for example when a size
is out of quota in a region. Unknown fields are errors. Every value that
reaches a command line is checked against a fixed pattern, and none may begin
with `-`.

What each cloud gets:

| | Google Cloud | Azure | AWS |
| --- | --- | --- | --- |
| Cluster | GKE Standard, regular release channel, Dataplane V2 (NetworkPolicy), Workload Identity | AKS, Azure CNI overlay with Cilium (NetworkPolicy), no SSH key | EKS at its default Kubernetes version, VPC CNI with network policy, EKS Pod Identity |
| Network | A network and subnetwork of its own, or [an existing one](#an-existing-network), Shared VPC included | A virtual network of its own, or [an existing one](#an-existing-network) in any resource group | A VPC of its own across two zones with one NAT gateway, or [an existing one](#an-existing-network) |
| Before creating | Turns on the Kubernetes Engine, Compute Engine, IAM and Cloud Resource Manager APIs | Registers the `Microsoft.ContainerService`, `Network`, `Compute`, `ManagedIdentity`, `Storage` and `App` resource providers; creates the resource group only if it does not exist | Checks with `aws sts get-caller-identity` that the CLI is signed in to the target's account |
| Ownership | GKE resource labels | Tags on the cluster, its network and identity, and on the resource group when apply creates it | Tags on the cluster, node group and network the configuration creates |
| kubectl context | `gke_PROJECT_LOCATION_NAME` | `CLUSTER-TARGET`, such as `differently-azure` | `CLUSTER-TARGET`, such as `differently-aws` |
| Node count | per zone: a regional cluster has `count` nodes in each of its zones | total | total, in one managed node group |

## What diff reads and apply does

For each target, diff describes the cluster with `gcloud container clusters
describe`, `az aks show` or `aws eks describe-cluster` and reports one of
four states:

- **missing:** apply applies the target's rendered files, which create the
  cluster with the file's shape and labels, then connects kubectl to it and,
  with `runtime.opensandbox`, installs OpenSandbox, and with
  `runtime.ingress`, [the ingress](#ingress-and-certificates).
- **present:** the tool's plan decides. When it changes something (a new
  machine type or node count in the file, listed with `>`), apply runs it,
  so the cluster changes to match. When it is empty the files are not
  applied again: apply adds any ownership labels the cluster lacks (merging,
  never replacing its other labels or tags), connects kubectl when there is
  no context pointing at the cluster's endpoint, with `runtime.opensandbox`
  installs OpenSandbox when its server is not there, and with `runtime.ingress` installs
  [the ingress](#ingress-and-certificates). A label the cluster already has with another
  value, such as `managed-by=terraform`, is reported and kept. A cluster
  labelled for another `differently-installation` is left alone entirely:
  diff reports it and apply does nothing there.
- **unknown:** the cloud did not answer in a way diff can act on: an
  expired sign-in, missing permission, billing that is off, or a cluster
  still provisioning or in an error state. Diff says which, and apply does
  nothing for that target.
- **no cluster:** nothing needs one there, and there is none:
  [a target without a cluster](#a-target-without-a-cluster) gets its state
  bucket and network only.

Diff also says why a target gets a cluster (`gets a cluster: rule 2: the
installation runs OpenSandbox`) or none.

**Each line of drift says what apply does about it.** A present cluster
that differs from the file is listed line by line, and the tool's plan
decides each one: `(apply changes this to match the file)` when the plan
changes that attribute, `(apply replaces the node pool differently)` when
it replaces the node pool or cluster that holds it, as the plan's own
`replace` lines below say, and `(apply leaves this as it is)` when it does
neither. With `--add-only`, which never changes what exists, every line
says `(apply --add-only leaves this as it is)`. A cluster whose node pool
is gone reads `the node pool differently is missing; apply creates it`
(with `--add-only`, `apply --add-only does not create it`). A value the
cloud did not return is shown as `none`, never left blank. Under `After
apply:` the cluster is read again with the same calls and no plan is
asked, so a line still there says `(the cloud still reports this after
apply)`.

```text
prod (gcp acme-prod): cluster differently present
  ~ nodes: the file says 3, the cluster has 2 (apply changes this to match the file)
```

An Azure resource group is not part of the configuration. Apply creates it,
labelled, when it is missing; one that exists is used as it is and its tags
are never changed, so a shared group is safe.

The target's Terraform state is what apply owns, and apply leaves a target
alone when:

- the cluster is labelled for another installation, or is not running
  (creating, updating, failed): the tool is not run at all;
- the cluster exists but is not in this target's state, so it was made
  elsewhere and the plan would try to create it again (`--add-only` reports
  the difference instead);
- the state is locked by another run, or was written by the other tool
  (a state written by `tofu` is refused by `terraform`, and the reverse);
- a bucket with the state bucket's name exists and this sign-in may not use
  it (on AWS and Google Cloud). The refusal names the account and the
  permission the cloud's CLI quoted. It also gives the roles on that one
  bucket that read the state and hold its lock: on Google Cloud,
  `roles/storage.objectUser` and `roles/storage.legacyBucketReader`, with
  the `gcloud storage buckets add-iam-policy-binding` command for the
  project's owner; on AWS, `s3:ListBucket` and `s3:GetObject`,
  `s3:PutObject`, `s3:DeleteObject`. The bucket holds the target's state,
  so it is never removed;
- on AWS, the aws CLI is signed in to another account than the target's
  `account` (the generated provider block also names the account, so the
  tool itself refuses another one).

Apply runs the targets in order. When a step fails, the rest of that target
stops and the other targets still run. Apply then reads the clouds again and
prints what is still listed. Run it again to finish: every step can be
repeated. Use `--target NAME` to diff or apply one target, and `-o json` for
the plan as JSON.

Creating a cluster is billed by the cloud until you delete it, and takes
5–15 minutes. `apply` without `--yes` only prints the steps.

### Create directly with `--add-only`

`differently cloud apply --add-only` runs the cloud CLIs' create commands
instead of deploying files. For a missing
cluster it runs the create sequence (turning on a disabled Kubernetes Engine
API or registering the AKS provider first). **It never resizes, replaces or
deletes anything:** when a present cluster differs from the file, diff lists
the difference and apply leaves the cluster as it is. On Google Cloud and
Azure the cluster it creates uses the cloud's default network (or the
target's [existing network](#an-existing-network)) and has no Terraform
state, so a later apply without `--add-only` refuses it as made elsewhere.

`--add-only` cannot create an EKS cluster: an EKS cluster needs a VPC, two
IAM roles and a node group, which only the rendered Terraform files create
together. For a missing AWS cluster, diff and apply with `--add-only` say so
and do nothing; on a present one they add tags, connect kubectl and install
OpenSandbox as on the other clouds.

## The snapshot registry on Google Cloud

OpenSandbox's Kubernetes runtime stops a sandbox by committing its disk to
an OCI registry and freeing the pod, and starts it again from there;
snapshots and fork use the same registry. On a Google Cloud target with
`runtime.opensandbox`, `differently cloud apply` sets that up:

- **An Artifact Registry repository** `CLUSTER-snapshots` in the target's
  region. The node service account may read it, so a started sandbox is
  pulled the way any image is.
- **A service account** `CLUSTER-snapshots` that may write to that
  repository and nothing else. Only the Kubernetes service account
  `opensandbox-system/opensandbox-snapshot-token` may act as it, through
  Workload Identity. No key is created.
- **A CronJob** `opensandbox-snapshot-token`. OpenSandbox pushes with a
  registry sign-in from a Secret and knows no cloud identity, so every 15
  minutes the job asks for a one-hour token of that account and writes it to
  Secret `opensandbox-snapshot-push` in namespace `opensandbox`. If the job
  stops, a stop or snapshot fails an hour later with the registry's refusal;
  `kubectl -n opensandbox-system get cronjob,job` shows it.

Install Differently's chart with `opensandbox.runtime=kubernetes` and leave
`opensandbox.features` empty: the pool then offers `lifecycle.stop-start`,
`snapshots.disk` and `fork`, which `differently capabilities` lists.

It ran on 2026-12-10 ([the run](../../test/opensandbox/README.md#stop-start-snapshots-and-fork-on-gke-december-10-2026)).
What to know:

- A snapshot is the container's disk. Running processes end at a stop.
- Images stay in the repository after their sandbox is deleted. Nothing
  removes them yet; an Artifact Registry cleanup policy can.
  `differently cloud destroy` deletes the repository with everything in it.
- `apply --add-only` creates no repository, so it installs OpenSandbox
  without one. A cluster that already had OpenSandbox is left as it is.
- AWS and Azure targets get no registry yet.

## An existing network

Many companies do not let a tool create its own network: the network team
hands out a VPC or a virtual network and the subnets to use. Give the target
a `network` and the cluster goes there instead. `cloud render`, `cloud apply`
and `cloud apply --add-only` then create no network and refer to this one
only by its IDs. Without `network`, each cloud gets a network of its own, as
above.

```yaml
targets:
  aws:
    cloud: aws
    account: "000000000000"
    location: us-east-1
    network:
      vpc: vpc-0123456789abcdef0
      privateSubnets: [subnet-0aaa..., subnet-0bbb...]  # two zones at least
      publicSubnets: [subnet-0ccc..., subnet-0ddd...]   # optional: internet-facing load balancers
  gcp:
    cloud: gcp
    account: my-service-project
    location: us-central1-a
    network:
      hostProject: my-host-project   # Shared VPC; default: the target's project
      network: shared-vpc
      subnetwork: gke-us-central1    # in the target's region
      podRange: gke-pods             # the subnetwork's secondary ranges
      serviceRange: gke-services
  azure:
    cloud: azure
    account: 00000000-0000-0000-0000-000000000000
    location: eastus
    resourceGroup: differently       # the cluster's group
    network:
      resourceGroup: network         # the virtual network's group; default: the cluster's
      virtualNetwork: corp-eastus
      nodeSubnet: aks-nodes
      endpointSubnet: private-endpoints  # may be nodeSubnet
      podCIDR: 100.64.0.0/16         # overlay ranges; default 10.244.0.0/16
      serviceCIDR: 100.65.0.0/16     #   and 10.0.0.0/16
      mysqlSubnet: mysql             # optional: delegated to Microsoft.DBforMySQL/flexibleServers
```

Each cloud takes only its own fields, in its own words; another cloud's
field is an error with its file and line, as is a malformed ID, a missing
field, a Pod range named as the Service range, or an Azure range that
overlaps the other or one AKS reserves. A copy with all three is in
[examples/infrastructure/existing-network](../../examples/infrastructure/existing-network/differently.yaml),
with its rendered files beside it.

**Differently never changes or deletes the network.** It places in it what
the cluster brings: the cluster, its nodes, their security groups or firewall
rules and network interfaces, and the load balancers Kubernetes asks for. It
never edits the VPC, network or virtual network, their subnets, ranges,
routes, tags or delegations. On Azure the configuration gives the cluster's
identity Network Contributor on the node subnet only, and links the private
DNS zone of managed MySQL to the network; on Google Cloud, GKE adds the
cluster's firewall rules when it may.

**Before a cluster is created there, diff and apply check the network**
through the cloud's CLI, reading only, and list what they found. A
requirement that is not met refuses the target: nothing is created in that
network, and the message gives the command its owner runs to fix it. What
the signed-in account cannot read is a note, not a refusal. Each check
follows the cloud's own documentation:

| Cloud | Refused when | Follows |
| --- | --- | --- |
| AWS | the VPC or a subnet does not exist, or a subnet is in another VPC; DNS resolution or DNS hostnames is off; the private subnets are in fewer than two Availability Zones, one is in a zone EKS refuses (`use1-az3`, `usw1-az2`, `cac1-az3`) or has fewer than 6 free addresses; a private subnet lacks `kubernetes.io/role/internal-elb` or a public one `kubernetes.io/role/elb` (value `1` or empty); a private subnet routes to an internet gateway; a private subnet has no route out (NAT gateway, transit gateway, NAT instance or firewall, Cloud WAN, virtual private gateway) and the VPC lacks an endpoint nodes need without one: S3 as a gateway on those subnets' route tables, and `ec2`, `ecr.api`, `ecr.dkr`, `elasticloadbalancing`, `sts`, `eks-auth` and `eks` as interface endpoints with private DNS | [EKS network requirements](https://docs.aws.amazon.com/eks/latest/userguide/network-reqs.html), [private clusters](https://docs.aws.amazon.com/eks/latest/userguide/private-clusters.html), [managed node groups](https://docs.aws.amazon.com/eks/latest/userguide/managed-node-groups.html), [load balancer subnet discovery](https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/deploy/subnet_discovery/) |
| Google Cloud | the subnetwork does not exist in the target's region, or belongs to another network; the Pod range is missing, or holds fewer nodes than the file asks for (a /24 each at 110 Pods, in each of a regional cluster's three zones, plus one for a surge upgrade); the Service range is missing, smaller than /28 or larger than /16; Private Google Access is off. With `hostProject`: the project is not attached to it; the Kubernetes Engine API is off there; GKE's service agent lacks `roles/container.hostServiceAgentUser` on the host project; GKE's or the Google APIs service agent lacks `roles/compute.networkUser` on the subnetwork or the host project | [GKE IP address ranges](https://docs.cloud.google.com/kubernetes-engine/docs/concepts/alias-ips), [Pods per node](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/flexible-pod-cidr), [Private Google Access](https://docs.cloud.google.com/vpc/docs/private-google-access), [clusters with Shared VPC](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/cluster-shared-vpc) |
| Azure | the virtual network does not exist, or is in another region than the cluster; a subnet is missing; the node or endpoint subnet is delegated; the node subnet has fewer free addresses than twice the nodes (a machine-type change moves them through a temporary pool of the same size; Azure keeps five per subnet); the Pod or Service range overlaps the virtual network or a network peered with it, in which case a free range is suggested | [Azure CNI overlay](https://learn.microsoft.com/azure/aks/concepts-network-azure-cni-overlay), [CNI prerequisites](https://learn.microsoft.com/azure/aks/concepts-network-cni-overview#aks-cni-networking-prerequisites), [subnet delegation](https://learn.microsoft.com/azure/virtual-network/subnet-delegation-overview), [AKS deployment parameters](https://learn.microsoft.com/azure/aks/concepts-network-legacy-cni#deployment-parameters) |

Diff names the network it read and each requirement it checked:

```text
gcp (gcp my-service-project): cluster differently missing
  network: network shared-vpc, subnetwork gke-us-central1 (Pods: gke-pods, Services: gke-services) of Shared VPC host project my-host-project
    checked: subnetwork gke-us-central1 (10.10.0.0/22) of network shared-vpc in us-central1
    checked: Pod range gke-pods (10.20.0.0/21), room for 8 nodes
    checked: Service range gke-services (10.30.0.0/24)
    checked: Private Google Access on
    checked: my-service-project attached to Shared VPC host project my-host-project
    note: A Service range serves one cluster: if another cluster uses gke-services, creation fails.
    note: GKE's service agent cannot manage firewall rules in my-host-project (no roles/compute.securityAdmin there): the cluster's events name the rules the network's owner adds.
    ! GKE's service agent of my-service-project lacks roles/container.hostServiceAgentUser on host project my-host-project. Its admin grants it: gcloud projects add-iam-policy-binding my-host-project --member=serviceAccount:service-123456789@container-engine-robot.iam.gserviceaccount.com --role=roles/container.hostServiceAgentUser. If the Kubernetes Engine API is not on in my-service-project yet, turn it on first (gcloud services enable container.googleapis.com --project=my-service-project): that creates the GKE service agent.
  ! The network is not ready for a cluster (above), so nothing is created in it. Its owner makes the changes listed; then run diff again.
```

**Diff reads the network back.** For a cluster that exists, diff compares the
network it is in with the file's: AWS's VPC and subnets, GKE's network,
subnetwork and both range names, AKS's node subnet and overlay ranges. A
difference is drift. A cluster cannot change networks in place:
`--add-only` leaves it as it is, and the rendered files would replace it:
the plan that apply shows without `--yes` lists that replacement first.

**Stack needs join the same network.** The rendered configuration's
`network` output gives the IDs from the file, so a stack's
[managed database or cache](../stacks/deploy.md) gets its private endpoint
there: in the private subnets on AWS, the subnetwork on Google Cloud (in the
host project with Shared VPC), and the endpoint subnet on Azure. A cluster
made with `--add-only` has no outputs; the needs then take the same IDs from
the file. On Azure, `mysqlSubnet` names a subnet delegated to
`Microsoft.DBforMySQL/flexibleServers`, which diff checks exists and is
delegated to that alone; the configuration outputs it as
`mysql_subnet_id`, for a managed MySQL that goes in the subnet instead of
taking a private endpoint.

## A target without a cluster

A stack runs on its target's cluster, or on the cloud's container service
(Amazon ECS on AWS Fargate, Cloud Run, Azure Container Apps) by
[the rules](../stacks/platforms.md#what-the-customer-writes). A target gets
a cluster only when something needs one:

- the installation runs OpenSandbox (`runtime.opensandbox`);
- a stack on the target runs on the cluster: it says `runsOn: cluster`, its
  chart or its fields can only run on Kubernetes, or another stack on the
  target does;
- the target has a cluster already.

All three container services are built, so no target gets a cluster for
want of one. The one field of a stack that only Kubernetes keeps is
`egress`. A version range such as `^1.4.0` does not need a cluster. Nor
does `updates.auto` bring one: with the default `updates.runner: cluster`
it is refused on a stack that would run on a container service, and the
refusal names `updates.runner: external` or `runsOn: cluster`
([what keeps a stack on a cluster](../stacks/platforms.md#settled-by-the-foundation)).

Otherwise `differently cloud apply` gives the target its state bucket and a
network, and no cluster. Diff says which, and why:

```text
prod (aws 123456789012): no cluster
  gets its network and state bucket, and no cluster: no stack names target prod, and nothing else needs a cluster there
  A cluster is made only once a stack on target prod says runsOn: cluster, asks for egress, or has a chart that cannot run on Amazon ECS on AWS Fargate, or the file turns on runtime.opensandbox; then run diff again.
  network: its own network, created without a cluster, for Amazon ECS on AWS Fargate and the stacks' needs
  > create network (VPC) 10.42.0.0/16
  > create 4 subnets
  > create NAT gateway
```

| Cloud | The network of its own | Container service |
| --- | --- | --- |
| AWS | The cluster's VPC: two zones, public and private subnets, one NAT gateway | Amazon ECS on AWS Fargate |
| Google Cloud | The cluster's network and subnetwork (`10.42.0.0/20`, with the ranges a cluster would use) | Cloud Run, through Direct VPC egress |
| Azure | The cluster's virtual network, its `private-endpoints` subnet, a `container-apps` subnet (`10.226.0.0/23`) delegated to `Microsoft.App/environments`, and the private DNS zones of managed MySQL and of storage accounts | Azure Container Apps |

The configuration keeps the cluster's state key and the same resource
addresses, so a cluster added later, when a stack needs one, joins this
network unchanged. It works the other way too: on Azure a target with a
cluster has the same `container-apps` subnet in its own network, so a
stack there with `runsOn: container-apps` has a subnet for its
environment. In an existing network that subnet is the one
`network.containerAppsSubnet` names, with a cluster as without; a target
with a cluster may leave it out, and a stack that then asks for Container
Apps is refused with the field's name.

**A cluster is never removed as a side effect.** Whether a target has one
is the cloud's answer to one read-only call (`aws eks describe-cluster`,
`gcloud container clusters describe`, `az aks show`) for the file's
`cluster.name`; an answer that cannot be read counts as a cluster. A target
that has one keeps it, though no rule needs it, and its stacks stay on it
unless their `runsOn` says otherwise. A plan that would remove a cluster
the target's state holds, as one for a renamed `cluster.name` would, is
refused and nothing is applied. Removing a cluster alone is yours to do,
once nothing runs on it; the next apply then gives the target its network
alone. [`differently cloud destroy`](#destroy-a-target) takes the whole
target.
The same holds for anything else the state holds and the network's files do
not declare, such as a network made under other fields or a resource added
to the state by hand: the plan is refused, naming it, and you put the fields
back, or delete it (`destroy -target`) or forget it (`state rm`) yourself
in the folder `differently cloud render` writes.

`differently cloud render` reads no cloud, so it renders a target that no
rule gives a cluster without one, and notes that applying those files by
hand over a state that holds a cluster would remove it. `--add-only`
creates clusters only and refuses a target without one. Without a cluster
there is no kubectl context, OpenSandbox or `runtime.ingress` on that
target; its sandboxes come from the installation's other pools.

### Its own network or an existing one

`network` names an existing network as for a cluster, minus what only a
cluster uses:

| Cloud | Fields | Refused without a cluster | Checked, reading only |
| --- | --- | --- | --- |
| AWS | `vpc`, `privateSubnets`, optional `publicSubnets` | — | the VPC exists with DNS resolution on; the subnets are in it, the private ones in at least two zones; a private subnet with no route out needs endpoints for `ecr.api`, `ecr.dkr`, `secretsmanager` and `logs` with private DNS, and S3 as a gateway ([ECS task networking](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/fargate-task-networking.html), [ECR endpoints](https://docs.aws.amazon.com/AmazonECR/latest/userguide/vpc-endpoints.html)) |
| Google Cloud | `network`, `subnetwork`, optional `hostProject` | `podRange`, `serviceRange` | the subnetwork exists in the target's region, of that network, with an IPv4 range of /26 or larger; with `hostProject`, the project is attached and Cloud Run's service agent has `roles/compute.networkUser` on the subnetwork or the host project ([Direct VPC egress](https://cloud.google.com/run/docs/configuring/vpc-direct-vpc), [with Shared VPC](https://cloud.google.com/run/docs/configuring/shared-vpc-direct-vpc)) |
| Azure | `virtualNetwork`, `endpointSubnet`, `containerAppsSubnet` (unless `existing.containerAppsEnvironment`), optional `resourceGroup`, `mysqlSubnet` | `nodeSubnet`, `podCIDR`, `serviceCIDR` | the virtual network exists in the target's region; the endpoint subnet is not delegated; the Container Apps subnet is /27 or larger and delegated to `Microsoft.App/environments` alone ([Container Apps networking](https://learn.microsoft.com/azure/container-apps/custom-virtual-networks)) |

A field only a cluster uses is refused on a target without one, with its
line; one a cluster needs, such as `podRange` or `nodeSubnet`, is required
only when the target gets a cluster. A copy with all three clouds is in
[examples/infrastructure/without-a-cluster](../../examples/infrastructure/without-a-cluster/differently.yaml),
with its rendered files beside it.

### Existing pieces

A company may already run the pieces a container service needs. Name them
under `existing`, and Differently adds to them and never changes them:

```yaml
targets:
  aws:
    cloud: aws
    account: "000000000000"
    location: us-east-1
    network: {vpc: vpc-0123..., privateSubnets: [subnet-0aaa..., subnet-0bbb...]}
    existing:
      ecsCluster: shared             # the stacks' services go in it
      listener: arn:aws:elasticloadbalancing:us-east-1:000000000000:listener/app/shared/0123456789abcdef/0123456789abcdef
      listenerPriorities: 100-199    # the rule priorities the stacks may take on it
  azure:
    cloud: azure
    account: 00000000-0000-0000-0000-000000000000
    location: eastus
    network: {virtualNetwork: corp-eastus, endpointSubnet: private-endpoints}
    existing:
      containerAppsEnvironment: /subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/apps/providers/Microsoft.App/managedEnvironments/shared
```

The loader checks each at its line: an ECS cluster's name, a listener's ARN
in the target's region and account with `network.vpc` and a priority range
(1 to 50000), an environment's ID in the target's subscription with
`network.virtualNetwork` and without `containerAppsSubnet`. Google Cloud
takes none yet. Before anything is created, diff reads each one with
read-only calls and refuses the target, creating nothing, when:

- the ECS cluster does not exist or is not `ACTIVE` (`aws ecs
  describe-clusters`);
- the listener does not exist or is not HTTPS, its load balancer is not an
  active Application Load Balancer in `network.vpc`, or a rule in
  `listenerPriorities` is not tagged with this installation (`aws elbv2
  describe-listeners`, `describe-load-balancers`, `describe-rules`,
  `describe-tags`);
- the environment is not `Succeeded`, is in another region, or is not in a
  subnet of `network.virtualNetwork` (`az resource show`).

The stacks then join them: their services and tasks run in the ECS cluster,
their public addresses are rules in the priority range, tagged with the
installation, and their apps go in the environment
([on Amazon ECS](../stacks/deploy.md#on-amazon-ecs),
[on Azure Container Apps](../stacks/deploy.md#on-azure-container-apps)).

## Ingress and certificates

An application's chart should not need one values file for each cloud. The
clouds differ in exactly the part a chart is worst at: which ingress class
exists, which annotations the load balancer wants, and where a certificate
comes from. With `runtime.ingress`, apply gives every cluster the same three
things, so the same two names work everywhere. For a
[stack](../stacks/deploy.md#how-the-application-is-reached) whose chart
describes its `ingress` values, `differently apply` sets them. On any other
chart you set them yourself, as the Ingress below shows.

```yaml
runtime:
  ingress:
    certificates: letsencrypt   # or self-signed; default: letsencrypt
    email: ops@acme.com         # optional: where Let's Encrypt sends expiry notices
```

| Installed | What it is | The name a chart is given |
| --- | --- | --- |
| [Traefik](https://traefik.io/traefik) (chart 43.0.0, Traefik 3.8), in namespace `differently-ingress` | The ingress controller, behind one load balancer from the cloud. It is not the cluster's default class: only an Ingress that names it is served | `ingressClassName: differently` |
| [cert-manager](https://cert-manager.io) v1.21.3, in namespace `cert-manager` | Issues and renews certificates | |
| A `ClusterIssuer` | Let's Encrypt, answering the HTTP challenge through the same ingress, so no DNS credentials are needed; or self-signed | annotation `cert-manager.io/cluster-issuer: differently` |

Both charts are the projects' own, pinned by version, and helm fetches them
from the projects' chart repositories when apply runs. Traefik is the choice
because the Kubernetes project retired ingress-nginx in March 2026.

An Ingress that sets the class, the annotation and a `tls` entry naming a
Secret gets a certificate in that Secret and is served over HTTPS:

```yaml
metadata:
  annotations:
    cert-manager.io/cluster-issuer: differently
spec:
  ingressClassName: differently
  tls:
    - secretName: notes-tls
      hosts: [notes.acme.com]
```

**What the clouds still differ in** is decided by Differently, not by the
chart: the annotations on Traefik's own Service. AWS gets an internet-facing
Network Load Balancer, Azure gets TCP health probes (Traefik answers 404 on
`/` when no route matches, which Azure's HTTP probe reads as down), and
Google Cloud needs none.

A cloud gives the new load balancer its address a minute or two after the
controller asks for one. `apply` waits for it, at most five minutes, saying
so every 30 seconds, and names it when it comes:

```text
gcp:   Waiting for the load balancer's address (at most 5m0s)
gcp:   Still waiting for the load balancer's address (30s)
gcp:   The load balancer's address is 203.0.113.7
```

Having no address when the wait ends is not a failure: the cloud is still
making it, and the next diff shows it.

After ingress installation, diff reports the load balancer address for each target.
Use a reviewed setup-file entry to write DNS in an existing authoritative zone.
[Point a domain at an application](dns.md). For a trial with no DNS of your
own, a stack can take a [trial address](../stacks/deploy.md#a-trial-address-with-no-dns)
instead.

```text
gcp (gcp my-project): cluster differently present
  Nothing to do.
  Ingress: IngressClass differently, ClusterIssuer differently (letsencrypt). Point each application's host name at 203.0.113.7 with an A record. Review a setup file DNS entry with differently cloud dns diff NAME. For a trial with no DNS of your own, give a stack inputs.address: trial.
```

Point every host name an application answers on at that address: an A record
for an IP address (Google Cloud, Azure), a CNAME for a host name (AWS). A
Let's Encrypt certificate is issued only after the name resolves there,
because Let's Encrypt fetches the challenge over it. `-o json` carries the
same as `targets[].ingress.address`.

Changing `certificates` or `email` is a step in the next diff. So is a
release that is not as this version of Differently installs it: one whose
install stopped half way, or one at an older chart version after an upgrade
of Differently. Removing `runtime.ingress` from the file removes nothing
from a cluster.

**A cluster Differently did not create** gets the same with its kubectl
context:

```bash
differently cloud ingress --context my-cluster          # what is there, and the steps
differently cloud ingress --context my-cluster --yes    # install
```

`--certificates` and `--email` are the file's two settings. `--cloud gcp`,
`azure` or `aws` says where the cluster runs, so the load balancer gets that
cloud's annotations; without it an EKS cluster gets AWS's default Classic
Load Balancer. `--node-ports`
is for a local cluster (kind, minikube) that has no cloud load balancer: the
controller then listens on every node's ports 30080 and 30443. A cluster that
already has a controller you want to keep needs none of this: its class and
issuer are named where the application is deployed.

## Deploy with OpenTofu or Terraform

Apply renders the file and deploys what it rendered: every target gets a
Terraform configuration, planned and applied with the OpenTofu or Terraform
on your machine. **Nothing here has run against a real cloud account yet;**
see [Verification](#verification).

```bash
differently cloud apply
differently cloud apply --yes
```

The first command renders the files, shows the tool's plan for each target
in plain words (such as `create GKE cluster differently`, `create 4
subnets`, with anything deleted or replaced first), and lists the steps. The
second plans again, applies exactly that plan for each target whose plan
succeeded, then connects kubectl and, with `runtime.opensandbox`, installs
OpenSandbox. Apply's plan says which of these follow a deploy (`After each
deploy, apply connects kubectl and installs OpenSandbox.`), and says
nothing of them when no target gets a cluster.

The files are generated output, not something to edit or commit: they go to
the setup folder's cache, `~/.differently/cache/<folder>/rendered/<target>/`,
where `<folder>` is the setup folder's name and a hash of its path, so two
checkouts never share one (`DIFFERENTLY_HOME` moves the folder). Render
prints the exact path. `differently cloud render` writes the same files
without deploying them and prints the commands for each, if you prefer to
run them yourself once the state bucket exists:

```bash
differently cloud render
tofu -chdir=$HOME/.differently/cache/PROJECT/rendered/azure init -backend-config=backend.hcl
tofu -chdir=$HOME/.differently/cache/PROJECT/rendered/azure apply -var differently_tool=tofu
differently cloud apply --yes            # connects kubectl; installs OpenSandbox with runtime.opensandbox
```

| Cloud | Files | What they hold | State |
| --- | --- | --- | --- |
| Google Cloud | `main.tf`, `backend.hcl` | `hashicorp/google` resources: a network and subnet (none with an [existing network](#an-existing-network)), the nodes' service account, the GKE cluster and its node pool | a Cloud Storage bucket |
| Azure | `main.tf`, `backend.hcl` | `hashicorp/azurerm` resources: a virtual network with a subnet for nodes and one for private endpoints (none with an existing network), the private DNS zones of managed MySQL and of storage accounts linked to it, the cluster's identity and its role on the network (on the node subnet in an existing one), the AKS cluster | a blob in a storage account in the target's resource group |
| AWS | `main.tf`, `backend.hcl` | the `terraform-aws-modules` VPC (not with an existing network), EKS and Pod Identity modules | an S3 bucket |

### State, sign-in and what runs

- **The tool.** `tofu` or `terraform`, 1.11.1 or later, installed by you like
  `helm` and the cloud CLIs. With both installed Differently runs `tofu`;
  `DIFFERENTLY_TERRAFORM=terraform` or `differently tools use terraform`
  chooses the other. Differently downloads
  and ships neither.
- **One tool per state.** The configuration records which tool wrote the
  state (the `differently_tool` output). The other tool is refused, because
  the two no longer share a state format.
- **The state.** One object in a private bucket per target. On AWS and
  Google Cloud the bucket is named
  `differently-INSTALLATION-TARGET-ACCOUNT-state`: on AWS the object is
  `cluster/cluster.tfstate`, locked with a lock object beside it
  (`use_lockfile`; no DynamoDB table); on Google Cloud
  `cluster/cluster/default.tfstate`, which the Cloud Storage backend locks
  itself. On Azure it is the blob `cluster/cluster.tfstate` in the container
  `tfstate` of a storage account in the target's resource group, named `dfy`
  and a hash of the installation, target and subscription (storage account
  names are 24 letters and digits), locked by the blob's lease. The first
  `apply --yes` creates the bucket with the cloud's CLI: versioned, public
  access blocked, encrypted by the cloud's default, and labelled for the
  installation. On Azure the storage account has account keys turned off,
  the tool reads it through your Entra sign-in, and you are given
  `Storage Blob Data Contributor` on it; that role can take a minute or two
  to apply, and apply says to run again if the first read is refused. `cloud diff`, and apply without `--yes`, create nothing: when
  the bucket is missing they plan against an empty state in a copy of the
  files, and say that the bucket comes first. A stack's needs keep their
  state in the same bucket under `stacks/`.
- **Credentials on AWS.** The tool and the aws CLI use your signed-in
  session, or the target's `profile` (as `AWS_PROFILE`, never written into a
  file); in a pipeline, the credentials in the environment. The provider
  block names the account (`allowed_account_ids`), so a session for another
  account creates nothing.
- **Credentials on Google Cloud.** The tool gets a short-lived access token
  from your `gcloud` sign-in (`gcloud auth print-access-token`, for the
  target's `identity` when it names one), passed in the tool's environment
  and never written to a file or printed, so `gcloud auth login` is enough
  and no application-default login is needed. When the environment already
  holds Google credentials (`GOOGLE_APPLICATION_CREDENTIALS`,
  `GOOGLE_CREDENTIALS` or `GOOGLE_OAUTH_ACCESS_TOKEN`, as in a pipeline),
  those are used instead. The provider block names the project and bills
  API calls to it. A token lasts about an hour, longer than a cluster takes
  to create.
- **APIs on Google Cloud.** Before the first plan with `--yes`, apply turns
  on the Kubernetes Engine, Compute Engine, IAM and Cloud Resource Manager
  APIs with `gcloud services enable`; diff lists that step. They stay on
  when the cluster is removed.
- **Credentials on Azure.** The tool reads your `az login` session itself,
  for the target's subscription (`ARM_SUBSCRIPTION_ID`) and, when the target
  names a `tenant`, that Entra tenant (`ARM_TENANT_ID`, and `tenant_id` in
  the provider and the backend); in a pipeline, the
  `ARM_*` credentials in the environment. Apply gives the signed-in
  identity, a person or a pipeline's service principal, `Storage Blob Data
  Contributor` on the storage account. A service principal that may not
  read its own directory entry gets no role assignment: give it that role
  on the storage account, or on the resource group, yourself. A new role
  can take several minutes to apply, so the state's container is created
  through the management API, which needs no such role, and the first read
  of a new state is tried again for up to four minutes.
- **Resource providers on Azure.** Before the first plan with `--yes`, apply
  registers `Microsoft.ContainerService`, `Microsoft.Network`,
  `Microsoft.Compute`, `Microsoft.ManagedIdentity`, `Microsoft.Storage`
  and `Microsoft.App` with `az provider register --wait`; diff lists that
  step. `Microsoft.App` is for the `container-apps` subnet, which is
  delegated to it. A cluster made before its network had that subnet gains
  it at the next apply: diff says so, with the one registration, and
  nothing else changes. The generated provider block registers none
  itself.
- **Apply runs the plan it showed.** With `--yes`, apply plans, prints the
  plan in plain words, and applies that saved plan; the tool refuses it if
  the state changed in between. An interrupt lets the tool finish and write
  its state.
- **Node count on AWS.** The EKS module leaves a node group's running size alone
  after it is created, and EKS refuses a new minimum above the running size,
  so when `cluster.nodes.count` changes, apply first resizes the group with
  `aws eks update-nodegroup-config` and then applies the plan.

The identity that runs apply needs to create EKS clusters, VPC resources,
IAM roles and policies and an S3 bucket in the account. It becomes the
cluster's administrator (`enable_cluster_creator_admin_permissions`), which
is what `aws eks update-kubeconfig` then uses. The VPC has one NAT gateway,
which AWS bills by the hour like the nodes and the cluster itself.
The configuration pins `terraform-aws-modules/vpc` 6.9.0, `eks` 21.30.2 and
`eks-pod-identity` 2.12.0, and `hashicorp/aws ~> 6.59`. The cache holds no
committed `.terraform.lock.hcl`, so the provider build is the newest within
that constraint on each machine; render with `--dir` into your repository
and commit the lock file to pin it.

On Google Cloud the identity needs to create networks, service accounts,
project IAM bindings (for the nodes' account, `roles/container.defaultNodeServiceAccount`),
GKE clusters and a Cloud Storage bucket, and to enable APIs: the project's
Owner, or Kubernetes Engine Admin, Compute Network Admin, Service Account
Admin, Project IAM Admin, Service Usage Admin and Storage Admin together.
These role choices follow Google's documentation and have not been exercised
by a run. The configuration uses `hashicorp/google ~> 8.0` and no module.
The cluster is created with a default node pool that is removed at once
(`remove_default_node_pool`), which the provider marks deprecated and every
GKE version accepts; `tofu validate` prints that warning.

On Azure the identity needs to create a resource group, a storage account,
a virtual network, a managed identity and an AKS cluster, and to assign
roles (the cluster's identity gets `Network Contributor` on its network, and
you get the blob role on the state): Owner on the subscription or on an
existing resource group, or Contributor with Role Based Access Control
Administrator. These role choices follow Microsoft's documentation and have
not been exercised by a run. The configuration uses `hashicorp/azurerm ~>
5.0` and no module. The cluster configuration and a stack's needs are
separate configurations with separate states, because they need different
major versions of the provider.

Each file describes the cluster `apply` would create on that target: the
same name, location, machine type, node count, network dataplane and
ownership labels. After the file is applied, `differently cloud diff`
reports the cluster as present with no drift, and `differently cloud apply`
has only the kubectl context and OpenSandbox left to do. The OpenSandbox
runtime and the control plane stay with Helm, which the [GitHub Actions
kit](../../deploy/github-actions/README.md) already runs.

| | Google Cloud | Azure | AWS |
| --- | --- | --- | --- |
| Resources | A VPC network named for the cluster with one subnet (`10.42.0.0/20`, pods `10.44.0.0/14`, services `10.43.0.0/20`); a service account for the nodes with `roles/container.defaultNodeServiceAccount`; a GKE cluster with no default node pool; a node pool named `differently` | A virtual network (`10.224.0.0/12`) with a `nodes` subnet and a `private-endpoints` subnet; the private DNS zones `privatelink.mysql.database.azure.com` and `privatelink.blob.core.windows.net`, linked to that network (a resource group holds one zone of a name, so the cluster owns them and every stack's managed MySQL and bucket uses them); a user-assigned identity with `Network Contributor` on that network; an AKS cluster with a `nodepool1` system pool, fixed node provisioning (no auto-provisioning) and the `stable` automatic upgrade channel, so Azure keeps its Kubernetes version supported. The resource group is not in the configuration || A VPC (`10.42.0.0/16`) with two public and two private subnets in two zones, an internet gateway and one NAT gateway; cluster and node IAM roles; the EKS cluster and its OIDC provider; the VPC CNI, Pod Identity agent, CoreDNS, kube-proxy and EBS CSI driver add-ons, with the driver's StorageClass `ebs-csi-default-sc` as the cluster's default; Pod Identity roles for the EBS CSI driver and for the AWS Load Balancer Controller (the controller itself is not installed); a managed node group in the private subnets |
| Cluster settings | VPC-native, regular channel, Dataplane V2, Workload Identity, nodes as their own service account with the `cloud-platform` scope, Workload Identity metadata on nodes | Azure CNI overlay, Cilium dataplane and network policy, OIDC issuer and workload identity, its own identity, no SSH key | public and private API endpoint, API and ConfigMap access entries, VPC CNI network policy, Amazon Linux 2023 nodes at a fixed size |
| Outputs | `cluster_id`, `connect` (the `gcloud container clusters get-credentials` command), `cluster` (name, id, endpoint, location, workload pool) and `network` (the network, subnet and region, which a stack's database or cache joins) | `cluster_id`, `connect` (the `az aks get-credentials` command), `cluster` (name, id, resource group, OIDC issuer) and `network` (the network and its two subnets; a stack's database or cache puts its private endpoint in `private-endpoints`; `private_dns_zones` gives the linked zones' IDs by zone name) | `cluster_id`, `connect` (the `aws eks update-kubeconfig` command), `cluster` (name, ARN, endpoint, OIDC provider) and `network` (the VPC, its private subnets and the nodes' security groups, which a stack's database or cache joins; without a cluster the VPC and its private and public subnets, and a stack's own security group on ECS takes the nodes' place) |
| Removing it | [`differently cloud destroy`](#destroy-a-target). Differently always renders `deletion_protection = true` on the cluster, a field of Terraform's own: destroy turns it off in the state first | [`differently cloud destroy`](#destroy-a-target); the resource group is left. For a dedicated group, `az group delete` removes everything, the state included | [`differently cloud destroy`](#destroy-a-target) |

### Determinism and ownership

Teams that want the generated files reviewed too can render into the
repository with `--dir`; rendered copies of the example file are in
[examples/infrastructure/infra](../../examples/infrastructure/infra/).

**Render is deterministic.** The same file renders the same bytes: HCL in
`tofu fmt` style, with fixed resource addresses
(`google_container_cluster.cluster`). When the files are committed, check them in CI:

```bash
differently cloud render --dir infra --check   # fails when infra/ is out of date
```

**Render owns only the files it generated** (`main.tf` and `backend.hcl`,
each marked as generated). Put extra outputs or other `.tf` files beside
them; render never reads, changes or deletes them, and it refuses to
overwrite a file of that name it did not write. When a target leaves the
file, render reports its files as stale and leaves them, because what they
created may still exist: remove that first, then delete the files. Use
`--dir` for another directory and `--target NAME` for one target. The cache
holds no committed `.terraform.lock.hcl`; when you commit the files, commit
the lock file of the tool you use with them, since one lock file does not
serve both tools.

**The files own what they create.** Applying them again updates resources
to match, which `apply --add-only` never does. Review the plan.

## Destroy a target

`differently cloud destroy TARGET` undoes what `cloud apply` made for one
target, in one reviewed step, as `differently remove` takes a stack away:

```bash
differently cloud destroy aws
differently cloud destroy aws --review VALUE
```

Without `--review` it reads every state in the target's state bucket and
prints what it would destroy, with a review value. It changes nothing.
With the value it reads everything again and runs only a plan with the same
value. The value covers each resource every state's plan destroys by its
address, though the plan counts some of them; what the tools said while
the plan was read, such as why a cluster could not be, is printed on
`note:` lines, which it does not cover. `-o json` prints the same plan. In
order, it:

1. on Google Cloud, turns off Terraform's deletion protection on the GKE
   cluster in the state, before anything is destroyed. It is a change to
   the state alone, applied from the target's configuration: when the file
   and the state differ, that would change more, and the plan is refused
   when it is printed. Put the target back as it was applied, or run
   `differently cloud apply`, then destroy again. The destroy that follows
   must be the one reviewed, or it stops;
2. destroys what `differently remove` kept of a stack on ECS (its volume, its
   logs, its security group and certificates, and its backup vault after
   every recovery point in it, which AWS refuses to delete the vault
   with), and what the target's stacks shared once none is left (the
   health job, the Container Apps environment), each from its own state
   with a configuration that declares only the provider;
3. deletes, on the cluster, what makes things on the cloud that no state holds and
   that a cluster deleted under them leaves behind, still billed: it sets
   every volume to reclaim policy `Delete`, deletes the namespaces that
   hold the claims of volumes or LoadBalancer Services (the ingress
   controller's and the stacks' namespaces) with everything in them, and
   waits until each volume is gone. The cloud then deletes the disks and
   the load balancers with their forwarding rules itself. The plan lists
   each volume as data lost; a volume bound to no claim is never released,
   so the plan names it on a `kept:` line instead. Before it plans this,
   it checks that the target's kubectl context points at the cluster the
   cloud describes, its server being the cluster's endpoint: EKS and AKS
   contexts carry only the cluster's and the target's names, which another
   setup in another account can share, so a context that points elsewhere
   is refused and nothing on that cluster is read or deleted. As each
   command finishes the run says what went: `namespace
   differently-ingress deleted; its load balancer is gone (service
   differently-ingress/traefik)`, `persistentvolume pvc-1 is gone, and the
   cloud deleted its disk`. A namespace is gone only once everything in it
   is, and a Service's finalizer holds it until the cloud has deleted its
   load balancer;
4. destroys the cluster, the network and everything else in the target's state,
   with the installed OpenTofu or Terraform;
5. takes the target's kubectl context out of the kubeconfig, since it
   points at nothing once the cluster is gone (`kubectl config
   delete-context`), with its cluster and user entries when no other
   context uses them, and unsets the current context when it was this
   one. Only a context checked to point at the target's cluster is taken
   out; no other is changed;
6. deletes the state bucket with every version of every state in it, or on Azure
   the state's storage account. `--keep-state-bucket` keeps it, with its
   emptied states, and the plan says so on a `kept:` line.

A reviewed run prints its steps, `the plan is the one reviewed` once it
has read everything again, and what each step took away. What OpenTofu or
Terraform says as it plans and applies, its inits and warnings included,
is not repeated: it is printed for the step that fails, with the error,
and as it runs with `--verbose`. The plan without `--review` shows it as
it is read.

When a step fails it stops before the cluster is destroyed, and the next
`differently cloud destroy` plans only what is left, with its own review
value.

When the tool cannot save a state half way, as when a sign-in expires, the
error says what to run before anything else, filled in: `tofu -chdir=DIR
force-unlock ID` when the run left the state locked, then `tofu -chdir=DIR
state push errored.tfstate`.

It refuses, and destroys nothing, only while something of a stack is
deployed on the target: a stack of the setup file whose Helm release or
container service deployment is there, a stack's needs or updater identity
state that still holds resources, or a stack's state that still runs a
service, a job, an app or a load balancer. It names the stack and says to
run `differently remove` first. A stack that is still in the setup file
with nothing of it deployed does not stop it. It also refuses a state in the bucket that it does not know,
and a cluster it cannot read through the target's kubectl context, or
whose context points at another cluster, since what that cluster made
would outlive it: connect kubectl with `differently cloud connect`, or,
for a cluster that cannot be reached at all, pass
`--skip-cluster-cleanup`, and the plan says what may be left. Deleting
what the whole cluster made is a cluster admin's step: when Kubernetes
refuses the context, the plan says so, and that the command runs again
from a cluster admin's context.
The plan lists as data lost what `remove` kept on ECS. It keeps the
existing network a target names, the Azure resource group, a cluster the
state does not hold (made by `--add-only`, say), and the kubectl context
when kubectl could not read the kubeconfig (a `note:` line says why).
On Cloud Run and Container Apps what `remove` kept left the state, so it
stays in the account. Tested against a fake tool and fake cloud CLIs. On
2026-12-10 an earlier build destroyed a real GKE target (cluster, node
pool, network, service account, the ingress controller's load balancer
and the state bucket) in 11 minutes and left nothing in the project; the
context step and the quiet run came after it, and have not run on a cloud.

## Install a target from a browser

For people who sign in to Azure through a portal and have no `az`, OpenTofu,
kubectl or Helm on their machine, or who need someone else to approve. The
design, and what AWS and Google Cloud will get, is in
[Install from a browser](../architecture/install-from-a-browser.md).

```bash
differently cloud bootstrap --target azure
```

It prints a **Deploy to Azure** link and one line of setup, and writes the
template and the setup into the setup folder's cache (`--dir` to choose). The
person who approves opens the link (in the target's Entra directory when the
target names a `tenant`), chooses the subscription and region the target
names, pastes the setup, reviews and selects **Create**. They need to assign
roles and create a role definition in the subscription: Owner, or
Contributor with User Access Administrator. Nothing on this machine runs.

The deployment creates, in the target's subscription whatever the portal
form shows:

| What | Settings |
| --- | --- |
| The target's resource group | Tagged `managed-by` and `differently-installation`. An existing group's tags are replaced by these |
| The state account `cloud apply` would use | Versioning on, no shared keys, no public blobs, TLS 1.2, container `tfstate` |
| Identity `CLUSTER-runner` | The rights this release declares in [`deploy/bootstrap/rights.json`](../../deploy/bootstrap/rights.json), which the command prints: Contributor on the resource group; Role Based Access Control Administrator there, conditioned to assign only Network Contributor to service principals other than the runner itself; Storage Blob Data Contributor on the state account; a custom role on the subscription that only registers the resource providers the cluster needs |
| A deployment script | Runs as that identity in the Azure CLI image, for up to two hours, and keeps its log in the portal |

The script checks it is in the target's subscription, downloads the
Differently release the setup names and stops unless its SHA-256 matches the
one in the setup (read from the release's `checksums.txt`, or `--sha256`),
downloads OpenTofu, kubectl and Helm checked against SHA-256 values written
into the template, and runs the release's `differently cloud bootstrap run`.
That reads the rights the approval recorded, and runs `differently cloud
apply --target NAME --yes` only if they cover everything the release
declares. The deployment's outputs are the cluster, the command that
connects kubectl, where the state is and the rights it gave. Deploying it
again runs it again.

**When a later release needs more rights**, the runner stops before it
changes anything: the deployment fails with the rights it lacks, the
Deploy to Azure link to that release's template and the same setup. Whoever
may assign roles opens it, reviews the new role assignments and selects
**Create**. The runner never gives itself a right
([design](../architecture/install-from-a-browser.md#when-a-release-needs-more-rights)).
Azure deploys templates incrementally, so approving again never deletes a
role assignment a newer release dropped; the runner says so, and a person
removes it in **Access control (IAM)**.

**A target without a cluster**, whose stacks run on Container Apps, gets
its own template (`deploy/bootstrap/azure-container-apps.json`), and the
setup also carries the target's stacks. The template creates identity
`differently-TARGET-runner`, which may assign one role, Key Vault Secrets
User, in the resource group, to service principals other than itself; the
recipe assigns it to each stack's identity on its own vault (a custom role in the
resource group with the resource providers of Container Apps and the
Azure recipes, a stack's file share and its backups without deleting a
storage account, though it may change the state account's settings and
read its keys, and reading and writing locks but never deleting one, so
it can protect a need and never unprotect it; Key Vault Secrets Officer
there; Role Based Access Control Administrator there, conditioned to Key
Vault Secrets User for service principals other than itself; Storage Blob
Data Contributor on the state account; and the providers'
registration), a
Container Apps job that runs as it, and a Log Analytics workspace that
keeps the job's log. The deployment script checks the approval, starts the
job and waits; the job runs `differently cloud apply` for the target's
network and state, then `differently apply` for its stacks. A stack is
carried only when the runner needs nothing beside its entry: an `oci://`
chart with a version, exact or a range, and no files, secrets, registry
credentials or egress rules, and no updater in a cluster (`updates.auto`
with the default runner); and the target's `network`, when it names one,
must be in
the target's resource group, where the runner's rights end. The command
decides as `cloud apply` does: a target gets the cluster's link when
[a rule](../stacks/platforms.md#what-the-customer-writes) gives it a
cluster or it has one already, and this link otherwise
([design](../architecture/install-from-a-browser.md#a-target-without-a-cluster)).

The state is the same object `cloud apply` writes, so a machine with rights
can take over: `differently cloud diff` reads the cluster as if it had
applied it. The release is this CLI's own (`--release` names another); a
development build must name one. The template is read from the release's tag,
so releases up to v0.1.0-rc.6 have none.

The install wizard shows the same link as **Create CLUSTER from the Azure
portal** for each Azure target of the setup file whose cluster it does not
find, with or without `az`.

## Where it fits

| File | Owns | Commands |
| --- | --- | --- |
| `differently.yaml`: `installation`, `cluster`, `runtime`, `targets` | Clusters, nodes, the OpenSandbox runtime, the ingress and certificate issuer, ownership labels | `differently cloud diff` and `apply` (through the installed OpenTofu or Terraform, or `--add-only` with the cloud CLIs directly), or `differently cloud render` and the tool yourself |
| Helm values and overrides | The control plane on a cluster, the `opensandbox` and `providers.*` pools | `helm upgrade --install`, the [GitHub Actions kit](../../deploy/github-actions/README.md), or the [install wizard](install-wizard.md)'s export |
| [`differently.yaml`](setup-file.md): the rest | Other pools, the global policy, templates, organizations, projects, quotas | `differently diff` and `apply` |
| `~/.differently/cache/<folder>/rendered/` | Nothing of its own: rendered files, written again on every render | `differently cloud render`, `differently cloud apply` |

[Which file owns what](setup-file.md#which-file-owns-what) has the details,
including the global policy, which a stored one takes over from Helm.

`differently.yaml` version 2 holds this file's cluster, runtime and targets
next to pools and templates, so one version-controlled [setup file](installation.md)
describes the whole installation; `differently init` writes it.

`differently cloud inventory --export` writes what exists, found by the same
labels, and `--compare` reports drift against a saved copy.

## What it does not cover yet

- On-premises and VM layouts such as [Azure VMs](../deploy/azure-vms.md),
  [Google Cloud VMs](../deploy/gcp-vms.md) and [AWS VMs](../deploy/aws-vms.md).
- Arm node groups on AWS: the node group's image is x86_64.
- KVM node pools for Fast Sandbox microVMs.
- Managed databases, registries and secret stores. The default control plane
  uses SQLite on a persistent volume and needs none of them.
- An automatic redirect from HTTP to HTTPS and
  certificates for a name that does not resolve publicly (the DNS challenge).
- Destroying a cluster alone and keeping the target's network:
  [`cloud destroy`](#destroy-a-target) takes the whole target. Use the
  tool's `destroy -target` in the rendered folder, as the table above says.
- In an [existing network](#an-existing-network), what the checks cannot
  see: whether another cluster already uses a Google Cloud Service range;
  whether an Azure virtual network is already linked to a private DNS zone
  named `privatelink.mysql.database.azure.com` (a hub's, say), which refuses
  the cluster's own link; whether the person applying may assign roles on an
  Azure node subnet, which the cluster identity's role needs; and routes that
  lead somewhere with no way out. IPv6 and dual-stack subnets are not
  handled. On AWS, a VPC whose private subnets reach the internet only
  through VPC endpoints passes, but OpenSandbox's and the ingress
  controller's images come from public registries and need a mirror.
- Importing a cluster made another way (by hand, by `--add-only`, or by an
  earlier release's ARM template or Infrastructure Manager deployment) into
  the state: apply refuses it as made elsewhere.
- On a [target without a cluster](#a-target-without-a-cluster): an Azure
  cluster made with `apply --add-only` gets no Container Apps subnet for a
  stack that names `runsOn: container-apps`, because apply does not manage
  its network; the stack runs on the cluster. The checks cannot see whether an existing
  listener's certificate covers the stacks' names, whether an existing
  environment has room for more apps, or whether a Google Cloud subnetwork
  has addresses free for Cloud Run's instances.

## Verification

| Check | Result |
| --- | --- |
| Plans and idempotence (`--add-only`) | Tests against a stateful fake of `gcloud`, `az`, `kubectl` and `helm`: two missing clusters planned and created with the same shape and labels, then a second diff empty and a second apply running nothing. |
| Existing clusters | Tests: a regional GKE cluster matched per-zone counts; a cluster labelled for another installation was left alone and a conflicting `managed-by` label kept; an AKS cluster with another size and count reported as drift, labels merged, kubectl connected and OpenSandbox installed, and no resize, scale, group create or delete command ran. |
| Unreadable targets | Tests: a permission error reported with nothing applied; an unregistered AKS subscription planned with the registration first. |
| Diff | Tests: `cloud diff` lists what apply would run (and the create commands with `--add-only`) and changes nothing: it writes the generated files into the cache and runs the tool's plan, and creates no state bucket, resource group, API or provider registration. |
| `differently.yaml` version 2 | Tests: the clusters read from version 2 match the older file's, targets sorted by name; one file and the folder layout (`targets/<name>.yaml`) render byte-for-byte the same files, headed `from differently.yaml`; an older `infrastructure.yaml` loads with a note naming `differently config migrate`, and an older setup file is refused as holding no clusters; an error names `targets.<name>`; the commands pick a version 2 `differently.yaml` over `infrastructure.yaml`. |
| The cache | Tests: render writes to `~/.differently/cache/<folder>/rendered` by default (`DIFFERENTLY_HOME` moves it), one folder per setup folder named as `manifest.CacheDir` names it, so two checkouts never share one; nothing is written next to the source file. |
| Apply (the default) | Tests against the same fakes and a fake Terraform tool: for each cloud, apply prepares the cloud (APIs, resource providers), creates the state, applies the saved plan once, then connects kubectl and installs OpenSandbox; a second diff is empty and a second apply runs nothing; no plain create command ran. A new node count in the file is one change in the plan. Left alone: another installation's cluster, and a cluster that is not in the target's state. |
| Targets without a cluster | Tests against fakes of the cloud CLIs and the Terraform tool, with fake container services standing in as built: for each cloud, diff and apply give a target with no stack its network and state bucket and no cluster, apply runs once and connects no kubectl, a second apply does nothing, and `--add-only` is refused; a target whose cluster exists keeps it with nothing applied, a plan that would remove one (a renamed `cluster.name`) is refused, and a target the cloud cannot read stays on its cluster; render places targets reading no cloud and refuses a cluster's field on a target without one; each container service's network check and each existing piece, broken alone, refuses the target and runs only reads. On 2026-12-07 the rendered example (`examples/infrastructure/without-a-cluster/infra`) passed `tofu fmt -check`, `init -backend=false` and `validate` on OpenTofu (`make infra-validate`). Not run against any real account. |
| Real clouds, read only | On 2026-12-02 `differently cloud diff --add-only`'s reading of the clouds was run against a real Azure subscription and reported a missing cluster with its create sequence, and reported an expired Google Cloud sign-in in the wizard's words. That was before clusters moved to Terraform. |
| Rendered files | Tests: the committed example files match what the example renders; rendering is byte-for-byte repeatable; a cluster read back from each rendered file (zonal and regional GKE, AKS in its own group with its own machine type) is present with no drift and no label change, leaving only kubectl and OpenSandbox for apply; `--check` finds missing, hand-edited and stale files; render keeps the operator's files, never deletes a stale file and refuses to overwrite a `main.tf` it did not write. |
| The files against the providers | On 2026-12-02 the example files for all three clouds passed `tofu fmt -check`, and `init -backend=false` with `validate`, on OpenTofu 1.13.11 and Terraform 1.17.3, against `hashicorp/google` 8.x, `hashicorp/azurerm` 5.x and `hashicorp/aws` 6.x. CI runs the OpenTofu check (`make infra-validate`). |
| Azure | **Unverified on a real cloud.** Tests against a fake `az` and a fake Terraform tool, as for AWS: the AKS cluster the files describe is present with no drift once applied; diff and apply without `--yes` show the plan and create nothing, not the resource group, the storage account or a provider registration; with `--yes` apply registers the providers, creates the group only when it is missing, creates the storage account with keys off and the blob role for the person, and applies the saved plan once; an existing group keeps its tags; a pipeline's service principal gets the blob role as a service principal, or none when it cannot read its directory entry; the container is created through the management API; a first read refused while the role applies is tried again. An earlier release's ARM template passed `az deployment sub validate` and what-if against a real subscription; the Terraform configuration that replaced it has not been planned against one. |
| AWS | **Unverified on a real cloud.** Tests against a fake `aws` and a fake Terraform tool (`internal/tfrun` runs fake `tofu`, `terraform` and `aws` programs; the command tests use an in-process fake that reads the rendered `main.tf`): the EKS cluster the files describe (instance type, node count, tags, region) is present with no drift once applied; diff and apply without `--yes` show the plan in plain words and create nothing, not even the state bucket; with `--yes` apply creates the bucket, applies the saved plan once, connects kubectl as `differently-aws` and installs OpenSandbox, and a second apply plans and applies nothing; a new node count resizes the group with the aws CLI before the plan is applied; on a present cluster the tags are merged with `aws eks tag-resource`. Refused: another installation's cluster, a cluster that is not `ACTIVE`, a cluster that is not in the state, a locked state, a state the other tool wrote, a state bucket this sign-in may not use, a signed-in account that differs, no tool or one older than 1.11.1, `--add-only` for a missing cluster; invalid accounts, regions, profiles, Azure or Google fields on an AWS target, and two targets naming one cluster are file errors. On 2026-12-02 the rendered example passed `init -backend=false` and `validate` with both OpenTofu 1.13.11 and Terraform 1.17.3 (`hashicorp/aws` within `~> 6.59`), in separate folders; CI runs the OpenTofu check (`make infra-validate`). Not run: `plan` or `apply` against a real account, the S3 backend, the state bucket's creation, the node group resize. |
| Google Cloud | **Run once on a real project**, on 2026-12-04 ([the run](../stacks/verification.md#run-on-google-cloud-december-4-2026)): `cloud apply` created the network, the node service account, a GKE cluster of two `e2-standard-4` nodes and OpenSandbox 1.2.0, and a second run added `runtime.ingress` and changed nothing else. A target without a cluster has not run there. Tests against a fake `gcloud` and a fake Terraform tool, as for AWS: the GKE cluster the files describe (zonal and regional, machine type, node count, labels) is present with no drift once applied; diff and apply without `--yes` show the plan in plain words and create nothing, not even the state bucket or an enabled API; with `--yes` apply enables the APIs, creates the bucket, applies the saved plan once, connects kubectl and installs OpenSandbox, and a second apply changes nothing; the access token reaches only the tool's environment and no output. On 2026-12-02 the rendered files passed `init -backend=false` and `validate` with OpenTofu 1.13.11 and Terraform 1.17.3 against `hashicorp/google` 8.x, with the one deprecation warning named above. |
| Ingress and certificates, local | On 2026-12-02 `make ingress-check` (`test/ingress/check.sh`) passed on a kind cluster (Kubernetes 1.37): `differently cloud ingress --node-ports --certificates self-signed` listed its steps and changed nothing, then with `--yes` installed Traefik, cert-manager and the issuer, and a second run found them and listed no step. A minimal chart given only the class, the issuer annotation, a host and a TLS Secret name was then reached through the ingress over HTTP and over HTTPS, serving the certificate cert-manager issued for the host. Tests against the fakes: both clouds' clusters get the same class and issuer with only the load balancer annotations differing, diff then reports the address, and a changed `certificates`, a failed release and a release at another chart version are each a step again. |
| Ingress and certificates, real clouds | Run on GKE on 2026-12-04 ([the run](../stacks/verification.md#run-on-google-cloud-december-4-2026)): Traefik 43.0.0, cert-manager v1.21.3 and the ClusterIssuer `differently`, with Let's Encrypt certificates issued for `sslip.io` names of the load balancer's address. Not run on AKS or EKS: the AWS and Azure Service annotations are untested. |
| Existing networks | Tests against fakes of `aws ec2`, `gcloud compute` and `az network` that describe each cloud's network: the setup file's fields load with file:line errors in one file and in the folder layout, and an older `infrastructure.yaml` takes the same block; the rendered files for all three clouds create no network and name the file's IDs (the GKE paths in the host project, the AKS subnet IDs in the network's resource group, the role on the node subnet); a cluster read back from them is present with no drift, and one in another network is drift that creates nothing; `--add-only` creates GKE and AKS clusters with the network's flags and finds them in it afterwards; each requirement in the table above, broken alone, refuses the target with its fix and deploys nothing; an unreadable IAM policy and missing firewall rights are notes; the checks run only reads; stack needs take the file's subnets. On 2026-12-07 the rendered example (`examples/infrastructure/existing-network/infra`) passed `tofu fmt -check`, `init -backend=false` and `validate` on OpenTofu (`make infra-validate`). Not run against any real account: nothing was read from or created in a real VPC, network or virtual network. |
| Install from a browser (Azure) | Tests: the committed template is what the CLI generates; it takes one `setup` parameter and deploys every resource into the subscription and resource group the setup names; the runner identity's roles are Contributor and the conditioned role administrator on the resource group, the blob role on the state account and the providers-only custom role, and never Owner or User Access Administrator; the condition allows only Network Contributor to service principals. The runner script ran against fake `az` and `curl` with the real `tar` and `sha256sum`: it ran `cloud apply` with the setup, and stopped before running anything on a changed digest or in another subscription. The setup is read back by the same loader as `cloud apply`'s. **Not run against Azure**: no template validation, what-if or deployment in a real subscription. |
| Real clouds, apply | Google Cloud only, once, on 2026-12-04 (the row above). Not run on AWS or Azure, and not for a target without a cluster on any cloud: it creates billable resources. `--add-only`'s commands are the install wizard's, whose create step has not run against a real cloud ([verification](install-wizard.md#verification)). |

## Estimate the monthly cost

Run `differently cloud estimate -f differently.yaml` to price every target as
`differently cloud apply` places it. Each target says whether it gets a cluster
and which rule decides
([what the customer writes](../stacks/platforms.md#what-the-customer-writes)).
Use `--target NAME` for one target or `-o json` for the numbers and assumptions.

- A target that gets a cluster is priced for its nodes and cluster management,
  from the machine type and node count in the file. A regional GKE plan counts
  the nodes in all three default zones. The default AKS plan uses the Free
  control plane tier.
- A target that gets no cluster, because its stacks all run on its cloud's
  container service, is priced for what it gets instead. On AWS that is the
  NAT gateway of the network Differently creates for it; a network the target
  names is yours and adds nothing.
- A stack on a container service, on either kind of target, adds its services
  and the load balancer its public address creates: Fargate tasks and an
  Application Load Balancer on ECS, Cloud Run services and the load balancer's
  forwarding rules on Cloud Run, and container apps on Container Apps, whose
  own ingress adds nothing.

The estimate reads no cloud and needs no sign-in. Like `differently cloud
render`, it does not see a cluster that already exists, which `cloud apply`
keeps. A stack's services are sized from its chart as Helm renders it, pulled
first as `differently diff` pulls it. Where that cannot be done (no `helm`, a
chart that cannot be read, a stack entry with a problem), the services are
named as unpriced and the total is a subtotal. The stacks' managed needs are
not counted here.

A project's **Costs** tab in the local console uses the same reference prices
and shows each component's share
([read a project](cloud-environments.md#read-a-project)). Cluster workloads
share the node cost. The built-in MySQL container adds an estimated 10 GiB disk.
Managed MySQL and Redis estimates use the provider class selected by the
recipe, storage for the database and a second server for high availability. A
machine type or service class with no reference rate is named as unpriced, and
the total is then a subtotal. An existing cluster or service adds nothing: its
bill is outside the plan.

Reference prices checked December 4, 2026 assume 730 hours of Linux on-demand
capacity per month. Machines in other regions use the named reference region
as a planning estimate. Kubernetes totals cover nodes and cluster management;
the cluster's boot disks, NAT gateways and load balancers are not counted.
Data transfer, backups, variable I/O, credits, discounts and taxes can change
the bill.

- AWS uses Northern Virginia rates from the [AWS Price List](https://docs.aws.amazon.com/awsaccountbilling/latest/aboutv2/price-changes.html) for EC2, RDS and ElastiCache, plus [EKS standard support](https://aws.amazon.com/eks/pricing/) and [gp3 volume pricing](https://aws.amazon.com/ebs/pricing/). A stack on ECS adds [Fargate](https://aws.amazon.com/fargate/pricing/) (Linux/X86, per vCPU-hour and GB-hour), the [Application Load Balancer](https://aws.amazon.com/elasticloadbalancing/pricing/) hour and the [NAT gateway](https://aws.amazon.com/vpc/pricing/) hour, read on December 7, 2026; their LCUs, processed data and public IPv4 addresses are left out.
- Azure uses East US rates for Linux VMs, MySQL Flexible Server, Azure Managed Redis and Standard SSD from the [Azure Retail Prices API](https://learn.microsoft.com/en-us/rest/api/cost-management/retail-prices/azure-retail-prices) and the [AKS Free tier](https://azure.microsoft.com/en-us/pricing/details/kubernetes-service/).
- Google Cloud uses Iowa rates from [Compute Engine](https://cloud.google.com/products/compute/pricing/general-purpose), [GKE](https://cloud.google.com/kubernetes-engine/pricing), [Cloud SQL](https://cloud.google.com/sql/pricing), [Memorystore for Valkey](https://cloud.google.com/memorystore/valkey/pricing) and [Persistent Disk](https://cloud.google.com/compute/disks-image-pricing). A stack on Cloud Run adds [Cloud Run](https://cloud.google.com/run/pricing) at the instance-based rates (per vCPU-second and GiB-second, Tier 1), since Differently keeps each service's CPU allocated and Cloud Run then bills every instance for its whole life: each service's fewest instances, all month. Its free tier (240,000 vCPU-seconds and 450,000 GiB-seconds a month per billing account) is named with its worth and not subtracted, because other projects on the billing account share it. A public address adds the load balancer's [forwarding rules](https://cloud.google.com/vpc/network-pricing) hour; its processed data is left out. Read on December 7, 2026.
