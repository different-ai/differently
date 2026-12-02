# Keep an installation in one file

A project is `differently.yaml` in its version 2 form, kept in version
control. It says everything the installation should be:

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

The same project can be a folder: `differently.yaml` at its root, with
`pools/<name>.yaml`, `templates/` and the other resources beside it. The
[configuration model](../architecture/configuration.md) describes every key,
and `differently config split` and `join` switch between the two layouts.
Credentials are references (`env:NAME`, `file:/path`, `secret:NAME`), never
values, so the project is safe to commit.

Everything generated from it (each cloud's rendered deployment files, Helm
values, the server's config) goes to `~/.differently/cache/<folder>-<hash>/`,
one per project folder, never into the project. It can always be made again.
`DIFFERENTLY_HOME` moves `~/.differently`.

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

keeps the project in `~/.differently/projects/trial/` (`DIFFERENTLY_HOME`
moves `~/.differently`). That copy is not under
version control. Move it to a folder of your own when you want to keep it:

```bash
differently project move ~/code/my-infra
```

## Open one

```bash
differently open ~/code/my-infra
```

takes the file or the folder holding it, loads it with every resource file
beside it, reports problems (what a command could not read, or a key such as `apiKey` holding a value where a
reference belongs), shows whether rendered output is older than the file, and
makes it the current project. It changes nothing. A file in the older setup
form opens too, with a note that `differently config migrate` converts it.

`differently project` shows the active file, how it was found and where its
generated output lives. (`differently project create`, `list` and `delete`
still manage the server's projects.)

## How commands find the file

`differently diff`, `apply` and `console` use the first of:

1. `--project-file PATH`, or `DIFFERENTLY_PROJECT_FILE` (the file, or its folder);
2. the nearest `differently.yaml` above the current directory, as git finds `.git`;
3. the last project `init`, `open` or `project move` used, remembered in
   `projects.json` beside the CLI's config file;
4. `./differently.yaml`, as before.

`-f FILE` still names a file and wins over all of these, so existing scripts
keep working. `--project` is the server project's ID, as before.
The `differently cloud` commands read the project's targets; a standalone
`infrastructure.yaml` passed with `-f` keeps working.

## In the local console

`differently console` opens on **Project** when no project is found. Open a
`differently.yaml` by typing its path or its folder's (a browser's file
picker cannot give the console a real path), pick a recent one, or start one
in a folder or as a managed project, with the same questions as `init`. The
page never replaces a file.

With a project open, **Setup file** compares it with the server, and
**Project** shows its targets and whether rendered output is stale. A managed
project has **Move to a folder**, which moves its whole folder. The console
reads and writes only inside the project's folder, refuses a link to a file in another folder, and listens on
127.0.0.1 only.

## What it does not cover yet

- Rendering is `differently cloud render`'s; the project reports only whether
  output in the cache is older than the root file, from file times.
- Discovery suggests a Google Cloud target only; Azure targets need the
  subscription ID typed in.
- The console's **Cloud resources** page scans the clouds as before; it does
  not read the project's targets.
