# Live check against a real OpenSandbox server

`compose.yaml` runs OpenSandbox's lifecycle server (release 1.2.0) with the
Docker runtime on any Docker host. `TestLiveOpenSandbox` then drives the
`opensandbox` adapter against it through the scenario in
`internal/adapters/opensandbox/recording_test.go`: create and idempotency,
listing, exec (exact output, argv, timeouts, streaming), files, pause and
resume, snapshot and fork, port endpoints, expiry, delete, and an image that
cannot be pulled. Each step checks the outcome expected for the runtime.

```bash
docker compose -f test/opensandbox/compose.yaml up -d
OPENSANDBOX_URL=http://localhost:8090/v1 go test -tags live -v -run TestLiveOpenSandbox ./internal/adapters/opensandbox/
docker compose -f test/opensandbox/compose.yaml down
```

For a server with the Kubernetes runtime, set its `OPENSANDBOX_API_KEY` and
`OPENSANDBOX_RUNTIME=kubernetes`, or `kubernetes-registry` when the
controller has a snapshot registry. `OPENSANDBOX_PORTS=signed` (with
`OPENSANDBOX_PORT_SCHEME`) checks signed gateway URLs, fetching one for real,
and `OPENSANDBOX_EGRESS_ALLOW=pypi.org` checks an egress allowlist. For
Fast Sandbox set `OPENSANDBOX_RUNTIME=fastsandbox` with
`OPENSANDBOX_TEMPLATE`, `OPENSANDBOX_POOL_CPU` and `OPENSANDBOX_POOL_MEMORY`
(the SandboxPool's size), `OPENSANDBOX_PORT_SCHEME=https` when its gateway
is behind TLS, and `OPENSANDBOX_GATEWAY_HOST` (the gateway's host:port,
which the recording replaces like the server's address).

## The whole path in one cluster, on kind

`cluster-check.sh` (`make opensandbox-cluster-check`, CI's `sandboxes on a
kind cluster` job) creates a kind cluster and runs what a cluster on a cloud
gets: `differently cloud opensandbox` installs OpenSandbox 1.2.0's
Kubernetes runtime from the charts built into the CLI, the same install
`differently cloud apply` runs with `runtime.opensandbox`, and copies its
API key to the chart's namespace. The chart and the server image come from
the checkout. It then checks that the `opensandbox` pool is healthy, that
`differently run` returns a command's output byte for byte, that a sandbox
on a pool with `egress: none` opens no connection out, and that a pod in
another namespace with a key for one project starts a sandbox through the
Service and is refused on an admin route. It needs docker (with buildx),
kind, helm, kubectl, curl, jq and go, and passed on 2026-12-10 on kind
(Kubernetes 1.37, arm64). It says nothing about a cloud's nodes, registries,
storage or network policy engine.

## Recordings, replayed without a server

Set `OPENSANDBOX_RECORD=<name>` and the run is saved to
`internal/adapters/opensandbox/testdata/recordings/<name>.json`: every
request path and every response body, with the API key and the server's
address removed. `TestReplayRecordings` serves those responses back from a
local listener and runs the same scenario on every `go test`, so the adapter
is checked against what real runtimes send, including how they fail, with no
server or cloud. Record again after an OpenSandbox upgrade:

```bash
OPENSANDBOX_URL=http://localhost:8090/v1 OPENSANDBOX_RECORD=docker-1.2.0 \
  OPENSANDBOX_HOST="Docker in Colima on Apple Silicon" \
  go test -tags live -count=1 -run TestLiveOpenSandbox ./internal/adapters/opensandbox/
```

| Recording | Runtime | Recorded on |
|---|---|---|
| `docker-1.2.0` | Docker, `execd` release-1.2.0 | Colima 0.10.3, arm64, 2026-10-29 |
| `docker-gvisor-1.2.0` | Docker with gVisor (`isolation: gvisor`), `runsc` release-20261221.0 with `--overlay2=none`; files under `/var/tmp`, because a fork lacks `/tmp` | GitHub-hosted Ubuntu runner, x86_64, 2026-12-22 (UTC) |
| `kubernetes-1.2.0` | Kubernetes (BatchSandbox), `execd` release-1.2.0, no snapshot registry | k3s v1.36.5 on Azure, x86_64, 2026-10-29 |
| `kubernetes-registry-1.2.0` | Kubernetes with a snapshot registry (`runtime: kubernetes`: stop/start, snapshots, fork), signed gateway port URLs and an egress allowlist | k3s v1.36.5 on Azure, x86_64, 2026-10-29 |
| `fastsandbox-1.2.0` | Fast Sandbox (Firecracker microVMs, template mode): pause and resume with memory, snapshot and fork, route-scope port URLs over HTTPS | Two-node k3s on Azure, Standard_D16s_v6 KVM node, nested KVM, 2026-10-29 |

The API key in `config.toml` is a test value. Sandboxes are Docker
containers on the same host, so this checks the API contract, not
isolation. The config is for a throwaway test host: it leaves
`publish_host` at OpenSandbox's default, so each sandbox's ports (two, from
40000 to 60000, with no authentication of their own) are published on every
interface of the Docker host; for a host that stays up, see
[bare-metal.md](../../docs/deploy/bare-metal.md#keep-sandbox-ports-off-public-interfaces).

Verified 2026-10-28 on Colima (`colima-differently`, arm64) with server
1.2.0 and `execd` v1.1.0: passes; sandbox creation 0.5–0.9 s. Re-verified
2026-10-28 with `execd` release-1.2.0 and `lineEndings: kept`: byte-exact
output and `renew-expiration`.

For the level-0 adapter conformance recording, run the live command above
with `OPENSANDBOX_SUITE=acid-level-0` and
`OPENSANDBOX_RECORD=acid-docker-1.2.0`. The seven checks use a fixed seed.
Use a disposable Docker runtime. The replay runs during ordinary Go tests.

## Real sandbox ingress and egress

For this local check, the CLI must be signed in to a Differently server with
two private OpenSandbox Docker pools on the same Docker daemon as the peer.
Configure both with `image: busybox:1.37.0`, an API key and the server proxy.
Set `egress: public` on one and `egress: none` on the other. Load BusyBox
and the server, execd and egress images for OpenSandbox 1.2.0 on that daemon.

```bash
python3 test/opensandbox/traffic-check.py --public-pool public --none-pool none
```

The test starts an HTTP peer on the Docker bridge, fetches its marker from
the public sandbox and checks for a timeout from the restricted sandbox at
the same IPv4 address. Both sandboxes then serve a marker through
`sandbox open` on loopback. It deletes the sandboxes and peer at the end.
Set `DIFFERENTLY_CLI` to select a local CLI binary.

To check the failure path on a disposable instance, restart its OpenSandbox
server with `[egress] mode = "dns"` and run
`differently sandbox create --pool none --allow-egress none --wait`. The
expected result is exit 1 and a failed sandbox naming the runtime mode.
Restore `dns+nft` before repeating the traffic check.

## The same path on GKE, December 10, 2026

Run by hand with the CLI built from the `v0.1.0-rc.11` tag and the chart and
published server image of that release, in a Google Cloud project that held
nothing else. It has not been repeated.

- **The cluster.** `differently cloud apply` with `runtime.opensandbox` and
  two nodes in `us-central1-a` took 14 minutes: the state bucket, network,
  node service account, GKE 1.36.4 with two `e2-standard-4` nodes on
  Container-Optimized OS, then OpenSandbox 1.2.0. A second `cloud diff` said
  "Nothing to do". The default StorageClass was `standard-rwo`.
- **The key and the chart.** `differently cloud opensandbox --context CONTEXT
  --key-namespace differently --yes` found the runtime and copied its key.
  The chart installed with `opensandbox.existingSecret`, `lineEndings=kept`
  and `egress=none`; its claim was bound and the pool `opensandbox` was
  healthy within 30 seconds.
- **Sandboxes.** `differently run -- sh -c 'echo ok; printf no-newline'`
  returned exactly `ok\nno-newline` in 18 seconds, a second run took 16.
  A sandbox pod had two containers, `sandbox` and `egress`, both ready, so
  OpenSandbox's egress sidecar starts on Container-Optimized OS.
- **`egress: none`.** A sandbox opened no connection to `1.1.1.1:443` or to
  the metadata address `169.254.169.254:80`.
- **`egress: public`.** A sandbox reached both. The metadata address is
  answered by GKE's metadata server: the account it names is the cluster's
  workload identity pool, not the node's service account, it hands out a
  token for the sandbox pod's own Kubernetes service account
  (`opensandbox/default`, which has no role in the project), and it does not
  serve the node's `kube-env`. Grant that identity nothing.
- **`helm test`** passed, and a pod in another namespace with a key for one
  project started a sandbox, ran a command in it and was refused with 403 on
  an admin route. No sandbox was left behind.
- **Teardown.** `helm uninstall`, deleting the claim, then
  `differently cloud destroy gcp` with its review value took 10 minutes and
  removed the cluster, network, node service account and state bucket; the
  project was checked afterwards and held no cluster, disk, address or
  bucket.

Not run there: the end-to-end suite, the install wizard's deploy, a node
drain, snapshots and port URLs, and what a sandbox with `egress: public`
reaches inside the cluster.

## Stop, start, snapshots and fork on GKE, December 10, 2026

Run by hand with the CLI built from the branch that adds the snapshot
registry, and the chart with the published server image of `v0.1.0-rc.11`,
in a Google Cloud project that held nothing else. It has not been repeated.

- **The cluster.** `differently cloud apply` took 13 minutes and created,
  beside what the run above lists, the Artifact Registry repository
  `differently-snapshots`, the service account that pushes to it and their
  rights. The install's first run of the job `opensandbox-snapshot-token`
  finished in 15 seconds and wrote Secret `opensandbox-snapshot-push`; the
  controller ran with `--snapshot-registry` and `--snapshot-push-secret`.
- **The pool.** With `opensandbox.features` left empty,
  `differently capabilities` listed `lifecycle.stop-start`,
  `persistence.disk`, `snapshots.disk` and `fork`.
- **Stop and start.** A sandbox wrote a file and was stopped: 26 seconds the
  first time, 9 the second. OpenSandbox's commit job pushed the disk from a
  node on Container-Optimized OS, and the pod was gone. Start took 5 to 6
  seconds, the pod ran the image from Artifact Registry, pulled as the node,
  and the file was there. A second stop and start kept a second line.
- **Snapshot and fork.** A disk snapshot was ready in 9 seconds, and a fork
  of the sandbox, 9 seconds, held the file.
- **Renewal.** The scheduled job ran at the next quarter hour, in 4
  seconds, and replaced the Secret; a stop and start around it worked.
- **What stays.** The repository held the images of every stop and snapshot
  after the sandboxes were deleted.
- **Teardown.** `differently cloud destroy gcp` deleted the repository with
  its images, the accounts, the cluster and the network. This machine's
  connection dropped twice during it, and running the same command again
  each time finished the job; the project was checked afterwards and held
  no cluster, disk, repository, service account or bucket of the run.

Not run: a stop more than an hour after the renewals end (what a stopped
job would cause), a sandbox larger than a few megabytes of changes,
a stop while the node is replaced, and the end-to-end suite.
