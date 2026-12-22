# Choose where sandboxes run

Differently supports stop and start, snapshots, fork, port URLs, egress rules
and microVMs. Which of them a sandbox gets depends on the pool it runs on,
and a pool has only what its backend was installed with. This page says what
each choice gives, what turns the rest on, and where each cloud stops.

To choose the setup around the sandboxes first, read
[pick what you need](pick-what-you-need.md).

The full table of features, with how each was checked, is
[feature parity](../feature-parity.md). This page is the short form for
choosing.

## Start from what the work needs

| The work needs | Feature to ask for | Where it is on today |
|---|---|---|
| Run commands and move files | `exec`, `files` | Every pool |
| Output as it is produced | `exec.stream` | OpenSandbox pools (others return it at the end) |
| No way out to the internet, or only to named hosts | `network.egress-control` | OpenSandbox with `egress: none` or `allowlist`; Freestyle with `none` |
| Keep the disk between sessions, free the machine meanwhile | `lifecycle.stop-start` | OpenSandbox on Kubernetes with a snapshot registry, which `differently cloud apply` sets up on Google Cloud; Daytona; Freestyle |
| Come back to running processes | `lifecycle.pause-resume` | One Docker host, with or without gVisor; OpenSandbox Fast Sandbox; Freestyle |
| Save a disk and start copies of it | `snapshots.disk`, `fork` | One Docker host without gVisor; OpenSandbox on Kubernetes with a snapshot registry; Fast Sandbox; Daytona; Freestyle |
| A URL for a port inside the sandbox | `ports.expose` | OpenSandbox with its ingress gateway and `ports: signed`; Daytona; Freestyle |
| Code you do not trust, on a machine of yours without KVM | `isolation.gvisor` | [One Docker host with gVisor](../deploy/docker.md#for-code-you-do-not-trust-gvisor), in releases after `v0.1.0-rc.12` |
| A kernel of its own for each sandbox | `isolation.microvm` | OpenSandbox Fast Sandbox on nodes with KVM; Freestyle |
| Code and data that stay in your own account | a `private` pool | Any OpenSandbox pool you run; not Daytona or Freestyle |

A request can require a feature, and is then placed only on a pool that has
it: `differently sandbox create --capability snapshots.disk`. With no pool
that has it, the request is refused with `unsupported_capability` instead of
running somewhere weaker.

## What each choice gives

| | Cluster from `differently cloud apply` on AWS or Azure | On Google Cloud, or any cluster with a snapshot registry; port URLs also need the ingress gateway | Fast Sandbox on KVM nodes | One Docker host | One Docker host with gVisor | Freestyle | Daytona |
|---|---|---|---|---|---|---|---|
| Isolation | Container | Container | microVM | Container | gVisor: a container whose system calls gVisor answers, not a microVM | microVM | Container |
| Commands, streamed output, files | Yes | Yes | Yes | Yes | Yes | Yes, output at the end | Yes, output at the end, no stdin |
| Egress rules | `none`, `allowlist` | `none`, `allowlist` | `none`; per-host rules need a guest kernel that loads them | `none` | No rules by host. The host blocks sandboxes, private networks and, unless you allow it, the internet, for the whole pool | `none` or `public` | None |
| Stop and start, disk kept | No | Yes | Pause instead | No | No | Yes | Yes |
| Pause and resume, memory kept | No | No | Yes | Yes | Yes | Yes | No |
| Disk snapshots and fork | No | Yes | Yes | Yes | No | Yes | Yes |
| Port URLs | No | Yes | Yes | No | No | Yes | Yes |
| Runs in | Your account | Your account | Your account | Your machine | Your machine | Freestyle's cloud | Daytona's cloud |
| You operate | The cluster | The cluster, a registry, a gateway with DNS and TLS | The cluster and KVM nodes | One machine | One machine | An account | An account |

The first two columns are the same runtime. `differently cloud apply` with
`runtime.opensandbox` installs OpenSandbox's Kubernetes runtime. On AWS and
Azure it installs nothing beside it, so register the pool with `exec`,
`exec.stream` and `files`. The second column is what the runtime does with:

- **A snapshot registry**: an OCI registry the nodes can push to and pull
  from (Artifact Registry, ECR, Azure Container Registry, Harbor), set as
  OpenSandbox's `controller.snapshot.registry`. Stopping a sandbox commits
  its disk there and frees the pod. It turns on stop and start, disk
  snapshots and fork. On a Google Cloud target `cloud apply` creates one in
  Artifact Registry and sets OpenSandbox up to use it
  ([how](infrastructure-file.md#the-snapshot-registry-on-google-cloud)), so
  leave the pool's `features` empty there.
- **The ingress gateway**: OpenSandbox's `ingress-gateway` chart with signing
  keys, a DNS name and TLS, and `ports: signed` on the pool. It turns on
  port URLs.

On AWS and Azure the registry is set up by hand today, and the gateway is
set up by hand on every cloud
([the steps](opensandbox-pools.md#kubernetes-runtime-snapshot-registry-signed-ports-and-egress)).

Pools combine. An installation can hold a private pool on its own cluster
and an external pool on Freestyle or Daytona
(`differently setup connect freestyle`), and placement policy decides which
work may leave your account ([hybrid overflow](hybrid-overflow.md)).

## Where each cloud stops

What has run is in the last column. "Not run" means the code and the
cloud's documents say it works, and nobody has tried it with Differently.

| | Containers, as `cloud apply` installs | Snapshot registry and gateway | microVMs (Fast Sandbox) | Run with Differently |
|---|---|---|---|---|
| Google Cloud (GKE) | Yes | The registry comes with `cloud apply` (Artifact Registry); the gateway by hand | Only on a node pool created with nested virtualization, on Intel series; not E2, not Arm. Slower for CPU work, and outside Google's support. Autopilot is not recommended | Containers: `v0.1.0-rc.11` on 2026-12-10 ([the run](../../test/opensandbox/README.md#the-same-path-on-gke-december-10-2026)). Stop and start, snapshots and fork with the registry `cloud apply` creates: 2026-12-10 ([the run](../../test/opensandbox/README.md#stop-start-snapshots-and-fork-on-gke-december-10-2026)). Gateway and microVMs: not run |
| AWS (EKS) | Yes. The install wizard does not serve AWS; `differently cloud opensandbox` and the chart do | By hand; ECR is the natural registry | Bare-metal instances are the tested platform for Firecracker; nested virtualization on newer Intel sizes is a development setup. Not on Fargate | Nothing has run on EKS |
| Azure (AKS) | Yes | By hand; Azure Container Registry | Sizes that list nested virtualization (Dsv6), which Microsoft does not officially support for KVM. AKS Pod Sandboxing is not KVM and cannot run Fast Sandbox | Not on AKS. On Azure VMs with k3s: the end-to-end suite with the registry and the gateway, and Fast Sandbox live (2026-10-29) |
| One Linux VM or bare metal | Yes | Yes, a registry on the machine | Yes where the machine has KVM | The Azure VM runs above |

What OpenSandbox's Kubernetes runtime cannot do on any cloud, whatever is
installed:

- **Keep memory across a stop.** It commits the disk and frees the pod, so
  running processes end. Fast Sandbox, the Docker runtime and Freestyle keep
  them.
- **Wake on a request to a port URL.** A stopped sandbox wakes on the next
  API call or `keepalive`. Fast Sandbox wakes on the request.
- **Give each sandbox its own kernel.** Containers share the node's kernel.
  Put work that needs more than that on a microVM pool.

Not built for any OpenSandbox runtime yet: processes that outlive a call, a
terminal (PTY), and SSH.

What to know about the external providers:

- **Daytona**: a sandbox is 4 vCPU, 8 GiB and 10 GiB by default, and the
  snapshot sets its size. No egress rules, no stdin. Its VM class, which
  would add pause and memory snapshots, has not been run.
- **Freestyle**: up to 32 vCPU and 64 GiB, by plan. Stop is a power-off
  inside the guest. A snapshot always holds memory and disk.

Both run in the provider's cloud, so a policy that keeps work `private`
never places it there.

## See what an installation has

```bash
differently capabilities
```

lists the pools your key may use and the features of each, side by side;
`-o json` prints the same for a program. It reports what the pools say they
have now, so it is the answer for a running installation. This page is the
answer before one exists.

## If you are an agent helping someone choose

1. Ask what the sandboxes are for, in the person's words, and map it to the
   first table: do sessions come back later, do they need a URL, may the
   code leave their account, does each need its own kernel.
2. On a running installation, read `differently capabilities -o json` and
   say which of those needs its pools meet.
3. Say plainly what a choice does not give. A cluster from
   `differently cloud apply` runs commands and holds files, with egress
   rules. On Google Cloud it also stops and starts, snapshots and forks; on
   AWS and Azure those wait for a snapshot registry. No cluster has port
   URLs until the gateway is added, or microVMs without KVM nodes.
4. Offer the smallest option that meets the needs, then what it costs to
   operate: an account for Freestyle or Daytona, one machine, or a cluster
   with a registry and a gateway.
5. Say what has run and what has not, from the table above. Do not present
   a path nobody has run as proven.
