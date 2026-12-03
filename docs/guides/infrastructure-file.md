# Keep the clusters in a file

[`differently.yaml`](../architecture/configuration.md), the installation's one
version-controlled file, describes the Kubernetes clusters an installation
runs on, at its top level beside the pools, templates and the rest. The
cluster, its nodes and its sandbox runtime are written once. Each target
then says which cloud account and location receives that shape. Only the
targets mention a cloud, so moving to another cloud, or adding one, is a new
target, not a new file.

```bash
differently cloud diff --service-account SA_EMAIL         # what apply would do
differently cloud apply --service-account SA_EMAIL        # print the steps
differently cloud apply --service-account SA_EMAIL --yes  # run them
```

Apply renders each target as its cloud's own deployment file, an ARM
template for Azure, a CloudFormation template for AWS and an Infrastructure
Manager module for Google Cloud, and deploys it with `az`, `aws` and `gcloud`
([below](#deploy-through-each-clouds-deployment-service)). Before any
deploy it shows the cloud's own preview of the change, and it deploys only
with `--yes`. Then it connects kubectl and installs OpenSandbox. You edit
and commit only `differently.yaml`; the rendered files are generated into a
cache, and Differently needs no OpenTofu. `--service-account` is the Google service
account Infrastructure Manager deploys as; Azure and AWS targets need nothing extra.

Diff lists the same steps apply would take (with `--add-only`, the create
commands), and changes and writes nothing. Both commands use the `gcloud`,
`az` and `aws` sign-ins on your machine, the same
ones the [install wizard](install-wizard.md) uses. No Differently server is
needed. Applying the same file again changes nothing, so it can run on
every merge.

`--add-only` creates what is missing with the cloud CLIs directly instead,
the same commands as the wizard's **Create a Kubernetes cluster** and
**Install OpenSandbox** steps, and never changes what exists
([below](#create-directly-with---add-only)).

`differently cloud diff`, `apply` and `render` need v0.1.0-rc.3 or later.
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
  aws:
    cloud: aws
    account: "000000000000"        # 12-digit account ID, quoted
    location: us-east-1            # a region
    # profile: sandbox-admin       # aws CLI profile; default: the active credentials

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
| Cluster | GKE Standard, regular release channel, Dataplane V2 (NetworkPolicy), Workload Identity | AKS, Azure CNI overlay with Cilium (NetworkPolicy), no SSH key | EKS at its default Kubernetes version in a VPC of its own, VPC CNI with network policy, EKS Pod Identity |
| Before creating | Turns on the Kubernetes Engine API | Registers `Microsoft.ContainerService`; creates the resource group only if it does not exist | Checks with `aws sts get-caller-identity` that the CLI is signed in to the target's account |
| Ownership | GKE resource labels | Tags on the cluster, and on the resource group when apply creates it | Tags on the stack and on the cluster, node group and network the template creates |
| kubectl context | `gke_PROJECT_LOCATION_NAME` | the cluster name | `CLUSTER-TARGET`, such as `differently-aws` |
| Node count | per zone: a regional cluster has `count` nodes in each of its zones | total | total, in one managed node group |

## What diff reads and apply does

For each target, diff describes the cluster with `gcloud container clusters
describe`, `az aks show` or `aws eks describe-cluster` and reports one of
three states:

- **missing:** apply deploys the target's rendered file, which creates the
  cluster with the file's shape and labels, then connects kubectl to it and,
  with `runtime.opensandbox`, installs OpenSandbox, and with
  `runtime.ingress`, [the ingress](#ingress-and-certificates).
- **present:** a cluster that differs from the file (its location, machine
  type or node count, listed with `~`) is deployed again, so it changes to
  match. A cluster as the file describes is not deployed again: apply adds
  any ownership labels the cluster lacks (merging, never replacing its other
  labels or tags), connects kubectl when there is no context pointing at the
  cluster's endpoint, installs OpenSandbox when its server is not there, and
  with `runtime.ingress` installs [the ingress](#ingress-and-certificates). A label the cluster already has with another
  value, such as `managed-by=terraform`, is reported and kept. A cluster
  labelled for another `differently-installation` is left alone entirely:
  diff reports it and apply does nothing there.
- **unknown:** the cloud did not answer in a way diff can act on: an
  expired sign-in, missing permission, billing that is off, or a cluster
  still provisioning or in an error state. Diff says which, and apply does
  nothing for that target.

An existing Azure resource group that is not labelled for this installation
may be shared, and deploying the template would replace its tags, so apply
leaves that target alone and says so. Use a dedicated group, or
`--add-only`.

On AWS the stack, named `INSTALLATION-TARGET`, is what apply owns, and apply
leaves a target alone when:

- the stack exists without this installation's `differently-installation` tag;
- the stack failed (`*_FAILED`, `ROLLBACK_COMPLETE`) or is still busy
  (`*_IN_PROGRESS`): apply names the status and what to do;
- the cluster exists but no stack of this target created it, so the
  template could not change it (`--add-only` reports the difference instead);
- the aws CLI is signed in to another account than the target's `account`.

Apply runs the targets in order. When a step fails, the rest of that target
stops and the other targets still run. Apply then reads the clouds again and
prints what is still listed. Run it again to finish: every step can be
repeated. Use `--target NAME` to diff or apply one target, and `-o json` for
the plan as JSON.

Creating a cluster is billed by the cloud until you delete it, and takes
5–15 minutes. `apply` without `--yes` only prints the steps.

### Create directly with `--add-only`

`differently cloud apply --add-only` runs the cloud CLIs' create commands
instead of deploying files, and needs no service account. For a missing
cluster it runs the create sequence (turning on a disabled Kubernetes Engine
API or registering the AKS provider first). **It never resizes, replaces or
deletes anything:** when a present cluster differs from the file, diff lists
the difference and apply leaves the cluster as it is. It uses an existing
Azure resource group as it is and never rewrites its tags, so it suits a
shared group.

`--add-only` cannot create an EKS cluster: an EKS cluster needs a VPC, two
IAM roles and a node group, which only the rendered template creates
together. For a missing AWS cluster, diff and apply with `--add-only` say so
and do nothing; on a present one they add tags, connect kubectl and install
OpenSandbox as on the other clouds.

## Ingress and certificates

An application's chart should not need one values file for each cloud. The
clouds differ in exactly the part a chart is worst at: which ingress class
exists, which annotations the load balancer wants, and where a certificate
comes from. With `runtime.ingress`, apply gives every cluster the same three
things, so a chart is told the same two names everywhere.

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

**What you still do yourself: DNS.** The zone is yours, so Differently does
not write to it. Once the ingress is installed, diff ends each target with
the address:

```text
gcp (gcp my-project): cluster differently present
  Nothing to do.
  Ingress: IngressClass differently, ClusterIssuer differently (letsencrypt). Point each application's host name at 203.0.113.7 with an A record.
```

Point every host name an application answers on at that address: an A record
for an IP address (Google Cloud, Azure), a CNAME for a host name (AWS). A
Let's Encrypt certificate is issued only after the name resolves there,
because Let's Encrypt fetches the challenge over it. `-o json` carries the
same as `targets[].ingress.address`.

Changing `certificates` or `email` is a step in the next diff. Removing
`runtime.ingress` from the file removes nothing from a cluster.

**A cluster Differently did not create** gets the same with its kubectl
context:

```bash
differently cloud ingress --context my-cluster          # what is there, and the steps
differently cloud ingress --context my-cluster --yes    # install
```

`--certificates` and `--email` are the file's two settings. `--node-ports`
is for a local cluster (kind, minikube) that has no cloud load balancer: the
controller then listens on every node's ports 30080 and 30443. A cluster that
already has a controller you want to keep needs none of this: its class and
issuer are named where the application is deployed.

## Deploy through each cloud's deployment service

Apply renders the file and deploys what it rendered. Each target gets a file
in its cloud's native format, deployed by the CLI you already use for that
cloud. **Differently needs no OpenTofu or Terraform**: `az` deploys the
Azure file, `aws` the AWS one and `gcloud` the Google Cloud one.

```bash
differently cloud apply --service-account deployer@PROJECT.iam.gserviceaccount.com
differently cloud apply --service-account deployer@PROJECT.iam.gserviceaccount.com --yes
```

The first command renders the files, shows each cloud's preview of what
deploying them would change, and lists each target's deploy. The second
previews again, deploys each target whose preview succeeded, then connects
kubectl and installs OpenSandbox:

| Cloud | Preview | What you see |
| --- | --- | --- |
| Azure | `az deployment sub what-if` | az's own list of what is created, modified or deleted |
| Google Cloud | an Infrastructure Manager preview (`gcloud infra-manager previews create`, then `export`), deleted afterwards | the resource changes in its Terraform plan, such as `create google_container_cluster.cluster` |
| AWS | a CloudFormation change set (`aws cloudformation create-change-set`, then `describe-change-set`), deleted afterwards, with the empty stack a first preview leaves | each change, such as `Add Cluster (AWS::EKS::Cluster)`, and whether it replaces the resource |

A preview that fails without `--yes` (on Google Cloud, a project where
`config.googleapis.com` is still off) is reported, and the plan kept. With
`--yes`, apply turns that API on, previews again, and does not deploy a
target whose preview fails.

The files are generated output, not something to edit or commit: they go to
the setup folder's cache, `~/.differently/cache/<folder>/rendered/<target>/`,
where `<folder>` is the setup folder's name and a hash of its path, so two
checkouts never share one (`DIFFERENTLY_HOME` moves the folder). Render
prints the exact path. `differently cloud render` writes the same files
without deploying them and prints the command for each, if you prefer to
run them yourself:

```bash
differently cloud render
az deployment sub create --subscription SUB --location eastus \
  --name sandbox-eu-azure \
  --template-file ~/.differently/cache/PROJECT/rendered/azure/azuredeploy.json
gcloud infra-manager deployments apply \
  projects/PROJECT/locations/us-central1/deployments/sandbox-eu-gcp \
  --service-account=projects/PROJECT/serviceAccounts/SA_EMAIL \
  --local-source=~/.differently/cache/PROJECT/rendered/gcp
aws cloudformation deploy --stack-name sandbox-eu-aws --region us-east-1 \
  --capabilities CAPABILITY_IAM --no-fail-on-empty-changeset \
  --tags differently-installation=sandbox-eu managed-by=differently \
  --template-file ~/.differently/cache/PROJECT/rendered/aws/cloudformation.json
differently cloud apply --yes            # connects kubectl, installs OpenSandbox
```

Apply keeps diff's refusals (an unreadable target, a cluster labelled for
another installation) and adds two: a Google target that needs a deploy
needs `--service-account`, and an Azure resource group that exists without
this installation's `differently-installation` label is left alone. AWS
adds the stack checks [above](#what-diff-reads-and-apply-does).

| Cloud | File | Applied with | Preview first with |
| --- | --- | --- | --- |
| Azure | `azuredeploy.json`, an ARM template at subscription scope: the resource group, and the AKS cluster in a nested deployment | `az deployment sub create` | `az deployment sub what-if` (same arguments) |
| Google Cloud | `main.tf`, a Terraform module | `gcloud infra-manager deployments apply`: [Infrastructure Manager](https://docs.cloud.google.com/infrastructure-manager/docs/overview) runs the module in Google Cloud and keeps its state | `gcloud infra-manager previews create` |
| AWS | `cloudformation.json`, a CloudFormation template: the network, roles, cluster and node group | `aws cloudformation deploy`: CloudFormation keeps the stack and its state | a change set |

Google Cloud has no other native declarative format now: Deployment Manager
reached end of support in 2026 and Infrastructure Manager, which runs
Terraform, replaced it. Infrastructure Manager runs the module as a service
account you choose; give it `roles/config.agent`, `roles/container.admin`,
`roles/serviceusage.serviceUsageAdmin` and `roles/iam.serviceAccountUser`
(the nodes run as the project's default compute service account) in the
project, and pass it as `--service-account`. These role choices follow
Google's documentation and have not been exercised by a run. The module needs Terraform 1.5 or later, so it runs on
Infrastructure Manager's default 1.5.7.

The AWS stack creates IAM roles, so it is deployed with
`CAPABILITY_IAM`; the identity that runs apply needs to create
CloudFormation stacks, EKS clusters, VPC resources and IAM roles in the
account. The template gives that identity cluster administrator access
(`BootstrapClusterCreatorAdminPermissions`), which is what
`aws eks update-kubeconfig` then uses. Its VPC has one NAT gateway, which
AWS bills by the hour like the nodes.

Each file describes the cluster `apply` would create on that target: the
same name, location, machine type, node count, network dataplane and
ownership labels. After the file is applied, `differently cloud diff`
reports the cluster as present with no drift, and `differently cloud apply`
has only the kubectl context and OpenSandbox left to do. The OpenSandbox
runtime and the control plane stay with Helm, which the [GitHub Actions
kit](../../deploy/github-actions/README.md) already runs.

| | Google Cloud | Azure | AWS |
| --- | --- | --- | --- |
| Resources | Kubernetes Engine API (left on at destroy), a GKE cluster with no default node pool, a node pool named `default-pool` | The resource group, an AKS cluster with a `nodepool1` system pool and fixed node provisioning (no auto-provisioning) | A VPC (`10.42.0.0/16`) with two public and two private subnets in two zones, an internet gateway and one NAT gateway; cluster and node IAM roles; the EKS cluster and its OIDC provider; the VPC CNI and Pod Identity add-ons; a managed node group named `differently` in the private subnets |
| Cluster settings | regular channel, Dataplane V2, Workload Identity, gcloud's default node scopes, Workload Identity metadata on nodes | Azure CNI overlay, Cilium dataplane and network policy, system-assigned identity, no SSH key | public and private API endpoint, API and ConfigMap access entries, VPC CNI network policy, Amazon Linux 2023 nodes at a fixed size |
| Outputs | `cluster_id`, and `connect`: the `gcloud container clusters get-credentials` command | `clusterId`, and `connect`: the `az aks get-credentials` command | `ClusterArn`, and `Connect`: the `aws eks update-kubeconfig` command |
| Removing it | `deletion_protection = true` in the module: set it to `false` and apply, then delete the deployment (`gcloud infra-manager deployments delete`) | ARM deployments only add and update; delete the dedicated resource group (`az group delete`) | delete the stack (`aws cloudformation delete-stack`), which removes everything it created |

### OpenTofu or Terraform instead

Teams that already run OpenTofu or Terraform can render a module for every
target:

```bash
differently cloud render --format terraform --dir infra
cd infra/azure && tofu init && tofu plan && tofu apply
```

Render these into the repository with `--dir`, or give them a backend: the
cache is disposable, and OpenTofu keeps its state beside the module unless a
backend says otherwise.

The Google Cloud module is the same file in both formats. AWS has no
module yet: render skips an AWS target with `--format terraform` and says
so; use the CloudFormation template. The Azure module
uses `hashicorp/azurerm ~> 5.0` with `subscription_id` from `account` and
your `az` sign-in; the Google module uses `hashicorp/google ~> 8.0` with
Application Default Credentials. Delete with `tofu destroy`; the Azure
provider refuses to delete a group that still holds resources it does not
manage. Commit `.terraform.lock.hcl` from your first `tofu init` to pin the
provider builds.

### Determinism and ownership

Teams that want the generated files reviewed too can render into the
repository with `--dir`; rendered copies of the example file are in
[examples/infrastructure/infra](../../examples/infrastructure/infra/) (native)
and [infra-terraform](../../examples/infrastructure/infra-terraform/).

**Render is deterministic.** The same file renders the same bytes: HCL in
`tofu fmt` style and JSON with sorted keys, with fixed resource addresses
(`google_container_cluster.cluster`) and a fixed nested deployment name
(`differently-cluster`). When the files are committed, check them in CI:

```bash
differently cloud render --dir infra --check   # fails when infra/ is out of date
```

**Render owns only the files it generated** (`main.tf`, `azuredeploy.json`
or `cloudformation.json`, each marked as generated). Put a backend, extra outputs
or parameter files beside them; render never reads, changes or deletes them,
and it refuses to overwrite a file of that name it did not write. When a
target leaves the file or you switch `--format`, render reports the old file
as stale and leaves it, because what it created may still exist: remove that
first, then delete the file. Use `--dir` for another directory and
`--target NAME` for one target. A target on a cloud render has no format for
yet is skipped with a note.

Two things differ from `apply --add-only`, which only ever adds:

- **The files own what they create.** Applying them again updates resources
  to match, as each cloud's tooling always does. Review the what-if, preview
  or plan.
- **An existing Azure resource group** gets the file's tags when the
  template or module is applied. Apply refuses a group not labelled for
  this installation; when you run the files yourself, check first (with
  OpenTofu, import the group:
  `tofu import azurerm_resource_group.group /subscriptions/SUB/resourceGroups/NAME`).
  For a shared group, prefer `differently cloud apply --add-only`, which
  never rewrites a group's tags.

## Where it fits

| File | Owns | Commands |
| --- | --- | --- |
| `differently.yaml`: `installation`, `cluster`, `runtime`, `targets` | Clusters, nodes, the OpenSandbox runtime, the ingress and certificate issuer, ownership labels | `differently cloud diff` and `apply` (through each cloud's deployment service, or `--add-only` with the cloud CLIs directly), or `differently cloud render` and the cloud's own CLI |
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
- An existing VPC on AWS: the template always creates its own.
- An OpenTofu or Terraform module for AWS.
- KVM node pools for Fast Sandbox microVMs.
- Managed databases, registries and secret stores. The default control plane
  uses SQLite on a persistent volume and needs none of them.
- DNS records for the ingress's address, a redirect from HTTP to HTTPS, and
  certificates for a name that does not resolve publicly (the DNS challenge).
- Deleting what `apply` created. Delete the cluster with the cloud's tools;
  for a dedicated Azure resource group, delete the group. Rendered modules
  are removed with the cloud's own tools, as the table above says.

## Verification

| Check | Result |
| --- | --- |
| Plans and idempotence (`--add-only`) | Tests against a stateful fake of `gcloud`, `az`, `kubectl` and `helm`: two missing clusters planned and created with the same shape and labels, then a second diff empty and a second apply running nothing. |
| Existing clusters | Tests: a regional GKE cluster matched per-zone counts; a cluster labelled for another installation was left alone and a conflicting `managed-by` label kept; an AKS cluster with another size and count reported as drift, labels merged, kubectl connected and OpenSandbox installed, and no resize, scale, group create or delete command ran. |
| Unreadable targets | Tests: a permission error reported with nothing applied; an unregistered AKS subscription planned with the registration first. |
| Diff | Tests: `cloud diff` lists the deploy apply would run (and the create commands with `--add-only`), runs no change or preview, and writes no file. |
| `differently.yaml` version 2 | Tests: the clusters read from version 2 match the older file's, targets sorted by name; one file and the folder layout (`targets/<name>.yaml`) render byte-for-byte the same files, headed `from differently.yaml`; an older `infrastructure.yaml` loads with a note naming `differently config migrate`, and an older setup file is refused as holding no clusters; an error names `targets.<name>`; the commands pick a version 2 `differently.yaml` over `infrastructure.yaml`. |
| The cache | Tests: render writes to `~/.differently/cache/<folder>/rendered` by default (`DIFFERENTLY_HOME` moves it), one folder per setup folder named as `manifest.CacheDir` names it, so two checkouts never share one; nothing is written next to the source file. |
| Apply through the deployment services (the default) | Tests against the same fakes, with previews and deploys that create what the rendered files describe: the ARM template deployed with `az deployment sub create`, the module with `gcloud infra-manager deployments apply` after enabling its API, then kubectl and OpenSandbox, and a second diff empty and a second apply deploying nothing; no plain create command ran. A cluster with drift is deployed again; a matching one keeps only the additive steps and needs no service account. Every deploy is previewed first (what-if for Azure; an Infrastructure Manager preview, created without `--deployment` for a new deployment, whose exported plan is summarised): a failed preview is a note without `--yes` and stops that target's deploy with it, after the API is turned on. The real `previews export` file names are not documented; apply reads any JSON plan it writes. Refused: a Google target without or with a malformed `--service-account`, an existing group not labelled for the installation (deployed once it is), another installation's cluster. |
| Real clouds, read only | On 2026-12-02 `differently cloud diff` read a real Azure subscription and reported a missing cluster with its create sequence, and reported an expired Google Cloud sign-in in the wizard's words. The same day `differently cloud apply` without `--yes` rendered the ARM template into the cache and showed `az deployment sub what-if` for it against the real subscription (the resource group and AKS cluster, 2 to create); nothing was deployed. No Infrastructure Manager preview has run. |
| Rendered files | Tests, in both formats: the committed example files match what the example renders; rendering is byte-for-byte repeatable; a cluster read back from each rendered file (zonal and regional GKE, AKS in its own group with its own machine type, from the ARM template and from the module) is present with no drift and no label change, leaving only kubectl and OpenSandbox for apply; `--check` finds missing, hand-edited and stale files, including the old file after a format switch; render keeps the operator's files, never deletes a stale file and refuses to overwrite a `main.tf` or `azuredeploy.json` it did not write. |
| Terraform modules against the providers | On 2026-12-02 with OpenTofu 1.13.11: `tofu fmt -check` and `tofu validate` passed for the example modules and a regional, large variant against `hashicorp/google` 8.12.0 and `hashicorp/azurerm` 5.15.0. CI runs the same check (`make infra-validate`). Not run on Terraform 1.5.7, Infrastructure Manager's default. |
| Real Azure, read only | On 2026-12-02 against a real subscription, for a resource group that did not exist: `az deployment sub validate` on a rendered ARM template returned `Succeeded`, and `az deployment sub what-if` listed exactly two creates, the group and an AKS cluster with the file's shape and tags. `tofu plan` on the `--format terraform` module planned the same two resources. |
| AWS | Tests against a fake `aws`: the EKS cluster read back from the rendered template (instance type, node count, tags, region) is present with no drift; without `--yes`, apply shows a change set and deletes it with the empty stack it made; with `--yes` it deploys with `aws cloudformation deploy`, connects kubectl as `differently-aws` and installs OpenSandbox, and a second apply previews and deploys nothing; on a present cluster the tags are merged with `aws eks tag-resource`. Refused: another installation's stack, a failed or busy stack, a cluster with drift and no stack, a signed-in account that differs, `--add-only` for a missing cluster; invalid accounts, regions, profiles, Azure or Google fields on an AWS target, and two targets naming one cluster are file errors. On 2026-12-02 `cfn-lint` 1.61.0 passed the example template for `us-east-1`, `eu-west-1` and `us-west-2`, informational rules included. Not run: `aws cloudformation validate-template`, a change set or a deploy against a real account (there were no AWS credentials or `aws` CLI). |
| Ingress and certificates, local | On 2026-12-02 `make ingress-check` (`test/ingress/check.sh`) passed on a kind cluster (Kubernetes 1.37): `differently cloud ingress --node-ports --certificates self-signed` listed its steps and changed nothing, then with `--yes` installed Traefik, cert-manager and the issuer, and a second run found them and listed no step. A minimal chart given only the class, the issuer annotation, a host and a TLS Secret name was then reached through the ingress over HTTP and over HTTPS, serving the certificate cert-manager issued for the host. Tests against the fakes: both clouds' clusters get the same class and issuer with only the load balancer annotations differing, diff then reports the address, and a changed `certificates` is a step again. |
| Ingress and certificates, real clouds | Not run on GKE, AKS or EKS: no cloud's load balancer has been given an address through this, the AWS and Azure Service annotations are untested, and no Let's Encrypt certificate has been issued (it needs a public DNS name). |
| Real Google Cloud | Not run: there were no Google Cloud credentials. Infrastructure Manager has not applied or previewed a rendered module. |
| Real clouds, apply | Not run: it creates billable clusters. The commands are the install wizard's, whose create step has also not yet run against a real cloud ([verification](install-wizard.md#verification)). |
