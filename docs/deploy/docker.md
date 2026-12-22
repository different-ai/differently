# One Docker host

The real stack on any machine that runs Docker, from published images: an
[OpenSandbox](https://github.com/opensandbox-group/OpenSandbox) server with
its Docker runtime, and the Differently control plane. You download one
file. There is no clone, no Go, no build and no database to run: Differently
keeps its records in a Docker volume. Every sandbox is a real container on
that host.

It is the step after the [quickstart](../guides/quickstart.md)'s dev mode,
which has no isolation, and before a server for a team
([one Linux VM](single-vm.md) or [Kubernetes](kubernetes.md)).

> **What has run.** CI starts this file on a GitHub-hosted Ubuntu runner,
> follows the steps below and creates, uses and deletes one sandbox: with
> the server image built from the pull request, on every pull request that
> changes code (`docker host stack (built image)` in
> `.github/workflows/ci.yml`), and with the published image this file names,
> each night and on request (`.github/workflows/deep.yml`). First run 2026-11-18, x86_64,
> Docker Engine 29.4.2 and Compose 5.1.3: the start took 17 s including the
> pulls, and creating the first sandbox, running `echo hello` in it and
> deleting it took 9 s. Those times are from the stack as it was through
> `0.1.0-alpha.7`, with a Postgres container; since `0.1.0-alpha.8` it has
> none, and the times have not been taken again. The stack without Postgres
> ran on arm64 Colima on 2026-11-30 with a checkout-built candidate image,
> the default bridge-only binding, and persistent file and SQLite stores.
> The alpha.9 upgrade rehearsal retained a running sandbox and its files.
> It has not been run on Docker Desktop, on rootless Docker or on Podman.
> CI stops after the first sandbox, a recreation of the containers and the
> backup command: the other sections from
> [Use it from your machine](#use-it-from-your-machine) on describe how
> Compose and the server behave and have not been run on this stack.

Know what you are getting:

- As downloaded, sandboxes are plain containers on Docker's default bridge
  network. They share the host's kernel, and each can reach the others, the
  host's own services, the cloud's metadata address and the internet.
- That includes each other's control port, which has no authentication: code
  in one sandbox can run commands in another, whatever organization or
  project either belongs to. Tested on 2026-12-21: it does. Use the stack
  this way to try the real thing and for code you trust.
- For code you do not trust, such as code an AI wrote, turn on
  [gVisor and the network block](#for-code-you-do-not-trust-gvisor) before
  you create sandboxes. It needs one more package on the host and no KVM.
- The OpenSandbox container holds the Docker socket, so whoever controls it
  controls this Docker host. Do not run this next to containers that must
  stay out of its reach.

You need a Linux host with Docker Engine 25 or newer and Docker Compose
2.23.1 or newer (`docker compose version`), and about 1 GB of disk for the
four images it pulls. On macOS or Windows, read
[Docker in a VM](#docker-in-a-vm-colima-docker-desktop) first.

`differently up --where here --code trusted` does the steps below for you, on
a machine that has the [CLI](../guides/quickstart.md#1-install). It is in
releases after `v0.1.0-rc.12`. With `--code untrusted`, in releases after
`v0.1.0-rc.13`, it makes the [gVisor setup](#with-one-command) instead. It
writes this page's Compose file and a new `.env` to `~/.differently/up`, starts the stack under the Compose project
`differently-up`, and runs a first sandbox. It leaves a stack you started by
hand alone, and refuses to make a second one beside it. Run it again to start
what is stopped. `differently up stop` keeps the records, and
`differently up stop --delete-data` deletes them. To change a setting on
this page, edit `~/.differently/up/.env` and run
`docker compose up -d --force-recreate` in that folder. The exception is
`COMPOSE_PROFILES`: `up` refuses a setup whose value changed, because
sandboxes keep the runtime they were created with. CI runs `up` on a
GitHub-hosted Ubuntu runner (`test/up/check.sh`).

## 1. Download the file

```bash
mkdir differently && cd differently
curl -fsSLO https://different-ai.github.io/differently/compose.yaml
```

It is [`deploy/compose/compose.yaml`](../../deploy/compose/compose.yaml) from
the repository. Both config files it needs are inside it.

## 2. Create the secrets

The file contains no credentials, and `docker compose` refuses to start it
until three values exist in a file named `.env` beside it. Create them once.
The commands write nothing if `.env` is already there or if Docker cannot
run the image:

<!-- test/compose/check.sh runs the next block -->
```bash
img=ghcr.io/different-ai/differently-server:0.1.0-rc.12
if [ -e .env ]; then
  echo "Keeping the .env that is already here: it holds the only copy of this stack's secrets."
elif docker run --rm $img version >/dev/null; then
  (umask 077 && cat > .env <<EOF
DIFFERENTLY_BOOTSTRAP_TOKEN=$(docker run --rm $img token)
DIFFERENTLY_SECRETS_KEY=$(docker run --rm $img secrets-key)
OPENSANDBOX_API_KEY=$(docker run --rm $img token)
EOF
  )
fi
```

| Value | What it is |
|---|---|
| `DIFFERENTLY_BOOTSTRAP_TOKEN` | Your operator key: the CLI, the API and the dashboard accept it |
| `DIFFERENTLY_SECRETS_KEY` | Seals provider credentials you store in Differently later |
| `OPENSANDBOX_API_KEY` | The key Differently uses to call OpenSandbox |

`token` prints a new random value on every run; the OpenSandbox key uses it
too. The file is created readable by you alone, and an `.env` that is
already there is never replaced: a new secrets key would not open the
provider credentials sealed with the first one. Keep `.env` with the stack
and out of version control.

## 3. Start it

```bash
docker compose up -d --wait
```

The first start pulls one more image, OpenSandbox; step 2 already pulled
the server's. The command returns when both are healthy.

## 4. Run a first sandbox

The server image contains the CLI, and the container already has the
operator key, so nothing needs installing:

```bash
docker compose exec server differently doctor
```

```text
[ok  ] server http://localhost:8080 reachable (version ..., installation inst_...)
[ok  ] authenticated as key... (scopes [admin])
[ok  ] pool opensandbox (private): healthy
```

Create an organization. It comes with a project, and the answer shows the
project's `id` (`prj_...`):

```bash
docker compose exec server differently admin org create my-team
```

Create a sandbox in that project, run a command in it, and delete it. The
first one takes longer, because OpenSandbox pulls the sandbox image
(`debian:bookworm-slim`) and its `execd` image:

```bash
docker compose exec server differently --project <project-id> sandbox create --wait
docker compose exec server differently sandbox exec <sandbox-id> -- echo hello
docker compose exec server differently sandbox delete <sandbox-id>
```

While a sandbox runs, `docker ps` shows it as a container of its own.

## For code you do not trust: gVisor

One setting runs every sandbox under [gVisor](https://gvisor.dev/) and cuts
it off from the network. The machine does not need KVM. It must be a Linux
host with nftables, and you need root on it once.

> **In releases after `v0.1.0-rc.12`.** The server in that release
> does not know the setting and refuses to start with it. Until the next one,
> build the server image from a checkout of `pre-release` with
> `docker build -f build/server.Dockerfile -t differently-local:dev .`,
> then put `DIFFERENTLY_IMAGE=differently-local` and
> `DIFFERENTLY_VERSION=dev` in `.env`, or export both before
> `differently up`.

Step 1 is yours to do. In releases after `v0.1.0-rc.13`, `differently up`
does the rest, as [described below](#with-one-command). Or do steps 2 and 3
by hand.

**1. Install gVisor's `runsc`** and register it with Docker. This is for
Debian and Ubuntu; gVisor's guide has
[other systems](https://gvisor.dev/docs/user_guide/install/). The last
command restarts Docker, which stops the containers running on this host:

<!-- test/compose/check.sh --runsc-install prints the next block -->
```bash
curl -fsSL https://gvisor.dev/archive.key | sudo gpg --dearmor -o /usr/share/keyrings/gvisor-archive-keyring.gpg
echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/gvisor-archive-keyring.gpg] https://storage.googleapis.com/gvisor/releases release main" |
  sudo tee /etc/apt/sources.list.d/gvisor.list
sudo apt-get update && sudo apt-get install -y runsc
sudo runsc install
sudo systemctl restart docker
```

**2. Turn it on.** Delete the sandboxes you have first: a sandbox keeps the
runtime it was created with, so an older one stays a plain container.

```bash
echo 'COMPOSE_PROFILES=gvisor' >> .env
docker compose up -d --wait
```

If `runsc` is missing, or a check container finds that it can reach the host,
OpenSandbox does not start. The sandboxes' network and the rules have fixed
names, so a machine can have one such stack.

**3. See that it is on.** Create a sandbox as in
[step 4](#4-run-a-first-sandbox) and ask for its kernel:

```bash
docker compose exec server differently sandbox exec <sandbox-id> -- cat /proc/version
```

It answers `Linux version 4.19.0-gvisor`. `differently capabilities` lists
`isolation.gvisor` for the pool, and a request can insist on it:
`sandbox create --capability isolation.gvisor`.

### With one command

After step 1, on a machine that has no Differently stack yet:

```bash
differently up --where here --code untrusted
```

It is in releases after `v0.1.0-rc.13`; before that, `up` refuses code you do
not trust on your own machine. It shows a plan and waits for your yes. Then it writes `COMPOSE_PROFILES=gvisor` to the new
`~/.differently/up/.env`, starts the stack, and creates a first sandbox that
must have `isolation.gvisor`, so it is refused rather than run in a plain
container. `up` never runs `sudo`.

- **It refuses** when Docker has no runtime named `runsc`, when this is not a
  Linux host, when the server image is too old, and when the machine already
  has a gVisor stack. If gVisor or the network block does not work, the
  start fails and `up` says which.
- **A setup made for trusted code stays one.** To change, delete its
  sandboxes, run `differently up stop --delete-data`, then `up` again. That
  deletes its records too.
- **The internet is off.** To allow it, add the line
  [below](#give-sandboxes-the-internet-or-not) to `~/.differently/up/.env`,
  then run `differently up stop` and `differently up`.
- **`differently up stop --delete-data` leaves the network rules** until the
  machine restarts. It prints the [two commands](#turn-it-off) that remove them.

### Give sandboxes the internet, or not

Sandboxes have no internet access until you choose it. To allow it, name the
DNS resolver they should ask:

```bash
echo 'SANDBOX_INTERNET_DNS=1.1.1.1' >> .env
docker compose up -d --wait
```

This is one choice for the whole pool. Sandboxes can then connect to any
public address, so code in one can send out whatever it can read. The other
sandboxes, the host and private networks stay blocked. The resolver must be
a public address, because private ones are blocked too. The setting reaches
the DNS of new sandboxes only, and their image must run as root; delete the
ones made before it. Removing the setting stops new connections; one that is
already open continues until it ends or you delete the sandbox.

### What protects what

| | What it does | What it does not do |
|---|---|---|
| **gVisor** | Answers the sandbox's system calls from a kernel of its own that runs as an ordinary program, so code in the sandbox does not call the host's kernel directly | It is not a virtual machine, and a flaw in gVisor itself is still a way out. It does not block any network path: without the rules below, a gVisor sandbox reached everything a plain container does |
| **The network block** (`sandbox-firewall`) | Drops connections from a sandbox to other sandboxes, this host, the other containers, private and link-local addresses, cloud metadata and, unless you allow it, the internet. The rules are nftables on the host, outside the sandbox, and are put back if something flushes them | It does not filter by host name. With internet on, it does not stop access to your own services that have public addresses. It does not block programs on this host, or its other containers, from connecting to a sandbox |

What nothing here does: the disk a sandbox writes has no limit, OpenSandbox
still holds the Docker socket, and side channels between programs on one
processor remain. For a sandbox with a kernel behind hardware virtualization,
use a [microVM pool](../guides/opensandbox-pools.md#fast-sandbox-runtime-microvms-pause-with-memory-native-idle)
or Freestyle.

### What you lose

- **Snapshots and fork.** The pool does not offer them. OpenSandbox refuses
  them under gVisor's normal settings. With
  `sudo runsc install -- --overlay2=none` they work, but the copy lacks what
  was in `/tmp`, which gVisor keeps in memory. If that suits you, add
  `features: exec,exec.stream,files,lifecycle.pause-resume,snapshots.disk,fork`
  to the pool's `config` in the Compose file.
- **Egress rules by host name.** OpenSandbox's `egress` setting does not work
  under gVisor, so the pool refuses it and never offers
  `network.egress-control`. A request with `--allow-egress` is not placed
  here, even with the internet blocked: Differently cannot see the host's
  rules, so it reports the pool's egress as unknown.
- **Some speed and compatibility.** gVisor does not implement every system
  call, and programs that make many of them run slower. Not measured here.

### What has run

On GitHub-hosted Ubuntu runners (x86_64, Docker Engine 29.4.2, `runsc`
release-20261221.0) on 2026-12-21, and in CI on every pull request that
changes code: this file with `COMPOSE_PROFILES=gvisor`, commands with their
output and exit codes, files, pause and resume with a process kept, delete,
and connection attempts from inside a sandbox to another sandbox, its control
port, the host, both of the stack's containers, metadata, a private address
and the internet, with internet access off and on. CI also runs
`differently up --where here --code untrusted` there: the first sandbox, the
kernel it sees, the internet off and then on, stop, start and delete. Run by hand there, not in
CI: turning gVisor on in a running stack, a restart of Docker, a missing
`runsc`, and snapshots and fork with `--overlay2=none`. Nobody has tried to break
out of gVisor for this page. Not run: arm64, a reboot of the host, Colima,
Docker Desktop, rootless Docker, Podman, and hosts with `firewalld` or `ufw`
on.

### Turn it off

Delete the sandboxes, remove the two settings from `.env`, and run
`docker compose up -d --wait --remove-orphans`. The rules match only the
sandboxes' own network, and stay until you remove them or reboot:

```bash
sudo nft delete table inet differently_sandboxes
sudo nft delete table bridge differently_sandboxes
```

## Use it from your machine

The API is at <http://localhost:8080> and the dashboard at
<http://localhost:8080/dashboard/>; sign in with the token in `.env`. With
the CLI [installed](../guides/quickstart.md#1-install):

```bash
export DIFFERENTLY_URL=http://localhost:8080
export DIFFERENTLY_API_KEY="$(sed -n 's/^DIFFERENTLY_BOOTSTRAP_TOKEN=//p' .env)"
export DIFFERENTLY_PROJECT=<project-id>
differently doctor
differently sandbox create --wait
```

The [quickstart's longer tour](../guides/quickstart.md#a-longer-tour) and the
SDKs work the same against this stack. The operator key can do everything,
so give applications a key limited to one project:
[organization onboarding](../guides/organization-onboarding.md). A key
limits what its holder can ask the API for. It does not keep plain
containers apart: as said at the top, code in one sandbox can run commands in
a sandbox of another project, unless you turn on
[gVisor and the network block](#for-code-you-do-not-trust-gvisor).

From another machine, tunnel to it (`ssh -L 8080:localhost:8080 <host>`)
instead of publishing the port. To serve a team, put a TLS proxy in front of
it, as in [One Linux VM](single-vm.md#5-optional-https-for-your-team).

## What the host exposes

| What | Where | Why |
|---|---|---|
| The API and dashboard | `127.0.0.1:8080` | Every request needs a key, but nothing outside the host needs it yet |
| The OpenSandbox API, `/metrics` (port 9091 in the `server` container) | Not published | Only the stack's own containers use them |
| Each sandbox's control ports, two per sandbox from 40000 to 60000 | The gateway address of Docker's default bridge, `172.17.0.1` | OpenSandbox reaches sandboxes through them. They have no authentication of their own, so this file does not publish them on every interface |

OpenSandbox's own default publishes sandbox ports on every interface; this
file narrows that to the bridge gateway. That address is not loopback.
Whether another machine can reach those ports through it depends on the
host's forwarding and firewall rules, which has not been tested, so keep
ports 40000 to 60000 closed to other machines yourself.

If your Docker's default bridge has another address,
Docker cannot publish on `172.17.0.1` and sandboxes fail to start. Find the
right one and add it to `.env`:

```bash
docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}'
# then, in .env:  SANDBOX_BRIDGE_GATEWAY=<that address>
```

### Docker in a VM (Colima, Docker Desktop)

OpenSandbox reaches sandbox ports through the Docker bridge inside the VM.
Compose maps `host.docker.internal` in the OpenSandbox container to
`SANDBOX_BRIDGE_GATEWAY` and publishes sandbox ports on that address by default.
On an installation upgrading from alpha.9, remove an old
`SANDBOX_PUBLISH_HOST=0.0.0.0` setting to use this bridge-only binding.
Docker Desktop remains unverified.

## Settings

Add these to `.env`, then run `docker compose up -d --force-recreate`:

| Variable | Default | Meaning |
|---|---|---|
| `DIFFERENTLY_VERSION` | `0.1.0-rc.12` | Image tag of the control plane: a [release](https://github.com/different-ai/differently/releases)'s version without its leading `v` |
| `DIFFERENTLY_IMAGE` | `ghcr.io/different-ai/differently-server` | Image repository, for a mirror or your own build |
| `DIFFERENTLY_BIND` | `127.0.0.1` | Host address the API is published on |
| `DIFFERENTLY_PORT` | `8080` | Host port of the API |
| `SANDBOX_BRIDGE_GATEWAY` | `172.17.0.1` | Docker host bridge gateway used by OpenSandbox to reach sandbox ports |
| `COMPOSE_PROFILES` | none | `gvisor` runs sandboxes [under gVisor, with the network block](#for-code-you-do-not-trust-gvisor) |
| `SANDBOX_INTERNET_DNS` | none | With gVisor: allows the public internet, and is the address of the resolver sandboxes ask |
| `SANDBOX_PUBLISH_HOST` | value of `SANDBOX_BRIDGE_GATEWAY` | Host address sandbox ports are published on |

A variable exported in your shell wins over the same name in `.env`. The
[install script](../guides/quickstart.md#1-install) reads
`DIFFERENTLY_VERSION` too, written with the `v`. If that is still exported,
Compose asks for an image tag that does not exist and the pull fails:
`unset DIFFERENTLY_VERSION` first.

The control plane's config (the pool, the profiles `small` and `medium`, a
one-hour default lifetime, `external: never`) is the `differently` entry
under `configs:` in the file. Edit it there and run
`docker compose up -d --force-recreate`, which recreates both
containers. [OpenSandbox pools](../guides/opensandbox-pools.md) lists the
pool options.

## Keep it running

- **Restart.** Every container restarts with Docker, so the stack comes
  back after a reboot. `docker compose stop` and `docker compose up -d` stop
  and start it by hand.
- **Where the records are.** Organizations, keys, sandbox records and the
  audit chain are files in the `differently-data` volume, written by the
  [file store](../adapters/stores.md#the-file-driver). One server uses them;
  for several replicas, use Postgres on [Kubernetes](kubernetes.md).
- **Upgrade.** Set `DIFFERENTLY_VERSION` in `.env` (or download the file
  again), then `docker compose pull && docker compose up -d`. The volume
  stays. A stack installed from a file older than `0.1.0-alpha.8` keeps its
  records in Postgres: see [From a stack with Postgres](#from-a-stack-with-postgres).
- **Back up.** Stop the server, copy its data directory out, start it again,
  and keep a copy of `.env`:
  `docker compose stop server && docker compose cp server:/var/lib/differently ./differently-backup && docker compose start server`.
- **Remove.** Delete your sandboxes first: they are containers beside the
  stack, not part of it, so `docker compose down` leaves them running.
  Then `docker compose down` keeps the records, and
  `docker compose down -v` deletes them.

### From a stack with Postgres

Through `0.1.0-alpha.7` this file started a Postgres container and kept the
records there. To change drivers while preserving those records, use a server
build that includes `store-copy` (introduced after alpha.9). Stop the
Differently server, keep its Postgres running, and follow the
[offline copy procedure](day-2.md#copy-an-offline-installation-to-another-store).
Pass the old database config as the source and mount a new persistent data
volume for the file or SQLite destination. Keep the sealing key, verify the
new installation, and retain the old volume for recovery.

The published alpha.9 image still supports the following choices.

- **Keep the records.** Keep the `compose.yaml` you have and change only the
  version: `DIFFERENTLY_VERSION=0.1.0-rc.12` in `.env`, then
  `docker compose pull && docker compose up -d`. Postgres remains a store
  the server supports.
- **Start again without Postgres.** Delete your sandboxes, run
  `docker compose down -v` with the old file, download the new file, and
  follow this page from step 2 with a new `.env`. Organizations, keys and
  the audit chain start empty.

Do not start the new file over the old one in the same directory: Compose
would leave the Postgres container running as an orphan and the server would
start on an empty store, with the old records out of sight.

## If something fails

| What you see | Cause |
|---|---|
| `required variable ... is missing a value: create .env first` | Step 2 has not run in this directory, or an `.env` without the three values was there first and step 2 kept it: move it away, run step 2, then add your settings back |
| `docker compose` rejects the file: `start_interval`, or the `content` of a config | Docker Engine older than 25, or Docker Compose older than 2.23.1 |
| The `server` image cannot be pulled because its tag does not exist | `DIFFERENTLY_VERSION` has a leading `v`, usually exported for the install script: `unset DIFFERENTLY_VERSION` |
| The `server` container cannot publish port 8080 | Something else uses it: set `DIFFERENTLY_PORT` |
| A sandbox fails to start with a Docker error about publishing a port | Another bridge address: set `SANDBOX_PUBLISH_HOST` as above |
| The stack is healthy but a sandbox never becomes ready | OpenSandbox cannot reach the sandbox's published ports. On Colima or Docker Desktop, see [Docker in a VM](#docker-in-a-vm-colima-docker-desktop). On Linux, a firewall that denies incoming connections by default, such as ufw, may block the stack's containers from reaching ports 40000 to 60000 on the bridge gateway. Check the host firewall separately |
| `unknown or invalid runtime name: runsc` | `COMPOSE_PROFILES=gvisor` is set and Docker does not know `runsc`: [install it](#for-code-you-do-not-trust-gvisor) and restart Docker |
| `differently up` says `isolation-changed` | `COMPOSE_PROFILES` in `~/.differently/up/.env` is not what `up` wrote: put it back, or [start over](#with-one-command) |
| `sandbox-check` fails | It says what it could reach, or that it does not run under gVisor: `docker compose logs sandbox-check sandbox-firewall` |
| The `server` container exits and its log says the file store cannot write `/var/lib/differently/store` | The `differently-data` volume belongs to another user, usually because it was created by hand or by an image older than `0.1.0-alpha.8`: remove the volume (`docker compose down -v`) and start again |

`docker compose logs server` and `docker compose logs opensandbox-server`
show the rest.
