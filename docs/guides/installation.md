# Keep an installation in version control

An installation is described by one setup file, `differently.yaml`, kept in
version control. The file is the source: you change the installation by
editing it, reviewing the difference and applying it, the way you change
code. It says everything the installation should be:

```yaml
version: 2
installation: my-infra
server:
  store: {driver: file}
cluster: {name: differently, nodes: {size: standard, count: 2}}
runtime: {opensandbox: true}
targets:                   # differently cloud diff / apply / render
  gcp: {cloud: gcp, account: acme-prod, location: us-central1}
pools: {}                  # differently diff / apply
templates: {}
```

The same setup can be a setup folder: `differently.yaml` at its root, with
`pools/<name>.yaml`, `templates/` and the other resources beside it. The
[configuration model](../architecture/configuration.md) describes every key,
and `differently config split` and `join` switch between the two layouts.
Credentials are references (`env:NAME`, `file:/path`, `secret:NAME`), never
values, so the setup file is safe to commit.

The loop is the one you know from Terraform or Compose:

1. Edit `differently.yaml` and commit it.
2. `differently cloud diff` and `differently diff` show what would change.
3. `differently cloud apply` and `differently apply` make it so.

Everything generated from the setup file (each cloud's rendered deployment
files, Helm values, the server config) goes to
`~/.differently/cache/<folder>-<hash>/`, one per setup folder, never beside
the setup file. It can always be made again. `DIFFERENTLY_HOME` moves
`~/.differently`.

## Start one

```bash
differently init ~/code/my-infra
```

writes `~/code/my-infra/differently.yaml`, formatted as `differently fmt
--check` expects. `init` reads which clouds your CLIs
are signed in to, as `differently discover` does, and writes a target for
each it can: the Google Cloud project gcloud uses now, for example. An Azure
sign-in shows a subscription's name, not its ID, so `init` says how to add an
Azure target instead of guessing. It never touches a cloud and never replaces
a file that exists; `--force` replaces it.

For scripts and agents, nothing is interactive:

```bash
differently init ~/code/my-infra --no-discover \
  --target gcp=gcp:acme-prod:us-central1 \
  --target azure=azure:00000000-0000-0000-0000-000000000000:eastus
```

`--name` sets the installation name (default: the folder's name). `-o json`
prints what was written.

### Without choosing a folder

```bash
differently init --managed trial
```

keeps the setup file in `~/.differently/installations/trial/`
(`DIFFERENTLY_HOME` moves `~/.differently`). That copy is not under
version control. Move it to a folder of your own when you want to keep it:

```bash
differently installation move ~/code/my-infra
```

## Open one

```bash
differently open ~/code/my-infra
```

takes the setup file or the folder holding it, loads it with every resource
file beside it, reports problems (what a command could not read, or a key
such as `apiKey` holding a value where a reference belongs), shows whether
rendered output is older than the file, and makes it the current
installation. It changes nothing. A file in the older setup form opens too,
with a note that `differently config migrate` converts it.

`differently installation` shows the current installation: its setup file,
how it was found and where its generated output lives.

## How commands find the setup file

`differently diff`, `apply` and `console` use the first of:

1. `--setup-file PATH`, or `DIFFERENTLY_SETUP_FILE` (the file, or its folder);
2. the nearest `differently.yaml` above the current directory, as git finds `.git`;
3. the last one `init`, `open` or `installation move` used, remembered in
   `installations.json` beside the CLI's own settings;
4. `./differently.yaml`.

`-f FILE` names a file for one command and wins over all of these.
The `differently cloud` commands read the installation's targets from the
same file, or from a standalone `infrastructure.yaml` passed with `-f`.

`--project` is something else: the ID of an organization's project on the
server ([vocabulary](../vocabulary.md)).

## In the local console

`differently console` opens a tour on the first visit. Finish it or choose
**Skip tour** to open **Summary**, then select **Settings → Installation**
(`/settings/installation`; every screen has [an address](local-console.md#addresses)).
Open a `differently.yaml` by typing its path or its folder's (a browser's
file picker cannot give the console a real path), pick a recent one, or start
one in a folder or as a managed installation, with the same questions as
`init`. Expand **Cloud targets and discovery**, then select **Suggest targets from my signed-in cloud accounts** to use
read-only discovery. Leaving it unchecked lets you work offline. Creating
the file saves your choices locally and leaves cloud resources unchanged.

With an installation open, **Setup file** compares it with the server, and
**Installation** shows its targets. **Preview Terraform** displays each
target’s `main.tf` and `backend.hcl` from the same renderer as
`differently cloud render`. The preview runs in memory and needs no cloud
sign-in or Terraform executable. To save those files locally, run
`differently cloud render` from the setup folder. A
managed installation has **Move to a folder**, which moves its whole setup
folder. The console reads and writes only inside the setup folder, refuses a
link to a file in another folder, and listens on 127.0.0.1 only.

## What it does not cover yet

- For previously saved output, the installation page checks freshness by
  comparing file times with the root setup file.
- Discovery suggests a Google Cloud target only; Azure targets need the
  subscription ID typed in.
- The console's **Cloud resources** page scans the clouds on its own; it does
  not read the installation's targets.
