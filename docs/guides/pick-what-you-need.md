# Pick what you need

Differently is modular. The smallest setup is one server and one place to
run sandboxes. Everything else is off, or not installed, until you want it.
Start at the top, stop at the first setup that solves your problem, and come
back when a new need appears.

One server needs no database and no Kubernetes.

With the CLI [installed](quickstart.md#1-install), `differently up` makes the
second or third row below for you. It asks whether your code may run at a
provider and whether you trust it, shows what it will create and what costs
money, and runs a first sandbox. There is no config file to write. For code
you do not trust it uses Freestyle, and never a plain container. In releases
after `v0.1.0-rc.13` it can also use
[gVisor on your Linux machine](../deploy/docker.md#with-one-command), once you
have installed that. `up` itself is in releases after `v0.1.0-rc.12`, and
[its page](../deploy/one-server.md#with-one-command) says what it makes.

## 1. Start with one of these

| You want to | Set up | It takes | Not good for |
|---|---|---|---|
| Try it | [The CLI](quickstart.md), then `differently run -- echo hello` | One install command | Code you do not trust: dev mode has no isolation |
| Get isolated sandboxes with nothing to operate but one server | [One server and a provider account](../deploy/one-server.md): a microVM each at Freestyle, a container each at Daytona by default | One process and the provider's key | Code or data that must stay on your infrastructure |
| Keep sandboxes on a machine of yours | [One Docker host](../deploy/docker.md) | One Linux machine and one Compose file. For code you do not trust, also [gVisor](../deploy/docker.md#for-code-you-do-not-trust-gvisor) | Code you do not trust, until gVisor is on: plain containers share the machine's kernel and can reach each other |
| Keep sandboxes on your own servers, for a team | [One Linux VM](../deploy/single-vm.md), or [a cluster you have](../deploy/kubernetes.md) | A VM or a cluster, with OpenSandbox beside the server | Surviving the loss of the machine, until you add replicas |

**Running code you do not trust, such as code an AI wrote?** Do not use plain
containers. From the least to operate to the strongest boundary of your own:

- **A Freestyle pool**: a microVM for each sandbox, in Freestyle's cloud.
- **[gVisor on one Docker host](../deploy/docker.md#for-code-you-do-not-trust-gvisor)**:
  your machine, no KVM. gVisor stands between the code and the machine's
  kernel, and network rules keep sandboxes from each other, the machine and
  private networks. It is not a microVM, and it has no snapshots or fork.
  In releases after `v0.1.0-rc.12`. In releases after `v0.1.0-rc.13`,
  `differently up --where here --code untrusted` sets it up once `runsc` is
  installed.
- **[Fast Sandbox microVMs](opensandbox-pools.md#fast-sandbox-runtime-microvms-pause-with-memory-native-idle)**:
  your machines, with KVM and a cluster.

## 2. Add a piece when you need it

| When this happens | Add | It takes | Until then |
|---|---|---|---|
| You want a second provider, or a way out of the first | [Another pool](keys-and-providers.md) and a policy that allows it | That provider's key | One pool is enough |
| Your own machines fill up | [Overflow](hybrid-overflow.md) to an approved provider | A provider pool and one policy setting | Sandboxes wait in a queue for a free slot |
| Several teams share it | [Organizations, projects, keys and quotas](organization-onboarding.md) | Nothing to install: they are in the server | One organization and one project |
| Sessions must come back later, or start from a saved disk | [Stop and start, snapshots and fork](sandbox-choices.md) | A runtime that has them. On Kubernetes, a snapshot registry | Sandboxes are created, used and deleted |
| Files must outlive a sandbox or change provider | [Portable workspaces](workspaces.md) | A bucket of yours | Files go with the sandbox |
| A sandbox must answer at a URL | [Port URLs](sandbox-choices.md) | Freestyle or Daytona, or OpenSandbox's ingress gateway with DNS and TLS | Commands and files go through the API |
| You start running code you do not trust | [gVisor and the network block](../deploy/docker.md#for-code-you-do-not-trust-gvisor) on your Docker host, or microVMs, the next row | The `runsc` package and one setting, in releases after `v0.1.0-rc.12`. No KVM | Plain containers, for code you trust |
| Each sandbox needs its own kernel | [MicroVMs](sandbox-choices.md) | A Freestyle pool, or machines with KVM | Containers |
| The API must survive the loss of a machine | [Several replicas](../deploy/kubernetes.md) | Kubernetes and **Postgres. This is the first setup that needs a database** | One server that keeps its records in files or SQLite |
| You want the setup reviewed in git | [A setup file](setup-file.md) with `differently diff` and `apply` | One file in your repository | The CLI and the API |
| You need a cluster to run all this on | [`differently cloud apply`](infrastructure-file.md) on AWS, Google Cloud or Azure | A cloud account | A machine or a cluster you have |
| The application around the sandboxes needs deploying too | [An application stack](../stacks/deploy.md) | Its Helm chart and a cloud account | Deploy it as you do today |

No row depends on the rows above it, except where it says so. Adding one
does not change the code that calls the sandbox API.

## 3. Three examples

### One developer, one product, code an AI wrote

*"My app runs scripts a model writes. I want to start small and be free to
move later."*

One server and a Freestyle account. Each sandbox is a microVM, with no
internet access unless you turn it on. [The setup](../deploy/one-server.md)
is one process, and `differently up` makes it.

They do not need Docker, Kubernetes, Postgres, OpenSandbox, quotas or the
setup file. The next piece would be a private pool, on the day a customer
asks that code stay in-house. If they were sure they would never move, they
could [call Freestyle directly](#when-you-do-not-need-differently-yet).

### A startup outgrowing one provider

*"We are on Daytona. Prices and limits change, and we want a way out."*

One server with the Daytona account they already have. Their code moves once,
from Daytona's SDK to Differently's API. Then they add a second pool, their
own OpenSandbox or Freestyle, and send new sandboxes to it with one command:

```bash
differently admin pool use NAME    # add --approve-external for a provider your policy does not name yet
```

Sandboxes and snapshots that exist stay with the provider that made them, so
they build their base image on each provider and give it
[one name](baselines.md).

They do not need Kubernetes or Postgres, and they do not have to leave
Daytona.

### An enterprise whose code may not leave

*"Five teams, nothing may leave our network, and it has to stay up."*

A Kubernetes cluster they run, OpenSandbox in it, and Differently's chart
with three replicas and a Postgres inside the network. Policy stays at its
default, private pools only. Each team gets an organization with its own
keys and quotas. Where the code is not trusted, the pool runs microVMs on
KVM nodes.

What stays up, and what does not:

- **The API** survives the loss of a machine that runs a replica. The cluster's
  own control plane and Postgres must be replicated too, which is theirs to
  set up.
- **A sandbox on a machine that dies is lost.** Work that matters goes in a
  [workspace](workspaces.md) or out through the API.
- **The OpenSandbox server** is one more thing that can fail. While it is
  down, no sandbox on its pool can be created or reached. Restarting it with
  sandboxes running, and draining a node, have not been tested
  ([the list](../reliability-and-performance.md)).

Set the pool's `egress` to `none` so sandboxes reach nothing outside, and
back it with the firewall. MicroVMs have run on Azure with one KVM node, and
not on bare metal, so try them on your machines first
([what has run where](sandbox-choices.md)).

They do not need an external provider, `differently cloud apply` or
application stacks.

## When you do not need Differently yet

One team, one provider and no plan to change either: call the provider
directly. Differently earns its place when you want to be free to change
provider, when a second team or a second backend arrives, or when someone
asks who may create a sandbox and where each one ran.

## If you are an agent helping someone choose

Ask only what the person has not said:

1. May the code and its data run in a provider's cloud, or must they stay on
   the person's infrastructure?
2. Is the code trusted? Code a model wrote, or a customer sent, is not.
3. Do sessions have to come back later?
4. Does anything outside need to open a port in a sandbox?
5. Is it one team or several, and must the API survive the loss of a
   machine?

Then answer in this order:

1. **The smallest setup** from the first table that meets what they said,
   plus only the rows of the second table they asked for.
2. **What it takes**: every process, account and machine, and nothing else.
3. **What they do not need**, by name. Say it about Postgres, Kubernetes
   and application stacks unless a need above calls for them.
4. **The next piece**, and the event that would call for it.

`differently up` makes the provider setup and the Docker host setup. Run it
without `--yes` first and show the person its plan. Add `--yes` and, at a
provider, `--accept-cost` only when they have agreed to it.

Do not list what else Differently can do unless they ask. Before you
promise a feature, check [what each choice gives](sandbox-choices.md), which
also says what has run where.
