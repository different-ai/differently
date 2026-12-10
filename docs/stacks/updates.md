# Automatic updates

| | |
|---|---|
| Status | Built: version ranges, the signed update feed, `differently update`, `differently feed` for chart authors, the updater that runs in the cluster (with an [identity on the cloud](#a-stack-with-managed-needs) for a stack's managed needs on AWS, Google Cloud and Azure), and the switch in the local console. Every report says why a newer version waits and what to change or run. [What is not built](#what-is-not-built). |
| Checked on | Unit tests for ranges, signatures, every refusal and the choice of a version; the update, the rollback, the held version, the updater's objects and its identity on each cloud against a fake cluster with real Helm and fake cloud CLIs; the console switch in a browser. On a real GKE cluster on 2026-12-09 (Los Angeles), with OpenWork's signed feed: the in-cluster updater reading and verifying the feed and refusing a version because the file still gave an input the new chart dropped (`inputs.mailHost`), `update --check`, and `update --accept-downtime` with its watch. The same evening with a test chart: on kind, the CronJob taking an update in its window on its own and a rollback of an update that did not stay healthy; on GKE, Jobs started by hand from the CronJob taking updates as its Google identity through Workload Identity, for a stack with a managed bucket. Not yet: an updater identity on AWS or Azure, or one that snapshots a database ([how it was checked](#how-it-was-checked)). |

An application installed in a customer's own cloud is hard to keep current.
Nobody is watching the vendor's releases, an update is a migration someone
has to plan, and a skipped month turns into a skipped year. Desktop software
solved this long ago: Electron, Sparkle and Chrome check a feed the publisher
signs, download what it names, prove it is what was signed, install it at a
quiet moment and back off if it breaks.

Differently does the same for a stack.

1. **The chart's author** publishes each chart version as usual, and a
   **signed update feed** that lists them, with each chart's sha256.
2. **You** write a **version range** (which versions you accept) and an
   **update window** (when they may be installed), and turn on `auto`.
3. **The updater** wakes up in the window, reads the feed, checks its
   signature and the chart's sha256, and moves the stack to the newest
   version the range allows, through the same steps as `differently apply`:
   the snapshot, the migration, the rolling restart. It watches the
   application afterwards, rolls back when that is safe, and records what
   it did.

Anything new the version asks of you, any downtime it needs, and anything
that fails, stops the updater and waits for a person.

## Turn it on

### From the local console

Open the application on the setup file's page and turn on **Keep it up to
date**. That is all most people do.

- The version becomes a range of its own major version: `0.18.75` becomes
  `^0.18.75`, which takes 0.18.76 and later 0.18 releases and never 0.19.
- Choose the window: the days, the start, how many hours, the time zone
  (**Use** puts in this computer's). The page says when it next opens.
- **Channel** is `stable` unless the author publishes others, such as
  `beta`.
- **Runs** is **In the cluster** unless the application needs something
  only your own machine can reach ([who runs it](#who-runs-the-updater)).
- **Review** shows what will change and **Apply** installs the updater, as
  for any other change.

The switch is off, with the reason, when the chart publishes no signed
feed: nothing can update without a person then.

### In the setup file

```yaml
stacks:
  openwork:
    release: oci://ghcr.io/different-ai/charts/openwork
    version: "^0.18.0"
    updates:
      auto: true
      window: {days: [sat, sun], start: "02:00", hours: 3, timeZone: Europe/Paris}
```

Everything else has a default.

| Field | Default | Says |
|---|---|---|
| `version` | | An exact version, or a range: see [choose a range](#choose-a-range). |
| `updates.auto` | `false` | Update without a person. Needs a range and a signed feed. |
| `updates.window` | every day, 02:00 for 3 hours, UTC | When an update may start. `days` (`mon` … `sun`), `start` (`HH:MM`), `hours` (1 to 24) and `timeZone` (an IANA name such as `Europe/Paris`). |
| `updates.channel` | `stable` | The feed's channel to follow. Any other channel, such as `beta`, also takes `stable` releases. |
| `updates.watch` | `5m` | How long the application must stay ready after an update, from 1m to 2h. |
| `updates.runner` | `cluster` | Who runs the updater: `cluster` or `external`. With `auto: true`, a stack on a container service takes `external` only ([on a machine of yours](#on-a-machine-of-yours)). |
| `updates.cluster` | | How the in-cluster updater runs: `image`, `serviceAccount.annotations`, `resources`, `nodeSelector`, `tolerations`. |
| `updates.feed` | the chart's | Another address for the feed, such as a mirror inside your network. |
| `updates.keys` | the chart's | The keys to trust instead of the chart's: see [trust](#what-is-trusted). |

## Choose a range

A range is which version numbers you accept, written as npm writes them.
The author's semantic versions say what each number means: a patch fixes,
a minor adds, a major may change how the application works. From 1.4.2
installed:

| Range | Takes | Not | When to use it |
|---|---|---|---|
| `1.4.2` | Nothing new. | | A pin. `auto` refuses an exact version. |
| `~1.4.2` | Patch releases: 1.4.3, 1.4.9. | 1.5.0 | The most cautious automatic updates. |
| `^1.4.2` | Minor and patch releases: 1.5.0, 1.9.3. | 2.0.0 | **The default.** What the console writes. |
| `1.x`, `1.4.x` | Like `^1.0.0` and `~1.4.0`. | 2.0.0 | The same, written as a wildcard. |
| `^1.4.0 \|\| ^2.0.0` | 1.x and 2.x. | 3.0.0 | A major version you have already tried. |
| `>=1.4.0`, `*`, `x` | Everything newer, new major versions included. | | Only when the author's [`update.from`](chart-contract.md) and the [check for new asks](#when-an-update-waits-for-you) are enough for you. |

Two things npm does that matter here:

- **Below 1.0.0, `^` stops at the minor.** `^0.18.75` takes 0.18.80 and not
  0.19.0, because a 0.x minor is allowed to break things. Most applications
  in their first years, OpenWork among them, are 0.x.
- **A prerelease is taken only when the range names one** of the same
  version. `^1.5.0-rc.1` takes 1.5.0-rc.2 and then 1.5.x; `^1.4.0` never
  takes 1.5.0-rc.1. To follow the author's betas, use `channel: beta`
  instead: the channel says which releases, the range which numbers.

A range that takes new major versions is not refused, and says so:
`differently update --check` prints that the range also takes 2.0.0 and
later, and the console shows a warning with a button that narrows it to
`^` of the version it shows. To move to a new major version yourself,
write its range (`^2.0.0`), run `differently update --check` to read what
it will do, and `differently update`.

**A range never surprises an apply.** `differently apply` keeps the version
that is installed while it is in the range, so editing something else in
the file never brings a new version with it. The installed version is
Helm's record, so the cluster is the lock file. When something else about
the stack changes, `diff` adds the line:

```text
~ stack/openwork
    version: ^0.18.0 is 0.18.75 (installed); 0.18.80 is the newest it allows, from the signed feed: differently update takes it
```

A range without `auto` is useful on its own: `differently update` then takes
the newest version when a person runs it, from the feed when there is one,
or else from the registry's tags.

## Pin exactly what runs

Four things decide what code runs. Each can be pinned.

| What | How it is pinned |
|---|---|
| **The chart version** | An exact `version`. With a range, the version installed now stays until an update moves it, and a version that failed is [held](#when-an-update-waits-for-you). |
| **The chart's bytes** | Every version an update takes is checked against the sha256 the feed lists for it before Helm sees it, and Helm installs that checked copy; the tag is never pulled a second time. An exact version is pulled as Helm pulls it. |
| **The images the chart runs** | Written in the chart. The [chart contract](chart-contract.md#5-images-are-pinned) accepts an image by digest, or by a version tag with a note. The feed's signature fixes the chart, and the chart fixes an image by tag only as long as the registry does not move the tag, so `differently update --check` says when a chart's images are by tag. Each update [resolves every image](deploy.md#images-by-digest) to a digest when it reads the version, and again before it changes anything: a tag that moved in between stops the update, and holds nothing. One rule covers both: a digest someone wrote (in a chart the feed signs) is checked and never replaced, and a tag is resolved once and the digest found is what is checked and, on a container service, deployed. Authors of charts that update without a person should write images by digest: `image: ghcr.io/acme/notes:1.5.0@sha256:…`. |
| **The updater's own image** | `apply` asks the registry for the digest of `ghcr.io/different-ai/differently-updater:<this CLI's version>` (for a stack with managed needs, the image that also holds the cloud's CLI: `<version>-aws`, `-gcp` or `-azure`) and writes the CronJob with it, so every pod runs the same bytes. If the tag is later moved, the next `diff` shows the updater as changed rather than a node quietly pulling other code. For a copy in your own registry, write it by digest: `updates.cluster.image: registry.acme.com/differently-updater:0.1.0@sha256:…`. An image written by tag is used as written, with a note. |

## When an update waits for you

Every place that reports an update says why a newer version was not taken,
and what to change or run so it can be: `differently update`, `update
--check`, `update --due` and the updater's job log, `differently status`, and
the **Updates** section of the stack on the local console's Applications
page. They say it in the same words, because they read the same record: the
ConfigMap `<stack>-updates` on a cluster, and `stacks/<stack>/updates.json`
in the target's bucket on a container service. Each command names the
stack, such as `differently update --accept-downtime openwork`.

`differently update -o json` and `differently status -o json` give the same
as data, so an agent can act on it. Each element of `update -o json` also
has `ok` (nothing waits for a person and nothing failed), `reasons` (each
`{code, text, subject}`, with a code such as `setup-file-change`,
`downtime-not-accepted` or `feed-refused` that stays the same between
releases) and `next` (the commands that move it on). Each newer version
that waits for a person is an entry of `waiting`:

| Field | Says |
|---|---|
| `version` | The version that waits; none for `feed`. |
| `reason` | `settings`, `asks`, `downtime`, `held`, `updater`, `record`, `refused` or `feed`: the rows below. |
| `why` | Why, in a sentence or two. |
| `do` | The steps that move the stack on, in order. |
| `command` | The command that takes the version once the steps before it are done. |
| `inWindow` | For `downtime` on a stack with `updates.auto`: the command that leaves it to the updater, inside the window ([downtime](#downtime)). |
| `setup`, `edit` | For `settings`: what the new version dropped and asks for now, read from the installed version's `stack.yaml` and the new one's, and the change to the setup file as lines. A value is never shown. |
| `downtime` | For `downtime`: each reason, in `diff`'s words. |
| `problems` | For `refused` and `feed`, the items of the reason, such as each item of the chart contract a version fails; otherwise the planner's own words, when they say more. |

| Reason | What it says | What to do |
|---|---|---|
| `settings` | `0.18.79 is ready, and its description changes the settings stack openwork gives …: 0.18.79 no longer asks for inputs mailHost, mailPort, mailSecure and mailUser, Secret key SMTP_PASS; 0.18.79 now asks for Secret key EMAIL_URL` | Change the stack's entry as the lines under the first step say: what to remove, and what to add (a key as a credential reference). Then `differently update --check STACK` and `differently update STACK`. With the updater in the cluster, `differently apply` afterwards: the updater reads the copy of the setup file the last apply gave it. |
| `asks` | `1.5.0 is ready and asks for Secret key SMTP_PASSWORD (you supply it) …` (or a need or a part) | The new version needs something the installed one did not, which only a person can decide. Give it in the setup file when it needs a value (the first step says whether the file gives it already), read `differently update --check STACK`, then run `differently update STACK`. The range and the switch stay as they are. |
| `downtime` | `0.18.79 is ready and needs your OK because it stops the application for its migration (rolling: false)` | `differently update --accept-downtime STACK` takes it now. On a stack with `updates.auto`, `differently update --accept-downtime --in-window STACK` lets the updater take it in its next window ([downtime](#downtime)). |
| `held` | `1.5.0 is held: the update to it on … did not stay healthy and was rolled back (…)` | Find out why (the job log, the application's logs). When it is fixed, or the author says it is safe, `differently update --retry STACK`. Otherwise wait for the next release: newer versions are still tried. |
| `updater` | `1.5.0 is ready, and the updater in the cluster cannot install it: …` | Take it from a machine of yours with `differently update STACK`, or set `updates.runner: external`. |
| `record` | `there is no record of what the installed version asks` | The stack was installed before updates were recorded: `differently apply` once. |
| `refused` | `1.5.1 cannot be installed: …` | The chart, its registry or the platform refused it. A chart that fails the [chart contract](chart-contract.md) lists each item it fails: tell its author. A chart whose sha256 differs from the feed's was changed after it was signed, or the registry serves another: tell its author and check `release`. Either way another signed version in the range is still taken. Otherwise `differently update --check STACK` says the whole reason. When a need's cloud call fails in the updater in the cluster and reads from your machine, the updater's identity lost a right or its binding: `differently apply --stack STACK` gives it again. A refusal the needs explain themselves, such as a Workload Identity binding that is gone, says only its own fix. |
| `feed` | `No version is taken: the update feed …: …` | The feed was refused, so nothing it lists is installed, and the command fails. Signed by a key the stack does not trust: ask the author, through a channel you already trust, whether they sign with a new key, and add it to `updates.keys` (or the chart's `update.keys`). A signature that does not match, an older copy, or an expired feed: tell the author, and check `updates.feed` names their feed. |

Some newer versions are not waiting for anyone, and are only named:

| What it says | Why | What to do |
|---|---|---|
| `outside its window` | | Nothing. |
| `1.5.0: takes updates from 1.4.5 on` | The author requires a version in between. | Nothing: the updater tries the older versions first, so a stack far behind moves through them. |
| `1.5.0: rolling out to 25% of installations, and not yet to this one` | A staged rollout, which a person's `differently update` keeps to as well. | Nothing: it arrives as the author raises the percentage. To take it now, write `version: 1.5.0` with `auto` off and apply. |
| `2.0.0: outside the range ^1.4.0` | Your range stops before it. | Nothing, or write a range that takes it once you have read its release notes. |
| `the installed 1.4.3 was yanked by its author` | The author withdrew it. | Nothing: the updater takes the next version the range allows. |
| `the installed 1.4.3 is not in the signed feed` | The author removed it from the feed, or never listed it. | Nothing, unless that is unexpected: then ask the author. |
| `the installed 1.1.0 is outside the range ^0.9.0` | The range was changed to leave out the installed version, and an update only moves forward. | Write a range that holds it, such as `^1.1.0`; `differently diff` says what the range deploys as written. |
| `chart: … 1.5.0 is sha256:…, the sha256 the signed feed (number 7) gives it` | The chart pulled is the one the author signed. | Nothing. |
| `this release (…) needs rights the updater's identity on … was not given` | The updater's own release needs more on the cloud than the person's apply gave its identity ([below](#when-the-updater-needs-more-rights)). | `differently apply`, which shows the new grants on `updater:` lines and gives them. |

### The updater's copy of the setup file

The updater in the cluster reads a copy of the stack's entry, and of the
files it names, that the last `differently apply` gave it. A change to the
setup file reaches it only with the next apply. Apply records a digest of
the copy on the updater's CronJob, and `differently status` and a person's
`differently update` compare it with the file: when they differ they say
`the updater's copy of the setup file is older than the file … differently
apply --stack STACK refreshes it`, and `status -o json` gives
`updaterCopyOlder: true`.

A change to the entry that only a newer version takes (a setting that
version renamed, say) cannot be applied while the installed version refuses
it: `diff` and `apply` keep the installed version while it is in the range,
and say so, with `differently update STACK` as what crosses to the newer
one. Take it with `differently update`, then `differently apply` refreshes
the updater's copy.

To stop updates, turn the switch off (or remove `auto: true`) and apply:
on a cluster the CronJob goes, an external runner leaves the stack alone
once it reads the file, and the record stays. To stop at one version, write
it exactly.

### Downtime

A version whose update stops the application for a while waits for a
person, as `diff` and `apply` treat it ([downtime](deploy.md#downtime)):
its chart says the migration is not rolling (`update.migration.rolling:
false`), or the platform reports a rollout that cannot keep the old version
serving. The updater (`--due`) never takes it on its own, and says why; it
still tries older versions in the range that need none. `differently update
--check` shows the `downtime:` lines. A person runs `differently update
STACK`, which asks at a terminal, or `differently update --accept-downtime
STACK` where there is none. `--due --accept-downtime` is refused.

A person can also accept it ahead of time, so the updater takes it inside
the window, when nobody is watching:

```sh
differently update --accept-downtime --in-window openwork
```

It changes nothing now. It reads the feed, chooses the version the updater
would take, as the updater chooses, and writes into the stack's update
record that a person accepted that version's downtime: the version, its
chart's sha256 from the signed feed, each reason, when and by whom. In the
window the updater takes that version only when all three still match. A
newer version, another chart under the same number, or another reason (the
platform's rollout, a move between platforms) waits for a person again:
the updater withdraws an acceptance of that version that no longer
matches, and its hold says what changed. The acceptance is written spent
before the update that uses it starts, so it is used once whatever
happens, and an apply that installs that version or a later one drops it.
`--in-window` needs `updates.auto` and a signed feed, and refuses a version
the updater would leave for another reason (one that asks for more, say).
`differently status` and the console say the acceptance instead of asking
again, only while it still matches the version's chart and every reason it
waits for.

## What one update does

1. **Reads the feed** and checks it: its signature, the chart it is for,
   that it has not expired, and that its `sequence` is not lower than the
   last one this stack accepted.
2. **Chooses a version**: the newest one in the stack's channel that is in
   the range, newer than the installed one, not yanked, not held, and inside
   its staged rollout.
3. **Pulls that chart and checks its sha256** against the feed. A chart that
   differs by one byte is refused.
4. **Checks the update is allowed** as `apply` does: the chart's
   `update.from`. When the newest version does not take updates from the
   installed one, the updater tries the next older one.
5. **Waits for a person** if the new version asks for anything the
   installed one did not: a need, an input, a Secret key you supply, or a
   part that is gone; or if it [needs downtime](#downtime).
6. **Resolves every image again**, and stops, holding nothing, if one is
   missing or its tag moved since the version was read.
7. **Applies it**, through the same steps as `differently apply`: the
   database snapshot, the needs, the Secret, `helm upgrade --install --wait`
   with the migration first.
8. **Watches** every Deployment and StatefulSet of the release for
   `updates.watch`, every ten seconds. Three readings in a row with one of
   them not ready count as a failure.
9. **Rolls back when it is safe.** If the application does not stay ready
   and the chart says its migration can be undone (or it has none), the
   updater runs `helm rollback`. If it cannot be undone, the new version
   stays, because the old code would run on a changed database. Either way
   the version is held.
10. **Records** the result, the versions held and the reasons in the
    ConfigMap `<stack>-updates`.

Steps 7 to 10 are written as they happen on a cluster. On a container
service the platform's own rollout, with the migration first, takes the
place of Helm's in step 7, its health is what step 8 watches, step 9 is its
rollback under the same rule, and the record of step 10 is
`stacks/<stack>/updates.json` in the target's bucket
([on a machine of yours](#on-a-machine-of-yours)).

## The window

The window is when an update may *start*. In the cluster it is the CronJob's
schedule and time zone: a job that cannot start within half the window (at
least five minutes) is skipped, and a job still running an hour after the
window closes is stopped. `differently update --due` refuses to start
outside the window, so an external runner may run the command as often as it
likes.

## Who runs the updater

### In the cluster

With `runner: cluster` (the default once `auto` is on), `differently apply`
installs, in the stack's namespace:

| Object | Name | Holds |
|---|---|---|
| ServiceAccount | `<stack>-updater` | Annotations from `updates.cluster.serviceAccount`. For a stack with managed needs, the [updater identity](#a-stack-with-managed-needs)'s: on Google Cloud its Google service account, on Azure its client and tenant IDs. Those win over the entry's. |
| Role and RoleBinding | `<stack>-updater` | Everything in the stack's namespace, which is what Helm needs to upgrade a release there. Nothing outside it. |
| ClusterRole and binding | `differently-updater-<namespace>-<stack>` | Read that one namespace, ingress classes and storage classes. |
| ConfigMap | `<stack>-updater` | A setup file holding this one stack, with its credential references pointing at the Secret below. For a stack with managed needs, `needs.json` beside it: where the needs are, the cluster's network, and the fingerprint of the files `apply` applied. |
| Secret | `<stack>-updater` | The credentials that stack's entry references, such as the registry sign-in. |
| CronJob | `<stack>-updater` | Runs `differently update --due` in the window, one at a time, with no retries, from the [updater's image by digest](#pin-exactly-what-runs). |

The pod runs as a user that is not root, on a read-only root filesystem,
with nothing but its own service account. The image holds the CLI, Helm and
kubectl, each checked against its publisher's sha256 when it is built.
Turning `auto` off, or changing `runner` to `external`, removes these
objects at the next apply.

Giving the updater its Role and ClusterRole takes rights that someone with
`edit` or `admin` in one namespace does not hold, so a cluster admin
applies the stack once. After that, `apply` gives the rights again only
when they change, and otherwise writes only the ServiceAccount, ConfigMap,
Secret and CronJob, which such a role may write. The CronJob keeps a hash
of the rights it was given, `differently.dev/updater-grants`. They are
given again when that hash differs from the rights this apply gives, or
when `diff` finds one of them missing or changed in the cluster, as below.
Then `diff` asks the cluster with a server-side dry run whether the
kubectl context may give them, and a refusal stops the stack before
anything is deployed.

An updater without its rights fails only in its Job's log, so `differently
diff` also reads the ServiceAccount, the two roles and their bindings. One
that is missing, or whose rules, role or subjects were changed in the
cluster, is named ("updater: its Role notes-updater is missing from the
cluster"), and `apply` puts back what it gives. Kubernetes changes no
binding's role in place, so `apply` deletes a binding that was given another
role and makes it again. A kubectl context that may not read one of them,
such as the ClusterRole for a person whose role covers only the namespace,
leaves that one uncompared.

The in-cluster updater refuses a stack with a `sandboxes` need, a need
deployed to Cloudflare or Vercel, or a bucket of your own (`existing`),
because each of those asks this installation or another service for
something during an update and the pod holds no key to it. `differently
diff` says so and names the fix: `runner: external`.

#### A stack with managed needs

A stack whose database, cache or bucket the cloud runs (`provider: managed`)
gets an **updater identity** on the target's cloud, through that cloud's own
workload identity. No key is stored: the cloud gives the pod short-lived
credentials because it runs as `<stack>-updater` in the stack's namespace on
that cluster.

| Cloud | Standard | What `apply` makes | What the cluster needs |
|---|---|---|---|
| AWS | [EKS Pod Identity](https://docs.aws.amazon.com/eks/latest/userguide/pod-identities.html) | An IAM role `<installation>-<target>-<stack>-updater` that `pods.eks.amazonaws.com` may assume only for that cluster, namespace and service account, its inline policy, and the Pod Identity association. | The `eks-pod-identity-agent` add-on, which `differently cloud apply` installs. |
| Google Cloud | [Workload Identity Federation for GKE](https://cloud.google.com/kubernetes-engine/docs/concepts/workload-identity) | A Google service account `dfy-updater-…` that only `PROJECT.svc.id.goog[namespace/<stack>-updater]` may act as, and its grants. | A workload pool, and node pools on the GKE metadata server, which `differently cloud apply` turns on. |
| Azure | [Microsoft Entra Workload ID](https://learn.microsoft.com/azure/aks/workload-identity-overview) | A user-assigned managed identity, a federated credential for the cluster's OIDC issuer and `system:serviceaccount:<namespace>:<stack>-updater`, and role assignments. The pod carries `azure.workload.identity/use: "true"`, and the updater signs the Azure CLI in with the token it is given. | The OIDC issuer and Workload ID, which `differently cloud apply` turns on. |

For a cluster made some other way, `diff` asks the cloud's CLI whether the
cluster has it. One that does not keeps the refusal, with the command that
turns it on and `runner: external` as the other way.

On Google Cloud, `diff` names the binding that lets the updater take its
account by its role and member: `roles/iam.workloadIdentityUser for
serviceAccount:PROJECT.svc.id.goog[namespace/<stack>-updater]`, "the
Workload Identity binding". When that binding is gone, GKE's metadata
server refuses the updater a token. The updater then records that it could
not take its Google service account through Workload Identity, and that
`differently diff` shows the binding and `apply` puts it back.

The identity may do what one update needs, on this stack's own resources,
and nothing else:

| Need | AWS | Google Cloud | Azure |
|---|---|---|---|
| The needs' state | `s3:GetObject` on `stacks/<stack>/needs.tfstate` alone. | Object Viewer on the state bucket, with a condition on `stacks/<stack>/needs/default.tfstate`. | Storage Blob Data Reader on the state container, with a condition on the stack's blob. |
| A MySQL or PostgreSQL database | `rds:DescribeDBInstances` and `rds:CreateDBSnapshot` on that instance, snapshots named after it, and `secretsmanager:GetSecretValue` on the secret RDS tags with the instance's ARN. | A custom role with `cloudsql.backupRuns.create`, `cloudsql.backupRuns.get` and `cloudsql.instances.get`, granted with a condition on the instance's name: Cloud SQL has no IAM policy of its own, so the grant is on the project. Secret Accessor on the password's secret. | A custom role that reads the server and reads and writes its backups, assigned on that server. Key Vault Secrets User on the database's vault. |
| A cache | ElastiCache: `secretsmanager:GetSecretValue` on its secret, by its tags. | Memorystore: refused (below). | Managed Redis: a custom role that lists that cache's keys, assigned on it. |
| A bucket | `iam:ListAccessKeys` on its user, to see the key in the Secret is still the cloud's. | Nothing, and no `storage.hmacKeys` permission, which Google grants on the whole project only: it signs a request to the bucket with the HMAC key in the Secret to see that it still works. When the key is missing or refused, the update stops and a person replaces it with `differently apply`. | Nothing: the storage account takes no key, so there is none to check or replace, and the gateway signs in as the stack identity ([a bucket](deploy.md#a-bucket)). |

The updater runs no Terraform, and the identity cannot change a need. A
person's `apply` leaves `needs.json` in the updater's ConfigMap; the pod
renders the needs again for each version and compares the fingerprint. The
same files mean nothing in the cloud would change: the pod snapshots the
database, reads the connections from the state object with the cloud's CLI
and updates the chart. Different files, such as a version that asks for a
larger database, make that version wait for a person: `this version changes
what the cloud runs for the stack (…): a person runs differently update`. A
bucket whose key is gone waits too: the updater never makes a key.

##### When the updater needs more rights

Each release declares what the updater's identity may do: the grants above,
which each need's recipe writes. A person's `apply` gives the identity
exactly that, and records it in `needs.json` as `approved`, with the release
that declared it. Before the pod snapshots or changes anything, it works out
what its own release needs for the stack and compares it with the record
(the comparison of [declared rights](../architecture/install-from-a-browser.md#when-a-release-needs-more-rights)).
When it needs more, for instance because `updates.cluster.image` names an
updater of a newer release whose recipes snapshot a database with one more
call, it stops with the grants it lacks:

```text
this release (v0.2.0) needs rights the updater's identity on prod was not given (the rights differently apply v0.1.0 gave it): rds:DescribeDBSnapshots on arn:aws:rds:…. Nothing was changed. The updater never widens its own rights: a person approves them by running differently apply, which shows them on updater: lines
```

The updater runs no Terraform, so it cannot widen its identity in any path;
`differently apply` is the approval. A `needs.json` without a record
approves nothing.

The identity is kept in its own state in the target's bucket,
`stacks/<stack>/updater.tfstate`, which the pod never reads. `diff` shows its
plan on `updater:` lines; `apply` applies exactly that plan, after the needs
and before the CronJob. Turning `auto` off, or changing `runner` to
`external`, removes it at the next apply with the CronJob.

A development build of the CLI has no published updater image, so it needs
`updates.cluster.image` or `DIFFERENTLY_UPDATER_IMAGE`.

### On a machine of yours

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
their windows, and only from a signed feed.

This is also how a stack on a container service (ECS, Cloud Run or
Container Apps) is updated: its record is kept beside its state in the
target's bucket, `stacks/<stack>/updates.json`, and the platform's own
rollout, watch and rollback take the place of Helm's. Differently runs
nothing in the account that updates such a stack: a person runs
`differently update`, or a schedule of theirs runs `differently update
--due` as above. The scheduled updater with deploy rights of its own is not
built, so `updates.auto` with the default `runner: cluster` is refused
there ([where a stack runs](platforms.md#updates)). The target's
[health job](platforms.md#the-health-job) reads the stack's signed feed with
the same checks and says when an update is ready, in `differently status`
and the console, without deploy rights: it takes nothing.

A stack that should change only when a pull request merges, instead of when
its author publishes, is deployed from CI: [Deploy stacks from GitHub
Actions](ci.md). A stack uses the updater or CI, not both, and `diff` says
which on its `deploys:` line.

## What is trusted

An update that runs without a person is code from somewhere else running in
your cluster. These are the ways that could go wrong, and what stops each.

| What could happen | What stops it |
|---|---|
| Someone serves a forged feed or chart: a hijacked server, DNS or mirror. | The feed must be signed by a key the stack already trusts, in a [DSSE envelope](https://github.com/secure-systems-lab/dsse) (the format of in-toto and Sigstore) with Ed25519. The chart's sha256 must equal the feed's, and its `Chart.yaml` version the release's. |
| An old feed, validly signed, is served to hold the stack on a vulnerable version. | `expires` must be in the future, and `sequence` may never go down. Only versions newer than the installed one are candidates. |
| A feed signed for another application is served. | Its `chart` must be the stack's `release`. |
| A new chart version brings its author's keys, and with them control of later updates. | A version cannot vouch for itself: it is checked with the keys already trusted, and its own keys are trusted only once it is installed. `updates.keys` in the setup file wins over any chart's keys. |
| A tag is moved in a registry after signing. | The chart is fixed by its sha256. Images are fixed by digest when the chart writes them so, and the updater's own image always is ([pin exactly what runs](#pin-exactly-what-runs)). An image by tag is resolved when the version is read and again before the update starts, and a tag moved in between stops it. |
| A release breaks the application. | Staged rollouts, the health watch, the rollback when the migration can be undone, and the hold. |
| A release quietly needs new secrets, inputs or cloud resources. | The [check for new asks](#when-an-update-waits-for-you). |
| The feed is redirected to plain HTTP, or is huge or slow. | HTTPS only, redirects included (a file or this machine's own address is allowed for a mirror or a test); at most 1 MiB; 30 seconds. |
| The updater itself is turned against the cluster. | A Role in one namespace, not root, a read-only filesystem, an image by digest. No cloud access unless the stack has managed needs. |
| A newer updater needs more on the cloud than was approved. | The pod compares what its release declares with the rights the person's apply recorded, and stops before changing anything; only `differently apply` gives more ([above](#when-the-updater-needs-more-rights)). |
| The updater's identity is taken by another pod, or used against the cloud. | The cloud lets only `<stack>-updater` in that namespace on that cluster take it: Pod Identity's conditions on the cluster's ARN, the namespace and the service account; the one member `PROJECT.svc.id.goog[namespace/<stack>-updater]`; the federated credential's issuer and subject. Its grants name this stack's resources, with no wildcard and no administrator role: it can read the needs' state, snapshot the databases and read their passwords, and change nothing they are. |

**Where the keys come from.** The first install is a person's: when they
apply a chart, the keys in its `stack.yaml` are recorded in the stack's
update record and trusted from then on, as an app's own updater key
arrives with the app. To decide the keys before the first install, write
them in `updates.keys`.

**Without a feed**, a range is resolved from the registry's list of tags.
That is fine for a person running `apply` or `update`, who reads `diff`
first. The updater never does it: nothing proves who published a tag.

**What it does not protect against.** The signature proves who published a
release, not that the release is good: a compromised build at the author's
end is signed like any other. Staged rollouts, the watch and the hold limit
the damage. A leaked signing key lets its holder publish versions inside
your range until a release with new keys is installed. Keep the private key
in the release job's secret store, pin `updates.keys` if you want a key
change to need you, and keep the range narrow.

## What the chart's author ships

Two fields in `stack.yaml`, beside the existing `update` block:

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
| `sequence` | Goes up by one each time the feed is changed. |
| `expires` | When the feed stops being trusted. Sign it again before then, even with no new release. |
| `releases[].version` | The chart version. |
| `releases[].channel` | `stable`, or another name such as `beta`. |
| `releases[].digest` | `sha256:` of the chart archive that `helm package` made and `helm push` pushed. |
| `releases[].rollout` | The percentage of installations that may take it, from 1 to 100 (default 100). Each installation is in a fixed place on that scale for each version, so raising the number adds installations and never removes one. |
| `releases[].yanked` | Never installed; an installation already on it is told. |
| `releases[].notes` | Where people read what changed. |

`differently feed` keeps and signs it. Once, to make the key:

```bash
differently feed keygen --out feed-key.pem
```

`keygen` prints the `ed25519:` line for `stack.yaml` and writes the private
key readable by its owner only. Then, in the release job, after `helm push`:

```bash
differently feed add feed.json notes-1.5.0.tgz --chart oci://registry.example.com/charts/notes --channel stable --rollout 25
```

```bash
differently feed sign feed.json --key env:FEED_KEY --expires 30d --out feed.signed.json
```

Publish `feed.signed.json` at the feed's address, anywhere that serves a
file over HTTPS, and keep `feed.json` where the next release finds it.
`add` reads the archive for its version and digest and raises `sequence`;
`sign` takes the key as a credential reference (`env:NAME` or
`file:/path`). Check what installations will see with:

```bash
differently feed verify https://updates.example.com/charts/notes/feed.json --key ed25519:8r0q3l4Jp0nWfQb0f7lq2wQyC9rD3n1i4uVxkTzW0aY=
```

**A good release job also**:

- writes every image in the chart by digest, so the signature covers what
  runs;
- signs again on a schedule shorter than `--expires` (weekly for 30 days),
  so installations never see an expired feed;
- starts a release with a small `rollout` and raises it by running
  `feed add` again for the same archive with a larger `--rollout`, then
  `sign`;
- withdraws a bad release with `differently feed yank feed.json 1.5.0` and
  `sign`.

**Rotating a key.** Make the new key with `keygen`. Ship a release whose
`stack.yaml` lists both keys, and sign the feed with both
(`--key env:OLD --key env:NEW`): installations not yet on that release
trust the old key, the others both. Once every installation you care about
has taken it, ship a release that lists only the new key, and sign with the
new key alone.

## What is not built

| Not built | What happens today |
|---|---|
| The in-cluster updater for a stack with a `sandboxes` need, a Worker or Function, or a bucket of your own | Refused by `diff`; use `runner: external`. |
| The in-cluster updater for a Memorystore cache on Google Cloud | Refused by `diff`: the IAM permission of the call that reads its token is not yet verified, so the identity is given no role for it. Use `runner: external`. |
| A new bucket key from the cluster | The updater makes no key on any cloud. When the key in the Secret is gone, the update stops and a person runs `differently apply`, which makes a new one. |
| A change to a managed need from the cluster | The updater never changes a need: a version whose needs would differ waits for a person. |
| An updater identity left when the needs are removed by hand | The identity goes with the updater (`auto` off or `runner: external`). A stack whose needs were deleted by hand while its updater ran keeps its identity until it is removed the same way. |
| A chart in a folder | Updates need an `oci://` release; a folder's version is whatever is in the folder. |
| An exact version checked against the feed | An exact version is pulled as Helm pulls it; the sha256 check applies to versions taken from a range. |
| More than one signature required (a threshold) | One trusted key's signature is enough. |
| Notifications | The result is in the stack's update record (the ConfigMap `<stack>-updates` on a cluster, `stacks/<stack>/updates.json` in the target's bucket on a container service), `differently update --check` and the job's log. Nothing is sent. |
| A button on the console page | The page says each version that waits, why, and the command to run, and what the last update did. It runs no update itself: accepting downtime, retrying or updating is a command. |
| A newer version in `diff` when nothing else changed | `diff` shows the line only beside another change; `differently update --check` always shows it. |
| Pod restarts in the watch | The watch reads readiness only: a pod that restarts and comes back ready passes. |
| Updating Differently itself | Covers stacks only. |
| The updater as a container service's scheduled job, with deploy rights | A stack on ECS, Cloud Run or Container Apps is updated by a person or by `runner: external` on a schedule of theirs; `updates.auto` with the default `runner: cluster` is refused there, with those two ways on. The health job says when an update is ready, and takes nothing. |

## How it was checked

Unit tests cover ranges, signatures and every reason a feed is refused, the
choice of a version, and the window. Against a fake cluster, with charts
packaged by real Helm, tests run:

- an update from a signed feed;
- `--due` inside and outside its window;
- no `--due` without a feed;
- a rollback when the migration can be undone, a hold when it cannot, and
  `--retry`;
- a version that asks for more, waiting for the updater and taken by a
  person;
- a version that needs downtime, left by the updater, shown by `--check`,
  refused without a terminal and taken with `--accept-downtime`; the same
  reason and commands in the record, `differently status` and `-o json`;
  downtime accepted ahead with `--in-window` and taken by the updater
  once, and an acceptance for another version, chart or reason taking
  nothing;
- a version whose `stack.yaml` traded a part's inputs and password for one
  URL key (OpenWork's mail change), with the change to the setup file read
  from both descriptions in the updater's run, `--check -o json`, the
  record and `differently status`, and a person's update taking it once the
  file is changed;
- the console's Updates section showing what waits and the acceptance,
  read from the record in the fake cluster;
- `diff` naming `differently update STACK` when the installed version
  refuses an entry written for a newer one; the chart's sha256 line; no
  second restart when the update replaced the pods after the Secret was
  written;
- a feed signed by a key the stack does not trust, an older feed, a
  tampered chart and a chart that fails the contract, each saying what to
  do; a range that leaves out the installed version, and the installed
  version taken out of the feed;
- the updater's copy of the setup file called older in `status` and
  `update` after the file changed, and refreshed by `apply`;
- the updater's objects, its image by digest, and its removal;
- the updater identity on AWS, Google Cloud and Azure against fake cloud
  CLIs and a fake Terraform: the plan `diff` shows, the order `apply`
  follows, the service account's annotations and the pod's label, the
  pinned needs and the rights recorded beside them, an update from the pod
  with no Terraform and no CLI profile, a version whose needs differ
  waiting, an approval narrower than the release needs stopping the pod
  before it snapshots anything, the removal, and the refusal when the
  cluster has no workload identity;
- the identity's Terraform for each cloud, against committed files;
- the `feed` commands, with a rotation;
- the console switch writing each key.

The updater image was built from `build/updater.Dockerfile`; its `-aws`,
`-gcp` and `-azure` images were not built locally.

On 2026-12-09 (Los Angeles) the released updater image (`0.1.0-rc.9`, by
digest) ran as the CronJob on a GKE cluster for OpenWork 0.18.78. It read
OpenWork's signed feed, verified it, pulled 0.18.79 in the cluster and
refused it because the file still gave `inputs.mailHost`, an input 0.18.79
no longer asks for. A person then took the version with `update
--accept-downtime`, and the application stayed ready through the watch
([the run](verification.md#run-on-google-cloud-december-9-2026)).

The same evening, with a test chart
([the run](verification.md#run-on-kind-updates-and-limited-access-december-9-2026)):
on kind the CronJob took an update on its own at its window's opening
minute, and an update that did not stay healthy was rolled back and held.
On GKE, with the same released image, Jobs started by hand from the
CronJob of a stack with a managed bucket took its Google identity through
Workload Identity, read the needs' state, checked the bucket's HMAC key and
took three updates, 1.0.0 to 1.1.2, with no person running `differently
update`. No updater identity on AWS or Azure has run, and none that snapshots
a database or reads its password. What only a real account can
prove: that EKS accepts the session-tag conditions in the role's trust
policy, that the secret RDS keeps carries the instance's ARN as
`aws:rds:primaryDBInstanceArn`, and that Azure lets the custom role follow a
flexible server's backup to its end.
