# One server and a provider account

The smallest setup that isolates sandboxes: one `differently-server` process
and an account at Freestyle or Daytona. There is no database, no Kubernetes,
no Docker and no sandbox runtime of your own to run.

Choose it when you already use one of these providers and want to be free to
change, or when you want sandboxes today and may bring them onto your own
infrastructure later. Your code calls Differently from the first day, so the
later move is a change of pool, not a change of code.

Know what you are getting:

- **The sandboxes run in the provider's cloud**, not on your infrastructure.
  When code or data must stay with you, start with
  [one Docker host](docker.md) or a [private pool](../guides/opensandbox-pools.md)
  instead.
- **Freestyle gives each sandbox a microVM. Daytona's default gives a
  container.** For code you do not trust, use Freestyle, or on your own
  machine [gVisor](docker.md#for-code-you-do-not-trust-gvisor) or a microVM
  pool ([what each choice gives](../guides/sandbox-choices.md)).
- **The provider bills you for the machine it runs.** At Freestyle that is at
  least the size of the snapshot it starts from, by default 4 vCPU, 8 GiB of
  memory and 32 GiB of disk, even when you ask for less
  ([sizes](../providers/freestyle.md)).
- **One server is one server.** While it is down, nothing can create or reach
  a sandbox through it. The sandboxes keep running at the provider.

> **What has run.** The steps below ran on macOS on December 21, 2026, up to
> a sandbox that was created, used and deleted, with a stand-in for
> Freestyle's API. The Freestyle and Daytona adapters ran against live
> accounts on October 29, 2026 ([Freestyle](../providers/freestyle.md),
> [Daytona](../providers/daytona.md)).

## With one command

[Install](../guides/quickstart.md#1-install), then give the provider's key
and run `differently up`. It is in releases after `v0.1.0-rc.12`:

```bash
export FREESTYLE_API_KEY=...        # yours, from the provider's dashboard
differently up
```

It asks two things: may your code run at a provider, and do you trust the
code. For code you do not trust it picks Freestyle, whatever keys you have.
If the code may not run at a provider, `up` makes the
[Docker host stack](docker.md) on this machine instead, and for code you do
not trust it does so only [under gVisor](docker.md#with-one-command), in
releases after `v0.1.0-rc.13`.
Then it shows what it will create, where, and what costs money. When you say
yes, it writes the config and keys below, starts the server in the
background, makes an organization and a project, and runs `echo hello` in a
first sandbox, which the provider bills to your account. The CLI is then set
up for this server, so `differently run -- echo hello` works in any
terminal. If you had logged in to another server, that login stays, and `up`
prints how to use this one.

| | |
|---|---|
| Your provider's key | `up` reads it from `FREESTYLE_API_KEY` or `DAYTONA_API_KEY`, or from what `--credential` names: `env:NAME` or `file:/path`. It writes down where the key is, never the key. With `env:`, set the variable again each time you start the server |
| Its files | `~/.differently/up`, readable by you alone: `config.yaml`, `operator-key`, `secrets-key`, `data` and `server.log` |
| Its address | `127.0.0.1:8080`, or the next free port. `--port` chooses one |
| `differently up` again | Starts what is stopped and finishes what was interrupted. It never replaces the config, a key or a record |
| `differently up status` | Whether it runs, and how its pool is |
| `differently up stop` | Stops the server and keeps everything. Sandboxes that exist run on at the provider until their lifetime ends |
| `differently up stop --delete-data` | Also deletes the config, the keys and the records, after a yes. It refuses while sandboxes exist |
| After the machine restarts | Run `differently up`. For a server that starts by itself, use the steps below and a supervisor |

Give your application a key of its own, not the operator key:
`differently key create my-app`.

To change a setting, edit `~/.differently/up/config.yaml`, then run
`differently up stop` and `differently up`.

A script or an agent gives the answers as flags. Nothing is asked without a
terminal or with `--json`. Without `--yes` it prints the plan, changes
nothing and exits 3. `--yes` sets everything up and creates no sandbox at
the provider. The first sandbox there also needs `--accept-cost`:

```bash
differently up --where provider --code untrusted --yes --accept-cost --json
```

> **What has run.** Tests in CI run the whole flow with the real server and
> a stand-in for Freestyle's API: set up, run again, a refused key, a
> crashed server, stop and delete. `differently up` has not yet run against
> a live Freestyle or Daytona account.

The rest of this page is the same setup by hand, in a folder of your choice.

## 1. Install

On the machine that will run the server, macOS or Linux:

```bash
curl -fsSL https://different-ai.github.io/differently/install.sh | sh
export PATH="$HOME/.local/bin:$PATH"
mkdir differently && cd differently
```

## 2. Write the config

Save this as `config.yaml`. It holds no secret: the provider's key is read
from an environment variable.

```yaml
listen: "127.0.0.1:8080"
dataDir: ./data              # the server's records, in files
pools:
  - name: freestyle
    adapter: freestyle
    trust: external          # someone else runs it
    maxConcurrency: 10       # at most this many sandboxes at once
    config:
      egress: none           # or public, when sandboxes need the internet
    credentials:
      env: FREESTYLE_API_KEY
policy:
  external: allowed          # an external provider is off until you say so
  externalPools: [freestyle] # and only the ones named here
```

For Daytona, use this pool instead, write `externalPools: [daytona]`, and
set `DAYTONA_API_KEY` in place of `FREESTYLE_API_KEY` in the next step. The
snapshot sets a Daytona sandbox's size, not the request
([Daytona](../providers/daytona.md)):

```yaml
  - name: daytona
    adapter: daytona
    trust: external
    region: us
    maxConcurrency: 10
    config:
      target: us
      class: container
    credentials:
      env: DAYTONA_API_KEY
```

## 3. Start the server

Create your operator key once and keep it in a file only you can read. Set
the provider's key in the same shell, then start:

```bash
[ -e operator-key ] || (umask 077 && differently-server token > operator-key)
export DIFFERENTLY_BOOTSTRAP_TOKEN="$(cat operator-key)"
export FREESTYLE_API_KEY=...        # yours, from the provider's dashboard
differently-server preflight --config config.yaml
differently-server --config config.yaml
```

`preflight` checks the config, the keys it names and that the data directory
can be written. The server runs until you stop it with Ctrl-C. Under systemd
or another supervisor, give it the same two variables.

## 4. Run a first sandbox

In a second terminal, in the same folder:

```bash
export DIFFERENTLY_URL=http://127.0.0.1:8080
export DIFFERENTLY_API_KEY="$(cat operator-key)"
differently doctor
differently admin org create my-team
differently run -- echo hello
```

`org create` makes an organization and its first project and saves the
project for the commands that follow. `run` creates a sandbox at the
provider, runs the command in it and deletes it. The provider bills it to
your account.

Give your application a key of its own, not the operator key. This one is
limited to the project you just made, and its token is shown once:

```bash
differently key create my-app
```

From your code, use that key and the same address with an
[SDK](../../sdk/typescript/README.md) or plain HTTP.

## When you need more

| When | Add |
|---|---|
| Some code must stay on your infrastructure | A private pool: an [OpenSandbox server](../guides/opensandbox-pools.md), beside this one |
| You want a second provider, or to change provider | Another entry under `pools`, named in `externalPools`. Then `differently admin pool use NAME` sends new sandboxes there ([switching](../guides/keys-and-providers.md#switch-new-sandboxes-between-providers)) |
| Callers are on other machines | A TLS proxy in front of the server, as in [One Linux VM](single-vm.md#5-optional-https-for-your-team) |
| The API must survive the loss of a machine | Several replicas and Postgres, on [Kubernetes](kubernetes.md) |

[Pick what you need](../guides/pick-what-you-need.md) has the whole list.

Sandboxes you made at the provider before Differently are not brought under
it. They keep working through the provider's own API until you delete them.

What stays behind when you change provider: a running sandbox and its
snapshots stay with the provider that made them, and each provider needs its
own copy of your base image under
[one template name](../guides/baselines.md). New sandboxes go to the new
pool, and a [portable workspace](../guides/workspaces.md) carries a
directory's files across.

To back the server up, stop it and copy `data`, `config.yaml` and
`operator-key`.
