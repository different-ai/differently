# Deploying Differently

## Choose where to run

Start with the first row that meets your need. [Pick what you need](../guides/pick-what-you-need.md)
says what to add later, and when.

| You have | Start with | Time to a first sandbox | Status |
|---|---|---|---|
| A laptop | [Quickstart](../guides/quickstart.md) (`differently-server --dev`, no isolation) | 2 minutes | tested |
| An account at Freestyle or Daytona | [One server and a provider account](one-server.md): one process and one config file, no database and no runtime of your own. Sandboxes run in the provider's cloud | 5 minutes | steps run with a stand-in for Freestyle, 2026-12-21; both adapters ran against live accounts, 2026-10-29 |
| Any Docker host | [One Docker host](docker.md): one Compose file with OpenSandbox and Differently from published images, and no database | 5 minutes | tested in CI |
| One Linux VM: Azure, AWS, Google Cloud or bare metal | [One Linux VM on any cloud](single-vm.md): k3s, OpenSandbox's charts, Differently's chart | 30 minutes | tested on Azure, last on 2026-10-29 |
| A Kubernetes cluster (EKS, GKE, AKS, k3s, RKE2) | [Kubernetes with Helm](kubernetes.md), then the notes for [AWS](aws.md), [Google Cloud](gcp.md), [Azure](azure.md) or [bare metal](bare-metal.md) | about an hour | Helm install tested on k3s, last on 2026-10-29; managed clusters documented. On GKE sandboxes ran on 2026-12-04 and 2026-12-10; the end-to-end suite has not run there. Not run on EKS or AKS |
| No internet access | [Air-gapped](air-gapped.md) | | documented |

Only an installation with several replicas needs a database.

Not sure which row is yours? `differently discover` looks at the cloud tools
already signed in on your machine (`gcloud`, `kubectl`, `helm`, `docker`,
`az`, `aws`), lists what they can reach and says which of these paths are
open to you. It only reads, needs no server and lists the commands it ran
with `--show-commands`. Today it finds GKE clusters in gcloud's current
project, EKS clusters in the AWS CLI's current account and region, kubectl's
contexts, a sandbox runtime on the current context and a local Docker daemon;
it does not list Azure resources yet.

To keep the clusters themselves in your repository, describe them once in
`differently.yaml` with a target per Google Cloud project, Azure
subscription or AWS account and region, and let `differently cloud diff` and
`differently cloud apply` make the clouds match: apply deploys each cloud's
generated Terraform files with the OpenTofu or Terraform you have installed, rendered into
`~/.differently/cache/<folder>/rendered`, then connects kubectl and, with
`runtime.opensandbox`, installs OpenSandbox. It needs `tofu` or `terraform` 1.11.1 or later.
[Keep the clusters in a file](../guides/infrastructure-file.md)

### Check your deployment

Run `differently console` to open the local console in your browser. It uses
the server and key from `differently login`, the CLI flags or your environment.
The summary checks whether the API answers, whether the server can read its
state store, and which pools your key can see. Expand a pool for its
placement state and, with an operator key, its slot use and reported capacity.

Use **Refresh** for another snapshot or **Live activity** to follow sandbox
status. **This machine** runs discovery on demand. **Setup file** compares
your configuration with the server. The local console listens on loopback
until you stop the command. `differently console` opens the same page.

**Cloud resources** finds tagged Azure, AWS and Google Cloud infrastructure using your cloud sign-ins. **Cloud secrets** publishes a value to Key Vault, AWS Secrets Manager or Secret Manager, in the vaults, accounts and projects you select. A fresh machine can also export the server's placement settings. [Cloud environments guide](../guides/cloud-environments.md)

For a script, run `differently console -o json`. The command prints one
snapshot and exits. Check `reachable`, `authenticated`, `store` and any
`problem` or `poolProblem` when interpreting an empty pool list.

### Installation sources

- **Laptop:** the `differently-server` binary, from a release or built
  from source; no chart and no image.
- **Docker host:** an image built from your checkout
  (`differently-server:e2e`), so it runs the code you have, not a release.
- **One Linux VM:** the chart and images published with a
  [release](https://github.com/different-ai/differently/releases): the
  packaged chart `differently-<version>.tgz`, which pulls
  `ghcr.io/different-ai/differently-server:<version>` (no leading `v`).
- **A Kubernetes cluster:** the chart from a checkout
  (`deploy/helm/differently`), which pulls the same published images, named
  by its `appVersion`. The packaged chart works there too
  ([chart versions](kubernetes.md)).

Differently is a self-hosted sandbox orchestration platform, licensed under
Apache-2.0. It does not run sandboxes itself. A deployment has two parts:

- **Control plane, `differently-server`:** a Go service. It serves the HTTP API,
  the built-in dashboard (`/dashboard/`) and Prometheus metrics (`/metrics`) on
  port 8080. One server keeps its state in files or SQLite, with no database
  to run; several replicas share PostgreSQL. It enforces tenancy and quotas, places sandboxes on pools by policy, and keeps
  a tamper-evident audit chain.
- **A sandbox runtime behind each pool.** The default private runtime is an
  [OpenSandbox](https://github.com/opensandbox-group/OpenSandbox) server that
  you install and operate yourself, with its own tooling, and register as a
  pool (`adapter: opensandbox`). OpenSandbox runs the sandboxes with the
  runtime you choose for it: Docker or Kubernetes containers, or Firecracker
  microVMs with Fast Sandbox.

Pools are where sandboxes run:

- **`opensandbox`:** an OpenSandbox server. `trust` must be declared:
  `private` if you operate the server and its runtime, `external` if someone
  else does.
- **Managed providers** (`daytona` and `freestyle`; adapters for others,
  such as `e2b` and `vercel`, are experimental and need a server built with
  `-tags experimental_adapters`, see the
  [provider catalog](../providers/README.md#what-the-server-contains)):
  optional capacity someone else runs. Managed kinds are always `trust=external`, and
  sandboxes are placed on them only when policy allows it.
- **`remote`:** an out-of-process adapter plugin speaking the
  [adapter protocol](../adapters/specification.md). Its trust is the
  operator's declaration (default `private`).

```
             clients, CLI, dashboard
                       |
                       | HTTPS (ingress) / :8080
                       v
  +-----------------------------------------+      +---------------------+
  | differently-server (one pod by default) |----->| SQLite or files     |
  |   API, dashboard, scheduler, audit      |      | (N pods: Postgres)  |
  +-----------------------------------------+      +---------------------+
        |  :80 (OpenSandbox API key,               policy-gated, disabled by default
        |   by reference)                          +------------------------------+
        v                                          | Daytona / Freestyle (HTTPS)  |
  +-----------------------------------------+      +------------------------------+
  | OpenSandbox server (installed by you)   |
  |   runtime: Docker | Kubernetes |        |
  |            Fast Sandbox (KVM nodes)     |
  |   sandboxes, each with OpenSandbox's    |
  |   execd                                 |
  +-----------------------------------------+
```

Installing means: install OpenSandbox with its own Helm chart or manifests
and pick its runtime, then install Differently's chart pointing at it
([kubernetes.md](kubernetes.md)). Only Fast Sandbox needs KVM hosts; the
cloud KVM notes in [aws.md](aws.md), [gcp.md](gcp.md) and [azure.md](azure.md)
are OpenSandbox prerequisites for that runtime.

## Fail-closed defaults

- No external provider is registered. The global policy is `external: never`,
  so a sandbox can only land on a private pool, whatever its classification.
- An `opensandbox` pool without an explicit `trust` is rejected at start-up,
  because Differently cannot tell who operates the server.
- The chart's NetworkPolicy limits server egress to DNS, the database,
  OpenSandbox (port 80 by default) and enabled providers.
- Secrets are never written into the server config. Pools reference
  credentials by environment variable or file, or name a provider key that
  operators stored in Differently, sealed under the chart's secrets key. The
  chart keeps the bootstrap token, the OpenSandbox API key and the secrets
  key in Secrets.
- Differently has no telemetry or phone-home code paths (see [air-gapped.md](air-gapped.md)).

## Guides

| Guide | Use it for |
|---|---|
| [prerequisites.md](prerequisites.md) | Control-plane requirements, the OpenSandbox server, KVM hosts for Fast Sandbox, ports |
| [docker.md](docker.md) | One Docker host: download one Compose file, create its secrets, `docker compose up`, first sandbox |
| [single-vm.md](single-vm.md) | One Linux VM on Azure, AWS, Google Cloud or bare metal: k3s, OpenSandbox and Differently from release artifacts |
| [kubernetes.md](kubernetes.md) | Installing on an existing cluster with Helm, step by step to the first sandbox |
| [aws.md](aws.md) | EKS, with `.metal` or nested-virtualization node groups for Fast Sandbox (Terraform in `deploy/terraform/aws`) |
| [gcp.md](gcp.md) | GKE Standard, with a nested-virtualization node pool for Fast Sandbox |
| [azure.md](azure.md) | AKS, with nested-virtualization-capable sizes for Fast Sandbox (experimental) |
| [azure-vms.md](azure-vms.md) | Two Azure VMs with k3s: Fast Sandbox microVMs, managed Postgres, ACR and Key Vault (verified for OpenWork) |
| [gcp-vms.md](gcp-vms.md) | The Azure VMs layout on two Compute Engine VMs: Fast Sandbox on nested KVM, Cloud SQL, Artifact Registry and Secret Manager (documented, not run) |
| [aws-vms.md](aws-vms.md) | The Azure VMs layout on two EC2 instances: Fast Sandbox on nested virtualization, RDS, ECR and Secrets Manager (documented, not run) |
| [bare-metal.md](bare-metal.md) | k3s, RKE2, Talos, and an OpenSandbox server on a plain Linux host |
| [air-gapped.md](air-gapped.md) | Mirroring images and the chart; running with no external egress |
| [day-2.md](day-2.md) | Upgrade, rollback, migrations, backup and restore, certificates, replacing a backend, moving to another cloud, uninstall |
| [../guides/opensandbox-pools.md](../guides/opensandbox-pools.md) | Configuring an OpenSandbox pool and what it supports |

Deployment artifacts:

| Path | Contents |
|---|---|
| `deploy/helm/differently/` | Helm chart: control plane, an `opensandbox` pool (on by default), optional embedded PostgreSQL, NetworkPolicy, ServiceMonitor, `helm test` |
| `deploy/compose/compose.yaml` | The whole stack for one Docker host from published images, with both config files inside it ([docker.md](docker.md)). `test/compose/check.sh` starts it and runs a sandbox |
| `deploy/terraform/aws/` | EKS cluster with a system node group, plus a KVM node group for Fast Sandbox only when `kvm_node_group_enabled = true` |
| `test/opensandbox/` | A Docker Compose OpenSandbox server (Docker runtime) for checking the adapter |

The chart does not install OpenSandbox.

## Support matrix

Status values:

- **tested:** a maintainer has run it end to end on real infrastructure.
- **documented:** steps are written from vendor documentation and this code,
  but have not been executed.
- **unverified:** depends on a claim from research or secondary sources, or
  on a runtime nobody has run with Differently yet.

**The Helm chart has run on real clusters against a live OpenSandbox
server**: single-node k3s on Azure, with OpenSandbox installed from its own
charts and its Kubernetes runtime ([one Linux VM](single-vm.md),
2026-10-28 and 29), and two-node k3s on Azure ([azure-vms.md](azure-vms.md),
2026-10-29). On the single node the end-to-end suite passed 14/14 (every
test it then had), with stop/start, snapshots, fork, signed port URLs and
egress policy. The published `v0.1.0-alpha.1` chart and images installed
from public artifacts alone. Node drains and more than one KVM node have
not been run. Of the managed clusters, EKS and AKS have not been run. On
GKE the Differently chart and published image of `v0.1.0-rc.11` ran on
2026-12-10, on a cluster `differently cloud apply` had created with
OpenSandbox 1.2.0: sandboxes with exact output, `egress: none`, `helm test`
and a pod with a project key
([the run](../../test/opensandbox/README.md#the-same-path-on-gke-december-10-2026)); the end-to-end suite has not run on GKE.

On November 30, the published **v0.1.0-rc.1** chart ran on a fresh Ubuntu arm64 VM with k3s and OpenSandbox 1.2.0. The single-server installation used embedded PostgreSQL. A second installation ran two replicas against separate PostgreSQL and retained a working sandbox through upgrade and rollback. Fast Sandbox was last exercised on October 29. [Release readiness](https://github.com/different-ai/differently/blob/pre-release/docs/release/v0.1.0-readiness.md)

The Docker runtime: the `opensandbox` adapter first ran against a real
OpenSandbox server (release 1.2.0, `execd` v1.1.0, then `execd`
release-1.2.0) on a Colima VM (Apple Silicon, arm64), both through its live
test (`go test -tags live ./internal/adapters/opensandbox/`) and through
`differently-server` with an `opensandbox` pool: the pool was healthy,
private-first placement chose it, exec and pause/resume worked, stop was
refused as unsupported, the trust report showed the endpoint and the
credential only as a reference, delete cleaned up in OpenSandbox, and the
API key did not appear in the server log. See the
[spike](../research/opensandbox-spike.md). The
[end-to-end suite](../../test/e2e/README.md) runs the real control plane and
Postgres against a real OpenSandbox server with the Docker runtime. CI runs
it each night on `pre-release` and when a maintainer starts it (x86_64). On 2026-11-18 that was 16 tests passed
and 2 skipped, because they need a desktop image or a microVM pool; the
[suite's results table](../../test/e2e/README.md#verified-on) has the
current count. By hand it passed 14/14 on arm64 Colima on 2026-10-29, every
test it then had.

| Environment | Runtime path | Status | Notes |
|---|---|---|---|
| OpenSandbox 1.2.0 with the Docker runtime (Docker Compose on Colima, arm64) | Containers on one Docker host | **tested** (end-to-end suite: 14/14 on Colima, 2026-10-29; in CI each night on `pre-release` on x86_64) | Checks the API contract, not isolation: containers share the host kernel |
| The same stack from published images, [`deploy/compose/compose.yaml`](docker.md) (GitHub-hosted Ubuntu runner, x86_64) | Containers on one Docker host | **tested in CI** on every pull request since 2026-11-18 (Docker Engine 29.4.2, Compose 5.1.3): the file started alone in an empty directory, one sandbox created, used and deleted | Sandbox ports are published on the bridge gateway only. Not run on Docker Desktop, Colima, rootless Docker, Podman or arm64; the full end-to-end suite runs on the row above, not on this file |
| The same file [with gVisor and the network block](docker.md#for-code-you-do-not-trust-gvisor) (GitHub-hosted Ubuntu runner, x86_64) | gVisor containers on one Docker host | **tested in CI** on every pull request that changes code since 2026-12-21: the kernel a sandbox sees, exit codes, pause and resume, and connection attempts from inside a sandbox | [What has run and what has not](docker.md#what-has-run). Nobody has tried to break out of gVisor for it |
| Single-node k3s on an Azure VM, Differently's chart plus OpenSandbox's charts | OpenSandbox Kubernetes runtime (pods) | **tested** (end-to-end suite 14/14, 2026-10-29; not run since) | [single-vm.md](single-vm.md). Stop/start, snapshots, fork, port URLs and egress need the [Kubernetes runtime setup](../guides/opensandbox-pools.md#kubernetes-runtime-snapshot-registry-signed-ports-and-egress) |
| Any conformant Kubernetes 1.29+, Differently's chart plus an OpenSandbox server | Whatever OpenSandbox runs | documented | [kubernetes.md](kubernetes.md); a two-node k3s cluster ran on Azure ([azure-vms.md](azure-vms.md)); node drains not yet run, and of the managed clusters only GKE, on 2026-12-04 and 2026-12-10, where sandboxes ran and the end-to-end suite did not ([December 4](../stacks/verification.md#run-on-google-cloud-december-4-2026), [December 10](../../test/opensandbox/README.md#the-same-path-on-gke-december-10-2026), [POC 12](../proof-of-concepts.md#poc-12-opensandbox-kubernetes-runtime)) |
| OpenSandbox Fast Sandbox on KVM nodes | Firecracker microVMs | **ran live** on Azure (nested KVM), 2026-10-29: single-node k3s on Standard_D8s_v6, then two-node k3s with a Standard_D16s_v6 KVM node ([azure-vms.md](azure-vms.md)) | Recorded adapter scenario, the end-to-end suite on the microVM pool (14 of the 18 tests it then had ran, and passed), and Workbot's desktop through OpenWork's runner; node drains, bare metal and isolation probes not run. Needs an XFS reflink state root with room ([pools guide](../guides/opensandbox-pools.md#measured-on-a-workbot-desktop)). [POC 11](../proof-of-concepts.md#poc-11-fast-sandbox-through-the-adapter), [backlog E18](../backlog.md#e18-fast-sandbox-spike) |
| AWS EKS, `.metal` node group (Fast Sandbox) | Bare metal | unverified | Matches Firecracker's tested platforms. The Terraform module is **unvalidated** |
| AWS EKS, nested-virtualization node group (Fast Sandbox) | `NestedVirtualization` CPU option (M7i/M8i/C7i/C8i/R7i/R8i…) | unverified | EKS managed node group support was reported fixed in 2026. Firecracker calls nested a development setup |
| AWS with Karpenter (Fast Sandbox) | `EC2NodeClass` nested virtualization (v1.13.0+) | unverified | Not covered by the Terraform module |
| Two Compute Engine VMs with k3s (Fast Sandbox) | `n4-standard-16` with `--enable-nested-virtualization`; Cloud SQL, Artifact Registry, Secret Manager | documented | [gcp-vms.md](gcp-vms.md): the [Azure VMs layout](azure-vms.md) translated step by step; `gcloud` flags checked against the SDK's help, nothing run on Google Cloud |
| Two EC2 instances with k3s (Fast Sandbox) | `m8i.4xlarge` with `--cpu-options NestedVirtualization=enabled` (or a `.metal` type); RDS, ECR, Secrets Manager | documented | [aws-vms.md](aws-vms.md): the [Azure VMs layout](azure-vms.md) translated step by step; `aws` commands written from AWS documentation and the CLI reference, not executed, nothing run on AWS |
| GCP GKE Standard (Fast Sandbox) | Nested virtualization node pool (Intel; not E2, Arm or most AMD) | unverified | Set at pool creation, can't be changed later. CPU-bound work runs 10%+ slower |
| GCP GKE Autopilot (Fast Sandbox) | ComputeClasses (GKE 1.37.0-gke.4713000+) | unverified, not recommended | Privileged pods only for allowlisted workloads |
| GCP bare metal (Fast Sandbox) | `-metal` machine types | unverified | GKE does not support C4/Z3 `-metal`. C3 `-metal` on GKE is unknown |
| Azure AKS (Fast Sandbox) | Nested-capable sizes such as Dsv6 | unverified | KVM inside Azure Linux VMs is described as not officially supported. There is no AKS doc for `/dev/kvm` |
| Azure AKS Pod Sandboxing | Kata on MSHV | not a KVM path; unverified for Kata | Fast Sandbox needs KVM, but OpenSandbox's Kubernetes runtime can run sandboxes as Kata VMs here (its AKS example); not run with Differently |
| k3s or RKE2 on bare metal | Differently's chart; OpenSandbox per its docs | documented | Pod Security Admission notes in [bare-metal.md](bare-metal.md) |
| Talos | Differently's chart; OpenSandbox per its docs | unverified | |
| OpenSandbox on a plain Linux host, Differently elsewhere | Docker runtime on that host | documented | [bare-metal.md](bare-metal.md#register-an-opensandbox-server-on-a-plain-linux-host) |
| Air-gapped | Any of the above | documented | [air-gapped.md](air-gapped.md) |
| Managed provider pools | Provider APIs | Daytona and Freestyle **tested** against live accounts (2026-10-29); the others unverified | The other adapters are checked against each provider's published API with fake servers ([provider catalog](../providers/README.md)) |

## Security model in one paragraph

Differently does not isolate sandboxes itself. Isolation and network egress
come from each pool's runtime: with OpenSandbox's Docker or Kubernetes
runtime, sandboxes are containers that share the host kernel; Fast Sandbox
gives each one a Firecracker microVM, and
[gVisor](docker.md#for-code-you-do-not-trust-gvisor) puts a user-space kernel
between a container and the host. Fast Sandbox has run with Differently
(Azure, nested KVM), but no isolation probes have been run through it, so
treat a pool's isolation as declared. Whoever
operates the OpenSandbox server and its hosts (and any cloud or external
provider) can read the workloads it runs. The OpenSandbox API key is held by
the control plane as an environment variable or file and never reaches
tenants or sandboxes; the adapter refuses port endpoints that would need it.
A pool's `egress` setting (`none` or `allowlist`) is sent to OpenSandbox with
every sandbox and checked ([egress](../guides/opensandbox-pools.md#kubernetes-runtime-snapshot-registry-signed-ports-and-egress)); left empty,
sandboxes are not restricted. Back it with Kubernetes NetworkPolicy or host
and VPC firewalls, and always block cloud metadata
endpoints (`169.254.169.254`). Keep control-plane-to-OpenSandbox traffic on a
private network or use an `https` `apiURL`. `/metrics` has no
authentication; the chart serves it on a separate port (`metrics.port`,
default 9091) that the ingress does not expose. `GET /v1/admin/trust-report`
shows the live trust posture: each pool's declared isolation, endpoint and
credential reference, which external pools policy currently approves, and the
residual risks Differently cannot control. More in the
[trust model](../security/trust-model.md).
