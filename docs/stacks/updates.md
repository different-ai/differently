# Automatic updates

| | |
|---|---|
| Status | Built: version ranges, the signed update feed, `differently update`, `differently feed` for chart authors, the updater that runs in the cluster, and the switch in the local console. [What is not built](#what-is-not-built). |
| Checked on | Unit tests for ranges, signatures, every refusal and the choice of a version, and the in-process apply tests. The in-cluster runner on a real cluster is listed under [how it was checked](#how-it-was-checked). |

An application installed in a customer's own cloud is hard to keep current.
Nobody is watching the vendor's releases, an update is a migration someone
has to plan, and a skipped month turns into a skipped year. Desktop software
solved this long ago: Electron, Sparkle and Chrome check a feed the publisher
signs, download what it names, prove it is what was signed, install it at a
quiet moment and back off if it breaks.

Differently does the same for a stack. The chart's author publishes a
**signed update feed**. The customer writes a **version range** and an
**update window**. An **updater**, run in the cluster or by anything that
runs commands on a schedule, moves the stack to the newest version the feed
and the range allow, inside the window, through the same steps as
`differently apply`: the snapshot, the migration hook, the rolling restart.
It then watches the application and rolls back when that is safe.

## What the customer writes

```yaml
stacks:
  openwork:
    release: oci://ghcr.io/different-ai/charts/openwork
    version: "^0.18.0"
    updates:
      auto: true
      window: {days: [sat, sun], start: "02:00", hours: 3, timeZone: Europe/Paris}
```

That is the whole of it. Everything else has a default.

| Field | Default | Says |
|---|---|---|
| `version` | | An exact version, as before, or a range: `^1.4.0`, `~1.4.0`, `1.4.x`, `1.x`, `*`, `>=1.4.0 <2`, and `\|\|` between alternatives. These are npm's ranges. A prerelease such as `1.5.0-rc.1` is taken only when the range names a prerelease of the same version. |
| `updates.auto` | `false` | Update without a person. Needs a signed feed: see [trust](#trust). |
| `updates.channel` | `stable` | The feed's channel to follow. Any other channel, such as `beta`, also takes `stable` releases. |
| `updates.window` | every day, 02:00 for 3 hours, UTC | When an update may start. `days` (`mon` … `sun`), `start` (`HH:MM`), `hours` (1 to 24) and `timeZone` (an IANA name). |
| `updates.watch` | `5m` | How long the application must stay healthy after an update before it counts as done. |
| `updates.runner` | `cluster` | Who runs the updater: `cluster` (a CronJob Differently installs beside the application) or `external` (anything that runs `differently update --due`). |
| `updates.cluster` | | How the in-cluster updater runs: `image`, `serviceAccount.annotations`, `resources`, `nodeSelector`, `tolerations`. |
| `updates.feed` | the chart's | Another address for the feed, such as a mirror inside your network. |
| `updates.keys` | the chart's | The keys to trust instead of the chart's. |

### A range without `auto`

A range on its own changes nothing by surprise. `differently apply` keeps the
version that is installed while it is in the range, so an unrelated change
to the file never brings a new version with it. When something else about
the stack changes, `differently diff` adds a line saying a newer version is
allowed:

```text
~ stack/openwork
    version: ^0.18.0 is 0.18.75 (installed); 0.18.80 is the newest it allows, from the signed feed: differently update takes it
```

`differently update --check` always says what an update would take, and why
it skips any newer version:

```text
stack/openwork
    would update 0.18.75 → 0.18.80
    0.19.0: outside the range ^0.18.0
```

`differently update` takes it, as a person, through the same steps as
`apply`. The installed version is Helm's record, so the cluster is the lock
file.

### The window

The window is when an update may *start*. In the cluster it is the CronJob's
schedule and time zone: a job that cannot start within half the window (at
least five minutes) is skipped, and a job still running an hour after the
window closes is stopped. `differently update --due` refuses to start
outside the window, so an external runner may run the command as often as it
likes.

### The in-cluster updater

With `runner: cluster` (the default once `auto` is on), `differently apply`
installs, in the stack's namespace:

| Object | Name | Holds |
|---|---|---|
| ServiceAccount | `<stack>-updater` | Annotations from `updates.cluster.serviceAccount`, for a cloud's workload identity. |
| Role and RoleBinding | `<stack>-updater` | Everything in the stack's namespace, which is what Helm needs to upgrade a release there. Nothing outside it. |
| ClusterRole and binding | `differently-updater-<namespace>-<stack>` | Read and patch that one namespace, and read ingress classes and storage classes. |
| ConfigMap | `<stack>-updater` | A setup file holding this one stack, with its credential references pointing at the Secret below. |
| Secret | `<stack>-updater` | The credentials that stack's entry references, such as the registry sign-in. |
| CronJob | `<stack>-updater` | Runs `differently update --due` in the window, one at a time, with no retries. |

The pod runs as a user that is not root, on a read-only root filesystem,
with nothing but its own service account. The image is
`ghcr.io/different-ai/differently-updater` at the version of the CLI that
applied it, and holds the CLI, Helm and kubectl.

Turning `auto` off, or changing `runner` to `external`, removes these
objects at the next apply.

The in-cluster updater has no cloud credentials. It refuses a stack whose
database, cache or bucket the cloud runs (`provider: managed`), a stack with
a `sandboxes` need, a need deployed to Cloudflare or Vercel, or a bucket of
your own (`existing`), because each of those asks a cloud or this
installation for something during an update. `differently diff` says so and
names the fix: `runner: external`, on a machine that can reach them.

A development build of the CLI has no published updater image to name, so
it needs `updates.cluster.image` or `DIFFERENTLY_UPDATER_IMAGE`.

### An external runner

`differently update --due` is the updater. Anything that runs a command on
a schedule can run it, with the same setup file and the same access as
`apply`:

```bash
*/15 * * * *  cd /srv/acme && differently update --due
```

```yaml
# .github/workflows/updates.yml
on:
  schedule: [{cron: "*/15 * * * *"}]
jobs:
  update:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - run: differently update --due
```

It acts only on stacks with `auto: true` and `runner: external`, only inside
their windows.

## What one update does

1. **Reads the feed** and checks it: its signature, the chart it is for,
   that it has not expired, and that it is not older than the last feed this
   stack accepted.
2. **Chooses a version**: the newest one the feed lists in the stack's
   channel that is in the range, newer than the installed one, not yanked,
   not held after a failure, and inside its staged rollout.
3. **Pulls that chart and checks its sha256** against the feed. A chart that
   differs by one byte is refused.
4. **Checks the update is allowed** as `apply` does: the chart's
   `update.from`. When the newest version does not take updates from the
   installed one, the updater tries the next older one, so a stack far
   behind moves through the versions it must pass.
5. **Refuses what needs a person.** If the new version asks for anything the
   installed one did not (a need, an input, a Secret key you supply, or a
   part the entry turns on that is gone), the update is held and the reason
   is recorded. The version after it is still tried in a later window.
6. **Applies it**, through the same steps as `differently apply`: the
   database snapshot, the needs, the Secret, `helm upgrade --install --wait`
   with the migration first.
7. **Watches** every Deployment and StatefulSet of the release for
   `updates.watch`, every ten seconds. Three readings in a row with one of
   them not ready count as a failure.
8. **Rolls back when it is safe.** If the application does not stay healthy
   and the chart says its migration can be undone (or it has none), the
   updater runs `helm rollback`. If it cannot be undone, the new version
   stays, because the old code would run on a changed database. Either way
   the version is held: it is not tried again, and a person decides.
9. **Records** the result in the ConfigMap `<stack>-updates`, with the
   versions held and why a newer one was skipped. `differently update
   --check` shows the last result.

## Trust

An update that runs without a person is code from somewhere else running in
your cluster. It runs only when every one of these holds:

- **The feed is signed** with a key the stack trusts, in a
  [DSSE envelope](https://github.com/secure-systems-lab/dsse) (the format of
  in-toto and Sigstore) with Ed25519.
- **The keys come from the chart that is installed**, recorded in
  `<stack>-updates` when a person applied it, or from `updates.keys`. A
  candidate version cannot vouch for itself. A new version may carry new
  keys: they are trusted once that version has been verified and installed,
  which is how an author rotates a key.
- **The feed names the chart**: its `chart` is the stack's `release`, so a
  feed for another application cannot be replayed.
- **The feed is current**: `expires` is in the future, and `sequence` is not
  lower than the last one accepted, so an old feed cannot be served to hold
  a stack back on a vulnerable version.
- **The chart is the one signed**: the sha256 of the chart archive equals the
  feed's `digest`, and its `Chart.yaml` version equals the release's.
- **The feed is fetched over HTTPS**, at most 1 MiB, within 30 seconds.

Without a feed, a range is resolved from the registry's list of tags. That
is fine with a person running `apply` or `update`, who reads `diff` first.
It is never used by `--due`: nothing proves who published a tag.

A key that leaks lets its holder publish an update until a release with new
keys is installed everywhere. Pin `updates.keys` to stop trusting a chart's
key change, and keep the private key where your release job can use it and
nobody can read it.

## What the chart's author ships

Two lines in `stack.yaml`, beside the existing `update` block:

```yaml
update:
  from: ">=0.1.0"
  migration: {rolling: false, reversible: false}
  feed: https://updates.example.com/charts/notes/feed.json
  keys:
    - ed25519:8r0q3l4Jp0nWfQb0f7lq2wQyC9rD3n1i4uVxkTzW0aY=
```

And the feed, published at that address on every release. The signed
content is:

```json
{
  "feed": "differently.update-feed.v1",
  "chart": "oci://registry.example.com/charts/notes",
  "sequence": 12,
  "expires": "2027-01-05T00:00:00Z",
  "releases": [
    {
      "version": "1.5.0",
      "channel": "stable",
      "digest": "sha256:6f1c…",
      "published": "2026-12-05T09:00:00Z",
      "rollout": 25,
      "notes": "https://example.com/notes/releases/1.5.0"
    },
    {"version": "1.4.3", "channel": "stable", "digest": "sha256:94ab…", "yanked": true}
  ]
}
```

| Field | Says |
|---|---|
| `feed` | Always `differently.update-feed.v1`. |
| `chart` | The `oci://` address the releases are pulled from, without a version. |
| `sequence` | Goes up by one each time the feed is signed. |
| `expires` | When the feed stops being trusted. Sign it again before then, even with no new release. |
| `releases[].version` | The chart version. |
| `releases[].channel` | `stable`, or another name such as `beta`. |
| `releases[].digest` | `sha256:` of the chart archive that `helm package` made and `helm push` pushed. |
| `releases[].rollout` | The percentage of installations that may take it, from 1 to 100 (default 100). Each installation is in a fixed place on that scale for each version, so raising the number adds installations and never removes one. |
| `releases[].yanked` | Never installed; an installation already on it is told. |
| `releases[].notes` | Where people read what changed. |

`differently feed` writes and signs it:

```bash
differently feed keygen --out feed-key.pem
```

```bash
differently feed add feed.json notes-1.5.0.tgz --chart oci://registry.example.com/charts/notes --channel stable --rollout 25
```

```bash
differently feed sign feed.json --key file:feed-key.pem --expires 30d --out feed.signed.json
```

```bash
differently feed verify feed.signed.json --key ed25519:8r0q3l4Jp0nWfQb0f7lq2wQyC9rD3n1i4uVxkTzW0aY=
```

`keygen` prints the `ed25519:` line for `stack.yaml` and writes the private
key readable by its owner only. `add` reads the chart archive for its version
and digest and raises `sequence`. `sign` takes the key as a credential
reference (`env:NAME` or `file:/path`), so a release job can keep it in its
secret store. Publish `feed.signed.json` at the feed's address, anywhere that
serves a file over HTTPS.

## From the local console

Each application on the setup file's page has a switch, **Keep it up to
date**. Turning it on writes `updates.auto: true` and, when the version is
exact, makes it the range of its major version (`0.18.75` becomes
`^0.18.75`). Under it are the window's days, start, length and time zone,
the channel, and who runs the updater. Each choice writes one key of the
same `updates` block, and a default removes its key. The page says when the
window next opens, and whether the chart publishes a signed feed. Without
one the switch is off and says why. **Review** and **Apply** install or
change the updater, as `differently apply` does.

## What is not built

| Not built | What happens today |
|---|---|
| The in-cluster updater for a stack with a managed need, a `sandboxes` need or a Worker | Refused by `diff`; use `runner: external`. |
| A chart in a folder | Updates need an `oci://` release; a folder's version is whatever is in the folder. |
| More than one signature required (a threshold) | One trusted key's signature is enough. |
| Notifications | The result is in `<stack>-updates`, `differently update --check` and the job's log. Nothing is sent. |
| The last result on the console page | The page shows the switch and the window, not what the last update did. |
| A newer version in `diff` when nothing else changed | `diff` shows the line only beside another change; `differently update --check` always shows it. |
| Pod restarts in the watch | The watch reads readiness only: a pod that restarts and comes back ready passes. |
| Updating Differently itself | Covers stacks only. |

## How it was checked

See the pull request that introduced it for what ran and what did not.
