# Prerequisites

## Tools beside the CLI

Differently uses programs that are already installed where `differently`
runs. It never downloads, bundles or redistributes them.

| Program | Supported | Needed for |
|---|---|---|
| `tofu` ([OpenTofu](https://opentofu.org/docs/intro/install/)) or `terraform` ([Terraform](https://developer.hashicorp.com/terraform/install)) | 1.11.1 or later | Cloud resources Differently creates: a stack's managed needs, such as a database |
| `helm` ([Helm](https://helm.sh/docs/intro/install/)) | 3.8 or later, including Helm 4 | Deploying the chart and applications |

One of `tofu` and `terraform` is enough. With both installed Differently
runs `tofu`, unless you choose: `differently tools use terraform`, or
`DIFFERENTLY_TERRAFORM=terraform` for one command. The two do not share a
state format, so a target keeps the tool that first wrote its state.

```sh
differently doctor                    # what is installed, its version, and the install command for this machine
differently tools install tofu        # shows the command, and runs it after you say yes
differently tools use terraform       # choose the tool when both are installed
```

When a command needs a program that is missing or too old, it stops before it
renders or changes anything. At a terminal it shows the exact install command
and asks before running it, then checks the version again and carries on.
With no terminal (CI, an agent) it prints the command and fails; add
`--install-tools` to have it run the command. With neither tool installed,
say which one first: `DIFFERENTLY_TERRAFORM=tofu`.

The commands are the publishers' own, checked against their install pages on
2026-12-02:

| Machine | OpenTofu | Terraform | Helm |
|---|---|---|---|
| macOS, or Linux with Homebrew | `brew install opentofu` | `brew tap hashicorp/tap`, then `brew install hashicorp/tap/terraform` | `brew install helm` |
| Debian, Ubuntu | OpenTofu's installer script, `--install-method deb` | HashiCorp's apt repository | Helm's installer script (`get-helm-4`) |
| Fedora | OpenTofu's installer script, `--install-method rpm` | HashiCorp's dnf repository | `sudo dnf install helm` |
| RHEL and its relatives, Amazon Linux | OpenTofu's installer script, `--install-method rpm` | HashiCorp's yum repository | Helm's installer script |
| Windows | `winget install --exact --id=OpenTofu.Tofu` | none: HashiCorp publishes a download only | `winget install Helm.Helm` |

Terraform on Homebrew comes from HashiCorp's own tap because the `terraform`
formula in Homebrew's core stopped at 1.5.7. A method that asks for your
password runs only in a terminal: the local console shows it for you to copy.
Where no package manager is found, Differently links the publisher's page and
runs nothing.

The local console offers the same on its **This machine** page, and the
install wizard offers Helm when it is missing: the command, then a **Run this
for me** button. The page names a method and the local console runs its own
command for it, never one a page sent.

What has been run: the check on macOS against Homebrew's packages (OpenTofu
1.13.11, Terraform 1.17.3, Helm 4.2.3), and the offer end to end against a
stand-in package manager in the tests. The apt, dnf, yum and winget commands
and both installer scripts have not been run by Differently on a real
machine.

## Control plane

| Requirement | Notes |
|---|---|
| Kubernetes 1.29 or newer | The chart's `kubeVersion` floor. Any conformant distribution |
| Helm 3.8+ or Helm 4 | `differently doctor` checks it ([tools](#tools-beside-the-cli)) |
| Volume for default SQLite | One ReadWriteOnce volume provisioned by a StorageClass, or an existing claim with POSIX file locking and fsync |
| PostgreSQL for multiple replicas | Managed PostgreSQL or CloudNativePG. The evaluation-only embedded database uses PostgreSQL 17. |
| A CNI that enforces NetworkPolicy | Optional but recommended: Calico, Cilium, GKE Dataplane V2, or k3s's built-in controller |
| `kubectl`, `curl`, `jq` | Used throughout these guides |

The control plane needs no KVM, privileged pods or host paths.

## OpenSandbox

The default private runtime is an
[OpenSandbox](https://github.com/opensandbox-group/OpenSandbox) server, which
you install and operate with OpenSandbox's own Helm chart or manifests,
following its documentation. Differently's chart does not install it.

| Requirement | Notes |
|---|---|
| An OpenSandbox lifecycle server reachable from the control plane | The chart's default `opensandbox.apiURL` is `http://opensandbox-server.opensandbox-system.svc/v1`: the Service `opensandbox-server` in namespace `opensandbox-system` on port 80, where OpenSandbox's own chart puts it. Any URL ending in `/v1` works |
| A server API key | OpenSandbox's server-wide `api_key` (sent as the `OPEN-SANDBOX-API-KEY` header). Differently reads it from a Secret into an environment variable and refers to it by name; it never reaches tenants or sandboxes |
| A runtime | Docker or Kubernetes (containers that share the host kernel), or Fast Sandbox (Firecracker microVMs, which need KVM hosts, below) |
| Pinned versions | Pin the server and `execd` image versions. The adapter was checked against server `release-1.2.0` with `execd` `release-1.2.0` (set `opensandbox.lineEndings: kept`; every run since 2026-10-28 and CI use it) and with `execd` `v1.1.0` (the first runs). The published spec runs ahead of the images, so rerun the live test after any upgrade ([day-2.md](day-2.md#upgrade)) |

What has been run with Differently: all three runtimes. The Docker runtime
runs in CI each night on `pre-release` and when a maintainer starts it. The Kubernetes runtime ran on k3s on Azure
and Fast Sandbox on Azure under nested KVM, both last on 2026-10-29. Managed
clusters, node drains, bare-metal KVM hosts and more than one KVM node have
not been run. The [support matrix](README.md#support-matrix) lists each run
and what it covered.

One OpenSandbox server is one trust domain, so register it as one pool and
declare its `trust` honestly: `private` if you operate the server and its
hosts, `external` if someone else does.

## KVM hosts (Fast Sandbox only)

Skip this section for the Docker and Kubernetes runtimes. OpenSandbox's Fast
Sandbox runs Firecracker microVMs through its own per-node agent. Its
documented host requirements are below. Differently has run on Fast Sandbox
on Azure VMs with nested virtualization ([azure-vms.md](azure-vms.md)), not
on bare metal or on another cloud:

| Requirement | Check |
|---|---|
| Linux 5.10 or newer | `uname -r` |
| Hardware virtualization exposed to the OS (bare metal, or nested virtualization enabled) | `grep -cE 'vmx\|svm' /proc/cpuinfo` (x86, non-zero) |
| `/dev/kvm` | `ls -l /dev/kvm`; `lsmod \| grep -E '^kvm'` shows `kvm_intel` or `kvm_amd` |
| `/dev/net/tun` | `ls -l /dev/net/tun` (`modprobe tun` if missing) |
| cgroup v2 | `stat -fc %T /sys/fs/cgroup` prints `cgroup2fs` |
| An XFS filesystem with reflink for images | `xfs_info <mount> \| grep reflink=1` |
| An enlarged `/dev/shm` | `df -h /dev/shm` |

Check OpenSandbox's documentation for the current list, its supported host
kernels, and how its node components are scheduled and privileged.
Firecracker itself supports 5.10, 6.1 and 6.18 host kernels, and its tested
platforms are AWS `.metal` instances: Intel m5n, m6i, m7i and m8i; AMD m6a and
m7a; Graviton m6g, m7g, m8g and m9g. Firecracker documents nested
virtualization only as a development setup. AWS, GCP and Azure all offer
nested virtualization on some machine families. Only Azure's has been run,
on `Dsv6` VMs with k3s, not on AKS (see the support matrix in
[README.md](README.md#support-matrix)).

### Checking a Kubernetes node

Without SSH access, use a debug pod. It is scheduled with `nodeName`, so a
taint does not block it:

```sh
NODE=<node-name>
kubectl debug node/$NODE -it --image=busybox:1.37 --profile=sysadmin -- sh -c '
  ls -l /host/dev/kvm /host/dev/net/tun
  grep -cE "vmx|svm" /host/proc/cpuinfo
  stat -fc %T /host/sys/fs/cgroup
  df -h /host/dev/shm
  uname -r'
# kubectl debug leaves a node-debugger-* pod behind; delete it afterwards:
kubectl get pods -o name | grep node-debugger | xargs kubectl delete
```

Dedicate KVM nodes to Fast Sandbox with a label and a `NoSchedule` taint, so
ordinary pods leave their memory and CPU to microVMs. Which label, taint and
tolerations OpenSandbox's components use is set in OpenSandbox's
installation, not in Differently's chart. For managed node groups, set the
label and taint in the node group definition, so replacement nodes get them
too (see [aws.md](aws.md), [gcp.md](gcp.md), [azure.md](azure.md)).

## Pod Security Admission

Differently's own pods (server, migration Job, test Pod, embedded PostgreSQL)
are written to run without privilege, so the release namespace does not need
the `privileged` level. Enforcing `restricted` on it has not been tried.

OpenSandbox's namespace needs whatever its runtime requires: the Docker
runtime gives the server the Docker socket (as `test/opensandbox/compose.yaml`
does), and Fast Sandbox needs access to `/dev/kvm`
and `/dev/net/tun` on its nodes. Label that namespace according to
OpenSandbox's documentation. Talos enforces `baseline` by default, and RKE2
with the CIS profile enforces `restricted` (see [bare-metal.md](bare-metal.md)).

## Network

| From | To | Port | Purpose |
|---|---|---|---|
| Clients, dashboard users | Server (Service or ingress) | 8080 / 443 | API and dashboard |
| Server | OpenSandbox server | 80 with OpenSandbox's chart, 8090 for a standalone server (or your `apiURL`) | Lifecycle calls, and exec and file transfer through OpenSandbox's proxy (API key header) |
| Server | PostgreSQL | 5432 | State |
| Server | Daytona / Freestyle APIs | 443 | Only when a provider is enabled |
| Prometheus | Server | 9091 | `/metrics` (unauthenticated; `metrics.port`) |

- **Exec and files go through the OpenSandbox server's proxy** by default
  (`opensandbox.useServerProxy: true`), so the control plane needs only the
  server's port, which the chart allows through
  `networkPolicy.server.egress.opensandbox` (namespace `opensandbox-system`,
  port 80 by default; set `cidrs` for a server outside the cluster). If you turn
  the proxy off, the control plane connects to each sandbox's endpoint
  directly; allow that egress with `networkPolicy.server.egress.extra`.
- **Encryption.** The default `apiURL` is plain HTTP inside the cluster, and
  every request carries the OpenSandbox API key. Keep it on a private network,
  use an encrypting CNI (for example WireGuard mode in Cilium or Calico), or
  serve OpenSandbox over `https`.
- **Sandbox egress** is enforced by the OpenSandbox runtime and the network
  under it. Set `opensandbox.egress` to `none` or `allowlist` and Differently
  sends that rule with every sandbox and checks it was applied
  ([egress](../guides/opensandbox-pools.md#kubernetes-runtime-snapshot-registry-signed-ports-and-egress)).
  Left empty, sandboxes are not restricted. Add Kubernetes NetworkPolicy in
  OpenSandbox's namespace, or host and VPC firewalls. Always block cloud
  metadata endpoints such as `169.254.169.254`.

## Verify

You are ready to install when all of these hold:

```sh
kubectl version                                   # server 1.29+
helm version                                      # 3.8+ or 4.x
# OpenSandbox answers with its API key (from a pod in the cluster, or through a port-forward):
curl -fsS -H "OPEN-SANDBOX-API-KEY: $OSB_KEY" \
  "http://opensandbox-server.opensandbox-system.svc/v1/sandboxes?page=1&pageSize=1"
# Fast Sandbox only, on each KVM node: /dev/kvm and /dev/net/tun exist, cgroup2fs,
# an XFS image volume with reflink, and an enlarged /dev/shm
```

The `GET /v1/sandboxes` call is the same one the adapter uses as its health
check.
