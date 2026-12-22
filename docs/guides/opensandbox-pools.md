# OpenSandbox pools

[OpenSandbox](https://github.com/opensandbox-group/OpenSandbox) is
Differently's default private runtime. Differently
does not run sandboxes itself: you install an OpenSandbox server, choose its
runtime (Docker, Kubernetes, or Firecracker microVMs with Fast Sandbox), and
register it as a pool. Differently adds tenancy, scoped keys, quotas and fair
queueing, policy-gated placement, audit and the trust report on top.
Background: the [OpenSandbox spike](../research/opensandbox-spike.md).
To decide between runtimes and providers first, read
[choose where sandboxes run](sandbox-choices.md).

> Status: checked live against OpenSandbox release 1.2.0 with `execd`
> release-1.2.0, through the adapter's live test and the end-to-end suite:
> the Docker runtime (arm64, Colima) and the Kubernetes runtime (single-node
> k3s on Azure, x86_64, installed from OpenSandbox's and Differently's Helm
> charts). Both runs are recorded and replayed in every `go test`
> ([test/opensandbox](../../test/opensandbox/README.md)). Fast Sandbox ran
> live on Azure under nested KVM on 2026-10-29
> ([below](#fast-sandbox-runtime-microvms-pause-with-memory-native-idle)).
> The Kubernetes and Fast Sandbox runs have not been repeated since. Open
> items: [POC 11](../proof-of-concepts.md#poc-11-fast-sandbox-through-the-adapter)
> for Fast Sandbox,
> [POC 12](../proof-of-concepts.md#poc-12-opensandbox-kubernetes-runtime) for
> the Kubernetes runtime.

## Install OpenSandbox

Install it with its own Helm chart or manifests, following its
documentation; Differently's chart does not install it. Set the server's
`api_key`, pin the server and `execd` image versions, and decide who
operates it. One OpenSandbox server has one API key and no tenant model, so
it is one trust domain and should be registered as **one pool**. Steps and
cloud notes: [deploy/kubernetes.md](../deploy/kubernetes.md#2-install-opensandbox-and-choose-its-runtime),
[deploy/prerequisites.md](../deploy/prerequisites.md#opensandbox).

With the Docker runtime on a host of your own, each sandbox publishes two
ports on that host, from 40000 to 60000, with no authentication of their
own, and OpenSandbox's default publishes them on every interface. Set
`[docker].publish_host` to an address only the OpenSandbox server uses:
[which one, and what has been run](../deploy/bare-metal.md#keep-sandbox-ports-off-public-interfaces).

## Configure the pool with Helm

The chart's `opensandbox:` block is enabled by default and renders the
default pool:

```yaml
opensandbox:
  enabled: true
  apiURL: http://opensandbox-server.opensandbox-system.svc/v1   # the lifecycle API, ending in /v1
  trust: private              # private if you run the server, external if someone else does
  pool:
    name: opensandbox
    region: dc1
    maxConcurrency: 50        # 0 means no limit beyond quotas
  image: ""                   # empty means ubuntu:24.04; a request's template overrides it
  # templateId: fsb-...       # a Fast Sandbox template instead of an image
  isolation: container        # container (Docker/Kubernetes runtime), gvisor (Docker runtime with runsc) or microvm (Fast Sandbox)
  features: []                # empty means the adapter defaults (below)
  useServerProxy: true        # exec and files through the server's proxy
  existingSecret: opensandbox-api-key   # the server's api_key; or set apiKey inline
  existingSecretKey: api-key
```

The key reaches the server as the environment variable
`DIFFERENTLY_OPENSANDBOX_API_KEY` (`opensandbox.env`), and the pool refers
to it by name. If you set neither `existingSecret` nor `apiKey`, the server
reads key `api-key` from a Secret named `<fullname>-opensandbox` (for
release `dly`, `dly-differently-opensandbox`), which you create before
installing; the chart's NOTES print the command, and
server pods wait until the Secret exists. The chart's NetworkPolicy allows
server egress to OpenSandbox through `networkPolicy.server.egress.opensandbox`
(namespace `opensandbox-system`, port 80 by default, matching OpenSandbox's
own chart). Complete examples:
`deploy/helm/differently/ci/opensandbox-values.yaml` (Fast Sandbox declared,
existing Secret) and `ci/hybrid-daytona-values.yaml` (OpenSandbox with
Daytona overflow).

## Configure a pool in the server config

Without Helm, or for a second OpenSandbox server, declare the pool in the
server's config file (with Helm, under `config.pools`):

```yaml
pools:
  - name: opensandbox
    adapter: opensandbox
    trust: private            # required: private if you run the server, external if someone else does
    region: dc1
    maxConcurrency: 50
    config:
      apiURL: http://opensandbox-server.opensandbox-system.svc/v1
      image: ubuntu:24.04     # default image URI (a sandbox template overrides it)
      isolation: container    # container (Docker/Kubernetes runtime), gvisor (Docker runtime with runsc) or microvm (Fast Sandbox)
      # templateId: fsb-...   # Fast Sandbox template instead of an image
      # features: exec,exec.stream,files   # Kubernetes runtime without a snapshot registry
      # useServerProxy: "true"
    credentials:
      env: DIFFERENTLY_OPENSANDBOX_API_KEY   # the server's api_key, by reference
```

Pool `config` values are strings, so `features` is a comma list here. Pools
can also be registered at runtime with `POST /v1/admin/pools`. The
credential is then a reference to an environment variable or file on every
server replica, or `{secret: name}` for a key stored in Differently. A
stored key can be replaced without a restart
([keys and providers](keys-and-providers.md)).

Configuration is rejected when:

- `trust` is missing (Differently cannot tell who operates the server);
- `config.apiURL` is missing;
- `isolation` is not `container`, `gvisor` or `microvm`;
- `isolation: gvisor` comes with `egress` or with a runtime other than `docker`;
- `runtime: fastsandbox` has no `templateId`, sets `isolation: container`, or
  sets `ports: signed`.

An `external` OpenSandbox pool follows the usual rules: it receives work only
when the global policy allows external placement and lists it in
`externalPools` ([hybrid-overflow.md](hybrid-overflow.md)).

Prefer one pool per server. The adapter tags every sandbox with its
Differently ID and installation ID in OpenSandbox metadata, and the
reconciler deletes what it finds on a pool's backend that no live sandbox
uses. A second pool on the same server is safe, because each pool leaves the
other's live sandboxes alone, but it adds no isolation.

## What works, and what OpenSandbox does not offer

| | OpenSandbox pool |
|---|---|
| Create, delete, list, idempotent create | yes (Differently's IDs are kept in OpenSandbox metadata) |
| Exec, streamed exec, env, cwd, timeouts, exit codes | yes. With `execd` release-1.2.0 or later and `lineEndings: kept`, output is byte-exact. With `execd` 1.1 (`lineEndings: stripped`, the default) a newline is restored after each line, so a final fragment without one gains one |
| Exec stdin | yes: OpenSandbox's command API takes no stdin, so the adapter writes it to a file the command reads and removes the file afterwards |
| Files (upload, download, list) | yes |
| Image that cannot be pulled | the sandbox fails or is retried with a reason naming the image, and the pool stays healthy for other tenants. The Docker runtime reports the failed pull at once (the sandbox fails after one attempt); the Kubernetes runtime only reports that the pod did not become ready within 60 s (`POD_READY_TIMEOUT`), which is also what a slow first pull looks like, so it is retried up to `scheduler.maxAttempts` |
| Pause / resume (memory kept) | the Docker runtime only. The Kubernetes runtime keeps no memory, so with `runtime: kubernetes` the pool offers stop/start instead and refuses pause |
| Stop / start (disk kept) | with `runtime: kubernetes` and the controller's snapshot registry: OpenSandbox's pause commits the root filesystem as an image and frees the pod, and resume recreates it. About 3.7 s and 2.7 s on single-node k3s. The Docker runtime has no stop |
| Snapshots and fork | disk snapshots on both runtimes; the Kubernetes runtime needs the snapshot registry (otherwise `unsupported_operation`, from OpenSandbox's `RegistryNotConfigured`). Memory snapshots: not on Docker or Kubernetes; add `snapshots.memory` only for a runtime that captures memory (Fast Sandbox documents it; restoring a sandbox from one is not verified, so the pool does not advertise it) |
| Port URLs | with `ports: signed`: OpenSandbox's ingress gateway in route mode `uri` with Secure Access signing keys. Sandboxes are created with secure access, and `ports.expose` returns `https://<gateway>/{sandbox}/{port}/{expires}/{signature}`, valid for `portURLSeconds` (default 3600), with no header or key. Without it there are no port URLs: direct endpoints are runtime-internal. Endpoints that need a header are always refused |
| Idle auto-stop | with `runtime: fastsandbox`, OpenSandbox's native idle policy pauses the microVM and its gateway wakes it (see below). Otherwise, in Differently: `idleTimeoutSeconds` on a sandbox (or `defaults.idleTimeoutSeconds`) stops it on the Kubernetes runtime (disk kept) or pauses it on Docker (memory kept) once no exec, file, port or `keepalive` call has come in that long; the next such call wakes it. Requests straight to a port URL do not count, so viewers call `POST /v1/sandboxes/{id}/keepalive` |
| Provider-side TTL backstop | yes: OpenSandbox's `timeout` is set from the sandbox's TTL at creation (minimum 60 s), and a TTL change moves it (`renew-expiration`) to five minutes after Differently's own expiry |
| Capacity | not reported: OpenSandbox's API exposes none, so the pool is limited only by `maxConcurrency` and quotas |

The adapter's default features are `exec`, `exec.stream`, `files`,
`lifecycle.pause-resume`, `snapshots.disk` and `fork`, plus
`isolation.container`, `isolation.gvisor` or `isolation.microvm` from
`isolation`. With `isolation: gvisor` the defaults leave out `snapshots.disk`
and `fork` ([why](#gvisor-on-the-docker-runtime)). Setting
`features` replaces the list. A feature backed by an adapter method the
OpenSandbox adapter lacks is dropped, so stop/start cannot be added this way;
the adapter derives `network.egress-control`, `ports.local` and `ports.expose`
from its network settings. Declare `gpu` only if the runtime provides it.

## gVisor on the Docker runtime

OpenSandbox can run every sandbox of a Docker-runtime server under gVisor.
[One Docker host](../deploy/docker.md#for-code-you-do-not-trust-gvisor) sets
all of this up with one setting. For a server you configure yourself:

```toml
[secure_runtime]
type = "gvisor"
docker_runtime = "runsc"     # the server refuses to start if Docker lacks it
```

```yaml
      isolation: gvisor
      # dns: 1.1.1.1         # see below
```

- **One server, one runtime.** The setting is server-wide, so plain and
  gVisor sandboxes need two OpenSandbox servers and two pools.
- **gVisor blocks no network.** `egress` is refused, because OpenSandbox's
  rules need nftables inside the sandbox, which gVisor lacks. Block traffic on
  the host. The `sandbox-firewall` service in
  [`compose.yaml`](../../deploy/compose/compose.yaml) is a working example. A
  Docker network with `enable_icc=false` is not enough: a sandbox still
  reached its neighbour through the port published on the host.
- **`dns`** is a comma list of resolver addresses that the adapter writes to
  each sandbox's `/etc/resolv.conf`. On a Docker network of your own, Docker
  points containers at `127.0.0.11`, which does not answer inside gVisor.
  The image must run as root.
- **Snapshots and fork** need `runsc` installed with `--overlay2=none`, and
  leave out `/tmp`. List them in `features` to offer them.

Run on 2026-12-21 with OpenSandbox 1.2.0 on x86_64
([recorded](../../test/opensandbox/README.md#recordings-replayed-without-a-server)).
gVisor on OpenSandbox's Kubernetes runtime has not been run and is refused.

## Kubernetes runtime: snapshot registry, signed ports and egress

Verified on single-node k3s with OpenSandbox 1.2.0 from its own charts on
2026-10-29: the end-to-end suite passed 14/14 (all the tests it had then;
[results](../../test/e2e/README.md#verified-on)), and the run is recorded as
`internal/adapters/opensandbox/testdata/recordings/kubernetes-registry-1.2.0.json`.

1. **A snapshot registry** for stop/start, snapshots and fork: any OCI
   registry the node's container runtime can push to and pull from. For a
   single-node test, a `registry:2` with `hostNetwork` on the node's private
   address works. Point `controller.snapshot.registry` at
   `<node-ip>:5000/opensandbox-snapshots` with
   `controller.snapshot.registryInsecure: true`, set
   `controller.snapshot.containerdSocketPath` to
   `/run/k3s/containerd/containerd.sock` on k3s, and trust the registry over
   HTTP in `/etc/rancher/k3s/registries.yaml`. In production, use a real
   registry (Azure Container Registry, Harbor) with push and pull secrets.
2. **Signed port URLs.** Install OpenSandbox's `ingress-gateway` chart with
   `gateway.gatewayRouteMode: uri` and Secure Access keys, and set the server
   chart's `server.gateway` (`enabled`, `host`, `gatewayRouteMode: uri` and
   the same keys). Expose the gateway Service with a DNS name and TLS, then
   set the pool's `ports: signed` (and `portScheme: http` only behind a test
   tunnel). The gateway also offers activity tracking and wake-on-access
   (`gateway.activity`, `gateway.wake`, with Redis), not yet used by
   Differently.
3. **Egress.** `egress: none` denies all outbound traffic, and
   `egress: allowlist` with `egressAllow: pypi.org,github.com` allows only
   those hosts. OpenSandbox's egress sidecar enforces it, and the pool then
   advertises `network.egress-control`.

Pool values with all three:

```yaml
opensandbox:
  runtime: kubernetes
  ports: signed
  egress: allowlist
  egressAllow: pypi.org,files.pythonhosted.org
  lineEndings: kept
```

## Fast Sandbox runtime: microVMs, pause with memory, native idle

> Status: run live on 2026-10-29 against OpenSandbox 1.2.0's Fast Sandbox,
> first on single-node k3s (Azure Standard_D8s_v6), then on a two-node k3s
> cluster with a Standard_D16s_v6 KVM node, both Firecracker under nested
> KVM. The adapter scenario is recorded as `fastsandbox-1.2.0` (create,
> exec, files, pause and resume, snapshot and fork, port URL, delete) with
> OpenWork's Workbot desktop template, and OpenWork's runner drove a Workbot
> computer and its desktop viewer through Differently. Timings and gaps are
> [below](#measured-on-a-workbot-desktop).

`runtime: fastsandbox` creates each sandbox as a Firecracker microVM from a
Fast Sandbox template (template mode):

- **`templateId` is required.** The template's golden image fixes the
  workload, so OpenSandbox rejects env, resource limits, entrypoint and
  secure access. Differently refuses a sandbox with `env` (bake it into the
  template) rather than dropping it, and sends no sizing. A sandbox
  `template` is passed as a Fast Sandbox template ID, and placement accepts
  only the pool's own `templateId`, so a pool serves one template.
- **A restore from a snapshot (fork) sends the pool's size.** It has no
  template to size it, and OpenSandbox requires `resourceLimits` equal to
  the SandboxPool's profile: set `poolCPU` and `poolMemory` to the
  SandboxPool's `sandboxResources` (for example `2` and `4Gi`). Any other
  size, smaller included, is refused with a 422.
- **Pause and snapshot can take minutes.** Each writes a full checkpoint of
  disk and memory, so the adapter waits up to `checkpointTimeoutSeconds`
  (default 900) for them, and Differently finishes the change even if the
  caller stops waiting.
- **The guest clock is set after every create and resume.** A restored
  microVM starts with the time its template or checkpoint was written;
  Differently runs `date -s` through execd right after it answers. A wake
  by the gateway (a request to a port URL) bypasses Differently, so give
  the template an NTP client too.
- **A timeout is required**, so a sandbox without a TTL gets
  `timeoutSeconds` (default 86400). Differently's TTL still terminates it.
- **Features**: exec, exec.stream, files, `lifecycle.pause-resume` (the VM
  is checkpointed, memory and processes kept), `snapshots.disk`, `fork` and
  `isolation.microvm`. `snapshots.memory` is not advertised until restoring
  a new sandbox from one is verified.
- **Native idle auto-pause and wake.** A sandbox with `idleTimeoutSeconds`
  is created with OpenSandbox's
  `lifecycle.idlePolicy {idleTimeoutSeconds, onIdle: pause, wakeOnAccess: true}`
  (at least 30 s, OpenSandbox's floor; it must not exceed the server's
  `activity_ttl_seconds`, default 1800). OpenSandbox's sweeper pauses the
  microVM, and its ingress gateway wakes it on the next request, including
  requests straight to a port URL, which Differently never sees. Differently's
  own idle sweep stands aside for such pools; the reconciler marks a backend
  pause as idled (so the next exec, file or `keepalive` call resumes it) and
  follows a gateway wake back to running. A sandbox paused by a caller stays
  paused. Changing `idleTimeoutSeconds` after create does not reach
  OpenSandbox yet.
- **execd is reached past the server proxy** (`useServerProxy` defaults to
  false here), because only ingress traffic counts as activity: through the
  proxy, Differently's own exec calls would neither keep a sandbox awake nor
  wake it. If a call still meets a paused sandbox (the gateway's park budget
  ran out), the adapter resumes it and sends the call again; a paused
  sandbox runs nothing, so nothing runs twice.
- **Port URLs come from Fast Sandbox's own route scopes.** `ports: signed`
  is refused (it needs secure access, which templates reject). With the
  server and its ingress gateway in route mode `uri`, OpenSandbox returns
  `<gateway address>/<scope>`, where the scope is an HMAC over the sandbox
  and port: no header or key is needed, and it does not expire. Add
  `ports.expose` to `features`, and set `portScheme: https` when the gateway
  is behind TLS; the server's gateway address has no scheme, and the same
  scheme reaches execd. In route mode `header` port URLs are refused, since
  they need a request header.

OpenSandbox needs the idle sweeper (`[automation.idle_pause]` with Redis) and
the ingress flags `--activity-enabled` and `--wake-enabled`; without them
sandboxes simply never auto-pause.

```yaml
opensandbox:
  runtime: fastsandbox
  isolation: microvm
  templateId: tpl-ubuntu-2404
```

### Measured on a Workbot desktop

OpenWork's Workbot desktop image (4.8 GB) as a template of 2 vCPU, 4 GiB
memory and an 8 GiB root filesystem, created and driven through
Differently on the host above:

| Step | Time |
|---|---|
| Template build, once per image | about 10 min, mostly writing the 4 GiB memory snapshot (178 s) |
| Create, template already on the node | 1.2 s to running |
| Pause, memory kept | 190–231 s (median 207 s idle, 216–222 s in use) with templates as Fast Sandbox 1.2.0 caches them; a median 162 s idle and 182 s in use (114 s for the first pause after a create) with the template's zero runs left as holes ([below](#shortening-pauses)) |
| Resume | 0.9 s, with the same processes and unsaved work on screen |
| Idle pause (`idleTimeoutSeconds: 60`) | 60 s idle, then the same checkpoint |
| Wake by a request to a port URL | 0.67 s for the first response, 0.27 s once awake |

Slow pause is a limitation of Fast Sandbox on this storage: every pause
writes, reads back, hashes and uploads a full checkpoint (13.96 GB for this
template, whatever changed), so it grows with the template's size and the
state root's throughput. Resume and wake are fast.

#### Shortening pauses

Measured on the test host with Workbot's desktop; method, phases and raw
numbers in [research/fast-sandbox-pause-time.md](../research/fast-sandbox-pause-time.md).

- **Leave templates sparse.** Fast Sandbox 1.2.0 writes a pulled template
  densely: the 9 GiB root filesystem and 4 GiB memory file take 13 GiB on
  disk though 3.5 GiB is data. Every pause then reads the zeros back from
  disk. With the zero runs as holes the median pause fell 17–22% (45% for
  the first pause after a create), resumes stayed as fast and the desktop
  kept its state. The fix belongs in Fast Sandbox's pull
  ([patch](../research/fast-sandbox-sparse-pull.patch)). Until it ships, an
  operator can punch the holes into a newly pulled template before putting
  it in service: the first create pulls it, so create and delete one
  sandbox, then run `test/pause/punch.py` on the cached `rootfs.img` and
  `memory.snap` under `/var/lib/fast-sandbox/firecracker/images/` with no
  sandbox on the node. Content and digests do not change (compare them with
  the entry's `manifest.json`); a later pull of the same template writes it
  densely again.
- **Mind the disk's throughput, not its size.** Every phase is limited by
  the state root: about 175 MB/s through a P6 or P15 on burst credits,
  reads and writes together. When the credits run out the disk falls to its
  baseline (50 MB/s on a P6, 125 MB/s on a P15) and an in-use pause took
  316–340 s here. Provision throughput (Premium SSD v2, or a local NVMe disk)
  for nodes that pause often.
- **A RAM spill area shortens the freeze, not the pause.**
  `FAST_SANDBOX_SNAPSHOT_SPILL_DIR` on a memory-backed volume took the
  memory dump from 26–49 s to 1.6 s, but the same bytes still reach the disk
  afterwards and the pause took as long (210 s). It helps snapshots and
  forks of running sandboxes, whose guest is frozen for the dump. Firecracker
  runs in the fastlet's memory cgroup, so a RAM spill needs the fastlet's
  `fastletOverhead` in `fast-sandbox-runtime-environments` raised by one
  dump (dumps run one at a time per fastlet), or two busy VMs plus a dump can
  exceed its limit.
- **Keep the node cache under 20 GiB.** A fastlet restart evicts cache
  entries over the cap, least used first, and that can be the desktop
  template while stale checkpoints stay; the next create then pulls 14 GB
  again.

What a template and host need:

- `nc` (netcat-openbsd) in the image: without it guest init fails with
  `SANDBOX_STARTUP_FAILED nc_missing`. OpenSandbox's golden image also
  installs procps, curl, ca-certificates, tini and python3.
- Room on the state root: a template keeps its root filesystem at full
  size, each pause publishes a checkpoint of root filesystem plus memory,
  and the node takes no sandboxes below 10 GiB free. A deduplicating,
  compressing artifact store helps (a 14 GB desktop checkpoint was stored
  as about 1.3 GiB).
- The server's template store on a volume: with the default SQLite path
  inside the server pod, a restart forgets every template.

Gaps found running Workbot's desktop:

| Gap | Kind |
|---|---|
| The stock guest kernel has no `nf_tables` inet family, nft reject or iptables owner match, so per-user firewall rules inside the guest (Workbot's desktop guard) cannot load. Pool egress through the egress sidecar still applies | **Worked around**: Firecracker CI's 6.18.36 config plus `NF_TABLES_INET`, `NFT_REJECT(_INET)`, `NETFILTER_XT_MATCH_OWNER` and friends, built into a derived template builder image as `vmlinux.bin`; Workbot's guard loads |
| Guest init mounts `/run` world-writable (1777), which programs that check their parent directories refuse | **Worked around** in the template's entrypoint (`chmod 0755 /run`), passed as the template's `entrypoint` |
| The guest clock is not stepped after a restore: it runs on from the template's build time | **Fixed** for creates and resumes through Differently (above); chrony with NTP in the template covers gateway wakes within about a minute. The KVM PTP clock does not carry the host's time under Azure's nested virtualization |
| The image's own `ENTRYPOINT` is not run: template mode runs the template's `entrypoint` (default `tail -f /dev/null`) | **Behaviour**; pass `entrypoint` when creating the template |
| The template builder pulls the source image anonymously (no pull secrets) | **Limitation**; copy private images to a registry the builder can reach without credentials, such as one on the KVM node's private address |
| Each KVM node caches converted templates up to a fixed 20 GiB, and evicted templates are not re-pulled (`RuntimeNotReady ... no committed restore set`) | **Limitation** of 1.2.0; keep one desktop-sized template (about 14 GB) per node and delete superseded templates |
| Port URLs (route scopes) never expire | **Limitation**; keep the gateway private or treat URLs as credentials |
| Pause takes minutes for a 4 GiB desktop | **Limitation** of 1.2.0 (full checkpoint, read twice, per pause); sparse templates cut it (above). Upstream changes that would cut it further are listed in the [research](../research/fast-sandbox-pause-time.md#remaining-ideas-that-need-an-upstream-change) |
| One template per pool; Differently shows the requested size, not the template's | **Not built yet** |

## Isolation, egress and credentials

- **Isolation is the runtime's.** Differently reports each pool's declared
  isolation in the trust report but does not enforce or detect it. The Docker
  and Kubernetes runtimes run containers that share the host kernel. gVisor on
  the Docker runtime puts a user-space kernel in between; only Fast Sandbox
  gives each sandbox a microVM. Declare what you deployed.
- **Egress is a pool setting.** `egress: none` or `allowlist` (with
  `egressAllow`) sends OpenSandbox's network policy with every sandbox, and
  the pool advertises `network.egress-control`. Docker and Kubernetes need the
  OpenSandbox server's `[egress] mode = "dns+nft"` and an egress sidecar.
  Before marking a new sandbox running, and when adopting one after a crash,
  Differently reads the sandbox's reported policy and verifies its rules.
  A DNS-only mode or a mismatch fails the sandbox. An unreadable policy
  goes through provisioning retries and cannot release an unchecked sandbox.
  The runtime creates the instance before it can report the policy. Its startup
  code may already have run. Failed instances are collected by reconciliation.
  Fast Sandbox uses its native per-sandbox policy report. This check runs at
  provisioning, without continuous monitoring of later runtime changes.
  The Docker check observed direct IPv4 access to a local HTTP peer with
  `egress: public` and a timeout with `egress: none`. Earlier Kubernetes
  checks covered deny-all and an allowlist. Empty or `public` sends no
  per-sandbox restrictions. Request `sandbox create --allow-egress none` to
  require a matching pool. Pools with unknown egress cannot satisfy that
  request. A pool setting that an adapter cannot apply is rejected, and an
  existing such pool is unavailable when its adapter is rebuilt. Per-request allowlists are
  [backlog E19](../backlog.md#e19-opensandbox-network-policy-and-egress).
- **The API key stays in the control plane.** It is sent only to the
  OpenSandbox server (as `OPEN-SANDBOX-API-KEY`, including through its
  proxy), never to tenants, sandboxes or logs, and appears in the trust report
  only as a reference. Anyone who can read the server's environment can use
  it. Whether OpenSandbox's Credential Vault could hold sandbox secrets is
  [backlog E20](../backlog.md#e20-credential-vault-evaluation).

## Upgrades

OpenSandbox's published spec has run ahead of the images its server deploys:
the spike found four differences between the 1.2 spec and `execd` v1.1.0,
all handled by the adapter and covered by its fake server tests. `execd`
`release-1.2.0` keeps line endings; set `lineEndings: kept` with it for
byte-exact output. Pin the
server and `execd` versions per pool, and run the live test against a
staging server on every OpenSandbox upgrade
([deploy/day-2.md](../deploy/day-2.md#opensandbox),
[backlog E21](../backlog.md#e21-opensandbox-version-pinning-and-upgrade-testing)).

## Verify

```bash
differently-server preflight --config config.yaml   # the credential reference resolves
differently admin pool list                         # the pool is healthy
differently sandbox create --pool opensandbox --wait
differently sandbox placement <id>
differently sandbox stop <id>                       # refused: unsupported_operation
differently admin trust-report                      # endpoint and isolation shown, credential only by reference
```

To check the adapter against a real OpenSandbox server, see
[test/opensandbox](../../test/opensandbox/README.md). The end-to-end suite
in `test/e2e` runs the real control plane and Postgres against a real
OpenSandbox server with the Docker runtime; see
[test/e2e/README.md](../../test/e2e/README.md) for what it checks and where
it passed.
